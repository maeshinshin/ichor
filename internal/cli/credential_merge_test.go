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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/maeshinshin/ichor/internal/credentials"
)

// certKubeconfig and certTalosconfig are credentials signed by bundle, valid for ttl.
func certKubeconfig(t *testing.T, bundle *secrets.Bundle, server string, ttl time.Duration) []byte {
	t.Helper()

	src, err := credentials.NewSources(bundle, nil)
	if err != nil {
		t.Fatal(err)
	}

	src.TTL = ttl

	out, err := src.Kubeconfig(credentials.ServerConfig("demo", server))
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func certTalosconfig(t *testing.T, bundle *secrets.Bundle, name string, ttl time.Duration, reader bool) []byte {
	t.Helper()

	src, err := credentials.NewSources(bundle, nil)
	if err != nil {
		t.Fatal(err)
	}

	src.TTL, src.Reader = ttl, reader

	out, err := src.Talosconfig(name, []string{credEndpoint})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func mustLoadTalos(t *testing.T, path string) *clientconfig.Config {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	cfg, err := clientconfig.FromBytes(data)
	if err != nil {
		t.Fatal(err)
	}

	return cfg
}

func mustRead(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestMergeKubeconfig_RenewalReplacesInPlace(t *testing.T) {
	bundle := newTestBundle(t)
	target := filepath.Join(t.TempDir(), "config")

	if _, err := mergeKubeconfig(target, []string{target}, certKubeconfig(t, bundle, credServer, time.Hour), "demo"); err != nil {
		t.Fatal(err)
	}

	cfg := mustLoad(t, target)
	cfg.Contexts[mergedDemo].Namespace = "mine"

	if err := clientcmd.WriteToFile(*cfg, target); err != nil {
		t.Fatal(err)
	}

	newer := certKubeconfig(t, bundle, credServer, 2*time.Hour)

	name, err := mergeKubeconfig(target, []string{target}, newer, "demo")
	if err != nil || name != mergedDemo {
		t.Fatalf("mergeKubeconfig = %q, %v", name, err)
	}

	got := mustLoad(t, target)
	want, _ := clientcmd.Load(newer)

	if len(got.Contexts) != 1 || len(got.AuthInfos) != 1 || got.Contexts[mergedDemo].Namespace != "mine" ||
		string(got.AuthInfos[mergedDemo].ClientCertificateData) != string(want.AuthInfos[credentials.KubeAdminCommonName].ClientCertificateData) {
		t.Fatalf("not replaced in place: %d contexts", len(got.Contexts))
	}
}

func TestMergeKubeconfig_ShorterLivedDoesNotReplace(t *testing.T) {
	bundle := newTestBundle(t)
	target := filepath.Join(t.TempDir(), "config")

	if _, err := mergeKubeconfig(target, []string{target}, certKubeconfig(t, bundle, credServer, 2*time.Hour), "demo"); err != nil {
		t.Fatal(err)
	}

	kept := mustLoad(t, target).AuthInfos[mergedDemo].ClientKeyData

	name, err := mergeKubeconfig(target, []string{target}, certKubeconfig(t, bundle, credServer, time.Hour), "demo")
	if err != nil || name != "admin@demo-1" {
		t.Fatalf("mergeKubeconfig = %q, %v", name, err)
	}

	if string(mustLoad(t, target).AuthInfos[mergedDemo].ClientKeyData) != string(kept) {
		t.Fatal("the longer-lived key was replaced")
	}
}

func TestMergeKubeconfig_IdenticalMergeDoesNotRewrite(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config")
	kc := adminKubeconfig(t, "demo", credServer)

	if _, err := mergeKubeconfig(target, []string{target}, kc, "demo"); err != nil {
		t.Fatal(err)
	}

	before := mustRead(t, target) + "# kept\n"
	if err := os.WriteFile(target, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := mergeKubeconfig(target, []string{target}, kc, "demo"); err != nil {
		t.Fatal(err)
	}

	if mustRead(t, target) != before {
		t.Fatal("an identical merge rewrote the file")
	}
}

// `create kubeconfig` keeps the names of the file it was given.
func TestMergeKubeconfig_KeepsIncomingNames(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config")

	for i, server := range []string{credServer, "https://10.0.0.2:6443"} {
		in := clientcmdapi.NewConfig()
		in.Clusters["demo"] = &clientcmdapi.Cluster{Server: server}
		in.AuthInfos["alice"] = &clientcmdapi.AuthInfo{Exec: &clientcmdapi.ExecConfig{
			Command: "ichor", Args: []string{server}, APIVersion: "client.authentication.k8s.io/v1",
		}}
		in.Contexts["demo"] = &clientcmdapi.Context{Cluster: "demo", AuthInfo: "alice"}
		in.CurrentContext = "demo"

		data, err := clientcmd.Write(*in)
		if err != nil {
			t.Fatal(err)
		}

		name, err := mergeKubeconfig(target, []string{target}, data, "")
		if want := []string{"demo", "demo-1"}[i]; err != nil || name != want {
			t.Fatalf("mergeKubeconfig = %q, %v; want %q", name, err, want)
		}
	}

	cfg := mustLoad(t, target)
	if cfg.AuthInfos["alice"] == nil || cfg.AuthInfos["alice-1"] == nil || cfg.Contexts["demo-1"].AuthInfo != "alice-1" {
		t.Fatalf("names wrong: %+v", cfg.Contexts)
	}
}

func talosMerge(t *testing.T, target string, data []byte, name string) string {
	t.Helper()

	got, err := mergeTalosconfig(target, data, name)
	if err != nil {
		t.Fatal(err)
	}

	return got
}

func TestMergeTalosconfig(t *testing.T) {
	bundle := newTestBundle(t)
	target := filepath.Join(t.TempDir(), "newdir", "config")

	talosMerge(t, target, certTalosconfig(t, newFreshTestBundle(t), "other", time.Hour, false), "other")

	first := certTalosconfig(t, bundle, "demo", 2*time.Hour, false)
	if got := talosMerge(t, target, first, "demo"); got != "demo" {
		t.Fatalf("context = %q", got)
	}

	// A repeated merge is a no-op.
	before := mustRead(t, target)
	talosMerge(t, target, first, "demo")

	if mustRead(t, target) != before {
		t.Fatal("an identical merge rewrote the file")
	}

	// A shorter-lived one gets a suffix; the same for a different cluster of the same name.
	if got := talosMerge(t, target, certTalosconfig(t, bundle, "demo", time.Hour, false), "demo"); got != "demo-1" {
		t.Fatalf("shorter-lived: context = %q", got)
	}

	if got := talosMerge(t, target, certTalosconfig(t, newFreshTestBundle(t), "demo", 9*time.Hour, false), "demo"); got != "demo-2" {
		t.Fatalf("other CA: context = %q", got)
	}

	// Another role is another credential.
	if got := talosMerge(t, target, certTalosconfig(t, bundle, "demo", 9*time.Hour, true), "demo"); got != "demo-3" {
		t.Fatalf("reader: context = %q", got)
	}

	// A renewal of the reader replaces the reader, not the admin, and keeps the user's nodes.
	cfg := mustLoadTalos(t, target)
	cfg.Contexts["demo-3"].Nodes = []string{"10.0.0.7"}
	admin := cfg.Contexts["demo"].Key

	if err := cfg.Save(target); err != nil {
		t.Fatal(err)
	}

	newer := certTalosconfig(t, bundle, "demo", 10*time.Hour, true)
	if got := talosMerge(t, target, newer, "demo"); got != "demo-3" {
		t.Fatalf("renewal: context = %q", got)
	}

	cfg = mustLoadTalos(t, target)
	want, _ := clientconfig.FromBytes(newer)

	if len(cfg.Contexts) != 5 || cfg.Context != "demo-3" || cfg.Contexts["other"] == nil || cfg.Contexts["demo"].Key != admin ||
		cfg.Contexts["demo-3"].Key != want.Contexts["demo"].Key || len(cfg.Contexts["demo-3"].Nodes) != 1 {
		t.Fatalf("wrong: %d contexts, current %q", len(cfg.Contexts), cfg.Context)
	}
}

func TestMergeTalosconfig_UnparsableTargetIsUntouched(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(target, []byte("contexts: secretvalue"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := mergeTalosconfig(target, certTalosconfig(t, newTestBundle(t), "demo", time.Hour, false), "demo")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v", err)
	}

	if mustRead(t, target) != "contexts: secretvalue" {
		t.Fatal("target changed")
	}
}
