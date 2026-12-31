package dashboard

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

// producer_max_issues, under governor, on the producer-allowed answer
// (hivecommons/hive#28748): the answer every scheduled producer turn asks
// first carries the hive's per-turn issue cap for the role, resolved with its
// per-role override. Unset means the field is absent, which is also what a
// hive older than the field answers, so an old worker keeps its own
// HIVE_PRODUCER_MAX_ISSUES as the only cap.

func TestProducerAllowedCarriesHiveIssueCap(t *testing.T) {
	s := drainRoleWorkServer(t)

	// Unset: today's behaviour. The field is absent from the wire (the
	// entry point reads a missing field as "no number"), not a zero.
	got := producerAllowed(t, s, "role=quality", "alice")
	if !got.Allowed {
		t.Fatalf("control answer = %+v, want allowed", got)
	}
	rec := producerAllowedRaw(t, s, "role=quality", "alice")
	if strings.Contains(rec, "producer_max_issues") {
		t.Fatalf("unset cap must not appear on the wire: %s", rec)
	}

	// Global number: every role's answer carries it.
	three := 3
	s.deps.Config.Governor.ProducerMaxIssues = &three
	got = producerAllowed(t, s, "role=quality", "alice")
	if got.ProducerMaxIssues != 3 {
		t.Fatalf("global cap = %d, want 3", got.ProducerMaxIssues)
	}
	got = producerAllowed(t, s, "role=dedupe", "alice")
	if got.ProducerMaxIssues != 3 {
		t.Fatalf("a resolves role reads the same global cap = %d, want 3 (the answer states it for whichever role asks; the worker's entry point applies it to the turns it runs)", got.ProducerMaxIssues)
	}

	// Per-role override beats the global number for that role only.
	s.deps.Config.Governor.ProducerMaxIssuesByRole = map[string]int{"quality": 1}
	got = producerAllowed(t, s, "role=quality", "alice")
	if got.ProducerMaxIssues != 1 {
		t.Fatalf("per-role cap = %d, want 1", got.ProducerMaxIssues)
	}
	got = producerAllowed(t, s, "role=dedupe", "alice")
	if got.ProducerMaxIssues != 3 {
		t.Fatalf("role without an entry = %d, want the global 3", got.ProducerMaxIssues)
	}

	// A refused answer carries it too: the worker asks every tick, so it
	// must not have to run a turn to learn the cap.
	setDrain(s.deps.Config, drainDeadline(2*time.Hour))
	got = producerAllowed(t, s, "role=quality", "alice")
	if got.Allowed || got.Refusal != taskUnavailableProducerDrain {
		t.Fatalf("drained answer = %+v, want the drain refusal", got)
	}
	if got.ProducerMaxIssues != 1 {
		t.Fatalf("drained answer cap = %d, want 1: a worker that asks every tick reads the cap from any answer", got.ProducerMaxIssues)
	}

	// A peek answer carries it as well, without recording a turn.
	got = producerAllowed(t, s, "role=quality&peek=true", "alice")
	if got.ProducerMaxIssues != 1 || got.TurnID != "" || !got.Peek {
		t.Fatalf("peek answer = %+v, want the cap, no turn id and peek set", got)
	}
}

// producerAllowedRaw returns the undecoded answer body, so a test can assert
// what is absent from the wire.
func producerAllowedRaw(t *testing.T, s *Server, query, user string) string {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/producer-allowed?"+query, user)
	if rec.Code != http.StatusOK {
		t.Fatalf("producer-allowed %s: status %d", query, rec.Code)
	}
	return rec.Body.String()
}

// The /api/status governor block publishes the same cap for the worker
// autoscaler (hivecommons/hive#28748): while the hive states a number the
// autoscaler leaves HIVE_PRODUCER_MAX_ISSUES alone, so it reads the number
// from the status it already fetches each round.
func TestStatusGovernorBlockPublishesProducerMaxIssues(t *testing.T) {
	cfg := &config.Config{Governor: config.GovernorConfig{}}
	state := governor.State{Mode: "IDLE"}

	fg := buildGovernor(state, cfg)
	if fg.ProducerMaxIssues != 0 || fg.ProducerMaxIssuesByRole != nil {
		t.Fatalf("unset cap = %+v, want zero values an older autoscaler reads as no number", fg)
	}

	three := 3
	cfg.Governor.ProducerMaxIssues = &three
	cfg.Governor.ProducerMaxIssuesByRole = map[string]int{"scanner": 1}
	fg = buildGovernor(state, cfg)
	if fg.ProducerMaxIssues != 3 || len(fg.ProducerMaxIssuesByRole) != 1 || fg.ProducerMaxIssuesByRole["scanner"] != 1 {
		t.Fatalf("status governor block = %+v, want the global 3 and scanner 1", fg)
	}
}
