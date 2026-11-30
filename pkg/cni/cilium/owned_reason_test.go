package cilium

import (
	"strings"
	"testing"

	"github.com/maeshinshin/ichor/pkg/cni"
)

// TestOwnedKeyReasonsAreCompleteSentences pins that no refusal text is cut off. The reasons are clauses with no
// final full stop, so each must end on a letter, digit or ")" and not on a connecting word.
func TestOwnedKeyReasonsAreCompleteSentences(t *testing.T) {
	dangling := []string{"may", "and", "or", "to", "the", "a", "of", "but", "so", "because", "that", "if",
		"when", "can", "must"}

	for _, mode := range []cni.KubeProxyMode{cni.KubeProxyEnabled, cni.KubeProxyReplaced} {
		for key, why := range OwnedKeysFor(mode) {
			words := strings.Fields(why)
			last := strings.TrimRight(words[len(words)-1], ".)")

			for _, w := range dangling {
				if last == w {
					t.Errorf("%s %q: reason %q ends on %q", mode, key, why, w)
				}
			}

			const endings = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789)"
			if end := why[len(why)-1]; !strings.ContainsRune(endings, rune(end)) {
				t.Errorf("%s %q: reason %q ends on %q", mode, key, why, end)
			}
		}
	}
}

func TestKubePrismReasonNamesTheRemedy(t *testing.T) {
	why := OwnedKeysFor(cni.KubeProxyReplaced)[keyServiceHost]
	if !strings.HasSuffix(why, "you may set it yourself") {
		t.Errorf("reason %q is cut off", why)
	}
}
