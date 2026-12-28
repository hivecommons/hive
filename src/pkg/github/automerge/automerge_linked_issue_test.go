package automerge

// Tests for the linked-issue gate: an open same-repo issue the PR closes that
// is held or parked on a person stops every merge lane. As with the
// human-merge-path tests, a refusal asserts zero merge calls, not merely a
// skip reason.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// linkedIssue is one issue the front serves; status non-zero fails the read.
type linkedIssue struct {
	state   string
	body    string
	created time.Time
	labels  []string
	pr      bool
	status  int
	// crossPRs are pull requests the issue's timeline cross-references and
	// the front serves live: another taker of the issue
	// (hgithub.FiledForHelpTakenBy, hivecommons/hive#26992).
	crossPRs []linkedIssueCrossPR
	// timelineStatus non-zero fails the issue's timeline read.
	timelineStatus int
}

// linkedIssueCrossPR is one pull request the issue timeline cross-references.
type linkedIssueCrossPR struct {
	number int
	state  string // default "open"
	draft  bool
	merged bool
	author string
	body   string
}

// linkedIssueFront fronts a lane fixture: it rewrites PR 7's body (when
// body is set) and serves GET for the issues in issues, proxying everything
// else to the fixture so each lane's existing fake drives the merge path.
type linkedIssueFront struct {
	mu     sync.Mutex
	body   string
	issues map[string]linkedIssue // "owner/repo#N"
	reads  map[string]int
	// commits are the messages served for PR 7's commit list (nil leaves
	// the request to the fixture); commitsStatus non-zero fails the read.
	commits       []string
	commitsStatus int
	commitReads   int
	// baseRef and defaultBranch, when set, are written into PR 7's base
	// (base.ref and base.repo.default_branch) alongside body.
	baseRef       string
	defaultBranch string
	// dcoRequired configures the lane's repo to require DCO
	// (governor.labels.stage.dco.required), see configure.
	dcoRequired bool
}

// configure applies the front's repo policy to a lane's engine.
func (f *linkedIssueFront) configure(c *Engine) {
	if f.dcoRequired {
		c.stageLabelPolicy = func() StageLabelPolicy {
			return StageLabelPolicy{DCORequired: func(string) (bool, bool) { return true, true }}
		}
	}
}

func (f *linkedIssueFront) setBody(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.body = body
}

func (f *linkedIssueFront) currentBody() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.body
}

func (f *linkedIssueFront) set(key string, issue linkedIssue) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues[key] = issue
}

func (f *linkedIssueFront) readsOf(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[key]
}

func newLinkedIssueFront(t *testing.T, backend string, f *linkedIssueFront) *httptest.Server {
	t.Helper()
	target, err := url.Parse(backend)
	if err != nil {
		t.Fatalf("parse backend url: %v", err)
	}
	if f.issues == nil {
		f.issues = map[string]linkedIssue{}
	}
	f.reads = map[string]int{}
	proxy := httputil.NewSingleHostReverseProxy(target)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A named base ref makes the sweep read the base branch (protection
		// for the required-check set, tip status for the release hold); the
		// backend fixture only knows PR 7's head, so answer those here.
		f.mu.Lock()
		baseRef := f.baseRef
		f.mu.Unlock()
		if baseRef != "" && r.Method == http.MethodGet {
			switch r.URL.Path {
			case "/repos/acme/widget/branches":
				// A "vN" base makes the forward-merge guard list protected
				// release lines (HeadMergesReleaseLine); none here.
				json.NewEncoder(w).Encode([]any{})
				return
			case "/repos/acme/widget/branches/" + baseRef:
				json.NewEncoder(w).Encode(map[string]any{"name": baseRef, "commit": map[string]string{"sha": "base1"}})
				return
			case "/repos/acme/widget/branches/" + baseRef + "/protection/required_status_checks":
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"message": "Branch not protected"})
				return
			case "/repos/acme/widget/commits/base1/status":
				json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": 0, "statuses": []any{}})
				return
			}
		}
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7/commits" {
			f.mu.Lock()
			messages, status := f.commits, f.commitsStatus
			if messages != nil || status != 0 {
				f.commitReads++
			}
			f.mu.Unlock()
			if status != 0 {
				w.WriteHeader(status)
				json.NewEncoder(w).Encode(map[string]string{"message": "commit list error"})
				return
			}
			if messages != nil {
				out := make([]map[string]any, 0, len(messages))
				for i, m := range messages {
					sha := "c" + strconv.Itoa(i)
					if i == len(messages)-1 {
						sha = "sha7"
					}
					out = append(out, map[string]any{"sha": sha, "commit": map[string]any{"message": m}})
				}
				json.NewEncoder(w).Encode(out)
				return
			}
		}
		if body := f.currentBody(); r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7" && body != "" {
			resp, err := http.Get(backend + r.URL.Path)
			if err != nil {
				t.Errorf("backend PR fetch: %v", err)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				w.WriteHeader(resp.StatusCode)
				_, _ = w.Write(raw)
				return
			}
			var pull map[string]any
			if err := json.Unmarshal(raw, &pull); err != nil {
				t.Errorf("decode backend PR: %v", err)
			}
			pull["body"] = body
			f.mu.Lock()
			baseRef, defaultBranch := f.baseRef, f.defaultBranch
			f.mu.Unlock()
			if baseRef != "" || defaultBranch != "" {
				base, _ := pull["base"].(map[string]any)
				if base == nil {
					base = map[string]any{}
				}
				if baseRef != "" {
					base["ref"] = baseRef
				}
				if defaultBranch != "" {
					repo, _ := base["repo"].(map[string]any)
					if repo == nil {
						repo = map[string]any{}
					}
					repo["default_branch"] = defaultBranch
					base["repo"] = repo
				}
				pull["base"] = base
			}
			json.NewEncoder(w).Encode(pull)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") {
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
			// The issue timeline (FiledForHelpTakenBy's taker read) and the
			// pull requests it cross-references, served from the same rows.
			if len(parts) == 5 && parts[2] == "issues" && parts[4] == "timeline" {
				key := parts[0] + "/" + parts[1] + "#" + parts[3]
				f.mu.Lock()
				issue, ok := f.issues[key]
				f.mu.Unlock()
				if ok && issue.timelineStatus != 0 {
					w.WriteHeader(issue.timelineStatus)
					json.NewEncoder(w).Encode(map[string]string{"message": "timeline read error"})
					return
				}
				events := []any{}
				if ok {
					for _, pr := range issue.crossPRs {
						events = append(events, map[string]any{"event": "cross-referenced", "source": map[string]any{
							"issue": map[string]any{"number": pr.number, "pull_request": map[string]any{"url": "https://api.example/pr"},
								"repository": map[string]string{"full_name": parts[0] + "/" + parts[1]}}}})
					}
				}
				json.NewEncoder(w).Encode(events)
				return
			}
			if len(parts) == 4 && parts[2] == "pulls" {
				n, _ := strconv.Atoi(parts[3])
				// Match a cross-referenced pull request only in the
				// repository it was cross-referenced from, so a competitor
				// numbered like the gated PR (acme/widget#7) does not
				// hijack the gated PR's own read.
				repo := parts[0] + "/" + parts[1]
				f.mu.Lock()
				var match *linkedIssueCrossPR
				for key, issue := range f.issues {
					if keyRepo, _, ok := strings.Cut(key, "#"); !ok || keyRepo != repo {
						continue
					}
					for i, pr := range issue.crossPRs {
						if pr.number == n {
							match = &issue.crossPRs[i]
						}
					}
				}
				f.mu.Unlock()
				if match != nil {
					state := match.state
					if state == "" {
						state = "open"
					}
					out := map[string]any{"number": n, "state": state, "draft": match.draft, "merged": match.merged,
						"user": map[string]string{"login": match.author}, "body": match.body}
					json.NewEncoder(w).Encode(out)
					return
				}
			}
			if len(parts) == 4 && parts[2] == "issues" {
				key := parts[0] + "/" + parts[1] + "#" + parts[3]
				f.mu.Lock()
				issue, ok := f.issues[key]
				if ok {
					f.reads[key]++
				}
				f.mu.Unlock()
				if ok {
					if issue.status != 0 {
						w.WriteHeader(issue.status)
						json.NewEncoder(w).Encode(map[string]string{"message": "issue read error"})
						return
					}
					labels := make([]map[string]string, 0, len(issue.labels))
					for _, l := range issue.labels {
						labels = append(labels, map[string]string{"name": l})
					}
					n, _ := strconv.Atoi(parts[3])
					out := map[string]any{"number": n, "state": issue.state, "labels": labels, "body": issue.body}
					if !issue.created.IsZero() {
						out["created_at"] = issue.created.UTC().Format(time.RFC3339)
					}
					if issue.pr {
						out["pull_request"] = map[string]any{"url": "https://api.example/pr/" + parts[3]}
					}
					json.NewEncoder(w).Encode(out)
					return
				}
			}
		}
		proxy.ServeHTTP(w, r)
	}))
}

// linkedIssueCase is one row of the cross-lane table: the issue state behind
// "Fixes #42" and what the lane must do with it.
type linkedIssueCase struct {
	name       string
	issue      linkedIssue
	wantReason string
	wantErr    bool
}

var linkedIssueCases = []linkedIssueCase{
	{name: "hold", issue: linkedIssue{state: "open", labels: []string{"bug", "hold"}}, wantReason: "linked-issue:hold:#42:hold"},
	{name: "blocked", issue: linkedIssue{state: "open", labels: []string{"blocked"}}, wantReason: "linked-issue:hold:#42:blocked"},
	{name: "on-hold", issue: linkedIssue{state: "open", labels: []string{"on-hold"}}, wantReason: "linked-issue:hold:#42:on-hold"},
	{name: "do-not-merge", issue: linkedIssue{state: "open", labels: []string{"do-not-merge/hold"}}, wantReason: "linked-issue:hold:#42:do-not-merge/hold"},
	{name: "stage/045", issue: linkedIssue{state: "open", labels: []string{"stage/045-needs-decision"}}, wantReason: "linked-issue:needs-decision:#42:stage/045-needs-decision"},
	{name: "needs-human", issue: linkedIssue{state: "open", labels: []string{"Needs-Human"}}, wantReason: "linked-issue:needs-decision:#42:Needs-Human"},
	{name: "retired needs-decision", issue: linkedIssue{state: "open", labels: []string{"needs-decision"}}, wantReason: "linked-issue:needs-decision:#42:needs-decision"},
	{name: "hold outranks park", issue: linkedIssue{state: "open", labels: []string{"needs-human", "hold"}}, wantReason: "linked-issue:hold:#42:hold"},
	{name: "read error fails closed", issue: linkedIssue{status: http.StatusInternalServerError}, wantReason: linkedIssueReasonCheck, wantErr: true},
	{name: "closed issue does not block", issue: linkedIssue{state: "closed", labels: []string{"hold"}}},
	{name: "missing issue does not block", issue: linkedIssue{status: http.StatusNotFound}},
	// "Fixes #42" where #42 is an open pull request would close that PR on
	// merge (hivecommons/hive#15025), whatever its labels; the issue read
	// above it is not repeated. Closing a closed PR is a no-op.
	{name: "open pull request target holds the merge", issue: linkedIssue{state: "open", labels: []string{"hold"}, pr: true}, wantReason: "closing-keyword-targets-pr:#42"},
	{name: "closed pull request target does not block", issue: linkedIssue{state: "closed", labels: []string{"hold"}, pr: true}},
	{name: "unlabelled issue does not block", issue: linkedIssue{state: "open", labels: []string{"bug"}}},
}

// linkedIssueBody closes acme/widget#42, and a held issue in another repo
// that must never be read.
const linkedIssueBody = "Fixes #42\nFixes acme/other#9\n\nSome change."

func newLinkedIssueFrontFor(t *testing.T, backend string, issue linkedIssue) (*linkedIssueFront, *httptest.Server) {
	t.Helper()
	front := &linkedIssueFront{body: linkedIssueBody, issues: map[string]linkedIssue{
		"acme/widget#42": issue,
		"acme/other#9":   {state: "open", labels: []string{"hold"}},
	}}
	return front, newLinkedIssueFront(t, backend, front)
}

func checkLinkedIssueOutcome(t *testing.T, tc linkedIssueCase, front *linkedIssueFront, reason string, err error, merges int) {
	t.Helper()
	if (err != nil) != tc.wantErr {
		t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
	}
	if reason != tc.wantReason {
		t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
	}
	wantMerges := 0
	if tc.wantReason == "" {
		wantMerges = 1
	}
	if merges != wantMerges {
		t.Fatalf("merges = %d, want %d", merges, wantMerges)
	}
	if got := front.readsOf("acme/widget#42"); got != 1 {
		t.Fatalf("linked issue reads = %d, want 1", got)
	}
	if got := front.readsOf("acme/other#9"); got != 0 {
		t.Fatalf("cross-repo issue reads = %d, want 0", got)
	}
}

func TestSelfAuthoredSweepLinkedIssueGate(t *testing.T) {
	for _, tc := range linkedIssueCases {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			front, srv := newLinkedIssueFrontFor(t, api.URL, tc.issue)
			defer srv.Close()

			c := newAutoMergeSweepClient(srv.URL)
			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			checkLinkedIssueOutcome(t, tc, front, reason, err, merges)
		})
	}
}

func TestTrustedAuthorSweepLinkedIssueGate(t *testing.T) {
	for _, tc := range linkedIssueCases {
		t.Run(tc.name, func(t *testing.T) {
			fx := trustedSweepFixture{}
			api := newTrustedSweepAPI(t, &fx)
			defer api.Close()
			front, srv := newLinkedIssueFrontFor(t, api.URL, tc.issue)
			defer srv.Close()

			policy := TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}
			engine := newTrustedSweepEngine(srv.URL, policy, Options{})
			_, reason, err := engine.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
			checkLinkedIssueOutcome(t, tc, front, reason, err, fx.merges)
		})
	}
}

func TestQueuedSweepLinkedIssueGate(t *testing.T) {
	for _, tc := range linkedIssueCases {
		t.Run(tc.name, func(t *testing.T) {
			var merged []int
			api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
				number:          7,
				author:          "alice",
				queuedBy:        "bob",
				label:           true,
				mergeableState:  "clean",
				statusState:     "success",
				checkStatus:     "completed",
				checkConclusion: "success",
			}}, &merged)
			defer api.Close()
			front, srv := newLinkedIssueFrontFor(t, api.URL, tc.issue)
			defer srv.Close()

			c := newAutoMergeSweepClient(srv.URL)
			_, reason, err := c.trySweepQueuedPR(context.Background(), "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel)
			checkLinkedIssueOutcome(t, tc, front, reason, err, len(merged))
		})
	}
}

func TestContributorLaneLinkedIssueGate(t *testing.T) {
	for _, tc := range linkedIssueCases {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			front, srv := newLinkedIssueFrontFor(t, api.URL, tc.issue)
			defer srv.Close()

			policy := defaultContributorLanePolicy()
			clock := &contributorLaneClock{at: time.Date(2026, 10, 15, 13, 0, 0, 0, time.UTC)}
			engine := newContributorLaneEngine(srv.URL, policy, clock, Options{ContributorSoak: soakedTracker(clock)})
			_, reason, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
			checkLinkedIssueOutcome(t, tc, front, reason, err, fx.merges)
		})
	}
}

// The gate keeps no state: once a person removes the label from the issue
// the next sweep merges.
func TestLinkedIssueGateReleasesWhenLabelRemoved(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", labels: []string{"hold"}})
	defer srv.Close()

	c := newAutoMergeSweepClient(srv.URL)
	if _, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true); err != nil || reason != "linked-issue:hold:#42:hold" || merges != 0 {
		t.Fatalf("held tick: reason = %q, err = %v, merges = %d", reason, err, merges)
	}
	front.set("acme/widget#42", linkedIssue{state: "open"})
	event, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
	if err != nil || reason != "" || merges != 1 || event.MergeSHA != "merge7" {
		t.Fatalf("released tick: reason = %q, err = %v, merges = %d, event = %+v; want a merge", reason, err, merges, event)
	}
}

func TestFiledForHelpParksOnlyTheFilingAgentsPR(t *testing.T) {
	marker := hgithub.FiledForHelpMarker("scanner")
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	// A person's claim on the issue: someone else took it, so the park has
	// somebody to hold the PR for (hivecommons/hive#26992).
	front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", body: marker, labels: []string{"hive/claimed-by-human"}})
	defer srv.Close()
	front.setBody("Closes #42\n\n-- hive: agent=scanner")
	c := newAutoMergeSweepClient(srv.URL)
	ctx := context.Background()
	sweep := func() (string, error) {
		_, reason, err := c.trySweepSelfAuthoredPR(ctx, "acme/widget", "acme", "widget", 7, true)
		return reason, err
	}
	reason, err := sweep()
	if err != nil || merges != 0 || reason != "filed-for-help:acme/widget#42:scanner" {
		t.Fatalf("marked issue: reason=%q err=%v merges=%d", reason, err, merges)
	}
	obs := stageObservation{Lane: stageLaneSelf, Reason: reason, HeadSHA: "sha7"}
	verdict := classifyStage(obs)
	route, _ := c.routeHuman(ctx, NewStageTracker(), "acme/widget#7", obs, verdict.Stage, time.Now())
	if verdict.Stage != stagelabels.NeedsDecision || route.Stage != stagelabels.NeedsDecision ||
		!strings.Contains(strings.Join(route.Reasons, " "), marker) {
		t.Fatalf("want 085 naming %s: verdict=%+v route=%+v", marker, verdict, route)
	}
	front.set("acme/widget#42", linkedIssue{state: "open"})
	if reason, err := sweep(); err != nil || reason != "" || merges != 1 {
		t.Fatalf("marker removed: reason=%q err=%v merges=%d", reason, err, merges)
	}
}

// hivecommons/hive#26992: the filer's own PR used to wait at 085 for the
// owner even when nobody else had ever taken the issue — no claim, no other
// pull request. With no taker the park holds the PR for nobody, so the
// sweep releases it on its own and the PR proceeds to merge.
func TestFiledForHelpUntakenIssueReleasesTheFilersPR(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner")})
	defer srv.Close()
	front.setBody("Closes #42\n\n-- hive: agent=scanner")
	c := newAutoMergeSweepClient(srv.URL)
	ctx := context.Background()
	if _, reason, err := c.trySweepSelfAuthoredPR(ctx, "acme/widget", "acme", "widget", 7, true); err != nil || reason != "" || merges != 1 {
		t.Fatalf("untaken marked issue: reason=%q err=%v merges=%d; want the filer's PR released and merged", reason, err, merges)
	}
	// A competing pull request by another author puts the park back: the
	// issue now has a taker the PR would merge over.
	front.set("acme/widget#42", linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner"),
		crossPRs: []linkedIssueCrossPR{{number: 9, state: "open", author: "bob"}}})
	if _, reason, err := c.trySweepSelfAuthoredPR(ctx, "acme/widget", "acme", "widget", 7, true); err != nil || merges != 1 || reason != "filed-for-help:acme/widget#42:scanner" {
		t.Fatalf("competing pull request: reason=%q err=%v merges=%d; want the filer's PR parked again", reason, err, merges)
	}
}

// hivecommons/hive#27005: a timeline that cannot be read may hide a competing
// open pull request, so neither merge gate may read it as untaken. Both
// refuse the merge for this tick, and the next readable tick decides.
func TestFiledForHelpUnreadableTimelineNeverMerges(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	marked := linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner"),
		crossPRs:       []linkedIssueCrossPR{{number: 9, author: "bob"}},
		timelineStatus: http.StatusInternalServerError}
	front, srv := newLinkedIssueFrontFor(t, api.URL, marked)
	defer srv.Close()
	front.setBody("Closes #42\n\n-- hive: agent=scanner")
	c := newAutoMergeSweepClient(srv.URL)
	ctx := context.Background()
	if _, reason, err := c.trySweepSelfAuthoredPR(ctx, "acme/widget", "acme", "widget", 7, true); err == nil || reason != linkedIssueReasonCheck || merges != 0 {
		t.Fatalf("sweep: reason=%q err=%v merges=%d; want %q, an error and no merge", reason, err, merges, linkedIssueReasonCheck)
	}
	pr := &gh.PullRequest{Number: gh.Ptr(7), User: &gh.User{Login: gh.Ptr(testHiveAppBotLogin)}, Body: gh.Ptr("Closes #42\n\n-- hive: agent=scanner")}
	if reason, err := c.filedForHelpGate(ctx, "acme", "widget", pr); err == nil || reason != linkedIssueReasonCheck {
		t.Fatalf("filedForHelpGate: reason=%q err=%v; want %q and an error", reason, err, linkedIssueReasonCheck)
	}
	if reason, err := c.linkedIssueGate(ctx, "acme", "widget", pr); err == nil || reason != linkedIssueReasonCheck {
		t.Fatalf("linkedIssueGate: reason=%q err=%v; want %q and an error", reason, err, linkedIssueReasonCheck)
	}
	marked.timelineStatus = 0
	front.set("acme/widget#42", marked)
	if _, reason, err := c.trySweepSelfAuthoredPR(ctx, "acme/widget", "acme", "widget", 7, true); err != nil || reason != "filed-for-help:acme/widget#42:scanner" || merges != 0 {
		t.Fatalf("readable again: reason=%q err=%v merges=%d; want the park for the competing PR", reason, err, merges)
	}
}

// hivecommons/hive#27005: the PR names two issues its agent filed for help —
// closes the first, only references the second — and a person has claimed the
// second. The gate used to check only the first marked target: untaken, it
// released the PR, and the referenced issue's claim was no other gate's
// business (the linked-issue gate reads the marker only on issues the PR
// closes), so the filer's PR merged over her claim. Every marked target must
// be untaken before the gate stands down.
func TestFiledForHelpGateChecksEveryMarkedTarget(t *testing.T) {
	var merged []int
	api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
		number:          7,
		author:          testHiveAppBotLogin,
		queuedBy:        "bob",
		label:           true,
		mergeableState:  "clean",
		statusState:     "success",
		checkStatus:     "completed",
		checkConclusion: "success",
	}}, &merged)
	defer api.Close()
	front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner")})
	defer srv.Close()
	front.setBody("Closes #42\nRefs #43\n\n-- hive: agent=scanner")
	front.set("acme/widget#43", linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner"), labels: []string{"hive/claimed-by-human"}})
	c := newAutoMergeSweepClient(srv.URL)
	ctx := context.Background()
	// #42 is untaken but #43 is taken by a person: releasing on #42 alone
	// would merge the PR over her claim, so the park moves to #43.
	if _, reason, err := c.trySweepQueuedPR(ctx, "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel); err != nil || reason != "filed-for-help:acme/widget#43:scanner" || len(merged) != 0 {
		t.Fatalf("contested later target: reason=%q err=%v merges=%v; want the filer's PR parked on #43", reason, err, merged)
	}
	// With nobody on #43 either, every marked target is untaken and the PR
	// is released and merged.
	front.set("acme/widget#43", linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner")})
	if _, reason, err := c.trySweepQueuedPR(ctx, "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel); err != nil || reason != "" || len(merged) != 1 {
		t.Fatalf("every target untaken: reason=%q err=%v merges=%v; want the filer's PR released and merged", reason, err, merged)
	}
}

// hivecommons/hive#27005: a hold or blocked label on a marked target stops
// the merge on the untaken path too. The gate resolves targets the
// linked-issue gate never reads — here a plain mention, which no closing or
// reference keyword names — so without this check the untaken release would
// merge the filer's PR over the hold the owner put on the issue.
func TestFiledForHelpUntakenTargetHoldStillParks(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner"), labels: []string{"hold"}})
	defer srv.Close()
	front.setBody("#42\n\n-- hive: agent=scanner")
	c := newAutoMergeSweepClient(srv.URL)
	ctx := context.Background()
	if _, reason, err := c.trySweepSelfAuthoredPR(ctx, "acme/widget", "acme", "widget", 7, true); err != nil || reason != "linked-issue:hold:#42:hold" || merges != 0 {
		t.Fatalf("held untaken target: reason=%q err=%v merges=%d; want the hold to park the filer's PR", reason, err, merges)
	}
	// The hold gone, nobody has taken the issue and the PR is released.
	front.set("acme/widget#42", linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner")})
	if _, reason, err := c.trySweepSelfAuthoredPR(ctx, "acme/widget", "acme", "widget", 7, true); err != nil || reason != "" || merges != 1 {
		t.Fatalf("hold removed: reason=%q err=%v merges=%d; want the filer's PR released and merged", reason, err, merges)
	}
}

// hivecommons/hive#27005: the gated pull request is skipped only in its own
// repository. A marked issue in another repository can carry a competing
// pull request with the same number as the gated one; skipping it by number
// alone would read a taken issue as untaken and release the filer's PR over
// the taker.
func TestFiledForHelpCrossRepoTargetSameNumberedTakerParks(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner")})
	defer srv.Close()
	front.setBody("Refs acme/other#9\n\n-- hive: agent=scanner")
	front.set("acme/other#9", linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner"),
		crossPRs: []linkedIssueCrossPR{{number: 7, state: "open", author: "bob"}}})
	c := newAutoMergeSweepClient(srv.URL)
	ctx := context.Background()
	if _, reason, err := c.trySweepSelfAuthoredPR(ctx, "acme/widget", "acme", "widget", 7, true); err != nil || reason != "filed-for-help:acme/other#9:scanner" || merges != 0 {
		t.Fatalf("same-numbered cross-repo taker: reason=%q err=%v merges=%d; want the filer's PR parked on the taken target", reason, err, merges)
	}
}

// hivecommons/hive#24307 (kubestellar/docs#8018): the marked issue was
// closed while the filer's green PR waited, and the PR stayed parked at 085
// until a person approved it. Closing the issue ends the request for outside
// help, so the next sweep merges without anyone touching the marker.
func TestFiledForHelpClosedIssueLetsTheFilersPRMerge(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "closed", body: hgithub.FiledForHelpMarker("scanner")})
	defer srv.Close()
	front.setBody("Closes #42\n\n-- hive: agent=scanner")
	c := newAutoMergeSweepClient(srv.URL)
	if _, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true); err != nil || reason != "" || merges != 1 {
		t.Fatalf("closed marked issue: reason=%q err=%v merges=%d", reason, err, merges)
	}
}

// project.filed_for_help_release_after (hivecommons/hive#23105) hands the
// issue back to its filer once it is that old, so the filer's PR merges.
func TestFiledForHelpReleaseLetsTheFilersPRMerge(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner"), created: time.Now().Add(-48 * time.Hour)})
	defer srv.Close()
	front.setBody("Closes #42\n\n-- hive: agent=scanner")
	c := newAutoMergeSweepClient(srv.URL)
	c.transport.(*hgithub.Client).SetFiledForHelpRelease(false, 24*time.Hour)
	if _, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true); err != nil || reason != "" || merges != 1 {
		t.Fatalf("released marker: reason=%q err=%v merges=%d", reason, err, merges)
	}
}

// An approve bound to the PR's current head (a GitHub Approve, the
// dashboard's Approve, `/hive decision approve`) lifts the filed-for-help
// park for that PR (hivecommons/hive#27010): the row leaves 085 and the
// review starts, instead of waiting for someone to remove the marker from
// the issue by hand. The park only stands while someone else has taken the
// issue (hivecommons/hive#26992), so these cases claim the issue first: an
// untaken marker releases the PR with no decision at all. An approve on
// another head lifts nothing, and a hold on the marked issue is never
// lifted by a decision — including on a target the linked-issue gate never
// reads, one the PR names only by a plain mention rather than a closing
// keyword.
func TestFiledForHelpParkReleasedByDecisionOnPR(t *testing.T) {
	for _, tc := range []struct {
		name       string
		head       string
		labels     []string
		body       string
		wantReason string
	}{
		{name: "decision on head lifts the park", head: "sha7"},
		{name: "decision on another head does not", head: "sha6", wantReason: "filed-for-help:acme/widget#42:scanner"},
		{name: "a hold on the marked issue is never lifted", head: "sha7", labels: []string{"hold"}, wantReason: "linked-issue:hold:#42:hold"},
		{name: "a hold on a plain-mention target is never lifted", head: "sha7", labels: []string{"hold"}, body: "#42\n\n-- hive: agent=scanner", wantReason: "linked-issue:hold:#42:hold"},
		{name: "decision on head lifts the park on a plain-mention target", head: "sha7", body: "#42\n\n-- hive: agent=scanner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			// A person's claim takes the issue, so the park has someone to
			// hold the PR for and only a decision on the PR lifts it.
			labels := append([]string{"hive/claimed-by-human"}, tc.labels...)
			front, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", body: hgithub.FiledForHelpMarker("scanner"), labels: labels})
			defer srv.Close()
			if tc.body == "" {
				tc.body = "Closes #42\n\n-- hive: agent=scanner"
			}
			front.setBody(tc.body)
			decisions := review.NewHumanChangeRequests("")
			if err := decisions.Record(review.HumanChangeRequest{Repo: "acme/widget", Number: 7, HeadSHA: tc.head, Actor: "bob", Kind: review.HumanChangeRequestKindApprove, Source: review.HumanChangeRequestSourceDecision, SourceID: 1}); err != nil {
				t.Fatal(err)
			}
			c := newAutoMergeSweepClient(srv.URL)
			c.humanChangeRequests = decisions
			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			wantMerges := 0
			if tc.wantReason == "" {
				wantMerges = 1
			}
			if merges != wantMerges {
				t.Fatalf("merges = %d, want %d", merges, wantMerges)
			}
		})
	}
}

// The configured dashboard hold (hive-pause/<id>) on the issue counts, via
// the transport's hold predicate.
func TestLinkedIssueGateHonorsHivePauseHold(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	_, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", labels: []string{"hive-pause/hive-a"}})
	defer srv.Close()

	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, srv.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	client.SetHoldLabels([]string{"hive-pause/hive-a"})
	c := New(client, Options{HeadFirstSeen: NewHeadFirstSeenTracker()})
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
	if err != nil || reason != "linked-issue:hold:#42:hive-pause/hive-a" || merges != 0 {
		t.Fatalf("reason = %q, err = %v, merges = %d; want hive-pause hold", reason, err, merges)
	}
}

func TestLinkedIssueDecisionCauseNamesIssueAndLabel(t *testing.T) {
	for _, tc := range []struct {
		reason string
		want   []string
	}{
		{reason: prstage.LinkedIssueReason(linkedIssueReasonHoldPrefix, 551, "hold"), want: []string{"issue #551", "on hold", "remove `hold` from #551"}},
		{reason: prstage.LinkedIssueReason(linkedIssueReasonNeedsDecisionPrefix, 551, "stage/045-needs-decision"), want: []string{"issue #551", "parked for a decision", "remove `stage/045-needs-decision` from #551"}},
	} {
		got := decisionCause(tc.reason)
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Fatalf("decisionCause(%q) = %q, want it to contain %q", tc.reason, got, w)
			}
		}
	}
}

// A person who answers the park on the closing PR, rather than on the issue,
// releases the linked-issue park for that PR's head (hivecommons/hive#22569):
// a recorded `/hive decision approve` on the current head lets the PR merge,
// and a hold on the issue is never released by a decision.
func TestLinkedIssueGateReleasedByDecisionOnClosingPR(t *testing.T) {
	for _, tc := range []struct {
		name       string
		labels     []string
		head       string
		wantReason string
	}{
		{name: "decision on head releases park", labels: []string{"stage/045-needs-decision"}, head: "sha7"},
		{name: "decision on head releases needs-human", labels: []string{"needs-human"}, head: "sha7"},
		{name: "decision never releases hold", labels: []string{"hold"}, head: "sha7", wantReason: "linked-issue:hold:#42:hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			_, srv := newLinkedIssueFrontFor(t, api.URL, linkedIssue{state: "open", labels: tc.labels})
			defer srv.Close()

			decisions := review.NewHumanChangeRequests("")
			if err := decisions.Record(review.HumanChangeRequest{Repo: "acme/widget", Number: 7, HeadSHA: tc.head, Actor: "bob", Kind: review.HumanChangeRequestKindApprove, Source: review.HumanChangeRequestSourceDecision, SourceID: 1}); err != nil {
				t.Fatal(err)
			}
			c := newAutoMergeSweepClient(srv.URL)
			c.humanChangeRequests = decisions
			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			wantMerges := 0
			if tc.wantReason == "" {
				wantMerges = 1
			}
			if merges != wantMerges {
				t.Fatalf("merges = %d, want %d", merges, wantMerges)
			}
		})
	}
}

// A registry-trusted author's PR that refers to a parked issue without
// closing it ("Implements #605") is not merged by the contributor lane
// (hivecommons/hive#23793): the park on the issue it works on applies. A hold
// or a block on an issue it only refers to does not (hivecommons/hive#27631):
// the PR does not end that issue, so its hold is not the PR's.
func TestContributorLaneReferencedParkedIssueBlocksMerge(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		labels     []string
		second     []string
		approved   bool
		wantReason string
	}{
		{name: "implements parked issue", body: "Implements #605\n\nSome change.", labels: []string{"stage/045-needs-decision"}, wantReason: "linked-issue:needs-decision:#605:stage/045-needs-decision"},
		{name: "refers to needs-human issue", body: "Implements the client side of #605. Refs #606", labels: []string{"needs-human"}, wantReason: "linked-issue:needs-decision:#605:needs-human"},
		{name: "referenced hold does not hold the PR", body: "Implements #605", labels: []string{"hold"}},
		{name: "referenced blocked does not hold the PR", body: "Refs #605", labels: []string{"Blocked"}},
		{name: "referenced issue held and parked still parks", body: "Refs #605", labels: []string{"hold", "needs-human"}, wantReason: "linked-issue:needs-decision:#605:needs-human"},
		{name: "approved park is not followed by a referenced block", body: "Refs #605\nRefs #606", labels: []string{"needs-human"}, second: []string{"blocked"}, approved: true},
		{name: "approved park still releases", body: "Refs #605", labels: []string{"needs-human"}, approved: true},
		{name: "unlabelled referenced issue merges", body: "Implements #605", labels: []string{"bug"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.issueComments = nil
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			front := &linkedIssueFront{body: tc.body, issues: map[string]linkedIssue{
				"acme/widget#605": {state: "open", labels: tc.labels},
				"acme/widget#606": {state: "open", labels: tc.second},
			}}
			srv := newLinkedIssueFront(t, api.URL, front)
			defer srv.Close()

			policy := defaultContributorLanePolicy()
			policy.RegistryTiersSufficient = true
			clock := &contributorLaneClock{at: time.Date(2026, 10, 15, 13, 0, 0, 0, time.UTC)}
			engine := newContributorLaneEngine(srv.URL, policy, clock, Options{
				ContributorRegistryTier: registryTiers(map[string]string{contributorLaneTestAuthor: "trusted"}),
				ContributorSoak:         soakedTracker(clock),
				MergerAuthorizer:        func(login string) bool { return login == "bob" },
			})
			if tc.approved {
				engine.humanChangeRequests = review.NewHumanChangeRequests("")
				if err := engine.humanChangeRequests.Record(review.HumanChangeRequest{Repo: "acme/widget", Number: 7, HeadSHA: "sha7", Actor: "bob", Kind: review.HumanChangeRequestKindApprove, Source: review.HumanChangeRequestSourceDecision, SourceID: 1}); err != nil {
					t.Fatal(err)
				}
			}
			_, reason, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			wantMerges := 0
			if tc.wantReason == "" {
				wantMerges = 1
			}
			if fx.merges != wantMerges {
				t.Fatalf("merges = %d, want %d", fx.merges, wantMerges)
			}
		})
	}
}

// The nudge note for a PR working on a parked issue names the issue and the
// label, and offers no fix task.
func TestParkedIssueNudgeCommentNamesTheIssue(t *testing.T) {
	got := ParkedIssueNudgeComment("repires", "sha7", prstage.LinkedIssueReason(linkedIssueReasonNeedsDecisionPrefix, 605, "stage/045-needs-decision"))
	for _, want := range []string{ContributorNudgeMarkerPrefix, "@repires this PR works on #605, which is parked for a maintainer's decision", "`stage/045-needs-decision`"} {
		if !strings.Contains(got, want) {
			t.Fatalf("comment = %q, want it to contain %q", got, want)
		}
	}
	if strings.Contains(got, "fix-pr") {
		t.Fatalf("comment = %q, want no fix task", got)
	}
}

// An issue the blocked sweep marked as waiting only on a pull request must not
// hold a PR that closes it: when it waits on this PR, the PR would wait for
// the issue and the issue for the PR; when it waits on another one, the hive
// lifts the block by itself and no person has anything to decide
// (hivecommons/hive#27631). A missing hive/waiting-on-pr label and any other
// hold still stop a PR that closes the issue, and never one that only refers
// to it.
func TestLinkedIssueWaitingOnThisPRDoesNotBlockMerge(t *testing.T) {
	const issueNumber = 4242
	waiting := []string{"blocked", hgithub.WaitingOnPRLabel}
	for _, tc := range []struct {
		name       string
		body       string
		labels     []string
		blockerPR  int
		wantReason string
	}{
		{name: "closes the issue that waits on it", body: "Fixes #4242", labels: waiting, blockerPR: 7},
		{name: "refers to the issue that waits on it", body: "Refs #4242", labels: waiting, blockerPR: 7},
		{name: "issue waits on another PR", body: "Fixes #4242", labels: waiting, blockerPR: 8},
		{name: "refers to an issue that waits on another PR", body: "Refs #4242", labels: waiting, blockerPR: 8},
		{name: "refers to an issue blocked for another reason", body: "Refs #4242", labels: []string{"blocked"}, blockerPR: 8},
		{name: "no waiting-on-pr label", body: "Fixes #4242", labels: []string{"blocked"}, blockerPR: 7, wantReason: "linked-issue:hold:#4242:blocked"},
		{name: "another hold stays", body: "Fixes #4242", labels: []string{"hold", hgithub.WaitingOnPRLabel, "blocked"}, blockerPR: 7, wantReason: "linked-issue:hold:#4242:hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(hgithub.NoteBlockedOnSeenForTest("acme/widget", issueNumber, "acme/widget", tc.blockerPR))
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			front := &linkedIssueFront{body: tc.body, issues: map[string]linkedIssue{
				"acme/widget#4242": {state: "open", labels: tc.labels},
			}}
			srv := newLinkedIssueFront(t, api.URL, front)
			defer srv.Close()

			c := newAutoMergeSweepClient(srv.URL)
			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			wantMerges := 0
			if tc.wantReason == "" {
				wantMerges = 1
			}
			if err != nil || reason != tc.wantReason || merges != wantMerges {
				t.Fatalf("reason = %q, err = %v, merges = %d; want reason %q and %d merges", reason, err, merges, tc.wantReason, wantMerges)
			}
		})
	}
}

// An issue only a commit message on the head closes is closed by the merge
// too, so its hold, block or park stops the merge whether the body refers to
// it or never names it (hivecommons/hive#27685).
func TestLinkedIssueGateReadsIssuesOnlyACommitCloses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		commit     string
		issue      linkedIssue
		base       string
		scanOff    bool
		wantReason string
		wantErr    bool
	}{
		{name: "held, not named in the body", issue: linkedIssue{state: "open", labels: []string{"hold"}}, wantReason: "linked-issue:hold:#4242:hold"},
		{name: "blocked, not named in the body", issue: linkedIssue{state: "open", labels: []string{"blocked"}}, wantReason: "linked-issue:hold:#4242:blocked"},
		{name: "parked, not named in the body", issue: linkedIssue{state: "open", labels: []string{"needs-human"}}, wantReason: "linked-issue:needs-decision:#4242:needs-human"},
		{name: "held, body only refers to it", body: "Refs #4242", issue: linkedIssue{state: "open", labels: []string{"hold"}}, wantReason: "linked-issue:hold:#4242:hold"},
		{name: "unreadable issue fails closed", issue: linkedIssue{status: http.StatusInternalServerError}, wantReason: linkedIssueReasonCheck, wantErr: true},
		{name: "body says it stays open", body: "Part of #4242\n\n#4242 stays open after this PR merges.", issue: linkedIssue{state: "open", labels: []string{"hold"}}, wantReason: "closing-contradiction-commit:#4242"},
		{name: "no hold", issue: linkedIssue{state: "open", labels: []string{"bug"}}},
		{name: "no hold, body closes it too", body: "Fixes #4242", issue: linkedIssue{state: "open", labels: []string{"bug"}}},
		{name: "closed issue", issue: linkedIssue{state: "closed", labels: []string{"hold"}}},
		{name: "commit only refers to it", commit: "fix: a thing\n\nRefs #4242\n\nSigned-off-by: Dev <dev@users.noreply.github.com>\n", issue: linkedIssue{state: "open", labels: []string{"hold"}}},
		{name: "base is not the default branch", base: "v6", issue: linkedIssue{state: "open", labels: []string{"hold"}}},
		{name: "commit scan off", scanOff: true, issue: linkedIssue{state: "open", labels: []string{"hold"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			front := &linkedIssueFront{
				body: "Closes #42\n" + tc.body,
				issues: map[string]linkedIssue{
					"acme/widget#42":   {state: "open"},
					"acme/widget#4242": tc.issue,
				},
				commits: []string{"fix: a thing\n\nFixes #4242\n\nSigned-off-by: Dev <dev@users.noreply.github.com>\n"},
			}
			if tc.commit != "" {
				front.commits = []string{tc.commit}
			}
			if tc.base != "" {
				front.baseRef, front.defaultBranch = tc.base, "main"
			}
			srv := newLinkedIssueFront(t, api.URL, front)
			defer srv.Close()

			c := newAutoMergeSweepClient(srv.URL)
			c.scanCommitClosingKeywords = !tc.scanOff
			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			wantMerges := 0
			if tc.wantReason == "" {
				wantMerges = 1
			}
			if (err != nil) != tc.wantErr || reason != tc.wantReason || merges != wantMerges {
				t.Fatalf("reason = %q, err = %v, merges = %d; want reason %q, error %v and %d merges", reason, err, merges, tc.wantReason, tc.wantErr, wantMerges)
			}
			if got := front.readsOf("acme/widget#4242"); err == nil && got > 1 {
				t.Fatalf("issue reads = %d, want at most 1 per sweep", got)
			}
		})
	}
}
