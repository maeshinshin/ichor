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
	"connectrpc.com/connect"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	pb "github.com/maeshinshin/ichor/gen/go/ichor/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/upgrade"
)

// An approval that names a disk and no installer image, or the cluster's own, stores none: the image follows the
// cluster and render resolves it (ADR 0076).
var _ = Describe("ApproveMachine installer default", func() {
	approve := func(mode, image string) *ichorv1alpha1.TalosMachine {
		cluster := newTestCluster("does-not-exist")

		if mode != "" {
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			cluster.Spec.Security = &ichorv1alpha1.TalosClusterSecurity{SecureBoot: &ichorv1alpha1.TalosClusterSecureBoot{Mode: mode}}
			Expect(k8sClient.Update(ctx, cluster)).To(Succeed())
		}

		m := newTestMachine(cluster.Name, strongTestIdentity("uuid-sb-"+mode+image), "", ichorv1alpha1.MachineApprovalStatePending)
		s := &Server{Client: k8sClient}

		_, err := s.ApproveMachine(ctx, connect.NewRequest(&pb.ApproveMachineRequest{
			Machine: objectRef(m.Namespace, m.Name), Role: pb.MachineRole_MACHINE_ROLE_WORKER,
			Install: &pb.MachineInstall{Disk: &pb.MachineDisk{DevPath: "/dev/sdz"}, Image: image},
		}))
		Expect(err).NotTo(HaveOccurred())

		return fetchTestMachine(m)
	}

	It("stores no image for an approval that names none or the cluster's own, whatever the mode", func() {
		for _, mode := range []string{"", ichorv1alpha1.SecureBootOff, ichorv1alpha1.SecureBootPreferred, ichorv1alpha1.SecureBootRequired} {
			Expect(approve(mode, "").Spec.Install.Image).To(BeEmpty(), mode)
			Expect(approve(mode, "factory.talos.dev/metal-installer/"+upgrade.DefaultSchematic+":"+fixtureTalos).Spec.Install.Image).To(BeEmpty(), mode)
		}
	})

	It("keeps an image the user named that is a pin", func() {
		Expect(approve(ichorv1alpha1.SecureBootRequired, "registry.example/installer:v1").Spec.Install.Image).To(Equal("registry.example/installer:v1"))
	})
})
