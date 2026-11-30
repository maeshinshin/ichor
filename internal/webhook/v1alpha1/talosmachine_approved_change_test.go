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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
)

const approvedNodeAddr = "10.0.0.2:50000"

// approvedChangeFixture is an approved worker in cluster a; clusters a and b both list its address
// in discovery. The returned slice records every right asked of Can.
func approvedChangeFixture(t *testing.T, allow bool) (*TalosMachineCustomValidator, *ichorv1alpha1.TalosMachine, *[]string) {
	t.Helper()

	mk := func(name string) *ichorv1alpha1.TalosCluster {
		c := &ichorv1alpha1.TalosCluster{Name: name, Namespace: testNamespace}
		c.Spec.Discovery = &ichorv1alpha1.TalosClusterDiscovery{Addresses: []string{"10.0.0.2"}}

		return c
	}

	m := newTestMachine()
	m.Name = "m1"
	m.Spec.ClusterRef = corev1.LocalObjectReference{Name: "a"}
	m.Spec.Endpoint = approvedNodeAddr
	m.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateApproved

	asked := &[]string{}
	v := &TalosMachineCustomValidator{
		APIReader: fake.NewClientBuilder().WithScheme(schemeOf(t)).WithObjects(mk("a"), mk("b")).Build(),
		Can: func(_ context.Context, verb, _, sub, _, _ string) (bool, error) {
			*asked = append(*asked, verb+" "+sub)
			return allow, nil
		},
	}

	return v, m, asked
}

func TestApprovedMachineMovedToAnotherClusterNeedsApprove(t *testing.T) {
	t.Parallel()

	v, old, asked := approvedChangeFixture(t, false)
	moved := old.DeepCopy()
	moved.Spec.ClusterRef.Name = "b"

	_, err := v.ValidateUpdate(context.Background(), old, moved)
	if err == nil || !strings.Contains(err.Error(), ichorv1alpha1.MachineApproveVerb) {
		t.Fatalf("a move without approve must be refused naming the right, got %v", err)
	}

	want := ichorv1alpha1.MachineApproveVerb + " " + ichorv1alpha1.MachineApprovalSubresource
	if !strings.Contains(strings.Join(*asked, ","), want) {
		t.Fatalf("rights asked %v should include %q", *asked, want)
	}

	v, old, _ = approvedChangeFixture(t, true)
	moved = old.DeepCopy()
	moved.Spec.ClusterRef.Name = "b"

	if _, err := v.ValidateUpdate(context.Background(), old, moved); err != nil {
		t.Fatalf("with approve a move is admitted, got %v", err)
	}
}

func TestApprovedWorkerPromotedToControlplaneNeedsApprove(t *testing.T) {
	t.Parallel()

	v, old, _ := approvedChangeFixture(t, false)
	promoted := old.DeepCopy()
	promoted.Spec.Role = roleControlPlane

	_, err := v.ValidateUpdate(context.Background(), old, promoted)
	if err == nil || !strings.Contains(err.Error(), ichorv1alpha1.MachineApproveVerb) {
		t.Fatalf("a promotion without approve must be refused naming the right, got %v", err)
	}
}

func TestApprovedMachineEditsThatNeedNoApprove(t *testing.T) {
	t.Parallel()

	v, old, _ := approvedChangeFixture(t, false)

	old.Spec.Role = roleControlPlane
	demoted := old.DeepCopy()
	demoted.Spec.Role = roleWorker

	// An approved control plane is an etcd member: it cannot be re-roled in place (control_plane_leave_test.go).
	if _, err := v.ValidateUpdate(context.Background(), old, demoted); err == nil {
		t.Fatal("controlplane to worker must be refused")
	}

	old.Spec.Role = roleWorker
	renamed := old.DeepCopy()
	renamed.Spec.Hostname = "other"

	if _, err := v.ValidateUpdate(context.Background(), old, renamed); err != nil {
		t.Fatalf("an unrelated edit is admitted without approve, got %v", err)
	}
}
