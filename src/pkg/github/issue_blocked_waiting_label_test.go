package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/writeback"
)

// waitingLabelFake serves repo o/r to the blocked sweep: its issues with
// their labels, bodies and comments, the PRs they wait on, and the label
// endpoints, recording every call.
type waitingLabelFake struct {
	mu       sync.Mutex
	author   string
	blockBy  string // the actor of the newest labeled event of `blocked`
	bodies   map[int]string
	labels   map[int][]string
	comments map[int]string
	prs      map[int]string
	created  []map[string]string
	calls    []string
}

func newWaitingLabelFake(t *testing.T) (*waitingLabelFake, *httptest.Server) {
	t.Helper()
	f := &waitingLabelFake{author: "alice", blockBy: testBot, bodies: map[int]string{}, labels: map[int][]string{}, comments: map[int]string{}, prs: map[int]string{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

// issue adds an open issue; the cleanup forgets the markers the sweep
// remembers across passes.
func (f *waitingLabelFake) issue(t *testing.T, n int, body string, labels ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies[n] = body
	f.labels[n] = labels
	t.Cleanup(func() { forgetBlockedOnSeen("o/r", n) })
}

func (f *waitingLabelFake) wire(n int) map[string]any {
	labels := []map[string]string{}
	for _, l := range f.labels[n] {
		labels = append(labels, map[string]string{"name": l})
	}
	return map[string]any{"number": n, "state": "open", "body": f.bodies[n], "labels": labels, "user": map[string]string{"login": f.author}}
}

func (f *waitingLabelFake) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	notFound := func() {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	}
	if r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues" {
		var nums []int
		for n, labels := range f.labels {
			if issueHasLabel(labels, BlockedLabel) {
				nums = append(nums, n)
			}
		}
		sort.Ints(nums)
		out := []map[string]any{}
		for _, n := range nums {
			out = append(out, f.wire(n))
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/repos/o/r/pulls/"); ok && r.Method == http.MethodGet {
		n, _ := strconv.Atoi(rest)
		if pr, ok := f.prs[n]; ok {
			_, _ = w.Write([]byte(pr))
			return
		}
		notFound()
		return
	}
	if strings.HasPrefix(r.URL.Path, "/repos/o/r/labels/") && r.Method == http.MethodGet {
		notFound()
		return
	}
	if r.URL.Path == "/repos/o/r/labels" && r.Method == http.MethodPost {
		var label map[string]string
		_ = json.NewDecoder(r.Body).Decode(&label)
		f.created = append(f.created, label)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(label)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/repos/o/r/issues/")
	if !ok {
		notFound()
		return
	}
	num, sub, _ := strings.Cut(rest, "/")
	n, err := strconv.Atoi(num)
	if err != nil {
		notFound()
		return
	}
	if _, known := f.labels[n]; !known {
		notFound()
		return
	}
	switch {
	case sub == "" && r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(f.wire(n))
	case sub == "comments" && r.Method == http.MethodGet:
		body := f.comments[n]
		if body == "" {
			body = `[]`
		}
		_, _ = w.Write([]byte(body))
	case sub == "comments" && r.Method == http.MethodPost:
		_, _ = w.Write([]byte(`{"id":1}`))
	case sub == "timeline" && r.Method == http.MethodGet:
		// The newest labeled event of `blocked` names blockBy: the
		// wait-hold move reads it before it claims the label is the
		// hive's.
		_ = json.NewEncoder(w).Encode([]map[string]any{{"event": "labeled", "created_at": "2026-12-20T10:00:00Z", "label": map[string]string{"name": BlockedLabel}, "actor": map[string]string{"login": f.blockBy, "type": "Bot"}}})
	case sub == "labels" && r.Method == http.MethodPost:
		var add []string
		_ = json.NewDecoder(r.Body).Decode(&add)
		for _, l := range add {
			if !issueHasLabel(f.labels[n], l) {
				f.labels[n] = append(f.labels[n], l)
			}
		}
		_ = json.NewEncoder(w).Encode(f.wire(n)["labels"])
	case strings.HasPrefix(sub, "labels/") && r.Method == http.MethodDelete:
		name := strings.TrimPrefix(sub, "labels/")
		if un, err := url.PathUnescape(name); err == nil {
			name = un
		}
		kept := []string{}
		for _, l := range f.labels[n] {
			if !strings.EqualFold(l, name) {
				kept = append(kept, l)
			}
		}
		f.labels[n] = kept
		_, _ = w.Write([]byte(`[]`))
	default:
		notFound()
	}
}

func (f *waitingLabelFake) has(n int, label string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return issueHasLabel(f.labels[n], label)
}

func (f *waitingLabelFake) count(call string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (f *waitingLabelFake) callLog() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func (f *waitingLabelFake) createdLabels() []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]string(nil), f.created...)
}

func (f *waitingLabelFake) labelsOf(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.labels[n]...)
}

func (f *waitingLabelFake) setComments(n int, wire string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.comments[n] = wire
}

func (f *waitingLabelFake) setPR(n int, wire string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prs[n] = wire
}

func sweepWaitingLabel(t *testing.T, c *Client) {
	t.Helper()
	if _, err := c.SweepBlockedIssues(context.Background(), BlockedSweepOptions{Repos: []string{"o/r"}}); err != nil {
		t.Fatalf("SweepBlockedIssues: %v", err)
	}
}

// hivecommons/hive#23076: while `blocked` waits on one open PR alone, the
// issue carries hive/waiting-on-pr; the label is created once with its
// definition, added once, and comes off with `blocked` when the PR merges.
func TestBlockedSweepWaitingOnPRLabelFollowsTheOpenPR(t *testing.T) {
	f, srv := newWaitingLabelFake(t)
	f.issue(t, 10, BlockedOnMarker("o/r", 5)+"\nWaits on #5.", BlockedLabel)
	f.setPR(5, `{"number":5,"state":"open"}`)
	c := testClient(t, srv.URL)

	sweepWaitingLabel(t, c)
	if !f.has(10, WaitingOnPRLabel) {
		t.Fatalf("open PR: %s not added; calls:\n%s", WaitingOnPRLabel, f.callLog())
	}
	if created := f.createdLabels(); len(created) != 1 || created[0]["name"] != WaitingOnPRLabel || created[0]["color"] != WaitingOnPRLabelColor || created[0]["description"] != WaitingOnPRLabelDescription {
		t.Fatalf("label created as %v, want %s with its colour and description", created, WaitingOnPRLabel)
	}

	sweepWaitingLabel(t, c)
	if got := f.count("POST /repos/o/r/issues/10/labels"); got != 1 {
		t.Errorf("label added %d times over two passes, want once", got)
	}
	if got := f.count("POST /repos/o/r/labels"); got != 1 {
		t.Errorf("label created %d times over two passes, want once", got)
	}

	f.setPR(5, `{"number":5,"state":"closed","merged":true}`)
	sweepWaitingLabel(t, c)
	if f.has(10, BlockedLabel) || f.has(10, WaitingOnPRLabel) {
		t.Fatalf("merged PR: labels = %v, want blocked and %s gone", f.labelsOf(10), WaitingOnPRLabel)
	}
}

// A body-only marker records its blocker the way a comment marker does: the
// merge gate reads BlockedOnSeenReason, and a blocker the sweep took only
// from the body was never recorded, so the PR it names stayed held for the
// issue waiting on it. An owner-action comment still records nothing.
func TestBlockedSweepBodyMarkerRecordsItsBlocker(t *testing.T) {
	oldWaits := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = oldWaits })
	f, srv := newWaitingLabelFake(t)
	f.issue(t, 16, BlockedOnMarker("o/r", 5)+"\nWaits on #5.", BlockedLabel)
	f.issue(t, 17, BlockedOnMarker("o/r", 5)+"\nWaits on #5.", BlockedLabel)
	f.setComments(17, `[{"id":1,"body":`+strconv.Quote(BlockedOwnerMarker("an admin must install the app"))+`}]`)
	f.setPR(5, `{"number":5,"state":"open"}`)
	c := testClient(t, srv.URL)

	sweepWaitingLabel(t, c)
	if got, want := BlockedOnSeenReason("o/r", 16), "blocked on o/r#5"; got != want {
		t.Fatalf("body marker: BlockedOnSeenReason = %q, want %q", got, want)
	}
	if got := BlockedOnSeenReason("o/r", 17); got != "" {
		t.Fatalf("owner-action comment: BlockedOnSeenReason = %q, want none", got)
	}
}

// The label says nobody needs to act, so it is never on an issue that also
// asks a person, waits on an owner step, or waits on an issue; a pass that
// finds one of those takes a stale label off.
func TestBlockedSweepWaitingOnPRLabelOnlyForAnOpenPRAlone(t *testing.T) {
	oldWaits := HoldSourcesPath
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { HoldSourcesPath = oldWaits })
	f, srv := newWaitingLabelFake(t)
	marker := BlockedOnMarker("o/r", 5) + "\nWaits on #5."
	f.issue(t, 11, marker, BlockedLabel, issueNeedsHumanLabel)
	f.issue(t, 12, marker, BlockedLabel, NeedsDecisionStageLabel)
	f.issue(t, 13, marker, BlockedLabel, WaitingOnPRLabel, issueNeedsHumanLabel)
	f.issue(t, 14, blockedOnIssueMarker("o/r", 6)+"\nWaits on #6.", BlockedLabel, WaitingOnPRLabel)
	f.issue(t, 15, marker, BlockedLabel, WaitingOnPRLabel)
	f.setComments(15, `[{"id":1,"body":`+strconv.Quote(BlockedOwnerMarker("an admin must install the app"))+`}]`)
	f.issue(t, 6, "the blocker")
	f.setPR(5, `{"number":5,"state":"open"}`)
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot

	sweepWaitingLabel(t, c)
	for _, n := range []int{11, 12, 13, 14} {
		if f.has(n, WaitingOnPRLabel) {
			t.Errorf("#%d carries %s; calls:\n%s", n, WaitingOnPRLabel, f.callLog())
		}
		if !f.has(n, BlockedLabel) {
			t.Errorf("#%d lost blocked", n)
		}
	}
	// #15's newest marker is an owner action: the wait moved onto the hold
	// label (hivecommons/hive#29179), so `blocked` — and with it the stale
	// waiting-on-pr label — is gone.
	if f.has(15, WaitingOnPRLabel) || f.has(15, BlockedLabel) || !f.has(15, "hold") {
		t.Errorf("#15 labels = %v, want hold alone; calls:\n%s", f.labelsOf(15), f.callLog())
	}
	for _, n := range []int{11, 12} {
		if got := f.count("POST /repos/o/r/issues/" + strconv.Itoa(n) + "/labels"); got != 0 {
			t.Errorf("#%d: %d label adds, want none", n, got)
		}
	}
}

// Every label write asks the write-back gate as a stage-label write: the
// hive's own issue gets it, a person's issue nobody opted in does not, and
// a paused repo gets neither an add nor a removal.
func TestBlockedSweepWaitingOnPRLabelAsksTheGate(t *testing.T) {
	cases := []struct {
		name     string
		author   string
		paused   bool
		wantSync bool
	}{
		{name: "hive-authored", author: testBot, wantSync: true},
		{name: "person-authored, not opted in", author: "alice"},
		{name: "paused", author: testBot, paused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, srv := newWaitingLabelFake(t)
			f.mu.Lock()
			f.author = tc.author
			f.mu.Unlock()
			marker := BlockedOnMarker("o/r", 5) + "\nWaits on #5."
			f.issue(t, 20, marker, BlockedLabel)
			f.issue(t, 21, marker, BlockedLabel, WaitingOnPRLabel, issueNeedsHumanLabel)
			f.setPR(5, `{"number":5,"state":"open"}`)
			c := testClient(t, srv.URL)
			c.appBotLogin = testBot
			c.SetWritebackGate(writeback.New(writeback.Config{}, writeback.Deps{
				LevelFor: func(string) int { return 6 },
				RepoPause: func(string) (writeback.RepoPauseInfo, bool) {
					return writeback.RepoPauseInfo{By: "owner", Reason: "freeze"}, tc.paused
				},
			}, ""))

			sweepWaitingLabel(t, c)
			if got := f.has(20, WaitingOnPRLabel); got != tc.wantSync {
				t.Errorf("#20 carries %s = %v, want %v", WaitingOnPRLabel, got, tc.wantSync)
			}
			if got := !f.has(21, WaitingOnPRLabel); got != tc.wantSync {
				t.Errorf("#21 stale %s removed = %v, want %v", WaitingOnPRLabel, got, tc.wantSync)
			}
			if !tc.wantSync && f.count("POST /repos/o/r/labels") != 0 {
				t.Errorf("label created though the gate refused")
			}
		})
	}
}

// The blocked sweep only reads issues that carry `blocked`; once something
// else took `blocked` off, the unpark sweep drops the label left behind.
func TestUnparkSweepDropsWaitingOnPRLabelWithoutBlocked(t *testing.T) {
	stale := unparkWireIssue{Number: 7, Title: "unblocked", User: wireUser{Login: "reporter"}, Labels: []wireLabel{{Name: WaitingOnPRLabel}}}
	still := unparkWireIssue{Number: 8, Title: "still waiting", Body: BlockedOnMarker("org/repo", 3), User: wireUser{Login: "reporter"}, Labels: []wireLabel{{Name: issueBlockedLabel}, {Name: WaitingOnPRLabel}}}
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{stale, still}, map[string]string{})
	c := newTestClient(t, server, "org", []string{"repo"})

	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if got := strings.Join(rec.removed[7], ","); got != WaitingOnPRLabel {
		t.Errorf("#7 removed = %q, want %s", got, WaitingOnPRLabel)
	}
	for _, l := range rec.removed[8] {
		if l == WaitingOnPRLabel {
			t.Errorf("#8 is still blocked; %s must stay", WaitingOnPRLabel)
		}
	}
}

// `/hive approve` lifts the park, so the issue no longer waits on anything.
func TestUnparkApproveClearsWaitingOnPRLabel(t *testing.T) {
	issue := blockedIssue12376(44, humanComment(140, "maintainer", "/hive approve"))
	issue.Labels = append(issue.Labels, wireLabel{Name: WaitingOnPRLabel})
	server, rec := newUnparkServer(t, "org", "repo", []unparkWireIssue{issue}, map[string]string{"maintainer": "write"})
	c := newTestClient(t, server, "org", []string{"repo"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.Unparked) != 1 || result.Unparked[0].Number != 44 {
		t.Fatalf("expected #44 un-parked, got %+v", result.Unparked)
	}
	if got := strings.Join(rec.removed[44], ","); got != issueBlockedLabel+","+WaitingOnPRLabel {
		t.Fatalf("removed = %q, want %s then %s (hold is never removed)", got, issueBlockedLabel, WaitingOnPRLabel)
	}
}
