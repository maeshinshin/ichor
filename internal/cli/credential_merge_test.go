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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/internal/credentials"
)

// certKubeconfig and certTalosconfig are credentials signed by bundle, valid for ttl.
func certKubeconfig(t *testing.T, bundle *secrets.Bundle, ttl time.Duration) []byte {
	t.Helper()

	src, err := credentials.NewSources(bundle, nil)
	if err != nil {
		t.Fatal(err)
	}

	src.TTL = ttl

	out, err := src.Kubeconfig(credentials.ServerConfig(tuiCluster, credServer))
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

const (
	mergedDemo1   = "admin@demo-1"
	readerContext = "demo-3"
)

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

	if _, err := mergeKubeconfig(target, []string{target}, certKubeconfig(t, bundle, time.Hour), tuiCluster); err != nil {
		t.Fatal(err)
	}

	cfg := mustLoad(t, target)
	cfg.Contexts[mergedDemo].Namespace = "kept-namespace"

	if err := clientcmd.WriteToFile(*cfg, target); err != nil {
		t.Fatal(err)
	}

	newer := certKubeconfig(t, bundle, 2*time.Hour)

	name, err := mergeKubeconfig(target, []string{target}, newer, tuiCluster)
	if err != nil || name != mergedDemo {
		t.Fatalf("mergeKubeconfig = %q, %v", name, err)
	}

	got := mustLoad(t, target)
	want, _ := clientcmd.Load(newer)

	if len(got.Contexts) != 1 || len(got.AuthInfos) != 1 || got.Contexts[mergedDemo].Namespace != "kept-namespace" ||
		string(got.AuthInfos[mergedDemo].ClientCertificateData) != string(want.AuthInfos[credentials.KubeAdminCommonName].ClientCertificateData) {
		t.Fatalf("not replaced in place: %d contexts", len(got.Contexts))
	}
}

func TestMergeKubeconfig_ShorterLivedDoesNotReplace(t *testing.T) {
	bundle := newTestBundle(t)
	target := filepath.Join(t.TempDir(), "config")

	if _, err := mergeKubeconfig(target, []string{target}, certKubeconfig(t, bundle, 2*time.Hour), tuiCluster); err != nil {
		t.Fatal(err)
	}

	kept := mustLoad(t, target).AuthInfos[mergedDemo].ClientKeyData

	name, err := mergeKubeconfig(target, []string{target}, certKubeconfig(t, bundle, time.Hour), tuiCluster)
	if err != nil || name != mergedDemo1 {
		t.Fatalf("mergeKubeconfig = %q, %v", name, err)
	}

	if string(mustLoad(t, target).AuthInfos[mergedDemo].ClientKeyData) != string(kept) {
		t.Fatal("the longer-lived key was replaced")
	}
}

func TestMergeKubeconfig_IdenticalMergeDoesNotRewrite(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config")
	kc := adminKubeconfig(t, tuiCluster, credServer)

	if _, err := mergeKubeconfig(target, []string{target}, kc, tuiCluster); err != nil {
		t.Fatal(err)
	}

	before := mustRead(t, target) + "# kept\n"
	if err := os.WriteFile(target, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := mergeKubeconfig(target, []string{target}, kc, tuiCluster); err != nil {
		t.Fatal(err)
	}

	if mustRead(t, target) != before {
		t.Fatal("an identical merge rewrote the file")
	}
}

// `create kubeconfig` keeps the names of the file it was given.
func TestMergeKubeconfig_KeepsIncomingNames(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config")

	for i, server := range []string{credServer, cp2URL} {
		in := clientcmdapi.NewConfig()
		in.Clusters[tuiCluster] = &clientcmdapi.Cluster{Server: server}
		in.AuthInfos["alice"] = &clientcmdapi.AuthInfo{Exec: &clientcmdapi.ExecConfig{
			Command: appNameIchor, Args: []string{server}, APIVersion: "client.authentication.k8s.io/v1",
		}}
		in.Contexts[tuiCluster] = &clientcmdapi.Context{Cluster: tuiCluster, AuthInfo: "alice"}
		in.CurrentContext = tuiCluster

		data, err := clientcmd.Write(*in)
		if err != nil {
			t.Fatal(err)
		}

		name, err := mergeKubeconfig(target, []string{target}, data, "")
		if want := []string{tuiCluster, "demo-1"}[i]; err != nil || name != want {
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

	first := certTalosconfig(t, bundle, tuiCluster, 2*time.Hour, false)
	if got := talosMerge(t, target, first, tuiCluster); got != tuiCluster {
		t.Fatalf("context = %q", got)
	}

	// A repeated merge is a no-op.
	before := mustRead(t, target)
	talosMerge(t, target, first, tuiCluster)

	if mustRead(t, target) != before {
		t.Fatal("an identical merge rewrote the file")
	}

	// A shorter-lived one gets a suffix; the same for a different cluster of the same name.
	if got := talosMerge(t, target, certTalosconfig(t, bundle, tuiCluster, time.Hour, false), tuiCluster); got != "demo-1" {
		t.Fatalf("shorter-lived: context = %q", got)
	}

	if got := talosMerge(t, target, certTalosconfig(t, newFreshTestBundle(t), tuiCluster, 9*time.Hour, false), tuiCluster); got != "demo-2" {
		t.Fatalf("other CA: context = %q", got)
	}

	// Another role is another credential.
	if got := talosMerge(t, target, certTalosconfig(t, bundle, tuiCluster, 9*time.Hour, true), tuiCluster); got != readerContext {
		t.Fatalf("reader: context = %q", got)
	}

	// A renewal of the reader replaces the reader, not the admin, and keeps the user's nodes.
	cfg := mustLoadTalos(t, target)
	cfg.Contexts[readerContext].Nodes = []string{"10.0.0.7"}
	admin := cfg.Contexts[tuiCluster].Key

	if err := cfg.Save(target); err != nil {
		t.Fatal(err)
	}

	newer := certTalosconfig(t, bundle, tuiCluster, 10*time.Hour, true)
	if got := talosMerge(t, target, newer, tuiCluster); got != readerContext {
		t.Fatalf("renewal: context = %q", got)
	}

	cfg = mustLoadTalos(t, target)
	want, _ := clientconfig.FromBytes(newer)

	if len(cfg.Contexts) != 5 || cfg.Context != readerContext || cfg.Contexts["other"] == nil || cfg.Contexts[tuiCluster].Key != admin ||
		cfg.Contexts[readerContext].Key != want.Contexts[tuiCluster].Key || len(cfg.Contexts[readerContext].Nodes) != 1 {
		t.Fatalf("wrong: %d contexts, current %q", len(cfg.Contexts), cfg.Context)
	}
}

func TestMergeTalosconfig_UnparsableTargetIsUntouched(t *testing.T) {
	target := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(target, []byte("contexts: secretvalue"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := mergeTalosconfig(target, certTalosconfig(t, newTestBundle(t), tuiCluster, time.Hour, false), tuiCluster)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v", err)
	}

	if mustRead(t, target) != "contexts: secretvalue" {
		t.Fatal("target changed")
	}
}

// tempUserFiles points HOME, KUBECONFIG and TALOSCONFIG at temp paths, so that no test reaches the real
// files, and returns the two targets.
func tempUserFiles(t *testing.T) (home, kube, talos string) {
	t.Helper()

	home = withTempHome(t)
	kube, talos = filepath.Join(home, "user-kubeconfig"), filepath.Join(home, "user-talosconfig")
	t.Setenv("KUBECONFIG", kube)
	t.Setenv("TALOSCONFIG", talos)

	return home, kube, talos
}

func TestCreateCredentialsMerge(t *testing.T) {
	_, kube, talos := tempUserFiles(t)
	f := newCredFixture(t, false, "")

	if err := os.WriteFile(kube, []byte(mustRead(t, f.kubePath)), 0o600); err != nil {
		t.Fatal(err)
	}

	talosMerge(t, talos, certTalosconfig(t, newFreshTestBundle(t), "other", time.Hour, false), "other")

	req := f.request()
	req.KubeconfigIn, req.TalosconfigIn, req.Merge = "", "", true

	// A second run with a later certificate renews the entries instead of adding some.
	for _, ttl := range []time.Duration{time.Hour, 2 * time.Hour} {
		req.TTL = ttl

		files, err := writeCredentials(context.Background(), f.k8s, req)
		if err != nil {
			t.Fatal(err)
		}

		if files.Kubeconfig != kube || files.Talosconfig != talos {
			t.Fatalf("files = %+v", files)
		}
	}

	k := mustLoad(t, kube)
	if len(k.Contexts) != 2 || k.Contexts[credContext] == nil || k.CurrentContext != "admin@"+f.name || k.Clusters[f.name] == nil {
		t.Fatalf("kubeconfig: current %q, %d contexts", k.CurrentContext, len(k.Contexts))
	}

	tc := mustLoadTalos(t, talos)
	if len(tc.Contexts) != 2 || tc.Context != f.name || tc.Contexts["other"] == nil {
		t.Fatalf("talosconfig: current %q, %d contexts", tc.Context, len(tc.Contexts))
	}

	for _, p := range []string{kube + credentialsSuffix, talos + credentialsSuffix} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was written", p)
		}
	}
}

func TestCreateTalosconfigMerge(t *testing.T) {
	_, _, talos := tempUserFiles(t)
	f := newCredFixture(t, false, "")

	talosMerge(t, talos, certTalosconfig(t, newFreshTestBundle(t), "other", time.Hour, false), "other")

	var seen []ichorv1alpha1.TalosCredentialRequest

	req := f.readerRequest()
	req.TalosconfigIn, req.Merge = "", true

	for _, ttl := range []time.Duration{time.Hour, 2 * time.Hour} {
		req.TTL = ttl

		out, _, err := writeReaderTalosconfig(context.Background(), controllerStub(t, f, "", &seen), req)
		if err != nil || out != talos {
			t.Fatalf("out = %q, %v", out, err)
		}
	}

	tc := mustLoadTalos(t, talos)
	if len(tc.Contexts) != 2 || tc.Context != f.name || tc.Contexts["other"] == nil {
		t.Fatalf("talosconfig: current %q, %d contexts", tc.Context, len(tc.Contexts))
	}

	if _, err := os.Stat(talos + readerSuffix); err == nil {
		t.Error("a separate file was written")
	}
}

func TestCreateKubeconfigMerge(t *testing.T) {
	_, kube, _ := tempUserFiles(t)
	t.Chdir(t.TempDir())

	if err := os.WriteFile(kube, adminKubeconfig(t, "other", "https://10.0.0.9:6443"), 0o600); err != nil {
		t.Fatal(err)
	}

	fake := &fakeUserService{kubeconfig: string(adminKubeconfig(t, "c1", credServer))}
	sess := &uiSession{Users: newUserClient(t, fake), Issuer: testUIURL, Entry: &authCacheEntry{}}

	var stdout, stderr bytes.Buffer
	if err := runAuthKubeconfig(context.Background(), sess, "", "", "", "", true, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}

	cfg := mustLoad(t, kube)
	if len(cfg.Contexts) != 2 || cfg.CurrentContext != "admin@c1" || cfg.Clusters["c1"] == nil {
		t.Fatalf("kubeconfig: current %q, %d contexts", cfg.CurrentContext, len(cfg.Contexts))
	}

	if _, err := os.Stat("ichor-c1.kubeconfig"); err == nil {
		t.Error("a separate file was written")
	}
}

func TestMergeFlagExcludesOutputFlags(t *testing.T) {
	for _, tc := range []struct {
		cmd   *cobra.Command
		other string
	}{
		{createCredentialsCmd, "kubeconfig-out"},
		{createCredentialsCmd, "talosconfig-out"},
		{createCredentialsCmd, "acknowledge"},
		{createTalosconfigCmd, "out"},
		{createKubeconfigCmd, "out"},
	} {
		for _, name := range []string{"merge", tc.other} {
			if err := tc.cmd.Flags().Set(name, "true"); err != nil {
				t.Fatalf("%s --%s: %v", tc.cmd.Name(), name, err)
			}
		}

		if err := tc.cmd.ValidateFlagGroups(); err == nil {
			t.Errorf("%s accepts --merge with --%s", tc.cmd.Name(), tc.other)
		}

		for _, name := range []string{"merge", tc.other} {
			f := tc.cmd.Flags().Lookup(name)
			_ = f.Value.Set(f.DefValue)
			f.Changed = false
		}
	}
}
