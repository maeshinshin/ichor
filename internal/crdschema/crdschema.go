// Package crdschema reads limits out of the generated CRDs, for tests that pin a Go
// constant or validator to the CRD marker it mirrors.
package crdschema

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

// At returns the schema at path in the generated CRD for plural (e.g. "talosclusters"); path is
// dot-separated from the root ("spec.discovery.cidrs"), with "[]" for a list's items ("spec.disks[].name"); an empty path is the root.
func At(t *testing.T, plural, path string) apiextv1.JSONSchemaProps {
	t.Helper()

	_, here, _, _ := runtime.Caller(0)

	raw, err := os.ReadFile(filepath.Join(filepath.Dir(here), "../../config/crd/bases", "ichor.maesh.dev_"+plural+".yaml"))
	if err != nil {
		t.Fatal(err)
	}

	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatal(err)
	}

	s := *crd.Spec.Versions[0].Schema.OpenAPIV3Schema

	for seg := range strings.SplitSeq(strings.ReplaceAll(path, "[]", ".[]"), ".") {
		if seg == "" {
			continue
		}

		if seg == "[]" {
			s = *s.Items.Schema
			continue
		}

		next, ok := s.Properties[seg]
		if !ok {
			t.Fatalf("CRD %s has no %s (stopped at %q)", plural, path, seg)
		}

		s = next
	}

	return s
}

// MaxItems is the schema's maxItems, or -1 when unset.
func MaxItems(s apiextv1.JSONSchemaProps) int64 { return deref(s.MaxItems) }

// MaxLength is the schema's maxLength, or -1 when unset.
func MaxLength(s apiextv1.JSONSchemaProps) int64 { return deref(s.MaxLength) }

func deref(p *int64) int64 {
	if p == nil {
		return -1
	}

	return *p
}

// Rules joins the text of every x-kubernetes-validations rule on s, for a Contains check.
func Rules(s apiextv1.JSONSchemaProps) string {
	rules := make([]string, 0, len(s.XValidations))
	for _, v := range s.XValidations {
		rules = append(rules, v.Rule)
	}

	return strings.Join(rules, "\n")
}
