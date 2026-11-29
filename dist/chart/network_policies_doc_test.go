package chart

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// TestNetworkPoliciesPageListsEveryControllerPolicy pins that the table in the network-policies guide has a row
// for each CiliumNetworkPolicy the controller may delete, which config/rbac/role.yaml names.
func TestNetworkPoliciesPageListsEveryControllerPolicy(t *testing.T) {
	page, err := os.ReadFile("../../docs/guides/install-with-helm/network-policies.md")
	if err != nil {
		t.Fatal(err)
	}

	var seen int

	for _, r := range allRules(find(loadYAMLDocs(t, controllerConfigRolePath), kindRole, "manager-role")) {
		rm, _ := r.(map[string]any)
		if !slices.Contains(stringsOf(rm["resources"]), resCNP) || !slices.Contains(stringsOf(rm["verbs"]), "delete") {
			continue
		}

		for _, name := range stringsOf(rm["resourceNames"]) {
			seen++

			if !strings.Contains(string(page), "| `"+name+"` |") {
				t.Errorf("policy %s has no row in docs/guides/install-with-helm/network-policies.md", name)
			}
		}
	}

	if seen == 0 {
		t.Fatal("no resourceNames found for ciliumnetworkpolicies delete")
	}
}
