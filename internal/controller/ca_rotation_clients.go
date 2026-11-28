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

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/maeshinshin/ichor/internal/oidctrust"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
)

// After the old CAs are dropped, CoreDNS, Cilium and kube-proxy keep verifying the API server against
// the CA they loaded at start (they do not recover by themselves), and ichor-ui
// re-reads it slowly. A rotation therefore restarts them once. It is a write to
// those workloads, in scope the way the restore's one-time pod restart is: Ichor does not operate the
// CNI, it recovers from its own action.

// +kubebuilder:rbac:groups=apps,resources=daemonsets,resourceNames=kube-proxy;cilium,verbs=get;patch
// +kubebuilder:rbac:groups=apps,resources=deployments,resourceNames=coredns;cilium-operator,verbs=get;patch
// ichor-ui is found by label (kustomize prefixes its name), which needs list; patch then cannot be pinned to a name.
// +kubebuilder:rbac:groups=apps,namespace=ichor-system,resources=deployments,verbs=get;list;patch

const (
	reasonCARotationRestarting = "RestartingClients"

	// caRestartMarker is set on a restarted workload's pod template to the operation that restarted it:
	// a controller that dies after the patch finds it and does not restart the workload twice.
	caRestartMarker = "ichor.maesh.dev/ca-rotation"

	restartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"

	caClientPoll = 10 * time.Second

	kindDeployment = "Deployment"
	kindDaemonSet  = "DaemonSet"
	corednsName    = "coredns"

	ciliumOperatorName = "cilium-operator"
)

// caClientRestartTimeout is how long each restarted workload gets to become available again (an OnDelete
// DaemonSet: how long without another pod replaced). A variable so tests need not wait.
var caClientRestartTimeout = 5 * time.Minute

// caClient is one workload that is restarted.
type caClient struct {
	kind, namespace, name string
}

func (a caClient) String() string { return a.kind + " " + a.namespace + "/" + a.name }

// restartTargets is the restart order: the CNI first (the cilium agents, then cilium-operator), then
// kube-proxy, CoreDNS, ichor-ui. With the old CA an agent cannot reach the API, goes not Ready and
// Cilium taints the Nodes node.cilium.io/agent-not-ready:NoSchedule, so a CoreDNS restarted before it
// stays Pending and the sequence never gets to the CNI (CNI-first amendment). A cluster
// whose preset is unmanaged has a CNI Ichor does not know: it restarts none (the completion note says so).
func (c *caRun) restartTargets(ctx context.Context) ([]caClient, error) {
	var targets []caClient

	if c.cluster.Spec.CNI.Preset != ichorv1alpha1.TalosClusterCNIPresetUnmanaged {
		targets = append(targets, caClient{kindDaemonSet, kubeSystemNamespace, ciliumName},
			caClient{kindDeployment, kubeSystemNamespace, ciliumOperatorName})
	}

	targets = append(targets, caClient{kindDaemonSet, kubeSystemNamespace, kubeProxyName},
		caClient{kindDeployment, kubeSystemNamespace, corednsName})

	// ichor-ui, found by the label every install path sets; none installed is fine.
	list, err := c.r.KubeClient.AppsV1().Deployments(c.r.ControllerNamespace).List(ctx,
		metav1.ListOptions{LabelSelector: oidctrust.UIComponentLabel + "=" + oidctrust.UIComponentValue})
	if err != nil {
		return nil, fmt.Errorf("finding the ichor-ui Deployment: %w", err)
	}

	for _, d := range list.Items {
		targets = append(targets, caClient{kindDeployment, c.r.ControllerNamespace, d.Name})
	}

	return targets, nil
}

// restartClients restarts, once and one at a time (the CNI, kube-proxy, CoreDNS, ichor-ui), the in-cluster
// clients known to keep the old CA, and waits (bounded) for each before the next. The caller runs it only
// after the replaced bundle is verified and every Node is Ready. done is false while the rotation must wait; a workload that is not back after the timeout
// is named in the returned note and does not hold the rotation.
func (c *caRun) restartClients(ctx context.Context) (res ctrl.Result, note string, done bool, err error) {
	if c.r.KubeClient == nil {
		return ctrl.Result{}, "", true, nil
	}

	token := string(c.op.UID)

	targets, err := c.restartTargets(ctx)
	if err != nil {
		return ctrl.Result{RequeueAfter: caClientPoll}, "", false, err
	}

	// One at a time, in order: a workload is restarted only once the one before it is available again,
	// so DNS and the proxy are never down together. A target that is out of its own wait is recorded as not
	// back and the sequence goes on: a later workload is never skipped because an earlier one is stuck.
	var notBack, waiting []string

	for i, t := range targets {
		ready, progress, rerr := c.restartOne(ctx, t, token)
		if rerr == nil && ready {
			continue
		}

		desc := t.String()
		if rerr != nil {
			desc += fmt.Sprintf(" (%v)", rerr)
		}

		if c.outOfWait(t, progress) {
			notBack = append(notBack, desc)

			continue
		}

		waiting = append(waiting, desc)

		for _, later := range targets[i+1:] {
			waiting = append(waiting, later.String()+" (not restarted yet)")
		}

		break
	}

	if len(waiting) == 0 {
		c.dropClocks()

		if len(notBack) == 0 {
			return ctrl.Result{}, "", true, nil
		}

		return ctrl.Result{}, "; not back after the restart: " + strings.Join(notBack, ", "), true, nil
	}

	err = c.status(ctx, ichorv1alpha1.TalosOperationPhaseInProgress, metav1.ConditionTrue, reasonCARotationRestarting,
		"the old CAs are dropped; waiting for the clients restarted to load the new one: "+strings.Join(append(notBack, waiting...), ", "))

	return ctrl.Result{RequeueAfter: caClientPoll}, "", false, err
}

// caClock is one target's wait: when it began, and the most OnDelete replacements Ready at once since then.
type caClock struct {
	since    time.Time
	progress int
}

// caClientClocks holds the waits, keyed by operation and target.
// shortcut: in memory, so a controller restart restarts every wait (it only lengthens it); persist in status if that matters.
var (
	caClientClocksMu sync.Mutex
	caClientClocks   = map[string]caClock{}
	caClientNow      = time.Now // a variable so tests need not wait
)

// outOfWait reports whether t has gone caClientRestartTimeout without progress. The first poll that finds t not
// back starts its clock; a higher progress (another OnDelete pod replaced Ready) restarts it, a drop does not (a
// replacement that flaps must not hold the wait open): only a stall times out.
func (c *caRun) outOfWait(t caClient, progress int) bool {
	key, now := string(c.op.UID)+"/"+t.String(), caClientNow()

	caClientClocksMu.Lock()
	defer caClientClocksMu.Unlock()

	k, ok := caClientClocks[key]
	if !ok || progress > k.progress {
		caClientClocks[key] = caClock{now, progress}

		return false
	}

	return now.Sub(k.since) > caClientRestartTimeout
}

func (c *caRun) dropClocks() {
	caClientClocksMu.Lock()
	defer caClientClocksMu.Unlock()

	for k := range caClientClocks {
		if strings.HasPrefix(k, string(c.op.UID)+"/") {
			delete(caClientClocks, k)
		}
	}
}

// restartOne patches t's pod template unless it already carries token, and reports whether the rollout
// is available. A t that does not exist counts as ready: there is nothing to wait for.
func (c *caRun) restartOne(ctx context.Context, t caClient, token string) (ready bool, progress int, err error) {
	kc := c.r.KubeClient

	var (
		template  *metav1.ObjectMeta
		ds        *appsv1.DaemonSet
		available bool
		patch     func([]byte) error
	)

	switch t.kind {
	case kindDeployment:
		d, gerr := kc.AppsV1().Deployments(t.namespace).Get(ctx, t.name, metav1.GetOptions{})
		if gerr != nil {
			return apierrors.IsNotFound(gerr), 0, client.IgnoreNotFound(gerr)
		}

		template, available = &d.Spec.Template.ObjectMeta, deploymentAvailable(d)
		patch = func(b []byte) (perr error) {
			_, perr = kc.AppsV1().Deployments(t.namespace).Patch(ctx, t.name, types.StrategicMergePatchType, b, metav1.PatchOptions{})

			return perr
		}
	default:
		d, gerr := kc.AppsV1().DaemonSets(t.namespace).Get(ctx, t.name, metav1.GetOptions{})
		if gerr != nil {
			return apierrors.IsNotFound(gerr), 0, client.IgnoreNotFound(gerr)
		}

		ds, template, available = d, &d.Spec.Template.ObjectMeta, daemonSetAvailable(d)
		patch = func(b []byte) (perr error) {
			_, perr = kc.AppsV1().DaemonSets(t.namespace).Patch(ctx, t.name, types.StrategicMergePatchType, b, metav1.PatchOptions{})

			return perr
		}
	}

	if template.Annotations[caRestartMarker] == token {
		if ds != nil && ds.Spec.UpdateStrategy.Type == appsv1.OnDeleteDaemonSetStrategyType {
			return c.replaceOnDeletePods(ctx, ds, token)
		}

		return available, 0, nil
	}

	// The patch just made the rollout; whatever status was read describes the previous one.
	return false, 0, patch(restartPatch(caRestartMarker, token))
}

// replaceOnDeletePods finishes the restart of an OnDelete DaemonSet, which replaces only the pods that are evicted:
// it evicts one pod still on the old template (no token on it) once no replacement is in flight, and reports the
// DaemonSet restarted when none is left. One node at a time keeps the other agents serving. Old pods may be not Ready
// (they no longer trust the API server's CA), so only a replacement (token on it) or a terminating pod is waited for.
// A refused eviction (429, a PodDisruptionBudget) is asked again on the next poll.
func (c *caRun) replaceOnDeletePods(ctx context.Context, ds *appsv1.DaemonSet, token string) (bool, int, error) {
	sel, err := metav1.LabelSelectorAsSelector(ds.Spec.Selector)
	if err != nil {
		return false, 0, err
	}

	pods, err := c.r.KubeClient.CoreV1().Pods(ds.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return false, 0, err
	}

	var (
		old      *corev1.Pod
		inFlight bool
		replaced int // Ready replacements: the progress that restarts the wait
	)

	for i := range pods.Items {
		p := &pods.Items[i]
		replacement := p.Annotations[caRestartMarker] == token

		switch {
		case p.DeletionTimestamp != nil || (replacement && !podIsReady(p)):
			inFlight = true // the previous replacement is not back yet
		case replacement:
			replaced++
		case old == nil:
			old = p
		}
	}

	if inFlight {
		return false, replaced, nil
	}

	if old == nil {
		return daemonSetAvailable(ds), replaced, nil
	}

	err = newDrainHelper(ctx, c.r.KubeClient, 0).EvictPod(*old, policyv1.SchemeGroupVersion)
	if apierrors.IsTooManyRequests(err) {
		return false, replaced, nil
	}

	return false, replaced, client.IgnoreNotFound(err)
}

func podIsReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}

	return false
}

// restartPatch is the strategic merge patch that rolls a workload once: restartedAt and the operation's
// marker on its pod template.
func restartPatch(marker, token string) []byte {
	body, _ := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": map[string]string{
			restartedAtAnnotation: time.Now().UTC().Format(time.RFC3339),
			marker:                token,
		},
	}}}})

	return body
}

func deploymentAvailable(d *appsv1.Deployment) bool {
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}

	s := d.Status

	return s.ObservedGeneration >= d.Generation && s.UpdatedReplicas == want && s.Replicas == want && s.AvailableReplicas == want
}

func daemonSetAvailable(d *appsv1.DaemonSet) bool {
	s := d.Status

	return s.ObservedGeneration >= d.Generation && s.UpdatedNumberScheduled == s.DesiredNumberScheduled &&
		s.NumberAvailable == s.DesiredNumberScheduled
}
