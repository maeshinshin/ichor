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
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Merging credentials into the user's own kubeconfig and talosconfig (ADR 0134, 0178). A name that is
// taken by different content gets a suffix. The one thing ever replaced is an older certificate of the same
// identity on the same cluster.

// kubeconfigMergeTarget returns the file a merge writes to and every file of the loading chain
// (read for name collisions). The target is client-go's write target, the one kubectl uses for new
// entries: the explicit path, else the first existing file of $KUBECONFIG, else its first entry,
// else ~/.kube/config.
func kubeconfigMergeTarget(explicit string) (target string, chain []string) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = explicit

	return rules.GetDefaultFilename(), rules.GetLoadingPrecedence()
}

// loadKubeconfigFile loads path, or an empty config when it does not exist.
func loadKubeconfigFile(path string) (*clientcmdapi.Config, error) {
	cfg, err := clientcmd.LoadFromFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return clientcmdapi.NewConfig(), nil
	}

	if err != nil {
		return nil, fmt.Errorf("reading kubeconfig %s: %w", path, err)
	}

	return cfg, nil
}

// userMerge is a merge into one of the user's files, worked out but not yet written.
type userMerge struct {
	path string
	data []byte // nil: the file already holds everything
	// context is the name the incoming current context got.
	context string
	// verify reads path back and fails unless it holds every merged entry.
	verify func() error
}

func (m *userMerge) write() error {
	if m.data == nil {
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(m.path), bundleDirPerm); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(m.path), err)
	}

	if err := writeFileAtomic(m.path, m.data); err != nil {
		return fmt.Errorf("writing %s: %w", m.path, err)
	}

	return nil
}

// writeMerges writes a kubeconfig and a talosconfig merge, both already worked out, so a target that cannot
// be read stops before either is written.
func writeMerges(kube, talos *userMerge) error {
	if kube != nil && talos != nil && sameFile(kube.path, talos.path) {
		return fmt.Errorf("the kubeconfig and the talosconfig to merge into are one file, %s", kube.path)
	}

	for _, m := range []*userMerge{kube, talos} {
		if m == nil {
			continue
		}

		if err := m.write(); err != nil {
			return err
		}
	}

	return nil
}

// incomingContexts orders the contexts of an incoming file, the current one first. A file with one context
// and no current context means that one.
func incomingContexts[T any](contexts map[string]*T, current string) ([]string, error) {
	names := slices.Sorted(maps.Keys(contexts))
	if len(names) == 1 && contexts[current] == nil {
		current = names[0]
	}

	if contexts[current] == nil {
		return nil, errors.New("the file being merged has no usable current context")
	}

	return append([]string{current}, slices.DeleteFunc(names, func(n string) bool { return n == current })...), nil
}

// renews reports whether newPEM is a later certificate of the identity in oldPEM.
func renews(newPEM, oldPEM []byte) bool {
	parse := func(data []byte) *x509.Certificate {
		block, _ := pem.Decode(data)
		if block == nil {
			return nil
		}

		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil
		}

		return cert
	}

	n, o := parse(newPEM), parse(oldPEM)

	return n != nil && o != nil && n.Subject.String() == o.Subject.String() && o.NotAfter.Before(n.NotAfter)
}

// mergeKubeconfig merges incoming into target and returns the name its current context got. See
// planKubeconfig. Credentials are never part of an error.
func mergeKubeconfig(target string, chain []string, incoming []byte, cluster string) (string, error) {
	in, err := clientcmd.Load(incoming)
	if err != nil {
		return "", fmt.Errorf("parsing the cluster's kubeconfig: %w", err)
	}

	m, err := planKubeconfig(target, chain, in, cluster)
	if err != nil {
		return "", err
	}

	return m.context, m.write()
}

// planKubeconfig works out the merge of every context of in into target, with the incoming current context
// made current. With cluster set, that context becomes cluster `cluster`, user and context `admin@cluster`;
// every other name is the incoming one. An entry the target already holds is not added again, an older
// certificate of the same identity on the same cluster is replaced, and a name taken by anything else in
// any file of chain gets a suffix.
func planKubeconfig(target string, chain []string, in *clientcmdapi.Config, cluster string) (*userMerge, error) {
	names, err := incomingContexts(in.Contexts, in.CurrentContext)
	if err != nil {
		return nil, err
	}

	dst, err := loadKubeconfigFile(target)
	if err != nil {
		return nil, err
	}

	before, err := clientcmd.Write(*dst)
	if err != nil {
		return nil, fmt.Errorf("encoding %s: %w", target, err)
	}

	orig := dst.DeepCopy()
	taken := clientcmdapi.NewConfig()

	for _, p := range chain {
		other, err := loadKubeconfigFile(p)
		if err != nil {
			return nil, err
		}

		maps.Copy(taken.Clusters, other.Clusters)
		maps.Copy(taken.AuthInfos, other.AuthInfos)
		maps.Copy(taken.Contexts, other.Contexts)
	}

	claimed := map[string]*clientcmdapi.Context{} // merged context name -> the incoming context

	var current string

	for i, n := range names {
		src := in.Contexts[n]

		cl, au := in.Clusters[src.Cluster], in.AuthInfos[src.AuthInfo]
		if cl == nil || au == nil {
			return nil, fmt.Errorf("context %q of the file being merged names a missing cluster or user", n)
		}

		cName, uName, xName := src.Cluster, src.AuthInfo, n
		if cluster != "" && i == 0 {
			cName, uName, xName = cluster, "admin@"+cluster, "admin@"+cluster
		}

		name := identicalKubeContext(dst, claimed, xName, cl, au)
		if name == "" {
			name = renewableKubeContext(orig, claimed, cl, au)
			if name != "" {
				dst.AuthInfos[dst.Contexts[name].AuthInfo] = au
			}
		}

		if name == "" {
			c, u, x := cName, uName, xName
			for j := 1; taken.Clusters[c] != nil || taken.AuthInfos[u] != nil || taken.Contexts[x] != nil ||
				dst.Clusters[c] != nil || dst.AuthInfos[u] != nil || dst.Contexts[x] != nil; j++ {
				c, u, x = fmt.Sprintf("%s-%d", cName, j), fmt.Sprintf("%s-%d", uName, j), fmt.Sprintf("%s-%d", xName, j)
			}

			dst.Clusters[c] = cl
			dst.AuthInfos[u] = au
			dst.Contexts[x] = &clientcmdapi.Context{Cluster: c, AuthInfo: u, Namespace: src.Namespace}
			name = x
		}

		claimed[name] = src

		if i == 0 {
			current = name
		}
	}

	dst.CurrentContext = current

	out, err := clientcmd.Write(*dst)
	if err != nil {
		return nil, fmt.Errorf("encoding the merged kubeconfig: %w", err)
	}

	if bytes.Equal(out, before) {
		out = nil
	}

	verify := func() error {
		got, err := loadKubeconfigFile(target)
		if err != nil {
			return err
		}

		for name, src := range claimed {
			if !holdsKubeEntry(got, name, in.Clusters[src.Cluster], in.AuthInfos[src.AuthInfo]) {
				return fmt.Errorf("%s does not hold context %s after the merge", target, name)
			}
		}

		return nil
	}

	return &userMerge{path: target, data: out, context: current, verify: verify}, nil
}

// identicalKubeContext is the context of cfg, preferring want, that already holds this cluster and user.
func identicalKubeContext(
	cfg *clientcmdapi.Config, claimed map[string]*clientcmdapi.Context, want string, cl *clientcmdapi.Cluster, au *clientcmdapi.AuthInfo,
) string {
	for _, name := range append([]string{want}, slices.Sorted(maps.Keys(cfg.Contexts))...) {
		x := cfg.Contexts[name]
		if x == nil || claimed[name] != nil {
			continue
		}

		c, a := cfg.Clusters[x.Cluster], cfg.AuthInfos[x.AuthInfo]
		if c != nil && a != nil && reflect.DeepEqual(withoutOrigin(c), withoutOrigin(cl)) &&
			reflect.DeepEqual(withoutOrigin(a), withoutOrigin(au)) {
			return name
		}
	}

	return ""
}

// sameKubeCluster reports whether a and b are one API server with one CA.
func sameKubeCluster(a, b *clientcmdapi.Cluster) bool {
	return a.Server == b.Server && len(a.CertificateAuthorityData) > 0 &&
		bytes.Equal(a.CertificateAuthorityData, b.CertificateAuthorityData)
}

// renewableKubeContext is a context of cfg whose user is an older certificate that au renews.
func renewableKubeContext(
	cfg *clientcmdapi.Config, claimed map[string]*clientcmdapi.Context, cl *clientcmdapi.Cluster, au *clientcmdapi.AuthInfo,
) string {
	for _, name := range slices.Sorted(maps.Keys(cfg.Contexts)) {
		x := cfg.Contexts[name]
		if x == nil || claimed[name] != nil {
			continue
		}

		c, a := cfg.Clusters[x.Cluster], cfg.AuthInfos[x.AuthInfo]
		if c != nil && a != nil && sameKubeCluster(c, cl) && renews(au.ClientCertificateData, a.ClientCertificateData) {
			return name
		}
	}

	return ""
}

// holdsKubeEntry reports whether context name of cfg reaches cl's server and CA with the user au.
func holdsKubeEntry(cfg *clientcmdapi.Config, name string, cl *clientcmdapi.Cluster, au *clientcmdapi.AuthInfo) bool {
	x := cfg.Contexts[name]
	if x == nil {
		return false
	}

	c, a := cfg.Clusters[x.Cluster], cfg.AuthInfos[x.AuthInfo]

	return c != nil && a != nil && c.Server == cl.Server && bytes.Equal(c.CertificateAuthorityData, cl.CertificateAuthorityData) &&
		reflect.DeepEqual(withoutOrigin(a), withoutOrigin(au))
}

func withoutOrigin[T clientcmdapi.Cluster | clientcmdapi.AuthInfo](v *T) *T {
	cp := *v

	switch p := any(&cp).(type) {
	case *clientcmdapi.Cluster:
		p.LocationOfOrigin = ""
	case *clientcmdapi.AuthInfo:
		p.LocationOfOrigin = ""
	}

	return &cp
}

// planKubeconfigMerge says in init's header what --merge-kubeconfig will do, and reads the target
// so that a kubeconfig that cannot be parsed stops init before anything is applied.
func planKubeconfigMerge(cluster string, p *progress) error {
	target, chain := kubeconfigMergeTarget(kubeconfigPath)

	for _, f := range chain {
		if _, err := loadKubeconfigFile(f); err != nil {
			return fmt.Errorf("init: --merge-kubeconfig: %w", err)
		}
	}

	p.Info(fmt.Sprintf("--merge-kubeconfig: will add context admin@%s to %s and make it current", cluster, tildePath(target)))

	return nil
}

// mergeIntoUserKubeconfig merges the fetched kubeconfig into the user's kubeconfig.
func mergeIntoUserKubeconfig(cluster string, kubeconfig []byte) (string, error) {
	target, chain := kubeconfigMergeTarget(kubeconfigPath)

	return mergeKubeconfig(target, chain, kubeconfig, cluster)
}
