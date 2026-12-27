package oidcissuer_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/maeshinshin/ichor/internal/oidcissuer"
	"github.com/maeshinshin/ichor/pkg/ichorauth"
)

const (
	mIssuer       = "issuer"
	pathDiscovery = "/.well-known/openid-configuration"
	mAuthz        = "authorization_endpoint"
	mJWKS         = "jwks_uri"
	mToken        = "token_endpoint"
	pathJWKS      = "/jwks"
	pathToken     = "/token"
	cIss          = "iss"
	cSub          = "sub"
	noStoreValue  = "no-store"
	whyChanged    = "provider changed"
	whyRemoved    = "upstream removed"
	whyIDToken    = "ID token invalid"
	whyNoLink     = "no single linked user"
	otherIssuer   = "https://other.example.com"
	basicAuth     = "client_secret_basic"
	upClient      = "ichor-at-provider"
	upSub         = "Sub-1"
	cookie        = "__Host-ichor-upstream"
)

// provider is a fake upstream OIDC provider with its own signing key.
type provider struct {
	t    *testing.T
	srv  *httptest.Server
	key  *rsa.PrivateKey
	ca   string
	mu   sync.Mutex
	sni  []string
	host []string
	// meta overrides discovery members; a nil value removes one.
	meta map[string]any
	// claims overrides ID token claims; signKey, when set, signs instead of key.
	claims    map[string]any
	signKey   *rsa.PrivateKey
	nonce     string
	challenge string
	// tokenStatus, when set, makes the token endpoint fail.
	tokenStatus int
	lastForm    url.Values
	lastAuth    string
	down        bool
	redirect    string // path that answers a redirect
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &provider{t: t, key: key}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.srv.Close)
	p.ca = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.srv.Certificate().Raw}))
	return p
}

func (p *provider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.host = append(p.host, r.Host)
	p.sni = append(p.sni, r.TLS.ServerName)
	if p.down {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(strings.Repeat("x", 100_000)))
		return
	}
	if p.redirect == r.URL.Path {
		http.Redirect(w, r, "/moved"+r.URL.Path, http.StatusTemporaryRedirect)
		return
	}
	base := "https://" + r.Host
	w.Header().Set("Content-Type", "application/json")
	switch strings.TrimPrefix(r.URL.Path, "/moved") {
	case pathDiscovery:
		doc := map[string]any{
			mIssuer: base, mAuthz: base + "/authorize", mToken: base + pathToken,
			mJWKS: base + pathJWKS, "id_token_signing_alg_values_supported": []string{"RS256"},
		}
		maps.Copy(doc, p.meta)
		maps.DeleteFunc(doc, func(_ string, v any) bool { return v == nil })
		_ = json.NewEncoder(w).Encode(doc)
	case pathJWKS:
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: p.key.Public(), KeyID: "p1", Algorithm: "RS256", Use: "sig"}}})
	case pathToken:
		_ = r.ParseForm()
		p.lastForm, p.lastAuth = r.PostForm, r.Header.Get("Authorization")
		if p.tokenStatus != 0 {
			w.WriteHeader(p.tokenStatus)
			_, _ = w.Write([]byte(`{"error":codeInvalidGrant,"error_description":"leaky-provider-body"}`))
			return
		}
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != p.challenge {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": p.idToken(base)})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (p *provider) idToken(iss string) string {
	claims := map[string]any{
		cIss: iss, cSub: upSub, "aud": upClient, "nonce": p.nonce, "name": "Alice Example",
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}
	maps.Copy(claims, p.claims)
	maps.DeleteFunc(claims, func(_ string, v any) bool { return v == nil })
	key := p.key
	if p.signKey != nil {
		key = p.signKey
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "p1"}}, nil)
	if err != nil {
		p.t.Error(err)
	}
	s, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		p.t.Error(err)
	}
	return s
}

// source is a fake UpstreamSource.
type source struct {
	mu      sync.Mutex
	cfg     *oidcissuer.UpstreamConfig
	err     error
	links   map[oidcissuer.UpstreamLink][]string
	linkErr error
}

func (s *source) Upstream(context.Context) (*oidcissuer.UpstreamConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil || s.err != nil {
		return nil, s.err
	}
	c := *s.cfg
	return &c, nil
}

func (s *source) LinkedUser(_ context.Context, l oidcissuer.UpstreamLink) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.linkErr != nil {
		return "", s.linkErr
	}
	if n := s.links[l]; len(n) == 1 {
		return n[0], nil
	}
	return "", oidcissuer.ErrUserNotFound
}

func (s *source) set(f func(*source)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

type upEnv struct {
	*env
	p    *provider
	src  *source
	link oidcissuer.UpstreamLink
	log  *lockedBuf
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// newUpEnv is newEnv with alice linked to the fake provider's account.
func newUpEnv(t *testing.T, mutate func(*oidcissuer.Config)) *upEnv {
	t.Helper()
	p := newProvider(t)
	link := oidcissuer.UpstreamLink{Issuer: p.srv.URL, Subject: upSub}
	src := &source{
		cfg:   &oidcissuer.UpstreamConfig{Name: "Example", IssuerURL: p.srv.URL, ClientID: upClient, CertificateAuthority: p.ca},
		links: map[oidcissuer.UpstreamLink][]string{link: {userAlice}},
	}
	e := newEnvWith(t, externalURL, "", func(c *oidcissuer.Config) {
		c.Upstream = src
		if mutate != nil {
			mutate(c)
		}
	})
	e.dir.set(oidcissuer.User{Name: userAlice, Roles: []string{roleAdmin}, Upstream: &link}, "correct horse")
	logs := &lockedBuf{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &upEnv{env: e, p: p, src: src, link: link, log: logs}
}

// flight is a sign-in between start and callback.
type flight struct {
	pkce   pkce
	ticket string
	authz  *url.URL // the provider URL start answered
	cookie *http.Cookie
}

func (f *flight) state() string { return f.authz.Query().Get(pState) }

// jsonTicket asks authorize for a ticket as the SPA does.
func (e *upEnv) jsonTicket(client, redirect string, p pkce) string {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/oidc/authorize?"+authQuery(client, redirect, "openid offline_access", p).Encode(), nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	var out map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out[pTicket] == "" {
		e.t.Fatalf("authorize: %d %s", rec.Code, rec.Body)
	}
	return out[pTicket]
}

func (e *upEnv) startWith(ctype, ticket string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{pTicket: ticket})
	return e.do(e.h, http.MethodPost, "/oidc/upstream/start", ctype, string(b))
}

// begin runs authorize and start, and tells the provider the nonce and challenge it was sent.
func (e *upEnv) begin(client, redirect string) *flight {
	e.t.Helper()
	f := &flight{pkce: newPKCE()}
	f.ticket = e.jsonTicket(client, redirect, f.pkce)
	f.authz, f.cookie = e.started(e.startWith("application/json", f.ticket))
	e.p.mu.Lock()
	e.p.nonce, e.p.challenge = f.authz.Query().Get(pNonce), f.authz.Query().Get(pChallenge)
	e.p.mu.Unlock()
	return f
}

func (e *upEnv) started(rec *httptest.ResponseRecorder) (*url.URL, *http.Cookie) {
	e.t.Helper()
	var out struct {
		RedirectURI string `json:"redirect_uri"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		e.t.Fatalf("start: %d %s log=%s", rec.Code, rec.Body, e.log)
	}
	u, err := url.Parse(out.RedirectURI)
	if err != nil {
		e.t.Fatal(err)
	}
	cs := rec.Result().Cookies()
	if len(cs) != 1 {
		e.t.Fatalf("start: cookies %v", cs)
	}
	return u, cs[0]
}

func (e *upEnv) callback(q url.Values, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, ichorauth.UpstreamCallbackPath+"?"+q.Encode(), nil)
	if c != nil {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func answer(f *flight) url.Values { return url.Values{pCode: {"pcode-secret"}, pState: {f.state()}} }

// signedIn requires rec to be the redirect to the client and returns Ichor's code.
func (e *upEnv) signedIn(rec *httptest.ResponseRecorder, redirect string) string {
	e.t.Helper()
	if rec.Code != http.StatusFound {
		e.t.Fatalf("callback: %d %s log=%s", rec.Code, rec.Body, e.log)
	}
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(u.String(), redirect+"?") {
		e.t.Fatalf("callback: Location %q", rec.Header().Get("Location"))
	}
	if u.Query().Get(pState) != stateVal || u.Query().Get(cIss) != externalURL || u.Query().Get(pCode) == "" {
		e.t.Fatalf("callback: query %v", u.Query())
	}
	return u.Query().Get(pCode)
}

func (e *upEnv) upTokens() tokenResp {
	e.t.Helper()
	const client, redirect = clientCLI, cliRedirect
	f := e.begin(client, redirect)
	code := e.signedIn(e.callback(answer(f), f.cookie), redirect)
	status, tr := e.token(codeForm(client, redirect, code, f.pkce))
	if status != http.StatusOK {
		e.t.Fatalf("token: %d %q", status, tr.Error)
	}
	return tr
}

func cleared(rec *httptest.ResponseRecorder) bool {
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookie && c.Value == "" && c.MaxAge < 0 && c.Path == "/" && c.Secure && c.HttpOnly {
			return true
		}
	}
	return false
}

func TestUpstreamSignIn(t *testing.T) {
	e := newUpEnv(t, nil)
	f := e.begin(clientCLI, cliRedirect)

	q := f.authz.Query()
	if f.authz.Scheme+"://"+f.authz.Host+f.authz.Path != e.p.srv.URL+"/authorize" || q.Get(pScope) != "openid profile" ||
		q.Get(pRespType) != pCode || q.Get(pClientID) != upClient || q.Get(pRedirect) != externalURL+"/oidc/upstream/callback" ||
		q.Get(pMethod) != pS256 || len(q.Get(pChallenge)) != 43 || q.Get(pState) == "" || q.Get(pNonce) == "" ||
		q.Get(pState) == stateVal || q.Get(pNonce) == "n1" {
		t.Fatalf("provider URL %s", f.authz)
	}
	c := f.cookie
	if c.Name != cookie || c.Path != "/" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 600 || c.Domain != "" {
		t.Fatalf("cookie %+v", c)
	}

	withIss := answer(f)
	withIss.Set(cIss, e.p.srv.URL)
	rec := e.callback(withIss, f.cookie)
	code := e.signedIn(rec, cliRedirect)
	if !cleared(rec) || rec.Header().Get("Cache-Control") != noStoreValue {
		t.Fatalf("headers %v", rec.Header())
	}
	if got := jwsPart(t, code, 0)["typ"]; got != ichorauth.TypUpstreamCode {
		t.Fatalf("code typ %v", got)
	}
	status, tr := e.token(codeForm(clientCLI, cliRedirect, code, f.pkce))
	if status != http.StatusOK {
		t.Fatalf("token: %d %q", status, tr.Error)
	}
	cl := claimsOf(t, tr.IDToken)
	if cl[cSub] != userAlice || cl[ichorauth.ClaimUpstream] != true || cl["aud"] != audKube || cl[pNonce] != "n1" {
		t.Fatalf("claims %v", cl)
	}
	if got := jwsPart(t, tr.RefreshToken, 0)["typ"]; got != ichorauth.TypUpstreamRefresh {
		t.Fatalf("refresh typ %v", got)
	}
	// A password sign-in carries no marker.
	if _, ok := claimsOf(t, e.tokens(clientCLI, cliRedirect, "").IDToken)[ichorauth.ClaimUpstream]; ok {
		t.Fatal("password token is marked")
	}
}

// The browser client's tokens are for ichor-ui.
func TestUpstreamSignInBrowserClient(t *testing.T) {
	e := newUpEnv(t, nil)
	f := e.begin(clientUI, uiRedirect)
	code := e.signedIn(e.callback(answer(f), f.cookie), uiRedirect)
	status, tr := e.token(codeForm(clientUI, uiRedirect, code, f.pkce))
	if status != http.StatusOK || claimsOf(t, tr.IDToken)["aud"] != ichorauth.AudienceUI {
		t.Fatalf("ui token: %d %q", status, tr.Error)
	}
}

func TestUpstreamCallbackRefuses(t *testing.T) {
	foreign, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	type c struct {
		name   string
		status int
		reason string // in the log
		break_ func(e *upEnv, f *flight, q url.Values) *http.Cookie
	}
	claim := func(k string, v any) func(*upEnv, *flight, url.Values) *http.Cookie {
		return func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.p.claims = map[string]any{k: v}
			return f.cookie
		}
	}
	links := func(m func(e *upEnv) map[oidcissuer.UpstreamLink][]string) func(*upEnv, *flight, url.Values) *http.Cookie {
		return func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.src.set(func(s *source) { s.links = m(e) })
			return f.cookie
		}
	}
	query := func(f2 func(url.Values)) func(*upEnv, *flight, url.Values) *http.Cookie {
		return func(_ *upEnv, f *flight, q url.Values) *http.Cookie { f2(q); return f.cookie }
	}
	cases := []c{
		{"wrong state", 400, "state mismatch", query(func(q url.Values) { q.Set(pState, "x") })},
		{"no state", 400, "state mismatch", query(func(q url.Values) { q.Del(pState) })},
		{"no code", 400, "no code", query(func(q url.Values) { q.Del(pCode) })},
		{"repeated parameter", 400, "malformed query", query(func(q url.Values) { q.Add(pCode, "b") })},
		{"other iss parameter", 400, "iss parameter", query(func(q url.Values) { q.Set(cIss, otherIssuer) })},
		{"provider error", 403, "provider answered an error", query(func(q url.Values) {
			q.Set("error", "access_denied")
			q.Set("error_description", "why-the-provider-said-no")
		})},
		{"no cookie", 400, "no state cookie", func(*upEnv, *flight, url.Values) *http.Cookie { return nil }},
		{"a ticket as cookie", 400, "state cookie invalid", func(_ *upEnv, f *flight, _ url.Values) *http.Cookie {
			return &http.Cookie{Name: cookie, Value: f.ticket}
		}},
		{"expired cookie", 400, "state cookie invalid", func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.clk.shift(10*time.Minute + time.Second)
			return f.cookie
		}},
		{"cookie of another provider", 400, whyChanged, func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			other := newProvider(e.t)
			other.nonce, other.challenge = e.p.nonce, e.p.challenge
			e.src.set(func(s *source) {
				s.cfg = &oidcissuer.UpstreamConfig{Name: "Other", IssuerURL: other.srv.URL, ClientID: upClient, CertificateAuthority: other.ca}
				s.links = map[oidcissuer.UpstreamLink][]string{{Issuer: other.srv.URL, Subject: upSub}: {userAlice}}
			})
			return f.cookie
		}},
		{whyRemoved, 400, whyChanged, func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.src.set(func(s *source) { s.cfg = nil })
			return f.cookie
		}},
		{"configuration unreadable", 502, "configuration unreadable", func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.src.set(func(s *source) { s.err = errors.New("boom") })
			return f.cookie
		}},
		{"users unreadable", 502, "users unreadable", func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.src.set(func(s *source) { s.linkErr = errors.New("boom") })
			return f.cookie
		}},
		{"token endpoint refuses", 502, "code exchange failed", func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.p.tokenStatus = http.StatusBadRequest
			return f.cookie
		}},
		{"wrong nonce", 502, "nonce mismatch", claim(pNonce, "other")},
		{"nonce absent", 502, "nonce mismatch", claim(pNonce, nil)},
		{"wrong audience", 502, whyIDToken, claim("aud", "someone-else")},
		{"wrong authorized party", 502, "azp mismatch", claim("azp", "someone-else")},
		{"wrong issuer", 502, whyIDToken, claim(cIss, otherIssuer)},
		{"expired ID token", 502, whyIDToken, claim("exp", time.Now().Add(-time.Minute).Unix())},
		{"empty subject", 502, "no usable sub", claim(cSub, "")},
		{"foreign key", 502, whyIDToken, func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.p.signKey = foreign
			return f.cookie
		}},
		{"disabled user", 403, "user not allowed", func(e *upEnv, f *flight, _ url.Values) *http.Cookie {
			e.dir.set(oidcissuer.User{Name: userAlice, Disabled: true, Upstream: &e.link}, "")
			return f.cookie
		}},
		{"no link", 403, whyNoLink, links(func(*upEnv) map[oidcissuer.UpstreamLink][]string { return nil })},
		{"two links", 403, whyNoLink, links(func(e *upEnv) map[oidcissuer.UpstreamLink][]string {
			return map[oidcissuer.UpstreamLink][]string{e.link: {userAlice, "bob"}}
		})},
		{"link of another issuer", 403, whyNoLink, links(func(*upEnv) map[oidcissuer.UpstreamLink][]string {
			return map[oidcissuer.UpstreamLink][]string{{Issuer: otherIssuer, Subject: upSub}: {userAlice}}
		})},
		{"subject differing in case", 403, whyNoLink, claim(cSub, strings.ToLower(upSub))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newUpEnv(t, nil)
			f := e.begin(clientCLI, cliRedirect)
			q := answer(f)
			ck := tc.break_(e, f, q)
			rec := e.callback(q, ck)
			e.refused(rec, tc.status, tc.reason)
		})
	}

	t.Run("replayed callback", func(t *testing.T) {
		e := newUpEnv(t, nil)
		f := e.begin(clientCLI, cliRedirect)
		e.signedIn(e.callback(answer(f), f.cookie), cliRedirect)
		e.refused(e.callback(answer(f), f.cookie), 400, "ticket already used")
	})
	t.Run("ticket spent by a password sign-in, after its own expiry", func(t *testing.T) {
		e := newUpEnv(t, nil)
		f := &flight{ticket: e.jsonTicket(clientCLI, cliRedirect, newPKCE())}
		e.clk.shift(4 * time.Minute)
		f.authz, f.cookie = e.started(e.startWith("application/json", f.ticket))
		e.p.nonce, e.p.challenge = f.authz.Query().Get(pNonce), f.authz.Query().Get(pChallenge)
		if rec := e.login(f.ticket, userAlice, "correct horse"); rec.Code != http.StatusOK {
			t.Fatalf("login: %d", rec.Code)
		}
		e.clk.shift(2 * time.Minute)
		// Another login prunes what has expired.
		if rec := e.login(e.jsonTicket(clientCLI, cliRedirect, newPKCE()), userAlice, "correct horse"); rec.Code != http.StatusOK {
			t.Fatalf("login: %d", rec.Code)
		}
		e.refused(e.callback(answer(f), f.cookie), 400, "ticket already used")
	})
}

// refused requires the HTML page with status, no redirect, a cleared cookie and reason in the log.
func (e *upEnv) refused(rec *httptest.ResponseRecorder, status int, reason string) {
	e.t.Helper()
	logs := e.log.String()
	if rec.Code != status || rec.Header().Get("Location") != "" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		e.t.Fatalf("status %d location %q body %s log %s", rec.Code, rec.Header().Get("Location"), rec.Body, logs)
	}
	if !cleared(rec) || rec.Header().Get("Cache-Control") != noStoreValue || !strings.Contains(rec.Body.String(), `href="/"`) {
		e.t.Fatalf("headers %v body %s", rec.Header(), rec.Body)
	}
	if !strings.Contains(logs, reason) {
		e.t.Fatalf("log lacks %q: %s", reason, logs)
	}
	for _, secret := range []string{"pcode-secret", "leaky-provider-body", "eyJ"} {
		if strings.Contains(logs, secret) || strings.Contains(rec.Body.String(), secret) {
			e.t.Fatalf("%q leaked: %s %s", secret, logs, rec.Body)
		}
	}
	if strings.Contains(rec.Body.String(), "why-the-provider-said-no") {
		e.t.Fatal("provider's description shown")
	}
}

func TestUnlinkedPageEscapes(t *testing.T) {
	e := newUpEnv(t, nil)
	e.src.set(func(s *source) { s.links = nil })
	e.p.claims = map[string]any{"name": "<script>alert(1)</script>", cSub: "s<b>"}
	f := e.begin(clientCLI, cliRedirect)
	rec := e.callback(answer(f), f.cookie)
	body := rec.Body.String()
	if rec.Code != 403 || strings.Contains(body, "<script>") || strings.Contains(body, "s<b>") ||
		!strings.Contains(body, "&lt;script&gt;") || !strings.Contains(body, "s&lt;b&gt;") {
		t.Fatalf("%d %s", rec.Code, body)
	}
}

func TestUpstreamStartNeedsJSON(t *testing.T) {
	e := newUpEnv(t, nil)
	ticket := e.jsonTicket(clientCLI, cliRedirect, newPKCE())
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data"} {
		if rec := e.startWith(ct, ticket); rec.Code != http.StatusUnsupportedMediaType || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%q: %d %v", ct, rec.Code, rec.Result().Cookies())
		}
	}
	for name, tk := range map[string]string{"not a JWS": "x", "a code": e.code(clientCLI, cliRedirect, "", newPKCE())} {
		if rec := e.startWith("application/json", tk); rec.Code != http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	body, _ := json.Marshal(map[string]string{pTicket: ticket, pUsername: userAlice})
	if rec := e.do(e.h, http.MethodPost, "/oidc/upstream/start", "application/json", string(body)); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field: %d", rec.Code)
	}
	e.clk.shift(ichorauth.DefaultTicketTTL + time.Second)
	if rec := e.startWith("application/json", ticket); rec.Code != http.StatusBadRequest {
		t.Errorf("expired ticket: %d", rec.Code)
	}
}

func TestUpstreamStartRefuses(t *testing.T) {
	big := func(e *upEnv) string {
		q := authQuery(clientCLI, cliRedirect, "openid "+strings.Repeat("x", 4000), newPKCE())
		return e.ticket(e.do(e.h, http.MethodGet, "/oidc/authorize?"+q.Encode(), "", ""))
	}
	small := func(e *upEnv) string { return e.jsonTicket(clientCLI, cliRedirect, newPKCE()) }
	for name, tc := range map[string]struct {
		status int
		ticket func(*upEnv) string
		break_ func(*upEnv)
	}{
		"oversized cookie": {400, big, func(*upEnv) {}},
		"not configured":   {400, small, func(e *upEnv) { e.src.set(func(s *source) { s.cfg = nil }) }},
		"unreadable":       {500, small, func(e *upEnv) { e.src.set(func(s *source) { s.err = errors.New("boom") }) }},
		"http authorization endpoint": {502, small, func(e *upEnv) {
			e.p.meta = map[string]any{mAuthz: "http://example.com/authorize"}
		}},
		"other issuer in discovery":   {502, small, func(e *upEnv) { e.p.meta = map[string]any{mIssuer: otherIssuer} }},
		"trailing slash in discovery": {502, small, func(e *upEnv) { e.p.meta = map[string]any{mIssuer: e.p.srv.URL + "/"} }},
		"bad CA":                      {502, small, func(e *upEnv) { e.src.set(func(s *source) { s.cfg.CertificateAuthority = "nonsense" }) }},
		"system roots":                {502, small, func(e *upEnv) { e.src.set(func(s *source) { s.cfg.CertificateAuthority = "" }) }},
	} {
		t.Run(name, func(t *testing.T) {
			e := newUpEnv(t, nil)
			ticket := tc.ticket(e)
			tc.break_(e)
			rec := e.startWith("application/json", ticket)
			var body map[string]string
			if rec.Code != tc.status || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body["error"] == "" || len(rec.Result().Cookies()) != 0 {
				t.Fatalf("%d %s %v log %s", rec.Code, rec.Body, rec.Result().Cookies(), e.log)
			}
		})
	}
}

func TestUpstreamProviderDownKeepsPasswordLogin(t *testing.T) {
	e := newUpEnv(t, nil)
	e.p.down = true
	if rec := e.startWith("application/json", e.jsonTicket(clientCLI, cliRedirect, newPKCE())); rec.Code != http.StatusBadGateway {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	e.tokens(clientCLI, cliRedirect, "")
	// The failure is not cached.
	e.p.mu.Lock()
	e.p.down = false
	e.p.mu.Unlock()
	e.upTokens()
}

func TestUpstreamRefusesOtherHosts(t *testing.T) {
	for _, member := range []string{mToken, mJWKS} {
		t.Run(member, func(t *testing.T) {
			e := newUpEnv(t, nil)
			other := newProvider(t)
			e.p.meta = map[string]any{member: other.srv.URL + map[string]string{mToken: pathToken, mJWKS: pathJWKS}[member]}
			f := e.begin(clientCLI, cliRedirect)
			other.nonce, other.challenge, other.key = e.p.nonce, e.p.challenge, e.p.key
			e.src.set(func(s *source) { s.cfg.CertificateAuthority = e.p.ca + other.ca })
			rec := e.callback(answer(f), f.cookie)
			u, _ := url.Parse(other.srv.URL)
			if rec.Code != 502 || !strings.Contains(e.log.String(), u.Host) || len(other.host) != 0 {
				t.Fatalf("%d, %d requests, log %s", rec.Code, len(other.host), e.log)
			}
		})
	}
	for _, path := range []string{pathDiscovery, pathToken, pathJWKS} {
		t.Run("redirect of "+path, func(t *testing.T) {
			e := newUpEnv(t, nil)
			e.p.redirect = path
			if path == pathDiscovery {
				rec := e.startWith("application/json", e.jsonTicket(clientCLI, cliRedirect, newPKCE()))
				if rec.Code != 502 || !strings.Contains(e.log.String(), "redirects are not followed") {
					t.Fatalf("%d %s", rec.Code, e.log)
				}
				return
			}
			f := e.begin(clientCLI, cliRedirect)
			if rec := e.callback(answer(f), f.cookie); rec.Code != 502 || !strings.Contains(e.log.String(), "redirects are not followed") {
				t.Fatalf("%d %s", rec.Code, e.log)
			}
		})
	}
	t.Run("http endpoint", func(t *testing.T) {
		e := newUpEnv(t, nil)
		e.p.meta = map[string]any{mToken: "http://" + strings.TrimPrefix(e.p.srv.URL, "https://") + pathToken}
		f := e.begin(clientCLI, cliRedirect)
		if rec := e.callback(answer(f), f.cookie); rec.Code != 502 || !strings.Contains(e.log.String(), "not https") {
			t.Fatalf("%d %s", rec.Code, e.log)
		}
	})
}

func TestUpstreamAdditionalHosts(t *testing.T) {
	e := newUpEnv(t, nil)
	other := newProvider(t)
	e.p.meta = map[string]any{mToken: other.srv.URL + pathToken, mJWKS: other.srv.URL + pathJWKS}
	e.src.set(func(s *source) {
		s.cfg.CertificateAuthority = e.p.ca + other.ca
		s.cfg.AdditionalHosts = []string{strings.TrimPrefix(other.srv.URL, "https://")}
	})
	f := e.begin(clientCLI, cliRedirect)
	other.nonce, other.challenge, other.key = e.p.nonce, e.p.challenge, e.p.key
	other.claims = map[string]any{cIss: e.p.srv.URL}
	e.signedIn(e.callback(answer(f), f.cookie), cliRedirect)
}

func TestUpstreamAddressKeepsHostAndSNI(t *testing.T) {
	e := newUpEnv(t, nil)
	// httptest's certificate names example.com; the issuer's host resolves nowhere useful.
	issuer := "https://example.com:8443"
	// A proxy every request of the default transport would go through. (HTTPS_PROXY is read once per process.)
	def := http.DefaultTransport
	proxied := def.(*http.Transport).Clone()
	proxied.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse("http://127.0.0.1:1") }
	http.DefaultTransport = proxied
	t.Cleanup(func() { http.DefaultTransport = def })
	e.p.meta = map[string]any{mIssuer: issuer, mAuthz: issuer + "/authorize", mToken: issuer + pathToken, mJWKS: issuer + pathJWKS}
	e.p.claims = map[string]any{cIss: issuer}
	e.src.set(func(s *source) {
		s.cfg.IssuerURL, s.cfg.Address = issuer, strings.TrimPrefix(e.p.srv.URL, "https://")
		s.links = map[oidcissuer.UpstreamLink][]string{{Issuer: issuer, Subject: upSub}: {userAlice}}
	})
	f := e.begin(clientCLI, cliRedirect)
	e.signedIn(e.callback(answer(f), f.cookie), cliRedirect)
	if len(e.p.host) < 3 {
		t.Fatalf("requests %v", e.p.host)
	}
	for i, h := range e.p.host {
		if h != "example.com:8443" || e.p.sni[i] != "example.com" {
			t.Errorf("Host %q SNI %q", h, e.p.sni[i])
		}
	}
}

func TestUpstreamClientAuth(t *testing.T) {
	const secret = "s3cret:/&" //nolint:gosec // test value
	for name, tc := range map[string]struct {
		secret  string
		methods any
		header  bool
	}{
		"no secret": {"", []string{basicAuth}, false},
		"absent":    {secret, nil, true},
		"basic":     {secret, []string{basicAuth}, true},
		"both":      {secret, []string{"client_secret_post", basicAuth}, true},
		"post only": {secret, []string{"client_secret_post"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newUpEnv(t, nil)
			e.p.meta = map[string]any{"token_endpoint_auth_methods_supported": tc.methods}
			e.src.set(func(s *source) { s.cfg.ClientSecret = tc.secret })
			e.upTokens()
			form, auth := e.p.lastForm, e.p.lastAuth
			req := &http.Request{Header: http.Header{"Authorization": {auth}}}
			u, pw, ok := req.BasicAuth()
			if tc.header {
				got, _ := url.QueryUnescape(pw)
				if !ok || u != upClient || got != tc.secret || form.Has("client_secret") {
					t.Fatalf("auth %q form %v", auth, form)
				}
			} else if auth != "" || form.Get(pClientID) != upClient || form.Get("client_secret") != tc.secret {
				t.Fatalf("auth %q form %v", auth, form)
			}
			if form.Get("code_verifier") == "" || form.Get(pRedirect) != externalURL+"/oidc/upstream/callback" {
				t.Fatalf("form %v", form)
			}
			if tc.secret != "" && strings.Contains(e.log.String(), tc.secret) {
				t.Fatal("secret logged")
			}
		})
	}
}

func TestUpstreamRefresh(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*upEnv)
		status int
		err    string
	}{
		"ok": {func(*upEnv) {}, 200, ""},
		"link removed": {func(e *upEnv) {
			e.dir.set(oidcissuer.User{Name: userAlice}, "")
		}, 400, codeInvalidGrant},
		"link changed": {func(e *upEnv) {
			e.dir.set(oidcissuer.User{Name: userAlice, Upstream: &oidcissuer.UpstreamLink{Issuer: e.link.Issuer, Subject: "other"}}, "")
		}, 400, codeInvalidGrant},
		whyChanged: {func(e *upEnv) {
			e.src.set(func(s *source) { s.cfg.IssuerURL = otherIssuer })
		}, 400, codeInvalidGrant},
		whyRemoved:          {func(e *upEnv) { e.src.set(func(s *source) { s.cfg = nil }) }, 400, codeInvalidGrant},
		"config unreadable": {func(e *upEnv) { e.src.set(func(s *source) { s.err = errors.New("boom") }) }, 500, "server_error"},
	} {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{}
			e := newUpEnv(t, func(c *oidcissuer.Config) { c.Refresh = store })
			tr := e.upTokens()
			e.src.mu.Lock()
			good := *e.src.cfg
			e.src.mu.Unlock()
			tc.change(e)
			status, next := e.token(refreshForm(clientCLI, tr.RefreshToken, ""))
			if status != tc.status || next.Error != tc.err {
				t.Fatalf("%d %q", status, next.Error)
			}
			if tc.status == 200 {
				if claimsOf(t, next.IDToken)[ichorauth.ClaimUpstream] != true || jwsPart(t, next.RefreshToken, 0)["typ"] != ichorauth.TypUpstreamRefresh {
					t.Fatal("the rotated tokens lost the mark")
				}
				return
			}
			if store.rotations != 0 {
				t.Fatal("the family was touched")
			}
			if tc.status == 500 {
				e.src.set(func(s *source) { s.err, s.cfg = nil, &good })
				if status, next = e.token(refreshForm(clientCLI, tr.RefreshToken, "")); status != 200 {
					t.Fatalf("same token afterwards: %d %q", status, next.Error)
				}
			}
		})
	}
}

func TestUpstreamRevoke(t *testing.T) {
	store := &fakeStore{}
	e := newUpEnv(t, func(c *oidcissuer.Config) { c.Refresh = store })
	tr := e.upTokens()
	rec := e.do(e.h, http.MethodPost, "/oidc/revoke", "application/x-www-form-urlencoded",
		url.Values{"token": {tr.RefreshToken}, pClientID: {clientCLI}}.Encode())
	if rec.Code != 200 || store.revocations != 1 {
		t.Fatalf("%d, %d revocations", rec.Code, store.revocations)
	}
}

func TestUpstreamMustChangeUserGetsKubeToken(t *testing.T) {
	e := newUpEnv(t, nil)
	e.dir.set(oidcissuer.User{Name: userAlice, MustChange: true, Upstream: &e.link}, "correct horse")
	tr := e.upTokens()
	if claimsOf(t, tr.IDToken)["aud"] != audKube {
		t.Fatal("no kube token")
	}
	if status, next := e.token(refreshForm(clientCLI, tr.RefreshToken, "")); status != 200 {
		t.Fatalf("refresh: %d %q", status, next.Error)
	}
	// The password session of the same user is still held back.
	p := newPKCE()
	if status, _ := e.token(codeForm(clientCLI, cliRedirect, e.code(clientCLI, cliRedirect, "", p), p)); status != http.StatusForbidden {
		t.Fatalf("password session: %d", status)
	}
}

func TestUpstreamProviderFollowsTheConfiguration(t *testing.T) {
	e := newUpEnv(t, nil)
	e.upTokens()
	e.src.set(func(s *source) { s.cfg.ClientSecret = "added-later" })
	e.upTokens()
	if e.p.lastAuth == "" {
		t.Fatal("the provider of the old configuration was kept")
	}
}

// go-oidc puts the provider's whole answer into its error, and anybody can start a sign-in.
func TestUpstreamErrorsAreLoggedShort(t *testing.T) {
	e := newUpEnv(t, nil)
	e.p.down = true
	e.startWith("application/json", e.jsonTicket(clientCLI, cliRedirect, newPKCE()))
	if got := e.log.String(); !strings.Contains(got, "provider unavailable") || len(got) > 2000 {
		t.Fatalf("logged %d bytes", len(got))
	}
}

// Between the callback and the token request the link can go.
func TestUpstreamCodeNeedsTheLink(t *testing.T) {
	for name, change := range map[string]func(*upEnv){
		"link removed": func(e *upEnv) { e.dir.set(oidcissuer.User{Name: userAlice}, "") },
		whyRemoved:     func(e *upEnv) { e.src.set(func(s *source) { s.cfg = nil }) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newUpEnv(t, nil)
			f := e.begin(clientCLI, cliRedirect)
			code := e.signedIn(e.callback(answer(f), f.cookie), cliRedirect)
			change(e)
			if status, tr := e.token(codeForm(clientCLI, cliRedirect, code, f.pkce)); status != 400 || tr.Error != codeInvalidGrant {
				t.Fatalf("%d %q", status, tr.Error)
			}
		})
	}
}

// Two sign-ins started from one ticket: the second state outlives the first, the spent ticket must too.
func TestUpstreamTicketStaysSpent(t *testing.T) {
	e := newUpEnv(t, nil)
	first := e.begin(clientCLI, cliRedirect)
	e.clk.shift(ichorauth.DefaultTicketTTL - time.Minute)
	authz, c := e.started(e.startWith("application/json", first.ticket))
	second := &flight{ticket: first.ticket, authz: authz, cookie: c}
	e.signedIn(e.callback(answer(first), first.cookie), cliRedirect)
	e.clk.shift(8 * time.Minute)
	e.upTokens() // a sign-in prunes the spent tickets
	e.p.nonce, e.p.challenge = authz.Query().Get(pNonce), authz.Query().Get(pChallenge)
	e.refused(e.callback(answer(second), second.cookie), http.StatusBadRequest, "ticket already used")
}

// A provider that moves its endpoints is discovered again within the hour.
func TestUpstreamIsDiscoveredAgain(t *testing.T) {
	e := newUpEnv(t, nil)
	e.upTokens()
	e.p.mu.Lock()
	e.p.meta = map[string]any{mAuthz: e.p.srv.URL + "/moved/authorize"}
	e.p.mu.Unlock()
	if f := e.begin(clientCLI, cliRedirect); f.authz.Path != "/authorize" {
		t.Fatalf("discovered at every sign-in: %s", f.authz.Path)
	}
	e.clk.shift(time.Hour)
	if f := e.begin(clientCLI, cliRedirect); f.authz.Path != "/moved/authorize" {
		t.Fatalf("still at %s", f.authz.Path)
	}
}

func TestUpstreamAnswersAreBounded(t *testing.T) {
	e := newUpEnv(t, nil)
	e.p.meta = map[string]any{"padding": strings.Repeat("x", 1<<20)}
	rec := e.startWith("application/json", e.jsonTicket(clientCLI, cliRedirect, newPKCE()))
	if rec.Code != http.StatusBadGateway || !strings.Contains(e.log.String(), "request body too large") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestUpstreamEndpointsAreRateLimited(t *testing.T) {
	e := newUpEnv(t, nil)
	// A frozen clock, so that no token is added back while the burst runs.
	for name, do := range map[string]func() *httptest.ResponseRecorder{
		"start":    func() *httptest.ResponseRecorder { return e.startWith("text/plain", "") },
		"callback": func() *httptest.ResponseRecorder { return e.callback(url.Values{}, nil) },
	} {
		var last *httptest.ResponseRecorder
		for range 200 {
			if last = do(); last.Code == http.StatusTooManyRequests {
				break
			}
		}
		if last.Code != http.StatusTooManyRequests || (name == "callback" && !cleared(last)) {
			t.Errorf("%s: %d %v", name, last.Code, last.Header())
		}
	}
}

// A replica with no upstream source refuses the session of one that had it, and has no endpoints.
func TestUpstreamOff(t *testing.T) {
	e := newUpEnv(t, nil)
	tr := e.upTokens()
	off := newEnvWith(t, externalURL, "", func(c *oidcissuer.Config) { c.Keys = e.keys })
	off.dir.set(oidcissuer.User{Name: userAlice, Upstream: &e.link}, "")
	if status, next := off.token(refreshForm(clientCLI, tr.RefreshToken, "")); status != 400 || next.Error != codeInvalidGrant {
		t.Fatalf("%d %q", status, next.Error)
	}
	if rec := off.do(off.h, http.MethodPost, "/oidc/upstream/start", "application/json", "{}"); rec.Code != 404 {
		t.Fatalf("start: %d", rec.Code)
	}
}

// fakeStore counts what reaches the refresh store.
type fakeStore struct {
	mu                     sync.Mutex
	rotations, revocations int
}

func (*fakeStore) Start(context.Context, string, string, string, time.Time) error { return nil }

func (s *fakeStore) Rotate(context.Context, string, string, string, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rotations++
	return nil
}

func (s *fakeStore) Revoke(context.Context, string, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revocations++
	return nil
}
