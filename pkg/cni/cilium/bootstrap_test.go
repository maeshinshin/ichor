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

package cilium

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefakeclient "k8s.io/client-go/kubernetes/fake"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/cni"
)

func readyNode(name string, ready corev1.ConditionStatus) *corev1.Node {
	return &corev1.Node{
		Name:   name,
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}},
	}
}

// Bootstrap creates the record namespace (here tenant), installs the release for the cluster and waits for the nodes;
// a second run upgrades instead of installing again.
func TestBootstrap_InstallsThenWaitsForNodes(t *testing.T) {
	cfg := fakeConfig()
	kube := kubefakeclient.NewSimpleClientset(readyNode("a", corev1.ConditionTrue))
	cluster := &ichorv1alpha1.TalosCluster{}

	res, err := bootstrap(t.Context(), kube, cfg, "tenant", cluster, cni.KubeProxyEnabled, time.Second, time.Millisecond)
	if err != nil || !res.Adopted {
		t.Fatalf("first run: %+v, %v; want a fresh install", res, err)
	}

	if _, err := kube.CoreV1().Namespaces().Get(t.Context(), "tenant", metav1.GetOptions{}); err != nil {
		t.Errorf("namespace %s not created: %v", "tenant", err)
	}

	res, err = bootstrap(t.Context(), kube, cfg, "tenant", cluster, cni.KubeProxyEnabled, time.Second, time.Millisecond)
	if err != nil || res.Adopted || res.Release.Version != 2 {
		t.Fatalf("second run: %+v, %v; want an upgrade to revision 2", res, err)
	}
}

func TestBootstrap_NodeNeverReadyNamesIt(t *testing.T) {
	kube := kubefakeclient.NewSimpleClientset(readyNode("a", corev1.ConditionTrue),
		readyNode("stuck", corev1.ConditionFalse))

	_, err := bootstrap(t.Context(), kube, fakeConfig(), "tenant", &ichorv1alpha1.TalosCluster{}, cni.KubeProxyEnabled,
		50*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "stuck") {
		t.Fatalf("err = %v, want one naming the NotReady node", err)
	}
}

// An HA cluster is bootstrapped with one node: the release is made for the nodes that exist, so its
// operator runs one replica and can be rolled later.
func TestBootstrap_OperatorFollowsTheNodesThatExist(t *testing.T) {
	cfg := fakeConfig()
	kube := kubefakeclient.NewSimpleClientset(readyNode("a", corev1.ConditionTrue))
	cluster := &ichorv1alpha1.TalosCluster{}
	cluster.Spec.ControlPlane.Count = 3

	_, err := bootstrap(t.Context(), kube, cfg, "tenant", cluster, cni.KubeProxyEnabled, time.Second, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	rel, err := cfg.Releases.Last(ReleaseName)
	if err != nil {
		t.Fatal(err)
	}

	if op, _ := rel.Config["operator"].(map[string]any); fmt.Sprint(op["replicas"]) != "1" {
		t.Errorf("operator = %v, want one replica for the one node", rel.Config["operator"])
	}
}

// With L2 announcements on, a fresh install rolls the agent DaemonSet once the operator has registered the
// policy CRD, because agents that started before it run with the feature off. Without the option nothing rolls.
func TestBootstrap_L2AnnouncementsRollsTheAgentsAfterTheCRD(t *testing.T) {
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: ReleaseName, Namespace: ReleaseNamespace},
		Status:     appsv1.DaemonSetStatus{DesiredNumberScheduled: 1, NumberReady: 1, UpdatedNumberScheduled: 1},
	}
	kube := kubefakeclient.NewSimpleClientset(readyNode("a", corev1.ConditionTrue), ds)
	kube.Fake.Resources = []*metav1.APIResourceList{{
		GroupVersion: l2PolicyGroupVersion, APIResources: []metav1.APIResource{{Name: l2PolicyResource}},
	}}

	cluster := &ichorv1alpha1.TalosCluster{}
	cluster.Spec.CNI.Cilium = &ichorv1alpha1.TalosClusterCNICilium{
		Values: &apiextensionsv1.JSON{Raw: []byte(`{"l2announcements":{"enabled":true}}`)},
	}

	if _, err := bootstrap(t.Context(), kube, fakeConfig(), "tenant", cluster, cni.KubeProxyReplaced, time.Second, time.Millisecond); err != nil {
		t.Fatal(err)
	}

	got, _ := kube.AppsV1().DaemonSets(ReleaseNamespace).Get(t.Context(), ReleaseName, metav1.GetOptions{})
	if got.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] == "" {
		t.Error("the agent DaemonSet was not rolled")
	}

	// The CRD never appears: the install fails naming it instead of reporting a working L2.
	kube.Fake.Resources = nil

	_, err := bootstrap(t.Context(), kube, fakeConfig(), "tenant", cluster, cni.KubeProxyReplaced, 50*time.Millisecond, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), l2PolicyResource) {
		t.Errorf("err = %v, want one naming %s", err, l2PolicyResource)
	}

	// Not enabled: no roll.
	plain := kubefakeclient.NewSimpleClientset(readyNode("a", corev1.ConditionTrue), ds.DeepCopy())

	if _, err := bootstrap(t.Context(), plain, fakeConfig(), "tenant", &ichorv1alpha1.TalosCluster{}, cni.KubeProxyEnabled, time.Second, time.Millisecond); err != nil {
		t.Fatal(err)
	}

	got, _ = plain.AppsV1().DaemonSets(ReleaseNamespace).Get(t.Context(), ReleaseName, metav1.GetOptions{})
	if got.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] != "" {
		t.Error("the agents were rolled without L2 announcements")
	}
}
