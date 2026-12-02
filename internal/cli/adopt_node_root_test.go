package cli

import (
	"context"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/ichorconfig"
	"github.com/maeshinshin/ichor/pkg/secureboot"
)

func TestAdoptRefusesNodeRootPatchFieldsWithoutTheRight(t *testing.T) {
	pod := ichorv1alpha1.TalosConfigPatch{Spec: ichorv1alpha1.TalosConfigPatchSpec{Config: &ichorconfig.Config{
		Machine: &ichorconfig.Machine{StaticPods: map[string]*ichorconfig.MachineStaticPodsEntry{"x": {}}},
	}}}
	plain := ichorv1alpha1.TalosConfigPatch{Spec: ichorv1alpha1.TalosConfigPatchSpec{Config: &ichorconfig.Config{
		Machine: &ichorconfig.Machine{Sysctls: map[string]string{"a": "1"}},
	}}}

	scheme, err := cliScheme()
	if err != nil {
		t.Fatal(err)
	}

	withRight := func(allowed bool) client.Client {
		return fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
				if s, ok := obj.(*authzv1.SelfSubjectAccessReview); ok {
					s.Status.Allowed = allowed
				}

				return nil
			},
		}).Build()
	}

	ctx := context.Background()

	if err := checkNodeRootRight(ctx, withRight(false), "ns", []ichorv1alpha1.TalosConfigPatch{plain}); err != nil {
		t.Errorf("a plain patch needs no right: %v", err)
	}

	if err := checkNodeRootRight(ctx, withRight(false), "ns", []ichorv1alpha1.TalosConfigPatch{plain, pod}); err == nil {
		t.Error("a static pod without the right was admitted")
	}

	if err := checkNodeRootRight(ctx, withRight(true), "ns", []ichorv1alpha1.TalosConfigPatch{pod}); err != nil {
		t.Errorf("a static pod with the right: %v", err)
	}
}

func TestCheckRegistriesRight(t *testing.T) {
	scheme, err := cliScheme()
	if err != nil {
		t.Fatal(err)
	}

	withRight := func(allowed bool) client.Client {
		return fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
				if s, ok := obj.(*authzv1.SelfSubjectAccessReview); ok {
					s.Status.Allowed = allowed
				}

				return nil
			},
		}).Build()
	}

	plain := &ichorv1alpha1.TalosCluster{}
	mirrored := &ichorv1alpha1.TalosCluster{Spec: ichorv1alpha1.TalosClusterSpec{
		Registries: []ichorv1alpha1.TalosClusterRegistry{{Host: "docker.io", Endpoints: []string{"https://m.example"}}},
	}}
	ctx := context.Background()

	if err := checkRegistriesRight(ctx, withRight(false), plain); err != nil {
		t.Errorf("no mirrors needs no right: %v", err)
	}

	if err := checkRegistriesRight(ctx, withRight(false), mirrored); err == nil {
		t.Error("mirrors without the right were admitted")
	}

	if err := checkRegistriesRight(ctx, withRight(true), mirrored); err != nil {
		t.Errorf("mirrors with the right: %v", err)
	}
}

func TestCheckInstallImageRight(t *testing.T) {
	scheme, err := cliScheme()
	if err != nil {
		t.Fatal(err)
	}

	withRight := func(allowed bool) client.Client {
		return fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
				if s, ok := obj.(*authzv1.SelfSubjectAccessReview); ok {
					s.Status.Allowed = allowed
				}

				return nil
			},
		}).Build()
	}

	cluster := &ichorv1alpha1.TalosCluster{Spec: ichorv1alpha1.TalosClusterSpec{TalosVersion: ver1143}}
	nodeWith := func(image string) *adoptNode {
		return &adoptNode{M: &ichorv1alpha1.TalosMachine{Spec: ichorv1alpha1.TalosMachineSpec{
			Install: &ichorv1alpha1.TalosMachineInstall{Image: image},
		}}}
	}
	own := secureboot.ClusterInstallerImage(cluster, false)
	foreign := "factory.talos.dev/installer/abc:" + ver1143
	ctx := context.Background()

	if err := checkInstallImageRight(ctx, withRight(false), cluster, []*adoptNode{nodeWith(""), nodeWith(own)}); err != nil {
		t.Errorf("no image, or the cluster's own, needs no right: %v", err)
	}

	if err := checkInstallImageRight(ctx, withRight(false), cluster, []*adoptNode{{M: &ichorv1alpha1.TalosMachine{}}}); err != nil {
		t.Errorf("a node with no spec.install needs no right: %v", err)
	}

	if err := checkInstallImageRight(ctx, withRight(false), cluster, []*adoptNode{nodeWith(own), nodeWith(foreign)}); err == nil {
		t.Error("a foreign installer image without the right was admitted")
	}

	if err := checkInstallImageRight(ctx, withRight(true), cluster, []*adoptNode{nodeWith(foreign)}); err != nil {
		t.Errorf("a foreign installer image with the right: %v", err)
	}
}

func TestCheckEndpointRight(t *testing.T) {
	scheme, err := cliScheme()
	if err != nil {
		t.Fatal(err)
	}

	withRight := func(allowed bool) client.Client {
		return fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
				if s, ok := obj.(*authzv1.SelfSubjectAccessReview); ok {
					s.Status.Allowed = allowed
				}

				return nil
			},
		}).Build()
	}

	node := func(addr string) *adoptNode {
		return &adoptNode{M: &ichorv1alpha1.TalosMachine{Spec: ichorv1alpha1.TalosMachineSpec{Endpoint: addr}}}
	}
	declared := &ichorv1alpha1.TalosCluster{Spec: ichorv1alpha1.TalosClusterSpec{
		Discovery: &ichorv1alpha1.TalosClusterDiscovery{Addresses: []string{"10.9.0.1"}, CIDRs: []string{"10.9.1.0/24"}},
	}}
	ctx := context.Background()

	if err := checkEndpointRight(ctx, withRight(false), declared, []*adoptNode{node("10.9.0.1"), node("10.9.1.7:50000")}); err != nil {
		t.Errorf("declared addresses need no right: %v", err)
	}

	if err := checkEndpointRight(ctx, withRight(false), declared, []*adoptNode{node("10.9.0.1"), node("10.9.2.1")}); err == nil {
		t.Error("an undeclared address without the right was admitted")
	}

	if err := checkEndpointRight(ctx, withRight(false), &ichorv1alpha1.TalosCluster{}, []*adoptNode{node("10.9.0.1")}); err == nil {
		t.Error("a fresh cluster declares no discovery, so any address needs the right")
	}

	if err := checkEndpointRight(ctx, withRight(true), &ichorv1alpha1.TalosCluster{}, []*adoptNode{node("10.9.0.1")}); err != nil {
		t.Errorf("an undeclared address with the right: %v", err)
	}
}
