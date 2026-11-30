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

package v1alpha1

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/maeshinshin/ichor/pkg/ichorconfig"
)

// Talos documents these fields as optional or defaulted, so a patch that omits them is admitted.
var _ = Describe("TalosConfigPatch fields Talos lets you omit", func() {
	create := func(raw string) error {
		var c ichorconfig.Config
		Expect(json.Unmarshal([]byte(raw), &c)).To(Succeed())

		return k8sClient.Create(context.Background(), newConfigPatchWithConfig(&c))
	}

	// The typed struct always writes mode and contents, so the omitted-key cases go to the API server as raw JSON.
	createRaw := func(config string) error {
		u := &unstructured.Unstructured{}
		Expect(u.UnmarshalJSON([]byte(`{"apiVersion":"ichor.maesh.dev/v1alpha1","kind":"TalosConfigPatch","spec":{"clusterRef":{"name":"` +
			literalCluster + `"},"layer":"` + literalCluster + `","config":` + config + `}}`))).To(Succeed())
		u.SetGenerateName(literalGenerateName)
		u.SetNamespace(testNamespace)

		return k8sClient.Create(context.Background(), u)
	}

	It("admits machine.install with only extraKernelArgs", func() {
		Expect(create(`{"machine":{"install":{"extraKernelArgs":["talos.platform=metal"]}}}`)).To(Succeed())
	})

	It("admits a route without a gateway", func() {
		Expect(create(`{"machine":{"network":{"interfaces":[{"interface":"eth0","routes":[{"network":"10.0.0.0/8"}]}]}}}`)).To(Succeed())
	})

	It("admits an etcFiles entry with only contents", func() {
		Expect(createRaw(`{"machine":{"etcFiles":{"motd":{"contents":"hello"}}}}`)).To(Succeed())
	})

	It("admits an etcFiles entry with only mode", func() {
		Expect(createRaw(`{"machine":{"etcFiles":{"motd":{"mode":420}}}}`)).To(Succeed())
	})

	It("refuses an etcFiles entry whose mode is not a number", func() {
		Expect(createRaw(`{"machine":{"etcFiles":{"motd":{"mode":"rw"}}}}`)).NotTo(Succeed())
	})
})
