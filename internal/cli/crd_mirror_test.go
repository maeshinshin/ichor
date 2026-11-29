package cli

import (
	"strings"
	"testing"

	"github.com/maeshinshin/ichor/internal/crdschema"
)

// TestInitLimitsMatchTheCRD pins the init-side copies of CRD limits to the generated CRD.
func TestInitLimitsMatchTheCRD(t *testing.T) {
	disc := "spec.discovery."

	if got := crdschema.MaxItems(crdschema.At(t, "talosclusters", disc+"addresses")); got != maxDiscoverAddresses {
		t.Errorf("talosclusters %saddresses maxItems = %d, maxDiscoverAddresses = %d", disc, got, maxDiscoverAddresses)
	}

	cidrs := crdschema.At(t, "talosclusters", disc+"cidrs")
	if got := crdschema.MaxItems(cidrs); got != maxDiscoverCIDRs {
		t.Errorf("talosclusters %scidrs maxItems = %d, maxDiscoverCIDRs = %d", disc, got, maxDiscoverCIDRs)
	}

	if want := "prefixLength() >= 24"; !strings.Contains(crdschema.Rules(cidrs), want) || minDiscoverPrefix != 24 {
		t.Errorf("talosclusters %scidrs rules %q must contain %q and minDiscoverPrefix = %d must be 24", disc, crdschema.Rules(cidrs), want, minDiscoverPrefix)
	}

	for _, f := range []string{"podSubnets", "serviceSubnets"} {
		if got := crdschema.MaxItems(crdschema.At(t, "talosclusters", "spec.network."+f)); got != maxSubnetsPerRange {
			t.Errorf("talosclusters spec.network.%s maxItems = %d, maxSubnetsPerRange = %d", f, got, maxSubnetsPerRange)
		}
	}

	if got := crdschema.At(t, "talosmachines", "spec.network.mac").Pattern; got != macPattern.String() {
		t.Errorf("talosmachines spec.network.mac pattern = %q, macPattern = %q", got, macPattern)
	}
}

// TestInstallerDigestPatternMatchesTheCRD pins the digest check of `ichor upgrade` to spec.installerDigest.
func TestInstallerDigestPatternMatchesTheCRD(t *testing.T) {
	if got := crdschema.At(t, "ichorinstallations", "spec.installerDigest").Pattern; got != installerDigestPattern.String() {
		t.Errorf("ichorinstallations spec.installerDigest pattern = %q, installerDigestPattern = %q", got, installerDigestPattern)
	}
}
