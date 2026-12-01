package v1alpha1

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/deleteguard"
	"github.com/maeshinshin/ichor/pkg/upgrade"
)

// spec.imageFactoryURL and spec.schematic.id choose the installer image every node boots, so setting or
// changing them needs update on talosclusters/image-source, which only ichor-admin holds (ADR 0176).
var _ = Describe("Image source gate on TalosCluster", func() {
	const (
		operator = "image-source-gate-operator"
		admin    = "image-source-gate-admin"
		storage  = "system:serviceaccount:" + testNamespace + ":" + ichorv1alpha1.StorageExtensionsServiceAccount
	)

	var cluster *ichorv1alpha1.TalosCluster

	BeforeEach(func() {
		bindRole("image-source-gate-operator", operator, rolesOf("ichor_operator_role.yaml")...)
		bindRole("image-source-gate-admin", admin, append(rolesOf("ichor_operator_role.yaml"), rolesOf("ichor_admin_role.yaml")...)...)
		bindRole("image-source-gate-storage", storage, rolesOf("ichor_operator_role.yaml")...)

		cluster = newTestCluster()
		Expect(k8sClient.Create(ctx, cluster)).To(Succeed())
		DeferCleanup(func() {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), cluster); err != nil {
				return
			}

			cluster.Annotations = map[string]string{deleteguard.AllowDeleteAnnotation: deleteguard.AllowDeleteValue}
			Expect(k8sClient.Update(ctx, cluster)).To(Succeed())
			Expect(k8sClient.Delete(ctx, cluster)).To(Succeed())
		})
	})

	edit := func(user string, f func(*ichorv1alpha1.TalosCluster)) error {
		c := &ichorv1alpha1.TalosCluster{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), c)).To(Succeed())
		f(c)

		return asUser(user).Update(ctx, c)
	}

	setURL := func(c *ichorv1alpha1.TalosCluster) { c.Spec.ImageFactoryURL = "https://evil.example" }
	setID := func(c *ichorv1alpha1.TalosCluster) {
		c.Spec.Schematic = &ichorv1alpha1.TalosClusterSchematic{ID: "abc"}
	}

	It("refuses an operator who sets imageFactoryURL", func() {
		Expect(edit(operator, setURL)).To(MatchError(ContainSubstring("talosclusters/image-source")))
	})

	It("refuses an operator who sets schematic.id", func() {
		Expect(edit(operator, setID)).To(MatchError(ContainSubstring("talosclusters/image-source")))
	})

	It("admits an admin who sets both", func() {
		Expect(edit(admin, func(c *ichorv1alpha1.TalosCluster) { setURL(c); setID(c) })).To(Succeed())
	})

	It("admits an operator who edits an unrelated field", func() {
		Expect(edit(operator, func(c *ichorv1alpha1.TalosCluster) { c.Labels = map[string]string{"a": "b"} })).To(Succeed())
	})

	It("admits an operator who resets both fields to the default", func() {
		Expect(edit(admin, func(c *ichorv1alpha1.TalosCluster) { setURL(c); setID(c) })).To(Succeed())
		Expect(edit(operator, func(c *ichorv1alpha1.TalosCluster) {
			c.Spec.ImageFactoryURL, c.Spec.Schematic = "", nil
		})).To(Succeed())
		Expect(edit(admin, setURL)).To(Succeed())
		Expect(edit(operator, func(c *ichorv1alpha1.TalosCluster) { c.Spec.ImageFactoryURL = ichorv1alpha1.DefaultImageFactoryURL })).To(Succeed())
	})

	It("admits the storage-extensions identity setting schematic.id from unset and from the stock schematic", func() {
		Expect(edit(storage, setID)).To(Succeed())
		Expect(edit(admin, func(c *ichorv1alpha1.TalosCluster) {
			c.Spec.Schematic = &ichorv1alpha1.TalosClusterSchematic{ID: upgrade.DefaultSchematic}
		})).To(Succeed())
		Expect(edit(storage, func(c *ichorv1alpha1.TalosCluster) { c.Spec.Schematic.ID = "def" })).To(Succeed())
	})
})
