package oidcissuer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/maeshinshin/ichor/internal/crdschema"
)

// TestMaxUserNameLenMatchesTheCRD pins maxUserNameLen to the 63 characters the IchorUser name rule allows.
func TestMaxUserNameLenMatchesTheCRD(t *testing.T) {
	rules := crdschema.Rules(crdschema.At(t, "ichorusers", ""))
	if want := fmt.Sprintf("size(self.metadata.name) <= %d", maxUserNameLen); !strings.Contains(rules, want) {
		t.Errorf("ichorusers rules %q lack %q", rules, want)
	}
}
