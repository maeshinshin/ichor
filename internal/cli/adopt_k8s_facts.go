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
	"context"
	"fmt"
	"slices"
	"strings"

	"helm.sh/helm/v3/pkg/release"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/maeshinshin/ichor/pkg/cni"
	"github.com/maeshinshin/ichor/pkg/cni/cilium"
)

// The Kubernetes-side facts `ichor adopt` reads from the cluster it is adopting (1.1
// and 1.5). Everything here is read-only: Get and List, nothing else.

const (
	k8sFactsSystemNamespace = "kube-system"
	ciliumConfigMapName     = "cilium-config"
	ciliumKPRKey            = "kube-proxy-replacement"

	// helmReleaseSecretType and helmOwnerLabel identify Helm's release records
	// (sh.helm.release.v1.<name>.v<N>), which Helm stores as Secrets of this type.
	helmReleaseSecretType = corev1.SecretType("helm.sh/release.v1")
	helmOwnerLabel        = "owner"
	helmNameLabel         = "name"
	helmOwnerValue        = "helm"

	ciliumTunnelVxlan  = "vxlan"
	ciliumTunnelGeneve = "geneve"
	ciliumTunnelKey    = "tunnel-protocol"

	kprTrue = "true"
)

// daemonSetFact is a DaemonSet that looks like a CNI agent.
type daemonSetFact struct {
	Namespace string
	Name      string
	Image     string
	// Kind is the CNI the DaemonSet belongs to (detectedCilium, detectedFlannel, ...).
	Kind cniKind
}

// k8sFacts is what the Kubernetes API says about the CNI and kube-proxy.
type k8sFacts struct {
	// CNIDaemonSets are the DaemonSets recognised as a CNI agent, sorted by namespace and name.
	CNIDaemonSets []daemonSetFact

	// KubeProxyDaemonSet is whether kube-system/kube-proxy exists. Talos's disable setting does not delete it.
	KubeProxyDaemonSet bool

	// CiliumConfig is cilium-config's data; nil when the ConfigMap is absent.
	CiliumConfig map[string]string

	// CiliumReleaseNamespaces are the namespaces holding Helm release records named "cilium".
	CiliumReleaseNamespaces []string
	// IchorNamespace is where the controller stores Ichor's own Cilium release record.
	IchorNamespace string

	// Nodes are the cluster's Nodes; CiliumNodeCRD is whether the CiliumNode CRD exists.
	Nodes         []nodeFact
	CiliumNodeCRD bool
}

// nodeFact is what the no-CNI detection and its preconditions read from a Node.
type nodeFact struct {
	Name    string
	PodCIDR string
	Ready   bool
	// NetworkNotReady: the Ready condition says the network plugin is not ready.
	NetworkNotReady bool
}

// networkNotReady reports whether a Node's Ready condition carries the message of a node with no
// CNI (`cni plugin not initialized`, reason `NetworkPluginNotReady`).
func networkNotReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type != corev1.NodeReady || c.Status == corev1.ConditionTrue {
			continue
		}

		m := strings.ToLower(c.Reason + " " + c.Message)

		return strings.Contains(m, "networkpluginnotready") || strings.Contains(m, "cni plugin not initialized")
	}

	return false
}

// gatherK8sFacts reads the CNI and kube-proxy facts from r.
// ichorNS is the controller's namespace, where it stores its Cilium release record.
func gatherK8sFacts(ctx context.Context, r client.Reader, ichorNS string) (*k8sFacts, error) {
	facts := &k8sFacts{IchorNamespace: ichorNS}

	var dsl appsv1.DaemonSetList
	if err := r.List(ctx, &dsl); err != nil {
		return nil, fmt.Errorf("listing DaemonSets: %w", err)
	}

	for i := range dsl.Items {
		ds := &dsl.Items[i]

		if ds.Namespace == k8sFactsSystemNamespace && ds.Name == "kube-proxy" {
			facts.KubeProxyDaemonSet = true
		}

		image := ""
		if cs := ds.Spec.Template.Spec.Containers; len(cs) > 0 {
			image = cs[0].Image
		}

		if kind := classifyDaemonSet(ds.Name, ds.Spec.Template.Spec.Containers); kind != "" {
			facts.CNIDaemonSets = append(facts.CNIDaemonSets, daemonSetFact{Namespace: ds.Namespace, Name: ds.Name, Image: image, Kind: kind})
		}
	}

	slices.SortFunc(facts.CNIDaemonSets, func(a, b daemonSetFact) int {
		return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})

	var cm corev1.ConfigMap

	switch err := r.Get(ctx, types.NamespacedName{Namespace: k8sFactsSystemNamespace, Name: ciliumConfigMapName}, &cm); {
	case err == nil:
		facts.CiliumConfig = cm.Data
		if facts.CiliumConfig == nil {
			facts.CiliumConfig = map[string]string{}
		}
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("reading ConfigMap %s/%s: %w", k8sFactsSystemNamespace, ciliumConfigMapName, err)
	}

	var nodes corev1.NodeList
	if err := r.List(ctx, &nodes); err != nil {
		return nil, fmt.Errorf("listing Nodes: %w", err)
	}

	for i := range nodes.Items {
		n := &nodes.Items[i]
		ready := false

		for _, c := range n.Status.Conditions {
			ready = ready || (c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue)
		}

		facts.Nodes = append(facts.Nodes, nodeFact{Name: n.Name, PodCIDR: n.Spec.PodCIDR, Ready: ready, NetworkNotReady: networkNotReady(n)})
	}

	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(crdGVK)
	facts.CiliumNodeCRD = r.Get(ctx, types.NamespacedName{Name: "ciliumnodes.cilium.io"}, crd) == nil

	releases, err := ciliumHelmReleases(ctx, r)
	if err != nil {
		return nil, err
	}

	facts.CiliumReleaseNamespaces = releases

	return facts, nil
}

// ciliumHelmReleases lists Helm's release records for the release named "cilium", in every
// namespace. Only labels are read; the record payload is not decoded here (unit 5 does that).
func ciliumHelmReleases(ctx context.Context, r client.Reader) ([]string, error) {
	var secrets corev1.SecretList

	if err := r.List(ctx, &secrets, client.MatchingLabels{helmOwnerLabel: helmOwnerValue, helmNameLabel: string(detectedCilium)}); err != nil {
		return nil, fmt.Errorf("listing Helm release records: %w", err)
	}

	var out []string

	for i := range secrets.Items {
		if s := &secrets.Items[i]; s.Type == helmReleaseSecretType && !slices.Contains(out, s.Namespace) {
			out = append(out, s.Namespace)
		}
	}

	return out, nil
}

// ichorCiliumReadBack reads what Ichor's own Cilium release (record in the controller's namespace ichorNS) was installed
// with, so adopt writes a spec whose effective values equal the deployed ones. nil when there is
// no record.
func ichorCiliumReadBack(ctx context.Context, r client.Reader, ichorNS string) (*cilium.ReadBack, error) {
	var secrets corev1.SecretList

	if err := r.List(ctx, &secrets, client.InNamespace(ichorNS),
		client.MatchingLabels{helmOwnerLabel: helmOwnerValue, helmNameLabel: string(detectedCilium)}); err != nil {
		return nil, fmt.Errorf("listing Ichor's Cilium release records: %w", err)
	}

	var latest *release.Release

	for i := range secrets.Items {
		s := &secrets.Items[i]
		if s.Type != helmReleaseSecretType {
			continue
		}

		rel, err := cilium.DecodeReleaseRecord(s.Data["release"])
		if err != nil {
			continue // an undecodable record is no evidence of how Cilium was installed
		}

		if latest == nil || rel.Version > latest.Version {
			latest = rel
		}
	}

	if latest == nil {
		return nil, nil //nolint:nilnil // no record is a normal answer
	}

	rb, err := cilium.ReadBackRelease(latest)
	if err != nil {
		return nil, err
	}

	return &rb, nil
}

// liveTunnel is the tunnel protocol a running Cilium's cilium-config says it uses, for the
// spec.cni.tunnel that reproduces it. "" when Cilium does not run a tunnel (native routing) or says
// nothing.
func liveTunnel(cm map[string]string) string {
	if r := cm["routing-mode"]; r != "" && r != "tunnel" {
		return ""
	}

	switch t := cm[ciliumTunnelKey]; t {
	case ciliumTunnelVxlan, ciliumTunnelGeneve:
		return t
	}

	return ""
}

// detectKubeProxy maps the Talos and Cilium sides to spec.cni.kubeProxy. talosEnabled is whether
// Talos runs kube-proxy (KubeProxyConfig.enabled or the inverse of cluster.proxy.disabled; the
// Talos-side read is unit 1). In unmanaged mode only the Talos side counts and the result is the
// recorded setting. In managed mode (Cilium) both sides must agree: disabled with replacement
// off, and enabled with replacement on, are refused.
// kubeProxyTalosReenable is the first step of the "enabled" remedy: Talos must run kube-proxy again,
// or adopt reads the cluster as Talos-disabled and refuses.
const kubeProxyTalosReenable = "re-enable kube-proxy in the control planes' Talos machine config (a KubeProxyConfig document with `enabled: true`, which Talos accepts only on control planes; before Talos v1.14, `cluster.proxy.disabled: false`)"

func detectKubeProxy(f *k8sFacts, talosEnabled, unmanaged, installCilium bool) (string, error) {
	talosMode := string(cni.KubeProxyReplaced)
	if talosEnabled {
		talosMode = string(cni.KubeProxyEnabled)
	}

	// Talos's disable setting stops managing the DaemonSet; it does not delete one that runs.
	// adopt writes no node or workload, so the user removes it.
	if !talosEnabled && f.KubeProxyDaemonSet {
		return "", fmt.Errorf("kube-proxy is disabled in Talos but the DaemonSet %s/kube-proxy still runs, so it would run beside Cilium's replacement and break existing connections; "+
			"either delete the kube-proxy DaemonSet and ConfigMap in %s, then run adopt again, "+
			"or %s, run adopt again and switch later with `ichor set kube-proxy replaced`, which removes it properly",
			k8sFactsSystemNamespace, k8sFactsSystemNamespace, kubeProxyTalosReenable)
	}

	// Installing Cilium with replacement off while no kube-proxy runs leaves Services unrouted.
	if talosEnabled && installCilium && !f.KubeProxyDaemonSet {
		return "", fmt.Errorf("kube-proxy is enabled in Talos but the DaemonSet %s/kube-proxy does not exist, so nothing would route Services once Cilium is installed without replacement; "+
			"wait for Talos to start kube-proxy, or disable it in Talos and run adopt again", k8sFactsSystemNamespace)
	}

	if unmanaged || installCilium {
		return talosMode, nil
	}

	kpr, ok := f.CiliumConfig[ciliumKPRKey]
	if !ok {
		return "", fmt.Errorf("cilium-config in %s has no %q key; cannot tell whether Cilium replaces kube-proxy",
			k8sFactsSystemNamespace, ciliumKPRKey)
	}

	var replacement bool

	switch strings.ToLower(kpr) {
	case kprTrue, "strict":
		replacement = true
	case "false", "disabled":
		replacement = false
	default:
		return "", fmt.Errorf("cilium-config %s is %q; Ichor adopts only a Cilium that either fully replaces kube-proxy (true) or not at all (false)",
			ciliumKPRKey, kpr)
	}

	switch {
	case talosEnabled && !replacement:
		return string(cni.KubeProxyEnabled), nil
	case !talosEnabled && replacement:
		return string(cni.KubeProxyReplaced), nil
	case !talosEnabled && !replacement:
		return "", fmt.Errorf("kube-proxy is disabled in Talos and Cilium's %s is %q, so nothing routes Services; "+
			"enable one of them deliberately, then run adopt again", ciliumKPRKey, kpr)
	default:
		return "", fmt.Errorf("kube-proxy is enabled in Talos and Cilium's %s is %q, so two components own Service routing; "+
			"make one of them the owner deliberately, then run adopt again", ciliumKPRKey, kpr)
	}
}
