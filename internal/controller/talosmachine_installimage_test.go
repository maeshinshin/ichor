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

package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/render"
	"github.com/maeshinshin/ichor/pkg/secureboot"
)

// A machine whose install image follows the cluster (empty, or the default an older approval stored) renders
// the cluster's current installer. On a running node that is only an install-time field, so a cluster that
// upgraded must not leave its machines at InstallTimeOnlyChange or drifted.
var _ = Describe("TalosMachineReconciler with an install image that follows the cluster", func() {
	It("stays Converged, with no InstallTimeOnlyChange, after the cluster's version moved past an explicit default", func() {
		bundle, cluster, m := newTestFixture()

		got := fetchMachine(m)
		got.Spec.Install = &ichorv1alpha1.TalosMachineInstall{
			Disk: ichorv1alpha1.TalosMachineDisk{DevPath: provDisk}, Image: secureboot.ClusterInstallerImage(cluster, false),
		}
		Expect(k8sClient.Update(ctx, got)).To(Succeed())

		before, _, err := render.Render(cluster, fetchMachine(m), bundle, nil, nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		cluster.Spec.TalosVersion = "v1.14.4"
		Expect(k8sClient.Update(ctx, cluster)).To(Succeed())

		fake := &fakeTalosClient{current: before}
		reconcileOK(newTestReconciler(fake), m)

		Expect(fake.applyCalls).To(BeEmpty())

		got = fetchMachine(m)
		Expect(expectReady(got, metav1.ConditionTrue, reasonConverged).Message).NotTo(ContainSubstring("install"))
		_, hash, err := render.Render(cluster, got, bundle, nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Status.AppliedConfigHash).To(Equal(hash))
	})
})
