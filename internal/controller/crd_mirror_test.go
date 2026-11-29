package controller

import (
	"testing"

	"github.com/maeshinshin/ichor/internal/crdschema"
)

// TestMaxStoredSnapshotsMatchesTheCRD pins maxStoredSnapshots to status.snapshots maxItems.
func TestMaxStoredSnapshotsMatchesTheCRD(t *testing.T) {
	if got := crdschema.MaxItems(crdschema.At(t, "talosetcdbackups", "status.snapshots")); got != maxStoredSnapshots {
		t.Errorf("talosetcdbackups status.snapshots maxItems = %d, maxStoredSnapshots = %d", got, maxStoredSnapshots)
	}
}
