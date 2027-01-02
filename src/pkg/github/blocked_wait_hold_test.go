package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

func holdTestPath(t *testing.T) {
	t.Helper()
	old := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = old })
}

// holdWaitFake serves one issue of o/r with mutable labels and comments, and
// the label endpoints, recording every call.
type holdWaitFake struct {
	mu       sync.Mutex
	labels   []string
	state    string
	body     string
	comments []string
	holdBy   string // the actor of the newest labeled event of `hold`
	blockBy  string // the actor of the newest labeled event of `blocked`
	calls    []string
}

func newHoldWaitFake(t *testing.T) (*holdWaitFake, *httptest.Server) {
	t.Helper()
	f := &holdWaitFake{labels: []string{BlockedLabel}, state: "open", blockBy: testBot}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *holdWaitFake) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/30/events":
		_ = json.NewEncoder(w).Encode([]map[string]any{{"event": "labeled", "created_at": "2027-01-02T10:00:00Z", "label": map[string]string{"name": "hold"}, "actor": map[string]string{"login": f.holdBy, "type": "Bot"}}})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/30/timeline":
		_ = json.NewEncoder(w).Encode([]map[string]any{{"event": "labeled", "created_at": "2027-01-01T09:00:00Z", "label": map[string]string{"name": BlockedLabel}, "actor": map[string]string{"login": f.blockBy, "type": "Bot"}}})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/30":
		labels := []map[string]string{}
		for _, l := range f.labels {
			labels = append(labels, map[string]string{"name": l})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 30, "state": f.state, "labels": labels, "body": f.body})
	case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/labels/hold":
		_, _ = io.WriteString(w, `{"name":"hold"}`)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
		out := []map[string]any{}
		for i, b := range f.comments {
			// GitHub always answers a comment's author. The fake authors
			// every comment as the hive's own bot — one the step-request
			// trust rule admits (issue_blocked_owner_step_trust.go) — so a
			// fixture's `<!-- hive:request step=… -->` marker survives the
			// scan's untrusted-author strip and reads as the sweep's ask.
			out = append(out, map[string]any{"id": i + 1, "body": b,
				"user": map[string]string{"login": testBot, "type": "Bot"}})
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
		f.labels = append(f.labels, "hold")
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/labels/blocked"):
		f.labels = withoutLabels(f.labels, []string{BlockedLabel})
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/labels/hold"):
		f.labels = withoutLabels(f.labels, []string{"hold"})
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
		var payload struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		f.comments = append(f.comments, payload.Body)
		_, _ = io.WriteString(w, `{"id":9}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
	}
}

func (f *holdWaitFake) joined() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func (f *holdWaitFake) notes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.comments...)
}

func (f *holdWaitFake) has(label string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return labelPresent(f.labels, label)
}

// The move itself: the hold label goes on, `blocked` comes off, the wait and
// its recheck are recorded, and one note names the wait (hivecommons/hive#29179).
func TestHoldBlockedWaitMovesTheWaitOntoHold(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	res := BlockedIssueResult{}
	recheck := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	if !c.holdBlockedWait(context.Background(), blockedIssueTarget{repo: "o/r", number: 30, labels: []string{BlockedLabel}},
		BlockedKindOutsideEvent, "the first outside usage report", recheck, &res, nil) {
		t.Fatalf("move reported failure: %+v", res)
	}
	if res.Held != 1 || res.Errors != 0 {
		t.Fatalf("result = %+v", res)
	}
	if !f.has("hold") || f.has(BlockedLabel) {
		t.Fatalf("labels = %v, want hold without blocked", f.labels)
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 30)
	if !ok || wait.Kind != BlockedKindOutsideEvent || wait.Reason != "the first outside usage report" || !wait.Recheck.Equal(recheck) {
		t.Fatalf("record = %+v, ok=%v", wait, ok)
	}
	notes := f.notes()
	if len(notes) != 1 || !strings.Contains(notes[0], blockedWaitHoldMarker) ||
		!strings.Contains(notes[0], "an outside event (the first outside usage report)") ||
		!strings.Contains(notes[0], "the hive looks again on 2027-03-01") {
		t.Fatalf("note = %q", notes)
	}
}

// A hold label already on the item is not written again: a half-done move
// finishes without a second add.
func TestHoldBlockedWaitIsIdempotent(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{BlockedLabel, "hold"}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	res := BlockedIssueResult{}
	if !c.holdBlockedWait(context.Background(), blockedIssueTarget{repo: "o/r", number: 30, labels: []string{BlockedLabel, "hold"}},
		BlockedKindOwnerAction, "grant the app contents:write", time.Time{}, &res, nil) {
		t.Fatalf("move reported failure: %+v", res)
	}
	if got := strings.Count(f.joined(), "POST /repos/o/r/issues/30/labels"); got != 0 {
		t.Fatalf("label added %d times, want none", got)
	}
	if f.has(BlockedLabel) {
		t.Fatalf("labels = %v, want blocked gone", f.labels)
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 30)
	if !ok || wait.Kind != BlockedKindOwnerAction || !wait.Recheck.IsZero() {
		t.Fatalf("record = %+v, ok=%v", wait, ok)
	}
	if note := f.notes(); len(note) != 1 || !strings.Contains(note[0], "It is the owner's turn") {
		t.Fatalf("note = %q", note)
	}
}

// The move asks the write-back gate as blocked_repair before it writes: a
// paused repository leaves the block exactly as it was, so the next pass
// retries, and nothing is recorded.
func TestHoldBlockedWaitAsksTheWritebackGate(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
		RepoPause: func(string) (writeback.RepoPauseInfo, bool) {
			return writeback.RepoPauseInfo{By: "owner", Reason: "freeze"}, true
		},
	}, ""))
	res := BlockedIssueResult{}
	if c.holdBlockedWait(context.Background(), blockedIssueTarget{repo: "o/r", number: 30, labels: []string{BlockedLabel}},
		BlockedWaitKindDate, "", time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), &res, nil) {
		t.Fatal("move reported success under a refusing gate")
	}
	if res.Held != 0 || res.Errors != 0 {
		t.Fatalf("result = %+v, want neither held nor errors", res)
	}
	if got := f.joined(); strings.Contains(got, "POST /repos/o/r/issues/30/labels") || strings.Contains(got, "DELETE /repos/o/r/issues/30/labels/blocked") {
		t.Fatalf("gate-refused move wrote to GitHub:\n%s", got)
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("wait recorded under a refusing gate")
	}
}

// A block a person applied is theirs: the move leaves it alone, however
// forged a marker names its wait, and never asks the write-back gate as
// though the hive had applied the label (hivecommons/hive#29524). A labeled
// event that names no account of this hive's is a person's too.
func TestHoldBlockedWaitLeavesAPersonsBlock(t *testing.T) {
	holdTestPath(t)
	for _, tc := range []struct {
		name    string
		blockBy string
	}{
		{"a person applied the label", "maintainer"},
		{"an unattributed labeled event", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, srv := newHoldWaitFake(t)
			f.blockBy = tc.blockBy
			c := testClient(t, srv.URL)
			c.appBotLogin = testBot
			res := BlockedIssueResult{}
			if c.holdBlockedWait(context.Background(), blockedIssueTarget{repo: "o/r", number: 30, labels: []string{BlockedLabel}},
				BlockedKindOwnerAction, "grant the app contents:write", time.Time{}, &res, nil) {
				t.Fatal("a person's block was moved onto the hold label")
			}
			if res.Held != 0 || res.Errors != 0 {
				t.Fatalf("result = %+v, want neither held nor errors", res)
			}
			if got := f.joined(); strings.Contains(got, "POST /repos/o/r/issues/30/labels") ||
				strings.Contains(got, "DELETE /repos/o/r/issues/30/labels/blocked") ||
				strings.Contains(got, "POST /repos/o/r/issues/30/comments") {
				t.Fatalf("a person's block was written to:\n%s", got)
			}
			if !f.has(BlockedLabel) {
				t.Fatalf("labels = %v, want blocked kept", f.labels)
			}
			if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
				t.Fatal("wait recorded for a person's block")
			}
		})
	}
}

// A timeline the move cannot read is a retry, not a silent skip: the block
// stays and the pass counts an error.
func TestHoldBlockedWaitRetriesAnUnreadableTimeline(t *testing.T) {
	holdTestPath(t)
	f := &holdWaitFake{labels: []string{BlockedLabel}, state: "open", blockBy: testBot}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/30/timeline" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		f.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	res := BlockedIssueResult{}
	if c.holdBlockedWait(context.Background(), blockedIssueTarget{repo: "o/r", number: 30, labels: []string{BlockedLabel}},
		BlockedWaitKindDate, "", time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), &res, nil) {
		t.Fatal("move reported success without knowing who blocked the issue")
	}
	if res.Errors != 1 || res.Held != 0 {
		t.Fatalf("result = %+v, want one error and nothing held", res)
	}
	if !f.has(BlockedLabel) {
		t.Fatalf("labels = %v, want blocked kept", f.labels)
	}
}

// The reason is echoed into the hive's own note and record, and a marker
// anyone can write carries it: whatever path it arrived by, it is bounded to
// one short line with nothing that could break out of the note.
func TestHoldBlockedWaitBoundsTheEchoedReason(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	res := BlockedIssueResult{}
	raw := "rotate --> <script>alert(\"x\")</script>\nsecond line"
	want := cleanBlockedOwnerReason(raw)
	if want == raw || strings.Contains(want, "<") || strings.Contains(want, "\"") || strings.Contains(want, "\n") {
		t.Fatalf("cleanBlockedOwnerReason(%q) = %q, want a folded safe line", raw, want)
	}
	if !c.holdBlockedWait(context.Background(), blockedIssueTarget{repo: "o/r", number: 30, labels: []string{BlockedLabel}},
		BlockedKindOwnerAction, raw, time.Time{}, &res, nil) {
		t.Fatalf("move reported failure: %+v", res)
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 30)
	if !ok || wait.Reason != want {
		t.Fatalf("record reason = %q, want %q", wait.Reason, want)
	}
	notes := f.notes()
	if len(notes) != 1 {
		t.Fatalf("notes = %q", notes)
	}
	if !strings.Contains(notes[0], "an owner's action ("+want+")") {
		t.Fatalf("note = %q, want the folded reason %q", notes[0], want)
	}
}

// A due recheck lifts the hive's own hold and answers the report; a person's
// hold is never lifted, and a wait whose date has not come does nothing.
func TestRecheckHeldWaitsLiftsDueHolds(t *testing.T) {
	holdTestPath(t)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })

	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindOutsideEvent, Reason: "an upstream release", Recheck: now.Add(-time.Hour), HeldAt: now.Add(-48 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldWaits(context.Background(), []string{"o/r"}, nil)
	if f.has("hold") {
		t.Fatalf("labels = %v, want the due hold lifted", f.labels)
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("wait record survived its lift")
	}
	notes := f.notes()
	if len(notes) != 1 || !strings.Contains(notes[0], "the hive lifted its hold") || !strings.Contains(notes[0], blockedRecheckAsk) {
		t.Fatalf("note = %q", notes)
	}
}

// The recheck asks the same gate before it lifts the hive's own hold: a
// paused repository keeps the hold, and the record stays for the next pass.
func TestRecheckHeldWaitsAsksTheWritebackGate(t *testing.T) {
	holdTestPath(t)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })

	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
		RepoPause: func(string) (writeback.RepoPauseInfo, bool) {
			return writeback.RepoPauseInfo{By: "owner", Reason: "freeze"}, true
		},
	}, ""))
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindOutsideEvent, Reason: "an upstream release", Recheck: now.Add(-time.Hour), HeldAt: now.Add(-48 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldWaits(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("a due hold was lifted under a refusing gate")
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); !ok {
		t.Fatal("wait record dropped under a refusing gate")
	}
}

func TestRecheckHeldWaitsNeverLiftsAPersonsHold(t *testing.T) {
	holdTestPath(t)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })

	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = "maintainer"
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindOutsideEvent, Reason: "an upstream release", Recheck: now.Add(-time.Hour), HeldAt: now.Add(-48 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldWaits(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("a person's hold was lifted")
	}
	// The record is dropped: the person owns the hold now.
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("wait record survived a person's hold")
	}
}

func TestRecheckHeldWaitsLeavesUndueWaitsAlone(t *testing.T) {
	holdTestPath(t)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })

	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	// An owner's action never comes due, and a future date does not either.
	for _, rec := range []blockedWaitHoldRecord{
		{Kind: BlockedKindOwnerAction, Reason: "grant access", HeldAt: now.Add(-48 * time.Hour)},
		{Kind: BlockedWaitKindDate, Recheck: now.Add(24 * time.Hour), HeldAt: now.Add(-time.Hour)},
	} {
		if err := RecordBlockedWaitHold("o/r", 30, rec); err != nil {
			t.Fatal(err)
		}
		c.recheckHeldWaits(context.Background(), []string{"o/r"}, nil)
		if !f.has("hold") {
			t.Fatalf("hold lifted for %+v", rec)
		}
		if _, ok := blockedWaitHoldRecordFor("o/r", 30); !ok {
			t.Fatalf("record forgotten for %+v", rec)
		}
		forgetBlockedWaitHold("o/r", 30)
	}
}

// A closed item, or one whose hold is already gone, only forgets its record.
func TestRecheckHeldWaitsForgetsFinishedWaits(t *testing.T) {
	holdTestPath(t)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })

	f, srv := newHoldWaitFake(t)
	f.labels = []string{} // the hold is already gone
	c := testClient(t, srv.URL)
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindOutsideEvent, Recheck: now.Add(-time.Hour), HeldAt: now.Add(-48 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldWaits(context.Background(), []string{"o/r"}, nil)
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("record survived an item that is no longer held")
	}
	if strings.Contains(f.joined(), "DELETE /repos/o/r/issues/30/labels/hold") {
		t.Fatalf("a hold that was already gone was lifted again:\n%s", f.joined())
	}
}

func TestParseHoldSourceKey(t *testing.T) {
	for _, tc := range []struct {
		key    string
		repo   string
		number int
		ok     bool
	}{
		{"issue:o/r#30", "o/r", 30, true},
		{"pr:owner/repo#7", "owner/repo", 7, true},
		{"issue:o/r#0", "", 0, false},
		{"issue:o/r#", "", 0, false},
		{"issue:#30", "", 0, false},
		{"issue:o/r#3x0", "", 0, false},
		{"o/r#30", "", 0, false},
	} {
		repo, number, ok := parseHoldSourceKey(tc.key)
		if repo != tc.repo || number != tc.number || ok != tc.ok {
			t.Errorf("parseHoldSourceKey(%q) = %q, %d, %v; want %q, %d, %v", tc.key, repo, number, ok, tc.repo, tc.number, tc.ok)
		}
	}
}

func TestBlockedWaitHoldNote(t *testing.T) {
	recheck := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	owner := blockedWaitHoldNote(BlockedKindOwnerAction, "rotate the token", time.Time{})
	if !strings.Contains(owner, "an owner's action (rotate the token)") || !strings.Contains(owner, "It is the owner's turn") || strings.Contains(owner, "looks again") {
		t.Fatalf("owner note = %q", owner)
	}
	outside := blockedWaitHoldNote(BlockedKindOutsideEvent, "an upstream release", recheck)
	if !strings.Contains(outside, "an outside event (an upstream release)") || !strings.Contains(outside, "the hive looks again on 2027-03-01") {
		t.Fatalf("outside note = %q", outside)
	}
	// A report's reason often opens with its own wait clause ("waiting on the
	// first outside usage report"); the note's sentence already names the
	// waiting, so the parenthesis folds that clause instead of repeating it.
	folded := blockedWaitHoldNote(BlockedKindOutsideEvent, "waiting on the first outside usage report", recheck)
	if !strings.Contains(folded, "an outside event (the first outside usage report)") || strings.Contains(folded, "(waiting on") {
		t.Fatalf("folded outside note = %q", folded)
	}
	date := blockedWaitHoldNote(BlockedWaitKindDate, "", recheck)
	if !strings.Contains(date, "the date 2027-03-01") || !strings.Contains(date, "the hive looks again on 2027-03-01") {
		t.Fatalf("date note = %q", date)
	}
	artifact := blockedWaitHoldNote(BlockedKindArtifact, "c1-real.json", time.Time{})
	if !strings.Contains(artifact, "an attached file (`c1-real.json`)") || !strings.Contains(artifact, "the hive lifts the hold once a comment links that file") || strings.Contains(artifact, "looks again") {
		t.Fatalf("artifact note = %q", artifact)
	}
}

// A held wait on a missing file lifts once a comment links the file — the
// predicate the artifact marker names (hivecommons/hive#22011), carried over
// from the block the wait used to be (hivecommons/hive#29179). While the file
// is missing the hold stays, and a newer marker naming a different file moves
// the record to it.
func TestRecheckHeldArtifactsLiftsWhenLanded(t *testing.T) {
	holdTestPath(t)
	marker := "Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json")
	linked := "Here it is: [c1-real.json](" + testArtifactURL + ")"

	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.comments = []string{marker, linked}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if f.has("hold") {
		t.Fatalf("labels = %v, want the hold lifted once the file landed", f.labels)
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("wait record survived its lift")
	}
	notes := f.notes()
	if len(notes) != 3 { // the marker, the link and the hive's note
		t.Fatalf("comments = %q", notes)
	}
	if note := notes[len(notes)-1]; !strings.Contains(note, "`c1-real.json` is attached") || !strings.Contains(note, blockedUnblockedMarker) {
		t.Fatalf("note = %q", note)
	}
}

func TestRecheckHeldArtifactsKeepsWaitingWhileMissing(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.comments = []string{"Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json")}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("hold lifted while the file is still missing")
	}
	if wait, ok := blockedWaitHoldRecordFor("o/r", 30); !ok || wait.Reason != "c1-real.json" {
		t.Fatalf("record = %+v, ok=%v", wait, ok)
	}
}

// A person's hold is never lifted by the file's arrival; the record is
// dropped, as the recheck of a dated wait drops it, because the person owns
// the hold now.
func TestRecheckHeldArtifactsNeverLiftsAPersonsHold(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = "maintainer"
	f.comments = []string{
		"Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json"),
		"Here it is: [c1-real.json](" + testArtifactURL + ")",
	}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("a person's hold was lifted")
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("wait record survived a person's hold")
	}
}

// A newer marker that waits on a different file moves the record to it, as
// the newest marker always governs what an item waits on.
func TestRecheckHeldArtifactsFollowsANewerMarker(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.comments = []string{"Waiting on the other scorecard.\n" + BlockedArtifactMarker("c2-real.json")}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("hold lifted for a file the newest marker no longer names")
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 30)
	if !ok || wait.Reason != "c2-real.json" {
		t.Fatalf("record = %+v, ok=%v, want the newer marker's file", wait, ok)
	}
}

// An item that closed, or whose hold is already gone (a person lifted it),
// only forgets its record.
func TestRecheckHeldArtifactsForgetsFinishedWaits(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{} // the hold is already gone
	f.comments = []string{"Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json")}
	c := testClient(t, srv.URL)
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("record survived an item that is no longer held")
	}
	if strings.Contains(f.joined(), "DELETE /repos/o/r/issues/30/labels/hold") {
		t.Fatalf("a hold that was already gone was lifted again:\n%s", f.joined())
	}
}

// A ledger key that does not parse is skipped, not fatal: the waits that do
// parse are still reconciled in the same pass.
func TestRecheckHeldArtifactsSkipsUnparsableWaitKeys(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.comments = []string{
		"Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json"),
		"Here it is: [c1-real.json](" + testArtifactURL + ")",
	}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	// Corrupt the ledger with a key that holds no repo#number.
	data, err := os.ReadFile(HoldSourcesPath)
	if err != nil {
		t.Fatal(err)
	}
	var ledger holdSourceLedger
	if err := json.Unmarshal(data, &ledger); err != nil {
		t.Fatal(err)
	}
	ledger.Waits["not-a-wait-key"] = blockedWaitHoldRecord{Kind: BlockedKindArtifact, Reason: "gone.json"}
	out, err := json.Marshal(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(HoldSourcesPath, out, 0o644); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if f.has("hold") {
		t.Fatalf("labels = %v, want the parsable wait lifted", f.labels)
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("record survived its lift beside an unparsable key")
	}
}

// The recheck guards its pass: a client without transport is a no-op, and a
// context that is done, or a repository outside the sweep, reads nothing and
// drops nothing.
func TestRecheckHeldArtifactsGuardsThePass(t *testing.T) {
	holdTestPath(t)

	var missing *Client
	missing.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)

	f, srv := newHoldWaitFake(t)
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.recheckHeldArtifacts(ctx, []string{"o/r"}, nil)
	if got := f.joined(); got != "" {
		t.Fatalf("a done context still read GitHub:\n%s", got)
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); !ok {
		t.Fatal("record dropped under a done context")
	}

	c.recheckHeldArtifacts(context.Background(), []string{"other/r"}, nil)
	if got := f.joined(); got != "" {
		t.Fatalf("a repository outside the sweep was read:\n%s", got)
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); !ok {
		t.Fatal("record dropped for a repository outside the sweep")
	}
}

// A wait the pass cannot read is a retry, not a silent skip: whichever read
// failed, the hold and its record stay for the next pass.
func TestRecheckHeldArtifactsRetriesUnreadableWaits(t *testing.T) {
	holdTestPath(t)
	for _, tc := range []struct {
		name string
		fail func(r *http.Request) bool
	}{
		{"the issue cannot be read", func(r *http.Request) bool {
			return r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/30"
		}},
		{"the hold's author cannot be read", func(r *http.Request) bool {
			return r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/30/events"
		}},
		{"the comments cannot be read", func(r *http.Request) bool {
			return r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/30/comments"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newHoldWaitFake(t)
			f.labels = []string{"hold"}
			f.holdBy = testBot
			f.comments = []string{
				"Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json"),
				"Here it is: [c1-real.json](" + testArtifactURL + ")",
			}
			wrapped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.fail(r) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = io.WriteString(w, `{"message":"boom"}`)
					return
				}
				f.serve(w, r)
			}))
			t.Cleanup(wrapped.Close)
			c := testClient(t, wrapped.URL)
			c.appBotLogin = testBot
			if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
				Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
			}); err != nil {
				t.Fatal(err)
			}
			c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
			if !f.has("hold") {
				t.Fatal("hold lifted without a readable wait")
			}
			if _, ok := blockedWaitHoldRecordFor("o/r", 30); !ok {
				t.Fatal("record dropped for an unreadable wait")
			}
		})
	}
}

// A thread whose newest marker is not an artifact wait any more — the body
// carries a blocker of another kind — is a person's to lift: the pass leaves
// the hold and its record alone.
func TestRecheckHeldArtifactsKeepsAWaitWithoutAMarker(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.body = "<!-- hive:blocked-on pr=o/r#7 -->"
	f.comments = []string{"Still gathering the scorecard."}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("hold lifted for a wait that changed kind")
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); !ok {
		t.Fatal("record dropped for a wait that changed kind")
	}
}

// The lift asks the same gate the move rests on: a paused repository keeps
// the hold and the record for the next pass.
func TestRecheckHeldArtifactsAsksTheWritebackGate(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.comments = []string{
		"Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json"),
		"Here it is: [c1-real.json](" + testArtifactURL + ")",
	}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
		RepoPause: func(string) (writeback.RepoPauseInfo, bool) {
			return writeback.RepoPauseInfo{By: "owner", Reason: "freeze"}, true
		},
	}, ""))
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("a landed file lifted a hold under a refusing gate")
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); !ok {
		t.Fatal("record dropped under a refusing gate")
	}
}

// A lift whose label write fails keeps the record, so the next pass retries
// the whole lift rather than forgetting a hold it never removed.
func TestRecheckHeldArtifactsKeepsTheHoldWhenTheLiftFails(t *testing.T) {
	holdTestPath(t)
	f, _ := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.comments = []string{
		"Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json"),
		"Here it is: [c1-real.json](" + testArtifactURL + ")",
	}
	wrapped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/issues/30/labels/hold" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"boom"}`)
			return
		}
		f.serve(w, r)
	}))
	t.Cleanup(wrapped.Close)
	c := testClient(t, wrapped.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("hold reported lifted although the label write failed")
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); !ok {
		t.Fatal("record dropped although the label write failed")
	}
}

// A note that cannot be posted costs the note, not the lift: the hold is
// gone and the record forgotten either way.
func TestRecheckHeldArtifactsNotesAFailedNote(t *testing.T) {
	holdTestPath(t)
	f, _ := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.comments = []string{
		"Not started: waiting on input.\n" + BlockedArtifactMarker("c1-real.json"),
		"Here it is: [c1-real.json](" + testArtifactURL + ")",
	}
	wrapped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/30/comments" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"boom"}`)
			return
		}
		f.serve(w, r)
	}))
	t.Cleanup(wrapped.Close)
	c := testClient(t, wrapped.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if f.has("hold") {
		t.Fatalf("labels = %v, want the hold lifted", f.labels)
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("record survived its lift")
	}
	if notes := f.notes(); len(notes) != 2 {
		t.Fatalf("comments = %q, want only the marker and the link", notes)
	}
}

// A record that cannot be re-written for a newer marker keeps naming the
// file it last managed to record: the row never stops saying what the item
// waits for.
func TestRecheckHeldArtifactsKeepsTheRecordWhenReRecordingFails(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	f.comments = []string{"Waiting on the other scorecard.\n" + BlockedArtifactMarker("c2-real.json")}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if err := RecordBlockedWaitHold("o/r", 30, blockedWaitHoldRecord{
		Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	// The ledger's atomic write renames path+".tmp" into place; a directory
	// there makes every re-record fail while the recorded wait stays readable.
	if err := os.Mkdir(HoldSourcesPath+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(HoldSourcesPath + ".tmp") })
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	if wait, ok := blockedWaitHoldRecordFor("o/r", 30); !ok || wait.Reason != "c1-real.json" {
		t.Fatalf("record = %+v, ok=%v, want the un-re-recorded c1-real.json", wait, ok)
	}
	if !f.has("hold") {
		t.Fatal("hold lifted while its re-record failed")
	}
}

// The pass bounds its comment reads at the sweep's own forty per pass: the
// wait past the budget keeps its hold and its record for the next pass.
func TestRecheckHeldArtifactsBoundsItsCommentReads(t *testing.T) {
	holdTestPath(t)
	var mu sync.Mutex
	commentReads := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			_, _ = io.WriteString(w, `[{"event":"labeled","created_at":"2027-01-02T10:00:00Z","label":{"name":"hold"},"actor":{"login":"`+testBot+`","type":"Bot"}}]`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			mu.Lock()
			commentReads++
			mu.Unlock()
			_, _ = io.WriteString(w, `[{"id":1,"body":"Not started: waiting on input.\n`+BlockedArtifactMarker("c1-real.json")+`"}]`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/"):
			_, _ = io.WriteString(w, `{"number":1,"state":"open","labels":[{"name":"hold"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	for i := 0; i <= blockedSweepCommentLookups; i++ {
		if err := RecordBlockedWaitHold("o/r", 1000+i, blockedWaitHoldRecord{
			Kind: BlockedKindArtifact, Reason: "c1-real.json", HeldAt: time.Now().Add(-time.Hour).UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	c.recheckHeldArtifacts(context.Background(), []string{"o/r"}, nil)
	mu.Lock()
	read := commentReads
	mu.Unlock()
	if read != blockedSweepCommentLookups {
		t.Fatalf("comment reads = %d, want the sweep's own %d", read, blockedSweepCommentLookups)
	}
	kept := 0
	for i := 0; i <= blockedSweepCommentLookups; i++ {
		if _, ok := blockedWaitHoldRecordFor("o/r", 1000+i); ok {
			kept++
		}
	}
	// The file never lands in this pass, so every wait keeps its record; the
	// budget only bounds how many were read at all.
	if kept != blockedSweepCommentLookups+1 {
		t.Fatalf("records kept = %d, want all %d", kept, blockedSweepCommentLookups+1)
	}
}

// The recording path's direct hold (hivecommons/hive#29179, order-of-work
// step 2): a workable issue is held for its wait at once — the label, the
// recorded wait and the note are the move's — without ever wearing `blocked`.
func TestHoldIssueOnWaitHoldsAWorkableIssue(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"bug"}
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if !c.HoldIssueOnWait(context.Background(), "o/r", 30, IssueWait{
		Kind: BlockedKindOwnerAction, Reason: "grant the app contents:write",
	}) {
		t.Fatal("hold reported failure")
	}
	if !f.has("hold") || f.has(BlockedLabel) {
		t.Fatalf("labels = %v, want hold without blocked", f.labels)
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 30)
	if !ok || wait.Kind != BlockedKindOwnerAction || wait.Reason != "grant the app contents:write" || !wait.Recheck.IsZero() {
		t.Fatalf("record = %+v, ok=%v", wait, ok)
	}
	if notes := f.notes(); len(notes) != 1 || !strings.Contains(notes[0], blockedWaitHoldMarker) ||
		!strings.Contains(notes[0], "It is the owner's turn") {
		t.Fatalf("note = %q", notes)
	}
}

// A `blocked` label the hive itself applied is swapped for the hold, exactly
// as the sweep's move swaps it: the report of an older relay never leaves the
// item wearing `blocked` first.
func TestHoldIssueOnWaitSwapsTheHivesOwnBlock(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	recheck := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	if !c.HoldIssueOnWait(context.Background(), "o/r", 30, IssueWait{
		Kind: BlockedKindOutsideEvent, Reason: "the first outside usage report", Recheck: recheck,
	}) {
		t.Fatal("hold reported failure")
	}
	if !f.has("hold") || f.has(BlockedLabel) {
		t.Fatalf("labels = %v, want hold without blocked", f.labels)
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 30)
	if !ok || wait.Kind != BlockedKindOutsideEvent || !wait.Recheck.Equal(recheck) {
		t.Fatalf("record = %+v, ok=%v", wait, ok)
	}
	if notes := f.notes(); len(notes) != 1 || !strings.Contains(notes[0], "an outside event (the first outside usage report)") {
		t.Fatalf("note = %q", notes)
	}
}

// A block a person applied is theirs: the direct hold writes nothing, as the
// sweep's move writes nothing, and the caller keeps today's booking.
func TestHoldIssueOnWaitLeavesAPersonsBlock(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.blockBy = "maintainer"
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if c.HoldIssueOnWait(context.Background(), "o/r", 30, IssueWait{Kind: BlockedKindOwnerAction, Reason: "choose a name"}) {
		t.Fatal("hold reported success on a person's block")
	}
	if !f.has(BlockedLabel) || f.has("hold") {
		t.Fatalf("labels = %v, want the person's block untouched", f.labels)
	}
	if notes := f.notes(); len(notes) != 0 {
		t.Fatalf("note = %q, want none", notes)
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("wait recorded on a person's block")
	}
}

// An item already held — the relay wrote the label and its note — only has
// its recorded wait refreshed: no second label, no second note, and the
// newest report governs what the row says it waits for.
func TestHoldIssueOnWaitRefreshesAnExistingHold(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = testBot
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if !c.HoldIssueOnWait(context.Background(), "o/r", 30, IssueWait{
		Kind: BlockedKindArtifact, Reason: "forecast.csv",
	}) {
		t.Fatal("hold reported failure")
	}
	if got := strings.Count(f.joined(), "POST /repos/o/r/issues/30/labels"); got != 0 {
		t.Fatalf("label added %d times, want none", got)
	}
	if notes := f.notes(); len(notes) != 0 {
		t.Fatalf("note = %q, want none beside the relay's", notes)
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 30)
	if !ok || wait.Kind != BlockedKindArtifact || wait.Reason != "forecast.csv" {
		t.Fatalf("record = %+v, ok=%v", wait, ok)
	}
}

// A person's hold may be adopted for its recorded wait — the report did name
// what the item waits on, and the row keeps saying it — but it is never lifted
// by the recheck: the newest hold-label event names the person, so their
// instruction stands and only the record is forgotten (the review of
// hivecommons/hive#29179).
func TestHoldIssueOnWaitAdoptsAPersonsHoldWithoutLiftingIt(t *testing.T) {
	holdTestPath(t)
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })

	f, srv := newHoldWaitFake(t)
	f.labels = []string{"hold"}
	f.holdBy = "maintainer"
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	recheck := now.Add(-time.Hour)
	if !c.HoldIssueOnWait(context.Background(), "o/r", 30, IssueWait{
		Kind: BlockedKindOutsideEvent, Reason: "an upstream release", Recheck: recheck,
	}) {
		t.Fatal("hold reported failure")
	}
	if got := strings.Count(f.joined(), "POST /repos/o/r/issues/30/labels"); got != 0 {
		t.Fatalf("label added %d times, want none beside the person's", got)
	}
	if notes := f.notes(); len(notes) != 0 {
		t.Fatalf("note = %q, want none beside the person's hold", notes)
	}
	wait, ok := blockedWaitHoldRecordFor("o/r", 30)
	if !ok || wait.Kind != BlockedKindOutsideEvent || !wait.Recheck.Equal(recheck) {
		t.Fatalf("record = %+v, ok=%v, want the adopted wait", wait, ok)
	}
	c.recheckHeldWaits(context.Background(), []string{"o/r"}, nil)
	if !f.has("hold") {
		t.Fatal("a person's hold was lifted after its wait was adopted")
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("the adopted wait record survived the recheck of a person's hold")
	}
}

// A closed issue is not held: the report arrived after the item settled.
func TestHoldIssueOnWaitLeavesAClosedIssue(t *testing.T) {
	holdTestPath(t)
	f, srv := newHoldWaitFake(t)
	f.labels = []string{}
	f.state = "closed"
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	if c.HoldIssueOnWait(context.Background(), "o/r", 30, IssueWait{Kind: BlockedKindOwnerAction, Reason: "choose a name"}) {
		t.Fatal("hold reported success on a closed issue")
	}
	if _, ok := blockedWaitHoldRecordFor("o/r", 30); ok {
		t.Fatal("wait recorded on a closed issue")
	}
}

// The classification the recording path rests on is the sweep's own scan: the
// newest marker names the wait, and a marker naming nothing leaves the report
// to its words.
func TestClassifyIssueWaitReadsTheNewestMarker(t *testing.T) {
	holdTestPath(t)
	for _, tc := range []struct {
		name     string
		comments []string
		want     IssueWait
		ok       bool
	}{
		{
			name:     "owner action",
			comments: []string{"<!-- hive:blocked-on kind=owner-action reason=\"grant the app contents:write\" -->"},
			want:     IssueWait{Kind: BlockedKindOwnerAction, Reason: "grant the app contents:write"},
			ok:       true,
		},
		{
			name:     "artifact",
			comments: []string{"waiting for the data\n<!-- hive:blocked-on artifact=forecast.csv -->"},
			want:     IssueWait{Kind: BlockedKindArtifact, Reason: "forecast.csv"},
			ok:       true,
		},
		{
			name:     "owner action carrying a step request is the sweep's",
			comments: []string{"the pipeline is broken\n<!-- hive:blocked-on kind=owner-action reason=\"the pipeline is broken on GitHub\" -->\n<!-- hive:request step=rerun-ci -->"},
			want:     IssueWait{StepAsk: true},
			ok:       false,
		},
		{
			name:     "no marker",
			comments: []string{"a worker's own words about a date"},
			ok:       false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, srv := newHoldWaitFake(t)
			f.labels = []string{"bug"}
			f.comments = tc.comments
			c := testClient(t, srv.URL)
			c.appBotLogin = testBot
			got, ok := c.ClassifyIssueWait(context.Background(), "o/r", 30)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if (ok || got.StepAsk) && got != tc.want {
				t.Fatalf("wait = %+v, want %+v", got, tc.want)
			}
		})
	}
}
