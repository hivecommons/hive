package issueintake

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/github"
)

const (
	opAlice   = "600000000000000001"
	opBob     = "600000000000000002"
	stranger  = "600000000000000003"
	chanBound = "200000000000000001"
	chanOther = "200000000000000002"
	msgOne    = "700000000000000001"
)

// fakeFiler records CreateIssue requests and answers with a fixed result.
type fakeFiler struct {
	reqs []github.CreateIssueRequest
	url  string
	err  error
	// alreadyExisted and labelsMissing shape the result the core reports
	// back to the operator.
	alreadyExisted bool
	labelsMissing  []string
}

func (f *fakeFiler) CreateIssue(_ context.Context, req github.CreateIssueRequest) (github.CreateIssueResult, error) {
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return github.CreateIssueResult{}, f.err
	}
	return github.CreateIssueResult{Number: 42, URL: f.url, AlreadyExisted: f.alreadyExisted, LabelsMissing: f.labelsMissing}, nil
}

func testService(t *testing.T, filer Filer) *Service {
	t.Helper()
	ledger, err := OpenLedger("")
	if err != nil {
		t.Fatal(err)
	}
	return NewService(Options{
		Filer:         func() Filer { return filer },
		Operators:     []string{opAlice, opBob},
		Bindings:      map[string]Binding{chanBound: {Repo: "example/hive", ProjectName: "example"}},
		DefaultLabels: []string{"triage/accepted", "help wanted", "stage/010-actionable"},
		Ledger:        ledger,
		Logger:        slog.New(slog.DiscardHandler),
	})
}

func ownerMessage(text string) Message {
	return Message{
		Transport: DiscordTransport,
		SenderID:  opAlice,
		ChannelID: chanBound,
		MessageID: msgOne,
		Text:      text,
		At:        time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC),
		Link:      "https://discord.com/channels/g/c/m",
	}
}

// A valid owner message files exactly one issue with the bound repo, a
// title carrying the type indicator, a body with the rest of the text plus
// provenance, and the default labels.
func TestOwnerMessageFilesOneIssue(t *testing.T) {
	filer := &fakeFiler{url: "https://github.com/example/hive/issues/42"}
	svc := testService(t, filer)
	res := svc.File(context.Background(), ownerMessage("Add a bulb mode\nDims every light at night.\nSecond line."))
	if res.Outcome != OutcomeFiled {
		t.Fatalf("outcome = %q, want %q", res.Outcome, OutcomeFiled)
	}
	if len(filer.reqs) != 1 {
		t.Fatalf("filed %d issues, want 1", len(filer.reqs))
	}
	req := filer.reqs[0]
	if req.Repo != "example/hive" {
		t.Errorf("repo = %q, want example/hive", req.Repo)
	}
	if req.Title != "✨ Add a bulb mode" {
		t.Errorf("title = %q, want the default type indicator on the first line", req.Title)
	}
	if !strings.Contains(req.Body, "Dims every light at night.") {
		t.Errorf("body lost the message text: %q", req.Body)
	}
	for _, want := range []string{
		"Transport: discord",
		"Channel: " + chanBound,
		"Message: " + msgOne,
		"Sent: 2026-12-18T09:30:00Z",
		"Sender: discord user " + opAlice + " (operator)",
		"Link: https://discord.com/channels/g/c/m",
		"Project: example",
	} {
		if !strings.Contains(req.Body, want) {
			t.Errorf("body missing provenance %q", want)
		}
	}
	if len(req.Labels) != 3 || req.Labels[0] != "triage/accepted" || req.Labels[1] != "help wanted" || req.Labels[2] != "stage/010-actionable" {
		t.Errorf("labels = %v, want the fresh-issue set", req.Labels)
	}
	if req.Origin != "intake" {
		t.Errorf("origin = %q, want intake", req.Origin)
	}
	if !req.SkipSharedPathFold {
		t.Errorf("SkipSharedPathFold not set: an operator idea names no files and must not be folded")
	}
	if res.URL != filer.url || !strings.Contains(res.Reply, filer.url) {
		t.Errorf("reply does not carry the issue link: %q", res.Reply)
	}
}

// A message from anyone but a configured operator files nothing and gets no
// reply: the refusal is silent for the sender and logged by the service.
func TestNonOperatorFilesNothing(t *testing.T) {
	filer := &fakeFiler{url: "u"}
	svc := testService(t, filer)
	m := ownerMessage("Add a bulb mode")
	m.SenderID = stranger
	res := svc.File(context.Background(), m)
	if res.Outcome != OutcomeNotOperator {
		t.Fatalf("outcome = %q, want %q", res.Outcome, OutcomeNotOperator)
	}
	if len(filer.reqs) != 0 {
		t.Fatalf("filed %d issues, want 0", len(filer.reqs))
	}
	if res.Reply != "" {
		t.Errorf("reply = %q, want silence for a non-operator", res.Reply)
	}
	m.SenderID = ""
	if res := svc.File(context.Background(), m); res.Outcome != OutcomeNotOperator || len(filer.reqs) != 0 {
		t.Fatalf("empty sender not refused: %+v", res)
	}
}

// An empty or malformed message is rejected without filing.
func TestEmptyMessageRejected(t *testing.T) {
	filer := &fakeFiler{url: "u"}
	svc := testService(t, filer)
	for _, text := range []string{"", "   ", "\n\n", "\t"} {
		m := ownerMessage(text)
		m.MessageID = "700000000000000002"
		res := svc.File(context.Background(), m)
		if res.Outcome != OutcomeEmpty {
			t.Errorf("text %q: outcome = %q, want %q", text, res.Outcome, OutcomeEmpty)
		}
		if res.Reply == "" {
			t.Errorf("text %q: no reply for the operator", text)
		}
	}
	if len(filer.reqs) != 0 {
		t.Fatalf("filed %d issues, want 0", len(filer.reqs))
	}
}

// A secret-shaped message is refused before anything leaves the hive.
func TestSecretShapedMessageRefused(t *testing.T) {
	filer := &fakeFiler{url: "u"}
	svc := testService(t, filer)
	m := ownerMessage("Add a bulb mode\nHere is my token: ghp_0123456789abcdefghijklmnopqrstuvwxyz")
	res := svc.File(context.Background(), m)
	if res.Outcome != OutcomeSecretShaped {
		t.Fatalf("outcome = %q, want %q", res.Outcome, OutcomeSecretShaped)
	}
	if len(filer.reqs) != 0 {
		t.Fatalf("filed %d issues, want 0", len(filer.reqs))
	}
}

// A message from an unbound channel is rejected without filing.
func TestUnboundChannelRejected(t *testing.T) {
	filer := &fakeFiler{url: "u"}
	svc := testService(t, filer)
	m := ownerMessage("Add a bulb mode")
	m.ChannelID = chanOther
	res := svc.File(context.Background(), m)
	if res.Outcome != OutcomeNoBinding {
		t.Fatalf("outcome = %q, want %q", res.Outcome, OutcomeNoBinding)
	}
	if len(filer.reqs) != 0 {
		t.Fatalf("filed %d issues, want 0", len(filer.reqs))
	}
}

// A replayed delivery is a no-op: the ledger answers and nothing is filed
// a second time.
func TestReplayedDeliveryIsNoOp(t *testing.T) {
	filer := &fakeFiler{url: "https://github.com/example/hive/issues/42"}
	svc := testService(t, filer)
	m := ownerMessage("Add a bulb mode")
	first := svc.File(context.Background(), m)
	if first.Outcome != OutcomeFiled {
		t.Fatalf("first outcome = %q", first.Outcome)
	}
	second := svc.File(context.Background(), m)
	if second.Outcome != OutcomeReplay || !second.Replay {
		t.Fatalf("replay outcome = %+v, want %q", second, OutcomeReplay)
	}
	if len(filer.reqs) != 1 {
		t.Fatalf("filed %d issues, want 1 after a replay", len(filer.reqs))
	}
	if second.Number != first.Number || second.URL != first.URL {
		t.Errorf("replay did not return the first issue: %+v vs %+v", second, first)
	}
	if !strings.Contains(second.Reply, "Already filed") {
		t.Errorf("replay reply = %q", second.Reply)
	}
}

// The ledger survives a reopen, so a restart does not file a twin either.
func TestLedgerPersistsAcrossReopen(t *testing.T) {
	path := t.TempDir() + "/ledger.json"
	l1, err := OpenLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	filer := &fakeFiler{url: "u"}
	svc := NewService(Options{
		Filer: func() Filer { return filer }, Operators: []string{opAlice},
		Bindings:      map[string]Binding{chanBound: {Repo: "example/hive"}},
		DefaultLabels: []string{"triage/accepted"},
		Ledger:        l1, Logger: slog.New(slog.DiscardHandler),
	})
	if res := svc.File(context.Background(), ownerMessage("Add a bulb mode")); res.Outcome != OutcomeFiled {
		t.Fatalf("first outcome = %q", res.Outcome)
	}
	l2, err := OpenLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	svc2 := NewService(Options{
		Filer: func() Filer { return filer }, Operators: []string{opAlice},
		Bindings:      map[string]Binding{chanBound: {Repo: "example/hive"}},
		DefaultLabels: []string{"triage/accepted"},
		Ledger:        l2, Logger: slog.New(slog.DiscardHandler),
	})
	if res := svc2.File(context.Background(), ownerMessage("Add a bulb mode")); res.Outcome != OutcomeReplay {
		t.Fatalf("reopened outcome = %q, want %q", res.Outcome, OutcomeReplay)
	}
	if len(filer.reqs) != 1 {
		t.Fatalf("filed %d issues, want 1", len(filer.reqs))
	}
}

// A first line of "repo: owner/name" overrides the channel's binding and
// is consumed, so the next line becomes the title.
func TestRepoOverride(t *testing.T) {
	filer := &fakeFiler{url: "u"}
	svc := testService(t, filer)
	res := svc.File(context.Background(), ownerMessage("repo: example/docs\nDocument the bulb mode\nIt is undocumented."))
	if res.Outcome != OutcomeFiled {
		t.Fatalf("outcome = %q", res.Outcome)
	}
	req := filer.reqs[0]
	if req.Repo != "example/docs" {
		t.Errorf("repo = %q, want example/docs", req.Repo)
	}
	if req.Title != "✨ Document the bulb mode" {
		t.Errorf("title = %q, want the override line consumed", req.Title)
	}
	if !strings.Contains(req.Body, "It is undocumented.") {
		t.Errorf("body lost the message text: %q", req.Body)
	}
}

// A per-channel label override replaces the default set.
func TestChannelLabelOverride(t *testing.T) {
	filer := &fakeFiler{url: "u"}
	svc := NewService(Options{
		Filer: func() Filer { return filer }, Operators: []string{opAlice},
		Bindings:      map[string]Binding{chanBound: {Repo: "example/hive", Labels: []string{"triage/accepted"}}},
		DefaultLabels: []string{"triage/accepted", "help wanted"},
		Ledger:        nil, Logger: slog.New(slog.DiscardHandler),
	})
	svc.File(context.Background(), ownerMessage("Add a bulb mode"))
	req := filer.reqs[0]
	if len(req.Labels) != 1 || req.Labels[0] != "triage/accepted" {
		t.Errorf("labels = %v, want the channel override", req.Labels)
	}
}

// A filing error is reported to the operator and nothing is recorded in
// the ledger, so a retry can file.
func TestFileErrorNotRecorded(t *testing.T) {
	filer := &fakeFiler{err: io.EOF}
	svc := testService(t, filer)
	res := svc.File(context.Background(), ownerMessage("Add a bulb mode"))
	if res.Outcome != OutcomeFileError {
		t.Fatalf("outcome = %q, want %q", res.Outcome, OutcomeFileError)
	}
	if res.Reply == "" {
		t.Errorf("no reply for the operator on a filing error")
	}
	filer.err = nil
	filer.url = "https://github.com/example/hive/issues/43"
	if res := svc.File(context.Background(), ownerMessage("Add a bulb mode")); res.Outcome != OutcomeFiled {
		t.Fatalf("retry outcome = %q, want %q", res.Outcome, OutcomeFiled)
	}
}

func TestBuildTitle(t *testing.T) {
	cases := []struct{ first, prefix, want string }{
		{"Add a bulb mode", "✨", "✨ Add a bulb mode"},
		{"fix: bulb mode stays dark", "✨", "🐛 bulb mode stays dark"},
		{"docs(bulb): explain the mode", "✨", "📖 explain the mode"},
		{"feat!: change the bulb protocol", "✨", "⚠️ change the bulb protocol"},
		{"📖 already documented", "✨", "📖 already documented"},
		{"repo-ish: not a type word", "✨", "✨ repo-ish: not a type word"},
		{"", "✨", ""},
	}
	for _, c := range cases {
		if got := BuildTitle(c.first, c.prefix); got != c.want {
			t.Errorf("BuildTitle(%q, %q) = %q, want %q", c.first, c.prefix, got, c.want)
		}
	}
}

func TestBuildTitleTruncates(t *testing.T) {
	long := strings.Repeat("a", 300)
	got := BuildTitle(long, "✨")
	// The cap is on the whole title, prefix included.
	if want := "✨ " + strings.Repeat("a", titleMaxRunes-2); got != want {
		t.Errorf("title not truncated to %d runes: got %d", titleMaxRunes, utf8.RuneCountInString(got))
	}
}

// An exact-title twin is reported as reused, and labels the repository
// does not carry are named in the reply.
func TestReusedTwinAndMissingLabelsAreReported(t *testing.T) {
	filer := &fakeFiler{url: "https://github.com/example/hive/issues/7", alreadyExisted: true, labelsMissing: []string{"stage/010-actionable"}}
	svc := testService(t, filer)
	res := svc.File(context.Background(), ownerMessage("Add a bulb mode"))
	if res.Outcome != OutcomeFiled {
		t.Fatalf("outcome = %q", res.Outcome)
	}
	if !strings.Contains(res.Reply, "already existed") || !strings.Contains(res.Reply, "stage/010-actionable") {
		t.Errorf("reply = %q, want the reuse and the skipped label", res.Reply)
	}
}

// With no GitHub writer the operator is told filing failed and nothing is
// recorded in the ledger, so a later retry can file.
func TestNoFilerAvailable(t *testing.T) {
	filer := &fakeFiler{url: "u"}
	svc := testService(t, filer)
	svc.opts.Filer = func() Filer { return nil }
	res := svc.File(context.Background(), ownerMessage("Add a bulb mode"))
	if res.Outcome != OutcomeFileError || res.Reply == "" {
		t.Fatalf("outcome = %q reply = %q", res.Outcome, res.Reply)
	}
}

// A ledger that cannot be written through still files, and an in-process
// replay is still deduped from the in-memory map: only durability across
// a restart is lost, where the exact-title reuse takes over.
func TestUnwritableLedgerStillFiles(t *testing.T) {
	ledger, err := OpenLedger("")
	if err != nil {
		t.Fatal(err)
	}
	// Point the ledger at a path whose parent is a regular file, so the
	// write-through fails on every record.
	blocker := t.TempDir() + "/blocker"
	if err := os.WriteFile(blocker, []byte("a file where a directory would be"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger.mu.Lock()
	ledger.path = blocker + "/ledger.json"
	ledger.mu.Unlock()
	filer := &fakeFiler{url: "u"}
	svc := NewService(Options{
		Filer: func() Filer { return filer }, Operators: []string{opAlice},
		Bindings:      map[string]Binding{chanBound: {Repo: "example/hive"}},
		DefaultLabels: []string{"triage/accepted"},
		Ledger:        ledger, Logger: slog.New(slog.DiscardHandler),
	})
	if res := svc.File(context.Background(), ownerMessage("Add a bulb mode")); res.Outcome != OutcomeFiled {
		t.Fatalf("first outcome = %q, want filed despite the ledger", res.Outcome)
	}
	if res := svc.File(context.Background(), ownerMessage("Add a bulb mode")); res.Outcome != OutcomeReplay {
		t.Fatalf("replay outcome = %q, want the in-memory dedupe to hold", res.Outcome)
	}
	if len(filer.reqs) != 1 {
		t.Fatalf("filed %d issues, want 1", len(filer.reqs))
	}
}

// The ledger drops entries past its retention window and past its size
// bound, keeping the newest.
func TestLedgerCompactDropsOldAndOverflow(t *testing.T) {
	l, err := OpenLedger("")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	l.mu.Lock()
	l.keep = time.Hour
	l.max = 2
	l.entries = map[string]LedgerEntry{
		"discord:old": {Key: "discord:old", Repo: "r", Number: 1, FiledAt: now.Add(-2 * time.Hour)},
		"discord:a":   {Key: "discord:a", Repo: "r", Number: 2, FiledAt: now.Add(-time.Minute)},
		"discord:b":   {Key: "discord:b", Repo: "r", Number: 3, FiledAt: now.Add(-2 * time.Minute)},
		"discord:c":   {Key: "discord:c", Repo: "r", Number: 4, FiledAt: now.Add(-3 * time.Minute)},
	}
	l.order = []string{"discord:old", "discord:a", "discord:b", "discord:c"}
	l.mu.Unlock()
	if err := l.record(LedgerEntry{Key: "discord:d", Repo: "r", Number: 5, FiledAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.lookup("discord:old"); ok {
		t.Error("an entry past the retention window was kept")
	}
	// The size bound keeps the NEWEST two: c and d, not a and b.
	for _, dropped := range []string{"discord:a", "discord:b"} {
		if _, ok := l.lookup(dropped); ok {
			t.Errorf("%s was kept past the size bound", dropped)
		}
	}
	for _, keep := range []string{"discord:c", "discord:d"} {
		if _, ok := l.lookup(keep); !ok {
			t.Errorf("the newer entry %s was dropped", keep)
		}
	}
}

// A corrupt or unreadable ledger file is refused, not silently reset:
// losing it would mean losing the idempotency guarantees.
func TestOpenLedgerRefusesBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLedger(corrupt); err == nil {
		t.Error("a corrupt ledger file was accepted")
	}
	if _, err := OpenLedger(dir); err == nil {
		t.Error("a directory was accepted as a ledger file")
	}
	if err := (&Ledger{}).record(LedgerEntry{}); err == nil {
		t.Error("an empty key was accepted")
	}
}
