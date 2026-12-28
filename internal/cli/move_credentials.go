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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
)

var moveCredentialsCmd = &cobra.Command{
	Use:   "credentials NAME",
	Short: "Move the saved kubeconfig and talosconfig of a cluster into your own",
	Long: `move credentials merges ~/.ichor/clusters/NAME/kubeconfig and talosconfig (whichever exist) into your own
kubeconfig and talosconfig, makes them current, and then deletes those two saved files. secrets.yaml is never
touched, and no cluster is contacted.

Your own files are --kubeconfig, else what $KUBECONFIG and ~/.kube/config give, and --talosconfig, else
$TALOSCONFIG and ~/.talos/config. Other entries stay, an older certificate of the same identity on the same
cluster is replaced, and a name taken by anything else gets a suffix. The saved files are deleted only after
your own have been written and read back; on any failure both stay, and you can run it again.`,
	Example: `  ichor move credentials prod
  ichor move credentials prod --kubeconfig ~/.kube/config`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return moveCredentials(args[0], cmd.ErrOrStderr())
	},
}

// moveCredentials is `ichor move credentials`: everything is read and worked out before the first write, and
// a source is removed only after the target has been read back holding its entries.
func moveCredentials(cluster string, w io.Writer) error {
	if err := validClusterName("move credentials", cluster); err != nil {
		return err
	}

	dir, err := bundleDir(cluster)
	if err != nil {
		return err
	}

	var sources []string

	for _, name := range []string{kubeconfigFilename, talosconfigFilename} {
		path := filepath.Join(dir, name)

		switch _, err := os.Stat(path); {
		case err == nil:
			sources = append(sources, path)
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}

	if len(sources) == 0 {
		return fmt.Errorf("move credentials: there is no kubeconfig or talosconfig in %s", tildePath(dir))
	}

	var (
		kube, talos *userMerge
		done        []string
	)

	for _, src := range sources {
		isKube := filepath.Base(src) == kubeconfigFilename

		var m *userMerge

		if isKube {
			m, err = planKubeconfigMove(src, sources)
			kube = m
		} else {
			m, err = planTalosconfigMove(src)
			talos = m
		}

		if err != nil {
			return fmt.Errorf("move credentials: %w", err)
		}

		if slices.ContainsFunc(sources, func(s string) bool { return sameFile(m.path, s) }) {
			return fmt.Errorf("move credentials: your own file %s is the saved one, so moving would delete it: unset "+
				"$KUBECONFIG or $TALOSCONFIG, or pass --kubeconfig or --talosconfig", m.path)
		}

		done = append(done, fmt.Sprintf("context %s in %s", m.context, m.path))
	}

	if err := writeMerges(kube, talos); err != nil {
		return fmt.Errorf("move credentials (the saved files are kept): %w", err)
	}

	for _, m := range []*userMerge{kube, talos} {
		if m == nil {
			continue
		}

		if err := m.verify(); err != nil {
			return fmt.Errorf("move credentials (the saved files are kept): %w", err)
		}
	}

	for _, src := range sources {
		if err := os.Remove(src); err != nil {
			return fmt.Errorf("move credentials: merged, but removing the saved file failed: %w", err)
		}
	}

	for _, line := range done {
		_, _ = fmt.Fprintf(w, "Merged and made current: %s\n", line)
	}

	_, _ = fmt.Fprintf(w, "Removed the saved copies from %s\n", tildePath(dir))

	return nil
}

// planKubeconfigMove plans the merge of the saved kubeconfig src, under its own names. Every context moves:
// the file may have been written to since, and what is not merged would be lost with it.
func planKubeconfigMove(src string, sources []string) (*userMerge, error) {
	in, err := clientcmd.LoadFromFile(src)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", src, err)
	}

	// Relative certificate paths mean something else once the entry is in another directory.
	if err := clientcmd.ResolveLocalPaths(in); err != nil {
		return nil, fmt.Errorf("reading %s: %w", src, err)
	}

	clusters, users := map[string]bool{}, map[string]bool{}
	for _, c := range in.Contexts {
		clusters[c.Cluster], users[c.AuthInfo] = true, true
	}

	if len(in.Clusters) != len(clusters) || len(in.AuthInfos) != len(users) {
		return nil, fmt.Errorf("%s holds a cluster or user that no context uses, or a context naming a missing one; "+
			"deleting the file would lose it", src)
	}

	target, chain := kubeconfigMergeTarget(kubeconfigPath)
	// A saved file that $KUBECONFIG lists is about to go, so its names are free.
	chain = slices.DeleteFunc(chain, func(p string) bool {
		return slices.ContainsFunc(sources, func(s string) bool { return p != target && sameFile(p, s) })
	})

	return planKubeconfig(target, chain, in, "")
}

func planTalosconfigMove(src string) (*userMerge, error) {
	in, err := loadTalosconfigFile(src)
	if err != nil {
		return nil, err
	}

	if len(in.Contexts) == 0 {
		return nil, fmt.Errorf("%s holds no context", src)
	}

	return planTalosconfig(currentTalosconfigFile(talosconfigPath), in, "")
}

func init() {
	moveCmd.AddCommand(moveCredentialsCmd)
}
