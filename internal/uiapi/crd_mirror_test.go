package uiapi

import (
	"fmt"
	"strings"
	"testing"

	"github.com/maeshinshin/ichor/internal/crdschema"
)

// TestUIAPILimitsMatchTheCRD pins the validators in this package to the CRD markers they mirror.
func TestUIAPILimitsMatchTheCRD(t *testing.T) {
	cidrs := crdschema.At(t, "talosclusters", "spec.discovery.cidrs")
	if got := crdschema.MaxItems(cidrs); got != maxDiscoveryCIDRs {
		t.Errorf("talosclusters spec.discovery.cidrs maxItems = %d, maxDiscoveryCIDRs = %d", got, maxDiscoveryCIDRs)
	}

	// ipv4Cidr refuses anything larger than /24: the literal below is the CEL rule's.
	if !strings.Contains(crdschema.Rules(cidrs), "prefixLength() >= 24") {
		t.Errorf("talosclusters spec.discovery.cidrs rules %q lost prefixLength() >= 24, which ipv4Cidr mirrors", crdschema.Rules(cidrs))
	}

	if _, err := ipv4Cidr("10.0.0.0/23"); err == nil {
		t.Error("ipv4Cidr accepts /23, the CRD rule needs /24 or smaller")
	}

	if got := crdschema.At(t, "talosmachines", "spec.network.mac").Pattern; got != macRe.String() {
		t.Errorf("talosmachines spec.network.mac pattern = %q, macRe = %q", got, macRe)
	}

	disk := "spec.disks[]."

	if got := crdschema.At(t, "talosmachines", disk+"maxSize").Pattern; got != maxSizeRe.String() {
		t.Errorf("talosmachines %smaxSize pattern = %q, maxSizeRe = %q", disk, got, maxSizeRe)
	}

	// volumeNameRe folds the CRD's pattern and maxLength into one regexp: {1,N} where the CRD says + and maxLength N.
	name := crdschema.At(t, "talosmachines", disk+"name")
	if want := strings.TrimSuffix(name.Pattern, "+$") + fmt.Sprintf("{1,%d}$", crdschema.MaxLength(name)); want != volumeNameRe.String() {
		t.Errorf("talosmachines %sname pattern %q with maxLength %d gives %q, volumeNameRe = %q", disk, name.Pattern, crdschema.MaxLength(name), want, volumeNameRe)
	}

	if got := crdschema.At(t, "ichorinstallations", "spec.installerDigest").Pattern; got != installerDigestPattern.String() {
		t.Errorf("ichorinstallations spec.installerDigest pattern = %q, installerDigestPattern = %q", got, installerDigestPattern)
	}
}
