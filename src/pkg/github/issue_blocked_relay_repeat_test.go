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
)

// A worker marks its issue as waiting on an outside event with a recheck date,
// and its relay posts a second marker seconds later that repeats the same wait
// as an owner action, or as a follow-up issue. The worker's marker holds: the
// recheck date must still lift the block. A relay marker posted much later is
// a new wait and still wins.
func TestReconcileBlockedIssuesRelayRepeatKeepsOutsideEvent(t *testing.T) {
	oldWaits := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = oldWaits })
	now := time.Date(2026, 12, 26, 21, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })
	past := now.Add(-time.Hour)
	future := now.Add(24 * time.Hour)
	worker := time.Date(2026, 12, 26, 16, 36, 58, 0, time.UTC)
	const footer = "\n\n" + relayMarkerFooter
	relayOwner := BlockedOwnerMarker("waiting on the build run") + "\nWaiting on the build run" + footer
	relayFollowUp := "<!-- hive:blocked-on " + "issue=o/s#7 -->\nFiled for the change this issue needs there" + footer

	type comment struct {
		ID        int               `json:"id"`
		Body      string            `json:"body"`
		User      map[string]string `json:"user"`
		CreatedAt time.Time         `json:"created_at"`
	}
	// The worker's marker must count as a trusted author's: the client can
	// name its own accounts (appBotLogin below), so a known contributor's
	// markers are the ones that survive the outside-event trust check.
	byWorker := func(body string, at time.Time) comment {
		return comment{ID: 1, Body: body, User: map[string]string{"login": "worker"}, CreatedAt: at}
	}
	comments := map[string][]comment{
		"/repos/o/r/issues/95/comments": {
			byWorker(BlockedOutsideEventMarker("the build run", past)+"\nSummary", worker),
			{2, relayOwner, nil, worker.Add(17 * time.Second)},
		},
		"/repos/o/r/issues/96/comments": {
			byWorker(BlockedOutsideEventMarker("the build run", future)+"\nSummary", worker),
			{2, relayFollowUp, nil, worker.Add(24 * time.Second)},
		},
		"/repos/o/r/issues/97/comments": {
			byWorker(BlockedOutsideEventMarker("the build run", past)+"\nSummary", worker.Add(-3*time.Hour)),
			{2, relayOwner, nil, worker},
		},
	}
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/o/s/issues/7":
			_, _ = io.WriteString(w, `{"number":7,"state":"open"}`)
		case r.Method == "GET" && r.URL.Path == "/repos/o/r/labels/hold":
			_, _ = io.WriteString(w, `{"name":"hold"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode(comments[r.URL.Path])
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/timeline"):
			// The move reads who applied `blocked` before it claims the
			// label is the hive's: the relay applied this one.
			_, _ = io.WriteString(w, `[{"event":"labeled","created_at":"2026-12-26T17:00:00Z","label":{"name":"blocked"},"actor":{"login":"`+testBot+`","type":"Bot"}}]`)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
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
	// The worker's markers count now that the client can name its own
	// accounts: a relay worker is a contributor the embedder knows.
	c.SetParkTextContributor(func(login string) bool { return login == "worker" })
	var issues []RepoWorkIssue
	for _, n := range []int{95, 96, 97} {
		issues = append(issues, RepoWorkIssue{Repo: "o/r", Number: n, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: "blocked"})
	}
	ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: issues}}}, nil)

	mu.Lock()
	joined := strings.Join(calls, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "DELETE /repos/o/r/issues/95/labels/blocked") {
		t.Errorf("issue 95 was not lifted on the worker's recheck date: the relay's repeat hid it")
	}
	if got, want := blockedReasonRead(c, "o/r", 96, ""), "blocked outside-event: the build run (the hive checks again on "+future.UTC().Format(time.DateOnly)+")"; got != want {
		t.Errorf("issue 96 reason = %q, want %q", got, want)
	}
	// Issue 97's relay marker is three hours newer and is a new wait: it was
	// not lifted as the worker's passed date, but moved onto the hold label
	// as the owner action it names (hivecommons/hive#29179).
	if !strings.Contains(joined, "DELETE /repos/o/r/issues/97/labels/blocked") || !strings.Contains(joined, "POST /repos/o/r/issues/97/labels") {
		t.Errorf("issue 97 was not moved onto the hold label for its newer owner-action wait:\n%s", joined)
	}
	if got, want := blockedReasonRead(c, "o/r", 97, ""), blockedOwnerFilterReason("waiting on the build run"); got != want {
		t.Errorf("issue 97 reason = %q, want %q", got, want)
	}
}

// relayMarkerFooter copies the footer bin/contributor-relay.js builds inline
// into the comments it posts itself. If the relay restyled its footer,
// relayRepeatsOutsideEvent would silently stop seeing the relay's repeats
// (#27305 would regress) while every Go test stayed green, so this pins the
// spelling against the relay's source.
func TestRelayMarkerFooterMatchesContributorRelay(t *testing.T) {
	relay, err := os.ReadFile("../../../bin/contributor-relay.js")
	if err != nil {
		t.Fatalf("read bin/contributor-relay.js: %v", err)
	}
	// Only the two marker comments matter (the follow-up-issue one and the
	// owner-action one); the relay puts the same footer on other texts too.
	_, fn, ok := strings.Cut(string(relay), "\nfunction postOwnerActionMarker(")
	if !ok {
		t.Fatal("bin/contributor-relay.js no longer has postOwnerActionMarker; point this test at the code that posts the relay's blocked-on markers")
	}
	fn, _, _ = strings.Cut(fn, "\n}\n")
	if got := strings.Count(fn, relayMarkerFooter); got != 2 {
		t.Fatalf("postOwnerActionMarker carries the footer %q %d times, want 2 (one per marker comment); restyle the relay's footer and relayMarkerFooter together", relayMarkerFooter, got)
	}
}

// The hive's own blocked-on comment for a pull request a blocked report only
// mentions, posted right after the worker's outside-event marker, is a repeat
// too: it must not replace the worker's wait or its recheck date
// (hivecommons/hive#28211).
func TestReconcileBlockedIssuesHiveVerdictCommentKeepsOutsideEvent(t *testing.T) {
	now := time.Date(2026, 12, 29, 21, 0, 0, 0, time.UTC)
	prev := blockedSweepNow
	blockedSweepNow = func() time.Time { return now }
	t.Cleanup(func() { blockedSweepNow = prev })
	worker := time.Date(2026, 12, 29, 17, 32, 47, 0, time.UTC)
	hiveComment := verdictBlockerMarkerComment("o/s", 7)

	type comment struct {
		ID        int       `json:"id"`
		Body      string    `json:"body"`
		CreatedAt time.Time `json:"created_at"`
	}
	comments := map[string][]comment{
		"/repos/o/r/issues/95/comments": {
			{1, BlockedOutsideEventMarker("the trigger", now.Add(-time.Hour)) + "\nSummary", worker},
			{2, hiveComment, worker.Add(14 * time.Second)},
		},
		"/repos/o/r/issues/96/comments": {
			{1, BlockedOutsideEventMarker("the trigger", now.Add(24*time.Hour)) + "\nSummary", worker},
			{2, hiveComment, worker.Add(14 * time.Second)},
		},
		"/repos/o/r/issues/97/comments": {
			{1, BlockedOutsideEventMarker("the trigger", now.Add(-time.Hour)) + "\nSummary", worker.Add(-3 * time.Hour)},
			{2, hiveComment, worker},
		},
	}
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/repos/o/s/issues/7":
			_, _ = io.WriteString(w, `{"number":7,"state":"open","pull_request":{}}`)
		case r.Method == "GET" && r.URL.Path == "/repos/o/s/pulls/7":
			// Open: only issue 97, whose hive comment is a new wait three
			// hours later, reads the pull request, and that wait holds the
			// block only while the pull request is open. A merged one would
			// settle the new wait and lift the block — the marker's own
			// promise — which is not what this scenario tells apart.
			_, _ = io.WriteString(w, `{"number":7,"state":"open"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode(comments[r.URL.Path])
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/repos/o/r/issues/"):
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"path":%q}`, r.URL.Path)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	var issues []RepoWorkIssue
	for _, n := range []int{95, 96, 97} {
		issues = append(issues, RepoWorkIssue{Repo: "o/r", Number: n, Labels: []string{"blocked"}, Bucket: workBucketFiltered, Reason: "blocked"})
	}
	ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: issues}}}, nil)

	mu.Lock()
	joined := strings.Join(calls, "\n")
	mu.Unlock()
	if !strings.Contains(joined, "DELETE /repos/o/r/issues/95/labels/blocked") {
		t.Errorf("issue 95 was not lifted on the worker's recheck date: the hive's comment hid it")
	}
	if got, want := blockedReasonRead(c, "o/r", 96, ""), "blocked outside-event: the trigger (the hive checks again on "+now.Add(24*time.Hour).UTC().Format(time.DateOnly)+")"; got != want {
		t.Errorf("issue 96 reason = %q, want %q", got, want)
	}
	if strings.Contains(joined, "DELETE /repos/o/r/issues/97/labels/blocked") {
		t.Errorf("issue 97 was lifted, but the hive's comment is three hours newer and is a new wait")
	}
}
