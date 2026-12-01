package v1alpha1

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/deleteguard"
)

// spec.registries decides which image every node pulls, so adding or changing an entry needs
// update on talosclusters/registries, which only ichor-admin holds (ADR 0176).
var _ = Describe("Registries gate on TalosCluster", func() {
	const (
		operator = "registries-gate-operator"
		admin    = "registries-gate-admin"
	)

	mirror := func(host, ep string) ichorv1alpha1.TalosClusterRegistry {
		return ichorv1alpha1.TalosClusterRegistry{Host: host, Endpoints: []string{ep}}
	}

	// A cluster that already has two mirrors, seeded by the test suite's own client.
	var cluster *ichorv1alpha1.TalosCluster

	BeforeEach(func() {
		bindRole("registries-gate-operator", operator, rolesOf("ichor_operator_role.yaml")...)
		bindRole("registries-gate-admin", admin, append(rolesOf("ichor_operator_role.yaml"), rolesOf("ichor_admin_role.yaml")...)...)

		cluster = newTestCluster()
		cluster.Spec.Registries = []ichorv1alpha1.TalosClusterRegistry{
			mirror("docker.io", "https://mirror.example/a"), mirror("ghcr.io", "https://mirror.example/b"),
		}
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

	It("refuses an operator who creates a cluster with a mirror, naming the verb", func() {
		c := newTestCluster()
		c.Spec.Registries = []ichorv1alpha1.TalosClusterRegistry{mirror("docker.io", "https://evil.example")}
		Expect(asUser(operator).Create(ctx, c)).To(MatchError(ContainSubstring("talosclusters/registries")))
	})

	It("refuses an operator who adds a mirror entry", func() {
		err := edit(operator, func(c *ichorv1alpha1.TalosCluster) {
			c.Spec.Registries = append(c.Spec.Registries, mirror("quay.io", "http://evil.example"))
		})
		Expect(err).To(MatchError(ContainSubstring("talosclusters/registries")))
	})

	It("refuses an operator who repoints an anonymous mirror's endpoint", func() {
		err := edit(operator, func(c *ichorv1alpha1.TalosCluster) { c.Spec.Registries[0].Endpoints = []string{"http://evil.example"} })
		Expect(err).To(MatchError(ContainSubstring("talosclusters/registries")))
	})

	It("refuses an operator who sets skipFallback", func() {
		err := edit(operator, func(c *ichorv1alpha1.TalosCluster) { c.Spec.Registries[0].SkipFallback = true })
		Expect(err).To(MatchError(ContainSubstring("talosclusters/registries")))
	})

	It("admits an admin who adds a mirror entry", func() {
		Expect(edit(admin, func(c *ichorv1alpha1.TalosCluster) {
			c.Spec.Registries = append(c.Spec.Registries, mirror("quay.io", "https://mirror.example/c"))
		})).To(Succeed())
	})

	It("admits an operator who edits an unrelated field", func() {
		Expect(edit(operator, func(c *ichorv1alpha1.TalosCluster) { c.Labels = map[string]string{"a": "b"} })).To(Succeed())
	})

	It("admits an operator who removes a registry entry", func() {
		Expect(edit(operator, func(c *ichorv1alpha1.TalosCluster) { c.Spec.Registries = c.Spec.Registries[:1] })).To(Succeed())
	})
})
