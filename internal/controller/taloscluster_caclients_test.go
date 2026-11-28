package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
)

var _ = Describe("CAClientsNotRestarted re-check", func() {
	// reconcileWith raises the condition naming cilium-operator, whose Deployment has availableReplicas, and reconciles.
	reconcileWith := func(availableReplicas int32) *metav1.Condition {
		one := int32(1)
		kc := fake.NewClientset(&appsv1.Deployment{
			Namespace: kubeSystemNamespace, Name: ciliumOperatorName, Generation: 1,
			Spec: appsv1.DeploymentSpec{Replicas: &one,
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{caRestartMarker: "op"}}}},
			Status: appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: availableReplicas},
		})

		cluster := newTestCluster("caclients-secret", "v1.14")
		apimeta.SetStatusCondition(&cluster.Status.Conditions, metav1.Condition{
			Type: ichorv1alpha1.ConditionCAClientsNotRestarted, Status: metav1.ConditionTrue, Reason: bundleStaleReason,
			Message: "the CAs are replaced; not back after the restart: Deployment kube-system/cilium-operator",
		})
		Expect(k8sClient.Status().Update(ctx, cluster)).To(Succeed())

		_, err := reconcileCluster(&TalosClusterReconciler{Client: k8sClient, KubeClient: kc}, cluster)
		Expect(err).NotTo(HaveOccurred())

		var got ichorv1alpha1.TalosCluster
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, &got)).To(Succeed())

		return apimeta.FindStatusCondition(got.Status.Conditions, ichorv1alpha1.ConditionCAClientsNotRestarted)
	}

	It("clears once the named workloads are back", func() {
		cond := reconcileWith(1)
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(reasonCAClientsBack))
		Expect(cond.Message).To(ContainSubstring("Deployment kube-system/cilium-operator"))
	})

	It("lets the reconcile run on, condition unchanged, when reading a workload is forbidden", func() {
		kc := fake.NewClientset()
		kc.PrependReactor("get", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, ciliumOperatorName, nil)
		})

		cluster := newTestCluster("caclients-secret", "v1.14")
		apimeta.SetStatusCondition(&cluster.Status.Conditions, metav1.Condition{
			Type: ichorv1alpha1.ConditionCAClientsNotRestarted, Status: metav1.ConditionTrue, Reason: bundleStaleReason,
			Message: "not back after the restart: Deployment kube-system/cilium-operator",
		})
		Expect(k8sClient.Status().Update(ctx, cluster)).To(Succeed())

		res, err := reconcileCluster(&TalosClusterReconciler{Client: k8sClient, KubeClient: kc}, cluster)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(caClientsRecheck))

		var got ichorv1alpha1.TalosCluster
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, &got)).To(Succeed())
		Expect(apimeta.IsStatusConditionTrue(got.Status.Conditions, ichorv1alpha1.ConditionCAClientsNotRestarted)).To(BeTrue())
	})

	It("stays True while a named workload is still unavailable", func() {
		Expect(reconcileWith(0).Status).To(Equal(metav1.ConditionTrue))
	})
})

var _ = Describe("CAClientsNotRestarted clearing needs a restart", func() {
	// reconcileCoreDNS raises the condition (transitioned an hour ago) naming an Available coredns whose template carries ann.
	reconcileCoreDNS := func(ann map[string]string) *metav1.Condition {
		one := int32(1)
		kc := fake.NewClientset(&appsv1.Deployment{
			Namespace: kubeSystemNamespace, Name: "coredns", Generation: 1,
			Spec: appsv1.DeploymentSpec{Replicas: &one,
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Annotations: ann}}},
			Status: appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1},
		})

		cluster := newTestCluster("caclients-secret", "v1.14")
		apimeta.SetStatusCondition(&cluster.Status.Conditions, metav1.Condition{
			Type: ichorv1alpha1.ConditionCAClientsNotRestarted, Status: metav1.ConditionTrue, Reason: bundleStaleReason,
			Message:            `the CAs are replaced; not back after the restart: Deployment kube-system/coredns (admission webhook "policy" denied the request)`,
			LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Hour)),
		})
		Expect(k8sClient.Status().Update(ctx, cluster)).To(Succeed())

		_, err := reconcileCluster(&TalosClusterReconciler{Client: k8sClient, KubeClient: kc}, cluster)
		Expect(err).NotTo(HaveOccurred())

		var got ichorv1alpha1.TalosCluster
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: cluster.Namespace, Name: cluster.Name}, &got)).To(Succeed())

		return apimeta.FindStatusCondition(got.Status.Conditions, ichorv1alpha1.ConditionCAClientsNotRestarted)
	}

	It("stays True for an available workload that was never restarted", func() {
		Expect(reconcileCoreDNS(nil).Status).To(Equal(metav1.ConditionTrue))
	})

	It("lowers it once the template carries the CA-rotation marker", func() {
		cond := reconcileCoreDNS(map[string]string{caRestartMarker: "op"})
		Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		Expect(cond.Reason).To(Equal(reasonCAClientsBack))
	})

	It("lowers it after a manual rollout restart later than the transition", func() {
		Expect(reconcileCoreDNS(map[string]string{restartedAtAnnotation: time.Now().UTC().Format(time.RFC3339)}).Status).
			To(Equal(metav1.ConditionFalse))
	})
})
