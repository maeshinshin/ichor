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
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestRunInit_SavesAdminTalosconfig(t *testing.T) {
	home := withTempHome(t)
	t.Setenv("KUBECONFIG", filepath.Join(home, "user-kubeconfig"))
	t.Setenv("TALOSCONFIG", filepath.Join(home, "user-talosconfig"))

	deps, _, _ := newFakeInitDeps(t, fake.NewClientBuilder().WithScheme(newTestScheme(t)).Build())
	opts := validInitOptions()

	if err := runInit(context.Background(), opts, deps); err != nil {
		t.Fatalf("runInit: %v", err)
	}

	out := deps.Stderr.(*bytes.Buffer).String()
	for _, want := range []string{
		"~/.ichor/clusters/" + testInitClusterName + "/talosconfig", "ichor move credentials " + testInitClusterName,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	path := filepath.Join(home, ".ichor", "clusters", testInitClusterName, "talosconfig")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := clientconfig.FromBytes(data)
	if err != nil {
		t.Fatal(err)
	}

	c := cfg.Contexts[testInitClusterName]
	if cfg.Context != testInitClusterName || c == nil || len(c.Endpoints) != 1 || c.Endpoints[0] != opts.NodeEndpoint {
		t.Fatalf("talosconfig wrong: context %q, %d contexts", cfg.Context, len(cfg.Contexts))
	}

	if org := talosCertOrganization(t, c); org != "os:admin" {
		t.Fatalf("role = %q, want os:admin", org)
	}

	if runtime.GOOS != osWindows {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, %v; want 0600", fi, err)
		}
	}
}

func talosCertOrganization(t *testing.T, c *clientconfig.Context) string {
	t.Helper()

	raw, err := base64.StdEncoding.DecodeString(c.Crt)
	if err != nil {
		t.Fatal(err)
	}

	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("not a PEM certificate")
	}

	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	return strings.Join(cert.Subject.Organization, ",")
}
