package commands

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func TestRelayStartQuotaGuardReachesEveryCopy(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	newFakeRelays(t, h.dir)
	var guards []string
	start := relayInstanceStart // newFakeRelays puts the real one back
	relayInstanceStart = func(ctx context.Context, opts hivectl.RelayStartOptions) (hivectl.RelayStatusV1, bool, error) {
		guards = append(guards, opts.Name+"="+opts.QuotaGuard)
		return start(ctx, opts)
	}

	if err := h.run(t, "", "relay", "start", "other", "--quota-guard", "pause"); err != nil {
		t.Fatalf("relay start --quota-guard: %v", err)
	}
	confirmRelayMCP(t, connectRelayMCP(t), "relay_start", map[string]any{
		"name": "acme-opus", "count": 2, "quota_guard": "off",
	}, func(preview string) {
		if !strings.Contains(preview, "--quota-guard=off") {
			t.Errorf("preview = %s, want it to show --quota-guard=off", preview)
		}
	})
	if got, want := strings.Join(guards, " "), "other=pause acme-opus=off acme-opus.2=off"; got != want {
		t.Fatalf("started with quota guards %q, want %q", got, want)
	}
}

func TestRelayStartRejectsAnInvalidQuotaGuard(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	got := withRelayStart(t, true, nil)

	err := h.run(t, "", "relay", "start", "acme-opus", "--quota-guard", "sometimes")
	if err == nil || ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), `invalid --quota-guard "sometimes"`) {
		t.Errorf("relay start --quota-guard sometimes returned %v, want a usage error", err)
	}
	if got.Name != "" {
		t.Errorf("started %s despite the invalid quota guard", got.Name)
	}
}
