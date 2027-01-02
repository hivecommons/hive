package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBlockedOutsideEventMarkerRoundTrip(t *testing.T) {
	at := time.Date(2027, 6, 15, 0, 0, 0, 0, time.UTC)
	m := BlockedOutsideEventMarker("the first outside usage report", at)
	if m != `<!-- hive:blocked-on kind=outside-event reason="the first outside usage report" recheck="2027-06-15T00:00:00Z" -->` {
		t.Fatalf("marker = %q", m)
	}
	reason, recheck, ok := ParseBlockedOutsideEventMarker("text\n" + m)
	if !ok || reason != "the first outside usage report" || !recheck.Equal(at) {
		t.Fatalf("parse = %q, %v, %v", reason, recheck, ok)
	}
	// No reason, no recheck.
	if reason, recheck, ok := ParseBlockedOutsideEventMarker(BlockedOutsideEventMarker("", time.Time{})); !ok || reason != "" || !recheck.IsZero() {
		t.Fatalf("bare marker parse = %q, %v, %v", reason, recheck, ok)
	}
	// The attributes may be written in either order, and the recheck date
	// accepts the minute form the recheck-after marker also takes.
	swapped := `<!-- hive:blocked-on kind=outside-event recheck="2027-06-15T00:00Z" reason="an upstream change" -->`
	if reason, recheck, ok := ParseBlockedOutsideEventMarker(swapped); !ok || reason != "an upstream change" || !recheck.Equal(at) {
		t.Fatalf("swapped parse = %q, %v, %v", reason, recheck, ok)
	}
	// A reason that could close the comment or break the quoting is folded.
	if m := BlockedOutsideEventMarker("a \"b\" --> c\nd", time.Time{}); strings.Count(m, "-->") != 1 || strings.Contains(m, "\n") || strings.Count(m, `"`) != 2 {
		t.Fatalf("unsafe marker %q", m)
	}
	// An unparsable recheck date reads as none, not as a parse failure.
	if _, recheck, ok := ParseBlockedOutsideEventMarker(`<!-- hive:blocked-on kind=outside-event reason="x" recheck="soon" -->`); !ok || !recheck.IsZero() {
		t.Fatalf("bad recheck parse = %v, %v", recheck, ok)
	}
	// No other marker form matches it, and it is a blocked reason no other
	// reader takes.
	if _, _, ok := ParseBlockedOnMarker(m); ok {
		t.Fatal("outside-event marker read as a PR marker")
	}
	if _, _, ok := parseBlockedOnIssueMarker(m); ok {
		t.Fatal("outside-event marker read as an issue marker")
	}
	if _, ok := ParseBlockedOwnerMarker(m); ok {
		t.Fatal("outside-event marker read as an owner-action marker")
	}
	if _, ok := ParseBlockedArtifactMarker(m); ok {
		t.Fatal("outside-event marker read as an artifact marker")
	}
	reasonStr := blockedFilterReason(m)
	if !IsBlockedIssueReason(reasonStr) {
		t.Fatalf("reason %q is not a blocked reason", reasonStr)
	}
	if reasonStr != "blocked outside-event: the first outside usage report (the hive checks again on 2027-06-15)" {
		t.Fatalf("filtered reason = %q", reasonStr)
	}
	if _, _, _, ok := parseBlockedOnReason(reasonStr); ok {
		t.Fatalf("reason %q read as a PR or issue blocker", reasonStr)
	}
	if _, ok := ParseBlockedOwnerReason(reasonStr); ok {
		t.Fatalf("reason %q read as an owner action", reasonStr)
	}
	if _, ok := ParseBlockedArtifactReason(reasonStr); ok {
		t.Fatalf("reason %q read as an artifact wait", reasonStr)
	}
	if got, ok := ParseBlockedOutsideEventReason(reasonStr); !ok || got != "the first outside usage report (the hive checks again on 2027-06-15)" {
		t.Fatalf("reason round trip = %q, %v", got, ok)
	}
	if got, ok := ParseBlockedOutsideEventReason(blockedFilterReason(BlockedOutsideEventMarker("", time.Time{}))); !ok || got != "" {
		t.Fatalf("reasonless round trip = %q, %v", got, ok)
	}
	if _, ok := ParseBlockedOutsideEventReason("blocked"); ok {
		t.Fatal("bare blocked is not an outside event")
	}
}

// The marker's recheck attribute feeds the same deadline the sweep lifts a
// recheck-after block on, so an outside-event block is re-triaged on its
// own date; an explicit recheck-after marker still wins.
func TestBlockedRecheckReadsOutsideEventMarker(t *testing.T) {
	at := time.Date(2027, 6, 15, 0, 0, 0, 0, time.UTC)
	got, _ := blockedRecheck("body\n" + BlockedOutsideEventMarker("a date", at))
	if !got.Equal(at) {
		t.Fatalf("recheck = %v, want %v", got, at)
	}
	earlier := at.Add(-24 * time.Hour)
	got, _ = blockedRecheck("<!-- hive:recheck-after " + earlier.Format(time.RFC3339) + " -->\n" + BlockedOutsideEventMarker("a date", at))
	if !got.Equal(earlier) {
		t.Fatalf("recheck-after did not win: %v, want %v", got, earlier)
	}
	got, _ = blockedRecheck("no markers")
	if !got.IsZero() {
		t.Fatalf("recheck = %v, want zero", got)
	}
}

// A relay applies `blocked` through the hive bot, so the label's actor
// cannot tell it from a defect; its outside-event marker can. The
// marker-carrying wait is never lifted as marker-less and never turned into
// a needs-human ask: a pass that read the comments moves it onto the hold
// label (hivecommons/hive#29179), and the enumeration then reports the
// reason.
func TestReconcileBlockedIssuesOutsideEventSurvivesMarkerlessLift(t *testing.T) {
	oldWaits := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = oldWaits })
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/issues/90/comments":
			body, _ := json.Marshal("relay\n" + BlockedOutsideEventMarker("the first outside usage report", time.Time{}) + "\nBlocked: waiting on an outside event")
			_, _ = io.WriteString(w, `[{"id":1,"user":{"login":"`+testBot+`","type":"Bot"},"body":`+string(body)+`}]`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/timeline"):
			// The move reads who applied `blocked` before it claims the
			// label is the hive's: the relay applied this one.
			_, _ = io.WriteString(w, `[{"event":"labeled","created_at":"2026-10-22T10:00:00Z","label":{"name":"blocked"},"actor":{"login":"`+testBot+`","type":"Bot"}}]`)
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/labels/hold":
			_, _ = io.WriteString(w, `{"name":"hold"}`)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
			_, _ = io.WriteString(w, `{"id":9}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	result := &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{
		"o/r": {Issues: []RepoWorkIssue{
			// The marker is in a comment; the reason the enumeration
			// recorded is the bare label.
			{Repo: "o/r", Number: 90, Labels: []string{"blocked", "help wanted"}, Bucket: workBucketFiltered, Reason: "blocked"},
			// The marker in the body shows up as the filtered reason; its
			// comments were not read, so the wait stays blocked this pass.
			{Repo: "o/r", Number: 91, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: blockedFilterReason(BlockedOutsideEventMarker("an upstream CLI release", time.Time{}))},
		}},
	}}
	res := ReconcileBlockedIssues(context.Background(), c, result, nil)
	if res.Items != 2 || res.Unblocked != 0 || res.Stripped != 1 || res.Held != 1 || res.AskedHuman != 0 || res.Errors != 0 {
		t.Fatalf("result = %+v, want Items=2 Unblocked=0 Stripped=1 Held=1 AskedHuman=0 Errors=0", res)
	}
	mu.Lock()
	joined := strings.Join(calls, "\n")
	mu.Unlock()
	// The wait whose comments were read moved onto the hold label. The move
	// first read who applied `blocked` (the timeline) and only a
	// hive-applied label moves.
	for _, want := range []string{
		"GET /repos/o/r/issues/90/timeline",
		"GET /repos/o/r/labels/hold",
		"POST /repos/o/r/issues/90/labels",
		"DELETE /repos/o/r/issues/90/labels/blocked",
		"POST /repos/o/r/issues/90/comments",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing call %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "DELETE /repos/o/r/issues/91/labels/blocked") {
		t.Errorf("issue 91 whose comments were not read stayed blocked:\n%s", joined)
	}
	if !strings.Contains(joined, "DELETE /repos/o/r/issues/90/labels/help wanted") {
		t.Errorf("help wanted not stripped on the outside-event block:\n%s", joined)
	}
	if wait, ok := blockedWaitHoldRecordFor("o/r", 90); !ok || wait.Kind != BlockedKindOutsideEvent || wait.Reason != "the first outside usage report" {
		t.Fatalf("held wait record = %+v, ok=%v", wait, ok)
	}
	// The next enumeration reads the reason itself.
	want := "blocked outside-event: the first outside usage report"
	if got := blockedReasonRead(c, "o/r", 90, ""); got != want {
		t.Fatalf("enumeration reason = %q, want %q", got, want)
	}
	// The body's marker is read too.
	if got := blockedReasonRead(c, "o/r", 91, BlockedOutsideEventMarker("an upstream CLI release", time.Time{})); got != "blocked outside-event: an upstream CLI release" {
		t.Fatalf("body reason = %q", got)
	}
}

// An outside-event block with a recheck date is re-triaged on that date —
// the sweep lifts `blocked` with the deadline note once it passes, and moves
// it onto the hold label with the date as its recorded recheck before it does
// (hivecommons/hive#29179). A date that lives only in the comment marker
// counts too.
func TestReconcileBlockedIssuesOutsideEventRecheckAfter(t *testing.T) {
	oldWaits := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = oldWaits })
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })
	past := now.Add(-time.Hour)
	future := now.Add(24 * time.Hour)

	var mu sync.Mutex
	var calls []string
	comments := map[string][]string{
		"/repos/o/r/issues/93/comments": {"relay\n" + BlockedOutsideEventMarker("3 of 12 upstream issues closing", future)},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/labels/hold":
			_, _ = io.WriteString(w, `{"name":"hold"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/comments"):
			out := []map[string]any{}
			for i, b := range comments[r.URL.Path] {
				// The relay writes the marker and the hive's own notes
				// through its bot account, which the client trusts.
				out = append(out, map[string]any{"id": i + 1, "user": map[string]any{"login": testBot, "type": "Bot"}, "body": b})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/timeline"):
			// The move reads who applied `blocked` before it claims the
			// label is the hive's: the relay applied this one.
			_, _ = io.WriteString(w, `[{"event":"labeled","created_at":"2026-12-22T10:00:00Z","label":{"name":"blocked"},"actor":{"login":"`+testBot+`","type":"Bot"}}]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			comments[r.URL.Path] = append(comments[r.URL.Path], payload.Body)
			_, _ = io.WriteString(w, `{"id":9}`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/"):
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	result := &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{
		"o/r": {Issues: []RepoWorkIssue{
			// The recheck date is in the body's marker: the enumeration
			// recorded it on the row like a recheck-after deadline.
			{Repo: "o/r", Number: 92, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: blockedFilterReason(BlockedOutsideEventMarker("the first request for another architecture", past)), RecheckAfter: past},
			// The recheck date lives only in the comment marker.
			{Repo: "o/r", Number: 93, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: "blocked"},
		}},
	}}
	res := ReconcileBlockedIssues(context.Background(), c, result, nil)
	if res.Items != 2 || res.Unblocked != 1 || res.Stripped != 0 || res.Held != 1 || res.AskedHuman != 0 || res.Errors != 0 {
		t.Fatalf("result = %+v, want Items=2 Unblocked=1 Held=1 Errors=0", res)
	}
	mu.Lock()
	joined := strings.Join(calls, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "DELETE /repos/o/r/issues/92/labels/blocked") {
		t.Errorf("issue 92 not unblocked on its passed recheck date:\n%s", joined)
	}
	// The not-yet-due wait moved onto the hold label, its recheck recorded.
	// The move first read who applied `blocked` (the timeline) and only a
	// hive-applied label moves.
	for _, want := range []string{
		"GET /repos/o/r/issues/93/timeline",
		"POST /repos/o/r/issues/93/labels",
		"DELETE /repos/o/r/issues/93/labels/blocked",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing call %q in:\n%s", want, joined)
		}
	}
	if wait, ok := blockedWaitHoldRecordFor("o/r", 93); !ok || wait.Kind != BlockedKindOutsideEvent || !wait.Recheck.Equal(future) {
		t.Fatalf("held wait record = %+v, ok=%v", wait, ok)
	}
	note := comments["/repos/o/r/issues/92/comments"]
	if len(note) != 1 || !strings.Contains(note[0], "deadline "+past.Format(time.RFC3339)+" passed; re-triaging") {
		t.Errorf("issue 92 note = %q", note)
	}
	// The not-yet-due wait keeps its reason for the next enumeration.
	if got := blockedReasonRead(c, "o/r", 93, ""); got != "blocked outside-event: 3 of 12 upstream issues closing (the hive checks again on "+future.UTC().Format(time.DateOnly)+")" {
		t.Fatalf("enumeration reason = %q", got)
	}
}

// An issue whose newest marker changes kind waits for the newest kind only. A
// blocker an older blocked-on marker named is dropped too: the block would
// otherwise lift once it closed (hivecommons/hive#26816).
func TestReconcileBlockedIssuesMarkerKindTransitionForgetsOtherKind(t *testing.T) {
	oldWaits := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = oldWaits })
	comments := map[string][]string{
		// Owner-action first, outside-event newest.
		"/repos/o/r/issues/94/comments": {
			"relay\n" + BlockedOwnerMarker("a maintainer to decide the release cadence"),
			"relay\n" + BlockedOutsideEventMarker("the first outside usage report", time.Time{}),
		},
		// Outside-event first, owner-action newest.
		"/repos/o/r/issues/95/comments": {
			"relay\n" + BlockedOutsideEventMarker("an upstream CLI release", time.Time{}),
			"relay\n" + BlockedOwnerMarker("the owner to rotate the token"),
		},
		// Outside-event first, artifact newest.
		"/repos/o/r/issues/96/comments": {
			"relay\n" + BlockedOutsideEventMarker("an upstream CLI release", time.Time{}),
			"relay\n" + BlockedArtifactMarker("release-notes"),
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/comments"):
			out := []map[string]any{}
			for i, b := range comments[r.URL.Path] {
				out = append(out, map[string]any{"id": i + 1, "body": b})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/timeline"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "GET" && r.URL.Path == "/repos/other/actions/pulls/697":
			_, _ = io.WriteString(w, `{"number":697,"state":"closed","merged":true}`)
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/labels/hold":
			_, _ = io.WriteString(w, `{"name":"hold"}`)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
			_, _ = io.WriteString(w, `{"id":9}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	for _, n := range []int{94, 95, 96} {
		noteBlockedOnSeen("o/r", n, "other/actions", 697)
		t.Cleanup(func() { forgetBlockedOnSeen("o/r", n) })
	}
	// The rows were listed while an older marker's blocker, merged since, was
	// still the newest.
	const staleReason = "blocked on other/actions#697"
	result := &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{
		"o/r": {Issues: []RepoWorkIssue{
			{Repo: "o/r", Number: 94, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: staleReason},
			{Repo: "o/r", Number: 95, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: staleReason},
			{Repo: "o/r", Number: 96, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: staleReason},
		}},
	}}
	if res := ReconcileBlockedIssues(context.Background(), c, result, nil); res.Unblocked != 0 || res.Errors != 0 {
		t.Errorf("result = %+v, want nothing lifted: no newest marker names the merged blocker", res)
	}

	if got, want := blockedReasonRead(c, "o/r", 94, ""), "blocked outside-event: the first outside usage report"; got != want {
		t.Errorf("owner→outside reason = %q, want %q", got, want)
	}
	if got, want := blockedReasonRead(c, "o/r", 95, ""), blockedOwnerFilterReason("the owner to rotate the token"); got != want {
		t.Errorf("outside→owner reason = %q, want %q", got, want)
	}
	if got, want := blockedReasonRead(c, "o/r", 96, ""), blockedArtifactReasonPrefix+"release-notes"; got != want {
		t.Errorf("outside→artifact reason = %q, want %q", got, want)
	}
}
