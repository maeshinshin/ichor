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
	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/render"
)

const registryMirrorKind = "RegistryMirrorConfig"

// changedPaths is ChangedPaths for a node that may already have the rendered configuration: none
// when current hashes to hash, or holds the same settings in another form (the registry mirrors an
// earlier Ichor build wrote as machine.registries.mirrors, say). Nothing is applied or reported
// then; the node moves to the rendered form the next time it is applied for another reason.
func changedPaths(current, rendered []byte, hash string) ([]string, error) {
	if render.Hash(current) == hash {
		return nil, nil
	}

	return ChangedPaths(current, rendered)
}

// pendingPaths is changedPaths without the install image of a machine whose image follows its cluster
// (DropTrackedInstallImage). Every caller that turns a rendered-versus-running difference into a refusal
// or a decision goes through it; TestChangedPathsCallersDropTrackedInstallImage holds them to it.
func pendingPaths(
	cluster *ichorv1alpha1.TalosCluster, m *ichorv1alpha1.TalosMachine, current, rendered []byte, hash string,
) ([]string, error) {
	paths, err := changedPaths(current, rendered, hash)
	if err != nil {
		return nil, err
	}

	return DropTrackedInstallImage(paths, cluster, m), nil
}

// normalizeRegistryMirrors rewrites the v1alpha1 machine.registries.mirrors of the v1alpha1 Config
// document into RegistryMirrorConfig documents, the form the render uses from contract v1.12, and
// drops the false flags a document may or may not spell. Talos folds both forms into one resource,
// so the same mirrors in either form are one configuration, not drift: a node an earlier Ichor
// build configured in the v1alpha1 form must stay Ready after an upgrade, and a v1.14 adopt of a
// document-form node must show no difference. machine.registries.config (credentials, TLS) is left
// alone. A host stated in both forms keeps its document; the v1alpha1Doc entry is dropped.
func normalizeRegistryMirrors(docs map[string]configDoc) {
	for _, d := range docs {
		if d.root == registryMirrorKind {
			normalizeMirrorDoc(d.data)
		}
	}

	v1alpha1Doc, ok := docs[""]
	if !ok {
		return
	}

	machine, _ := v1alpha1Doc.data["machine"].(map[string]any)
	registries, _ := machine["registries"].(map[string]any)
	mirrors, _ := registries["mirrors"].(map[string]any)

	if len(mirrors) == 0 {
		return
	}

	delete(registries, "mirrors")

	if len(registries) == 0 {
		delete(machine, "registries")
	}

	for host, v := range mirrors {
		key := registryMirrorKind + ":" + host
		if _, exists := docs[key]; exists {
			continue
		}

		m, _ := v.(map[string]any)
		override, _ := m["overridePath"].(bool)
		doc := map[string]any{"apiVersion": "v1alpha1", "kind": registryMirrorKind, labelName: host}

		if eps, _ := m["endpoints"].([]any); len(eps) > 0 {
			out := make([]any, 0, len(eps))

			for _, ep := range eps {
				e := map[string]any{"url": ep}
				if override {
					e["overridePath"] = true
				}

				out = append(out, e)
			}

			doc["endpoints"] = out
		}

		if skip, _ := m["skipFallback"].(bool); skip {
			doc["skipFallback"] = true
		}

		docs[key] = configDoc{root: registryMirrorKind, data: doc}
	}
}

func normalizeMirrorDoc(data map[string]any) {
	if skip, ok := data["skipFallback"].(bool); ok && !skip {
		delete(data, "skipFallback")
	}

	eps, _ := data["endpoints"].([]any)
	for _, ep := range eps {
		if e, _ := ep.(map[string]any); e != nil {
			if o, ok := e["overridePath"].(bool); ok && !o {
				delete(e, "overridePath")
			}
		}
	}
}
