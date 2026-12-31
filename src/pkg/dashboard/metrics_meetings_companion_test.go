package dashboard

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// The companion smart-turn hint counters (#29257) are exposed per bounded
// channel label and outcome class, with a channel outside the route's enum
// counted under "unknown"; an untouched counter set writes no series at all.
func TestWriteCompanionTurnMetricsExposition(t *testing.T) {
	c := newCompanionTurnCounters()
	c.record("call", companionTurnAccepted)
	c.record("call", companionTurnAccepted)
	c.record("mic", companionTurnRefused)
	c.record("speaker", companionTurnInvalid)

	var b strings.Builder
	writeHeader := func(name, help, typ string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	writeCompanionTurnMetrics(&b, "test-hive", writeHeader, c.snapshot())
	for _, want := range []string{
		"# TYPE hive_meetings_companion_turn_hints_total counter",
		`hive_meetings_companion_turn_hints_total{hive_id="test-hive",channel="call",outcome="accepted"} 2`,
		`hive_meetings_companion_turn_hints_total{hive_id="test-hive",channel="mic",outcome="refused"} 1`,
		`hive_meetings_companion_turn_hints_total{hive_id="test-hive",channel="unknown",outcome="invalid"} 1`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("metrics missing %q\n---\n%s", want, b.String())
		}
	}
}

func TestWriteCompanionTurnMetricsEmptyUntilCounted(t *testing.T) {
	var b strings.Builder
	writeHeader := func(name, help, typ string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
	}
	writeCompanionTurnMetrics(&b, "test-hive", writeHeader, newCompanionTurnCounters().snapshot())
	if b.Len() != 0 {
		t.Fatalf("expected no series before a counter moved, got:\n%s", b.String())
	}
	writeCompanionTurnMetrics(&b, "test-hive", writeHeader, nil)
	if b.Len() != 0 {
		t.Fatalf("expected no series for no samples, got:\n%s", b.String())
	}
}

// The turn-hint route counts every answer per channel and outcome class,
// so a default hive (whose info log level drops the per-hint Debug record)
// still records on /metrics whether hints arrive (#29257).
func TestCompanionTurnHintCounters(t *testing.T) {
	s, _ := apiServer(t)
	f := &fakeCompanionService{}
	s.SetMeetingsService(f)
	c := newCompanionTurnCounters()
	testCompanionTurnCounters.Store(c)
	t.Cleanup(func() { testCompanionTurnCounters.Store(nil) })

	// Two accepted hints.
	for _, q := range []string{"channel=call&seq=4&probability=0.83", "channel=mic&seq=5&probability=0.9"} {
		if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/turn?"+q, "", "read-write", false); rec.Code != http.StatusNoContent {
			t.Fatalf("turn %q = %d %s", q, rec.Code, rec.Body.String())
		}
	}
	// Invalid hints: a bad probability keeps its channel, a bad channel
	// counts under "unknown".
	for _, q := range []string{"channel=mic&seq=0&probability=9", "channel=speaker&seq=0&probability=0.5"} {
		if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/turn?"+q, "", "read-write", false); rec.Code != http.StatusBadRequest {
			t.Fatalf("turn %q = %d, want 400", q, rec.Code)
		}
	}
	// A refused hint: the meetings service rejects the meeting.
	f.cerr = ErrMeetingNotFound
	if rec := companionRequest(s, http.MethodPost, "/api/companion/meetings/mtg-c1/turn?channel=mic&seq=1&probability=0.5", "", "read-write", false); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown meeting = %d, want 404", rec.Code)
	}

	want := []companionTurnSample{
		{Channel: "call", Outcome: "accepted", Count: 1},
		{Channel: "mic", Outcome: "accepted", Count: 1},
		{Channel: "mic", Outcome: "invalid", Count: 1},
		{Channel: "mic", Outcome: "refused", Count: 1},
		{Channel: "unknown", Outcome: "invalid", Count: 1},
	}
	if got := c.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("counters = %+v, want %+v", got, want)
	}
}
