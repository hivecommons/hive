package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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
	mu    sync.Mutex
	calls []string
	notes []string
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
			_, _ = io.WriteString(w, `{"number":9,"state":"open","merged":false,`+
				`"head":{"sha":"aaaaaaaaaa","ref":"fix/thing"},"base":{"ref":"main"},`+
				`"user":{"login":"contributor"}}`)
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

// The structured marker a worker leaves wins over the reason's phrasing, and
// a redispatch needs no pull request: lifting the block is the re-offer.
func TestTakeBlockedOwnerStepWorkerMarkerRedispatches(t *testing.T) {
	s := &ownerStepServer{}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	bodies := []string{"working\n" + itemblocker.StepRequestMarker(itemblocker.HiveStepRedispatch)}
	ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"the queue is empty", bodies, &res, nil)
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
				`"head":{"sha":"aaaaaaaaaa","ref":"renovate/config"},"base":{"ref":"main"},`+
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
	s := &ownerStepServer{timeline: `[]`, issue: `{"number":5,"title":"Fix the thing"}`}
	c := newOwnerStepClient(t, s.start(t))
	res := BlockedIssueResult{}
	bodies := []string{"pushed\n" + itemblocker.StepRequestMarker(itemblocker.HiveStepOpenPRFromBranch, "branch", "fix/thing")}
	ok := c.takeBlockedOwnerStep(context.Background(),
		blockedIssueTarget{repo: "org/repo", number: 5, labels: []string{BlockedLabel}},
		"the branch is pushed but I could not open the pull request", bodies, &res, nil)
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
	if len(s.notes) != 1 || !strings.Contains(s.notes[0], "opened #12 from branch `fix/thing`") {
		t.Fatalf("note = %v", s.notes)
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
	}{
		{"the hive's own account", 9611, []comment{by(testBot, "NONE", ownerMarker), by(testBot, "NONE", marker)}, true},
		{"a known contributor", 9612, []comment{by(testBot, "NONE", ownerMarker), by("worker", "NONE", marker)}, true},
		{"a stranger", 9613, []comment{by(testBot, "NONE", ownerMarker), by("stranger", "NONE", marker)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
					_ = json.NewEncoder(w).Encode(tc.comments)
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
					_, _ = io.WriteString(w, `{"id":9}`)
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
			c.SetParkTextContributor(func(login string) bool { return login == "worker" })
			rows := []RepoWorkIssue{{Repo: "o/r", Number: tc.number, Labels: []string{BlockedLabel}, Bucket: workBucketFiltered, Reason: "blocked"}}
			res := ReconcileBlockedIssues(context.Background(), c, &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{"o/r": {Issues: rows}}}, nil)
			if lifted := res.OwnerSteps == 1; lifted != tc.lifted || res.Errors != 0 {
				t.Fatalf("result = %+v, want lifted %v and no errors", res, tc.lifted)
			}
		})
	}
}
