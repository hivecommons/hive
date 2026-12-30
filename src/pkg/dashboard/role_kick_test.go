package dashboard

import (
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/governor"
)

// A manual kick makes the role's next Clanker turn due (hivecommons/hive#28317).
// The invariant: one kick is one turn, Drain mode and an operator's pause win,
// and an ordinary relay task does not use the kick up.

func TestKickMakesTheNextClankerTurnDueOnce(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	if first := producerAllowed(t, s, "role=quality", "alice"); !first.Allowed {
		t.Fatalf("first ask = %+v", first)
	}
	if held := producerAllowed(t, s, "role=quality", "alice"); held.Allowed {
		t.Fatalf("second ask inside the interval = %+v, want held", held)
	}
	s.noteClankerKick("quality")
	kicked := producerAllowed(t, s, "role=quality", "alice")
	if !kicked.Allowed || kicked.TurnID == "" || kicked.Cadence.KickedAt == "" {
		t.Fatalf("ask after a kick = %+v, want a turn that names the kick", kicked)
	}
	if again := producerAllowed(t, s, "role=quality", "alice"); again.Allowed || again.Refusal != refusalGovernorCadence {
		t.Fatalf("ask after the kicked turn = %+v, want the cadence to hold again", again)
	}
}

func TestKickRunsARoleTheModePausesButNotAPausedAgent(t *testing.T) {
	s := cadenceServer(t, governor.ModeSurge)
	if held := producerAllowed(t, s, "role=quality", "alice"); held.Refusal != refusalGovernorPaused {
		t.Fatalf("surge = %+v, want paused by the mode", held)
	}
	s.noteClankerKick("quality")
	if got := producerAllowed(t, s, "role=quality&peek=true", "alice"); !got.Allowed {
		t.Fatalf("kick in a mode that pauses the role = %+v, want due", got)
	}
	agent := s.deps.Config.Agents["quality"]
	agent.Paused = true
	s.deps.Config.Agents["quality"] = agent
	if got := producerAllowed(t, s, "role=quality", "alice"); got.Allowed || got.Refusal != refusalGovernorPaused {
		t.Fatalf("kick of an agent an operator paused = %+v, want held", got)
	}
}

func TestRelayTaskDoesNotUseUpAKick(t *testing.T) {
	hub, s := cadenceRelayHub(t, governor.ModeBusy)
	hub.noteRoleTurnHandedOut(drainRelay("quality"), &WSMessage{Type: "task_assign"})
	if hub.roleCadenceGate(drainRelay("quality")) == nil {
		t.Fatal("the relay is not held inside the interval")
	}
	s.noteClankerKick("quality")
	if hub.roleCadenceGate(drainRelay("quality")) != nil {
		t.Fatal("a kick did not open the relay's gate")
	}
	hub.noteRoleTurnHandedOut(drainRelay("quality"), &WSMessage{Type: "task_assign"})
	if hub.roleCadenceGate(drainRelay("quality")) == nil {
		t.Fatal("one kick opened the relay's gate twice")
	}
	if got := s.roleCadenceFor("quality", time.Now().UTC()); !got.Due || got.KickedAt == "" {
		t.Fatalf("the relay's task used up the kick: %+v", got)
	}
}

func TestKickExpiresAndSurvivesARestart(t *testing.T) {
	ledger := filepath.Join(t.TempDir(), roleTurnsFileName)
	st := newRoleTurnStore(ledger)
	now := time.Now().UTC()
	st.noteKick("quality", now)
	rec, _ := newRoleTurnStore(ledger).get("quality")
	if !roleKickPending(rec, now.Add(roleKickPendingFor-time.Second)) {
		t.Fatalf("the kick was lost in a restart: %+v", rec)
	}
	if roleKickPending(rec, now.Add(roleKickPendingFor)) {
		t.Fatal("a kick nobody picked up never expires")
	}
	var none *roleTurnStore
	none.noteKick("quality", now)
	st.noteKick("", now)
	if got := st.list(); len(got) != 1 {
		t.Fatalf("records = %+v, want only quality", got)
	}
}

func TestKickEndsTheLaneMinimumForAnUnpacedRole(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	s.deps.Config.Governor.ClankerCadenceClasses = &[]string{}
	now := time.Now().UTC()
	s.noteCadenceTurnStarted("quality", "alice", now)
	if due, _ := s.cadenceLaneDecision("quality", now); due {
		t.Fatal("the lane minimum does not hold the role")
	}
	s.noteClankerKick("quality")
	if due, _ := s.cadenceLaneDecision("quality", now); !due {
		t.Fatal("a kick did not end the lane minimum")
	}
}

// The kick handler is what notes the kick, and only for a kick the manager
// accepted for delivery. The recorder runtime stands in for the agent
// manager, so the note is read from the ledger the handler leaves behind,
// not from the handler's own source.
func TestDeliveredKickIsNotedAndARefusedOneIsNot(t *testing.T) {
	s := cadenceServer(t, governor.ModeBusy)
	rec := &cruxtest.Recorder{
		Procs:       map[string]*crux.Process{"quality": {Name: "quality"}},
		KickStarted: true,
	}
	s.deps.AgentMgr = rec

	rec.KickErr = errors.New("agent quality has no tmux session")
	if code := doPost(s, "/api/kick/quality", map[string]string{"message": "hi"}).Code; code != http.StatusBadRequest {
		t.Fatalf("a refused kick answered %d, want 400", code)
	}
	if got, _ := s.roleTurns().get("quality"); !got.KickedAt.IsZero() {
		t.Fatalf("a refused kick was noted: %+v", got)
	}

	rec.KickErr = nil
	if code := doPost(s, "/api/kick/quality", map[string]string{"message": "hi"}).Code; code != http.StatusAccepted {
		t.Fatalf("a kick the manager accepted answered %d, want 202", code)
	}
	got, _ := s.roleTurns().get("quality")
	if got.KickedAt.IsZero() {
		t.Fatal("a kick the manager accepted for delivery was not noted")
	}
	if !roleKickPending(got, time.Now().UTC()) {
		t.Fatalf("the noted kick is not pending: %+v", got)
	}
}

// A turn that was already beginning when the kick arrived does not answer
// it: producer-allowed records the turn with the ask's own clock, which the
// operator's click can land between. Such a turn must leave the kick pending.
func TestATurnThatBeganBeforeAKickDoesNotUseItUp(t *testing.T) {
	st := newRoleTurnStore(filepath.Join(t.TempDir(), roleTurnsFileName))
	kicked := time.Now().UTC()
	st.noteKick("quality", kicked)

	rec := st.start("quality", roleTurnTransportOneShot, "alice", kicked.Add(-time.Second))
	if rec.KickedAt.IsZero() {
		t.Fatal("a turn that began before the kick used it up")
	}
	if got, _ := st.get("quality"); !roleKickPending(got, time.Now().UTC()) {
		t.Fatalf("the kick did not survive the earlier turn: %+v", got)
	}

	rec = st.reportStarted("quality", "unrecorded-turn", roleTurnTransportOneShot, "alice", kicked.Add(-time.Second))
	if rec.KickedAt.IsZero() {
		t.Fatal("a reported turn that began before the kick used it up")
	}

	// A turn that starts after the kick answers it, as before.
	rec = st.start("quality", roleTurnTransportOneShot, "alice", kicked.Add(time.Second))
	if !rec.KickedAt.IsZero() {
		t.Fatalf("the turn after the kick left it pending: %+v", rec)
	}
}
