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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apiserver/pkg/apis/audit"
	auditv1 "k8s.io/apiserver/pkg/apis/audit/v1"
	"k8s.io/apiserver/pkg/audit/policy"
	kubeletv1 "k8s.io/kubelet/config/v1"
	"sigs.k8s.io/yaml"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/ichorconfig"
)

func typedK8sPatch(cfg *ichorconfig.Config) []ichorv1alpha1.TalosConfigPatch {
	return []ichorv1alpha1.TalosConfigPatch{{
		Namespace: testNamespace, Name: "typed-k8s",
		Spec: ichorv1alpha1.TalosConfigPatchSpec{
			ClusterRef: corev1.LocalObjectReference{Name: testClusterName}, Layer: layerCluster, Config: cfg,
		},
	}}
}

func auditPatch(tm metav1.TypeMeta) []ichorv1alpha1.TalosConfigPatch {
	return typedK8sPatch(&ichorconfig.Config{Cluster: &ichorconfig.Cluster{ApiServer: &ichorconfig.ClusterApiServer{
		AuditPolicy: &auditv1.Policy{TypeMeta: tm, Rules: []auditv1.PolicyRule{{Level: auditv1.LevelMetadata}}},
	}}})
}

func credentialPatch(tm metav1.TypeMeta) []ichorv1alpha1.TalosConfigPatch {
	return typedK8sPatch(&ichorconfig.Config{Machine: &ichorconfig.Machine{Kubelet: &ichorconfig.MachineKubelet{
		CredentialProviderConfig: &kubeletv1.CredentialProviderConfig{
			TypeMeta: tm,
			Providers: []kubeletv1.CredentialProvider{{
				Name: "p", MatchImages: []string{"*.example.com"}, DefaultCacheDuration: &metav1.Duration{Duration: 60e9},
				APIVersion: "credentialprovider.kubelet.k8s.io/v1",
			}},
		},
	}}})
}

// configurationBody is the `configuration:` mapping of a rendered document, as the YAML the node writes to disk.
func configurationBody(t *testing.T, out, kind string) []byte {
	t.Helper()

	var doc struct {
		Configuration map[string]any `json:"configuration"`
	}
	if err := yaml.Unmarshal([]byte(documentOfKind(t, out, kind)), &doc); err != nil {
		t.Fatal(err)
	}

	b, err := yaml.Marshal(doc.Configuration)
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func renderTyped(t *testing.T, patches []ichorv1alpha1.TalosConfigPatch) (string, error) {
	t.Helper()

	out, _, err := Render(testCluster("false"), testMachine("cp1", roleControlPlane, nil), testBundle(t), patches, nil)

	return string(out), err
}

// An audit policy without apiVersion and kind renders the constant ones, so kube-apiserver can load the file.
func TestAuditPolicyWithoutTypeMetaLoads(t *testing.T) {
	out, err := renderTyped(t, auditPatch(metav1.TypeMeta{}))
	if err != nil {
		t.Fatal(err)
	}

	p, err := policy.LoadPolicyFromBytes(configurationBody(t, out, "KubeAuditPolicyConfig"))
	if err != nil {
		t.Fatalf("kube-apiserver cannot load the rendered policy: %v", err)
	}

	if len(p.Rules) != 1 || p.Rules[0].Level != audit.LevelMetadata {
		t.Fatalf("rules = %+v", p.Rules)
	}
}

// A credential provider config without apiVersion and kind renders the constant ones, so the kubelet can decode it.
func TestCredentialProviderConfigWithoutTypeMetaDecodes(t *testing.T) {
	out, err := renderTyped(t, credentialPatch(metav1.TypeMeta{}))
	if err != nil {
		t.Fatal(err)
	}

	scheme := runtime.NewScheme()
	if err := kubeletv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	obj, _, err := serializer.NewCodecFactory(scheme).UniversalDeserializer().Decode(
		configurationBody(t, out, "KubeCredentialProviderConfig"), nil, nil)
	if err != nil {
		t.Fatalf("the kubelet cannot decode the rendered config: %v", err)
	}

	if cp, ok := obj.(*kubeletv1.CredentialProviderConfig); !ok || len(cp.Providers) != 1 {
		t.Fatalf("decoded %#v", obj)
	}
}

// An explicit, correct TypeMeta renders unchanged; a different apiVersion or kind is refused.
func TestTypedK8sTypeMetaExplicit(t *testing.T) {
	good := metav1.TypeMeta{APIVersion: "audit.k8s.io/v1", Kind: "Policy"}

	out, err := renderTyped(t, auditPatch(good))
	if err != nil {
		t.Fatal(err)
	}

	requireAll(t, documentOfKind(t, out, "KubeAuditPolicyConfig"), "apiVersion: audit.k8s.io/v1", "kind: Policy")

	out, err = renderTyped(t, credentialPatch(metav1.TypeMeta{
		APIVersion: "kubelet.config.k8s.io/v1", Kind: "CredentialProviderConfig",
	}))
	if err != nil {
		t.Fatal(err)
	}

	requireAll(t, documentOfKind(t, out, "KubeCredentialProviderConfig"),
		"apiVersion: kubelet.config.k8s.io/v1", "kind: CredentialProviderConfig")

	for name, patches := range map[string][]ichorv1alpha1.TalosConfigPatch{
		"audit apiVersion": auditPatch(metav1.TypeMeta{APIVersion: "audit.k8s.io/v1beta1", Kind: "Policy"}),
		"audit kind":       auditPatch(metav1.TypeMeta{APIVersion: "audit.k8s.io/v1", Kind: "Other"}),
		"credential apiVersion": credentialPatch(metav1.TypeMeta{
			APIVersion: "kubelet.config.k8s.io/v1beta1", Kind: "CredentialProviderConfig",
		}),
	} {
		if _, err := renderTyped(t, patches); err == nil || !strings.Contains(err.Error(), "apiVersion") {
			t.Fatalf("%s: want a refusal naming apiVersion and kind, got %v", name, err)
		}
	}
}
