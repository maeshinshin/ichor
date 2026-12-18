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
	"errors"
	"net/netip"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/ichorconfig"
)

const secNewKubeVersion = "v1.36.6"

func secTestCluster(s *ichorv1alpha1.TalosClusterSecurity) *ichorv1alpha1.TalosCluster {
	c := newTestCluster()
	c.Name = "c"
	c.Spec.Security = s

	return c
}

func fixedSource(addr string) SourceResolver {
	return func(context.Context, string) (netip.Addr, error) { return netip.MustParseAddr(addr), nil }
}

func firewallSecurity() *ichorv1alpha1.TalosClusterSecurity {
	return &ichorv1alpha1.TalosClusterSecurity{Firewall: &ichorv1alpha1.TalosClusterFirewall{
		Enabled: true, ControllerCIDRs: []string{"192.168.10.0/24"}, NodeCIDRs: []string{"10.0.0.0/24"},
	}}
}

func TestSecurityFirewallAdmission(t *testing.T) {
	ctx := context.Background()

	t.Run("a controller inside controllerCIDRs is admitted", func(t *testing.T) {
		v := &TalosClusterCustomValidator{ControllerSource: fixedSource("192.168.10.9")}
		if _, err := v.ValidateCreate(ctx, secTestCluster(firewallSecurity())); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a controller outside controllerCIDRs is refused, on create and update", func(t *testing.T) {
		v := &TalosClusterCustomValidator{ControllerSource: fixedSource("172.31.0.4")}

		_, err := v.ValidateCreate(ctx, secTestCluster(firewallSecurity()))
		if err == nil || !strings.Contains(err.Error(), "172.31.0.4") || !strings.Contains(err.Error(), "controllerCIDRs") {
			t.Fatalf("want a refusal naming the controller address, got %v", err)
		}

		if _, err := v.ValidateUpdate(ctx, secTestCluster(nil), secTestCluster(firewallSecurity())); err == nil {
			t.Fatal("enabling the firewall on an existing cluster must be checked too")
		}
	})

	t.Run("an address that cannot be found is not guessed at", func(t *testing.T) {
		v := &TalosClusterCustomValidator{ControllerSource: func(context.Context, string) (netip.Addr, error) {
			return netip.Addr{}, errors.New("no route")
		}}

		if _, err := v.ValidateCreate(ctx, secTestCluster(firewallSecurity())); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("enabled without sources is refused", func(t *testing.T) {
		v := &TalosClusterCustomValidator{ControllerSource: fixedSource("192.168.10.9")}
		s := firewallSecurity()
		s.Firewall.NodeCIDRs = nil

		if _, err := v.ValidateCreate(ctx, secTestCluster(s)); err == nil {
			t.Fatal("want an error")
		}
	})

	t.Run("a cluster without the option never resolves the controller address", func(t *testing.T) {
		v := &TalosClusterCustomValidator{ControllerSource: func(context.Context, string) (netip.Addr, error) {
			t.Fatal("resolver called")

			return netip.Addr{}, nil
		}}

		if _, err := v.ValidateCreate(ctx, secTestCluster(nil)); err != nil {
			t.Fatal(err)
		}

		if _, err := v.ValidateCreate(ctx, secTestCluster(&ichorv1alpha1.TalosClusterSecurity{Firewall: &ichorv1alpha1.TalosClusterFirewall{}})); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSecurityContractAndKMS(t *testing.T) {
	ctx := context.Background()
	v := &TalosClusterCustomValidator{}

	old := secTestCluster(&ichorv1alpha1.TalosClusterSecurity{PodSecurity: &ichorv1alpha1.TalosClusterPodSecurity{Enforce: "restricted"}})
	old.Spec.VersionContract = "v1.12"

	if _, err := v.ValidateCreate(ctx, old); err == nil || !strings.Contains(err.Error(), "v1.14") {
		t.Fatalf("podSecurity on v1.12 must be refused, got %v", err)
	}

	kms := secTestCluster(&ichorv1alpha1.TalosClusterSecurity{DiskEncryption: &ichorv1alpha1.TalosClusterDiskEncryption{
		Type: "kms", KMSEndpoint: "grpc://kms:4443",
	}})
	if _, err := v.ValidateCreate(ctx, kms); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plaintext KMS must be refused, got %v", err)
	}
}

func TestSecurityFirewallCoversMachines(t *testing.T) {
	ctx := context.Background()

	scheme := schemeOf(t)

	mach := func(name, role, endpoint string) *ichorv1alpha1.TalosMachine {
		return &ichorv1alpha1.TalosMachine{
			Name: name, Namespace: testNamespace,
			Spec: ichorv1alpha1.TalosMachineSpec{
				ClusterRef: corev1.LocalObjectReference{Name: "c"}, Role: role, Endpoint: endpoint,
				ApprovalState: ichorv1alpha1.MachineApprovalStateApproved,
			},
		}
	}

	v := &TalosClusterCustomValidator{
		ControllerSource: fixedSource("192.168.10.9"),
		APIReader: fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			mach("cp", roleControlPlane, "10.0.0.10:50000"), mach("w", "worker", "10.0.0.20"),
		).Build(),
	}

	t.Run("controlPlaneCIDRs that exclude a control plane are refused", func(t *testing.T) {
		s := firewallSecurity()
		s.Firewall.ControlPlaneCIDRs = []string{"10.0.0.99/32"}

		_, err := v.ValidateUpdate(ctx, secTestCluster(nil), secTestCluster(s))
		if err == nil || !strings.Contains(err.Error(), "controlPlaneCIDRs") || !strings.Contains(err.Error(), "10.0.0.10") {
			t.Fatalf("want a refusal naming the control plane address, got %v", err)
		}
	})

	t.Run("nodeCIDRs that exclude a machine only warn", func(t *testing.T) {
		s := firewallSecurity()
		s.Firewall.NodeCIDRs = []string{"10.0.0.0/28"}
		s.Firewall.TalosAPICIDRs = []string{"172.16.0.0/12"}

		warns, err := v.ValidateUpdate(ctx, secTestCluster(nil), secTestCluster(s))
		if err != nil {
			t.Fatalf("Ichor's own path is intact: %v", err)
		}

		if len(warns) != 1 || !strings.Contains(warns[0], "nodeCIDRs") || !strings.Contains(warns[0], "10.0.0.20") {
			t.Fatalf("want a warning naming the worker address, got %v", warns)
		}
	})

	t.Run("covering CIDRs are admitted, an empty talosAPICIDRs warns", func(t *testing.T) {
		s := firewallSecurity()
		s.Firewall.ControlPlaneCIDRs = []string{"10.0.0.10/32"}

		warns, err := v.ValidateUpdate(ctx, secTestCluster(nil), secTestCluster(s))
		if err != nil {
			t.Fatal(err)
		}

		if len(warns) != 1 || !strings.Contains(warns[0], "talosAPICIDRs") {
			t.Fatalf("want one warning about talosAPICIDRs, got %v", warns)
		}

		s.Firewall.TalosAPICIDRs = []string{"172.16.0.0/12"}

		if warns, err = v.ValidateUpdate(ctx, secTestCluster(nil), secTestCluster(s)); err != nil || len(warns) != 0 {
			t.Fatalf("want no warning, got %v %v", warns, err)
		}
	})
}

func TestSecurityDiskEncryptionNeedsConfirmation(t *testing.T) {
	ctx := context.Background()

	scheme := schemeOf(t)

	machine := &ichorv1alpha1.TalosMachine{
		Name: "m1", Namespace: testNamespace,
		Spec: ichorv1alpha1.TalosMachineSpec{
			ClusterRef:    corev1.LocalObjectReference{Name: "c"},
			Role:          roleControlPlane,
			ApprovalState: ichorv1alpha1.MachineApprovalStateApproved,
		},
	}

	enc := func(typ string) *ichorv1alpha1.TalosClusterSecurity {
		return &ichorv1alpha1.TalosClusterSecurity{
			DiskEncryption: &ichorv1alpha1.TalosClusterDiskEncryption{Type: typ},
			SecureBoot:     &ichorv1alpha1.TalosClusterSecureBoot{Mode: "Preferred"},
		}
	}

	withMachines := &TalosClusterCustomValidator{APIReader: fake.NewClientBuilder().WithScheme(scheme).WithObjects(machine).Build()}
	empty := &TalosClusterCustomValidator{APIReader: fake.NewClientBuilder().WithScheme(scheme).Build()}

	t.Run("a cluster with approved machines is refused without the annotation", func(t *testing.T) {
		_, err := withMachines.ValidateUpdate(ctx, secTestCluster(nil), secTestCluster(enc("tpm")))
		if err == nil || !strings.Contains(err.Error(), ichorv1alpha1.TalosClusterDiskEncryptionConfirmAnnotation) {
			t.Fatalf("want a refusal naming the annotation, got %v", err)
		}
	})

	t.Run("the annotation confirms it", func(t *testing.T) {
		c := secTestCluster(enc("tpm"))
		c.Annotations = map[string]string{ichorv1alpha1.TalosClusterDiskEncryptionConfirmAnnotation: annotationTrue}

		if _, err := withMachines.ValidateUpdate(ctx, secTestCluster(nil), c); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a cluster without machines needs no confirmation", func(t *testing.T) {
		if _, err := empty.ValidateUpdate(ctx, secTestCluster(nil), secTestCluster(enc("nodeID"))); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an unrelated edit of an encrypted cluster is not asked again", func(t *testing.T) {
		old := secTestCluster(enc("tpm"))
		changed := old.DeepCopy()
		changed.Spec.KubernetesVersion = secNewKubeVersion

		if _, err := withMachines.ValidateUpdate(ctx, old, changed); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("changing the key type is asked again", func(t *testing.T) {
		if _, err := withMachines.ValidateUpdate(ctx, secTestCluster(enc("tpm")), secTestCluster(enc("nodeID"))); err == nil {
			t.Fatal("want a refusal")
		}
	})
}

func TestTalosAPIAccessInPatch(t *testing.T) {
	ctx := context.Background()
	on := true

	patch := func(roles ...string) *ichorv1alpha1.TalosConfigPatch {
		return configPatch("access", &ichorconfig.Config{Machine: &ichorconfig.Machine{Features: &ichorconfig.MachineFeatures{
			KubernetesTalosAPIAccess: &ichorconfig.MachineFeaturesKubernetesTalosAPIAccess{
				Enabled: &on, AllowedRoles: roles, AllowedKubernetesNamespaces: []string{"ops"},
			},
		}}})
	}

	t.Run("os:admin is admitted with a warning naming it", func(t *testing.T) {
		warnings, err := dryRenderValidator(t).ValidateCreate(ctx, patch("os:reader", "os:admin"))
		if err != nil {
			t.Fatalf("a user's choice for their own cluster must not be refused: %v", err)
		}

		if len(warnings) != 2 || !strings.Contains(warnings[0], "os:admin") || !strings.Contains(warnings[1], "ops") {
			t.Fatalf("want an os:admin warning and the general one, got %v", warnings)
		}

		if _, err := dryRenderValidator(t).ValidateUpdate(ctx, patch("os:reader"), patch("os:admin")); err != nil {
			t.Fatalf("update: %v", err)
		}
	})

	t.Run("a cluster-layer patch is admitted (it renders on control planes only)", func(t *testing.T) {
		if _, err := dryRenderValidator(t).ValidateCreate(ctx, patch("os:reader")); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("os:reader is admitted with one warning", func(t *testing.T) {
		warnings, err := dryRenderValidator(t).ValidateCreate(ctx, patch("os:reader"))
		if err != nil || len(warnings) != 1 {
			t.Fatalf("want admitted with one warning, got %v, %v", warnings, err)
		}
	})

	t.Run("an update that leaves the documents alone is not re-checked", func(t *testing.T) {
		old, same := patch("os:admin"), patch("os:admin")

		warnings, err := dryRenderValidator(t).ValidateUpdate(ctx, old, same)
		if err != nil || len(warnings) != 0 {
			t.Fatalf("stored patch must stay editable and silent: %v, %v", warnings, err)
		}
	})

	t.Run("disabled access is silent", func(t *testing.T) {
		p := patch("os:admin")
		off := false
		p.Spec.Config.Machine.Features.KubernetesTalosAPIAccess.Enabled = &off

		warnings, err := dryRenderValidator(t).ValidateCreate(ctx, p)
		if err != nil || len(warnings) != 0 {
			t.Fatalf("want silence, got %v, %v", warnings, err)
		}
	})
}

func TestSecurityTPMNeedsSecureBoot(t *testing.T) {
	ctx := context.Background()
	v := &TalosClusterCustomValidator{APIReader: fake.NewClientBuilder().WithScheme(schemeOf(t)).Build()}

	tpm := func(mode string) *ichorv1alpha1.TalosClusterSecurity {
		s := &ichorv1alpha1.TalosClusterSecurity{DiskEncryption: &ichorv1alpha1.TalosClusterDiskEncryption{Type: "tpm"}}
		if mode != "" {
			s.SecureBoot = &ichorv1alpha1.TalosClusterSecureBoot{Mode: mode}
		}

		return s
	}

	for _, mode := range []string{"", "Off"} {
		_, err := v.ValidateCreate(ctx, secTestCluster(tpm(mode)))
		if err == nil || !strings.Contains(err.Error(), "SecureBoot") || !strings.Contains(err.Error(), "nodeID") {
			t.Errorf("create with mode %q: want a refusal naming SecureBoot and nodeID, got %v", mode, err)
		}

		if _, err := v.ValidateUpdate(ctx, secTestCluster(nil), secTestCluster(tpm(mode))); err == nil {
			t.Errorf("update with mode %q: want a refusal", mode)
		}
	}

	for _, mode := range []string{"Preferred", "Required"} {
		if _, err := v.ValidateCreate(ctx, secTestCluster(tpm(mode))); err != nil {
			t.Errorf("mode %s: %v", mode, err)
		}
	}

	nodeID := &ichorv1alpha1.TalosClusterSecurity{DiskEncryption: &ichorv1alpha1.TalosClusterDiskEncryption{Type: "nodeID"}}
	if _, err := v.ValidateCreate(ctx, secTestCluster(nodeID)); err != nil {
		t.Errorf("nodeID without SecureBoot: %v", err)
	}
}
