package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// drainTestServer builds a server whose governor has all four modes and one
// agent per queue-effect class, so a hold's "every producer, only producers"
// invariant is observable.
func drainTestServer(t *testing.T) (*Server, *config.GovernorConfig) {
	t.Helper()
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	g := &deps.Config.Governor
	g.Modes = map[string]config.ModeConfig{
		"idle":  {Threshold: 0, Cadences: map[string]config.Cadence{"strategist": "8h", "scanner": "8h", "adjudicator": "8h", "reviewer": "8h"}},
		"quiet": {Threshold: 5, Cadences: map[string]config.Cadence{"strategist": "4h", "scanner": "4h", "adjudicator": "4h", "reviewer": "4h"}},
		"busy":  {Threshold: 30, Cadences: map[string]config.Cadence{"strategist": "1h", "scanner": "1h", "adjudicator": "1h", "reviewer": "1h"}},
		"surge": {Threshold: 60, Cadences: map[string]config.Cadence{"strategist": "15m", "scanner": "15m", "adjudicator": "15m", "reviewer": "15m"}},
	}
	g.ProducerHold = config.ProducerHoldConfig{}
	return s, g
}

func copyCadences(g *config.GovernorConfig) map[string]map[string]config.Cadence {
	out := map[string]map[string]config.Cadence{}
	for modeName, mode := range g.Modes {
		out[modeName] = map[string]config.Cadence{}
		for agent, cad := range mode.Cadences {
			out[modeName][agent] = cad
		}
	}
	return out
}

func holdStateFromRec(t *testing.T, body []byte) producerHoldState {
	t.Helper()
	var st producerHoldState
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatalf("decode hold state: %v", err)
	}
	return st
}

func engageDrain(t *testing.T, s *Server, body map[string]any) producerHoldState {
	t.Helper()
	rec := doPost(s, "/api/producers/hold", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("hold: status %d body %s", rec.Code, rec.Body.String())
	}
	return holdStateFromRec(t, rec.Body.Bytes())
}

func TestDrainModePausesEveryProducerInEveryModeAndOnlyProducers(t *testing.T) {
	s, g := drainTestServer(t)
	original := copyCadences(g)

	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200, "reason": "drain"})

	for modeName, mode := range g.Modes {
		if got := mode.Cadences["strategist"]; got != "pause" {
			t.Errorf("mode %s: producer strategist = %q, want pause", modeName, got)
		}
		for _, other := range []string{"scanner", "adjudicator", "reviewer"} {
			if got, want := mode.Cadences[other], original[modeName][other]; got != want {
				t.Errorf("mode %s: non-producer %s = %q, want untouched %q", modeName, other, got, want)
			}
		}
	}
	if !g.ProducerHold.Engaged {
		t.Fatal("hold did not engage Drain mode")
	}
	if got := g.ProducerHoldSavedCount(); got != 4 { // 4 modes x 1 producer
		t.Errorf("saved count = %d, want 4", got)
	}
}

func TestDrainModeReleaseRestoresExactCadences(t *testing.T) {
	s, g := drainTestServer(t)
	original := copyCadences(g)

	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200})
	rec := doPost(s, "/api/producers/hold", map[string]any{"action": "release"})
	if rec.Code != http.StatusOK {
		t.Fatalf("release: status %d body %s", rec.Code, rec.Body.String())
	}
	st := holdStateFromRec(t, rec.Body.Bytes())
	if st.Engaged {
		t.Fatal("release left Drain mode engaged")
	}
	if g.ProducerHold.Saved != nil {
		t.Errorf("release did not clear saved cadences: %v", g.ProducerHold.Saved)
	}
	for modeName, agents := range original {
		for agent, cad := range agents {
			if got := g.Modes[modeName].Cadences[agent]; got != cad {
				t.Errorf("%s/%s = %q after release, want %q", modeName, agent, got, cad)
			}
		}
	}
}

func TestDrainModeSecondHoldDoesNotOverwriteSaved(t *testing.T) {
	s, g := drainTestServer(t)
	before := time.Now().UTC()
	first := engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200, "reason": "initial"})
	saved := g.ProducerHold.Saved["surge"]["strategist"]
	firstUntil := *g.ProducerHold.Until

	// A second dashboard hold without extend=true is an idempotent no-op:
	// neither saved cadences nor the existing deadline/reason change.
	second := engageDrain(t, s, map[string]any{"action": "hold", "for_s": 60, "reason": "different"})
	if got := g.ProducerHold.Saved["surge"]["strategist"]; got != saved {
		t.Fatalf("second hold overwrote the saved original: %q, want %q", got, saved)
	}
	if g.ProducerHold.Until == nil || !g.ProducerHold.Until.Equal(firstUntil) {
		t.Fatalf("second hold without extend changed until: got %v, want %v", g.ProducerHold.Until, firstUntil)
	}
	if g.ProducerHold.Reason != "initial" || second.Until != first.Until || second.Reason != first.Reason {
		t.Fatalf("second hold without extend mutated state: got %+v, want %+v", second, first)
	}
	if audits := s.audit.RecentWithPrefixSince(before.Add(-time.Second), "producer_hold"); len(audits) != 1 {
		t.Fatalf("second hold without extend wrote %d audit rows, want 1", len(audits))
	}
}

func TestDrainModeExtendRequiresExplicitFlagAndPreservesDeadlineWhenOmitted(t *testing.T) {
	s, g := drainTestServer(t)
	before := time.Now().UTC()
	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200, "reason": "initial"})
	saved := g.ProducerHold.Saved["surge"]["strategist"]
	firstUntil := *g.ProducerHold.Until

	// Bare hold (no for_s/until) even with extend=true preserves the deadline and is a no-op.
	engageDrain(t, s, map[string]any{"action": "hold", "extend": true})
	if g.ProducerHold.Until == nil || !g.ProducerHold.Until.Equal(firstUntil) {
		t.Fatalf("bare extend altered deadline: got %v, want %v", g.ProducerHold.Until, firstUntil)
	}
	if g.ProducerHold.Reason != "initial" {
		t.Fatalf("bare extend altered reason: got %q, want initial", g.ProducerHold.Reason)
	}
	if audits := s.audit.RecentWithPrefixSince(before.Add(-time.Second), "producer_hold"); len(audits) != 1 {
		t.Fatalf("bare extend wrote %d audit rows, want 1", len(audits))
	}

	// Reason-only extend updates reason without dropping the deadline.
	engageDrain(t, s, map[string]any{"action": "hold", "extend": true, "reason": "updated"})
	if g.ProducerHold.Until == nil || !g.ProducerHold.Until.Equal(firstUntil) {
		t.Fatalf("reason-only extend altered deadline: got %v, want %v", g.ProducerHold.Until, firstUntil)
	}
	if g.ProducerHold.Reason != "updated" {
		t.Fatalf("reason-only extend reason = %q, want updated", g.ProducerHold.Reason)
	}

	// Explicit for_s extend moves the deadline forward and keeps saved cadences & reason.
	engageDrain(t, s, map[string]any{"action": "hold", "extend": true, "for_s": 14400})
	if g.ProducerHold.Until == nil || !g.ProducerHold.Until.After(firstUntil) {
		t.Fatalf("for_s extend did not move deadline forward: first=%v now=%v", firstUntil, g.ProducerHold.Until)
	}
	if g.ProducerHold.Reason != "updated" || g.ProducerHold.Saved["surge"]["strategist"] != saved {
		t.Fatalf("for_s extend clobbered reason or saved: reason=%q saved=%q", g.ProducerHold.Reason, g.ProducerHold.Saved["surge"]["strategist"])
	}

	// Explicit for_s=0 with extend=true clears the deadline to unbounded.
	engageDrain(t, s, map[string]any{"action": "hold", "extend": true, "for_s": 0})
	if g.ProducerHold.Until != nil {
		t.Fatalf("for_s=0 extend did not clear deadline: got %v", g.ProducerHold.Until)
	}
	if g.ProducerHold.Reason != "updated" || g.ProducerHold.Saved["surge"]["strategist"] != saved {
		t.Fatalf("for_s=0 extend clobbered reason or saved: reason=%q saved=%q", g.ProducerHold.Reason, g.ProducerHold.Saved["surge"]["strategist"])
	}
}

func TestDrainModeExpiryReleases(t *testing.T) {
	s, g := drainTestServer(t)
	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200})
	past := time.Now().UTC().Add(-time.Minute)
	g.ProducerHold.Until = &past

	s.reconcileProducerHold()

	if g.ProducerHold.Engaged {
		t.Fatal("expired hold stayed engaged")
	}
	if got := g.Modes["surge"].Cadences["strategist"]; got != "15m" {
		t.Errorf("strategist surge = %q after expiry, want the saved 15m", got)
	}
}

func TestDrainModeReleaseAfterManualEditRestoresSaved(t *testing.T) {
	s, g := drainTestServer(t)
	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200})

	// Someone edits a paused producer while the hold is engaged.
	g.Modes["busy"].Cadences["strategist"] = "5m"

	doPost(s, "/api/producers/hold", map[string]any{"action": "release"})
	if got := g.Modes["busy"].Cadences["strategist"]; got != "1h" {
		t.Errorf("busy strategist = %q after release, want the saved 1h", got)
	}
}

func TestDrainModeGetReportsState(t *testing.T) {
	s, _ := drainTestServer(t)
	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200, "reason": "manual"})

	rec := doOwnerGet(s, "/api/producers/hold")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET hold: status %d", rec.Code)
	}
	st := holdStateFromRec(t, rec.Body.Bytes())
	if !st.Engaged || st.Reason != "manual" || st.SavedCount != 4 || st.Until == "" {
		t.Fatalf("GET hold = %+v, want engaged with reason/until/saved_count", st)
	}
}

// A hold engaged before an upgrade never scanned the producers the upgrade
// created: guide and operations were not producers when the hold engaged, so
// they are not in Saved, and without the reconcile their cadences would keep
// running while every Drain gate refused their work. The reconcile pauses
// each newly held producer whose cadence still runs and saves it, so a
// release restores it and the roster marks it; a cadence that was already
// paused before the hold is neither saved nor marked.
func TestDrainReconcilePausesProducersHeldAfterEngage(t *testing.T) {
	s, g := drainTestServer(t)

	// The hold as an engage left it before the upgrade: strategist saved and
	// paused, guide and operations cadences present but unsaved (not
	// producers then), operations paused by hand.
	saved := map[string]map[string]config.Cadence{}
	for modeName, mode := range g.Modes {
		saved[modeName] = map[string]config.Cadence{"strategist": mode.Cadences["strategist"]}
		mode.Cadences["guide"] = "2h"
		mode.Cadences["operations"] = "pause"
		mode.Cadences["strategist"] = "pause"
		g.Modes[modeName] = mode
	}
	g.ProducerHold = config.ProducerHoldConfig{
		Engaged: true,
		Until:   drainDeadline(time.Hour),
		Saved:   saved,
	}

	s.reconcileProducerHold()

	for modeName, mode := range g.Modes {
		if got := mode.Cadences["guide"]; got != "pause" {
			t.Errorf("mode %s: newly held guide = %q, want pause", modeName, got)
		}
		if got := mode.Cadences["operations"]; !got.IsPaused() {
			t.Errorf("mode %s: manually paused operations = %q, want the pause untouched", modeName, got)
		}
		if got, want := g.ProducerHold.Saved[modeName]["guide"], config.Cadence("2h"); got != want {
			t.Errorf("mode %s: saved guide cadence = %q, want %q", modeName, got, want)
		}
		if _, savedNow := g.ProducerHold.Saved[modeName]["operations"]; savedNow {
			t.Errorf("mode %s: the manually paused operations cadence was saved; it must stay unmarked", modeName)
		}
	}
	if !producerHoldSavedRunning(g.ProducerHold, "busy", "guide") {
		t.Error("guide is not marked as held: producerHoldSavedRunning is false after the reconcile")
	}
	if producerHoldSavedRunning(g.ProducerHold, "busy", "operations") {
		t.Error("manually paused operations would be marked as held by Drain mode")
	}

	// A release restores what the reconcile saved exactly as an engage-saved
	// cadence: guide returns to the cadence it ran before the hold reached it.
	if rec := doPost(s, "/api/producers/hold", map[string]any{"action": "release"}); rec.Code != http.StatusOK {
		t.Fatalf("release: status %d body %s", rec.Code, rec.Body.String())
	}
	if got := g.Modes["busy"].Cadences["guide"]; got != "2h" {
		t.Errorf("guide busy cadence after release = %q, want the saved 2h", got)
	}
	if got := g.Modes["busy"].Cadences["operations"]; !got.IsPaused() {
		t.Errorf("the manual pause on operations did not survive release: cadence %q", got)
	}
}
