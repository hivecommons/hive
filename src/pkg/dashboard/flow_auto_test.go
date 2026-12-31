package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// Auto, the Flow panel's third switch position (hivecommons/hive#28692, plan
// step 3): the level gate, the apply itself, and what the switch and bounds
// store. The board that makes the advice slower is the one
// TestFlowControlReadsTheBoard builds; the owner's Apply is
// flow_apply_undo_test.go.

// flowAutoServer is a panel server with the switch on Auto and the hive at
// level 5, the lowest Auto acts at.
func flowAutoServer(t *testing.T) (*Server, *config.GovernorConfig, time.Time) {
	t.Helper()
	s, g, now := flowPanelServer(t)
	g.FlowBalance.Mode = config.FlowModeAuto
	five := 5
	s.deps.Config.ACMMLevel = &five
	return s, g, now
}

// flowAutoBoard is the board that makes the advice one step slower, with a
// producer behind the work so the rules blame the producers.
func flowAutoBoard(s *Server, now time.Time) (*StageTrackerResponse, *StatusPayload) {
	opened := flowIssue(1, now.Add(-10*time.Minute))
	opened.By = flowByProducer
	s.flowHistory().RecordOpened([]flowOpenedIssue{opened}, now)
	status := minimalPayload()
	status.Governor.Mode = "busy"
	return &StageTrackerResponse{OpenPRs: 8, Health: &askpolicy.Health{Moving: 8}}, status
}

func TestFlowAutoLevelIsTheLowestWatched(t *testing.T) {
	s, _, _ := flowPanelServer(t)
	five, six := 5, 6
	s.deps.Config.ACMMLevel = &six
	status := minimalPayload()
	status.Repos = []FrontendRepo{{Name: "one", Full: "acme/one"}, {Name: "two", Full: "acme/two"}}

	if got := flowAutoLevel(s.deps.Config, status); got != 6 {
		t.Fatalf("level with no override = %d, want 6", got)
	}
	// A repository held at 4 keeps the whole hive on Advise, whatever the
	// hive's own level.
	four := 4
	s.deps.Config.Project.RepoPolicies = append(s.deps.Config.Project.RepoPolicies, config.RepoPolicy{Repo: "acme/two", ACMMLevel: &four})
	if got := flowAutoLevel(s.deps.Config, status); got != 4 {
		t.Fatalf("level with one held lower = %d, want 4", got)
	}
	if held := flowAutoHeld(s.deps.Config, status); !strings.Contains(held, "4") {
		t.Fatalf("held sentence = %q, want the level in it", held)
	}
	if flowAutoOn(s.deps.Config, status) {
		t.Error("Auto is on below level 5")
	}
	// With no repositories the hive's own level decides, and one not set
	// reads as 1, like the level chip.
	if got := flowAutoLevel(s.deps.Config, minimalPayload()); got != 6 {
		t.Fatalf("level with no repos = %d, want the hive's 6", got)
	}
	s.deps.Config.ACMMLevel = &five
	if got := flowAutoLevel(s.deps.Config, nil); got != 5 {
		t.Fatalf("level at the hive's own 5 = %d", got)
	}
}

func TestFlowAutoAppliesTheAdviceItself(t *testing.T) {
	s, g, now := flowAutoServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	resp, status := flowAutoBoard(s, now)

	got := s.flowControl(resp, status, nil, now)
	if got.Mode != "auto" || got.AutoHeld != "" {
		t.Fatalf("mode = %q, held = %q, want Auto acting", got.Mode, got.AutoHeld)
	}
	if g.Modes["busy"].Cadences["strategist"] != "2h" {
		t.Fatalf("cadence after the board = %q, want 2h applied by Auto", g.Modes["busy"].Cadences["strategist"])
	}
	entries := s.flow.changes.Since(now.Add(-time.Hour))
	if len(entries) != 1 || entries[0].Who != flowAutoWho {
		t.Fatalf("change log = %+v, want one entry by the flow controller", entries)
	}
	if entries[0].Changes[0].From != "1h" || entries[0].Changes[0].To != "2h" {
		t.Fatalf("entry = %+v, want strategist from 1h to 2h", entries[0])
	}

	// The next board does not apply it again: the plan is spent and the
	// cool-down its own change started holds the advice.
	s.flowControl(resp, status, nil, now)
	if g.Modes["busy"].Cadences["strategist"] != "2h" || len(s.flow.changes.Since(now.Add(-time.Hour))) != 1 {
		t.Fatalf("second board applied again: cadence %q, entries %d", g.Modes["busy"].Cadences["strategist"], len(s.flow.changes.Since(now.Add(-time.Hour))))
	}
}

func TestFlowAutoHeldToAdviseBelowLevel5(t *testing.T) {
	s, g, now := flowPanelServer(t)
	g.FlowBalance.Mode = config.FlowModeAuto
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	resp, status := flowAutoBoard(s, now)

	// The hive's level is not set, so it reads as 1: Auto holds, nothing
	// moves, and the answer says why while the switch keeps the owner's
	// choice.
	got := s.flowControl(resp, status, nil, now)
	if got.Mode != "auto" || got.AutoHeld == "" {
		t.Fatalf("mode = %q, held = %q", got.Mode, got.AutoHeld)
	}
	if g.Modes["busy"].Cadences["strategist"] != "1h" {
		t.Fatalf("cadence moved to %q below level 5", g.Modes["busy"].Cadences["strategist"])
	}
	if entries := s.flow.changes.Since(now.Add(-time.Hour)); len(entries) != 0 {
		t.Fatalf("change log = %+v, want nothing", entries)
	}
}

func TestFlowAutoBoundsClipAndRetry(t *testing.T) {
	s, g, now := flowAutoServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	resp, status := flowAutoBoard(s, now)

	// The plan moves strategist from 1h to 2h; a bound that leaves at least
	// three hours between turns drops the step, and nothing is recorded.
	g.FlowBalance.Bounds = config.FlowAutoBoundsConfig{CadenceMinS: 3 * 60 * 60}
	s.flowControl(resp, status, nil, now)
	if g.Modes["busy"].Cadences["strategist"] != "1h" {
		t.Fatalf("cadence moved to %q outside the bounds", g.Modes["busy"].Cadences["strategist"])
	}
	if entries := s.flow.changes.Since(now.Add(-time.Hour)); len(entries) != 0 {
		t.Fatalf("change log = %+v, want nothing clipped away", entries)
	}

	// The owner widens the bounds to two hours: a step that lands exactly on
	// the floor is taken — the least time between turns, as the ladder's own
	// fastest rung is the default — and the same plan is tried again and
	// applies.
	g.FlowBalance.Bounds = config.FlowAutoBoundsConfig{CadenceMinS: 2 * 60 * 60}
	s.flowControl(resp, status, nil, now)
	if g.Modes["busy"].Cadences["strategist"] != "2h" {
		t.Fatalf("cadence = %q, want 2h inside the bounds", g.Modes["busy"].Cadences["strategist"])
	}
}

func TestFlowAutoMovesOnlyTheNamedProducers(t *testing.T) {
	s, g, now := flowAutoServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	// The plan's one producer is strategist; a bound naming another producer
	// leaves the plan clipped to nothing.
	g.FlowBalance.Bounds = config.FlowAutoBoundsConfig{Producers: []string{"scanner"}}
	resp, status := flowAutoBoard(s, now)
	s.flowControl(resp, status, nil, now)
	if g.Modes["busy"].Cadences["strategist"] != "1h" {
		t.Fatalf("cadence = %q, want 1h: strategist is not in the bounds' producers", g.Modes["busy"].Cadences["strategist"])
	}
	if entries := s.flow.changes.Since(now.Add(-time.Hour)); len(entries) != 0 {
		t.Fatalf("change log = %+v, want nothing", entries)
	}
}

func TestFlowAutoWaitAfterAChange(t *testing.T) {
	s, g, now := flowAutoServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	// A wait of two minutes: the change Auto made holds the advice only that
	// long on the next board, where the default would hold it an hour.
	g.FlowBalance.Bounds = config.FlowAutoBoundsConfig{WaitAfterChangeS: 120}
	resp, status := flowAutoBoard(s, now)
	s.flowControl(resp, status, nil, now)
	if got := s.flowControl(resp, status, nil, now); got.Advice == nil || got.Advice.State != "hold" || !strings.Contains(got.Advice.Line, "2 minutes") {
		t.Fatalf("advice after the change = %+v, want a hold naming the wait", got.Advice)
	}
}

func TestFlowAutoWaitOutlastsTheHour(t *testing.T) {
	s, g, now := flowAutoServer(t)
	g.FlowBalance.Targets = config.FlowTargetsConfig{InWorkMax: 3}
	// A wait of three hours, and a cadence change two hours ago in the audit
	// files: the change is past the default hour but inside the wait the
	// bounds set, so the advice still holds and Auto does not move the next
	// rung early.
	g.FlowBalance.Bounds = config.FlowAutoBoundsConfig{WaitAfterChangeS: 3 * 60 * 60}
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	t.Cleanup(setAuditLogPathForTest(path))
	s.audit = &AuditLog{}
	at := now.Add(-2 * time.Hour).UTC().Truncate(time.Second)
	line, err := json.Marshal(AuditEntry{Timestamp: at.Format(time.RFC3339), Action: "config_agent_cadences"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, status := flowAutoBoard(s, now)
	got := s.flowControl(resp, status, nil, now)
	if got.Advice == nil || got.Advice.State != "hold" || !strings.Contains(got.Advice.Line, "3 hours") {
		t.Fatalf("advice with a change two hours ago = %+v, want a hold naming the three-hour wait", got.Advice)
	}
	if cadence := g.Modes["busy"].Cadences["strategist"]; cadence != "1h" {
		t.Fatalf("cadence = %q, want 1h: a change inside the wait holds Auto", cadence)
	}
	if entries := s.flow.changes.Since(now.Add(-3 * time.Hour)); len(entries) != 0 {
		t.Fatalf("change log = %+v, want nothing while the wait holds", entries)
	}
}

func TestFlowAutoRecordsOnlyWhatItWrote(t *testing.T) {
	s, g, now := flowAutoServer(t)
	// A plan one of whose changes names a governor mode the owner removed
	// after the board that remembered it: the change that still has its mode
	// is written and recorded, the one whose mode is gone is neither, so the
	// log claims no move that did not happen and Undo finds every change the
	// entry names.
	s.flowBalance.rememberAdvice(&autobalance.FlowAdvice{
		ID: "plan", Line: "why", Changes: []autobalance.Change{
			{Mode: "busy", Agent: "strategist", From: "1h", To: "2h"},
			{Mode: "gone", Agent: "scanner", From: "30m", To: "1h"},
		},
	})
	s.flowAutoApply("plan", now)
	if cadence := g.Modes["busy"].Cadences["strategist"]; cadence != "2h" {
		t.Fatalf("cadence = %q, want 2h written", cadence)
	}
	entries := s.flow.changes.Since(now.Add(-time.Hour))
	if len(entries) != 1 || len(entries[0].Changes) != 1 || entries[0].Changes[0].Agent != "strategist" {
		t.Fatalf("change log = %+v, want one entry carrying the strategist change only", entries)
	}

	// A plan every one of whose changes names a mode that is gone writes
	// nothing and records nothing at all.
	s.flowBalance.rememberAdvice(&autobalance.FlowAdvice{
		ID: "gone-plan", Line: "why", Changes: []autobalance.Change{{Mode: "gone", Agent: "scanner", From: "30m", To: "1h"}},
	})
	s.flowAutoApply("gone-plan", now)
	if entries := s.flow.changes.Since(now.Add(-time.Hour)); len(entries) != 1 {
		t.Fatalf("change log = %+v, want the one earlier entry only", entries)
	}
}

func TestFlowAutoRestampsAndRecordsWhatItReplaced(t *testing.T) {
	s, g, now := flowAutoServer(t)
	// A hand edit lands between the board that built the plan and the apply:
	// the entry is stamped with what the write replaced
	// (hivecommons/hive#28750), so Undo puts the hand value back rather than
	// the stale one the plan was built on, and the hourly record says the
	// same change, by the hive.
	g.Modes["busy"].Cadences["strategist"] = "45m"
	s.flowBalance.rememberAdvice(&autobalance.FlowAdvice{
		ID: "plan", Line: "why", Changes: []autobalance.Change{
			{Mode: "busy", Agent: "strategist", From: "1h", To: "2h"},
		},
	})
	s.flowAutoApply("plan", now)
	entries := s.flow.changes.Since(now.Add(-time.Hour))
	if len(entries) != 1 || len(entries[0].Changes) != 1 || entries[0].Changes[0].From != "45m" || entries[0].Changes[0].To != "2h" {
		t.Fatalf("change log = %+v, want one entry stamped strategist from the hand-edited 45m to 2h", entries)
	}
	recorded := s.flowHistory().ChangesBetween(now.Add(-time.Hour), now.Add(time.Hour))
	if len(recorded) != 1 || recorded[0].What != "strategist" || recorded[0].From != "45m" || recorded[0].To != "2h" || recorded[0].By != autobalance.FlowChangeByHive {
		t.Fatalf("hourly record = %+v, want strategist from 45m to 2h by the hive", recorded)
	}
}

func TestFlowBalanceSettingsPutModeAndBounds(t *testing.T) {
	s, g, _ := flowPanelServer(t)
	const path = "/api/config/governor/flow-balance"
	put := func(body map[string]any) int { return doPut(s, path, body).Code }

	if put(map[string]any{"mode": "auto"}) != http.StatusOK || g.FlowMode() != config.FlowModeAuto {
		t.Fatalf("mode auto: %q", g.FlowBalance.Mode)
	}
	if put(map[string]any{"mode": "advise"}) != http.StatusOK || g.FlowMode() != config.FlowModeAdvise {
		t.Fatalf("mode advise: %q", g.FlowBalance.Mode)
	}
	if put(map[string]any{"mode": "off"}) != http.StatusOK || g.FlowBalanceEnabled() {
		t.Fatalf("mode off left the advice on: %+v", g.FlowBalance)
	}
	// The radio sends the mode alone, so every position carries the switch's
	// on and off itself: picking advise or auto with the panel off switches it
	// on, as picking off switches it off. Off→Advise first, then Off→Auto.
	if put(map[string]any{"mode": "advise"}) != http.StatusOK || !g.FlowBalanceEnabled() || g.FlowMode() != config.FlowModeAdvise {
		t.Fatalf("off to advise: enabled %t, mode %q", g.FlowBalanceEnabled(), g.FlowMode())
	}
	if put(map[string]any{"mode": "off"}) != http.StatusOK || g.FlowBalanceEnabled() {
		t.Fatalf("mode off left the advice on again: %+v", g.FlowBalance)
	}
	if put(map[string]any{"mode": "auto"}) != http.StatusOK || !g.FlowBalanceEnabled() || g.FlowMode() != config.FlowModeAuto {
		t.Fatalf("off to auto: enabled %t, mode %q", g.FlowBalanceEnabled(), g.FlowMode())
	}
	if put(map[string]any{"mode": "wrong"}) != http.StatusBadRequest {
		t.Error("an unknown mode is stored")
	}

	bounds := map[string]any{"producers": []string{"strategist", "scanner"}, "cadence_min_s": 600, "cadence_max_s": 7200, "wait_after_change_s": 3600}
	if put(map[string]any{"bounds": bounds}) != http.StatusOK {
		t.Fatal("bounds refused")
	}
	if inForce := g.FlowAutoBounds(); inForce.CadenceMinS != 600 || inForce.CadenceMaxS != 7200 || len(inForce.Producers) != 2 {
		t.Fatalf("bounds in force = %+v", inForce)
	}
	for _, bad := range []map[string]any{
		{"bounds": map[string]any{"cadence_min_s": 30}},
		{"bounds": map[string]any{"cadence_min_s": 7200, "cadence_max_s": 600}},
		{"bounds": map[string]any{"wait_after_change_s": 30}},
	} {
		if code := put(bad); code != http.StatusBadRequest {
			t.Errorf("%v: status %d, want 400", bad, code)
		}
	}
	// An unset bound reads as the default in force.
	if put(map[string]any{"bounds": map[string]any{}}) != http.StatusOK {
		t.Fatal("empty bounds refused")
	}
	if inForce := g.FlowAutoBounds(); inForce.CadenceMinS != config.DefaultFlowAutoCadenceMinS || inForce.CadenceMaxS != config.DefaultFlowAutoCadenceMaxS || inForce.WaitAfterChangeS != config.DefaultFlowAutoWaitS {
		t.Fatalf("defaults = %+v", inForce)
	}
}
