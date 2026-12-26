package commands

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func TestRelayStartMemoryReachesEveryCopy(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)
	var limits []string
	start := relayInstanceStart // newFakeRelays puts the real one back
	relayInstanceStart = func(ctx context.Context, opts hivectl.RelayStartOptions) (hivectl.RelayStatusV1, bool, error) {
		limits = append(limits, opts.Name+"="+opts.Memory)
		return start(ctx, opts)
	}

	if err := h.run(t, "", "relay", "start", "other", "--memory", "3g"); err != nil {
		t.Fatalf("relay start --memory: %v", err)
	}
	if err := h.run(t, "", "relay", "start", "acme-opus", "--count", "2", "--memory", "6g", "--ignore-memory"); err != nil {
		t.Fatalf("relay start --count --memory: %v", err)
	}
	if got, want := strings.Join(limits, " "), "other=3g acme-opus=6g acme-opus.2=6g"; got != want {
		t.Fatalf("started with limits %q, want %q", got, want)
	}
}

func TestRelayStartMemoryIsUsedForTheFreeMemoryCheck(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the free memory check works on Linux only")
	}
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	f := newFakeRelays(t, h.dir) // sets HIVE_CONTAINER_MEMORY=none, which alone skips the check

	err := h.run(t, "", "relay", "start", "acme-opus", "--count", "2", "--memory", "900000g")
	if err == nil || !strings.Contains(err.Error(), "not enough free memory") {
		t.Errorf("starting 2 relays of 900000g returned %v, want a refusal", err)
	}
	f.wantRunning(t)
}

func TestRelayStartRejectsAnInvalidMemory(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	got := withRelayStart(t, true, nil)

	err := h.run(t, "", "relay", "start", "acme-opus", "--memory", "lots")
	if err == nil || ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), `invalid --memory "lots"`) {
		t.Errorf("relay start --memory lots returned %v, want a usage error", err)
	}
	if got.Name != "" {
		t.Errorf("started %s despite the invalid limit", got.Name)
	}
}
