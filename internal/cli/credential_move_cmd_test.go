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
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// savedFiles writes the two files init saves for cluster demo, and a secrets bundle next to them.
func savedFiles(t *testing.T, home string) (kube, talos, secretsFile string) {
	t.Helper()

	dir := filepath.Join(home, ".ichor", "clusters", tuiCluster)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	kube, talos, secretsFile = filepath.Join(dir, "kubeconfig"), filepath.Join(dir, "talosconfig"), filepath.Join(dir, "secrets.yaml")

	for path, data := range map[string][]byte{
		kube:        adminKubeconfig(t, tuiCluster, credServer),
		talos:       certTalosconfig(t, newTestBundle(t), tuiCluster, time.Hour, false),
		secretsFile: []byte("bundle"),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return kube, talos, secretsFile
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)

	return err == nil
}

// fileState is a file's content, told apart from a file that is not there.
func fileState(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}

	return "content:" + string(data)
}

func TestMoveCredentials(t *testing.T) {
	home, userKube, userTalos := tempUserFiles(t)
	kube, talos, secretsFile := savedFiles(t, home)

	if err := os.WriteFile(userKube, adminKubeconfig(t, "other", "https://10.0.0.9:6443"), 0o600); err != nil {
		t.Fatal(err)
	}

	talosMerge(t, userTalos, certTalosconfig(t, newFreshTestBundle(t), "other", time.Hour, false), "other")

	if err := moveCredentials(tuiCluster, io.Discard); err != nil {
		t.Fatal(err)
	}

	k, tc := mustLoad(t, userKube), mustLoadTalos(t, userTalos)
	if len(k.Contexts) != 2 || k.CurrentContext != mergedDemo || k.Contexts["admin@other"] == nil {
		t.Fatalf("kubeconfig: current %q, %d contexts", k.CurrentContext, len(k.Contexts))
	}

	if len(tc.Contexts) != 2 || tc.Context != tuiCluster || tc.Contexts["other"] == nil {
		t.Fatalf("talosconfig: current %q, %d contexts", tc.Context, len(tc.Contexts))
	}

	if fileExists(kube) || fileExists(talos) || !fileExists(secretsFile) {
		t.Fatalf("kubeconfig left %v, talosconfig left %v, secrets.yaml left %v", fileExists(kube), fileExists(talos), fileExists(secretsFile))
	}
}

func TestMoveCredentials_OneFile(t *testing.T) {
	for _, only := range []string{kubeconfigFilename, talosconfigFilename} {
		home, userKube, userTalos := tempUserFiles(t)
		kube, talos, _ := savedFiles(t, home)
		gone, kept, target, other := talos, kube, userKube, userTalos

		if only == talosconfigFilename {
			gone, kept, target, other = kube, talos, userTalos, userKube
		}

		if err := os.Remove(gone); err != nil {
			t.Fatal(err)
		}

		if err := moveCredentials(tuiCluster, io.Discard); err != nil {
			t.Fatalf("%s: %v", only, err)
		}

		if !fileExists(target) || fileExists(other) || fileExists(kept) {
			t.Fatalf("%s: target %v, other target %v, source %v", only, fileExists(target), fileExists(other), fileExists(kept))
		}
	}
}

func TestMoveCredentials_Refusals(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, kube, talos, userTalos string){
		"neither file": func(t *testing.T, kube, talos, _ string) {
			_ = os.Remove(kube)
			_ = os.Remove(talos)
		},
		"kubeconfig target is the source": func(t *testing.T, kube, _, _ string) { t.Setenv("KUBECONFIG", kube) },
		"talosconfig target is the source": func(t *testing.T, _, talos, _ string) {
			t.Setenv("TALOSCONFIG", talos)
		},
		"kubeconfig target links to the source": func(t *testing.T, kube, _, _ string) {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(kube, link); err != nil {
				t.Skip(err)
			}

			t.Setenv("KUBECONFIG", link)
		},
		"one file for both targets": func(t *testing.T, _, _, userTalos string) { t.Setenv("KUBECONFIG", userTalos) },
		"unparsable talosconfig target": func(t *testing.T, _, _, userTalos string) {
			if err := os.WriteFile(userTalos, []byte("contexts: nonsense"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"unparsable talosconfig source": func(t *testing.T, _, talos, _ string) {
			if err := os.WriteFile(talos, []byte("contexts: nonsense"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a source user no context uses": func(t *testing.T, kube, _, _ string) {
			cfg := mustLoad(t, kube)
			cfg.AuthInfos["stray"] = &clientcmdapi.AuthInfo{Token: "t"}

			if err := clientcmd.WriteToFile(*cfg, kube); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, userKube, userTalos := tempUserFiles(t)
			kube, talos, _ := savedFiles(t, home)
			setup(t, kube, talos, userTalos)

			before := map[string]string{}

			for _, p := range []string{kube, talos, userKube, userTalos} {
				before[p] = fileState(p)
			}

			if err := moveCredentials(tuiCluster, io.Discard); err == nil {
				t.Fatal("no error")
			}

			for p, want := range before {
				if fileState(p) != want {
					t.Errorf("%s changed", p)
				}
			}
		})
	}
}

// A source may hold more than the cluster init made (kubectl writes wherever KUBECONFIG points): every
// context moves.
func TestMoveCredentials_EveryContextOfTheSource(t *testing.T) {
	home, userKube, _ := tempUserFiles(t)
	kube, _, _ := savedFiles(t, home)

	if _, err := mergeKubeconfig(kube, []string{kube}, adminKubeconfig(t, "extra", "https://10.0.0.8:6443"), "extra"); err != nil {
		t.Fatal(err)
	}

	if err := moveCredentials(tuiCluster, io.Discard); err != nil {
		t.Fatal(err)
	}

	cfg := mustLoad(t, userKube)
	if len(cfg.Contexts) != 2 || cfg.Contexts["admin@extra"] == nil || cfg.Contexts[mergedDemo] == nil {
		t.Fatalf("contexts: %d", len(cfg.Contexts))
	}
}

func TestMoveCredentials_SecondWriteFailureKeepsSourcesAndRerunFinishes(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}

	home, userKube, _ := tempUserFiles(t)
	kube, talos, _ := savedFiles(t, home)
	readOnly := filepath.Join(t.TempDir(), "ro")

	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o700) })
	t.Setenv("TALOSCONFIG", filepath.Join(readOnly, "config"))

	if err := moveCredentials(tuiCluster, io.Discard); err == nil {
		t.Fatal("no error")
	}

	if !fileExists(kube) || !fileExists(talos) || !fileExists(userKube) {
		t.Fatalf("kubeconfig %v, talosconfig %v, merged %v", fileExists(kube), fileExists(talos), fileExists(userKube))
	}

	if err := os.Chmod(readOnly, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := moveCredentials(tuiCluster, io.Discard); err != nil {
		t.Fatal(err)
	}

	if fileExists(kube) || fileExists(talos) || len(mustLoad(t, userKube).Contexts) != 1 {
		t.Fatal("the rerun did not finish the move")
	}
}
