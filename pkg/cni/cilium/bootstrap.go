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

package cilium

import (
	"context"
	"fmt"
	"strings"
	"time"

	"helm.sh/helm/v3/pkg/action"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/clientcmd/api"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/cni"
)

// nodePollInterval is how often Bootstrap looks at the nodes while it waits for them to be Ready.
const nodePollInterval = 5 * time.Second

// ApplyForCluster runs Apply with the effective values of cluster in kube-proxy mode mode: the
// one place that turns a TalosCluster into the release, for the ichor-cni Job and for Bootstrap
// alike. exclusive is for a caller that is the only writer of the release (see
// ApplyOptions.Exclusive), so what the CLI installs is what the controller expects to find. nodes is
// how many Nodes the cluster has now (0 unknown), as EffectiveValuesForNodes takes it.
func ApplyForCluster(
	ctx context.Context, cfg *action.Configuration, cluster *ichorv1alpha1.TalosCluster,
	mode cni.KubeProxyMode, nodes int, timeout time.Duration, exclusive bool,
) (ApplyResult, error) {
	vals, err := EffectiveValuesForNodes(cluster, mode, nodes)
	if err != nil {
		return ApplyResult{}, err
	}

	return Apply(ctx, cfg, vals, ApplyOptions{Timeout: timeout, Exclusive: exclusive})
}

// Bootstrap installs Ichor's Cilium on a cluster that has no CNI, from the operator's machine: it creates
// the namespace (the controller's, recordNS) for the release record, applies the release for
// cluster, and waits, bounded by timeout, for the DaemonSet (Helm's own wait) and then every node to
// be Ready. It is safe to run again: Apply upgrades an existing release.
func Bootstrap(
	ctx context.Context, rc *rest.Config, recordNS string, cluster *ichorv1alpha1.TalosCluster,
	mode cni.KubeProxyMode, timeout time.Duration,
) (ApplyResult, error) {
	kube, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("cilium: building a Kubernetes client: %w", err)
	}

	cfg, err := NewHelmConfig(rc, recordNS, func(string, ...any) {})
	if err != nil {
		return ApplyResult{}, err
	}

	return bootstrap(ctx, kube, cfg, recordNS, cluster, mode, timeout, nodePollInterval)
}

func bootstrap(
	ctx context.Context, kube kubernetes.Interface, cfg *action.Configuration, recordNS string,
	cluster *ichorv1alpha1.TalosCluster,
	mode cni.KubeProxyMode, timeout, interval time.Duration,
) (ApplyResult, error) {
	ns := &corev1.Namespace{Name: recordNS}

	_, err := kube.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return ApplyResult{}, fmt.Errorf("cilium: creating namespace %s: %w", recordNS, err)
	}

	existing, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return ApplyResult{}, fmt.Errorf("cilium: listing the nodes: %w", err)
	}

	vals, err := EffectiveValuesForNodes(cluster, mode, len(existing.Items))
	if err != nil {
		return ApplyResult{}, err
	}

	res, err := Apply(ctx, cfg, vals, ApplyOptions{Timeout: timeout, Exclusive: true})
	if err != nil {
		return res, err
	}

	var notReady []string

	err = wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		nodes, err := kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, nil //nolint:nilerr // a flaky API server is retried until the timeout
		}

		notReady = notReady[:0]

		for i := range nodes.Items {
			if !nodeReady(&nodes.Items[i]) {
				notReady = append(notReady, nodes.Items[i].Name)
			}
		}

		return len(nodes.Items) > 0 && len(notReady) == 0, nil
	})
	if err != nil {
		return res, fmt.Errorf("cilium: nodes not Ready within %s after installing Cilium (still NotReady: %s): %w",
			timeout, strings.Join(notReady, ", "), err)
	}

	if l2, _ := vals["l2announcements"].(map[string]any); res.Adopted && l2["enabled"] == true {
		if err := restartAgentsForL2(ctx, kube, timeout, interval); err != nil {
			return res, err
		}
	}

	return res, nil
}

// l2PolicyResource is the CRD the agent needs to run L2 announcements; the operator registers it.
const (
	l2PolicyGroupVersion = "cilium.io/v2alpha1"
	l2PolicyResource     = "ciliuml2announcementpolicies"
)

// restartAgentsForL2 rolls the agent DaemonSet once the operator has registered the L2 policy CRD. On a
// fresh install the agents start first, find no CRD and run with L2 announcements off ("enable-l2-announcements
// actual=false") until restarted; the Cilium chart does not ship its CRDs, so the install cannot order
// them. This is the same restart `kubectl rollout restart ds cilium` does.
func restartAgentsForL2(ctx context.Context, kube kubernetes.Interface, timeout, interval time.Duration) error {
	err := wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(context.Context) (bool, error) {
		list, err := kube.Discovery().ServerResourcesForGroupVersion(l2PolicyGroupVersion)
		if err != nil {
			return false, nil //nolint:nilerr // the group is absent until the operator registers it
		}

		for _, r := range list.APIResources {
			if r.Name == l2PolicyResource {
				return true, nil
			}
		}

		return false, nil
	})
	if err != nil {
		return fmt.Errorf("cilium: the operator did not register %s within %s, so the agents cannot run L2 announcements: %w",
			l2PolicyResource, timeout, err)
	}

	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":%q}}}}}`,
		time.Now().Format(time.RFC3339))
	if _, err := kube.AppsV1().DaemonSets(ReleaseNamespace).Patch(ctx, ReleaseName, types.StrategicMergePatchType,
		[]byte(patch), metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("cilium: restarting the agents for L2 announcements: %w", err)
	}

	return wait.PollUntilContextTimeout(ctx, interval, timeout, true, func(ctx context.Context) (bool, error) {
		ds, err := kube.AppsV1().DaemonSets(ReleaseNamespace).Get(ctx, ReleaseName, metav1.GetOptions{})
		if err != nil {
			return false, nil //nolint:nilerr // a flaky API server is retried until the timeout
		}

		ok, _ := DaemonSetRunsCurrentTemplate(ds)

		return ok, nil
	})
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}

	return false
}

// NewHelmConfig is the one Helm configuration of the Cilium install paths (the Job, the CLI and
// Bootstrap): it reaches the cluster rc reaches and keeps release records in Secrets in
// storageNamespace (the release itself, and Cilium, live in kube-system).
func NewHelmConfig(rc *rest.Config, storageNamespace string, log action.DebugLog) (*action.Configuration, error) {
	cfg := new(action.Configuration)

	if err := cfg.Init(restGetter{rc: rc}, storageNamespace, "secret", log); err != nil {
		return nil, fmt.Errorf("cilium: configuring Helm: %w", err)
	}

	return cfg, nil
}

// restGetter lets Helm talk to the cluster a rest.Config reaches (the CLI's kubeconfig, exec
// plugins included), without going through a kubeconfig file again.
type restGetter struct{ rc *rest.Config }

func (g restGetter) ToRESTConfig() (*rest.Config, error) { return rest.CopyConfig(g.rc), nil }

func (g restGetter) ToDiscoveryClient() (discovery.CachedDiscoveryInterface, error) {
	dc, err := discovery.NewDiscoveryClientForConfig(g.rc)
	if err != nil {
		return nil, err
	}

	return memory.NewMemCacheClient(dc), nil
}

func (g restGetter) ToRESTMapper() (meta.RESTMapper, error) {
	dc, err := g.ToDiscoveryClient()
	if err != nil {
		return nil, err
	}

	return restmapper.NewDeferredDiscoveryRESTMapper(dc), nil
}

func (g restGetter) ToRawKubeConfigLoader() clientcmd.ClientConfig {
	overrides := &clientcmd.ConfigOverrides{Context: api.Context{Namespace: ReleaseNamespace}}

	return clientcmd.NewDefaultClientConfig(*api.NewConfig(), overrides)
}
