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

const labelYes = "yes"

// A label change that brings a machine under a selector patch holding a static pod needs the node-root verb (ADR 0176).
func TestRelabelUnderNodeRootPatch(t *testing.T) {
	selector := func(name string, cfg *ichorconfig.Config) *ichorv1alpha1.TalosConfigPatch {
		return &ichorv1alpha1.TalosConfigPatch{Name: name, Namespace: testNamespace, Spec: ichorv1alpha1.TalosConfigPatchSpec{
			ClusterRef: corev1.LocalObjectReference{Name: testClusterName}, Layer: "selector",
			Target: &ichorv1alpha1.TalosConfigPatchTarget{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{name: labelYes}}},
			Config: cfg,
		}}
	}
	pod := &ichorconfig.Config{Machine: &ichorconfig.Machine{StaticPods: map[string]*ichorconfig.MachineStaticPodsEntry{
		"pod": {Pod: &typedconfig.PodSubset{Spec: &corev1.PodSpec{HostPID: true}}},
	}}}
	plain := &ichorconfig.Config{Machine: &ichorconfig.Machine{Sysctls: map[string]string{"net.core.somaxconn": "1"}}}

	v := &TalosMachineCustomValidator{
		APIReader: fake.NewClientBuilder().WithScheme(schemeOf(t)).WithObjects(selector("rooted", pod), selector("harmless", plain)).Build(),
		Can:       func(context.Context, string, string, string, string, string) (bool, error) { return false, nil },
	}

	old := newTestMachine()
	old.Name = "m1"

	relabel := func(l map[string]string) *ichorv1alpha1.TalosMachine {
		m := old.DeepCopy()
		m.Spec.NodeLabels = l

		return m
	}

	_, err := v.ValidateUpdate(context.Background(), old, relabel(map[string]string{"rooted": labelYes}))
	if err == nil || !strings.Contains(err.Error(), `"rooted"`) || !strings.Contains(err.Error(), "talosconfigpatches/node-root-fields") {
		t.Errorf("relabel under a static-pod patch: %v", err)
	}

	if _, err := v.ValidateUpdate(context.Background(), old, relabel(map[string]string{"harmless": labelYes})); err != nil {
		t.Errorf("relabel under a patch with no gated field: %v", err)
	}
}
