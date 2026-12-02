package v1alpha1

import (
	"os"
	"path/filepath"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/ichorconfig"
	"github.com/maeshinshin/ichor/pkg/typedconfig"
)

// rolesOf reads the rules of a shipped ClusterRole, so the test runs against what ichor-operator and
// ichor-admin really hold.
func rolesOf(file string) []rbacv1.PolicyRule {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "rbac", file))
	Expect(err).NotTo(HaveOccurred())

	var role rbacv1.ClusterRole
	Expect(yaml.Unmarshal(b, &role)).To(Succeed())

	return role.Rules
}

// Writing a node-root field of a TalosConfigPatch needs update on talosconfigpatches/node-root-fields,
// which only ichor-admin holds (ADR 0176).
var _ = Describe("Node-root fields of TalosConfigPatch", func() {
	const (
		operator = "node-root-operator"
		admin    = "node-root-admin"
	)

	staticPod := func() *ichorconfig.Config {
		return &ichorconfig.Config{Machine: &ichorconfig.Machine{StaticPods: map[string]*ichorconfig.MachineStaticPodsEntry{
			rootName: {Pod: &typedconfig.PodSubset{Spec: &corev1.PodSpec{
				HostPID: true, HostNetwork: true,
				Containers: []corev1.Container{{Name: "x", Image: busyboxImage, SecurityContext: &corev1.SecurityContext{Privileged: new(true)}}},
				Volumes:    []corev1.Volume{{Name: "h", HostPath: &corev1.HostPathVolumeSource{Path: "/"}}},
			}}},
		}}}
	}
	inline := func() *ichorconfig.Config {
		return &ichorconfig.Config{Cluster: &ichorconfig.Cluster{InlineManifests: map[string]*ichorconfig.ClusterInlineManifestsEntry{
			"m": {Manifest: "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: x\n"},
		}}}
	}
	sysctl := func(v string) *ichorconfig.Config {
		return &ichorconfig.Config{Machine: &ichorconfig.Machine{Sysctls: map[string]string{"net.core.somaxconn": v}}}
	}
	both := func(a, b *ichorconfig.Config) *ichorconfig.Config {
		a.Machine.Sysctls = b.Machine.Sysctls

		return a
	}
	mk := func(name string, cfg *ichorconfig.Config) *ichorv1alpha1.TalosConfigPatch {
		return &ichorv1alpha1.TalosConfigPatch{
			Name: name, Namespace: testNamespace,
			Spec: ichorv1alpha1.TalosConfigPatchSpec{
				ClusterRef: corev1.LocalObjectReference{Name: "nr-none"}, Layer: testClusterName, Config: cfg,
			},
		}
	}
	made := func(p *ichorv1alpha1.TalosConfigPatch) *ichorv1alpha1.TalosConfigPatch {
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, p) })

		return p
	}

	BeforeEach(func() {
		bindRole("node-root-operator", operator, rolesOf("ichor_operator_role.yaml")...)
		bindRole("node-root-admin", admin, rolesOf("ichor_admin_role.yaml")...)
	})

	It("refuses an operator a static pod, naming the verb", func() {
		err := asUser(operator).Create(ctx, mk("nr-pod", staticPod()))
		Expect(err).To(MatchError(ContainSubstring("talosconfigpatches/node-root-fields")))
	})

	It("refuses an operator an inline manifest", func() {
		Expect(asUser(operator).Create(ctx, mk("nr-inline", inline()))).To(MatchError(ContainSubstring("cluster.inlineManifests")))
	})

	It("refuses an operator apiServer.extraArgs", func() {
		Expect(asUser(operator).Create(ctx, mk("nr-args", apiServerArgs("authorization-mode")))).To(MatchError(ContainSubstring("cluster.apiServer.extraArgs")))
	})

	It("admits an operator an ordinary patch", func() {
		Expect(asUser(operator).Create(ctx, made(mk("nr-sysctl", sysctl("1"))))).To(Succeed())
	})

	It("admits an admin a static pod", func() {
		Expect(asUser(admin).Create(ctx, made(mk("nr-admin-pod", staticPod())))).To(Succeed())
	})

	It("lets an operator edit another field of a patch that holds a static pod, and delete it", func() {
		p := made(mk("nr-keep", both(staticPod(), sysctl("1"))))
		Expect(asUser(admin).Create(ctx, p)).To(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p)).To(Succeed())
		op := &ichorv1alpha1.TalosConfigPatch{}
		Expect(asUser(operator).Get(ctx, client.ObjectKeyFromObject(p), op)).To(Succeed())
		op.Spec.Config.Machine.Sysctls["net.core.somaxconn"] = "2"
		Expect(asUser(operator).Update(ctx, op)).To(Succeed())

		op.Spec.Config.Machine.StaticPods["root"].Pod.Spec.HostPID = false
		Expect(asUser(operator).Update(ctx, op)).To(MatchError(ContainSubstring("machine.staticPods")))

		Expect(asUser(operator).Delete(ctx, p)).To(Succeed())
	})

	It("refuses an operator retargeting an admin's patch that holds a static pod, and admits retargeting one that holds none", func() {
		pod := made(mk("nr-retarget", staticPod()))
		pod.Spec.Layer = "machine"
		pod.Spec.Target = &ichorv1alpha1.TalosConfigPatchTarget{MachineRef: &corev1.LocalObjectReference{Name: "debug-node"}}
		Expect(asUser(admin).Create(ctx, pod)).To(Succeed())

		op := &ichorv1alpha1.TalosConfigPatch{}
		Expect(asUser(operator).Get(ctx, client.ObjectKeyFromObject(pod), op)).To(Succeed())
		op.Spec.Layer, op.Spec.Target, op.Spec.ClusterRef.Name = testClusterName, nil, "other-cluster"
		Expect(asUser(operator).Update(ctx, op)).To(MatchError(And(
			ContainSubstring("talosconfigpatches/node-root-fields"), ContainSubstring("carries node-root fields"))))

		plain := made(mk("nr-retarget-plain", sysctl("1")))
		Expect(asUser(operator).Create(ctx, plain)).To(Succeed())
		Expect(asUser(operator).Get(ctx, client.ObjectKeyFromObject(plain), plain)).To(Succeed())
		plain.Spec.Layer, plain.Spec.ClusterRef.Name = testClusterName, "other-cluster"
		Expect(asUser(operator).Update(ctx, plain)).To(Succeed())
	})

	It("refuses an operator the helper sysctls and extraHostEntries, and admits any other sysctl", func() {
		sys := func(k string) *ichorconfig.Config {
			return &ichorconfig.Config{Machine: &ichorconfig.Machine{Sysctls: map[string]string{k: "1"}}}
		}

		Expect(asUser(operator).Create(ctx, mk("nr-core", sys("kernel.core_pattern")))).To(MatchError(ContainSubstring("kernel.core_pattern")))
		Expect(asUser(operator).Create(ctx, made(mk("nr-fwd", sys("net.ipv4.ip_forward"))))).To(Succeed())

		hosts := &ichorconfig.Config{Machine: &ichorconfig.Machine{Network: &ichorconfig.MachineNetwork{
			ExtraHostEntries: map[string]*ichorconfig.MachineNetworkExtraHostEntriesEntry{"10.0.0.1": {}},
		}}}
		Expect(asUser(operator).Create(ctx, mk("nr-hosts", hosts))).To(MatchError(ContainSubstring("machine.network.extraHostEntries")))
	})

	// A patch of Ichor v0.2 still in spec.documents holds a static pod already: moving it to spec.config
	// (ichor migrate patches, the installer) writes nothing new, so an operator may do it.
	It("admits an operator the migration of a stored spec.documents patch to spec.config", func() {
		const seeded = "nr-migrate"

		// The webhooks that refuse spec.documents on create are lifted for the seed, as for any deprecated object.
		hooks := &admissionregistrationv1.ValidatingWebhookConfiguration{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: "validating-webhook-configuration"}, hooks)).To(Succeed())

		original := hooks.DeepCopy()
		hooks.Webhooks = slices.DeleteFunc(hooks.Webhooks, func(w admissionregistrationv1.ValidatingWebhook) bool {
			return w.Name == "vtalosconfigpatch-v1alpha1.kb.io" || w.Name == "vnoderoot-v1alpha1.kb.io"
		})
		Expect(k8sClient.Update(ctx, hooks)).To(Succeed())

		restore := func() {
			Expect(k8sClient.Get(ctx, client.ObjectKey{Name: hooks.Name}, hooks)).To(Succeed())
			hooks.Webhooks = original.Webhooks
			Expect(k8sClient.Update(ctx, hooks)).To(Succeed())
		}

		docs := []ichorv1alpha1.TalosConfigPatchDocument{{Kind: kindStaticPod, KubeStaticPodConfig: &typedconfig.KubeStaticPodConfigV1Alpha1{
			MetaName: rootName, Pod: &typedconfig.PodSubset{Spec: &corev1.PodSpec{HostPID: true, Containers: []corev1.Container{{Name: "x", Image: busyboxImage}}}},
		}}}
		p := mk(seeded, nil)
		p.Spec.Documents = docs

		Eventually(func() error { return k8sClient.Create(ctx, p) }, "10s", "200ms").Should(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, p) })
		restore()

		cfg, err := ichorv1alpha1.ConfigFromDocuments(docs)
		Expect(err).NotTo(HaveOccurred())
		Expect(ichorv1alpha1.NodeRootFieldsChanged(nil, cfg)).To(ContainElement("machine.staticPods"))

		// Once the webhooks are back, the operator's migration passes the gate (the changed-fields check sees no change).
		Eventually(func(g Gomega) {
			op := &ichorv1alpha1.TalosConfigPatch{}
			g.Expect(asUser(operator).Get(ctx, client.ObjectKeyFromObject(p), op)).To(Succeed())
			op.Spec.Documents = nil
			op.Spec.Config = cfg
			g.Expect(asUser(operator).Update(ctx, op)).To(Succeed())
		}, "20s", "500ms").Should(Succeed())

		// And the gate is back: a new static pod is still refused.
		Eventually(func() error { return asUser(operator).Create(ctx, mk("nr-after", staticPod())) }, "20s", "500ms").
			Should(MatchError(ContainSubstring("node-root-fields")))
	})

	// Documents Ichor cannot convert render as stored, so such a patch counts as holding node-root fields.
	Describe("a stored patch whose documents cannot be converted", func() {
		unconvertible := unconvertibleDocs()
		convertible := []ichorv1alpha1.TalosConfigPatchDocument{{Kind: "SysctlConfig", SysctlConfig: &typedconfig.SysctlConfigV1Alpha1{
			Params: map[string]string{"net.core.somaxconn": "1"}}}}

		// seed stores a deprecated patch with the webhooks that refuse spec.documents lifted, and returns once they are back.
		seed := func(name string, docs []ichorv1alpha1.TalosConfigPatchDocument) *ichorv1alpha1.TalosConfigPatch {
			hooks := &admissionregistrationv1.ValidatingWebhookConfiguration{}
			Expect(k8sClient.Get(ctx, client.ObjectKey{Name: "validating-webhook-configuration"}, hooks)).To(Succeed())

			original := hooks.DeepCopy()
			hooks.Webhooks = slices.DeleteFunc(hooks.Webhooks, func(w admissionregistrationv1.ValidatingWebhook) bool {
				return w.Name == "vtalosconfigpatch-v1alpha1.kb.io" || w.Name == "vnoderoot-v1alpha1.kb.io"
			})
			Expect(k8sClient.Update(ctx, hooks)).To(Succeed())

			p := mk(name, nil)
			p.Spec.Layer = "machine"
			p.Spec.Target = &ichorv1alpha1.TalosConfigPatchTarget{MachineRef: &corev1.LocalObjectReference{Name: "debug-node"}}
			p.Spec.Documents = docs

			Eventually(func() error { return k8sClient.Create(ctx, p) }, "10s", "200ms").Should(Succeed())
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, p) })

			Expect(k8sClient.Get(ctx, client.ObjectKey{Name: hooks.Name}, hooks)).To(Succeed())
			hooks.Webhooks = original.Webhooks
			Expect(k8sClient.Update(ctx, hooks)).To(Succeed())

			// Wait until the gate is back before the test writes.
			Eventually(func() error { return asUser(operator).Create(ctx, mk(name+"-gate", staticPod())) }, "20s", "500ms").
				Should(MatchError(ContainSubstring("node-root-fields")))

			return p
		}
		retarget := func(user string, p *ichorv1alpha1.TalosConfigPatch) error {
			u := &ichorv1alpha1.TalosConfigPatch{}
			Expect(asUser(user).Get(ctx, client.ObjectKeyFromObject(p), u)).To(Succeed())
			u.Spec.Layer, u.Spec.Target = testClusterName, nil

			return asUser(user).Update(ctx, u)
		}

		It("refuses an operator retargeting it to the cluster layer", func() {
			p := seed("nr-unconv", unconvertible)
			Expect(retarget(operator, p)).To(MatchError(And(
				ContainSubstring("talosconfigpatches/node-root-fields"), ContainSubstring("cannot convert"))))
		})

		It("admits an admin retargeting it, and an operator an edit that does not retarget it", func() {
			p := seed("nr-unconv-admin", unconvertible)

			u := &ichorv1alpha1.TalosConfigPatch{}
			Expect(asUser(operator).Get(ctx, client.ObjectKeyFromObject(p), u)).To(Succeed())
			u.Labels = map[string]string{"edited": "yes"} // TalosConfigPatch has no description field: a label is the unrelated edit
			Expect(asUser(operator).Update(ctx, u)).To(Succeed())

			Expect(retarget(admin, p)).To(Succeed())
		})

		It("admits an operator retargeting a convertible documents patch with no gated field", func() {
			p := seed("nr-conv", convertible)
			Expect(retarget(operator, p)).To(Succeed())
		})
	})
})
