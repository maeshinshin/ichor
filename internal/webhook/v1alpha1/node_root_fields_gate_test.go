package v1alpha1

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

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
			"root": {Pod: &typedconfig.PodSubset{Spec: &corev1.PodSpec{
				HostPID: true, HostNetwork: true,
				Containers: []corev1.Container{{Name: "x", Image: "busybox", SecurityContext: &corev1.SecurityContext{Privileged: new(true)}}},
				Volumes:    []corev1.Volume{{Name: "h", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}}}},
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
				ClusterRef: corev1.LocalObjectReference{Name: "nr-none"}, Layer: "cluster", Config: cfg,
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
})
