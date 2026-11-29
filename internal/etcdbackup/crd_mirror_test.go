package etcdbackup

import (
	"regexp"
	"testing"

	"github.com/maeshinshin/ichor/internal/crdschema"
)

// TestPatternsMatchTheCRD pins the endpoint, prefix and snapshot name patterns to the CRD.
func TestPatternsMatchTheCRD(t *testing.T) {
	s3 := "spec.destination.s3."

	if got := crdschema.At(t, "talosetcdbackups", s3+"endpoint").Pattern; got != endpointPattern.String() {
		t.Errorf("talosetcdbackups %sendpoint pattern = %q, endpointPattern = %q", s3, got, endpointPattern)
	}

	if got := crdschema.At(t, "talosetcdbackups", s3+"prefix").Pattern; got != prefixPattern.String() {
		t.Errorf("talosetcdbackups %sprefix pattern = %q, prefixPattern = %q", s3, got, prefixPattern)
	}

	// keyPattern captures the timestamp, so it is written differently from the CRD's pattern: compare what they accept.
	crd := regexp.MustCompile(crdschema.At(t, "talosoperations", "spec.etcdRestore.snapshot").Pattern)
	for _, name := range []string{
		"etcd-20260102T030405Z.snapshot.age", "etcd-20260102T030405Z.snapshot", "etcd-2026T030405Z.snapshot.age",
		"x-etcd-20260102T030405Z.snapshot.age", "etcd-20260102T030405Z.snapshot.age/", "etcd-20260102T030405Z.snapshotXage",
	} {
		if got, want := keyPattern.MatchString(name), crd.MatchString(name); got != want {
			t.Errorf("%q: keyPattern = %v, the CRD snapshot pattern = %v", name, got, want)
		}
	}
}
