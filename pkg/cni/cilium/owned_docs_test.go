package cilium

import (
	"os"
	"strings"
	"testing"

	"github.com/maeshinshin/ichor/pkg/cni"
)

// TestConceptsPageNamesEveryOwnedKey pins that docs/concepts/cni.md names, in backticks, every key a user is
// refused in either kube-proxy mode that has a different list.
func TestConceptsPageNamesEveryOwnedKey(t *testing.T) {
	page, err := os.ReadFile("../../../docs/concepts/cni.md")
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []cni.KubeProxyMode{cni.KubeProxyEnabled, cni.KubeProxyReplaced} {
		for key := range OwnedKeysFor(mode) {
			if !strings.Contains(string(page), "`"+key+"`") {
				t.Errorf("kube-proxy %s: owned key %q is not in backticks on docs/concepts/cni.md", mode, key)
			}
		}
	}
}
