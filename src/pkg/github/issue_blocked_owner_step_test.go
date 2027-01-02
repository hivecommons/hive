package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	itemblocker "github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/writeback"
)

// hivecommons/hive#27719: an owner-action block whose content is "X needs
// doing and I may not do it", where X is one of the hive's own automatic
// steps, is not a block and not an owner action — the sweep takes X itself,
// lifts `blocked` and records what it did. A person-only report (a secret, a
// certificate, a held first run's approval) keeps today's handling.

// ownerStepServer is a fake GitHub for one blocked issue (org/repo#5) whose
// covering pull request is #9 at head aaaaaaaaaa. Only the endpoints a step
// needs are served; the calls slice records what was asked.
type ownerStepServer struct {
	// failHoldLabels refuses that many label writes on the new PR #12;
	// holdLabels are the ones it took.
	failHoldLabels int
	holdLabels     []string
	mu             sync.Mutex
	calls          []string
	notes          []string
	// runs is the workflow-run listing for the covering PR's head.
	runs string
	// updateBranchStatus is the status PUT update-branch answers.
	updateBranchStatus int
	// timeline is the issue's timeline body.
	timeline string
	// issue is what GET the issue itself answers (the title).
	issue string
	// failUnblocks is how many removals of `blocked` are refused first.
	failUnblocks int
	// noPR, when set, answers 404 on the covering PR read.
	noPR bool
	// prBody and prAuthor are the covering PR's; empty means "Closes #5" by
	// a known contributor.
	prBody, prAuthor string
	// protected marks the pushed branch protected; pushes is its activity
	// listing.
	protected bool
	pushes    string
}

func (s *ownerStepServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		s.mu.Lock()
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/5/timeline":
			_, _ = io.WriteString(w, s.timeline)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/5":
			_, _ = io.WriteString(w, s.issue)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/5/comments":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/issues/5/comments":
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.mu.Lock()
			s.notes = append(s.notes, body.Body)
			s.mu.Unlock()
			_, _ = io.WriteString(w, `{"id":9}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/org/repo/issues/5/labels/blocked":
			s.mu.Lock()
			refuse := s.failUnblocks > 0
			if refuse {
				s.failUnblocks--
			}
			s.mu.Unlock()
			if refuse {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Validation Failed"}`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/9":
			if s.noPR {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return
			}
			body, author := s.prBody, s.prAuthor
			if body == "" {
				body = "Closes #5"
			}
			if author == "" {
				author = "contributor"
			}
			_, _ = io.WriteString(w, `{"number":9,"state":"open","merged":false,`+
				`"head":{"sha":"aaaaaaaaaa","ref":"fix/thing"},"base":{"ref":"main"},`+
				`"body":`+jsonString(body)+`,"user":{"login":`+jsonString(author)+`}}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/org/repo/branches/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": strings.TrimPrefix(r.URL.Path, "/repos/org/repo/branches/"), "protected": s.protected})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/activity":
			_, _ = io.WriteString(w, s.pushes)
		case r.Method == http.MethodPut && r.URL.Path == "/repos/org/repo/pulls/9/update-branch":
			status := s.updateBranchStatus
			if status == 0 {
				status = http.StatusAccepted
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"message":"Updating pull request branch."}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/actions/runs":
			_, _ = io.WriteString(w, s.runs)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/actions/runs/21/rerun-failed-jobs":
			w.WriteHeader(http.StatusCreated)
		// CreatePR's dedupe lookups and default-branch resolution.
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo":
			_, _ = io.WriteString(w, `{"default_branch":"main"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/pulls":
			_, _ = io.WriteString(w, `{"number":12,"html_url":"https://github.com/org/repo/pull/12","state":"open"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/issues/12/labels":
			var labels []string
			_ = json.NewDecoder(r.Body).Decode(&labels)
			s.mu.Lock()
			refuse := s.failHoldLabels > 0
			if refuse {
				s.failHoldLabels--
			} else {
				s.holdLabels = append(s.holdLabels, labels...)
			}
			s.mu.Unlock()
			if refuse {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Validation Failed"}`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/12/comments":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/repo/issues/12/comments":
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			s.mu.Lock()
			s.notes = append(s.notes, body.Body)
			s.mu.Unlock()
			_, _ = io.WriteString(w, `{"id":10}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found","path":`+jsonString(r.URL.Path)+`}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *ownerStepServer) joined() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.calls, "\n")
}

// coveringPRTimeline is the issue timeline that cross-references PR #9.
const coveringPRTimeline = `[{"event":"cross-referenced","source":{"issue":{"number":9,` +
	`"pull_request":{"url":"https://api.github.com/repos/org/repo/pulls/9"},` +
	`"repository":{"full_name":"org/repo"}}}}]`

const failedRunListing = `{"total_count":1,"workflow_runs":[{"id":21,"workflow_id":1,"run_number":1,` +
	`"run_attempt":1,"status":"completed","conclusion":"failure","head_sha":"aaaaaaaaaa","name":"CI"}]}`

const spentRunListing = `{"total_count":1,"workflow_runs":[{"id":21,"workflow_id":1,"run_number":1,` +
	`"run_attempt":3,"status":"completed","conclusion":"failure","head_sha":"aaaaaaaaaa","name":"CI"}]}`

func newOwnerStepClient(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	resetCIShutdownRerunLedgerForTest()
	resetCIHeadRerunMemosForTest()
	resetBlockedOwnerStepsForTest()
	t.Cleanup(resetBlockedOwnerStepsForTest)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetParkTextContributor(func(login string) bool { return login == "contributor" || login == "renovate[bot]" })
	c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
	return c
}

// "A maintainer must rerun ci on GitHub" is the step the hive takes itself:
// the failed jobs on the covering pull request are re-run, `blocked` comes
// off, and the note records what was done.
func TestTakeBlockedOwnerStepRerunsCI(t *testing.T) {
	s := &ownerStepServer{runs: failedRunListing, timeline: coveringPRTimeline}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"a maintainer must rerun ci on GitHub", nil, &res, nil)
	if !ok || res.OwnerSteps != 1 {
		t.Fatalf("took = %v, res = %+v", ok, res)
	}
	joined := s.joined()
	for _, want := range []string{
		"GET /repos/org/repo/issues/5/timeline",
		"GET /repos/org/repo/pulls/9",
		"POST /repos/org/repo/actions/runs/21/rerun-failed-jobs",
		"DELETE /repos/org/repo/issues/5/labels/blocked",
		"POST /repos/org/repo/issues/5/comments",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing call %q in:\n%s", want, joined)
		}
	}
	// A held first run is never approved: the only Actions write is the
	// failed-jobs re-run, never the run-approval endpoint.
	if strings.Contains(joined, "/approve") {
		t.Errorf("the step approved a workflow run:\n%s", joined)
	}
	if len(s.notes) != 1 || !strings.Contains(s.notes[0], "were re-run by the hive itself") || !strings.Contains(s.notes[0], blockedUnblockedMarker) {
		t.Fatalf("note = %v", s.notes)
	}
	// The same step on the same head is not taken twice.
	res = BlockedIssueResult{}
	if ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"a maintainer must rerun ci on GitHub", nil, &res, nil); ok {
		t.Fatal("the same step was taken twice")
	}
}

// A failed label removal does not strand the block: the next pass lifts it,
// without re-running the jobs a second time.
func TestTakeBlockedOwnerStepLiftsAfterFailedLabelRemoval(t *testing.T) {
	s := &ownerStepServer{runs: failedRunListing, timeline: coveringPRTimeline, failUnblocks: 1}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	take := func() bool {
		return c.takeBlockedOwnerStep(context.Background(),
			blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
			"a maintainer must rerun ci on GitHub", nil, &res, nil)
	}
	if take() || res.Errors != 1 || res.OwnerSteps != 0 {
		t.Fatalf("first pass: res = %+v, want the failed removal reported and no step counted", res)
	}
	if !take() || res.OwnerSteps != 1 {
		t.Fatalf("second pass: res = %+v, want the block lifted", res)
	}
	if n := strings.Count(s.joined(), "rerun-failed-jobs"); n != 1 {
		t.Fatalf("jobs re-run %d times, want 1", n)
	}
}

// What only a person can physically do stays a person's, whatever else the
// report mentions.
func TestTakeBlockedOwnerStepKeepsPersonOnlyBlocks(t *testing.T) {
	s := &ownerStepServer{runs: failedRunListing, timeline: coveringPRTimeline}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	for _, reason := range []string{
		"a maintainer must approve the workflow run for this fork, then re-run ci",
		"the owner must add the NPM_TOKEN secret",
		"waiting on the next upstream release",
	} {
		if ok := c.takeBlockedOwnerStep(context.Background(),
			blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
			reason, nil, &res, nil); ok {
			t.Fatalf("took a person-only step for %q", reason)
		}
	}
	if joined := s.joined(); strings.Contains(joined, "DELETE") || strings.Contains(joined, "actions") {
		t.Fatalf("a person-only report touched GitHub:\n%s", joined)
	}
}

// The dashboard keeps the worker's "blocked" report and parks the issue for its
// owner on it. When the hive takes the step itself the report is answered, so the
// lift records the time, as it does when a blocker closes. Observed 2026-12-29 on
// hivecommons/hive#28028 (hive v6, hivecommons/hive#28042).
func TestTakeBlockedOwnerStepAnswersTheWorkersReport(t *testing.T) {
	s := &ownerStepServer{timeline: `[]`, failUnblocks: 1}
	c := newOwnerStepClient(t, s.start(t))
	reported := time.Now()
	ask := &blockedStepAsk{step: itemblocker.HiveStepRedispatch, login: "contributor"}
	res := BlockedIssueResult{}
	take := func() bool {
		return c.takeBlockedOwnerStep(context.Background(),
			blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
			"redispatch", ask, &res, nil)
	}
	if take() {
		t.Fatal("the step was counted although the label removal failed")
	}
	if at := blockerClosedAt(t, "org/repo", 5); at.After(reported) {
		t.Fatalf("answered at %v while the block still stands", at)
	}
	if !take() {
		t.Fatalf("the block was not lifted: %+v", res)
	}
	if at := blockerClosedAt(t, "org/repo", 5); !at.After(reported) {
		t.Fatal("the worker's blocked report is not answered after the hive took the step")
	}
}

// The structured marker a worker leaves wins over the reason's phrasing, and
// a redispatch needs no pull request: lifting the block is the re-offer.
func TestTakeBlockedOwnerStepWorkerMarkerRedispatches(t *testing.T) {
	s := &ownerStepServer{}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	ask := &blockedStepAsk{step: itemblocker.HiveStepRedispatch, login: "contributor"}
	ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"the queue is empty", ask, &res, nil)
	if !ok || res.OwnerSteps != 1 {
		t.Fatalf("took = %v, res = %+v", ok, res)
	}
	joined := s.joined()
	if strings.Contains(joined, "timeline") || strings.Contains(joined, "actions") {
		t.Fatalf("a redispatch read a pull request or its runs:\n%s", joined)
	}
	if !strings.Contains(joined, "DELETE /repos/org/repo/issues/5/labels/blocked") {
		t.Fatalf("the block was not lifted:\n%s", joined)
	}
	if len(s.notes) != 1 || !strings.Contains(s.notes[0], "back on offer to workers") {
		t.Fatalf("note = %v", s.notes)
	}
	// A reworded reason does not lift the block a second time.
	if c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"the queue is still empty", ask, &res, nil) {
		t.Fatal("a reworded reason was put back on offer again")
	}
}

func TestTakeBlockedOwnerStepRedispatchesCloseWork(t *testing.T) {
	// A relay may send either the current structured marker or a legacy
	// wording from a prompt predating the permission argument.
	for _, tc := range []struct {
		name, reason string
		args         map[string]string
	}{
		{name: "explicit permission", reason: "redispatch", args: map[string]string{"permission": "close-issue"}},
		{name: "prompt-taught verdict", reason: "redispatch to a worker with permission to close the issue"},
		{name: "legacy verdict", reason: "hand the issue to a worker that has the permission to close it"},
		{name: "reworded verdict", reason: "give this to a worker who is able to close the issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &ownerStepServer{}
			c := newOwnerStepClient(t, s.start(t))
			res := BlockedIssueResult{}
			ask := &blockedStepAsk{step: itemblocker.HiveStepRedispatch, args: tc.args}
			took := c.takeBlockedOwnerStep(context.Background(),
				blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
				tc.reason, ask, &res, nil)
			if !took || res.OwnerSteps != 1 {
				t.Fatalf("close request was not redispatched: took=%v result=%+v", took, res)
			}
			if joined := s.joined(); !strings.Contains(joined, "DELETE /repos/org/repo/issues/5/labels/blocked") {
				t.Fatalf("close redispatch kept the block: requests=%q", joined)
			}
		})
	}
}

// "The branch must be rebased and I may not push" is the hive's own
// update-branch, not a person's.
func TestTakeBlockedOwnerStepRebases(t *testing.T) {
	s := &ownerStepServer{timeline: coveringPRTimeline}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"the branch must be rebased and I may not push", nil, &res, nil)
	if !ok || res.OwnerSteps != 1 {
		t.Fatalf("took = %v, res = %+v", ok, res)
	}
	joined := s.joined()
	if !strings.Contains(joined, "PUT /repos/org/repo/pulls/9/update-branch") {
		t.Fatalf("the branch was not updated:\n%s", joined)
	}
	if !strings.Contains(joined, "DELETE /repos/org/repo/issues/5/labels/blocked") {
		t.Fatalf("the block was not lifted:\n%s", joined)
	}
}

// A dependency bot's branch is never updated by the hive: the bot rebases it
// itself, and a hive merge commit would stop it doing so.
func TestTakeBlockedOwnerStepRefusesDependencyBotRebase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/issues/5/timeline":
			_, _ = io.WriteString(w, `[{"event":"cross-referenced","source":{"issue":{"number":9,`+
				`"pull_request":{"url":"x"},"repository":{"full_name":"org/repo"}}}}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/repo/pulls/9":
			_, _ = io.WriteString(w, `{"number":9,"state":"open","merged":false,`+
				`"head":{"sha":"aaaaaaaaaa","ref":"renovate/config"},"base":{"ref":"main"},"body":"Closes #5",`+
				`"user":{"login":"renovate[bot]"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer srv.Close()
	c := newOwnerStepClient(t, srv)
	res := BlockedIssueResult{}
	if ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"the branch must be rebased and I may not push", nil, &res, nil); ok {
		t.Fatal("a dependency bot's branch was updated")
	}
}

// When the re-run budget is spent the report is honest again — a person must
// look at the run — so the block keeps today's handling.
func TestTakeBlockedOwnerStepRerunBudgetSpent(t *testing.T) {
	s := &ownerStepServer{runs: spentRunListing, timeline: coveringPRTimeline}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	if ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"a maintainer must rerun ci on GitHub", nil, &res, nil); ok {
		t.Fatal("an exhausted re-run budget was spent again")
	}
	if joined := s.joined(); strings.Contains(joined, "DELETE") || strings.Contains(joined, "rerun-failed-jobs") {
		t.Fatalf("a spent budget still acted:\n%s", joined)
	}
}

// A worker that pushed a branch and could not open its pull request gets the
// PR opened for it, from the branch its marker names.
func TestTakeBlockedOwnerStepOpensPRFromBranch(t *testing.T) {
	s := &ownerStepServer{timeline: `[]`, issue: `{"number":5,"title":"Fix the thing"}`,
		pushes: ownBranchPushes}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"the branch is pushed but I could not open the pull request", openPRAsk("fix/5-thing"), &res, nil)
	if !ok || res.OwnerSteps != 1 {
		t.Fatalf("took = %v, res = %+v", ok, res)
	}
	joined := s.joined()
	if !strings.Contains(joined, "POST /repos/org/repo/pulls") {
		t.Fatalf("no pull request was opened:\n%s", joined)
	}
	if !strings.Contains(joined, "DELETE /repos/org/repo/issues/5/labels/blocked") {
		t.Fatalf("the block was not lifted:\n%s", joined)
	}
	if len(s.notes) != 1 || !strings.Contains(s.notes[0], "opened #12 from branch `fix/5-thing`") {
		t.Fatalf("note = %v", s.notes)
	}
}

// ownerStepAskedAt is when the worker asked for its pull request;
// ownBranchPushes is its own push to fix/5-thing just before.
var ownerStepAskedAt = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

const ownBranchPushes = `[{"ref":"refs/heads/fix/5-thing","timestamp":"2026-12-28T11:50:00Z","actor":{"login":"contributor"}}]`

func openPRAsk(branch string) *blockedStepAsk {
	return &blockedStepAsk{step: itemblocker.HiveStepOpenPRFromBranch,
		args: map[string]string{"branch": branch}, login: "contributor", at: ownerStepAskedAt}
}

// The branch name comes from a comment, so the hive opens a pull request only
// from a branch the asking worker pushed for this issue.
func TestTakeBlockedOwnerStepRefusesABranchThatIsNotTheWorkers(t *testing.T) {
	push := func(ref, login, at string) string {
		return `{"ref":"refs/heads/` + ref + `","timestamp":"` + at + `","actor":{"login":"` + login + `"}}`
	}
	const recent, old = "2026-12-28T11:50:00Z", "2026-12-20T11:50:00Z"
	for _, tc := range []struct {
		name, branch, pushes string
		protected            bool
	}{
		{"no issue number", "release-line", `[` + push("release-line", "contributor", recent) + `]`, false},
		{"another issue's branch", "fix/6-thing", `[` + push("fix/6-thing", "contributor", recent) + `]`, false},
		{"another account's branch", "fix/5-thing", `[` + push("fix/5-thing", "someone-else", recent) + `]`, false},
		{"another account pushed first", "fix/5-thing", `[` + push("fix/5-thing", "contributor", recent) + `,` + push("fix/5-thing", "someone-else", old) + `]`, false},
		{"an old branch", "fix/5-thing", `[` + push("fix/5-thing", "contributor", old) + `]`, false},
		{"no recorded push", "fix/5-thing", `[]`, false},
		{"a protected branch", "fix/5-thing", ownBranchPushes, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &ownerStepServer{timeline: `[]`, issue: `{"number":5,"title":"Fix the thing"}`, pushes: tc.pushes, protected: tc.protected}
			c := newOwnerStepClient(t, s.start(t))
			res := BlockedIssueResult{}
			if c.takeBlockedOwnerStep(context.Background(),
				blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
				"the branch is pushed but I could not open the pull request", openPRAsk(tc.branch), &res, nil) {
				t.Fatal("the step was taken")
			}
			if joined := s.joined(); strings.Contains(joined, "POST ") || strings.Contains(joined, "DELETE ") {
				t.Fatalf("the hive wrote to GitHub:\n%s", joined)
			}
		})
	}
}

// A pull request that only mentions the issue, or an unknown author's, is not
// the one the step is taken on.
func TestTakeBlockedOwnerStepNeedsACoveringPR(t *testing.T) {
	for _, tc := range []struct{ name, body, author string }{
		{"a mention", "see #5", "contributor"},
		{"an unknown author", "Closes #5", "stranger"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &ownerStepServer{runs: failedRunListing, timeline: coveringPRTimeline, prBody: tc.body, prAuthor: tc.author}
			c := newOwnerStepClient(t, s.start(t))
			res := BlockedIssueResult{}
			for _, reason := range []string{"a maintainer must rerun ci on GitHub", "the branch must be rebased and I may not push",
				"the branch is pushed but I could not open the pull request"} {
				if c.takeBlockedOwnerStep(context.Background(),
					blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}}, reason, nil, &res, nil) {
					t.Fatalf("a step was taken for %q", reason)
				}
			}
			if joined := s.joined(); strings.Contains(joined, "POST ") || strings.Contains(joined, "PUT ") || strings.Contains(joined, "DELETE ") {
				t.Fatalf("the hive wrote to GitHub:\n%s", joined)
			}
		})
	}
}

// A step request answers only the block it was left for.
func TestStepAskBelongsToTheCurrentBlock(t *testing.T) {
	marker := itemblocker.StepRequestMarker(itemblocker.HiveStepRerunCI)
	block := BlockedOwnerMarker("the vendor must reply")
	relayBlock := block + "\n\n" + relayMarkerFooter
	type entry struct {
		minute int
		body   string
	}
	for _, tc := range []struct {
		name     string
		comments []entry
		owner    int
		want     bool
	}{
		{"in the block's own comment", []entry{{0, block + "\n" + marker}}, 0, true},
		{"after the block", []entry{{0, block}, {5, marker}}, 0, true},
		{"the worker's comment just before its relay's block", []entry{{0, marker}, {5, relayBlock}}, 1, true},
		{"long before the relay's block", []entry{{0, marker}, {60, relayBlock}}, 1, false},
		{"before a block no relay posted", []entry{{0, marker}, {5, block}}, 1, false},
		{"an earlier block's request", []entry{{0, marker}, {1, relayBlock}, {5, relayBlock}}, 2, false},
		{"answered by an earlier unblock", []entry{{0, marker}, {1, blockedUnblockedMarker}, {5, relayBlock}}, 2, false},
		{"answered since", []entry{{0, block}, {1, marker}, {5, blockedUnblockedMarker}}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var comments []*gh.IssueComment
			for _, e := range tc.comments {
				comments = append(comments, &gh.IssueComment{Body: gh.Ptr(e.body), User: &gh.User{Login: gh.Ptr("contributor")},
					CreatedAt: &gh.Timestamp{Time: ownerStepAskedAt.Add(time.Duration(e.minute) * time.Minute)}})
			}
			ask := stepAskForBlock(comments, tc.owner)
			if (ask != nil) != tc.want {
				t.Fatalf("ask = %+v, want one: %v", ask, tc.want)
			}
		})
	}
	// Even the current block's own request does not turn a person's action
	// into a step.
	if step, ok := blockedOwnerStepFor("a maintainer must add the NPM_TOKEN secret", &blockedStepAsk{step: itemblocker.HiveStepRerunCI}); ok {
		t.Fatalf("a person-only block was read as %q", step)
	}
}

// The sweep itself: an owner-action block whose reason names the hive's own
// step is lifted by the sweep taking the step, not kept for a person.
func TestReconcileBlockedIssuesTakesOwnerStep(t *testing.T) {
	s := &ownerStepServer{runs: failedRunListing, timeline: coveringPRTimeline}
	srv := s.start(t)
	c := newOwnerStepClient(t, srv)
	reason := BlockedOwnerMarker("a maintainer must rerun ci on GitHub")
	result := &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{
		"org/repo": {Issues: []RepoWorkIssue{
			{Repo: "org/repo", Number: 5, Labels: []string{BlockedLabel}, Bucket: workBucketFiltered, Reason: blockedFilterReason(reason)},
		}},
	}}
	res := ReconcileBlockedIssues(context.Background(), c, result, nil)
	if res.OwnerSteps != 1 || res.Unblocked != 0 {
		t.Fatalf("res = %+v, want one owner step taken", res)
	}
	joined := s.joined()
	// The relay's marker was read from the comments before the step was taken.
	for _, want := range []string{
		"GET /repos/org/repo/issues/5/comments",
		"POST /repos/org/repo/actions/runs/21/rerun-failed-jobs",
		"DELETE /repos/org/repo/issues/5/labels/blocked",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing call %q in:\n%s", want, joined)
		}
	}
}

// A step request in a comment counts only from the hive's own accounts, a
// trusted author or a known contributor: it makes the hive act, and a comment
// anyone can write must not (the outside-event trust rule, #27558, applied to
// step requests).
func TestStepRequestCountsOnlyFromTrustedAuthors(t *testing.T) {
	marker := itemblocker.StepRequestMarker(itemblocker.HiveStepRedispatch)
	ownerMarker := BlockedOwnerMarker("waiting on a person with the permission")
	type comment struct {
		ID          int               `json:"id"`
		Body        string            `json:"body"`
		User        map[string]string `json:"user"`
		Association string            `json:"author_association"`
		CreatedAt   time.Time         `json:"created_at"`
	}
	at := time.Date(2026, 12, 24, 13, 0, 0, 0, time.UTC)
	by := func(login, association, body string) comment {
		return comment{Body: body, User: map[string]string{"login": login}, Association: association, CreatedAt: at}
	}
	for _, tc := range []struct {
		name     string
		number   int
		comments []comment
		lifted   bool
		unnamed  bool
	}{
		{"the hive's own account", 9611, []comment{by(testBot, "NONE", ownerMarker), by(testBot, "NONE", marker)}, true, false},
		{"a known contributor", 9612, []comment{by(testBot, "NONE", ownerMarker), by("worker", "NONE", marker)}, true, false},
		{"a stranger", 9613, []comment{by(testBot, "NONE", ownerMarker), by("stranger", "NONE", marker)}, false, false},
		{"a stranger's own block", 9614, []comment{by("stranger", "NONE", BlockedOwnerMarker("needs a re-run")), by("worker", "NONE", marker)}, false, false},
		{"a hive that cannot name its accounts", 9615, []comment{by("worker", "NONE", ownerMarker), by("stranger", "NONE", marker)}, false, true},
		{"a known contributor on such a hive", 9616, []comment{by("worker", "NONE", ownerMarker), by("worker", "NONE", marker)}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holdTestPath(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
					_ = json.NewEncoder(w).Encode(tc.comments)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/timeline"):
					// No labeled event attributes this block, so the
					// wait-hold move leaves it alone: this test is about
					// whose step request the hive acts on.
					_, _ = io.WriteString(w, `[]`)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/labels/hold":
					_, _ = io.WriteString(w, `{"name":"hold"}`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
					_, _ = io.WriteString(w, `{"id":9}`)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
					_, _ = io.WriteString(w, `[]`)
				case r.Method == http.MethodDelete:
					_, _ = io.WriteString(w, `[]`)
				default:
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{}`)
				}
			}))
			defer srv.Close()
			c := testClient(t, srv.URL)
			if !tc.unnamed {
				c.appBotLogin = testBot
			}
			c.SetParkTextContributor(func(login string) bool { return login == "worker" })
			rows := []RepoWorkIssue{{Repo: "o/r", Number: tc.number, Labels: []string{BlockedLabel}, Bucket: workBucketFiltered, Reason: "blocked"}}
			res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
			if lifted := res.OwnerSteps == 1; lifted != tc.lifted || res.Errors != 0 {
				t.Fatalf("result = %+v, want lifted %v and no errors", res, tc.lifted)
			}
		})
	}
}

// hivecommons/hive#27695: a branch a worker pushed for its issue and left
// without a pull request gets one from the hive, and no other branch does.
func TestOpenPRForPushedBranch(t *testing.T) {
	at := func(ago time.Duration) string { return time.Now().Add(-ago).UTC().Format(time.RFC3339) }
	push := func(ref, login, when string) string {
		return `{"ref":"refs/heads/` + ref + `","activity_type":"push","timestamp":"` + when + `","actor":{"login":"` + login + `"}}`
	}
	const open = `{"number":5,"title":"Fix the thing","state":"open"}`
	for _, tc := range []struct {
		name, login, pushes, issue, timeline string
		protected, taskUnknown, opens        bool
	}{
		{name: "the worker's own branch", pushes: push("fix/5-thing", "contributor", at(time.Minute)), opens: true},
		{name: "pushed with the hive's token", pushes: push("fix/5-thing", "hive-test[bot]", at(time.Minute)), opens: true},
		{name: "pushed with the hive's token, for a worker without this task", taskUnknown: true, pushes: push("fix/5-thing", "hive-test[bot]", at(time.Minute))},
		{name: "the worker's own branch, without this task", taskUnknown: true, pushes: push("fix/5-thing", "contributor", at(time.Minute)), opens: true},
		{name: "a branch another turn began with the hive's token", pushes: push("fix/5-thing", "hive-test[bot]", at(time.Minute)) + "," + push("fix/5-thing", "hive-test[bot]", at(3*time.Hour))},
		{name: "another account's branch", pushes: push("fix/5-thing", "someone-else", at(time.Minute))},
		{name: "another account pushed to it too", pushes: push("fix/5-thing", "contributor", at(time.Minute)) + "," + push("fix/5-thing", "someone-else", at(2*time.Minute))},
		{name: "another issue's branch", pushes: push("fix/6-thing", "contributor", at(time.Minute))},
		{name: "pushed before this task", pushes: push("fix/5-thing", "contributor", at(3*time.Hour))},
		{name: "a protected branch", pushes: push("fix/5-thing", "contributor", at(time.Minute)), protected: true},
		{name: "an unknown contributor", login: "stranger", pushes: push("fix/5-thing", "stranger", at(time.Minute))},
		{name: "a closed issue", pushes: push("fix/5-thing", "contributor", at(time.Minute)), issue: `{"number":5,"title":"Fix the thing","state":"closed"}`},
		{name: "a pull request covers the issue", pushes: push("fix/5-thing", "contributor", at(time.Minute)), timeline: coveringPRTimeline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &ownerStepServer{timeline: `[]`, issue: open, pushes: "[" + tc.pushes + "]", protected: tc.protected}
			if tc.issue != "" {
				s.issue = tc.issue
			}
			if tc.timeline != "" {
				s.timeline = tc.timeline
			}
			login := tc.login
			if login == "" {
				login = "contributor"
			}
			c := newOwnerStepClient(t, s.start(t))
			c.SetAppBotLogin("hive-test[bot]")
			res, branch, err := c.OpenPRForPushedBranch(context.Background(), "org/repo", 5, login, time.Now().Add(-time.Hour), !tc.taskUnknown, nil)
			opened := strings.Contains(s.joined(), "POST /repos/org/repo/pulls")
			if opened != tc.opens {
				t.Fatalf("opened = %v, want %v (err %v):\n%s", opened, tc.opens, err, s.joined())
			}
			if tc.opens && (err != nil || res.Number != 12 || branch != "fix/5-thing") {
				t.Fatalf("res = %+v branch = %q err = %v", res, branch, err)
			}
		})
	}
}

// hivecommons/hive#27695: the pull request the hive opens for a pushed branch
// passes the gates of the pull request relay.
func TestOpenPRForPushedBranchAppliesTheRelayGates(t *testing.T) {
	oldWait, oldSources := pushedBranchHoldRetryWait, HoldSourcesPath
	pushedBranchHoldRetryWait = time.Millisecond
	HoldSourcesPath = filepath.Join(t.TempDir(), HoldSourcesFile)
	t.Cleanup(func() { pushedBranchHoldRetryWait, HoldSourcesPath = oldWait, oldSources })
	for _, tc := range []struct {
		name           string
		gate           func(c *Client)
		failHoldLabels int
		opens, held    bool
		wantErr        string
	}{
		{name: "no gate applies", gate: func(*Client) {}, opens: true},
		{name: "a paused repository", wantErr: "paused",
			gate: func(c *Client) { c.SetRepoPausedFunc(func(string) bool { return true }) }},
		{name: "open_prs refuses it", wantErr: "pull requests are off here", gate: func(c *Client) {
			c.SetPROpenModeGate(func(string, string, []int, string) (string, string) { return "off", "pull requests are off here" })
		}},
		{name: "writeback forbids the required hold", wantErr: "the required level hold is blocked by writeback", gate: func(c *Client) {
			c.prHoldLabel = func(string, string) bool { return true }
			c.WritebackGate().SetConfig(writeback.Config{PerRepo: map[string]writeback.RepoOverride{
				"org/repo": {Mode: writeback.RepoModeOff},
			}})
		}},
		{name: "a hold-gated level", opens: true, held: true, gate: func(c *Client) {
			c.prHoldLabel = func(string, string) bool { return true }
			c.WritebackGate().SetConfig(writeback.Config{})
		}},
		{name: "a hold label that fails once", failHoldLabels: 1, opens: true, held: true,
			gate: func(c *Client) { c.prHoldLabel = func(string, string) bool { return true } }},
		{name: "a hold label that never lands", failHoldLabels: pushedBranchHoldAttempts, opens: true, wantErr: "level hold could not be applied",
			gate: func(c *Client) { c.prHoldLabel = func(string, string) bool { return true } }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &ownerStepServer{timeline: `[]`, issue: `{"number":5,"title":"Fix the thing","state":"open"}`, failHoldLabels: tc.failHoldLabels,
				pushes: `[{"ref":"refs/heads/fix/5-thing","activity_type":"push","timestamp":"` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339) + `","actor":{"login":"contributor"}}]`}
			c := newOwnerStepClient(t, s.start(t))
			tc.gate(c)
			_, _, err := c.OpenPRForPushedBranch(context.Background(), "org/repo", 5, "contributor", time.Now().Add(-time.Hour), true, nil)
			if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
			}
			if opened := strings.Contains(s.joined(), "POST /repos/org/repo/pulls"); opened != tc.opens {
				t.Fatalf("opened = %v, want %v:\n%s", opened, tc.opens, s.joined())
			}
			if got := strings.Join(s.holdLabels, ","); (got == ReadyForReviewLabelName()) != tc.held {
				t.Fatalf("hold labels = %q, want held = %v", got, tc.held)
			}
			if noticed := len(s.notes) == 1 && IsLevelHoldNotice(s.notes[0]); noticed != tc.held {
				t.Fatalf("notes = %q, want a level-hold notice: %v", s.notes, tc.held)
			}
		})
	}
}

// A maintainer's soak checklist (ops-tracking) is never moved onto the hold
// label by the owner-action wait move (hivecommons/hive#29179): like its
// recheck date, an owner action a soak checklist names ends in evidence, not
// a hold (hivecommons/hive#13311). A plain owner-action wait beside it moves.
func TestReconcileBlockedIssuesOwnerActionSoakChecklistStaysBlocked(t *testing.T) {
	holdTestPath(t)
	reason := BlockedOwnerMarker("the owner to rotate the token")
	var mu sync.Mutex
	var calls []string
	comments := map[string][]string{
		"/repos/o/r/issues/71/comments": {reason},
		"/repos/o/r/issues/72/comments": {reason},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			out := []map[string]any{}
			for i, b := range comments[r.URL.Path] {
				out = append(out, map[string]any{"id": i + 1, "user": map[string]any{"login": testBot}, "body": b})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/timeline"):
			// The move reads who applied `blocked` before it claims the
			// label is the hive's: the relay applied both of these.
			_, _ = io.WriteString(w, `[{"event":"labeled","created_at":"2027-01-01T09:00:00Z","label":{"name":"blocked"},"actor":{"login":"`+testBot+`","type":"Bot"}}]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/labels/hold":
			_, _ = io.WriteString(w, `{"name":"hold"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			comments[r.URL.Path] = append(comments[r.URL.Path], payload.Body)
			_, _ = io.WriteString(w, `{"id":9}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodDelete:
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer srv.Close()
	c := testClient(t, srv.URL)
	c.appBotLogin = testBot
	rows := []RepoWorkIssue{
		// The soak checklist: an ops-tracking row whose newest marker names
		// an owner action stays blocked, untouched.
		{Repo: "o/r", Number: 71, Labels: []string{BlockedLabel}, Bucket: workBucketFiltered, Reason: blockedFilterReason(reason), OpsTracking: true},
		// A plain owner-action wait beside it moves onto the hold label.
		{Repo: "o/r", Number: 72, Labels: []string{BlockedLabel}, Bucket: workBucketFiltered, Reason: blockedFilterReason(reason)},
	}
	res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
	if res.Held != 1 || res.Errors != 0 {
		t.Fatalf("result = %+v, want Held=1 Errors=0", res)
	}
	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(calls, "\n")
	for _, unwanted := range []string{
		"POST /repos/o/r/issues/71/labels",
		"DELETE /repos/o/r/issues/71/labels/blocked",
		"POST /repos/o/r/issues/71/comments",
	} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("soak checklist touched by the move: %q in:\n%s", unwanted, joined)
		}
	}
	if n := strings.Count(joined, "POST /repos/o/r/issues/72/labels"); n != 1 {
		t.Errorf("issue 72 held %d times, want 1:\n%s", n, joined)
	}
	if n := strings.Count(joined, "DELETE /repos/o/r/issues/72/labels/blocked"); n != 1 {
		t.Errorf("issue 72 unblocked %d times, want 1:\n%s", n, joined)
	}
	note := comments["/repos/o/r/issues/72/comments"]
	if len(note) != 2 || !strings.Contains(note[1], blockedWaitHoldMarker) {
		t.Errorf("issue 72 notes = %q, want the held-wait note", note)
	}
	if wait, ok := blockedWaitHoldRecordFor("o/r", 71); ok {
		t.Errorf("soak checklist recorded a wait = %+v, want none", wait)
	}
}
