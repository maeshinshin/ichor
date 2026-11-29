package ichorauth

import (
	"strings"
	"testing"

	"github.com/maeshinshin/ichor/internal/crdschema"
)

// TestUserLimitsMatchTheCRD pins the role and user name checks to the IchorUser CRD.
func TestUserLimitsMatchTheCRD(t *testing.T) {
	roles := crdschema.At(t, "ichorusers", "spec.roles")
	if got := crdschema.MaxItems(roles); got != MaxRoles {
		t.Errorf("ichorusers spec.roles maxItems = %d, MaxRoles = %d", got, MaxRoles)
	}

	if got := roles.Items.Schema.Pattern; got != roleRE.String() {
		t.Errorf("ichorusers spec.roles[] pattern = %q, roleRE = %q", got, roleRE)
	}

	rules := crdschema.Rules(crdschema.At(t, "ichorusers", "")) // the CEL rule sits on the root
	for _, want := range []string{"matches('" + userNameRE.String() + "')", "size(self.metadata.name) <= 63"} {
		if !strings.Contains(rules, want) {
			t.Errorf("ichorusers rules %q lack %q, which ValidateUserName mirrors", rules, want)
		}
	}

	if err := ValidateUserName("a" + strings.Repeat("b", 62)); err != nil {
		t.Errorf("ValidateUserName rejects 63 characters: %v", err)
	}

	if ValidateUserName("a"+strings.Repeat("b", 63)) == nil {
		t.Error("ValidateUserName accepts 64 characters, the CRD allows 63")
	}
}
