package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/ioscan"
)

func TestHiveAdvisoryWritersStampProvenance(t *testing.T) {
	b := newBootDashboardBoot(t, bootDashboardConfig())
	b.beadStores["scanner"] = newTestBeadStore(t)
	b.bootDashboardWith(newBootDashboardFake().deps)

	b.handleCanaryLeak(ioscan.CanaryLeak{Agent: "scanner", Source: "comment"})
	b.recordPriorArtRefusal("existing issue", "duplicate", "scanner", "")

	got := b.beadStores["scanner"].List(beads.ListFilter{})
	if len(got) != 2 {
		t.Fatalf("beads = %+v, want canary and prior-art beads", got)
	}
	for _, bead := range got {
		if !bead.IsHiveFiled() {
			t.Errorf("bead missing hive provenance: %+v", bead)
		}
	}
}
