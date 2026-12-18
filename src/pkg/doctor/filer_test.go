package doctor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeSink struct {
	found     map[string]ExistingIssue
	created   []Payload
	commented []Payload
	next      int
	searchErr error
}

func newFakeSink() *fakeSink {
	return &fakeSink{found: map[string]ExistingIssue{}, next: 100}
}

func (f *fakeSink) FindOpen(_ context.Context, signalKey string) (*ExistingIssue, error) {
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	if issue, ok := f.found[signalKey]; ok {
		copy := issue
		return &copy, nil
	}
	return nil, nil
}

func (f *fakeSink) Create(_ context.Context, payload Payload) (ExistingIssue, error) {
	f.created = append(f.created, payload)
	issue := ExistingIssue{Number: f.next, URL: fmt.Sprintf("https://example.invalid/issues/%d", f.next)}
	f.next++
	f.found[payload.SignalKey()] = issue
	return issue, nil
}

func (f *fakeSink) Comment(_ context.Context, issue ExistingIssue, payload Payload) error {
	f.commented = append(f.commented, payload)
	return nil
}

func validPayload(signal string) Payload {
	return Payload{
		HiveID:      "hive-123",
		HiveSlug:    "hive-123",
		HiveName:    "Night Shift",
		SpokeURL:    "https://night.example.test",
		ProjectOrg:  "example-org",
		ACMMLevel:   5,
		Version:     "v6.271.0",
		Commit:      "abc1234",
		ClusterID:   "cluster-a",
		Signal:      signal,
		Summary:     "the queue is not draining",
		Checked:     []string{"status: 4 agents stalled", "queue-depth: 0 offered, 12 in flight"},
		Repro:       "GET /api/contribute/status shows in_flight=12 and offered=0 for 40m",
		Contributor: "joerunde",
		CapturedAt:  time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC),
	}
}

func TestRoleDeclaredActionsAndRefusals(t *testing.T) {
	for _, action := range DeclaredActions {
		if !Allowed(action) {
			t.Errorf("declared action %q must be allowed", action)
		}
	}
	for _, action := range []Action{ActionMerge, ActionPushOtherBranch, ActionChangeConfig, ActionRestart, ActionUpgrade} {
		if Allowed(action) {
			t.Errorf("refused action %q must not be allowed", action)
		}
		if reason, refused := Refusal(action); !refused || strings.TrimSpace(reason) == "" {
			t.Errorf("refused action %q must carry a reason", action)
		}
	}
	if Allowed("teleport") {
		t.Error("an invented action must not be allowed")
	}
}

func TestPayloadRequiresIdentityVersionAndSignal(t *testing.T) {
	cases := map[string]Payload{
		"hive id": func() Payload { p := validPayload("status"); p.HiveID = ""; return p }(),
		"version": func() Payload { p := validPayload("status"); p.Version = ""; return p }(),
		"commit":  func() Payload { p := validPayload("status"); p.Commit = ""; return p }(),
		"signal":  func() Payload { p := validPayload(""); return p }(),
		"summary": func() Payload { p := validPayload("status"); p.Summary = ""; return p }(),
		"checked": func() Payload { p := validPayload("status"); p.Checked = nil; return p }(),
		"repro":   func() Payload { p := validPayload("status"); p.Repro = ""; return p }(),
		"contributor": func() Payload {
			p := validPayload("status")
			p.Contributor = ""
			return p
		}(),
		"unknown signal": func() Payload { p := validPayload("made-up"); return p }(),
	}
	for name, payload := range cases {
		if err := payload.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want a refusal", name)
		}
	}
	if err := validPayload("relay-state").Validate(); err != nil {
		t.Fatalf("valid payload was rejected: %v", err)
	}
}

func TestFilerFilesOnceAndCapsPerRun(t *testing.T) {
	sink := newFakeSink()
	filer := NewFiler(sink)
	filer.BeginRun()
	signals := []string{"status", "relay-state", "queue-depth"}
	for i, signal := range signals {
		outcome, err := filer.File(context.Background(), validPayload(signal))
		if err != nil {
			t.Fatalf("%s: File() error: %v", signal, err)
		}
		if outcome.Kind != OutcomeFiled {
			t.Fatalf("%s: outcome = %q (%s), want filed", signal, outcome.Kind, outcome.Reason)
		}
		if len(sink.created) != i+1 {
			t.Fatalf("%s: created = %d, want %d", signal, len(sink.created), i+1)
		}
	}
	outcome, err := filer.File(context.Background(), validPayload("ci-state"))
	if err != nil {
		t.Fatalf("over-cap File() error: %v", err)
	}
	if outcome.Kind != OutcomeRefused {
		t.Fatalf("fourth filing outcome = %q, want refused", outcome.Kind)
	}
	if !strings.Contains(outcome.Reason, fmt.Sprintf("%d writes per run", MaxWritesPerRun)) {
		t.Errorf("refusal must name the per-run cap: %q", outcome.Reason)
	}
	if len(sink.created) != MaxWritesPerRun {
		t.Errorf("sink created %d issues, want %d", len(sink.created), MaxWritesPerRun)
	}
}

func TestFilerCommentsInsteadOfFilingDuplicateSignal(t *testing.T) {
	sink := newFakeSink()
	sink.found[validPayload("relay-state").SignalKey()] = ExistingIssue{Number: 42, URL: "https://example.invalid/issues/42"}
	filer := NewFiler(sink)
	filer.BeginRun()

	outcome, err := filer.File(context.Background(), validPayload("relay-state"))
	if err != nil {
		t.Fatalf("File() error: %v", err)
	}
	if outcome.Kind != OutcomeCommented {
		t.Fatalf("outcome = %q (%s), want commented", outcome.Kind, outcome.Reason)
	}
	if outcome.Issue.Number != 42 {
		t.Errorf("commented on #%d, want #42", outcome.Issue.Number)
	}
	if len(sink.created) != 0 {
		t.Errorf("duplicate signal must not create an issue, created %d", len(sink.created))
	}
	if len(sink.commented) != 1 {
		t.Fatalf("comments = %d, want 1", len(sink.commented))
	}
}

func TestFilerRefusesPastPerDayCapAcrossRuns(t *testing.T) {
	sink := newFakeSink()
	now := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	filer := NewFilerWithClock(sink, func() time.Time { return now })
	signals := SourceSignals()
	for i := 0; i < MaxWritesPerDay; i++ {
		filer.BeginRun()
		signal := signals[i%len(signals)]
		// Distinct signal keys across repetitions so the day cap, not the
		// duplicate rule, is what stops the next filing.
		payload := validPayload(signal)
		payload.ClusterID = fmt.Sprintf("cluster-%d", i)
		payload.HiveID = fmt.Sprintf("hive-%d", i)
		outcome, err := filer.File(context.Background(), payload)
		if err != nil {
			t.Fatalf("write %d: File() error: %v", i, err)
		}
		if outcome.Kind != OutcomeFiled {
			t.Fatalf("write %d: outcome = %q (%s), want filed", i, outcome.Kind, outcome.Reason)
		}
	}
	filer.BeginRun()
	outcome, err := filer.File(context.Background(), validPayload("health"))
	if err != nil {
		t.Fatalf("over-day-cap File() error: %v", err)
	}
	if outcome.Kind != OutcomeRefused {
		t.Fatalf("outcome = %q, want refused", outcome.Kind)
	}
	if !strings.Contains(outcome.Reason, fmt.Sprintf("%d writes per day", MaxWritesPerDay)) {
		t.Errorf("refusal must name the per-day cap: %q", outcome.Reason)
	}
	// A new UTC day restores the budget, and the per-run cap is fresh too.
	now = now.Add(24 * time.Hour)
	filer.BeginRun()
	outcome, err = filer.File(context.Background(), validPayload("health"))
	if err != nil {
		t.Fatalf("next-day File() error: %v", err)
	}
	if outcome.Kind != OutcomeFiled {
		t.Fatalf("next-day outcome = %q (%s), want filed", outcome.Kind, outcome.Reason)
	}
}

func TestFilerDoesNotFileWhenDuplicateSearchFails(t *testing.T) {
	sink := newFakeSink()
	sink.searchErr = errors.New("search unavailable")
	filer := NewFiler(sink)
	filer.BeginRun()
	outcome, err := filer.File(context.Background(), validPayload("status"))
	if err == nil {
		t.Fatal("File() error = nil, want the search error")
	}
	if outcome.Kind != OutcomeRefused {
		t.Fatalf("outcome = %q, want refused", outcome.Kind)
	}
	if len(sink.created) != 0 {
		t.Errorf("a failed duplicate search must not create an issue, created %d", len(sink.created))
	}
}

func TestFilerRejectsInvalidPayloadWithoutWriting(t *testing.T) {
	sink := newFakeSink()
	filer := NewFiler(sink)
	filer.BeginRun()
	payload := validPayload("status")
	payload.Version = ""
	outcome, err := filer.File(context.Background(), payload)
	if err == nil {
		t.Fatal("File() error = nil, want a validation error")
	}
	if outcome.Kind != OutcomeRefused {
		t.Fatalf("outcome = %q, want refused", outcome.Kind)
	}
	if len(sink.created) != 0 || len(sink.commented) != 0 {
		t.Error("an invalid payload must not reach the sink")
	}
	if filer.WritesThisRun() != 0 {
		t.Error("an invalid payload must not consume the run budget")
	}
}

type memoryLedger struct {
	day string
	n   int
}

func (m *memoryLedger) Current(day, hiveID string) (int, error) {
	if m.day == day {
		return m.n, nil
	}
	return 0, nil
}

func (m *memoryLedger) Reserve(day, hiveID string, max int) (int, error) {
	if m.day != day {
		m.day, m.n = day, 0
	}
	if m.n >= max {
		return m.n, ErrDailyCapExceeded
	}
	m.n++
	return m.n, nil
}

func (m *memoryLedger) Release(day, hiveID string) error {
	if m.day == day && m.n > 0 {
		m.n--
	}
	return nil
}

// The daily cap must survive the process that enforced it: a doctor run is a
// separate process, so without a ledger every run would reset the day.
func TestFilerDailyCapSurvivesRestartWithLedger(t *testing.T) {
	sink := newFakeSink()
	ledger := &memoryLedger{}
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	first := NewFilerWithLedger(sink, func() time.Time { return now }, ledger)
	for i := 0; i < MaxWritesPerDay; i++ {
		first.BeginRun()
		payload := validPayload(SourceSignals()[i%len(SourceSignals())])
		payload.HiveID = "hive-123"
		if outcome, err := first.File(context.Background(), payload); err != nil || (outcome.Kind != OutcomeFiled && outcome.Kind != OutcomeCommented) {
			t.Fatalf("write %d: outcome=%q err=%v", i, outcome.Kind, err)
		}
	}
	second := NewFilerWithLedger(sink, func() time.Time { return now }, ledger)
	second.BeginRun()
	outcome, err := second.File(context.Background(), validPayload("ci-state"))
	if err != nil {
		t.Fatalf("File() error after restart: %v", err)
	}
	if outcome.Kind != OutcomeRefused {
		t.Fatalf("a fresh process must inherit the day's budget; outcome = %q", outcome.Kind)
	}
	if second.WritesToday() != MaxWritesPerDay {
		t.Errorf("WritesToday = %d, want %d from the ledger", second.WritesToday(), MaxWritesPerDay)
	}
	if !strings.Contains(outcome.Reason, "writes per day") {
		t.Errorf("refusal = %q, want the daily cap", outcome.Reason)
	}
}

// A failed write must give its reservation back, or a transient sink error
// would quietly spend the day's budget.
func TestFilerReleasesReservationWhenTheWriteFails(t *testing.T) {
	sink := newFakeSink()
	ledger := &memoryLedger{}
	filer := NewFilerWithLedger(sink, nil, ledger)
	filer.BeginRun()
	sink.searchErr = errors.New("search unavailable")
	if _, err := filer.File(context.Background(), validPayload("status")); err == nil {
		t.Fatal("File() error = nil, want the search error")
	}
	if ledger.n != 0 {
		t.Errorf("ledger writes = %d after a failed write, want 0", ledger.n)
	}
}

func TestFileLedgerRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "doctor-ledger.json")
	ledger := FileLedger{HiveID: "hive-1", Path: path}
	if n, err := ledger.Current("2026-12-17", "hive-1"); err != nil || n != 0 {
		t.Fatalf("empty ledger Current = (%d, %v), want (0, nil)", n, err)
	}
	n, err := ledger.Reserve("2026-12-17", "hive-1", MaxWritesPerDay)
	if err != nil || n != 1 {
		t.Fatalf("Reserve = (%d, %v), want (1, nil)", n, err)
	}
	if n, err := ledger.Current("2026-12-17", "hive-1"); err != nil || n != 1 {
		t.Fatalf("Current after Reserve = (%d, %v), want (1, nil)", n, err)
	}
	if err := ledger.Release("2026-12-17", "hive-1"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if n, err := ledger.Current("2026-12-17", "hive-1"); err != nil || n != 0 {
		t.Fatalf("Current after Release = (%d, %v), want (0, nil)", n, err)
	}
	if n, err := ledger.Current("2026-12-18", "hive-1"); err != nil || n != 0 {
		t.Fatalf("a new day must start at zero, got (%d, %v)", n, err)
	}
	if _, err := ledger.Reserve("2026-12-17", "hive-2", MaxWritesPerDay); err == nil {
		t.Fatal("a ledger scoped to one hive must refuse another hive")
	}
}
