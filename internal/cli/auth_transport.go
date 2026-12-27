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
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"
)

// connectToEnv names the environment variable behind --connect-to.
const connectToEnv = "ICHOR_CONNECT_TO"

const issuerDialTimeout = 30 * time.Second

// systemCertPool is the seam tests replace.
var systemCertPool = x509.SystemCertPool

func addConnectToFlag(fs *pflag.FlagSet, p *string) {
	fs.StringVar(p, "connect-to", os.Getenv(connectToEnv),
		"HOST[:PORT] the CLI dials for its own requests to the issuer, instead of the issuer URL's (the browser still opens the issuer URL); "+
			"the default port is the issuer's; no HTTP proxy is used (env "+connectToEnv+")")
}

// issuerHTTPClient returns the client for the CLI's requests to issuer. With neither connectTo nor serverName it is
// authHTTPClient's. Otherwise it dials connectTo (else the issuer's own address) without a proxy, and accepts a
// certificate that is valid for the issuer's host, or, verified against caFile ONLY, for serverName (else the host
// of connectTo): the refresh token goes over this connection, and a public certificate for another name proves
// nothing about ichor-ui.
func issuerHTTPClient(issuer, caFile, connectTo, serverName string) (*http.Client, error) {
	if connectTo == "" && serverName == "" {
		return authHTTPClient(caFile)
	}

	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != schemeHTTPS || u.Hostname() == "" {
		return nil, fmt.Errorf("--connect-to and --tls-server-name need an https issuer, not %q", issuer)
	}

	port := cmp.Or(u.Port(), "443")
	addr, other := net.JoinHostPort(u.Hostname(), port), serverName

	if connectTo != "" {
		var host string
		if addr, host, err = connectAddr(connectTo, port); err != nil {
			return nil, err
		}

		other = cmp.Or(serverName, host)
	}

	roots, err := systemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}

	var own *x509.CertPool

	if caFile != "" {
		pemData, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("reading --ca-file: %w", err)
		}

		own = x509.NewCertPool()
		if !own.AppendCertsFromPEM(pemData) {
			return nil, fmt.Errorf("--ca-file %s holds no PEM certificate", caFile)
		}

		roots.AppendCertsFromPEM(pemData)
	}

	dial := func(ctx context.Context, network string, pool *x509.CertPool, name string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, issuerDialTimeout)
		defer cancel()

		d := tls.Dialer{Config: &tls.Config{RootCAs: pool, ServerName: name, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}}

		return d.DialContext(ctx, network, addr)
	}

	tr := http.DefaultTransport.(*http.Transport).Clone() //nolint:errcheck,forcetypeassert // the default transport is an *http.Transport
	tr.Proxy = nil
	tr.DialTLSContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		conn, err := dial(ctx, network, roots, u.Hostname())

		if _, bad := errors.AsType[*tls.CertificateVerificationError](err); !bad || own == nil {
			return conn, err
		}

		conn, second := dial(ctx, network, own, cmp.Or(other, u.Hostname()))
		if second != nil {
			return nil, fmt.Errorf("%w; checked against --ca-file only, for %s: %w", err, cmp.Or(other, u.Hostname()), second)
		}

		return conn, nil
	}

	return &http.Client{Transport: issuerOnly{base: tr, host: u.Hostname(), port: port}}, nil
}

// issuerOnly refuses every request that is not https to the issuer: the transport below dials one address for
// whatever host it is asked for.
type issuerOnly struct {
	base       *http.Transport
	host, port string
}

func (i issuerOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != schemeHTTPS || !strings.EqualFold(r.URL.Hostname(), i.host) || cmp.Or(r.URL.Port(), "443") != i.port {
		if r.Body != nil {
			_ = r.Body.Close()
		}

		return nil, fmt.Errorf("refusing a request to %s://%s: only https to the issuer %s is sent", r.URL.Scheme, r.URL.Host, net.JoinHostPort(i.host, i.port))
	}

	return i.base.RoundTrip(r)
}

// connectAddr splits --connect-to (HOST[:PORT], IPv6 in brackets) into the address to dial and HOST.
func connectAddr(connectTo, defaultPort string) (addr, host string, err error) {
	host, port, err := net.SplitHostPort(connectTo)
	if err != nil {
		host, port, err = net.SplitHostPort(connectTo + ":" + defaultPort)
	}

	if n, perr := strconv.ParseUint(port, 10, 16); err != nil || host == "" || strings.ContainsAny(host, "/ ") || perr != nil || n == 0 {
		return "", "", fmt.Errorf("--connect-to %q is not HOST[:PORT] (write an IPv6 address in brackets)", connectTo)
	}

	return net.JoinHostPort(host, port), host, nil
}
