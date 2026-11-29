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
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// applyRealPolicies runs init's policy step over config/cilium-network-policy/policies.yaml with a
// client that fails the Apply of the policy named failName, and returns the names it created.
func applyRealPolicies(t *testing.T, failName string) ([]string, error) {
	t.Helper()

	b, err := os.ReadFile("../../config/cilium-network-policy/policies.yaml")
	if err != nil {
		t.Fatal(err)
	}

	var created []string

	c := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(ciliumDaemonSetObj(1, 1), ciliumCRDObj(true)).
		WithInterceptorFuncs(interceptor.Funcs{
			Apply: func(_ context.Context, _ client.WithWatch, obj runtime.ApplyConfiguration, _ ...client.ApplyOption) error {
				name := obj.(interface{ GetName() string }).GetName()
				if name == failName {
					return errors.New("boom")
				}

				created = append(created, name)

				return nil
			},
		}).Build()

	err = applyNetworkPolicies(context.Background(), c, b, cniCilium, time.Second, time.Millisecond, io.Discard)

	return created, err
}

func TestApplyNetworkPolicies_NoDenyWhenAnAllowFails(t *testing.T) {
	created, err := applyRealPolicies(t, "ui")
	if err == nil {
		t.Fatal("applying succeeded although the ui allow failed")
	}

	if slices.Contains(created, "default-deny") {
		t.Fatalf("default-deny was created although the ui allow failed: %v", created)
	}
}

func TestApplyNetworkPolicies_DefaultDenyIsLast(t *testing.T) {
	created, err := applyRealPolicies(t, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(created) != 4 || created[3] != "default-deny" {
		t.Fatalf("created %v; want all four, default-deny last", created)
	}
}
