package commands

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// Without --only, stopping the first relay also stops its copies, so a client
// could stop any copy alone except the first.
func TestRelayStopOnlyLeavesTheOtherCopiesRunning(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir)
	f.add(t, "acme-opus", false)
	f.add(t, "acme-opus.2", true)
	f.add(t, "acme-opus.3", false)

	if err := h.run(t, "", "relay", "stop", "acme-opus", "--only"); err != nil {
		t.Fatalf("relay stop acme-opus --only: %v", err)
	}
	f.wantRunning(t, "acme-opus.2", "acme-opus.3")

	// Naming a copy stops that copy alone, with or without --only.
	if err := h.run(t, "", "relay", "stop", "acme-opus.3", "--only"); err != nil {
		t.Fatalf("relay stop acme-opus.3 --only: %v", err)
	}
	f.wantRunning(t, "acme-opus.2")
}

func TestCapabilitiesAdvertiseRelayCopies(t *testing.T) {
	if !slices.Contains(hivectl.Features(), "relay.copies") {
		t.Fatalf("features %v lack relay.copies", hivectl.Features())
	}
}
