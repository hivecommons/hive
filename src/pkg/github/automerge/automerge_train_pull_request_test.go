package automerge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/reviewgate"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// hivecommons/hive#26268: on a base with no usable native merge queue, a
// merge train's ready members land as one pull request — a branch that
// merges their exact heads onto the base tip, tested once, merged with a
// merge commit — instead of one front at a time with a refresh per
// member. These tests pin the batch selection, the build, the green
// landing, the bisection of a red batch, the ejection of a member that
// fails alone, the void on a moved base, the proof timeout fallback, the
// sibling park reason, the current-base bypass, and that a hive that has
// not opted in sees none of it.

// ---- fixtures ----

// trainPRSHA builds a 40-character SHA for an index.
func trainPRSHA(n int) string { return fmt.Sprintf("%040d", n) }

// trainPRFake is the forge fake: branches, merge commits and pull
// requests in memory, wrapping the real transport (hold labels, audits).
type trainPRFake struct {
	Transport
	allowMergeCommit bool
	baseTip          string
	// conflictHeads make MergeIntoTrainBranch refuse with a conflict.
	conflictHeads map[string]bool
	// workflowHeads make it refuse a workflow change the App may not push.
	workflowHeads map[string]bool
	// branches maps a branch name to its tip.
	branches map[string]string
	// mergedHeads records, per branch, the heads merged into it in order.
	mergedHeads map[string][]string
	// prs holds the pull requests by number; open ones are listed.
	prs map[int]*gh.PullRequest
	// bodies holds the bodies the engine opened the train PRs with.
	bodies map[int]string
	// nextNumber is the number the next opened train pull request takes.
	nextNumber int

	opened   []int
	merged   []int
	closed   []int
	created  []string
	deleted  []string
	audits   []string
	mergeErr error
	// markAfter is how many reads of a member after the landing still say
	// open: GitHub marks members merged a moment later.
	markAfter int
	openErr   error
	listErr   error
	// deleteErr makes DeleteTrainBranch fail (a refused delete, not a
	// missing branch: the client reports a missing branch as success).
	deleteErr error
}

func newTrainPRFake(base Transport) *trainPRFake {
	return &trainPRFake{
		Transport:        base,
		allowMergeCommit: true,
		baseTip:          trainPRSHA(1),
		conflictHeads:    map[string]bool{},
		branches:         map[string]string{},
		mergedHeads:      map[string][]string{},
		prs:              map[int]*gh.PullRequest{},
		bodies:           map[int]string{},
		nextNumber:       500,
	}
}

func (f *trainPRFake) CreateTrainBranch(ctx context.Context, repo, branch, sha string) error {
	if _, ok := f.branches[branch]; ok {
		return fmt.Errorf("reference %s already exists", branch)
	}
	f.branches[branch] = sha
	f.created = append(f.created, branch)
	return nil
}

func (f *trainPRFake) DeleteTrainBranch(ctx context.Context, repo, branch string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.branches, branch)
	f.deleted = append(f.deleted, branch)
	return nil
}

func (f *trainPRFake) ReadBranchSHA(ctx context.Context, repo, branch string) (string, error) {
	if branch == "main" {
		return f.baseTip, nil
	}
	sha, ok := f.branches[branch]
	if !ok {
		return "", fmt.Errorf("no such branch %s", branch)
	}
	return sha, nil
}

func (f *trainPRFake) MergeIntoTrainBranch(ctx context.Context, repo, branch, head, message string) (string, error) {
	if f.conflictHeads[head] && len(f.mergedHeads[branch]) > 0 {
		return "", github.ErrTrainBranchConflict
	}
	if f.workflowHeads[head] {
		return "", &gh.ErrorResponse{
			Response: &http.Response{StatusCode: http.StatusForbidden, Request: &http.Request{}},
			Message:  "refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission",
		}
	}
	tip := trainPRSHA(300 + len(f.mergedHeads[branch]))
	f.mergedHeads[branch] = append(f.mergedHeads[branch], head)
	f.branches[branch] = tip
	return tip, nil
}

func (f *trainPRFake) OpenTrainPullRequest(ctx context.Context, repo, branch, base, title, body string) (int, error) {
	if f.openErr != nil {
		return 0, f.openErr
	}
	n := f.nextNumber
	f.nextNumber++
	f.prs[n] = &gh.PullRequest{
		Number: gh.Ptr(n), State: gh.Ptr("open"), Draft: gh.Ptr(false), Merged: gh.Ptr(false),
		Head: &gh.PullRequestBranch{Ref: gh.Ptr(branch), SHA: gh.Ptr(f.branches[branch])},
		Base: &gh.PullRequestBranch{Ref: gh.Ptr(base), SHA: gh.Ptr(f.baseTip)},
		Body: gh.Ptr(body),
	}
	f.bodies[n] = body
	f.opened = append(f.opened, n)
	return n, nil
}

func (f *trainPRFake) ReadTrainPullRequest(ctx context.Context, repo string, number int) (*gh.PullRequest, error) {
	pr, ok := f.prs[number]
	if !ok {
		return nil, fmt.Errorf("no such pull request #%d", number)
	}
	if pr.GetMerged() && f.markAfter > 0 && !strings.HasPrefix(pr.GetHead().GetRef(), github.TrainPRBranchPrefix) {
		f.markAfter--
		open := *pr
		open.State, open.Merged = gh.Ptr("open"), gh.Ptr(false)
		return &open, nil
	}
	// A fresh read: the head is whatever the branch holds, the state is the
	// stored one. base.sha stays at the tip the pull request was opened on,
	// as on GitHub.
	out := *pr
	if sha, ok := f.branches[pr.GetHead().GetRef()]; ok {
		out.Head = &gh.PullRequestBranch{Ref: pr.Head.Ref, SHA: gh.Ptr(sha)}
	}
	return &out, nil
}

func (f *trainPRFake) MergeTrainPullRequest(ctx context.Context, repo string, number int, head string) (string, error) {
	if f.mergeErr != nil {
		return "", f.mergeErr
	}
	pr := f.prs[number]
	pr.State = gh.Ptr("closed")
	pr.Merged = gh.Ptr(true)
	mergeSHA := trainPRSHA(900 + number)
	pr.MergeCommitSHA = gh.Ptr(mergeSHA)
	f.merged = append(f.merged, number)
	// GitHub marks every member merged: its head commit is now an
	// ancestor of the base.
	if s, ok := parseTrainPRMarker(f.bodies[number]); ok {
		for _, m := range s.Members {
			if member, ok := f.prs[m.PR]; ok {
				member.State = gh.Ptr("closed")
				member.Merged = gh.Ptr(true)
				member.MergeCommitSHA = gh.Ptr(mergeSHA)
			}
		}
	}
	return mergeSHA, nil
}

func (f *trainPRFake) CloseTrainPullRequest(ctx context.Context, repo string, number int) error {
	f.prs[number].State = gh.Ptr("closed")
	f.closed = append(f.closed, number)
	return nil
}

func (f *trainPRFake) ListOpenTrainPullRequests(ctx context.Context, repo, base string) ([]*gh.PullRequest, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []*gh.PullRequest
	for n, pr := range f.prs {
		if pr.GetState() == "open" && strings.HasPrefix(pr.GetHead().GetRef(), github.TrainPRBranchPrefix) && pr.GetBase().GetRef() == base {
			fresh, _ := f.ReadTrainPullRequest(ctx, repo, n)
			out = append(out, fresh)
		}
	}
	return out, nil
}

func (f *trainPRFake) ReadAllowMergeCommit(ctx context.Context, repo string) (bool, error) {
	return f.allowMergeCommit, nil
}

func (f *trainPRFake) RecordPRMergedAudit(repo string, number int, method, sha, path string) {
	f.audits = append(f.audits, strconv.Itoa(number)+":"+method)
}

// trainPRMemberPR is one seated member's pull request as the fake reads it.
func trainPRMemberPR(number int, head string, labels ...string) *gh.PullRequest {
	var ls []*gh.Label
	for _, l := range labels {
		ls = append(ls, &gh.Label{Name: gh.Ptr(l)})
	}
	return &gh.PullRequest{
		Number: gh.Ptr(number), State: gh.Ptr("open"), Draft: gh.Ptr(false),
		Head:   &gh.PullRequestBranch{Ref: gh.Ptr("b"), SHA: gh.Ptr(head)},
		Base:   &gh.PullRequestBranch{Ref: gh.Ptr("main")},
		Labels: ls,
	}
}

// trainPRStatuses are the commit statuses the server reports on every head.
var trainPRStatuses []map[string]string

// trainPRStatusesFor, when set, serves the commit statuses per head SHA in
// place of trainPRStatuses: a test can keep a merge gate green on the
// members' heads and pending on the train's own (review of
// hivecommons/hive#28352).
var trainPRStatusesFor func(sha string) []map[string]string

// trainPRRequiredContexts, when set, is the base branch's required-check
// policy; nil leaves the branch unprotected, required checks unreadable.
var trainPRRequiredContexts []string

// trainPRTestServer serves the CI reads commitCIForPRSkipping makes on a
// head: the base branch, its required-check policy (unprotected unless
// trainPRRequiredContexts says otherwise), and per-SHA check runs the test
// controls.
func trainPRTestServer(t *testing.T, checks func(sha string) []map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch {
		case r.URL.Path == "/repos/acme/widget/branches/main":
			json.NewEncoder(w).Encode(map[string]any{"name": "main", "protected": false, "commit": map[string]string{"sha": trainPRSHA(1)}})
		case trainPRLandFiles != nil && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/compare/"):
			json.NewEncoder(w).Encode(trainPRLandCompare(r.URL.Path))
		case trainPRLandFiles != nil && strings.HasSuffix(r.URL.Path, "/files"):
			number := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/pulls/"), "/files")
			json.NewEncoder(w).Encode(trainPRLandFileList(trainPRLandFiles[number]))
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widget/compare/"):
			json.NewEncoder(w).Encode(map[string]any{"status": "diverged", "ahead_by": 0, "behind_by": 5, "base_commit": map[string]string{"sha": trainPRSHA(1)}, "commits": []any{}, "files": []any{}})
		case r.URL.Path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			if trainPRRequiredContexts != nil {
				json.NewEncoder(w).Encode(map[string]any{"contexts": append([]string{}, trainPRRequiredContexts...)})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "Branch not protected"})
		case r.URL.Path == "/repos/acme/widget/rules/branches/main":
			json.NewEncoder(w).Encode([]any{})
		case r.URL.Path == "/repos/acme/widget/issues":
			// The open pull requests that wear the merge-train hold label
			// (automerge_train_pull_request_tide_test.go).
			json.NewEncoder(w).Encode(trainTideLabelled)
		case strings.HasSuffix(r.URL.Path, "/status"):
			statuses := trainPRStatuses
			if trainPRStatusesFor != nil {
				sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/commits/"), "/status")
				statuses = trainPRStatusesFor(sha)
			}
			json.NewEncoder(w).Encode(map[string]any{"state": "success", "total_count": len(statuses), "statuses": append([]map[string]string{}, statuses...)})
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widget/commits/"), "/check-runs")
			json.NewEncoder(w).Encode(map[string]any{"total_count": len(checks(sha)), "check_runs": checks(sha)})
		default:
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"message": "not found: " + r.URL.Path})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func trainPRGreen() []map[string]any {
	return []map[string]any{{"name": "ci", "status": "completed", "conclusion": "success", "started_at": "2026-12-01T00:00:00Z"}}
}

// trainPRAllGreen serves every head green, for trainPRFixture.
func trainPRAllGreen(string) []map[string]any { return trainPRGreen() }

func trainPRRed() []map[string]any {
	return []map[string]any{{"name": "ci", "status": "completed", "conclusion": "failure", "started_at": "2026-12-01T00:00:00Z"}}
}

func trainPRPending() []map[string]any {
	return []map[string]any{{"name": "ci", "status": "in_progress", "started_at": "2026-12-01T00:00:00Z"}}
}

// trainPRFixture is an engine over the fake forge and the CI server, with
// the train pull request policy on for acme/widget. checks serves every
// head: the tests pass member heads green and control the train branch
// heads (SHA numbers from 300 up) separately.
func trainPRFixture(t *testing.T, checks func(sha string) []map[string]any) (*Engine, *trainPRFake) {
	t.Helper()
	prev := changesRequestedCheck
	changesRequestedCheck = func(context.Context, *gh.Client, string, string, int) ([]reviewgate.Block, error) { return nil, nil }
	t.Cleanup(func() { changesRequestedCheck = prev })
	srv := trainPRTestServer(t, checks)
	c := newAutoMergeSweepClient(srv.URL)
	fake := newTrainPRFake(c.transport)
	c.transport = fake
	c.trainPullRequestPolicy = func() TrainPullRequestPolicy {
		return TrainPullRequestPolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}, ProofTTL: time.Hour, CheckEvery: 0}
	}
	return c, fake
}

// trainPRHeadChecks serves the member heads green and the train branch
// heads (the fake numbers them from 300 up) with the given result.
func trainPRHeadChecks(train func() []map[string]any) func(sha string) []map[string]any {
	return func(sha string) []map[string]any {
		n, _ := strconv.Atoi(strings.TrimLeft(sha, "0"))
		if n >= 300 {
			return train()
		}
		return trainPRGreen()
	}
}

// trainPRPlanFixture builds a lane plan with one train of the given
// numbers on main, every member seated and ready.
func trainPRPlanFixture(numbers ...int) (*mergeTrainPlan, *gh.PullRequest) {
	seated := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var members []mergeTrainMember
	for i, n := range numbers {
		members = append(members, mergeTrainMember{
			Number: n, Base: "main", Head: "b", HeadSHA: trainPRSHA(n), Files: []string{"shared.go"},
			MergeableState: "clean", Readiness: mergeTrainReadinessReady,
			SeatedSince: seated.Add(time.Duration(i) * time.Minute),
		})
	}
	groups := groupMergeTrains(members)
	plan := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "acme/widget", owner: "acme", repo: "widget", groups: groups, byNumber: map[int]*mergeTrainGroup{}}
	for _, g := range groups {
		for _, n := range g.Order {
			plan.byNumber[n] = &g
		}
	}
	front := &gh.PullRequest{
		Number: gh.Ptr(numbers[0]), State: gh.Ptr("open"), Draft: gh.Ptr(false),
		Head: &gh.PullRequestBranch{Ref: gh.Ptr("b"), SHA: gh.Ptr(trainPRSHA(numbers[0]))},
		Base: &gh.PullRequestBranch{Ref: gh.Ptr("main"), SHA: gh.Ptr(trainPRSHA(1))},
	}
	return plan, front
}

// trainPRContext installs the plan for number, as the lane's
// mergeTrainEvalContext would.
func trainPRContext(plan *mergeTrainPlan, number int) context.Context {
	return context.WithValue(context.Background(), mergeTrainPlanKey{}, mergeTrainPlanContext{plan: plan, number: number})
}

// trainPRSeedMembers registers the members' pull requests with the fake.
func trainPRSeedMembers(fake *trainPRFake, numbers ...int) {
	for _, n := range numbers {
		fake.prs[n] = trainPRMemberPR(n, trainPRSHA(n))
	}
}

// ---- pure planning ----

func TestTrainPREligiblePrefixStopsAtIneligibleMember(t *testing.T) {
	plan, _ := trainPRPlanFixture(10, 11, 12, 13)
	g, ok := plan.group(10)
	if !ok {
		t.Fatal("no train")
	}
	// A member further back is unready: the prefix stops before it.
	m := g.members[12]
	m.Readiness = mergeTrainReadinessUnready
	g.members[12] = m
	got := trainPREligible(g)
	if len(got) != 2 || got[0] != 10 || got[1] != 11 {
		t.Fatalf("eligible prefix = %v, want [10 11]", got)
	}
}

func TestTrainPRBatchCapsAndExcludes(t *testing.T) {
	c, _ := trainPRFixture(t, trainPRAllGreen)
	plan, _ := trainPRPlanFixture(10, 11, 12, 13, 14)
	g, _ := plan.group(10)
	got := c.trainPRBatch(g, 3, map[int]bool{11: true})
	if len(got) != 3 || got[0].PR != 10 || got[1].PR != 12 || got[2].PR != 13 {
		t.Fatalf("batch = %+v, want 10, 12, 13 (11 excluded)", got)
	}
	for _, m := range got {
		if m.Head != trainPRSHA(m.PR) {
			t.Fatalf("batch member %+v pins the wrong head", m)
		}
	}
}

func TestTrainPRBisectHalves(t *testing.T) {
	members := []trainPRMemberRef{{PR: 1}, {PR: 2}, {PR: 3}, {PR: 4}}
	got := trainPRBisect(members)
	if len(got) != 2 || got[0].PR != 1 || got[1].PR != 2 {
		t.Fatalf("bisect(4) = %+v, want the first half 1, 2", got)
	}
	if got := trainPRBisect([]trainPRMemberRef{{PR: 1}}); len(got) != 1 {
		t.Fatalf("bisect(1) = %+v, want the member itself", got)
	}
}

func TestTrainPRMarkerRoundTrip(t *testing.T) {
	s := trainPRSession{Base: "main", BaseSHA: trainPRSHA(1), HeadSHA: trainPRSHA(9), Members: []trainPRMemberRef{{PR: 10, Head: trainPRSHA(10)}, {PR: 11, Head: trainPRSHA(11)}}, Builds: 2}
	body := "intro\n" + trainPRMarker(&s) + "\n"
	got, ok := parseTrainPRMarker(body)
	if !ok {
		t.Fatal("marker did not parse")
	}
	if got.Base != s.Base || got.BaseSHA != s.BaseSHA || got.HeadSHA != s.HeadSHA || got.Builds != 2 || len(got.Members) != 2 || got.Members[1].PR != 11 {
		t.Fatalf("parsed marker = %+v, want the session back", got)
	}
	if _, ok := parseTrainPRMarker("no marker here"); ok {
		t.Fatal("a body without a marker parsed")
	}
	if _, ok := parseTrainPRMarker("<!-- hive-train {\"v\":1,\"base\":\"main\"} -->"); ok {
		t.Fatal("a malformed marker parsed")
	}
}

func TestTrainPRReasonsReadAsMergeQueueWaits(t *testing.T) {
	open := trainPROpenReason(31, 2, 3)
	if !strings.HasPrefix(open, "train-pr:open#31:2/3") {
		t.Fatalf("open reason = %q", open)
	}
	if !stageengine.MergeQueueReason(open) || !stageengine.MergeQueueReason(trainPRMergedReason(31)) {
		t.Fatal("train-pr reasons must read as merge-queue waits (stage 100)")
	}
	if got := mergeTrainReadinessOf(open); got != mergeTrainReadinessReady {
		t.Fatalf("readiness of %q = %d, want ready", open, got)
	}
}

// ---- serving and the merge point ----

func TestTrainPRNotOptedInChangesNothing(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	c.trainPullRequestPolicy = nil
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if reason != "" || err != nil {
		t.Fatalf("reason/err = %q/%v, want nothing: the policy is off", reason, err)
	}
	if len(fake.opened) != 0 || len(fake.created) != 0 {
		t.Fatal("a hive that has not opted in built a train pull request")
	}
}

func TestTrainPRNativeQueueWins(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	c.nativeMergeQueuePolicy = func() NativeMergeQueuePolicy {
		return NativeMergeQueuePolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}}
	}
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if reason != "" || err != nil {
		t.Fatalf("reason/err = %q/%v, want nothing: the native queue owns the base", reason, err)
	}
	if len(fake.opened) != 0 {
		t.Fatal("a train pull request was built on a native-queue base")
	}
}

func TestTrainPRTrainOfOneMergesOrdinarily(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, front := trainPRPlanFixture(10)
	// groupMergeTrains drops groups of one, so a lone PR is in no train.
	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if reason != "" || err != nil {
		t.Fatalf("reason/err = %q/%v, want nothing: a train of one gains nothing", reason, err)
	}
	if len(fake.opened) != 0 {
		t.Fatal("a train of one built a train pull request")
	}
}

func TestTrainPRBuildOpensOnePullRequestForTheBatch(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(fake.opened) != 1 {
		t.Fatalf("opened %d pull requests, want 1", len(fake.opened))
	}
	number := fake.opened[0]
	if !strings.HasPrefix(reason, "train-pr:open#"+strconv.Itoa(number)+":1/3") {
		t.Fatalf("front reason = %q, want train-pr:open#%d:1/3", reason, number)
	}
	branch := github.TrainPRBranchName("main", 10)
	if len(fake.mergedHeads[branch]) != 3 {
		t.Fatalf("branch merged %v, want the three member heads in train order", fake.mergedHeads[branch])
	}
	for i, n := range []int{10, 11, 12} {
		if fake.mergedHeads[branch][i] != trainPRSHA(n) {
			t.Fatalf("merge %d = %s, want member #%d's exact head", i, fake.mergedHeads[branch][i], n)
		}
	}
	body := fake.bodies[number]
	if !strings.Contains(body, "<!-- hive-train ") || !strings.Contains(body, "#10") {
		t.Fatalf("body %q carries no marker or members", body)
	}
	// No member branch was touched and nothing merged yet.
	if len(fake.merged) != 0 {
		t.Fatal("a member merged before the train pull request was green")
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 3 || s.BaseSHA != fake.baseTip {
		t.Fatalf("session = %+v, want three members pinned to the base tip", s)
	}

	// A member parks behind the open train pull request, naming it.
	if got := c.mergeTrainSkip(plan, 12); !strings.HasPrefix(got, "train-pr:open#"+strconv.Itoa(number)+":3/3") {
		t.Fatalf("sibling reason = %q, want the open train pull request's", got)
	}
}

// A branch left over from a lost session does not stop the build: it is
// deleted and the branch is created again from the current base tip.
func TestTrainPRBuildReplacesALeftOverBranch(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, front := trainPRPlanFixture(10, 11)
	trainPRSeedMembers(fake, 10, 11)
	branch := github.TrainPRBranchName("main", 10)
	fake.branches[branch] = trainPRSHA(77)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(fake.opened) != 1 || !strings.HasPrefix(reason, "train-pr:open#") {
		t.Fatalf("opened %v, reason %q; want one train pull request built over the left-over branch", fake.opened, reason)
	}
	if len(fake.deleted) == 0 || fake.deleted[0] != branch {
		t.Fatalf("deleted %v, want the left-over branch deleted before the build", fake.deleted)
	}
	if len(fake.mergedHeads[branch]) != 2 {
		t.Fatalf("branch merged %v, want both member heads", fake.mergedHeads[branch])
	}
}

// A delete GitHub really refuses (not a missing branch) still fails the
// build: nothing is created or opened, and the base cools down.
func TestTrainPRBuildFailsWhenTheLeftOverBranchCannotBeDeleted(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, front := trainPRPlanFixture(10, 11)
	trainPRSeedMembers(fake, 10, 11)
	fake.deleteErr = &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}, Message: "Resource not accessible by integration"}

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil || reason != "" {
		t.Fatalf("reason = %q, err = %v; want the front left to the ordinary drain", reason, err)
	}
	if len(fake.created) != 0 || len(fake.opened) != 0 {
		t.Fatalf("created %v, opened %v; want nothing built after a refused delete", fake.created, fake.opened)
	}
	if c.trainPRServesBase("acme", "widget", "main") {
		t.Fatal("the base is still served after a failed build, want the build cooldown")
	}
}

func TestTrainPRConflictingMemberShrinksTheBatch(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	fake.conflictHeads[trainPRSHA(12)] = true
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 || s.Members[0].PR != 10 || s.Members[1].PR != 11 {
		t.Fatalf("session = %+v, want 10 and 11 (12 conflicts)", s)
	}
	if !strings.HasPrefix(reason, "train-pr:open#") {
		t.Fatalf("reason = %q", reason)
	}
}

func TestTrainPRHeldMemberLeavesTheBatch(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	// A hold label landed on the middle member after its verdict.
	fake.prs[11] = trainPRMemberPR(11, trainPRSHA(11), "hold")

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 || s.Members[0].PR != 10 || s.Members[1].PR != 12 {
		t.Fatalf("session = %+v, want 10 and 12: the held member is left out and the one behind it rides", s)
	}
	if !strings.HasPrefix(reason, "train-pr:open#") {
		t.Fatalf("reason = %q, want the open train pull request's", reason)
	}
}

func TestTrainPRNoMergeCommitsIsNotServed(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	fake.allowMergeCommit = false
	plan, front := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if reason != "" || len(fake.opened) != 0 {
		t.Fatalf("reason = %q, opened = %v: a squash-only repository cannot land a train pull request", reason, fake.opened)
	}
	if until := c.trainPRCooldownUntil(trainPRSessionKey("acme", "widget", "main")); !until.After(c.clock()) {
		t.Fatal("the base was not cooled down after the merge-method refusal")
	}
}

// ---- reconcile ----

// trainPRReconcileFixture builds a session by running the front once. The
// train branch heads answer with train; the member heads are green.
func trainPRReconcileFixture(t *testing.T, train func() []map[string]any, numbers ...int) (*Engine, *trainPRFake, *mergeTrainPlan, *gh.PullRequest, int) {
	return trainPRReconcileFixtureChecks(t, trainPRHeadChecks(train), numbers...)
}

// trainPRReconcileFixtureChecks is trainPRReconcileFixture over a per-head
// checks server, for a test whose member heads carry more than the verdict
// the train heads differ in (a required check the policy names, review of
// hivecommons/hive#28352).
func trainPRReconcileFixtureChecks(t *testing.T, checks func(sha string) []map[string]any, numbers ...int) (*Engine, *trainPRFake, *mergeTrainPlan, *gh.PullRequest, int) {
	t.Helper()
	c, fake := trainPRFixture(t, checks)
	plan, front := trainPRPlanFixture(numbers...)
	trainPRSeedMembers(fake, numbers...)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, numbers[0]), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(fake.opened) != 1 {
		t.Fatalf("opened = %v, want one train pull request", fake.opened)
	}
	return c, fake, plan, front, fake.opened[0]
}

func TestTrainPRGreenMergesOnceAndMarksEveryMember(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !strings.HasPrefix(reason, "train-pr:merged#"+strconv.Itoa(number)) {
		t.Fatalf("reason = %q, want train-pr:merged#%d", reason, number)
	}
	if len(fake.merged) != 1 || fake.merged[0] != number {
		t.Fatalf("merged = %v, want only the train pull request #%d", fake.merged, number)
	}
	for _, n := range []int{10, 11, 12} {
		if !fake.prs[n].GetMerged() {
			t.Fatalf("member #%d was not marked merged", n)
		}
	}
	if len(fake.audits) != 3 {
		t.Fatalf("audits = %v, want one per member", fake.audits)
	}
	if s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main")); s != nil {
		t.Fatalf("session = %+v, want it cleared after the merge", s)
	}
	if len(fake.deleted) == 0 {
		t.Fatal("the train branch was not deleted after the merge")
	}
}

func TestTrainPRPendingParksUntilGreen(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRPending, 10, 11, 12)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !strings.HasPrefix(reason, "train-pr:open#"+strconv.Itoa(number)+":1/3") {
		t.Fatalf("reason = %q, want the open park reason", reason)
	}
	if len(fake.merged) != 0 || len(fake.closed) != 0 {
		t.Fatal("a pending train pull request was merged or closed")
	}
}

func TestTrainPRRedBisectsTheBatch(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRRed, 10, 11, 12, 13)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// The batch of four halves to the front two.
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 || s.Members[0].PR != 10 || s.Members[1].PR != 11 {
		t.Fatalf("session = %+v, want the front half 10, 11", s)
	}
	if s.Builds != 2 {
		t.Fatalf("builds = %d, want 2 (the first plus the bisection rebuild)", s.Builds)
	}
	if len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v, want the failed train pull request closed", fake.closed)
	}
	if !strings.HasPrefix(reason, "train-pr:open#") {
		t.Fatalf("reason = %q, want the rebuilt train pull request's", reason)
	}
}

func TestTrainPRSingletonCulpritLeavesTheTrain(t *testing.T) {
	c, _, plan, front, _ := trainPRReconcileFixture(t, trainPRRed, 10, 11, 12)
	// Bisect one: the batch of three halves to 10, 11.
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("first bisect: %v", err)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 2 {
		t.Fatalf("session = %+v, want the half 10, 11", s)
	}
	// Bisect two: the half halves to the singleton 10, which a bisection
	// may test alone.
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("second bisect: %v", err)
	}
	s = c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || len(s.Members) != 1 || s.Members[0].PR != 10 {
		t.Fatalf("session = %+v, want the singleton 10", s)
	}
	// Bisect three: the singleton fails alone and is the culprit.
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("third bisect: %v", err)
	}
	v, ok := c.mergeTrainVerdictFor(stageLaneSelf, "acme", "widget", 10, trainPRSHA(10))
	if !ok || !v.blocked || !strings.HasPrefix(v.reason, "required-check-failing:") {
		t.Fatalf("culprit verdict = %+v, want required-check-failing and blocked", v)
	}
	// The train rebuilds without the culprit.
	s = c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil {
		t.Fatal("the train did not rebuild after the culprit left")
	}
	for _, m := range s.Members {
		if m.PR == 10 {
			t.Fatalf("rebuilt session = %+v still carries the culprit", s.Members)
		}
	}
}

func TestTrainPRBaseMovedVoidsAndRebuilds(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)

	fake.baseTip = trainPRSHA(2)
	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v, want the voided train pull request #%d", fake.closed, number)
	}
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil || s.BaseSHA != trainPRSHA(2) {
		t.Fatalf("session = %+v, want a rebuild from the new tip", s)
	}
	if !strings.HasPrefix(reason, "train-pr:open#") {
		t.Fatalf("reason = %q, want the rebuilt train pull request's", reason)
	}
}

func TestTrainPRProofTimeoutFallsBackToTheDrain(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRPending, 10, 11, 12)

	// Age the session past the proof TTL.
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	built := s.BuiltAt
	c.now = func() time.Time { return built.Add(2 * time.Hour) }

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if reason != "" {
		t.Fatalf("reason = %q, want the ordinary path after the proof timed out", reason)
	}
	if len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v, want the stalled train pull request closed", fake.closed)
	}
	if s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main")); s != nil {
		t.Fatal("the session survived its proof timeout")
	}
}

func TestTrainPRReviewRefusalParksForAPerson(t *testing.T) {
	c, fake, plan, front, _ := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)
	fake.mergeErr = &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusMethodNotAllowed}, Message: "At least 1 approving review is required"}

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if reason != prstage.AutoMergeReasonMergeRefusedReview {
		t.Fatalf("reason = %q, want merge-refused:review-required", reason)
	}
	if len(fake.merged) != 0 {
		t.Fatal("the refused merge went through")
	}
	if s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main")); s == nil {
		t.Fatal("the session was dropped on a review refusal; the train pull request is only waiting for a person")
	}
}

func TestTrainPRAdoptsAnOpenPullRequestAfterARestart(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)
	// The process restarts: the in-memory session is gone, the pull
	// request is open on GitHub with its marker.
	c.trainPRClearSession(trainPRSessionKey("acme", "widget", "main"))

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("adopting reconcile: %v", err)
	}
	if len(fake.opened) != 1 || fake.opened[0] != number {
		t.Fatalf("opened = %v, want the open pull request adopted, not a second one", fake.opened)
	}
	if !strings.HasPrefix(reason, "train-pr:merged#"+strconv.Itoa(number)) {
		t.Fatalf("reason = %q, want the adopted pull request to merge when green", reason)
	}
}

func TestTrainPRHeadMovedVoidsAndRebuilds(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)
	// Something else pushed to the train branch: the proof is void.
	branch := github.TrainPRBranchName("main", 10)
	fake.branches[branch] = trainPRSHA(999)

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v, want the head-moved train pull request closed", fake.closed)
	}
	if !strings.HasPrefix(reason, "train-pr:open#") {
		t.Fatalf("reason = %q, want the rebuilt train pull request's", reason)
	}
}

func TestTrainPRMemberDriftRebuildsWithoutThatMember(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)
	// A member's head moved after the build: the proof is void, the
	// rebuild's fresh verification leaves that member out, and the train
	// re-plans on the next pass with the new head.
	fake.prs[11] = trainPRMemberPR(11, trainPRSHA(811))

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v, want the voided train pull request closed", fake.closed)
	}
	if s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main")); s == nil || len(s.Members) != 2 || s.Members[0].PR != 10 || s.Members[1].PR != 12 {
		t.Fatalf("session = %+v, want the train rebuilt with 10 and 12", s)
	}
	if !strings.HasPrefix(reason, "train-pr:open#") {
		t.Fatalf("reason = %q, want the rebuilt train pull request's", reason)
	}
}

func TestTrainPRBuildBudgetDisbandsToTheDrain(t *testing.T) {
	c, fake, plan, front, number := trainPRReconcileFixture(t, trainPRRed, 10, 11, 12)
	c.trainPullRequestPolicy = func() TrainPullRequestPolicy {
		return TrainPullRequestPolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}, MaxBuilds: 1, ProofTTL: time.Hour}
	}

	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if reason != "" {
		t.Fatalf("reason = %q, want the ordinary path once the build budget is spent", reason)
	}
	if len(fake.closed) != 1 || fake.closed[0] != number {
		t.Fatalf("closed = %v, want the failed train pull request closed", fake.closed)
	}
	if until := c.trainPRCooldownUntil(trainPRSessionKey("acme", "widget", "main")); !until.After(c.clock()) {
		t.Fatal("the base was not cooled down after the bisection budget was spent")
	}
}

func TestTrainPRSiblingsPassReconcilesAnOpenSession(t *testing.T) {
	c, fake, plan, _, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11, 12)
	// The front is parked away from the merge point (a hold of its own,
	// say); the sibling's evaluation advances the session instead, which
	// is what keeps an open train pull request from stalling behind it.
	sibling := trainPRMemberPR(11, trainPRSHA(11))
	// The session was read when it was built; age that read past the
	// check interval so the sibling's pass is due to reconcile it.
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if s == nil {
		t.Fatal("no session after the build")
	}
	s.LastRead = s.LastRead.Add(-2 * c.trainPRPolicy().checkEvery())
	c.trainPRSetSession(trainPRSessionKey("acme", "widget", "main"), s)

	if !c.mergeTrainParksSibling(trainPRContext(plan, 11), plan, sibling) {
		t.Fatal("the sibling must still park")
	}
	if len(fake.merged) != 1 || fake.merged[0] != number {
		t.Fatalf("merged = %v, want the sibling's pass to land the green train pull request", fake.merged)
	}
	if s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main")); s != nil {
		t.Fatal("the session survived the merge")
	}
}

func TestTrainPRNoTrainParksUnderAnOpenSession(t *testing.T) {
	c, fake, plan, _, _ := trainPRReconcileFixture(t, trainPRPending, 10, 11, 12)
	// A pull request in no train reaches the merge point on a base with
	// an open train pull request: a direct merge would void the proof.
	outsider := trainPRMemberPR(99, trainPRSHA(99))
	outsider.Base = &gh.PullRequestBranch{Ref: gh.Ptr("main"), SHA: gh.Ptr(fake.baseTip)}
	outsiderCtx := context.WithValue(context.Background(), mergeTrainPlanKey{}, mergeTrainPlanContext{plan: plan, number: 99})

	reason, err := c.tryTrainPullRequest(outsiderCtx, outsider)
	if err != nil {
		t.Fatalf("outsider routing: %v", err)
	}
	if !strings.HasPrefix(reason, "train-pr:open#") {
		t.Fatalf("reason = %q, want the outsider parked behind the open train pull request", reason)
	}
	if len(fake.merged) != 0 {
		t.Fatal("a pull request merged under an open train pull request")
	}
}

// ---- the current-base bypass ----

func TestTrainPRBypassCurrentBaseForBatchMembersOnly(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, _ := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	ctx := trainPRContext(plan, 11)

	if !c.trainPRBypassCurrentBase(ctx, "acme", "widget", "main", 11) {
		t.Fatal("a behind member of a batch must not refresh: the train branch merges it onto the tip")
	}
	// A pull request outside the batch (a train of one) still refreshes.
	if c.trainPRBypassCurrentBase(ctx, "acme", "widget", "main", 99) {
		t.Fatal("a pull request outside the batch must refresh as today")
	}
	// The policy off: no bypass at all.
	c.trainPullRequestPolicy = nil
	if c.trainPRBypassCurrentBase(ctx, "acme", "widget", "main", 11) {
		t.Fatal("a hive that has not opted in bypassed the current-base gate")
	}
}

func TestTrainPRCurrentBaseGatePassesABatchMember(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	c.requireCurrentBase = func(string) bool { return true }
	plan, _ := trainPRPlanFixture(10, 11, 12)
	trainPRSeedMembers(fake, 10, 11, 12)
	pr := trainPRMemberPR(11, trainPRSHA(11))
	pr.MergeableState = gh.Ptr("behind")

	_, reason, stop, err := c.currentBaseGate(trainPRContext(plan, 11), "acme/widget", "acme", "widget", 11, "main", trainPRSHA(11), true, "behind", pr, stageLaneSelf)
	if err != nil {
		t.Fatalf("currentBaseGate: %v", err)
	}
	if stop {
		t.Fatalf("a batch member was stopped by the current-base gate: reason %q", reason)
	}
}
