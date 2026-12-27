/*
Copyright 2026 maeshinshin.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package cli

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

const (
	testIssuerHost  = "ichor.example.com"
	testAltHost     = "alt.example.com"
	testLoopback    = "127.0.0.1"
	testConnectHost = "ui.example.com"
	testConnectAddr = "192.0.2.1:8443"
	testConnectIPv6 = "2001:db8::1"
)

type issuerCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newIssuerCert(t *testing.T, tmpl, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	if parent == nil {
		parent, parentKey = tmpl, key
	}

	tmpl.SerialNumber, tmpl.NotBefore, tmpl.NotAfter = big.NewInt(1), time.Now().Add(-time.Hour), time.Now().Add(time.Hour)

	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}

	return der, key
}

func newIssuerCA(t *testing.T) issuerCA {
	t.Helper()

	der, key := newIssuerCert(t, &x509.Certificate{
		Subject: pkix.Name{CommonName: "ca"}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}, nil, nil)

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	return issuerCA{cert: cert, key: key}
}

func (ca issuerCA) file(t *testing.T) string {
	t.Helper()

	p := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: testPEMCert, Bytes: ca.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	return p
}

// server starts a TLS server whose certificate ca signed for name only; it answers "Host SNI".
func (ca issuerCA) server(t *testing.T, name string, lis net.Listener, h http.HandlerFunc) *httptest.Server {
	t.Helper()

	tmpl := &x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(name); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{name}
	}

	der, key := newIssuerCert(t, tmpl, ca.cert, ca.key)

	if h == nil {
		h = func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Host+" "+r.TLS.ServerName) }
	}

	srv := httptest.NewUnstartedServer(h)
	if lis != nil {
		_ = srv.Listener.Close()
		srv.Listener = lis
	}

	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	return srv
}

// useSystemRoot makes ca the only "system" root.
func useSystemRoot(t *testing.T, ca issuerCA) {
	t.Helper()

	old := systemCertPool
	t.Cleanup(func() { systemCertPool = old })

	systemCertPool = func() (*x509.CertPool, error) {
		p := x509.NewCertPool()
		p.AddCert(ca.cert)

		return p, nil
	}
}

func get(t *testing.T, hc *http.Client, url string) (string, error) {
	t.Helper()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := cmp.Or(hc, http.DefaultClient).Do(req)
	if err != nil {
		return "", err
	}

	defer func() { _ = resp.Body.Close() }()

	b, err := io.ReadAll(resp.Body)

	return string(b), err
}

func TestIssuerClientConnectToCertificates(t *testing.T) {
	public, private := newIssuerCA(t), newIssuerCA(t)
	useSystemRoot(t, public)

	for _, tc := range []struct {
		name       string
		signer     issuerCA
		certFor    string
		caFile     bool
		serverName string
		ok         bool
	}{
		{"issuer host, system root", public, testIssuerHost, false, "", true},
		{"issuer host, system root, with --ca-file", public, testIssuerHost, true, "", true},
		{"issuer host, --ca-file", private, testIssuerHost, true, "", true},
		{"HOST, --ca-file", private, testLoopback, true, "", true},
		{"--tls-server-name, --ca-file", private, testAltHost, true, testAltHost, true},
		{"HOST, system root that is not in --ca-file", public, testLoopback, true, "", false},
		{"--tls-server-name, system root that is not in --ca-file", public, testAltHost, true, testAltHost, false},
		{"--tls-server-name, no --ca-file", public, testAltHost, false, testAltHost, false},
		{"HOST while --tls-server-name names another", private, testLoopback, true, testAltHost, false},
		{"other name, no --ca-file", public, testAltHost, false, "", false},
		{"HOST, no --ca-file", public, testLoopback, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := tc.signer.server(t, tc.certFor, nil, nil)

			caFile := ""
			if tc.caFile {
				caFile = private.file(t)
			}

			hc, err := issuerHTTPClient("https://"+testIssuerHost, caFile, srv.Listener.Addr().String(), tc.serverName)
			if err != nil {
				t.Fatal(err)
			}

			body, err := get(t, hc, "https://"+testIssuerHost+"/x")

			switch {
			case tc.ok && err != nil:
				t.Fatalf("refused: %v", err)
			case !tc.ok && err == nil:
				t.Fatalf("accepted: %s", body)
			}

			if !tc.ok {
				return
			}

			// The Host header is always the issuer's; the SNI is the name that was verified (none for an IP).
			want := testIssuerHost + " " + tc.certFor
			if tc.certFor == testLoopback {
				want = testIssuerHost + " "
			}

			if body != want {
				t.Errorf("Host and SNI = %q, want %q", body, want)
			}
		})
	}
}

func TestIssuerClientTLSServerNameWithoutConnectTo(t *testing.T) {
	public, private := newIssuerCA(t), newIssuerCA(t)
	useSystemRoot(t, public)

	for _, tc := range []struct {
		name   string
		signer issuerCA
		caFile bool
		ok     bool
	}{
		{"--ca-file", private, true, true},
		{"system root that is not in --ca-file", public, true, false},
		{"no --ca-file", public, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := tc.signer.server(t, testAltHost, nil, nil)

			caFile := ""
			if tc.caFile {
				caFile = private.file(t)
			}

			hc, err := issuerHTTPClient(srv.URL, caFile, "", testAltHost)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := get(t, hc, srv.URL); (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestIssuerClientRefusesOtherRequests(t *testing.T) {
	public := newIssuerCA(t)
	useSystemRoot(t, public)

	var hits []string

	srv := public.server(t, testIssuerHost, nil, func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Host+r.URL.Path)

		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://other.example.com/x", http.StatusFound)
		}
	})

	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")

	hc, err := issuerHTTPClient("https://"+testIssuerHost+":8443", "", srv.Listener.Addr().String(), "")
	if err != nil {
		t.Fatal(err)
	}

	if rt, ok := hc.Transport.(issuerOnly); !ok || rt.base.Proxy != nil {
		t.Error("the transport must use no proxy")
	}

	for _, u := range []string{
		"https://other.example.com:8443/x", "https://" + testIssuerHost + "/x",
		"http://" + testIssuerHost + ":8443/x", "https://" + testIssuerHost + ":8443/redirect",
	} {
		if _, err := get(t, hc, u); err == nil {
			t.Errorf("%s was not refused", u)
		}
	}

	if _, err := get(t, hc, "https://ICHOR.example.com:8443/y"); err != nil {
		t.Errorf("the issuer's own host: %v", err)
	}

	if len(hits) != 2 {
		t.Errorf("server saw %v, want the redirect and /y only", hits)
	}
}

func TestConnectAddr(t *testing.T) {
	for _, tc := range []struct{ in, addr, host string }{
		{testConnectHost, testConnectHost + ":8443", testConnectHost},
		{testConnectHost + ":443", testConnectHost + ":443", testConnectHost},
		{"192.0.2.1", testConnectAddr, "192.0.2.1"},
		{"[2001:db8::1]", "[2001:db8::1]:8443", testConnectIPv6},
		{"[2001:db8::1]:443", "[2001:db8::1]:443", testConnectIPv6},
		{testConnectIPv6, "", ""},
		{"https://ui.example.com", "", ""},
		{"ui.example.com/x", "", ""},
		{"ui.example.com:", "", ""},
		{"ui.example.com:0", "", ""},
		{":443", "", ""},
		{"a b", "", ""},
	} {
		addr, host, err := connectAddr(tc.in, "8443")
		if (err != nil) != (tc.addr == "") || (err == nil && (addr != tc.addr || host != tc.host)) {
			t.Errorf("connectAddr(%q) = %q, %q, %v", tc.in, addr, host, err)
		}
	}
}

func TestIssuerClientIPv6(t *testing.T) {
	lis, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback")
	}

	private := newIssuerCA(t)
	private.server(t, "::1", lis, nil)

	hc, err := issuerHTTPClient("https://"+testIssuerHost, private.file(t), lis.Addr().String(), "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := get(t, hc, "https://"+testIssuerHost); err != nil {
		t.Fatal(err)
	}
}

func TestIssuerClientRefusesPlainHTTPIssuer(t *testing.T) {
	for _, tc := range []struct{ connectTo, serverName string }{{testLoopback, ""}, {"", testAltHost}} {
		if _, err := issuerHTTPClient("http://localhost:8080", "", tc.connectTo, tc.serverName); err == nil {
			t.Errorf("%+v: an http issuer must be refused", tc)
		}
	}

	if hc, err := issuerHTTPClient("http://localhost:8080", "", "", ""); err != nil || hc != nil {
		t.Errorf("neither flag: %v %v", hc, err)
	}
}

func TestIssuerFlags(t *testing.T) {
	for _, c := range []*cobra.Command{
		authLoginCmd, authTokenCmd, authLogoutCmd, authWhoamiCmd, createKubeconfigCmd,
		getUsersCmd, describeUserCmd, createUserCmd, editUserCmd, deleteUserCmd, userSetPasswordCmd, userRevokeCmd,
	} {
		for _, name := range []string{"connect-to", "tls-server-name", "ca-file"} {
			if c.Flag(name) == nil {
				t.Errorf("%s has no --%s", c.CommandPath(), name)
			}
		}
	}

	if getNodesCmd.Flag("connect-to") == nil {
		t.Error("the API commands have no --connect-to")
	}
}

func TestConnectToEnvAndCacheKey(t *testing.T) {
	old, oldAPI := authOpts, apiOpts
	t.Cleanup(func() { authOpts, apiOpts = old, oldAPI })
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ICHOR_CONNECT_TO", testConnectAddr)

	c, api := &cobra.Command{}, &cobra.Command{}
	addAuthFlags(c.Flags())
	addAPIFlags(api)

	if got := c.Flag("connect-to").DefValue; got != testConnectAddr {
		t.Errorf("auth --connect-to default = %q", got)
	}

	if got := api.PersistentFlags().Lookup("connect-to"); got == nil || got.DefValue != testConnectAddr {
		t.Errorf("API --connect-to default = %v", got)
	}

	authOpts.issuer = "https://" + testIssuerHost

	with, err := newAuthFlowFor(c, uiAudience, false)
	if err != nil {
		t.Fatal(err)
	}

	authOpts.connectTo = ""

	without, err := newAuthFlowFor(c, uiAudience, false)
	if err != nil {
		t.Fatal(err)
	}

	if with.key() != without.key() || with.HTTP == nil || without.HTTP != nil {
		t.Errorf("keys %q %q, clients %v %v", with.key(), without.key(), with.HTTP, without.HTTP)
	}
}

func TestUIBearerTokenConnectsTo(t *testing.T) {
	public := newIssuerCA(t)
	useSystemRoot(t, public)
	t.Setenv("HOME", t.TempDir())

	var hits []string

	srv := public.server(t, testIssuerHost, nil, func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Host+r.URL.Path)

		http.NotFound(w, r)
	})

	dir, err := authCacheDir()
	if err != nil {
		t.Fatal(err)
	}

	iss := "https://" + testIssuerHost
	e := &authCacheEntry{Issuer: iss, ClientID: defaultAuthClient, Audience: uiAudience, RefreshToken: "r"}

	if err := saveAuthCache(dir, authCacheKey(iss, defaultAuthClient, uiAudience), e); err != nil {
		t.Fatal(err)
	}

	var cfg authConfig
	if err := json.Unmarshal([]byte(`{"enabled":true,"providers":[{"id":"ichor","issuer":"`+iss+`"}]}`), &cfg); err != nil {
		t.Fatal(err)
	}

	_, err = uiBearerToken(context.Background(), cfg, "", srv.Listener.Addr().String(), io.Discard)
	if err == nil {
		t.Fatal("the fake issuer offers no discovery document")
	}

	if len(hits) != 1 || hits[0] != testIssuerHost+"/.well-known/openid-configuration" {
		t.Errorf("server saw %v (err %v)", hits, err)
	}

	// Another provider's issuer is not ichor-ui: it is dialled as usual.
	hits = nil
	cfg.Providers[0].ID = "external"

	_, _ = uiBearerToken(context.Background(), cfg, "", srv.Listener.Addr().String(), io.Discard)

	if len(hits) != 0 {
		t.Errorf("--connect-to was used for another provider: %v", hits)
	}
}
