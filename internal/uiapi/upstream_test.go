package uiapi

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	pb "github.com/maeshinshin/ichor/gen/go/ichor/v1alpha1"
	"github.com/maeshinshin/ichor/gen/go/ichor/v1alpha1/ichorv1alpha1connect"
	"github.com/maeshinshin/ichor/internal/oidcissuer"
	"github.com/maeshinshin/ichor/pkg/ichorauth"
)

const (
	upIssuer  = "https://idp.example.com"
	upSubject = "Sub-1"
	ownURL    = "https://ichor.example.com"
)

func upCluster(enabled bool, url string, up *ichorv1alpha1.TalosClusterUpstreamIssuer) *ichorv1alpha1.TalosCluster {
	c := &ichorv1alpha1.TalosCluster{Namespace: usersNS, Name: "c"}
	c.Spec.Authentication = &ichorv1alpha1.TalosClusterAuthentication{
		Ichor: &ichorv1alpha1.TalosClusterIchorIssuer{Enabled: enabled, URL: url, Upstream: up},
	}

	return c
}

func upProvider() *ichorv1alpha1.TalosClusterUpstreamIssuer {
	return &ichorv1alpha1.TalosClusterUpstreamIssuer{
		Name: "Example", IssuerURL: upIssuer, ClientID: "cid", Address: "idp.ns.svc:443",
		AdditionalHosts: []string{"keys.example.com"}, CertificateAuthority: "PEM",
	}
}

func upReader(s *Server) *UpstreamReader {
	return &UpstreamReader{Reader: s.Client, Namespace: usersNS, ExternalURL: ownURL}
}

func linked(name, issuer, sub string) *ichorv1alpha1.IchorUser {
	u := newUser(name, false, "viewer")
	u.Spec.Upstream = &ichorv1alpha1.IchorUserUpstream{IssuerURL: issuer, Subject: sub}

	return u
}

func TestUpstreamReaderConfig(t *testing.T) {
	secret := &corev1.Secret{
		Namespace: usersNS, Name: ichorauth.UpstreamSecretName,
		Data: map[string][]byte{ichorauth.UpstreamSecretKey: []byte("s3cret\n")},
	}
	ctx := context.Background()

	got, err := upReader(userServer(t, true, upCluster(true, ownURL+"/", upProvider()), secret)).Upstream(ctx)
	if err != nil || got == nil {
		t.Fatal(got, err)
	}

	want := oidcissuer.UpstreamConfig{
		Name: "Example", IssuerURL: upIssuer, ClientID: "cid", ClientSecret: "s3cret", Address: "idp.ns.svc:443",
		CertificateAuthority: "PEM", AdditionalHosts: []string{"keys.example.com"},
	}
	if got.Name != want.Name || got.IssuerURL != want.IssuerURL || got.ClientID != want.ClientID || got.ClientSecret != want.ClientSecret ||
		got.Address != want.Address || got.CertificateAuthority != want.CertificateAuthority || !slices.Equal(got.AdditionalHosts, want.AdditionalHosts) {
		t.Errorf("config = %+v", got)
	}

	if got, err := upReader(userServer(t, true, upCluster(true, ownURL, upProvider()))).Upstream(ctx); err != nil || got == nil || got.ClientSecret != "" {
		t.Errorf("without the Secret: %+v %v", got, err)
	}

	for name, c := range map[string]*ichorv1alpha1.TalosCluster{
		"disabled":    upCluster(false, ownURL, upProvider()),
		"another url": upCluster(true, "https://other.example.com", upProvider()),
		"no upstream": upCluster(true, ownURL, nil),
	} {
		if got, err := upReader(userServer(t, true, c)).Upstream(ctx); err != nil || got != nil {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

func TestUpstreamReaderCachesForTenSecondsButNoFailure(t *testing.T) {
	s := userServer(t, true, upCluster(true, ownURL, upProvider()))
	r := upReader(s)
	now := time.Now()
	r.Now = func() time.Time { return now }
	ctx := context.Background()

	broken := &failingReader{Reader: s.Client, err: errors.New("boom")}
	r.Reader = broken

	if _, err := r.Upstream(ctx); err == nil {
		t.Fatal("unreadable configuration answered")
	}

	broken.err = nil

	if got, err := r.Upstream(ctx); err != nil || got == nil {
		t.Fatal("the failure was cached", got, err)
	}

	if err := s.Client.Delete(ctx, upCluster(true, ownURL, nil)); err != nil {
		t.Fatal(err)
	}

	now = now.Add(UserCacheTTL - time.Second)

	if got, _ := r.Upstream(ctx); got == nil {
		t.Error("not cached")
	}

	now = now.Add(2 * time.Second)

	if got, _ := r.Upstream(ctx); got != nil {
		t.Error("cached past the TTL")
	}
}

type failingReader struct {
	client.Reader
	err error
}

func (f *failingReader) List(ctx context.Context, l client.ObjectList, o ...client.ListOption) error {
	if f.err != nil {
		return f.err
	}

	return f.Reader.List(ctx, l, o...)
}

func TestUpstreamLinkedUser(t *testing.T) {
	r := upReader(userServer(t, true, linked(userAlice, upIssuer, upSubject), linked("bob", upIssuer, "two"),
		linked("carol", upIssuer, "two"), linked("dave", "https://other.example.com", "three"), newUser("erin", false)))
	ctx := context.Background()

	if name, err := r.LinkedUser(ctx, oidcissuer.UpstreamLink{Issuer: upIssuer, Subject: upSubject}); err != nil || name != userAlice {
		t.Fatal(name, err)
	}

	for name, sub := range map[string]string{"unknown": "nobody", "two links": "two", "other issuer": "three", "case": "sub-1", "empty": ""} {
		if got, err := r.LinkedUser(ctx, oidcissuer.UpstreamLink{Issuer: upIssuer, Subject: sub}); !errors.Is(err, oidcissuer.ErrUserNotFound) {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

func upBackend(s *Server) *IssuerBackend {
	return &IssuerBackend{Users: s.Users.Cache, Reader: s.Client, Writer: s.Client, Namespace: usersNS, Settings: s.Users}
}

func TestIssuerLookupUserReturnsTheLink(t *testing.T) {
	b := upBackend(userServer(t, true, linked(userAlice, upIssuer, upSubject), newUser("bob", false)))

	u, err := b.LookupUser(context.Background(), userAlice)
	if err != nil || u.Upstream == nil || *u.Upstream != (oidcissuer.UpstreamLink{Issuer: upIssuer, Subject: upSubject}) {
		t.Fatal(u.Upstream, err)
	}

	if u, err := b.LookupUser(context.Background(), "bob"); err != nil || u.Upstream != nil {
		t.Fatal(u.Upstream, err)
	}
}

func TestStartCreatesEntryWithoutHash(t *testing.T) {
	s := userServer(t, true, linked(userAlice, upIssuer, upSubject))
	b := upBackend(s)
	ctx := context.Background()

	if err := b.Rotate(ctx, userAlice, "f1", "j1", "j2"); !errors.Is(err, oidcissuer.ErrRefreshReused) {
		t.Fatal("rotate without an entry:", err)
	}

	if err := b.Revoke(ctx, userAlice, "f1"); err != nil {
		t.Fatal(err)
	}

	if _, found, err := s.readCredential(ctx, userAlice); found || err != nil {
		t.Fatal("only Start creates the entry", err)
	}

	if err := b.Start(ctx, userAlice, "f1", "j1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	cred, _ := readStored(t, s)
	if cred.Hash != "" || !cred.NotBefore.IsZero() || cred.MustChange || cred.Families["f1"].JTI != "j1" {
		t.Fatalf("entry = %+v", cred)
	}

	if err := b.Rotate(ctx, userAlice, "f1", "j1", "j2"); err != nil {
		t.Fatal(err)
	}
}

func TestStartKeepsAnUnreadableEntry(t *testing.T) {
	s := userServer(t, true, linked(userAlice, upIssuer, upSubject))
	ctx := context.Background()

	var sec corev1.Secret
	if err := s.Client.Get(ctx, types.NamespacedName{Namespace: usersNS, Name: ichorauth.CredentialsSecretName}, &sec); err != nil {
		t.Fatal(err)
	}

	sec.Data = map[string][]byte{userAlice: []byte(`{"v":99}`)}
	if err := s.Client.Update(ctx, &sec); err != nil {
		t.Fatal(err)
	}

	if err := upBackend(s).Start(ctx, userAlice, "f1", "j1", time.Now().Add(time.Hour)); err == nil {
		t.Fatal("an unreadable entry was overwritten")
	}

	if err := s.Client.Get(ctx, client.ObjectKeyFromObject(&sec), &sec); err != nil || string(sec.Data[userAlice]) != `{"v":99}` {
		t.Fatal(string(sec.Data[userAlice]), err)
	}
}

func TestPasswordLoginRefusedForEmptyHash(t *testing.T) {
	s := userServer(t, true, linked(userAlice, upIssuer, upSubject))
	b := upBackend(s)

	if err := b.Start(context.Background(), userAlice, "f1", "j1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	for _, pw := range []string{"", strongPass} {
		if ok, err := b.VerifyPassword(context.Background(), userAlice, pw); ok || err != nil {
			t.Errorf("%q: %v %v", pw, ok, err)
		}
	}
}

func TestRevokeSessionsWithoutPassword(t *testing.T) {
	s := userServer(t, true, linked(userAlice, upIssuer, upSubject))
	b := upBackend(s)
	ctx := context.Background()

	if err := b.Start(ctx, userAlice, "f1", "j1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if _, err := s.RevokeSessions(ichorCtx(userRoot), connect.NewRequest(&pb.RevokeSessionsRequest{Name: userAlice})); err != nil {
		t.Fatal(err)
	}

	cred, _ := readStored(t, s)
	if len(cred.Families) != 0 || cred.NotBefore.IsZero() || cred.Hash != "" {
		t.Fatalf("%+v", cred)
	}
}

// fakeLocalUp is fakeLocal whose tokens carry the upstream mark.
type fakeLocalUp struct{ fakeLocal }

func (f fakeLocalUp) Verify(ctx context.Context, raw string) (TokenInfo, error) {
	i, err := f.fakeLocal.Verify(ctx, raw)
	i.Upstream = true

	return i, err
}

func upIdentity(t *testing.T, s *Server, v LocalVerifier) context.Context {
	t.Helper()

	a := (*Authenticator)(nil).WithLocal("https://i", v, s.Users.Cache)

	id, err := a.Authenticate(context.Background(), "Bearer e30."+b64(`{"iss":"https://i"}`)+".t")
	if err != nil {
		t.Fatal(err)
	}

	return ContextWithIdentity(context.Background(), id)
}

func TestUpstreamSessionCannotForcePasswordChange(t *testing.T) {
	s := userServer(t, true, linked(userAlice, upIssuer, upSubject))
	if err := s.setCredential(context.Background(), userAlice, strongPass, true); err != nil {
		t.Fatal(err)
	}

	ctx := upIdentity(t, s, fakeLocalUp{fakeLocal{"t": userAlice}})
	req := &pb.ChangeOwnPasswordRequest{NewPassword: strongPass2}

	if _, err := s.ChangeOwnPassword(ctx, connect.NewRequest(req)); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatal(err)
	}

	if cred, _ := readStored(t, s); !pwMatches(strongPass, cred.Hash) {
		t.Fatal("password changed without the current one")
	}

	req.OldPassword = strongPass
	if _, err := s.ChangeOwnPassword(ctx, connect.NewRequest(req)); err != nil {
		t.Fatal(err)
	}
}

func TestUpstreamSessionIsNotHeldBackByMustChange(t *testing.T) {
	s := userServer(t, true, linked(userAlice, upIssuer, upSubject))
	if err := s.setCredential(context.Background(), userAlice, strongPass, true); err != nil {
		t.Fatal(err)
	}

	a := (*Authenticator)(nil).WithLocal("https://i", fakeLocalUp{fakeLocal{"t": userAlice}}, s.Users.Cache)
	tok := "Bearer e30." + b64(`{"iss":"https://i"}`) + ".t"

	if _, err := (authInterceptor{a: a}).auth(context.Background(), tok, ichorv1alpha1connect.UserServiceGetMyKubeconfigProcedure); err != nil {
		t.Fatal(err)
	}

	id, err := a.Authenticate(context.Background(), tok)
	if err != nil || id.MustChange || !id.Upstream {
		t.Fatalf("%+v %v", id, err)
	}

	resp, err := s.WhoAmI(ContextWithIdentity(context.Background(), id), connect.NewRequest(&pb.WhoAmIRequest{}))
	if err != nil || resp.Msg.GetMustChangePassword() {
		t.Fatal(resp, err)
	}
}

// The entry of a user who only signs in through the upstream provider holds an empty hash.
func TestWhoAmIWithoutPassword(t *testing.T) {
	s := userServer(t, true, newUser(userAlice, false, "viewer"))
	if err := upBackend(s).Start(context.Background(), userAlice, "f1", "j1", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	resp, err := s.WhoAmI(ichorCtx(userAlice), connect.NewRequest(&pb.WhoAmIRequest{}))
	if err != nil || resp.Msg.GetPasswordSet() {
		t.Fatal(resp, err)
	}
}

func TestUpdateUserUpstream(t *testing.T) {
	s := userServer(t, true, upCluster(true, ownURL, upProvider()), newUser(userRoot, false, adminRole), newUser(userAlice, false, "viewer"))
	s.Users.Upstream = upReader(s)
	update := func(sub *string) (*pb.User, error) {
		resp, err := s.UpdateUser(ichorCtx(userRoot), connect.NewRequest(&pb.UpdateUserRequest{Name: userAlice, Roles: []string{"viewer"}, UpstreamSubject: sub}))
		if err != nil {
			return nil, err
		}

		return resp.Msg.GetUser(), nil
	}

	sub, empty := upSubject, ""

	u, err := update(&sub)
	if err != nil || u.GetUpstreamSubject() != sub || u.GetUpstreamIssuer() != upIssuer {
		t.Fatal(u, err)
	}

	if u, err = update(nil); err != nil || u.GetUpstreamSubject() != sub {
		t.Fatal("unset must keep the link", u, err)
	}

	if u, err = update(&empty); err != nil || u.GetUpstreamSubject() != "" || u.GetUpstreamIssuer() != "" {
		t.Fatal(u, err)
	}

	s.Users.Upstream = nil

	if _, err := update(&sub); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatal(err)
	}

	s.Users.Upstream = upReader(userServer(t, true))

	if _, err := update(&sub); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatal("no provider configured:", err)
	}

	// Removing needs no provider.
	if _, err := update(&empty); err != nil {
		t.Fatal(err)
	}
}

func TestKubeconfigConnectTo(t *testing.T) {
	plain, err := buildKubeconfig("c1", "https://10.0.0.5:6443", "", []byte("CA"), userAlice, ownURL, "", "", "")
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(plain), "connect-to") || strings.Contains(string(plain), "tls-server-name") {
		t.Errorf("not asked for:\n%s", plain)
	}

	with, err := buildKubeconfig("c1", "https://10.0.0.5:6443", "", []byte("CA"), userAlice, ownURL, "", "[fd00::1]:8443", "ui.example.com")
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"- --connect-to\n", "[fd00::1]:8443", "- --tls-server-name\n", "- ui.example.com"} {
		if !strings.Contains(string(with), want) {
			t.Errorf("lacks %q:\n%s", want, with)
		}
	}

	s := userServer(t, true, newUser(userAlice, false, "viewer"))

	for name, req := range map[string]*pb.GetMyKubeconfigRequest{
		"connect_to control":   {ConnectTo: "host\n:1"},
		"connect_to long":      {ConnectTo: strings.Repeat("a", maxCAFileLen+1)},
		"server name control":  {TlsServerName: "a\x00"},
		"server name too long": {TlsServerName: strings.Repeat("a", maxCAFileLen+1)},
	} {
		if _, err := s.GetMyKubeconfig(ichorCtx(userAlice), connect.NewRequest(req)); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
}
