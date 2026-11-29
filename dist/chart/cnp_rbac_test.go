package chart

import (
	"slices"
	"strings"
	"testing"
)

const resCNP = "ciliumnetworkpolicies"

// TestControllerWritesOnlyItsOwnCiliumPolicies pins that update and delete on CiliumNetworkPolicies
// are limited to the five names the controller writes, in the chart (whatever the release is called)
// and in config/rbac, and that no rule of the controller's roles grants them without names.
func TestControllerWritesOnlyItsOwnCiliumPolicies(t *testing.T) {
	fixed := []string{"ichor-controller-release-check", "ichor-controller-installer-image", "ichor-ui-oidc-egress"}

	const defaultEgress = "ichor-controller-talos-egress"

	checkCNPWrites(t, labelConfig, allRules(find(loadYAMLDocs(t, controllerConfigRolePath), kindRole, "manager-role")),
		append(slices.Clone(fixed), defaultEgress, defaultEgress+"-image-factory"))

	for _, release := range []string{"prod", "something-else"} {
		docs := renderChart(t, release)

		var egress string

		for _, a := range containerArgs(findNameSuffix(docs, kindDeployment, "controller-manager")) {
			if v, ok := strings.CutPrefix(a.(string), "--talos-egress-policy-name="); ok {
				egress = v
			}
		}

		if egress == "" || egress == defaultEgress {
			t.Fatalf("release %s: --talos-egress-policy-name = %q, want one templated from the release", release, egress)
		}

		checkCNPWrites(t, "chart "+release, allRules(findNameSuffix(docs, kindRole, "-manager-secrets-role")),
			append(slices.Clone(fixed), egress, egress+"-image-factory"))
	}
}

func checkCNPWrites(t *testing.T, label string, rules []any, want []string) {
	t.Helper()

	var named int

	for _, r := range rules {
		rm, _ := r.(map[string]any)
		if !slices.Contains(stringsOf(rm["resources"]), resCNP) {
			continue
		}

		verbs, names := stringsOf(rm["verbs"]), stringsOf(rm["resourceNames"])
		if !slices.Contains(verbs, "update") && !slices.Contains(verbs, "delete") {
			continue
		}

		named++

		if len(names) == 0 {
			t.Errorf("%s: a rule grants %v on %s without resourceNames", label, verbs, resCNP)
		} else if !slices.Equal(slices.Sorted(slices.Values(names)), slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: update/delete resourceNames = %q, want %q", label, names, want)
		}
	}

	if named != 1 {
		t.Errorf("%s: %d update/delete rules on %s, want 1", label, named, resCNP)
	}
}
