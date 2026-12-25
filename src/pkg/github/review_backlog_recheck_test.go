package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// recheckReport is a clean report for o/r#5 at head with backlog_rechecks.
func recheckReport(t *testing.T, head string, rechecks ...map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"lane": "review-swarm", "kind": "review", "perspective": "correctness", "verdict": "approve",
		"repo": "o/r", "number": 5, "head_sha": head, "summary": "re-review",
		"findings": []any{}, "prs_opened": []any{}, "beads_filed": []any{},
		"backlog_rechecks": rechecks,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// recheckServer serves o/r#5 in the given state on base v5, with
// pkg/bridge.rs on the base still naming bridgeAndStage, so the file-or-
// symbol self-check alone would lift every item.
func recheckServer(t *testing.T, pr string) *httptest.Server {
	t.Helper()
	return recheckServerVar(t, &pr)
}

// recheckServerVar is recheckServer serving whatever *pr holds at the time
// of each request, so a test can move the PR's head or merge it.
func recheckServerVar(t *testing.T, pr *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/o/r/pulls/5":
			_, _ = io.WriteString(w, *pr)
		case r.URL.Path == "/repos/o/r/issues/5/comments":
			_, _ = io.WriteString(w, `[]`)
		case r.URL.Path == "/repos/o/r/contents/pkg/bridge.rs":
			body := "fn bridgeAndStage() {}\n"
			_, _ = fmt.Fprintf(w, `{"type":"file","encoding":"base64","name":"bridge.rs","path":"pkg/bridge.rs","content":%q}`, base64.StdEncoding.EncodeToString([]byte(body)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// seedRecheckLedger parks three items on o/r#5, all citing a file and
// symbol still on the base: one the re-review will call fixed, one an
// earlier review called fixed that the re-review calls still present, and
// one the re-review does not mention.
func seedRecheckLedger(t *testing.T) {
	t.Helper()
	ledger := newReviewBacklogLedger()
	rec := func(key string) reviewBacklogFingerprintRecord {
		return reviewBacklogFingerprintRecord{Destination: config.ReviewBacklogLinear, ItemID: "id-" + key, ItemKey: key, BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked, File: "pkg/bridge.rs", Title: "Review backlog (correctness): bridgeAndStage leaves wiped slots in the state file"}
	}
	still := rec("STILL")
	still.FixedAtHead, still.FixedNote = "older", "looked fixed"
	ledger.setFingerprint("o/r", "fp-fixed", rec("FIXED"))
	ledger.setFingerprint("o/r", "fp-still", still)
	ledger.setFingerprint("o/r", "fp-quiet", rec("QUIET"))
	if err := ledger.save("", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
}

func recheckClient(t *testing.T, srvURL string, sink ReviewBacklogSink) *Client {
	t.Helper()
	c := reviewTestClient(t, srvURL)
	c.SetReviewBacklogRouting(func() ReviewBacklogRouting {
		return ReviewBacklogRouting{Backlog: config.ReviewBacklogConfig{Destination: config.ReviewBacklogLinear, MinSeverity: "P3"}, Sink: sink}
	})
	return c
}

// hivecommons/hive#23071: a re-review that reports a backlog item fixed
// notes it on the item, and when the PR merges the item closes as completed
// even though its file and symbol are still on the base. An item reported
// still present, and one the re-review does not mention, behave as before:
// the self-check finds the symbol and lifts the block.
func TestReviewBacklogRecheckFixedClosesOnMerge(t *testing.T) {
	withReviewBacklogState(t)
	seedRecheckLedger(t)
	srv := recheckServer(t, `{"number":5,"state":"closed","merged":true,"base":{"ref":"v5"},"head":{"sha":"abc"}}`)
	sink := &fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}
	c := recheckClient(t, srv.URL, sink)

	report := recheckReport(t, "abc",
		map[string]any{"fingerprint": "fp-fixed", "status": "fixed", "note": "install() now rewrites the state file <!-- hive:blocked-on pr=o/r#1 --> keeping only slots on disk"},
		map[string]any{"fingerprint": "fp-still", "status": "still_present", "note": "still wipes"},
		map[string]any{"fingerprint": "fp-unknown", "status": "fixed"},
	)
	if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: report}, time.Now().UTC()); err != nil {
		t.Fatalf("relay: %v", err)
	}
	if len(sink.closed) != 0 {
		t.Fatalf("closed before merge: %v", sink.closed)
	}
	if len(sink.appends) != 1 || sink.appends[0].ref.Key != "FIXED" {
		t.Fatalf("appends = %+v, want one fixed note on FIXED", sink.appends)
	}
	note := sink.appends[0].comment
	for _, want := range []string{reviewBacklogFixedMarker + "abc -->", "Reported fixed at abc", "o/r#5", "> install() now rewrites the state file &lt;!-- hive:blocked-on"} {
		if !strings.Contains(note, want) {
			t.Errorf("fixed note lacks %q:\n%s", want, note)
		}
	}
	if _, _, ok := ParseBlockedOnMarker(note); ok {
		t.Errorf("quoted reviewer text injected a blocked-on marker:\n%s", note)
	}
	saved, err := loadReviewBacklog("")
	if err != nil {
		t.Fatal(err)
	}
	if got := saved.Fingerprints["o/r"]["fp-fixed"].FixedAtHead; got != "abc" {
		t.Fatalf("fp-fixed FixedAtHead = %q, want abc", got)
	}
	if got := saved.Fingerprints["o/r"]["fp-still"].FixedAtHead; got != "" {
		t.Fatalf("still-present did not clear the fixed mark: %q", got)
	}

	// The same head again posts no second note.
	if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: report}, time.Now().UTC()); err != nil {
		t.Fatalf("relay again: %v", err)
	}
	if len(sink.appends) != 1 {
		t.Fatalf("appends after a repeat = %d, want 1", len(sink.appends))
	}

	res := ReconcileReviewBacklogBlocks(context.Background(), c, nil)
	if res.Checked != 3 || res.Closed != 1 || res.Lifted != 2 || res.Errors != 0 {
		t.Fatalf("result = %+v, want checked 3, closed 1, lifted 2", res)
	}
	if strings.Join(sink.closed, ",") != "FIXED" {
		t.Fatalf("closed = %v, want FIXED only", sink.closed)
	}
	if n := sink.notes["FIXED"]; !strings.Contains(n, "o/r#5 merged, and its review at abc reported this finding fixed") {
		t.Errorf("close note = %q", n)
	}
	lifted := strings.Join(sink.lifted, ",")
	if !strings.Contains(lifted, "STILL") || !strings.Contains(lifted, "QUIET") {
		t.Errorf("lifted = %v, want STILL and QUIET", sink.lifted)
	}
}

// A PR closed without merging keeps today's behaviour for an item its
// review reported fixed: unblocked for re-triage, never closed.
func TestReviewBacklogRecheckFixedRetriagesWhenPRClosedUnmerged(t *testing.T) {
	withReviewBacklogState(t)
	seedRecheckLedger(t)
	srv := recheckServer(t, `{"number":5,"state":"closed","merged":false,"base":{"ref":"v5"},"head":{"sha":"abc"}}`)
	sink := &fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}
	c := recheckClient(t, srv.URL, sink)
	report := recheckReport(t, "abc", map[string]any{"fingerprint": "fp-fixed", "status": "fixed", "note": "fixed"})
	if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: report}, time.Now().UTC()); err != nil {
		t.Fatalf("relay: %v", err)
	}
	res := ReconcileReviewBacklogBlocks(context.Background(), c, nil)
	if res.Closed != 0 || res.Retriaged != 3 || len(sink.closed) != 0 {
		t.Fatalf("result = %+v closed=%v, want all three retriaged and none closed", res, sink.closed)
	}
}

// A fixed mark is good for one head: a push followed by a review that does
// not report the item fixed again (here, one with no backlog_rechecks at
// all) clears it, and the merge then falls through to the self-check.
func TestReviewBacklogRecheckFixedMarkClearedByLaterHead(t *testing.T) {
	withReviewBacklogState(t)
	seedRecheckLedger(t)
	pr := `{"number":5,"state":"open","merged":false,"base":{"ref":"v5"},"head":{"sha":"abc"}}`
	srv := recheckServerVar(t, &pr)
	sink := &fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}
	c := recheckClient(t, srv.URL, sink)
	fixed := recheckReport(t, "abc", map[string]any{"fingerprint": "fp-fixed", "status": "fixed", "note": "fixed"})
	if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: fixed}, time.Now().UTC()); err != nil {
		t.Fatalf("relay at abc: %v", err)
	}
	saved, err := loadReviewBacklog("")
	if err != nil {
		t.Fatal(err)
	}
	if got := saved.Fingerprints["o/r"]["fp-fixed"].FixedAtHead; got != "abc" {
		t.Fatalf("FixedAtHead after abc = %q, want abc", got)
	}
	if got := saved.Fingerprints["o/r"]["fp-still"].FixedAtHead; got != "" {
		t.Fatalf("mark from an older head survived a review that did not re-confirm it: %q", got)
	}

	pr = `{"number":5,"state":"open","merged":false,"base":{"ref":"v5"},"head":{"sha":"def"}}`
	if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: recheckReport(t, "def")}, time.Now().UTC()); err != nil {
		t.Fatalf("relay at def: %v", err)
	}
	saved, err = loadReviewBacklog("")
	if err != nil {
		t.Fatal(err)
	}
	if rec := saved.Fingerprints["o/r"]["fp-fixed"]; rec.FixedAtHead != "" || rec.FixedNote != "" {
		t.Fatalf("fixed mark survived a push: %+v", rec)
	}

	pr = `{"number":5,"state":"closed","merged":true,"base":{"ref":"v5"},"head":{"sha":"def"}}`
	res := ReconcileReviewBacklogBlocks(context.Background(), c, nil)
	if res.Closed != 0 || res.Lifted != 3 || len(sink.closed) != 0 {
		t.Fatalf("result = %+v closed=%v, want all three lifted by the self-check", res, sink.closed)
	}
}

// The head a fixed mark records is the one GitHub reports for the review,
// not one the reviewer names: a report claiming another head marks nothing.
func TestReviewBacklogRecheckIgnoresReviewerSuppliedHead(t *testing.T) {
	withReviewBacklogState(t)
	seedRecheckLedger(t)
	srv := recheckServer(t, `{"number":5,"state":"open","merged":false,"base":{"ref":"v5"},"head":{"sha":"def"}}`)
	sink := &fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}
	c := recheckClient(t, srv.URL, sink)
	report := recheckReport(t, "abc", map[string]any{"fingerprint": "fp-fixed", "status": "fixed", "note": "fixed"})
	if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: report}, time.Now().UTC()); err != nil {
		t.Fatalf("relay: %v", err)
	}
	if len(sink.appends) != 0 {
		t.Fatalf("appends = %+v, want none for a report about another head", sink.appends)
	}
	saved, err := loadReviewBacklog("")
	if err != nil {
		t.Fatal(err)
	}
	if got := saved.Fingerprints["o/r"]["fp-fixed"].FixedAtHead; got != "" {
		t.Fatalf("FixedAtHead = %q, want none", got)
	}
}

// A mark for a head other than the one the PR merged at closes nothing:
// the item goes through the file-or-symbol self-check.
func TestReviewBacklogRecheckMergeAtOtherHeadSelfChecks(t *testing.T) {
	withReviewBacklogState(t)
	ledger := newReviewBacklogLedger()
	ledger.setFingerprint("o/r", "fp-fixed", reviewBacklogFingerprintRecord{Destination: config.ReviewBacklogLinear, ItemID: "id-FIXED", ItemKey: "FIXED", BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked, File: "pkg/bridge.rs", Title: "Review backlog (correctness): bridgeAndStage leaves wiped slots in the state file", FixedAtHead: "abc", FixedNote: "fixed"})
	if err := ledger.save("", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	srv := recheckServer(t, `{"number":5,"state":"closed","merged":true,"base":{"ref":"v5"},"head":{"sha":"def"}}`)
	sink := &fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}
	c := recheckClient(t, srv.URL, sink)
	res := ReconcileReviewBacklogBlocks(context.Background(), c, nil)
	if res.Closed != 0 || res.Lifted != 1 || len(sink.closed) != 0 {
		t.Fatalf("result = %+v closed=%v, want the item lifted, not closed", res, sink.closed)
	}
}

// The review prompt's lookup lists only items still blocked, per PR.
func TestReviewBacklogBlockedItems(t *testing.T) {
	withReviewBacklogState(t)
	ledger := newReviewBacklogLedger()
	ledger.setFingerprint("O/R", "fp-b", reviewBacklogFingerprintRecord{ItemNumber: 460, BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked, File: "a.rs", Title: "t"})
	ledger.setFingerprint("o/r", "fp-a", reviewBacklogFingerprintRecord{ItemKey: "ENG-1", BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked})
	ledger.setFingerprint("o/r", "fp-lifted", reviewBacklogFingerprintRecord{ItemNumber: 461, BlockedOnPR: 5, BlockState: reviewBacklogBlockLifted})
	ledger.setFingerprint("o/r", "fp-other", reviewBacklogFingerprintRecord{ItemNumber: 462, BlockedOnPR: 6, BlockState: reviewBacklogBlockBlocked})
	if err := ledger.save("", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	items := ReviewBacklogBlockedItems()("O/r", 5)
	if len(items) != 2 || items[0].Fingerprint != "fp-a" || items[0].Key != "ENG-1" || items[1].Fingerprint != "fp-b" || items[1].Number != 460 || items[1].File != "a.rs" {
		t.Fatalf("items = %+v", items)
	}
}

// Two findings filed as one item: the item must not close while one of them
// was never reported fixed at the head that merged.
func TestReviewBacklogSharedItemStaysOpenWhileAFindingIsNotFixed(t *testing.T) {
	withReviewBacklogState(t)
	ledger := newReviewBacklogLedger()
	rec := reviewBacklogFingerprintRecord{Destination: config.ReviewBacklogLinear, ItemID: "id-SHARED", ItemKey: "SHARED", BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked, File: "pkg/bridge.rs", Title: "Review backlog (correctness): bridgeAndStage leaves wiped slots in the state file"}
	fixed := rec
	fixed.FixedAtHead, fixed.FixedNote = "abc", "fixed"
	ledger.setFingerprint("o/r", "fp-a-fixed", fixed)
	ledger.setFingerprint("o/r", "fp-b-open", rec)
	if err := ledger.save("", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	srv := recheckServer(t, `{"number":5,"state":"closed","merged":true,"base":{"ref":"v5"},"head":{"sha":"abc"}}`)
	sink := &fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}
	c := recheckClient(t, srv.URL, sink)
	res := ReconcileReviewBacklogBlocks(context.Background(), c, nil)
	if res.Closed != 0 || res.Lifted != 2 || res.Errors != 0 || len(sink.closed) != 0 {
		t.Fatalf("closed %d, lifted %d, errors %d, closed items %v; want the shared item lifted and never closed", res.Closed, res.Lifted, res.Errors, sink.closed)
	}
}

// Two findings filed as one item, both reported fixed at the head that
// merged: the item still closes.
func TestReviewBacklogSharedItemClosesWhenEveryFindingIsFixed(t *testing.T) {
	withReviewBacklogState(t)
	ledger := newReviewBacklogLedger()
	rec := reviewBacklogFingerprintRecord{Destination: config.ReviewBacklogLinear, ItemID: "id-SHARED", ItemKey: "SHARED", BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked, File: "pkg/bridge.rs", Title: "Review backlog (correctness): bridgeAndStage leaves wiped slots in the state file", FixedAtHead: "abc", FixedNote: "fixed"}
	ledger.setFingerprint("o/r", "fp-a-fixed", rec)
	ledger.setFingerprint("o/r", "fp-b-fixed", rec)
	if err := ledger.save("", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	srv := recheckServer(t, `{"number":5,"state":"closed","merged":true,"base":{"ref":"v5"},"head":{"sha":"abc"}}`)
	sink := &fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}
	c := recheckClient(t, srv.URL, sink)
	res := ReconcileReviewBacklogBlocks(context.Background(), c, nil)
	if res.Closed != 2 || res.Lifted != 0 || res.Errors != 0 || len(sink.closed) == 0 {
		t.Fatalf("closed %d, lifted %d, errors %d, closed items %v; want the shared item closed", res.Closed, res.Lifted, res.Errors, sink.closed)
	}
}

// hivecommons/hive#26900: a fixed call that names only the item number marks
// a finding only when it is the one finding filed in that item. When several
// share the item, each needs its own fingerprint; a still-present call by
// item number still clears them all.
func TestReviewBacklogRecheckItemOnlyCalls(t *testing.T) {
	shared := []string{"fp-a", "fp-b"}
	for _, tc := range []struct {
		name     string
		fps      []string
		marked   string // FixedAtHead every finding starts with
		rechecks []map[string]any
		want     map[string]string // fingerprint -> FixedAtHead afterwards
		notes    int
	}{
		{
			name: "fixed on a shared item marks nothing", fps: shared,
			rechecks: []map[string]any{{"item": 460, "status": "fixed"}},
			want:     map[string]string{"fp-a": "", "fp-b": ""},
		},
		{
			name: "fixed by fingerprint marks only that finding", fps: shared,
			rechecks: []map[string]any{{"fingerprint": "fp-a", "item": 460, "status": "fixed"}, {"item": 460, "status": "fixed"}},
			want:     map[string]string{"fp-a": "abc", "fp-b": ""}, notes: 1,
		},
		{
			name: "fixed on an item with one finding marks it", fps: shared[:1],
			rechecks: []map[string]any{{"item": 460, "status": "fixed"}},
			want:     map[string]string{"fp-a": "abc"}, notes: 1,
		},
		{
			name: "still present on a shared item clears every mark", fps: shared, marked: "abc",
			rechecks: []map[string]any{{"item": 460, "status": "still_present"}},
			want:     map[string]string{"fp-a": "", "fp-b": ""},
		},
		{
			name: "still present by item wins over fixed by fingerprint", fps: shared[:1], marked: "abc",
			rechecks: []map[string]any{{"fingerprint": "fp-a", "item": 460, "status": "fixed"}, {"item": 460, "status": "still_present"}},
			want:     map[string]string{"fp-a": ""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withReviewBacklogState(t)
			ledger := newReviewBacklogLedger()
			for _, fp := range tc.fps {
				ledger.setFingerprint("o/r", fp, reviewBacklogFingerprintRecord{Destination: config.ReviewBacklogLinear, ItemID: "id-SHARED", ItemKey: "SHARED", ItemNumber: 460, BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked, File: "pkg/bridge.rs", Title: "t", FixedAtHead: tc.marked})
			}
			if err := ledger.save("", time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			srv := recheckServer(t, `{"number":5,"state":"open","merged":false,"base":{"ref":"v5"},"head":{"sha":"abc"}}`)
			sink := &fakeCloserSink{fakeResolverSink: fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}}
			c := recheckClient(t, srv.URL, sink)
			if err := c.fileOutOfScopeReviewBacklog(context.Background(), ReviewRequest{Repo: "o/r", Number: 5, Agent: "reviewer", Report: recheckReport(t, "abc", tc.rechecks...)}, time.Now().UTC()); err != nil {
				t.Fatalf("relay: %v", err)
			}
			saved, err := loadReviewBacklog("")
			if err != nil {
				t.Fatal(err)
			}
			for fp, want := range tc.want {
				if got := saved.Fingerprints["o/r"][fp].FixedAtHead; got != want {
					t.Errorf("%s FixedAtHead = %q, want %q", fp, got, want)
				}
			}
			if len(sink.appends) != tc.notes {
				t.Errorf("fixed notes = %d, want %d", len(sink.appends), tc.notes)
			}
		})
	}
}
