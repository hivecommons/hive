package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/governor"
)

// The governor's cadence for Clanker-run roles (hivecommons/hive#26195). The
// invariant: a role of an enforced class starts a turn only when the cadence
// the governor gives it in the CURRENT mode has elapsed since its last turn,
// on every path (the producer check, relay selection, pushed fixes); pause and
// Drain mode win; the answer survives a restart; and a role of any other
// class is never refused.

// cadenceModes is the governor config the tests pace quality with: 30m in
// busy, paused by the class policy in surge, 2h in idle, and nothing in quiet
// (so quiet falls back to idle's 2h). dedupe, a drainer, has 1h everywhere.
func cadenceModes(cfg *config.Config) {
	cfg.Governor.Modes = map[string]config.ModeConfig{
		"idle":  {Cadences: map[string]config.Cadence{"quality": "2h", "dedupe": "1h", "scanner": "15m"}},
		"quiet": {Cadences: map[string]config.Cadence{}},
		"busy":  {Cadences: map[string]config.Cadence{"quality": "30m"}},
		"surge": {Cadences: map[string]config.Cadence{}, Policies: map[string]string{"produces": "pause"}},
	}
	cfg.CompileModePolicies()
}

func cadenceServer(t *testing.T, mode governor.Mode) *Server {
	t.Helper()
	s := drainRoleWorkServer(t)
	cadenceModes(s.deps.Config)
	s.deps.Governor.SetMode(mode)
	return s
}

// backdateTurn moves the role's last turn start into the past, as if the
// clock had advanced by d.
func backdateTurn(t *testing.T, s *Server, role string, d time.Duration) {
	t.Helper()
	st := s.roleTurns()
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.records[role]
	if !ok || rec.StartedAt.IsZero() {
		t.Fatalf("no recorded turn for %s to backdate", role)
	}
	rec.StartedAt = rec.StartedAt.Add(-d)
	st.records[role] = rec
	st.persistLocked()
}

func mustParseTime(t *testing.T, raw string) time.Time {
	t.Helper()
	got, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatalf("time %q: %v", raw, err)
	}
	return got
}

func TestProducerAllowedFollowsTheCadenceOfTheCurrentMode(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)

	first := producerAllowed(t, s, "role=quality", "alice")
	if !first.Allowed || first.Refusal != "" || first.TurnID == "" {
		t.Fatalf("first ask in busy = %+v, want allowed with a turn id", first)
	}
	if first.Mode != "busy" || first.Cadence == nil || first.Cadence.Cadence != "30m" ||
		first.Cadence.Source != config.RoleCadenceSourceMode || !first.Cadence.Enforced ||
		first.Cadence.IntervalSeconds != int64((30*time.Minute)/time.Second) {
		t.Fatalf("first answer cadence = mode %q %+v, want busy 30m from the mode cadence, enforced", first.Mode, first.Cadence)
	}
	if first.Cadence.LastTurn == nil || first.Cadence.LastTurn.TurnID != first.TurnID || first.Cadence.LastTurn.Reported {
		t.Fatalf("allowed answer last_turn = %+v, want the turn it just started, not yet reported", first.Cadence.LastTurn)
	}
	started := mustParseTime(t, first.Cadence.LastTurn.StartedAt)

	// The same minute, a second scheduler tick: the interval has not elapsed.
	second := producerAllowed(t, s, "role=quality", "alice")
	if second.Allowed || second.Refusal != refusalGovernorCadence || second.TurnID != "" {
		t.Fatalf("second ask inside the interval = %+v, want refused %q", second, refusalGovernorCadence)
	}
	if got := mustParseTime(t, second.NextAllowedAt); !got.Equal(started.Add(30 * time.Minute)) {
		t.Fatalf("next_allowed_at = %s, want last turn + 30m = %s", got, started.Add(30*time.Minute))
	}
	if second.Cadence.NextAllowedAt != second.NextAllowedAt {
		t.Errorf("cadence.next_allowed_at %q differs from next_allowed_at %q", second.Cadence.NextAllowedAt, second.NextAllowedAt)
	}
	for _, want := range []string{"quality", "busy", "30m", second.NextAllowedAt} {
		if !strings.Contains(second.Reason, want) {
			t.Errorf("refusal reason %q does not name %q", second.Reason, want)
		}
	}
	if got, _ := s.roleTurns().get("quality"); got.TurnID != first.TurnID {
		t.Fatalf("a refused ask replaced the recorded turn: %q, want %q", got.TurnID, first.TurnID)
	}

	// 29 minutes later it is still not time; at 30 it is.
	backdateTurn(t, s, "quality", 29*time.Minute)
	if got := producerAllowed(t, s, "role=quality", "alice"); got.Allowed {
		t.Fatalf("29m into a 30m cadence was allowed: %+v", got)
	}
	backdateTurn(t, s, "quality", time.Minute)
	third := producerAllowed(t, s, "role=quality", "alice")
	if !third.Allowed || third.TurnID == "" || third.TurnID == first.TurnID {
		t.Fatalf("ask after the interval = %+v, want allowed with a new turn id", third)
	}
}

func TestModeChangeTakesEffectOnTheNextAsk(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed {
		t.Fatalf("first ask = %+v", got)
	}
	backdateTurn(t, s, "quality", 45*time.Minute)

	// Busy: 45m into a 30m cadence is due. Idle: 45m into 2h is not. No
	// reload, no reconcile: only the governor's mode changed.
	s.deps.Governor.SetMode(governor.ModeIdle)
	idle := producerAllowed(t, s, "role=quality", "alice")
	if idle.Allowed || idle.Refusal != refusalGovernorCadence || idle.Mode != "idle" || idle.Cadence.Cadence != "2h" {
		t.Fatalf("idle = %+v cadence %+v, want refused on the 2h idle cadence", idle, idle.Cadence)
	}

	// Quiet names no cadence for quality: the idle entry is the fallback.
	s.deps.Governor.SetMode(governor.ModeQuiet)
	quiet := producerAllowed(t, s, "role=quality", "alice")
	if quiet.Allowed || quiet.Mode != "quiet" || quiet.Cadence.Cadence != "2h" || quiet.Cadence.Source != config.RoleCadenceSourceIdle {
		t.Fatalf("quiet = %+v cadence %+v, want refused on idle's 2h fallback", quiet, quiet.Cadence)
	}

	// Surge pauses the class: refused whatever the last turn was, no time given.
	s.deps.Governor.SetMode(governor.ModeSurge)
	surge := producerAllowed(t, s, "role=quality", "alice")
	if surge.Allowed || surge.Refusal != refusalGovernorPaused || surge.NextAllowedAt != "" ||
		surge.Cadence.Cadence != roleCadencePauseDisplay || !surge.Cadence.Paused || surge.Cadence.Source != config.RoleCadenceSourcePolicy {
		t.Fatalf("surge = %+v cadence %+v, want refused %q by the mode policy", surge, surge.Cadence, refusalGovernorPaused)
	}
	if !strings.Contains(surge.Reason, "surge") || !strings.Contains(surge.Reason, "policies") {
		t.Errorf("pause reason %q does not name the surge policy", surge.Reason)
	}

	// Back to busy: due again at once.
	s.deps.Governor.SetMode(governor.ModeBusy)
	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed || got.Mode != "busy" {
		t.Fatalf("back in busy = %+v, want allowed", got)
	}
}

func TestDrainAndManualPauseWinOverADueCadence(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	cfg := s.deps.Config

	// Drain mode: refused as drained, and no turn is started, although the
	// cadence itself is due.
	setDrain(cfg, drainDeadline(time.Hour))
	drained := producerAllowed(t, s, "role=quality", "alice")
	if drained.Allowed || drained.Refusal != taskUnavailableProducerDrain || drained.TurnID != "" {
		t.Fatalf("during drain = %+v, want refused %q", drained, taskUnavailableProducerDrain)
	}
	if drained.Cadence == nil || !drained.Cadence.Due || drained.Mode != "busy" {
		t.Fatalf("drained answer cadence = %+v, want the cadence still reported (and due)", drained.Cadence)
	}
	if _, ok := s.roleTurns().get("quality"); ok {
		if rec, _ := s.roleTurns().get("quality"); rec.TurnID != "" {
			t.Fatalf("a drained ask started turn %q", rec.TurnID)
		}
	}
	cfg.Governor.ProducerHold = config.ProducerHoldConfig{}

	// A hand pause of the hive agent pauses the Clanker runs of its role.
	agent := cfg.Agents["quality"]
	agent.Paused = true
	cfg.Agents["quality"] = agent
	paused := producerAllowed(t, s, "role=quality", "alice")
	if paused.Allowed || paused.Refusal != refusalGovernorPaused || paused.Cadence.Source != roleCadenceSourceAgentPaused || !paused.Cadence.Paused {
		t.Fatalf("manually paused = %+v cadence %+v, want refused %q from the agent pause", paused, paused.Cadence, refusalGovernorPaused)
	}
	agent.Paused = false
	cfg.Agents["quality"] = agent
	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed {
		t.Fatalf("after resume = %+v, want allowed", got)
	}
}

func TestCadenceIsEnforcedOnlyOnTheConfiguredClasses(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	cfg := s.deps.Config

	// dedupe is a drainer with a 1h cadence. By default it is reported and
	// never refused.
	for i := 0; i < 2; i++ {
		got := producerAllowed(t, s, "role=dedupe", "alice")
		if !got.Allowed || got.Cadence == nil || got.Cadence.Enforced || got.Cadence.Cadence != "1h" || got.TurnID == "" {
			t.Fatalf("drainer ask %d = %+v cadence %+v, want allowed, cadence 1h reported, not enforced", i, got, got.Cadence)
		}
	}

	// One config line turns the same gate on for drainers.
	classes := []string{config.QueueEffectProduces, config.QueueEffectResolves}
	cfg.Governor.ClankerCadenceClasses = &classes
	held := producerAllowed(t, s, "role=dedupe", "alice")
	if held.Allowed || held.Refusal != refusalGovernorCadence || !held.Cadence.Enforced {
		t.Fatalf("drainer with resolves enforced = %+v, want refused %q", held, refusalGovernorCadence)
	}

	// An empty list turns it off for producers too.
	none := []string{}
	cfg.Governor.ClankerCadenceClasses = &none
	for i := 0; i < 2; i++ {
		if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed || got.Cadence.Enforced {
			t.Fatalf("producer ask %d with the gate off = %+v", i, got)
		}
	}
}

func TestPeekAnswersWithoutStartingATurn(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	for i := 0; i < 2; i++ {
		got := producerAllowed(t, s, "role=quality&peek=true", "alice")
		if !got.Allowed || !got.Peek || got.TurnID != "" {
			t.Fatalf("peek %d = %+v, want allowed, marked peek, no turn id", i, got)
		}
	}
	if rec, _ := s.roleTurns().get("quality"); rec.TurnID != "" || !rec.LastAskedAt.IsZero() {
		t.Fatalf("a peek left a record: %+v", rec)
	}
	if got := producerAllowed(t, s, "role=quality&peek=0", "alice"); !got.Allowed || got.Peek || got.TurnID == "" {
		t.Fatalf("real ask after peeks = %+v, want allowed with a turn id", got)
	}
}

func TestLastTurnSurvivesAHiveRestart(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), roleTurnsFileName)
	old := roleTurnsPath
	roleTurnsPath = ledger
	t.Cleanup(func() { roleTurnsPath = old })

	s := cadenceServer(t, governor.ModeBusy)
	first := producerAllowed(t, s, "role=quality", "alice")
	if !first.Allowed {
		t.Fatalf("first ask = %+v", first)
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-turn", "alice", map[string]any{
		"role": "quality", "turn_id": first.TurnID, "phase": "finished", "status": "ok", "issues_filed": 2, "issues_verified": 2})
	if rec.Code != http.StatusOK {
		t.Fatalf("finish report: %d %s", rec.Code, rec.Body.String())
	}
	before := producerAllowed(t, s, "role=quality", "alice")

	// Restart: a new server reads the same ledger.
	restarted := cadenceServer(t, governor.ModeBusy)
	after := producerAllowed(t, restarted, "role=quality", "alice")
	if after.Allowed || after.Refusal != refusalGovernorCadence || after.NextAllowedAt != before.NextAllowedAt {
		t.Fatalf("after restart = %+v, want the same refusal until %s", after, before.NextAllowedAt)
	}
	turn := after.Cadence.LastTurn
	if turn == nil || turn.TurnID != first.TurnID || turn.IssuesFiled != 2 || turn.IssuesVerified != 2 || turn.Status != "ok" || turn.FinishedAt == "" || turn.By != "alice" {
		t.Fatalf("last turn after restart = %+v, want the finished turn with its issue counts", turn)
	}

	// A corrupt ledger costs one early turn, never a refused one.
	if err := os.WriteFile(ledger, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	corrupt := cadenceServer(t, governor.ModeBusy)
	if got := producerAllowed(t, corrupt, "role=quality", "alice"); !got.Allowed {
		t.Fatalf("with a corrupt ledger = %+v, want allowed", got)
	}
	// And the next write repairs it.
	if reloaded := newRoleTurnStore(ledger); len(reloaded.list()) != 1 {
		t.Fatalf("ledger after a write over the corrupt file holds %d records, want 1", len(reloaded.list()))
	}
}

func TestRoleTurnStoreWithoutAPathStaysInMemory(t *testing.T) {
	st := newRoleTurnStore("")
	now := time.Now().UTC()
	rec := st.start("quality", roleTurnTransportOneShot, "alice", now)
	if rec.TurnID == "" || rec.Status != roleTurnStatusRunning || !rec.StartedAt.Equal(now) {
		t.Fatalf("start = %+v", rec)
	}
	if got, ok := st.get("quality"); !ok || got.TurnID != rec.TurnID {
		t.Fatalf("get = %+v, %v", got, ok)
	}
	if missing := newRoleTurnStore(filepath.Join(t.TempDir(), "absent.json")); len(missing.list()) != 0 {
		t.Fatal("a missing ledger did not start empty")
	}
	// A nil store and an empty role are safe no-ops.
	var nilStore *roleTurnStore
	nilStore.noteAsk("quality", "alice", "", now)
	if _, ok := nilStore.get("quality"); ok || nilStore.list() != nil {
		t.Fatal("nil store returned records")
	}
	if got := nilStore.start("quality", "", "", now); got.TurnID != "" {
		t.Fatal("nil store started a turn")
	}
	if got := st.start("", "", "", now); got.TurnID != "" {
		t.Fatal("an empty role started a turn")
	}
	if _, ok := nilStore.reportFinished("quality", "", "ok", 0, 0, now); ok {
		t.Fatal("nil store finished a turn")
	}
	if got := nilStore.reportStarted("quality", "", "", "", now); got.TurnID != "" {
		t.Fatal("nil store reported a start")
	}
	// A start keeps what the role last asked.
	st.noteAsk("quality", "bob", refusalGovernorCadence, now)
	next := st.start("quality", roleTurnTransportRelay, "alice", now.Add(time.Minute))
	if next.LastAskedBy != "bob" || next.LastRefusal != refusalGovernorCadence || next.TurnID == rec.TurnID {
		t.Fatalf("second start = %+v, want a new turn that keeps the last ask", next)
	}
}

func postRoleTurn(t *testing.T, s *Server, user string, body map[string]any) (int, roleTurnReportResponse) {
	t.Helper()
	rec := roleWorkPost(t, s, "/api/contribute/role-turn", user, body)
	var out roleTurnReportResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode role-turn answer %q: %v", rec.Body.String(), err)
	}
	return rec.Code, out
}

func TestRoleTurnReportsAccountForTheTurn(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	s := cadenceServer(t, governor.ModeBusy)
	allowed := producerAllowed(t, s, "role=quality", "alice")
	grantedAt := allowed.Cadence.LastTurn.StartedAt

	// A start report confirms the turn the hive already started; it does not
	// move the cadence clock.
	code, started := postRoleTurn(t, s, "alice", map[string]any{"role": "quality", "turn_id": allowed.TurnID, "phase": "started"})
	if code != http.StatusOK || !started.OK || !started.Recorded || started.Turn == nil || !started.Turn.Reported ||
		started.Turn.StartedAt != grantedAt || started.Turn.Status != roleTurnStatusRunning {
		t.Fatalf("start report = %d %+v turn %+v, want the granted turn confirmed in place", code, started, started.Turn)
	}

	// A finish report for another turn changes nothing.
	code, stale := postRoleTurn(t, s, "alice", map[string]any{"role": "quality", "turn_id": "quality-old", "phase": "finished",
		"status": "ok", "issues_filed": 9, "repo": "myorg/repo1"})
	if code != http.StatusOK || !stale.OK || stale.Recorded || stale.Turn != nil || !strings.Contains(stale.Reason, "quality-old") {
		t.Fatalf("stale finish = %d %+v, want ok but not recorded", code, stale)
	}
	if rec, _ := s.roleTurns().get("quality"); !rec.FinishedAt.IsZero() || rec.IssuesFiled != 0 {
		t.Fatalf("a stale finish changed the current turn: %+v", rec)
	}
	if visit, ok := s.repoVisits().get("myorg/repo1"); ok {
		t.Fatalf("a stale finish recorded a producer visit: %+v", visit)
	}

	// The real finish records the outcome; counts are clamped, status bounded.
	code, done := postRoleTurn(t, s, "alice", map[string]any{"role": "quality", "turn_id": allowed.TurnID, "phase": " Finished ",
		"repo":   "myorg/repo1",
		"status": strings.Repeat("x", roleTurnMaxStatusLen+10), "issues_filed": roleTurnMaxIssues + 5, "issues_verified": -3})
	if code != http.StatusOK || !done.Recorded || done.Turn == nil || done.Turn.FinishedAt == "" ||
		done.Turn.IssuesFiled != roleTurnMaxIssues || done.Turn.IssuesVerified != 0 || len(done.Turn.Status) != roleTurnMaxStatusLen {
		t.Fatalf("finish report = %d %+v turn %+v", code, done, done.Turn)
	}
	if visit, ok := s.repoVisits().get("myorg/repo1"); !ok || visit.TurnID != allowed.TurnID {
		t.Fatalf("current finish recorded visit %+v, want turn %q", visit, allowed.TurnID)
	}
	// The finish does not make the next turn due: the cadence runs from the start.
	if got := producerAllowed(t, s, "role=quality", "alice"); got.Allowed {
		t.Fatalf("a finished turn made the next one due inside the interval: %+v", got)
	}

	// A start report for a turn the hive never recorded (it lost its ledger,
	// or the worker did not ask) is recorded as starting now, so it counts.
	code, unknown := postRoleTurn(t, s, "alice", map[string]any{"role": "dedupe", "turn_id": "dedupe-from-worker", "phase": "started"})
	if code != http.StatusOK || !unknown.Recorded || unknown.Turn == nil || unknown.Turn.TurnID != "dedupe-from-worker" ||
		unknown.Turn.Transport != roleTurnTransportOneShot || !unknown.Turn.Reported || unknown.Turn.By != "alice" {
		t.Fatalf("unrecorded start = %d %+v turn %+v", code, unknown, unknown.Turn)
	}
	// With no id at all the hive names the turn.
	if _, anon := postRoleTurn(t, s, "alice", map[string]any{"role": "dedupe", "phase": "started"}); anon.Turn == nil || anon.Turn.TurnID == "" || anon.Turn.TurnID == "dedupe-from-worker" {
		t.Fatalf("start with no id = %+v", anon.Turn)
	}
	// A finish with no id closes the current turn.
	if _, fin := postRoleTurn(t, s, "alice", map[string]any{"role": "dedupe", "phase": "finished", "status": "ok", "issues_filed": 1}); !fin.Recorded || fin.Turn.IssuesFiled != 1 {
		t.Fatalf("finish with no id = %+v", fin)
	}
	// A finish for a role with no turn at all records nothing.
	if rec, ok := s.roleTurns().reportFinished("strategist", "", "ok", 1, 1, time.Now()); ok || rec.TurnID != "" {
		t.Fatalf("finish with no turn = %+v, %v", rec, ok)
	}
}

func TestRoleTurnReportKeepsTheIdentityAndGrantGate(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	body := map[string]any{"role": "quality", "phase": "started"}

	if code, out := postRoleTurn(t, s, "", body); code != http.StatusUnauthorized || out.OK || out.Refusal != "identity_unknown" {
		t.Fatalf("no identity = %d %+v, want 401 identity_unknown", code, out)
	}
	if code, out := postRoleTurn(t, s, "mallory", body); code != http.StatusForbidden || out.OK || out.Refusal != taskUnavailableRoleNotPermitted {
		t.Fatalf("ungranted login = %d %+v, want 403", code, out)
	}
	if code, out := postRoleTurn(t, s, "alice", map[string]any{"role": "no-such-role", "phase": "started"}); code != http.StatusForbidden || out.Refusal != taskUnavailableRoleNotPermitted {
		t.Fatalf("unknown role = %d %+v, want 403", code, out)
	}
	if code, out := postRoleTurn(t, s, "alice", map[string]any{"role": "", "phase": "started"}); code != http.StatusForbidden || out.OK {
		t.Fatalf("empty role = %d %+v, want 403", code, out)
	}
	if code, out := postRoleTurn(t, s, "alice", map[string]any{"role": "quality", "phase": "paused"}); code != http.StatusBadRequest || out.OK || !strings.Contains(out.Reason, "phase") {
		t.Fatalf("bad phase = %d %+v, want 400", code, out)
	}
	if rec := roleWorkPost(t, s, "/api/contribute/role-turn", "alice", "not an object"); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body = %d, want 400", rec.Code)
	}
	if rec, _ := s.roleTurns().get("quality"); rec.TurnID != "" {
		t.Fatalf("a refused report recorded a turn: %+v", rec)
	}
}

func cadenceRelayHub(t *testing.T, mode governor.Mode) (*ContributeWSHub, *Server) {
	t.Helper()
	hub, s := drainRelayHub(t)
	cadenceModes(s.deps.Config)
	s.deps.Governor.SetMode(mode)
	return hub, s
}

func TestRelaySelectionFollowsTheSameCadenceAnswer(t *testing.T) {
	hub, s := cadenceRelayHub(t, governor.ModeBusy)
	relay := drainRelay("quality")

	first := hub.selectTask(relay)
	if first == nil || first.Type != "task_assign" || first.Number != 3 {
		t.Fatalf("first producer ask = %+v, want the quality issue", first)
	}
	rec, ok := s.roleTurns().get("quality")
	if !ok || rec.TurnID == "" || rec.Transport != roleTurnTransportRelay || rec.By != "alice" {
		t.Fatalf("a handed task did not record a relay turn: %+v", rec)
	}

	// The next ask is inside the 30m cadence: nothing is handed, and the
	// refusal is the one the producer check gives.
	second := hub.selectTask(drainRelay("quality"))
	if second == nil || second.Type != "task_unavailable" || second.Reason != refusalGovernorCadence {
		t.Fatalf("second producer ask = %+v, want task_unavailable %q", second, refusalGovernorCadence)
	}
	check := s.roleCadenceFor("quality", time.Now().UTC())
	if second.Message != check.Reason || check.Due {
		t.Fatalf("relay message %q differs from the role decision %q", second.Message, check.Reason)
	}
	if got := hub.selectFixOnlyTask(drainRelay("quality")); got == nil || got.Reason != refusalGovernorCadence {
		t.Fatalf("fix-only ask inside the cadence = %+v, want %q", got, refusalGovernorCadence)
	}
	if got, _ := s.roleTurns().get("quality"); got.TurnID != rec.TurnID || got.LastRefusal != refusalGovernorCadence {
		t.Fatalf("a refused ask changed the turn or was not noted: %+v", got)
	}
	// The scheduled turn of the same role reads the same clock: the producer
	// check decides from s.roleCadenceFor, which is what refused above.
	if check.Refusal != refusalGovernorCadence || check.LastTurn == nil || check.LastTurn.Transport != roleTurnTransportRelay {
		t.Fatalf("role decision after a relay turn = %+v, want refused on the relay's turn", check)
	}

	// Task done: the turn is closed, and the cadence still runs from its start.
	hub.noteRoleTurnFinished(relay, "ok")
	if got, _ := s.roleTurns().get("quality"); got.FinishedAt.IsZero() || got.Status != "ok" {
		t.Fatalf("relay turn not closed: %+v", got)
	}
	closed, _ := s.roleTurns().get("quality")
	hub.noteRoleTurnFinished(relay, "failed")
	if got, _ := s.roleTurns().get("quality"); got.Status != "ok" || !got.FinishedAt.Equal(closed.FinishedAt) {
		t.Fatalf("a second finish rewrote a closed turn: %+v", got)
	}
	if hub.roleCadenceGate(drainRelay("quality")) == nil {
		t.Fatal("finishing the task made the role due inside its interval")
	}

	// Surge pauses the class.
	s.deps.Governor.SetMode(governor.ModeSurge)
	if got := hub.selectTask(drainRelay("quality")); got == nil || got.Reason != refusalGovernorPaused {
		t.Fatalf("producer ask in surge = %+v, want %q", got, refusalGovernorPaused)
	}

	// After the interval, in busy, the role is handed work again.
	s.deps.Governor.SetMode(governor.ModeBusy)
	backdateTurn(t, s, "quality", 31*time.Minute)
	if hub.roleCadenceGate(drainRelay("quality")) != nil {
		t.Fatal("the gate still holds the role after its interval")
	}
}

func TestRelayGateLeavesDrainersPlainRelaysAndEmptyQueuesAlone(t *testing.T) {
	hub, s := cadenceRelayHub(t, governor.ModeBusy)

	// scanner has a 15m cadence in the idle fallback and is a drainer: a
	// handed task is recorded as its turn, and the gate never holds it.
	if msg := hub.selectTask(drainRelay("scanner")); msg == nil || msg.Type != "task_assign" {
		t.Fatalf("drainer relay = %+v, want a task", msg)
	}
	if rec, _ := s.roleTurns().get("scanner"); rec.TurnID == "" {
		t.Fatal("a drainer's handed task left no turn record")
	}
	if hub.roleCadenceGate(drainRelay("scanner")) != nil {
		t.Fatal("the cadence gate held a drainer")
	}
	if info, held := hub.roleCadenceHoldsConnection(drainRelay("scanner"), time.Now().UTC()); held || info.Enforced || info.Cadence != "15m" {
		t.Fatalf("drainer decision = %+v held=%v, want 15m reported and not enforced", info, held)
	}

	// A plain contributor relay (no role) is not paced and leaves no record.
	plain := drainRelay("")
	plain.clankerAgent = false
	if hub.roleCadenceGate(plain) != nil || hub.roleCadenceGate(nil) != nil {
		t.Fatal("the cadence gate held a relay with no role")
	}
	hub.noteRoleTurnHandedOut(plain, &WSMessage{Type: "task_assign"})
	hub.noteRoleTurnFinished(plain, "ok")
	hub.noteRoleTurnFinished(nil, "ok")
	hub.noteRoleTurnHandedOut(nil, &WSMessage{Type: "task_assign"})
	if got := s.roleTurns().list(); len(got) != 1 || got[0].Role != "scanner" {
		t.Fatalf("records after plain-relay traffic = %+v, want only scanner", got)
	}

	// Nothing to hand out: no turn is spent, so the role is still due.
	setStatusIssues(s)
	if msg := hub.selectTask(drainRelay("quality")); msg == nil || msg.Type != "task_unavailable" || msg.Reason == refusalGovernorCadence {
		t.Fatalf("producer ask on an empty queue = %+v, want an ordinary no-work answer", msg)
	}
	hub.noteRoleTurnHandedOut(drainRelay("quality"), nil)
	hub.noteRoleTurnHandedOut(drainRelay("quality"), &WSMessage{Type: "task_unavailable"})
	if rec, _ := s.roleTurns().get("quality"); rec.TurnID != "" {
		t.Fatalf("an empty queue spent the role's turn: %+v", rec)
	}
	if hub.roleCadenceGate(drainRelay("quality")) != nil {
		t.Fatal("the role is held although it ran no turn")
	}
	// An external assignment is a turn too.
	hub.noteRoleTurnHandedOut(drainRelay("quality"), &WSMessage{Type: "task_assign_external"})
	if rec, _ := s.roleTurns().get("quality"); rec.TurnID == "" {
		t.Fatal("an external assignment left no turn record")
	}

	// A hub with no server holds nothing.
	var nilHub *ContributeWSHub
	if nilHub.roleCadenceServer() != nil {
		t.Fatal("nil hub has a server")
	}
	if _, held := nilHub.roleCadenceHoldsConnection(drainRelay("quality"), time.Now()); held {
		t.Fatal("nil hub held a relay")
	}
}

func TestCadenceSkipsWaitingProducerRelayForPushedFixes(t *testing.T) {
	hub, s := covK2Hub(t)
	cadenceModes(s.deps.Config)
	s.deps.Governor.SetMode(governor.ModeBusy)
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	producer := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	producer.role = "quality"
	s.roleTurns().start("quality", roleTurnTransportRelay, "alice", time.Now().UTC())
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 20, OpenedAt: time.Now().Add(-time.Hour), Cause: fixqueue.Cause{Check: "build"}})

	hub.dispatchFixes([]*ContributorConnection{producer}, false)
	if len(*got) != 0 {
		t.Fatalf("a producer relay waiting on its cadence was pushed a fix: %d dispatches", len(*got))
	}

	backdateTurn(t, s, "quality", 31*time.Minute)
	hub.dispatchFixes([]*ContributorConnection{producer}, false)
	if len(*got) != 1 {
		t.Fatalf("after the interval the fix must be dispatched, got %d", len(*got))
	}
}

func TestStatusCarriesTheCadenceOfEveryClankerRole(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	now := time.Now().UTC()

	if got := s.clankerRoleCadences(nil, now); got != nil {
		t.Fatalf("no rows, no turns: %+v, want nothing", got)
	}

	// quality ran a turn (a scheduled one, so it has no row of its own);
	// strategist only asked; telemetry asked too long ago to list.
	turn := producerAllowed(t, s, "role=quality", "alice")
	s.roleTurns().noteAsk("strategist", "alice", refusalGovernorPaused, now.Add(-time.Minute))
	s.roleTurns().noteAsk("telemetry", "alice", "", now.Add(-roleCadenceAskFresh-time.Minute))

	rows := []FrontendClankerAgent{
		{Login: "alice", Role: "Scanner", Transport: "relay"},
		{Login: "alice", Role: "quality", Transport: "external"},
		{Login: "alice", Role: "", Transport: "relay"},
	}
	list := s.clankerRoleCadences(rows, now)
	byRole := map[string]roleCadenceInfo{}
	order := []string{}
	for _, info := range list {
		byRole[info.Role] = info
		order = append(order, info.Role)
	}
	if strings.Join(order, ",") != "quality,scanner,strategist" {
		t.Fatalf("roles listed = %v, want quality, scanner, strategist in order", order)
	}
	q := byRole["quality"]
	if q.Mode != "busy" || q.Cadence != "30m" || !q.Enforced || q.Due || q.Refusal != refusalGovernorCadence ||
		q.NextAllowedAt == "" || q.LastTurn == nil || q.LastTurn.TurnID != turn.TurnID || q.LastAskedAt == "" {
		t.Fatalf("quality entry = %+v, want its 30m cadence, its last turn and when the next is due", q)
	}
	if sc := byRole["scanner"]; sc.Enforced || !sc.Due || sc.Cadence != "15m" || sc.QueueEffect != config.QueueEffectResolves || !strings.Contains(sc.Reason, "clanker_cadence_classes") {
		t.Fatalf("scanner entry = %+v, want 15m shown and not enforced", sc)
	}

	s.stampClankerRoleCadence(rows, now)
	if r := rows[1]; r.CadenceMode != "busy" || r.Cadence != "30m" || !r.CadenceEnforced || r.CadenceWait != refusalGovernorCadence ||
		r.NextAllowedAt != q.NextAllowedAt || r.LastTurnAt != q.LastTurn.StartedAt || r.CadenceSource != config.RoleCadenceSourceMode {
		t.Fatalf("quality row = %+v, want the cadence fields of its role", r)
	}
	if r := rows[0]; r.Cadence != "15m" || r.CadenceEnforced || r.CadenceWait != "" || r.NextAllowedAt != "" {
		t.Fatalf("scanner row = %+v, want 15m and no wait", r)
	}
	if r := rows[2]; r.CadenceMode != "" || r.Cadence != "" {
		t.Fatalf("a row with no role was stamped: %+v", r)
	}
	var nilServer *Server
	nilServer.stampClankerRoleCadence(rows, now)
	if nilServer.clankerRoleCadences(rows, now) != nil || nilServer.roleTurns() != nil {
		t.Fatal("a nil server produced cadence rows")
	}
}

func TestRoleCadenceDecisionPrecedence(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	last := func(ago time.Duration) roleTurnRecord {
		return roleTurnRecord{Role: "quality", TurnID: "quality-1", StartedAt: now.Add(-ago), LastAskedAt: now.Add(-time.Minute)}
	}
	base := func() *config.Config {
		return &config.Config{
			Agents: map[string]config.AgentConfig{"quality": {Role: "quality", Enabled: true}},
			Governor: config.GovernorConfig{Modes: map[string]config.ModeConfig{
				"idle": {Cadences: map[string]config.Cadence{"quality": "1h"}},
			}},
		}
	}

	// No config, no role: due and unset, never a refusal.
	if got := roleCadenceDecision(nil, "quality", "busy", roleTurnRecord{}, now); !got.Due || got.Enforced || got.Source != config.RoleCadenceSourceUnset {
		t.Fatalf("nil config = %+v", got)
	}
	if got := roleCadenceDecision(base(), "", "busy", roleTurnRecord{}, now); !got.Due || got.Role != "" {
		t.Fatalf("empty role = %+v", got)
	}

	// A first turn is due at once; an empty mode reads idle.
	first := roleCadenceDecision(base(), "quality", "", roleTurnRecord{}, now)
	if !first.Due || first.Mode != config.IdleModeKey || first.Cadence != "1h" || first.LastTurn != nil || first.LastAskedAt != "" {
		t.Fatalf("first turn = %+v", first)
	}

	// Exactly at the interval it is due; one second before it is not.
	if got := roleCadenceDecision(base(), "quality", "idle", last(time.Hour), now); !got.Due {
		t.Fatalf("at the interval = %+v, want due", got)
	}
	early := roleCadenceDecision(base(), "quality", "idle", last(time.Hour-time.Second), now)
	if early.Due || early.Refusal != refusalGovernorCadence || early.NextAllowedAt != now.Add(time.Second).Format(time.RFC3339) || early.LastAskedAt == "" {
		t.Fatalf("one second early = %+v", early)
	}

	// No cadence in any mode: the governor does not pace the role.
	unset := base()
	unset.Governor.Modes = nil
	if got := roleCadenceDecision(unset, "quality", "busy", last(time.Second), now); !got.Due || !got.Enforced || got.Source != config.RoleCadenceSourceUnset || got.Cadence != "" || got.Reason == "" {
		t.Fatalf("unset cadence = %+v, want due with a reason", got)
	}

	// On demand: nothing to pace, even with a cadence written.
	onDemand := base()
	onDemand.Agents["quality"] = config.AgentConfig{Role: "quality", Enabled: true, OnDemand: true}
	if got := roleCadenceDecision(onDemand, "quality", "idle", last(time.Second), now); !got.Due || got.Source != roleCadenceSourceOnDemand {
		t.Fatalf("on demand = %+v, want due", got)
	}

	// "off" is a pause, like "pause".
	for _, value := range []config.Cadence{"off", "pause"} {
		off := base()
		off.Governor.Modes["idle"] = config.ModeConfig{Cadences: map[string]config.Cadence{"quality": value}}
		if got := roleCadenceDecision(off, "quality", "idle", roleTurnRecord{}, now); got.Due || got.Refusal != refusalGovernorPaused || got.Cadence != roleCadencePauseDisplay || got.NextAllowedAt != "" {
			t.Fatalf("cadence %q = %+v, want paused", value, got)
		}
	}

	// Continuous: always due.
	cont := base()
	cont.Governor.Modes["idle"] = config.ModeConfig{Cadences: map[string]config.Cadence{"quality": "continuous"}}
	if got := roleCadenceDecision(cont, "quality", "idle", last(time.Second), now); !got.Due || got.Cadence != "continuous" {
		t.Fatalf("continuous = %+v, want due", got)
	}

	// A value the governor cannot run gives the in-pod agent no kicks, and
	// the Clanker role no turns.
	bad := base()
	bad.Governor.Modes["idle"] = config.ModeConfig{Cadences: map[string]config.Cadence{"quality": "sometimes"}}
	if got := roleCadenceDecision(bad, "quality", "idle", roleTurnRecord{}, now); got.Due || got.Refusal != refusalGovernorCadenceInvalid {
		t.Fatalf("unparseable interval = %+v, want %q", got, refusalGovernorCadenceInvalid)
	}

	// A times cadence: due when a slot passed since the last turn, and the
	// next slot is named otherwise.
	var daily config.Cadence
	if err := json.Unmarshal([]byte(`{"times":["11:30"],"tz":"UTC"}`), &daily); err != nil {
		t.Fatal(err)
	}
	timed := base()
	timed.Governor.Modes["idle"] = config.ModeConfig{Cadences: map[string]config.Cadence{"quality": daily}}
	if got := roleCadenceDecision(timed, "quality", "idle", last(2*time.Hour), now); !got.Due || got.IntervalSeconds != 0 {
		t.Fatalf("times cadence with the 11:30 slot unserved = %+v, want due", got)
	}
	served := roleCadenceDecision(timed, "quality", "idle", last(10*time.Minute), now)
	wantNext := time.Date(2026, 12, 23, 11, 30, 0, 0, time.UTC).Format(time.RFC3339)
	if served.Due || served.Refusal != refusalGovernorCadence || served.NextAllowedAt != wantNext {
		t.Fatalf("times cadence already served = %+v, want refused until %s", served, wantNext)
	}
	var invalid config.Cadence = `tod:{"times":["25:99"],"tz":"UTC"}`
	timed.Governor.Modes["idle"] = config.ModeConfig{Cadences: map[string]config.Cadence{"quality": invalid}}
	if got := roleCadenceDecision(timed, "quality", "idle", roleTurnRecord{}, now); got.Due || got.Refusal != refusalGovernorCadenceInvalid {
		t.Fatalf("invalid times cadence = %+v, want %q", got, refusalGovernorCadenceInvalid)
	}

	// An unenforced role with a paused agent is shown as paused and not refused.
	drainer := base()
	drainer.Agents["dedupe"] = config.AgentConfig{Role: "dedupe", Enabled: true, Paused: true}
	if got := roleCadenceDecision(drainer, "dedupe", "idle", roleTurnRecord{}, now); !got.Due || got.Enforced || !got.Paused || got.Source != roleCadenceSourceAgentPaused {
		t.Fatalf("paused drainer = %+v, want shown paused, not enforced, due", got)
	}
	if got := roleCadenceDecision(base(), "nonesuch", "idle", roleTurnRecord{}, now); !got.Due || got.Enforced || !strings.Contains(got.Reason, "no queue-effect class") {
		t.Fatalf("unclassified role = %+v", got)
	}
}

func TestRoleCadenceSourceTextNamesTheConfigKey(t *testing.T) {
	for source, want := range map[string]string{
		config.RoleCadenceSourceMode:       "governor.modes.busy cadence",
		config.RoleCadenceSourcePolicy:     "governor.modes.busy.policies",
		config.RoleCadenceSourceIdle:       "governor.modes.idle cadence, the fallback",
		config.RoleCadenceSourceIdlePolicy: "governor.modes.idle.policies, the fallback",
		"other":                            "other",
	} {
		if got := roleCadenceSourceText(source, "busy"); got != want {
			t.Errorf("roleCadenceSourceText(%q) = %q, want %q", source, got, want)
		}
	}
}

func TestRoleCadenceModeReadsTheGovernor(t *testing.T) {
	s := cadenceServer(t, governor.ModeSurge)
	if got := s.roleCadenceMode(); got != "surge" {
		t.Fatalf("mode = %q, want surge", got)
	}
	s.deps.Governor = nil
	if got := s.roleCadenceMode(); got != config.IdleModeKey {
		t.Fatalf("mode with no governor = %q, want idle", got)
	}
}

func TestRoleTurnsLedgerPath(t *testing.T) {
	old := roleTurnsPath
	t.Cleanup(func() { roleTurnsPath = old })
	roleTurnsPath = "/tmp/override.json"
	if got := roleTurnsLedgerPath(); got != "/tmp/override.json" {
		t.Fatalf("override = %q", got)
	}
	roleTurnsPath = ""
	dir := t.TempDir()
	t.Setenv("HIVE_CONTRIBUTORS_DIR", dir)
	if got := roleTurnsLedgerPath(); got != filepath.Join(dir, roleTurnsFileName) {
		t.Fatalf("contributors dir = %q", got)
	}
	t.Setenv("HIVE_CONTRIBUTORS_DIR", filepath.Join(dir, "absent"))
	if got := roleTurnsLedgerPath(); got != "" {
		t.Fatalf("missing dir = %q, want in-memory", got)
	}
}

// The turn id is unique per turn even within one second.
func TestRoleTurnIDsAreDistinct(t *testing.T) {
	now := time.Now()
	seen := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := newRoleTurnID("quality", now)
			mu.Lock()
			seen[id] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(seen) != 50 {
		t.Fatalf("%d distinct ids of 50", len(seen))
	}
	for id := range seen {
		if !strings.HasPrefix(id, "quality-") {
			t.Fatalf("id %q does not name its role", id)
		}
	}
}
