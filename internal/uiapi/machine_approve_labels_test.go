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

package uiapi

import (
	"context"
	"maps"
	"testing"

	"connectrpc.com/connect"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	pb "github.com/maeshinshin/ichor/gen/go/ichor/v1alpha1"
)

const (
	labelTier   = "tier"
	labelSite   = "site"
	labelGold   = "gold"
	labelSilver = "silver"
)

// Approving keeps the stored nodeLabels: an empty request (what ichor-ui and a bare `ichor approve node` send)
// changes nothing, and given labels are merged over them.
func TestApproveFromUIKeepsNodeLabels(t *testing.T) {
	for name, tc := range map[string]struct{ req, want map[string]string }{
		"none given":   {nil, map[string]string{labelTier: labelGold}},
		"empty":        {map[string]string{}, map[string]string{labelTier: labelGold}},
		"merged":       {map[string]string{labelSite: "a"}, map[string]string{labelTier: labelGold, labelSite: "a"}},
		"replaced key": {map[string]string{labelTier: labelSilver}, map[string]string{labelTier: labelSilver}},
	} {
		t.Run(name, func(t *testing.T) {
			m := testMachine()
			m.Spec.NodeLabels = map[string]string{labelTier: labelGold}

			c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(m).Build()
			s := &Server{Client: c}

			if _, err := s.ApproveMachine(context.Background(), connect.NewRequest(&pb.ApproveMachineRequest{
				Machine: objectRef(testNS, "m1"), Role: pb.MachineRole_MACHINE_ROLE_WORKER, NodeLabels: tc.req,
			})); err != nil {
				t.Fatal(err)
			}

			got := testMachine()
			if err := c.Get(context.Background(), client.ObjectKeyFromObject(got), got); err != nil {
				t.Fatal(err)
			}

			if !maps.Equal(got.Spec.NodeLabels, tc.want) {
				t.Errorf("nodeLabels = %v, want %v", got.Spec.NodeLabels, tc.want)
			}
		})
	}
}
