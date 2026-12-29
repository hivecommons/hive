package dashboard

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

// The kick credit (hivecommons/hive#28317): a dashboard kick of a role's hive
// agent must reach the ClankeR runs of the same role outside the pod. The
// credit the kick writes on the role's turn record makes the next turn due at
// once on every cadence surface; Drain mode and an operator's pause of the
// agent still win; one kick is worth one turn (a relay task hand-out does not
// spend it); an unclaimed kick lapses; a restart does not lose it.

// kickCreditServer is a cadence server whose runtime also holds the quality
// agent, so POST /api/kick/quality can deliver to it. The fake tmux makes the
// delivery succeed exactly as TestKickRunningAgentResponses arranges.
func kickCreditServer(t *testing.T, mode governor.Mode) *Server {
	t.Helper()
	s := cadenceServer(t, mode)
	cfg := s.deps.Config
	q := cfg.Agents["quality"]
	q.Backend, q.Model = "claude", "sonnet"
	cfg.Agents["quality"] = q
	installAgentControlFakeTmux(t)
	s.deps.AgentMgr = cruxtest.NewRuntime(cfg.Agents, s.deps.Logger, crux.ProjectContext{})
	if err := s.deps.AgentMgr.Start(context.Background(), "quality"); err != nil {
		t.Fatalf("start quality with fake tmux: %v", err)
	}
	return s
}

// backdateKickCredit moves the role's kick credit into the past, as if the
// clock had advanced by d.
func backdateKickCredit(t *testing.T, s *Server, role string, d time.Duration) {
	t.Helper()
	st := s.roleTurns()
	st.mu.Lock()
	defer st.mu.Unlock()
	rec, ok := st.records[role]
	if !ok || rec.KickCreditAt.IsZero() {
		t.Fatalf("no kick credit for %s to backdate", role)
	}
	rec.KickCreditAt = rec.KickCreditAt.Add(-d)
	st.records[role] = rec
	st.persistLocked()
}

func TestDashboardKickMakesTheRolesNextClankerTurnDue(t *testing.T) {
	s := kickCreditServer(t, governor.ModeBusy)

	// The cadence paces the role: one turn now, the next in 30 minutes.
	first := producerAllowed(t, s, "role=quality", "alice")
	if !first.Allowed || first.TurnID == "" {
		t.Fatalf("first ask = %+v, want allowed", first)
	}
	if got := producerAllowed(t, s, "role=quality", "alice"); got.Allowed || got.Refusal != refusalGovernorCadence {
		t.Fatalf("ask inside the interval = %+v, want refused %q", got, refusalGovernorCadence)
	}

	// The operator kicks the role's hive agent from the dashboard. The
	// in-pod session gets the prompt; the credit is what tells the ClankeR.
	rec := doPost(s, "/api/kick/quality", map[string]string{"prompt": "run your turn now"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("kick = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	body := decodeKickJSON(t, rec.Body.String())
	if status, _ := body["status"].(string); status != kickStatusQueued {
		t.Fatalf("kick status = %v, want %q", body, kickStatusQueued)
	}

	// The next ask is due at once, says the kick made it so, and the turn
	// it starts is a new one.
	kicked := producerAllowed(t, s, "role=quality", "alice")
	if !kicked.Allowed || kicked.TurnID == "" || kicked.TurnID == first.TurnID {
		t.Fatalf("ask after the kick = %+v, want allowed with a new turn id", kicked)
	}
	if kicked.Cadence == nil || !kicked.Cadence.KickDue || kicked.Cadence.Refusal != "" || kicked.NextAllowedAt != "" {
		t.Fatalf("kicked answer cadence = %+v, want due by the kick with no refusal", kicked.Cadence)
	}
	if !strings.Contains(kicked.Cadence.Reason, "dashboard kick") {
		t.Fatalf("kicked answer reason = %q, want it to name the dashboard kick", kicked.Cadence.Reason)
	}

	// One kick is worth one turn: the credit is spent, and the cadence holds
	// the role again until the interval the kicked turn restarted.
	after := producerAllowed(t, s, "role=quality", "alice")
	if after.Allowed || after.Refusal != refusalGovernorCadence {
		t.Fatalf("ask after the kicked turn = %+v, want refused %q again", after, refusalGovernorCadence)
	}
}

func TestKickCreditExpiresWhenNobodyTakesIt(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed {
		t.Fatalf("first ask = %+v, want allowed", got)
	}
	s.roleTurns().noteKick("quality", time.Now().UTC())

	// A peek reads the credit without spending it.
	live := producerAllowed(t, s, "role=quality&peek=true", "alice")
	if !live.Allowed || live.Cadence == nil || !live.Cadence.KickDue {
		t.Fatalf("peek with a live credit = %+v, want allowed by the kick", live)
	}

	// A kick nobody picked up cannot start a turn hours later: the credit
	// lapses after kickCreditTTL, and the cadence answer is the ordinary
	// refusal again.
	backdateKickCredit(t, s, "quality", kickCreditTTL)
	backdateKickCredit(t, s, "quality", time.Second)
	expired := producerAllowed(t, s, "role=quality", "alice")
	if expired.Allowed || expired.Refusal != refusalGovernorCadence {
		t.Fatalf("ask with an expired credit = %+v, want refused %q", expired, refusalGovernorCadence)
	}
	if expired.Cadence.KickDue {
		t.Fatalf("expired credit still marked kick_due: %+v", expired.Cadence)
	}
}

func TestDrainAndOperatorPauseWinOverAKickCredit(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	cfg := s.deps.Config
	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed {
		t.Fatalf("first ask = %+v, want allowed", got)
	}
	s.roleTurns().noteKick("quality", time.Now().UTC())

	// Drain mode is decided before the cadence and wins over the kick.
	setDrain(cfg, drainDeadline(time.Hour))
	drained := producerAllowed(t, s, "role=quality", "alice")
	if drained.Allowed || drained.Refusal != taskUnavailableProducerDrain || drained.TurnID != "" {
		t.Fatalf("during drain with a credit = %+v, want refused %q", drained, taskUnavailableProducerDrain)
	}
	cfg.Governor.ProducerHold = config.ProducerHoldConfig{}

	// An operator's pause of the hive agent pauses the ClankeR runs of the
	// role too; the kick does not override the operator's own pause.
	agent := cfg.Agents["quality"]
	agent.Paused = true
	cfg.Agents["quality"] = agent
	paused := producerAllowed(t, s, "role=quality", "alice")
	if paused.Allowed || paused.Refusal != refusalGovernorPaused || paused.Cadence.Source != roleCadenceSourceAgentPaused {
		t.Fatalf("operator pause with a credit = %+v, want refused %q from the agent pause", paused, refusalGovernorPaused)
	}
	if paused.Cadence.KickDue {
		t.Fatalf("an operator pause must not read as kick-made-due: %+v", paused.Cadence)
	}
}

func TestKickCreditWaivesTheModesPauseOfTheRole(t *testing.T) {
	// Surge pauses the produces class by policy: the ordinary answer is
	// governor_paused. A dashboard kick waives the MODE's pause for one turn
	// — the operator asked for the role to run now, exactly as the kick
	// reaches the in-pod agent whatever its cadence says.
	s := cadenceServer(t, governor.ModeSurge)
	if got := producerAllowed(t, s, "role=quality", "alice"); got.Allowed || got.Refusal != refusalGovernorPaused {
		t.Fatalf("surge ask = %+v, want refused %q by the mode policy", got, refusalGovernorPaused)
	}
	s.roleTurns().noteKick("quality", time.Now().UTC())
	kicked := producerAllowed(t, s, "role=quality", "alice")
	if !kicked.Allowed || kicked.TurnID == "" || !kicked.Cadence.KickDue {
		t.Fatalf("surge ask with a credit = %+v, want allowed by the kick", kicked)
	}
	// The turn the kick made due spends it: the policy pause holds again.
	if after := producerAllowed(t, s, "role=quality", "alice"); after.Allowed || after.Refusal != refusalGovernorPaused {
		t.Fatalf("surge ask after the kicked turn = %+v, want refused %q again", after, refusalGovernorPaused)
	}
}

func TestKickCreditSurvivesAHiveRestart(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), roleTurnsFileName)
	old := roleTurnsPath
	roleTurnsPath = ledger
	t.Cleanup(func() { roleTurnsPath = old })

	s := cadenceServer(t, governor.ModeBusy)
	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed {
		t.Fatalf("first ask = %+v, want allowed", got)
	}
	s.roleTurns().noteKick("quality", time.Now().UTC())

	// Restart: a new server reads the same ledger, and the kick is still
	// worth its turn.
	restarted := cadenceServer(t, governor.ModeBusy)
	after := producerAllowed(t, restarted, "role=quality", "alice")
	if !after.Allowed || after.TurnID == "" || after.Cadence == nil || !after.Cadence.KickDue {
		t.Fatalf("ask after restart = %+v, want allowed by the surviving kick credit", after)
	}
}

func TestKickCreditIsSpentByEveryTurnButARelayTaskHandOut(t *testing.T) {
	st := newRoleTurnStore("")
	now := time.Now().UTC()

	// A relay fix task handed to the role does not use the kick up: the turn
	// restarts the cadence clock, but the credit stays for the cadence entry
	// points (the scheduled run, a lane worker).
	st.noteKick("quality", now)
	relay := st.start("quality", roleTurnTransportRelay, "alice", now.Add(time.Minute))
	if relay.KickCreditAt.IsZero() || !relay.KickCreditAt.Equal(now) {
		t.Fatalf("a relay turn spent the kick credit: %+v", relay)
	}
	if rec, _ := st.get("quality"); !rec.kickCreditLive(now.Add(time.Minute)) {
		t.Fatalf("the credit did not survive the relay turn: %+v", rec)
	}

	// Confirming that relay turn in place keeps the credit too.
	confirmed := st.reportStarted("quality", relay.TurnID, roleTurnTransportRelay, "alice", now.Add(2*time.Minute))
	if confirmed.KickCreditAt.IsZero() {
		t.Fatalf("confirming the relay turn spent the kick credit: %+v", confirmed)
	}

	// A cadence-lane turn spends it: one kick, one turn.
	lane := st.start("quality", roleTurnTransportLane, "alice", now.Add(3*time.Minute))
	if !lane.KickCreditAt.IsZero() {
		t.Fatalf("a lane turn kept the kick credit: %+v", lane)
	}

	// So does a one-shot turn, and a worker-reported turn the hive did not
	// record.
	st.noteKick("quality", now.Add(4*time.Minute))
	if got := st.start("quality", roleTurnTransportOneShot, "alice", now.Add(5*time.Minute)); !got.KickCreditAt.IsZero() {
		t.Fatalf("a one-shot turn kept the kick credit: %+v", got)
	}
	st.noteKick("quality", now.Add(6*time.Minute))
	if got := st.reportStarted("quality", "quality-unrecorded", roleTurnTransportOneShot, "alice", now.Add(7*time.Minute)); !got.KickCreditAt.IsZero() {
		t.Fatalf("an unrecorded worker turn kept the kick credit: %+v", got)
	}

	// A second kick while one is live refreshes it: still one turn, not two.
	st.noteKick("quality", now.Add(8*time.Minute))
	st.noteKick("quality", now.Add(9*time.Minute))
	rec, _ := st.get("quality")
	if !rec.KickCreditAt.Equal(now.Add(9 * time.Minute)) {
		t.Fatalf("a second kick must refresh the credit, not stack a second one: %+v", rec)
	}
}

func TestCadenceLaneTakesAKickedTurnOnItsNextPoll(t *testing.T) {
	s := cadenceLaneServer(t)
	// dedupe resolves to the cadence lane and no cadence is named for it on
	// this server, so the lane's own minimum is what paces it.
	cfg := s.deps.Config
	cfg.Agents["dedupe"] = config.AgentConfig{Role: "dedupe", Enabled: true}
	cfg.Hub.ClankerAgentRoles = append(cfg.Hub.ClankerAgentRoles, "dedupe")
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants,
		config.ClankerAgentGrant{Login: "alice", Role: "dedupe"})

	// A paced role on the cadence lane: a strategist turn 10 minutes ago
	// holds the lane (2h cadence), and a kick makes the turn item due again.
	startCadenceTurn(t, s, 10*time.Minute)
	if due, cadence := s.cadenceLaneDecision("strategist", time.Now().UTC()); due || cadence.Refusal != refusalGovernorCadence {
		t.Fatalf("lane decision before the kick = due %v refusal %q, want held by the cadence", due, cadence.Refusal)
	}
	s.roleTurns().noteKick("strategist", time.Now().UTC())
	due, cadence := s.cadenceLaneDecision("strategist", time.Now().UTC())
	if !due || cadence.Refusal != "" || !cadence.KickDue {
		t.Fatalf("lane decision after the kick = due %v cadence %+v, want due by the kick", due, cadence)
	}
	if got := s.cadenceLaneOfferable("strategist", time.Now().UTC()); got != 1 {
		t.Fatalf("cadenceLaneOfferable after the kick = %d, want 1", got)
	}

	// The lane's own minimum: a dedupe turn 10 minutes ago holds it, and the
	// kick waives that floor too, so a lane worker takes the turn on its
	// next poll.
	dedupe := s.roleTurns().start("dedupe", roleTurnTransportOneShot, "alice", time.Now().UTC().Add(-10*time.Minute))
	if dedupe.TurnID == "" {
		t.Fatal("recorded no turn for dedupe")
	}
	if due, cadence := s.cadenceLaneDecision("dedupe", time.Now().UTC()); due || cadence.Refusal != refusalCadenceLaneMinInterval {
		t.Fatalf("dedupe lane decision before the kick = due %v refusal %q, want held by the lane minimum", due, cadence.Refusal)
	}
	s.roleTurns().noteKick("dedupe", time.Now().UTC())
	due, cadence = s.cadenceLaneDecision("dedupe", time.Now().UTC())
	if !due || cadence.Refusal != "" || !cadence.KickDue {
		t.Fatalf("dedupe lane decision after the kick = due %v cadence %+v, want due by the kick", due, cadence)
	}

	// The turn a lane claim starts spends the credit: the lane minimum holds
	// the role again once the claim is released.
	claim := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "dedupe", "repo": clankerCadenceTurnRepo, "number": clankerCadenceTurnNumber, "instance": "w1"})
	if claim.Code != http.StatusOK {
		t.Fatalf("claim the kicked turn = %d %s, want 200", claim.Code, claim.Body.String())
	}
	if rec, _ := s.roleTurns().get("dedupe"); rec.Transport != roleTurnTransportLane || !rec.KickCreditAt.IsZero() {
		t.Fatalf("the lane claim must start the turn and spend the credit: %+v", rec)
	}
}

func TestAKickRefusedByTheManagerBuysNoCredit(t *testing.T) {
	s := kickCreditServer(t, governor.ModeBusy)
	if got := producerAllowed(t, s, "role=quality", "alice"); !got.Allowed {
		t.Fatalf("first ask = %+v, want allowed", got)
	}

	// A kick of an agent the runtime does not hold is refused with 400, and
	// the refusal must not make the role's next turn due.
	rec := doPost(s, "/api/kick/nonesuch", map[string]string{"prompt": "run"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("kick of an unknown agent = %d, want 400", rec.Code)
	}
	if _, ok := s.roleTurns().get("nonesuch"); ok {
		t.Fatal("a refused kick left a turn record")
	}
	after := producerAllowed(t, s, "role=quality", "alice")
	if after.Allowed || after.Refusal != refusalGovernorCadence {
		t.Fatalf("ask after a refused kick = %+v, want refused %q", after, refusalGovernorCadence)
	}
}
