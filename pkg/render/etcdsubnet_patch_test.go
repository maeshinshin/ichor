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

package render

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/ichorconfig"
	"github.com/maeshinshin/ichor/pkg/typedconfig"
)

func etcdSubnetPatch(subnet string) ichorv1alpha1.TalosConfigPatch {
	return ichorv1alpha1.TalosConfigPatch{
		Namespace: testNamespace, Name: "etcd-subnet",
		Spec: ichorv1alpha1.TalosConfigPatchSpec{
			ClusterRef: corev1.LocalObjectReference{Name: testClusterName},
			Layer:      layerCluster,
			Config: &ichorconfig.Config{Cluster: &ichorconfig.Cluster{
				Etcd: &typedconfig.EtcdConfig{EtcdAdvertisedSubnets: []string{subnet}},
			}},
		},
	}
}

// A static control plane's etcd subnet is Ichor's; a patch that also sets cluster.etcd.advertisedSubnets would
// append to it, so the render refuses (ADR 0138). A machine without the injected subnet takes the patch alone.
func TestEtcdAdvertisedSubnetsPatchConflict(t *testing.T) {
	static := testMachine("cp1", roleControlPlane, nil)
	static.Spec.Network = &ichorv1alpha1.TalosMachineNetwork{
		MAC: testNICMAC, Addressing: ichorv1alpha1.MachineAddressingStatic, Addresses: []string{"10.0.0.10/24"},
	}
	cluster := testCluster("false")
	patch := []ichorv1alpha1.TalosConfigPatch{etcdSubnetPatch("192.168.50.0/24")}

	_, _, err := Render(cluster, static, testBundle(t), patch, nil)
	if err == nil || !strings.Contains(err.Error(), "advertisedSubnets") ||
		!strings.Contains(err.Error(), "spec.network.addresses") {
		t.Fatalf("want an advertisedSubnets conflict naming spec.network.addresses, got %v", err)
	}

	out := mustRender(t, cluster, static, testBundle(t), nil)
	requireAll(t, out, "- 10.0.0.0/24")

	dhcp := testMachine("cp1", roleControlPlane, nil)
	dhcp.Spec.Network = &ichorv1alpha1.TalosMachineNetwork{
		MAC: testNICMAC, Addressing: ichorv1alpha1.MachineAddressingDHCP,
	}
	out = mustRender(t, cluster, dhcp, testBundle(t), patch)
	requireAll(t, out, "- 192.168.50.0/24")
}
