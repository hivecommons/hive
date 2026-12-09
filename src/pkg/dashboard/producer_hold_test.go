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
	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 7200})
	saved := g.ProducerHold.Saved["surge"]["strategist"]

	engageDrain(t, s, map[string]any{"action": "hold", "for_s": 60})
	if got := g.ProducerHold.Saved["surge"]["strategist"]; got != saved {
		t.Fatalf("second hold overwrote the saved original: %q, want %q", got, saved)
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
