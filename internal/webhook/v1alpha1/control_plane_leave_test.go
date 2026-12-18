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
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
)

// cpLeaveValidator has clusters a and b (count 3) and n approved control planes cp1..cpn in a.
func cpLeaveValidator(t *testing.T, n int) (*TalosMachineCustomValidator, []*ichorv1alpha1.TalosMachine) {
	t.Helper()

	objs := []client.Object{}

	for _, name := range []string{"a", "b"} {
		c := &ichorv1alpha1.TalosCluster{Name: name, Namespace: testNamespace}
		c.Spec.ControlPlane.Count = 3
		c.Spec.Discovery = &ichorv1alpha1.TalosClusterDiscovery{CIDRs: []string{"10.0.1.0/24"}} // the endpoints below are declared
		objs = append(objs, c)
	}

	cps := []*ichorv1alpha1.TalosMachine{}

	for i := 1; i <= n; i++ {
		cp := newTestControlPlane("a", fmt.Sprintf("%02d", i))
		cp.Name = fmt.Sprintf("cp%d", i)
		cp.Spec.Endpoint = fmt.Sprintf("10.0.1.%d:50000", i)
		cp.Status.AppliedConfigHash = "converged"
		cps = append(cps, cp)
		objs = append(objs, cp)
	}

	reader := fake.NewClientBuilder().WithScheme(schemeOf(t)).WithObjects(objs...).Build()

	return &TalosMachineCustomValidator{APIReader: reader, Can: rightCheckFor(bgUnitHandler(t).Client)}, cps
}

func TestLastControlPlaneCannotLeaveByUpdate(t *testing.T) {
	t.Parallel()

	changes := map[string]func(m *ichorv1alpha1.TalosMachine){
		"re-roled":    func(m *ichorv1alpha1.TalosMachine) { m.Spec.Role = roleWorker },
		"moved":       func(m *ichorv1alpha1.TalosMachine) { m.Spec.ClusterRef = corev1.LocalObjectReference{Name: "b"} },
		"un-approved": func(m *ichorv1alpha1.TalosMachine) { m.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateRejected },
	}

	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			v, cps := cpLeaveValidator(t, 1)
			next := cps[0].DeepCopy()
			change(next)

			if _, err := v.ValidateUpdate(settingsCtx(bgUnitHolder, false), cps[0], next); err == nil {
				t.Fatal("the only control plane left its cluster by an update and was admitted")
			}
		})
	}
}

func TestControlPlaneUpdateRules(t *testing.T) {
	t.Parallel()

	// CheckControlPlaneQuorum allows 3 -> 2 (quorum of 3 is 2), so one of three may be un-approved.
	t.Run("un-approving one of three is admitted", func(t *testing.T) {
		t.Parallel()

		v, cps := cpLeaveValidator(t, 3)
		next := cps[0].DeepCopy()
		next.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateRejected

		if _, err := v.ValidateUpdate(settingsCtx(bgUnitHolder, false), cps[0], next); err != nil {
			t.Fatalf("3 -> 2 keeps quorum, got %v", err)
		}
	})

	t.Run("un-approving one of two is refused", func(t *testing.T) {
		t.Parallel()

		v, cps := cpLeaveValidator(t, 2)
		next := cps[0].DeepCopy()
		next.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateRejected

		if _, err := v.ValidateUpdate(settingsCtx(bgUnitHolder, false), cps[0], next); err == nil {
			t.Fatal("2 -> 1 breaks quorum and was admitted")
		}
	})

	t.Run("a pending control plane may change cluster and role", func(t *testing.T) {
		t.Parallel()

		v, cps := cpLeaveValidator(t, 1)
		old := cps[0].DeepCopy()
		old.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateRejected
		next := old.DeepCopy()
		next.Spec.Role = roleWorker
		next.Spec.ClusterRef = corev1.LocalObjectReference{Name: "b"}

		if _, err := v.ValidateUpdate(settingsCtx(bgUnitHolder, false), old, next); err != nil {
			t.Fatalf("a pending machine is freely editable, got %v", err)
		}
	})

	t.Run("an approved worker may be re-roled to control plane by an approver only, as before", func(t *testing.T) {
		t.Parallel()

		v, _ := cpLeaveValidator(t, 1)
		w := newTestMachine()
		w.Spec.ClusterRef = corev1.LocalObjectReference{Name: "a"}
		w.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateApproved
		next := w.DeepCopy()
		next.Spec.Hostname = "w"

		if _, err := v.ValidateUpdate(settingsCtx(bgUnitHolder, false), w, next); err != nil {
			t.Fatalf("an unrelated edit of an approved worker must pass, got %v", err)
		}
	})
}
