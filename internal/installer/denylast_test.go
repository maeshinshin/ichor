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

package installer

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const policiesSource = "../../config/cilium-network-policy/policies.yaml"

func names(objs []*unstructured.Unstructured) []string {
	out := make([]string, 0, len(objs))
	for _, o := range objs {
		out = append(out, o.GetName())
	}

	return out
}

// A default deny applied before an allow cuts the pods the allow serves off until the allow lands.
func TestPoliciesSourceHasDefaultDenyLast(t *testing.T) {
	b, err := os.ReadFile(policiesSource)
	if err != nil {
		t.Fatal(err)
	}

	objs, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}

	if got := names(objs); len(got) != 4 || got[len(got)-1] != "default-deny" {
		t.Fatalf("policies.yaml is in order %v; default-deny must be last", got)
	}
}

func TestDefaultDenyLast(t *testing.T) {
	in, err := Decode([]byte(`kind: A
metadata: {name: x-default-deny}
---
kind: CiliumNetworkPolicy
metadata: {name: ichor-default-deny}
---
kind: CiliumNetworkPolicy
metadata: {name: b}
---
kind: CiliumNetworkPolicy
metadata: {name: a}
`))
	if err != nil {
		t.Fatal(err)
	}

	// Only a CiliumNetworkPolicy counts; the others keep their order.
	if got, want := names(DefaultDenyLast(in)), []string{"x-default-deny", "b", "a", "ichor-default-deny"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func denyLastFixture(t *testing.T, failName string) (client.Client, *[]string) {
	t.Helper()

	crd := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1", "kind": kindCRD,
		"metadata": map[string]any{"name": ciliumPolicyCRD},
		"status":   map[string]any{"conditions": []any{map[string]any{"type": "Established", "status": "True"}}},
	}}

	var created []string

	c := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithObjects(crd).WithInterceptorFuncs(interceptor.Funcs{
		Apply: func(_ context.Context, _ client.WithWatch, obj runtime.ApplyConfiguration, _ ...client.ApplyOption) error {
			name := obj.(interface{ GetName() string }).GetName()
			if name == failName {
				return errors.New("boom")
			}

			created = append(created, name)

			return nil
		},
	}).Build()

	return c, &created
}

func applyPolicies(t *testing.T, c client.Client) error {
	t.Helper()

	b, err := os.ReadFile(policiesSource)
	if err != nil {
		t.Fatal(err)
	}

	objs, err := networkPolicies(context.Background(), c, Options{NetworkPolicies: b, CNIDetected: detectedCilium, Log: io.Discard})
	if err != nil {
		t.Fatal(err)
	}

	ready := func(context.Context, client.Client, *unstructured.Unstructured) error { return nil }

	return applyStep(context.Background(), c, Options{Ready: ready, Log: io.Discard}, "policies", objs)
}

func TestInstallerAppliesNoDenyWhenAnAllowFails(t *testing.T) {
	c, created := denyLastFixture(t, "ui")

	if err := applyPolicies(t, c); err == nil {
		t.Fatal("applying succeeded although the ui allow failed")
	}

	if slices.Contains(*created, "default-deny") {
		t.Fatalf("default-deny was created although the ui allow failed: %v", *created)
	}
}

func TestInstallerAppliesDefaultDenyLast(t *testing.T) {
	c, created := denyLastFixture(t, "")

	if err := applyPolicies(t, c); err != nil {
		t.Fatal(err)
	}

	if len(*created) != 4 || (*created)[3] != "default-deny" {
		t.Fatalf("created %v; want all four, default-deny last", *created)
	}
}
