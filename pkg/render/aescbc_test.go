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

package render

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/server/options/encryptionconfig"
	"k8s.io/apiserver/pkg/storage/value"
)

// An AES-CBC-only bundle also lists its key under secretbox, so that what a render before machinery
// v1.14.6 had written stays readable.
func TestAESCBCOnlyBundleProviders(t *testing.T) {
	long := base64.StdEncoding.EncodeToString(make([]byte, 32))
	short := base64.StdEncoding.EncodeToString(make([]byte, 16))
	box := testBundle(t).Secrets.SecretboxEncryptionSecret

	for name, tc := range map[string]struct {
		aescbc, secretbox string
		want              []string
	}{
		"aescbc only, 32 bytes": {long, "", []string{"aescbc:" + long, long}},
		"aescbc only, 16 bytes": {short, "", []string{"aescbc:" + short}},
		"both":                  {long, box, []string{box, "aescbc:" + long}},
		"secretbox only":        {"", box, []string{box}},
	} {
		bundle := *testBundle(t)
		secs := *bundle.Secrets
		secs.AESCBCEncryptionSecret, secs.SecretboxEncryptionSecret = tc.aescbc, tc.secretbox
		bundle.Secrets = &secs

		cfg, err := BuildConfig(testCluster("true"), testMachine("node-cp", roleControlPlane, nil), &bundle, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if got := secretboxProviders(t, cfg); !slices.Equal(got, tc.want) {
			t.Errorf("%s: providers = %v, want %v", name, got, tc.want)
		}
	}
}

// What kube-apiserver wrote under the earlier render (secretbox, key1) decrypts under this one, which
// writes with aescbc.
func TestAESCBCOnlyBundleReadsEarlierSecrets(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString(make([]byte, 32))
	bundle := *testBundle(t)
	secs := *bundle.Secrets
	secs.AESCBCEncryptionSecret, secs.SecretboxEncryptionSecret = secret, ""
	bundle.Secrets = &secs

	cfg, err := BuildConfig(testCluster("true"), testMachine("node-cp", roleControlPlane, nil), &bundle, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	earlier := transformer(t, map[string]any{"resources": []any{map[string]any{
		"resources": []any{"secrets"},
		"providers": []any{map[string]any{"secretbox": map[string]any{
			"keys": []any{map[string]any{"name": "key1", "secret": secret}},
		}}},
	}}})
	now := transformer(t, cfg.K8sEtcdEncryptionConfig().EtcdEncryptionConfig())
	at := value.DefaultContext("/registry/secrets/default/a")

	stored, err := earlier.TransformToStorage(t.Context(), []byte(secret), at)
	if err != nil {
		t.Fatal(err)
	}

	if got, _, err := now.TransformFromStorage(t.Context(), stored, at); err != nil || string(got) != secret {
		t.Fatalf("read = %q, %v", got, err)
	}
}

// transformer is kube-apiserver's Secrets transformer for an EncryptionConfiguration.
func transformer(t *testing.T, obj map[string]any) value.Transformer {
	t.Helper()

	doc := map[string]any{"apiVersion": "apiserver.config.k8s.io/v1", "kind": "EncryptionConfiguration"}
	maps.Copy(doc, obj)

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "encryption.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := encryptionconfig.LoadEncryptionConfig(t.Context(), path, false, "test")
	if err != nil {
		t.Fatal(err)
	}

	return loaded.Transformers[schema.GroupResource{Resource: "secrets"}]
}
