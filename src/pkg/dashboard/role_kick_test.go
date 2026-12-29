package dashboard

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// The kick handler is what notes the kick, and only for a kick it started.
func TestDeliveredKickIsNotedAndARefusedOneIsNot(t *testing.T) {
	s, _ := apiServer(t)
	doPost(s, "/api/kick/scanner", map[string]string{"message": "hi"}) // no session: 400
	if rec, _ := s.roleTurns().get("scanner"); !rec.KickedAt.IsZero() {
		t.Fatalf("a refused kick was noted: %+v", rec)
	}
	src := readSourceFile(t, "api_agent_control.go")
	deliver := src[strings.Index(src, "deliverKick := func("):strings.Index(src, "operatorSupplied := ")]
	if !strings.Contains(deliver, "if started && err == nil {") || !strings.Contains(deliver, "s.noteClankerKick(name)") {
		t.Fatal("the kick handler does not note a delivered kick for the role's Clankers")
	}
}
