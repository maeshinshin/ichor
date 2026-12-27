package oidcissuer

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"

	"github.com/maeshinshin/ichor/pkg/ichorauth"
)

// UpstreamLink is an account of the upstream provider: its issuer and "sub".
type UpstreamLink struct {
	Issuer  string `json:"iss"`
	Subject string `json:"sub"`
}

// UpstreamConfig is the upstream provider as configured now.
type UpstreamConfig struct {
	Name, IssuerURL, ClientID, ClientSecret, Address, CertificateAuthority string
	AdditionalHosts                                                        []string
}

// UpstreamSource reads the upstream configuration and the users linked to it.
type UpstreamSource interface {
	// Upstream returns nil, nil when no provider is configured.
	Upstream(ctx context.Context) (*UpstreamConfig, error)
	// LinkedUser returns ErrUserNotFound when no user, or more than one, has the link.
	LinkedUser(ctx context.Context, l UpstreamLink) (string, error)
}

const (
	endpointUpstreamStart = "/oidc/upstream/start"
	upstreamCookie        = "__Host-ichor-upstream"
	upstreamStateTTL      = 10 * time.Minute
	upstreamDiscoveryTTL  = time.Hour
	upstreamTimeout       = 10 * time.Second
	maxCookieBytes        = 4096
	maxUpstreamBody       = 1 << 20
	maxSubjectLen         = 255
)

// upstreamState is the state cookie: what the callback needs of the start and of the ticket.
type upstreamState struct {
	State          string      `json:"state"`
	Nonce          string      `json:"nonce"`
	Verifier       string      `json:"verifier"`
	UpstreamIssuer string      `json:"upstream_issuer"`
	TicketID       string      `json:"ticket_id"`
	Request        authRequest `json:"request"`
}

// upstreamProvider is the discovered provider of one configuration value.
type upstreamProvider struct {
	cfg      UpstreamConfig
	at       time.Time
	client   *http.Client
	provider *oidc.Provider
	oauth    oauth2.Config
}

type upstreamCache struct {
	mu   sync.Mutex
	last *upstreamProvider
}

func (c UpstreamConfig) equal(o UpstreamConfig) bool {
	return c.Name == o.Name && c.IssuerURL == o.IssuerURL && c.ClientID == o.ClientID && c.ClientSecret == o.ClientSecret &&
		c.Address == o.Address && c.CertificateAuthority == o.CertificateAuthority && slices.Equal(c.AdditionalHosts, o.AdditionalHosts)
}

// hostPort is h as lower-case host:port, the port 443 when h names none.
func hostPort(h string) string {
	host, port, err := net.SplitHostPort(h)
	if err != nil {
		host, port = strings.Trim(h, "[]"), ""
	}
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(strings.ToLower(host), port)
}

// guardedTransport sends requests over https to the allowed hosts only, and bounds every answer.
type guardedTransport struct {
	base    *http.Transport
	allowed []string // host:port
}

func (t guardedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var err error
	switch {
	case r.URL.Scheme != schemeHTTPS:
		err = fmt.Errorf("endpoint on host %q is not https", r.URL.Host)
	case !slices.Contains(t.allowed, hostPort(r.URL.Host)):
		err = fmt.Errorf("host %q is not the issuer's host and not in additionalHosts", hostPort(r.URL.Host))
	}
	if err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	resp, err := t.base.RoundTrip(r)
	if err == nil {
		resp.Body = http.MaxBytesReader(nil, resp.Body, maxUpstreamBody)
	}
	return resp, err
}

func upstreamClient(c UpstreamConfig) (*http.Client, error) {
	u, err := url.Parse(c.IssuerURL)
	if err != nil || u.Scheme != schemeHTTPS || u.Host == "" {
		return nil, errors.New("issuerURL is not an https URL")
	}
	issuerHost := hostPort(u.Host)
	allowed := []string{issuerHost}
	for _, h := range c.AdditionalHosts {
		allowed = append(allowed, hostPort(h))
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CertificateAuthority != "" {
		base.TLSClientConfig.RootCAs = x509.NewCertPool()
		if !base.TLSClientConfig.RootCAs.AppendCertsFromPEM([]byte(c.CertificateAuthority)) {
			return nil, errors.New("certificateAuthority holds no certificate")
		}
	}
	if c.Address != "" {
		// Only the dial changes: the Host header and the TLS server name come from the URL.
		base.Proxy = nil
		dial := (&net.Dialer{Timeout: upstreamTimeout}).DialContext
		base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if hostPort(addr) == issuerHost {
				addr = c.Address
			}
			return dial(ctx, network, addr)
		}
	}
	return &http.Client{
		Transport:     guardedTransport{base: base, allowed: allowed},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirects are not followed") },
		Timeout:       upstreamTimeout,
	}, nil
}

// upstreamProvider returns the discovered provider of c. It is discovered at first use, kept for
// upstreamDiscoveryTTL while the configuration stays the same, and a failure is not kept.
func (i *Issuer) upstreamProvider(ctx context.Context, c UpstreamConfig) (*upstreamProvider, error) {
	i.upstream.mu.Lock()
	last := i.upstream.last
	i.upstream.mu.Unlock()
	if last != nil && last.cfg.equal(c) && i.cfg.Now().Sub(last.at) < upstreamDiscoveryTTL {
		return last, nil
	}
	client, err := upstreamClient(c)
	if err != nil {
		return nil, err
	}
	// NewProvider keeps the context's client for the key set, and compares the discovered issuer exactly.
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, client), c.IssuerURL)
	if err != nil {
		return nil, err
	}
	var meta struct {
		AuthMethods []string `json:"token_endpoint_auth_methods_supported"`
	}
	if err := p.Claims(&meta); err != nil {
		return nil, err
	}
	endpoint := p.Endpoint()
	// Never auto-detected: a first try with the wrong style can spend the code.
	endpoint.AuthStyle = oauth2.AuthStyleInParams
	if c.ClientSecret != "" && (len(meta.AuthMethods) == 0 || slices.Contains(meta.AuthMethods, "client_secret_basic")) {
		endpoint.AuthStyle = oauth2.AuthStyleInHeader
	}
	out := &upstreamProvider{cfg: c, at: i.cfg.Now(), client: client, provider: p, oauth: oauth2.Config{
		ClientID: c.ClientID, ClientSecret: c.ClientSecret, Endpoint: endpoint,
		RedirectURL: i.cfg.Issuer + ichorauth.UpstreamCallbackPath, Scopes: []string{oidc.ScopeOpenID, "profile"},
	}}
	i.upstream.mu.Lock()
	i.upstream.last = out
	i.upstream.mu.Unlock()
	return out, nil
}

// upstreamStart takes the ticket as JSON (the content type forces a CORS preflight, so no other site
// can start a sign-in), ties the round trip to this browser with the state cookie and answers the
// provider's URL.
func (i *Issuer) upstreamStart(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	if !hasContentType(r, "application/json") {
		oauthError(w, http.StatusUnsupportedMediaType, errInvalidRequest, "JSON body required")
		return
	}
	var req struct {
		Ticket string `json:"ticket"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLoginBytes))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil {
		oauthError(w, http.StatusBadRequest, errInvalidRequest, "malformed body")
		return
	}
	var ar authRequest
	ticket, err := i.verify(req.Ticket, ichorauth.TypTicket, &ar)
	if err != nil {
		oauthError(w, http.StatusBadRequest, errInvalidRequest, "invalid or expired ticket")
		return
	}
	cfg, err := i.cfg.Upstream.Upstream(r.Context())
	if err != nil {
		slog.Error("upstream sign-in: configuration unreadable", "error", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "")
		return
	}
	if cfg == nil {
		oauthError(w, http.StatusBadRequest, errInvalidRequest, "no upstream provider is configured")
		return
	}
	unavailable := func(err error) {
		slog.Error("upstream sign-in: provider unavailable", "issuer", cfg.IssuerURL, "error", truncate(err.Error()))
		oauthError(w, http.StatusBadGateway, "temporarily_unavailable", "the provider cannot be used")
	}
	p, err := i.upstreamProvider(r.Context(), *cfg)
	if err != nil {
		unavailable(err)
		return
	}
	if u, err := url.Parse(p.oauth.Endpoint.AuthURL); err != nil || u.Scheme != schemeHTTPS || u.Host == "" {
		unavailable(errors.New("authorization_endpoint is not an https URL"))
		return
	}
	now := i.cfg.Now()
	st := upstreamState{
		State: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(),
		UpstreamIssuer: cfg.IssuerURL, TicketID: ticket.ID, Request: ar,
	}
	value, err := i.sign(ichorauth.TypUpstreamState, jwt.Claims{
		Issuer: i.cfg.Issuer, Audience: jwt.Audience{internalAudience}, ID: rand.Text(),
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(upstreamStateTTL)),
	}, st)
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "")
		return
	}
	c := stateCookie(value, int(upstreamStateTTL/time.Second))
	// The parameters of authorize are as long as their sender likes; a browser drops a larger cookie.
	if len(c.String()) > maxCookieBytes {
		slog.Warn("upstream sign-in refused", "reason", "state cookie too large")
		oauthError(w, http.StatusBadRequest, errInvalidRequest, "the sign-in request is too long")
		return
	}
	http.SetCookie(w, c)
	writeJSON(w, http.StatusOK, map[string]string{
		"redirect_uri": p.oauth.AuthCodeURL(st.State, oidc.Nonce(st.Nonce), oauth2.S256ChallengeOption(st.Verifier)),
	})
}

// stateCookie is the state cookie; a negative maxAge removes it.
func stateCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: upstreamCookie, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
}

var upstreamPage = template.Must(template.New("upstream").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Sign-in failed</title></head><body>
<h1>Sign-in failed</h1>
<p>{{.Message}}</p>
{{with .Subject}}<p>Ask an administrator to link this account to your user.</p>
<dl><dt>Name</dt><dd>{{$.Name}}</dd><dt>sub</dt><dd><code>{{.}}</code></dd></dl>{{end}}
<p><a href="/">Back to the sign-in</a></p>
</body></html>
`))

type pageData struct{ Message, Name, Subject string }

func page(w http.ResponseWriter, status int, data pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = upstreamPage.Execute(w, data)
}

// clearStateCookie removes the state cookie on every answer of the callback, the rate limit's included.
func clearStateCookie(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, stateCookie("", -1))
		noStore(w)
		h(w, r)
	}
}

// upstreamCallback is where the provider sends the browser back. A success redirects to the client with
// Ichor's own code; a refusal is a page, never a redirect.
func (i *Issuer) upstreamCallback(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, reason, message string, attrs ...any) {
		slog.Warn("upstream sign-in refused", append([]any{"reason", reason}, attrs...)...)
		page(w, status, pageData{Message: message})
	}
	const (
		again  = "This sign-in is not valid any more. Start it again."
		broken = "The provider's answer could not be used."
	)
	q, err := url.ParseQuery(r.URL.RawQuery)
	for _, v := range q {
		if len(v) > 1 {
			err = errors.New("repeated parameter")
		}
	}
	if err != nil {
		refuse(http.StatusBadRequest, "malformed query", again)
		return
	}
	c, err := r.Cookie(upstreamCookie)
	if err != nil {
		refuse(http.StatusBadRequest, "no state cookie", again)
		return
	}
	var st upstreamState
	if _, err := i.verify(c.Value, ichorauth.TypUpstreamState, &st); err != nil {
		refuse(http.StatusBadRequest, "state cookie invalid or expired", again)
		return
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(st.State)) != 1 {
		refuse(http.StatusBadRequest, "state mismatch", again)
		return
	}
	cfg, err := i.cfg.Upstream.Upstream(r.Context())
	if err != nil {
		refuse(http.StatusBadGateway, "configuration unreadable", "The sign-in settings cannot be read. Try again.", "error", err)
		return
	}
	if cfg == nil || cfg.IssuerURL != st.UpstreamIssuer {
		refuse(http.StatusBadRequest, "provider changed", again)
		return
	}
	if q.Has("iss") && q.Get("iss") != cfg.IssuerURL { // RFC 9207
		refuse(http.StatusBadRequest, "iss parameter is not the configured issuer", again)
		return
	}
	if q.Has("error") {
		refuse(http.StatusForbidden, "provider answered an error", "The provider refused the sign-in.",
			"error", truncate(q.Get("error")), "error_description", truncate(q.Get("error_description")))
		return
	}
	if q.Get("code") == "" {
		refuse(http.StatusBadRequest, "no code", again)
		return
	}
	p, err := i.upstreamProvider(r.Context(), *cfg)
	if err != nil {
		refuse(http.StatusBadGateway, "provider unavailable", broken, "error", truncate(err.Error()))
		return
	}
	ctx := oidc.ClientContext(r.Context(), p.client)
	tok, err := p.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		refuse(http.StatusBadGateway, "code exchange failed", broken, "error", exchangeError(err))
		return
	}
	raw, _ := tok.Extra("id_token").(string)
	// Signature against the provider's keys, issuer, audience and expiry.
	id, err := p.provider.Verifier(&oidc.Config{ClientID: cfg.ClientID, Now: i.cfg.Now}).Verify(ctx, raw)
	if err != nil {
		refuse(http.StatusBadGateway, "ID token invalid", broken, "error", truncate(err.Error()))
		return
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(st.Nonce)) != 1 {
		refuse(http.StatusBadGateway, "nonce mismatch", broken)
		return
	}
	var claims struct {
		AZP      string `json:"azp"`
		Name     string `json:"name"`
		Username string `json:"preferred_username"`
	}
	if err := id.Claims(&claims); err != nil {
		refuse(http.StatusBadGateway, "ID token claims unreadable", broken)
		return
	}
	if claims.AZP != "" && claims.AZP != cfg.ClientID { // OpenID Connect Core 3.1.3.7
		refuse(http.StatusBadGateway, "azp mismatch", broken)
		return
	}
	if id.Subject == "" || len(id.Subject) > maxSubjectLen {
		refuse(http.StatusBadGateway, "no usable sub", broken)
		return
	}
	link := UpstreamLink{Issuer: cfg.IssuerURL, Subject: id.Subject}
	name, err := i.cfg.Upstream.LinkedUser(r.Context(), link)
	if errors.Is(err, ErrUserNotFound) {
		slog.Warn("upstream sign-in refused", "reason", "no single linked user")
		account := claims.Name
		if account == "" {
			account = claims.Username
		}
		page(w, http.StatusForbidden, pageData{Message: "No user is linked to this account.", Name: account, Subject: id.Subject})
		return
	}
	if err != nil {
		refuse(http.StatusBadGateway, "users unreadable", "The users cannot be read. Try again.", "error", err)
		return
	}
	user, active, err := i.activeUser(r, name, time.Time{})
	if err != nil {
		refuse(http.StatusBadGateway, "users unreadable", "The users cannot be read. Try again.", "error", err)
		return
	}
	if !active {
		refuse(http.StatusForbidden, "user not allowed", "This user may not sign in.", "user", name)
		return
	}
	now := i.cfg.Now()
	// As long as any other state made from the same ticket can live.
	if !i.usedTickets.use(st.TicketID, now.Add(ichorauth.DefaultTicketTTL+upstreamStateTTL), now) {
		refuse(http.StatusBadRequest, "ticket already used", again)
		return
	}
	ar := st.Request
	state := ar.State
	ar.State = ""
	code, err := i.sign(ichorauth.TypUpstreamCode, jwt.Claims{
		Issuer: i.cfg.Issuer, Subject: user.Name, Audience: jwt.Audience{internalAudience}, ID: rand.Text(),
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(ichorauth.DefaultCodeTTL)),
	}, codeClaims{authRequest: ar, Upstream: &link})
	if err != nil {
		refuse(http.StatusBadGateway, "signing failed", "The sign-in failed. Try again.", "error", err)
		return
	}
	http.Redirect(w, r, i.callbackURL(ar.RedirectURI, "code", code, state), http.StatusFound)
}

// exchangeError is err without the response body, which may repeat what was sent.
func exchangeError(err error) string {
	if re, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
		status := 0
		if re.Response != nil {
			status = re.Response.StatusCode
		}
		return fmt.Sprintf("status %d, error %q", status, truncate(re.ErrorCode))
	}
	return truncate(err.Error())
}

// truncate bounds what a provider or a visitor can write into the log.
func truncate(s string) string { return s[:min(len(s), 500)] }

// upstreamStands answers the request and reports false when a session made with link does not stand any
// more. A nil link is a password session.
func (i *Issuer) upstreamStands(w http.ResponseWriter, r *http.Request, u User, link *UpstreamLink) bool {
	if link == nil {
		return true
	}
	allowed, err := i.upstreamSessionAllowed(r.Context(), u, *link)
	switch {
	case err != nil:
		slog.Error("upstream session: configuration unreadable", "user", u.Name, "error", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "")
	case !allowed:
		slog.Warn("upstream session refused", "reason", "link or provider gone", "user", u.Name)
		oauthError(w, http.StatusBadRequest, errInvalidGrant, "user not allowed")
	}
	return err == nil && allowed
}

// upstreamSessionAllowed reports whether a session made with link still stands: the user has that link
// and the configured provider is still its issuer.
func (i *Issuer) upstreamSessionAllowed(ctx context.Context, u User, link UpstreamLink) (bool, error) {
	if i.cfg.Upstream == nil {
		return false, nil
	}
	cfg, err := i.cfg.Upstream.Upstream(ctx)
	if err != nil {
		return false, err
	}
	return cfg != nil && cfg.IssuerURL == link.Issuer && u.Upstream != nil && *u.Upstream == link, nil
}
