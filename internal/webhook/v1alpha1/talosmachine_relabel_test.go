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

package v1alpha1

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/ichorconfig"
	"github.com/maeshinshin/ichor/pkg/typedconfig"
)

const (
	labelYes      = "yes"
	layerSelector = "selector"
	podKey        = "pod"
	somaxconnKey  = "net.core.somaxconn"
	rootedKey     = "rooted"
	otherCluster  = "other"
)

const (
	kindStaticPod = "KubeStaticPodConfig"
	manifestURL   = "https://example.invalid/x.yaml"
	busyboxImage  = "busybox"
	rootName      = "root"
)

// unconvertibleDocs is a v0.2 patch's documents Ichor cannot convert to spec.config (a static pod beside a
// v1alpha1 Config with cluster.extraManifests); they render as stored.
func unconvertibleDocs() []ichorv1alpha1.TalosConfigPatchDocument {
	return []ichorv1alpha1.TalosConfigPatchDocument{
		{Kind: kindStaticPod, KubeStaticPodConfig: &typedconfig.KubeStaticPodConfigV1Alpha1{
			MetaName: podKey, Pod: &typedconfig.PodSubset{Spec: &corev1.PodSpec{HostPID: true, Containers: []corev1.Container{{Name: "x", Image: busyboxImage}}}},
		}},
		{Kind: "Config", Config: &typedconfig.Config{ClusterConfig: &typedconfig.ClusterConfig{ExtraManifests: []string{manifestURL}}}},
	}
}

// A label change that brings a machine under a selector patch holding a static pod needs the node-root verb (ADR 0176).
func TestRelabelUnderNodeRootPatch(t *testing.T) {
	selector := func(name string, cfg *ichorconfig.Config) *ichorv1alpha1.TalosConfigPatch {
		return &ichorv1alpha1.TalosConfigPatch{Name: name, Namespace: testNamespace, Spec: ichorv1alpha1.TalosConfigPatchSpec{
			ClusterRef: corev1.LocalObjectReference{Name: testClusterName}, Layer: layerSelector,
			Target: &ichorv1alpha1.TalosConfigPatchTarget{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{name: labelYes}}},
			Config: cfg,
		}}
	}
	pod := &ichorconfig.Config{Machine: &ichorconfig.Machine{StaticPods: map[string]*ichorconfig.MachineStaticPodsEntry{
		podKey: {Pod: &typedconfig.PodSubset{Spec: &corev1.PodSpec{HostPID: true}}},
	}}}
	plain := &ichorconfig.Config{Machine: &ichorconfig.Machine{Sysctls: map[string]string{somaxconnKey: "1"}}}

	v := &TalosMachineCustomValidator{
		APIReader: fake.NewClientBuilder().WithScheme(schemeOf(t)).WithObjects(selector(rootedKey, pod), selector("harmless", plain)).Build(),
		Can:       func(context.Context, string, string, string, string, string) (bool, error) { return false, nil },
	}

	old := newTestMachine()
	old.Name = "m1"

	relabel := func(l map[string]string) *ichorv1alpha1.TalosMachine {
		m := old.DeepCopy()
		m.Spec.NodeLabels = l

		return m
	}

	_, err := v.ValidateUpdate(context.Background(), old, relabel(map[string]string{rootedKey: labelYes}))
	if err == nil || !strings.Contains(err.Error(), `"rooted"`) || !strings.Contains(err.Error(), "talosconfigpatches/node-root-fields") {
		t.Errorf("relabel under a static-pod patch: %v", err)
	}

	if _, err := v.ValidateUpdate(context.Background(), old, relabel(map[string]string{"harmless": labelYes})); err != nil {
		t.Errorf("relabel under a patch with no gated field: %v", err)
	}
}

// Moving a labelled machine into a cluster whose selector patch matches those labels is a relabel too (ADR 0176).
func TestMoveUnderNodeRootPatch(t *testing.T) {
	selector := func(name string, cfg *ichorconfig.Config) *ichorv1alpha1.TalosConfigPatch {
		return &ichorv1alpha1.TalosConfigPatch{Name: name, Namespace: testNamespace, Spec: ichorv1alpha1.TalosConfigPatchSpec{
			ClusterRef: corev1.LocalObjectReference{Name: testClusterName}, Layer: layerSelector,
			Target: &ichorv1alpha1.TalosConfigPatchTarget{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{rootedKey: labelYes}}},
			Config: cfg,
		}}
	}
	pod := &ichorconfig.Config{Machine: &ichorconfig.Machine{StaticPods: map[string]*ichorconfig.MachineStaticPodsEntry{
		podKey: {Pod: &typedconfig.PodSubset{Spec: &corev1.PodSpec{HostPID: true}}},
	}}}
	plain := &ichorconfig.Config{Machine: &ichorconfig.Machine{Sysctls: map[string]string{somaxconnKey: "1"}}}

	// move runs a move of a rooted=yes machine from otherCluster into the test cluster; allowed names the patch the user may root.
	move := func(allowed string, patches ...*ichorv1alpha1.TalosConfigPatch) error {
		b := fake.NewClientBuilder().WithScheme(schemeOf(t))
		for _, p := range patches {
			b = b.WithObjects(p)
		}

		v := &TalosMachineCustomValidator{
			APIReader: b.Build(),
			Can: func(_ context.Context, _, _, sub, name, _ string) (bool, error) {
				return sub != ichorv1alpha1.NodeRootFieldsSubresource || name == allowed, nil
			},
		}

		old := newTestMachine()
		old.Name = "m1"
		old.Spec.ClusterRef.Name = otherCluster
		old.Spec.NodeLabels = map[string]string{rootedKey: labelYes}
		m := old.DeepCopy()
		m.Spec.ClusterRef.Name = testClusterName

		_, err := v.ValidateUpdate(context.Background(), old, m)

		return err
	}

	if err := move("", selector(rootedKey, pod)); err == nil || !strings.Contains(err.Error(), `"rooted"`) {
		t.Errorf("move under a static-pod patch: %v", err)
	}

	if err := move("", selector("harmless", plain)); err != nil {
		t.Errorf("move under a patch with no gated field: %v", err)
	}

	err := move("one", selector("one", pod), selector("two", pod))
	if err == nil || !strings.Contains(err.Error(), `"two"`) {
		t.Errorf("two gated patches, verb on one: %v", err)
	}
}

// Approving with labels that bring the machine under a node-root patch is a relabel: an operator holding approve
// but not the node-root verb is refused (what `ichor approve node --label` and ichor-ui write).
func TestApproveWithLabelsUnderNodeRootPatch(t *testing.T) {
	patch := &ichorv1alpha1.TalosConfigPatch{Name: rootedKey, Namespace: testNamespace, Spec: ichorv1alpha1.TalosConfigPatchSpec{
		ClusterRef: corev1.LocalObjectReference{Name: testClusterName}, Layer: layerSelector,
		Target: &ichorv1alpha1.TalosConfigPatchTarget{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{rootedKey: labelYes}}},
		Config: &ichorconfig.Config{Machine: &ichorconfig.Machine{StaticPods: map[string]*ichorconfig.MachineStaticPodsEntry{
			podKey: {Pod: &typedconfig.PodSubset{Spec: &corev1.PodSpec{HostPID: true}}},
		}}},
	}}
	v := &TalosMachineCustomValidator{
		APIReader: fake.NewClientBuilder().WithScheme(schemeOf(t)).WithObjects(patch).Build(),
		Can: func(_ context.Context, _, _, sub, _, _ string) (bool, error) {
			return sub != ichorv1alpha1.NodeRootFieldsSubresource, nil
		},
	}

	old := newTestMachine()
	old.Name = "m1"
	m := old.DeepCopy()
	m.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateApproved
	m.Spec.NodeLabels = map[string]string{rootedKey: labelYes}

	if _, err := v.ValidateUpdate(context.Background(), old, m); err == nil || !strings.Contains(err.Error(), "talosconfigpatches/node-root-fields") {
		t.Errorf("approve under a static-pod patch: %v", err)
	}
}

// A selector patch whose documents Ichor cannot convert renders as stored, so it counts as holding node-root fields.
func TestRelabelUnderUnconvertiblePatch(t *testing.T) {
	selector := func(name string, docs []ichorv1alpha1.TalosConfigPatchDocument) *ichorv1alpha1.TalosConfigPatch {
		return &ichorv1alpha1.TalosConfigPatch{Name: name, Namespace: testNamespace, Spec: ichorv1alpha1.TalosConfigPatchSpec{
			ClusterRef: corev1.LocalObjectReference{Name: testClusterName}, Layer: layerSelector,
			Target:    &ichorv1alpha1.TalosConfigPatchTarget{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{name: labelYes}}},
			Documents: docs,
		}}
	}
	bad := selector(rootedKey, unconvertibleDocs())
	fine := selector("harmless", []ichorv1alpha1.TalosConfigPatchDocument{{Kind: "SysctlConfig", SysctlConfig: &typedconfig.SysctlConfigV1Alpha1{Params: map[string]string{somaxconnKey: "1"}}}})

	v := &TalosMachineCustomValidator{
		APIReader: fake.NewClientBuilder().WithScheme(schemeOf(t)).WithObjects(bad, fine).Build(),
		Can:       func(context.Context, string, string, string, string, string) (bool, error) { return false, nil },
	}

	old := newTestMachine()
	old.Name = "m1"

	relabel := func(l map[string]string) *ichorv1alpha1.TalosMachine {
		m := old.DeepCopy()
		m.Spec.NodeLabels = l

		return m
	}

	_, err := v.ValidateUpdate(context.Background(), old, relabel(map[string]string{rootedKey: labelYes}))
	if err == nil || !strings.Contains(err.Error(), `"rooted"`) || !strings.Contains(err.Error(), "talosconfigpatches/node-root-fields") {
		t.Errorf("relabel under an unconvertible patch: %v", err)
	}

	if _, err := v.ValidateUpdate(context.Background(), old, relabel(map[string]string{"harmless": labelYes})); err != nil {
		t.Errorf("relabel under a convertible patch with no gated field: %v", err)
	}
}
