package v1alpha1

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/secureboot"
	"github.com/maeshinshin/ichor/pkg/upgrade"
)

// A machine install image other than the cluster's own installer needs update on
// talosconfigpatches/node-root-fields, which only ichor-admin holds (ADR 0176).
var _ = Describe("TalosMachine spec.install.image", func() {
	const (
		operator = "install-image-operator"
		admin    = "install-image-admin"
		evil     = "evil.example/installer:v1.14.0"
	)

	var cluster *ichorv1alpha1.TalosCluster

	disk := ichorv1alpha1.TalosMachineDisk{WWID: "naa.1"}

	// machine creates a pending machine (as the test admin) with install image img.
	machine := func(img string) *ichorv1alpha1.TalosMachine {
		m := newTestMachine()
		m.Spec.ClusterRef.Name = cluster.Name
		m.Spec.Install = &ichorv1alpha1.TalosMachineInstall{Disk: disk, Image: img}
		Expect(k8sClient.Create(ctx, m)).To(Succeed())
		DeferCleanup(func() { forceDelete(m) })

		return m
	}
	approve := func(m *ichorv1alpha1.TalosMachine, c client.Client) error {
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), m)).To(Succeed())
		m.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateApproved

		return c.Update(ctx, m)
	}

	BeforeEach(func() {
		bindRole("install-image-operator", operator, rolesOf("ichor_operator_role.yaml")...)
		bindRole("install-image-admin", admin, rolesOf("ichor_admin_role.yaml")...)

		cluster = newTestCluster()
		Expect(k8sClient.Create(ctx, cluster)).To(Succeed())
		DeferCleanup(func() { forceDelete(cluster) })
	})

	It("refuses an operator setting a custom image on a pending machine", func() {
		m := machine("")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), m)).To(Succeed())
		m.Spec.Install.Image = evil
		Expect(asUser(operator).Update(ctx, m)).To(MatchError(And(
			ContainSubstring("spec.install.image"), ContainSubstring("talosconfigpatches/node-root-fields"))))

	})

	It("refuses an operator setting a custom image on an approved machine", func() {
		m := machine("")
		Expect(approve(m, asUser(operator))).To(Succeed())
		m.Spec.Install.Image = evil
		Expect(asUser(operator).Update(ctx, m)).To(MatchError(ContainSubstring("talosconfigpatches/node-root-fields")))
	})

	It("admits an operator the cluster's own installer, an empty image, and an unrelated edit of a custom one", func() {
		m := machine("")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), m)).To(Succeed())
		m.Spec.Install.Image = secureboot.ClusterInstallerImage(cluster, false)
		Expect(asUser(operator).Update(ctx, m)).To(Succeed())
		m.Spec.Install.Image = ""
		Expect(asUser(operator).Update(ctx, m)).To(Succeed())

		held := machine(evil) // written by the test admin
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(held), held)).To(Succeed())
		held.Spec.Hostname = "renamed"
		Expect(asUser(operator).Update(ctx, held)).To(Succeed())
	})

	It("admits an operator the cluster's installer at an older version, in either variant, but not another host or schematic", func() {
		m := machine("")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), m)).To(Succeed())

		for _, img := range []string{
			"factory.talos.dev/metal-installer/" + upgrade.DefaultSchematic + ":v1.13.0",
			"factory.talos.dev/metal-installer-secureboot/" + upgrade.DefaultSchematic + ":v1.13.0",
		} {
			m.Spec.Install.Image = img
			Expect(asUser(operator).Update(ctx, m)).To(Succeed(), img)
		}

		for _, img := range []string{
			"registry.example.test/metal-installer/" + upgrade.DefaultSchematic + ":v1.13.0",
			"factory.talos.dev/metal-installer/" + strings.Repeat("a", 64) + ":v1.13.0",
		} {
			m.Spec.Install.Image = img
			Expect(asUser(operator).Update(ctx, m)).To(MatchError(ContainSubstring("talosconfigpatches/node-root-fields")), img)
		}
	})

	It("admits an admin a custom image", func() {
		m := machine("")
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(m), m)).To(Succeed())
		m.Spec.Install.Image = evil
		Expect(asUser(admin).Update(ctx, m)).To(Succeed())
	})
})
