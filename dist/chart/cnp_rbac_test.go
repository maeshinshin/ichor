package chart

import (
	"slices"
	"strings"
	"testing"
)

const resCNP = "ciliumnetworkpolicies"

// TestControllerWritesOnlyItsOwnCiliumPolicies pins that update and delete on CiliumNetworkPolicies
// are limited to the five names the controller writes, in the chart and in config/rbac, and that no
// rule of the controller's roles grants update or delete on them without names.
func TestControllerWritesOnlyItsOwnCiliumPolicies(t *testing.T) {
	for _, release := range []string{"ichor", "prod"} {
		docs := renderChart(t, release)

		var egress string

		for _, a := range containerArgs(findNameSuffix(docs, kindDeployment, "controller-manager")) {
			if v, ok := strings.CutPrefix(a.(string), "--talos-egress-policy-name="); ok {
				egress = v
			}
		}

		if egress == "" {
			t.Fatalf("release %s: the manager gets no --talos-egress-policy-name", release)
		}

		want := []string{
			"ichor-controller-release-check", "ichor-controller-installer-image", "ichor-ui-oidc-egress",
			egress, egress + "-image-factory",
		}

		for label, rules := range map[string][]any{
			"chart " + release: allRules(findNameSuffix(docs, kindRole, "-manager-secrets-role")),
			"config/rbac":      allRules(find(loadYAMLDocs(t, controllerConfigRolePath), kindRole, "manager-role")),
		} {
			if label == "config/rbac" && release != "ichor" {
				continue
			}

			if label == "config/rbac" {
				want = []string{
					"ichor-controller-release-check", "ichor-controller-installer-image", "ichor-ui-oidc-egress",
					"ichor-controller-talos-egress", "ichor-controller-talos-egress-image-factory",
				}
			}

			var named int

			for _, r := range rules {
				rm, _ := r.(map[string]any)
				if !slices.Contains(stringsOf(rm["resources"]), resCNP) {
					continue
				}

				verbs := stringsOf(rm["verbs"])
				names := stringsOf(rm["resourceNames"])
				writes := slices.Contains(verbs, "update") || slices.Contains(verbs, "delete")

				switch {
				case writes && len(names) == 0:
					t.Errorf("%s: a rule grants %v on %s without resourceNames", label, verbs, resCNP)
				case writes:
					named++

					if got := slices.Clone(names); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
						t.Errorf("%s: update/delete resourceNames = %q, want %q", label, names, want)
					}
				}
			}

			if named != 1 {
				t.Errorf("%s: %d named update/delete rules on %s, want 1", label, named, resCNP)
			}
		}
	}
}
