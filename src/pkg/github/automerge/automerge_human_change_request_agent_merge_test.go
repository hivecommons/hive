package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// agentMergeRepo serves one hive-authored PR (acme/widget#7, base main) for
// the change-request carry: its reviews, the PR itself, each commit by SHA
// and the three-dot compare main...<head>.
type agentMergeRepo struct {
	mu       sync.Mutex
	head     string
	reviews  []map[string]any
	commits  map[string]map[string]any
	compares map[string]map[string]any
}

func (a *agentMergeRepo) set(f func(*agentMergeRepo)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(a)
}

func (a *agentMergeRepo) handler(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls/7/reviews"):
			_ = json.NewEncoder(w).Encode(a.reviews)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls/7"):
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "head": map[string]any{"sha": a.head}, "base": map[string]any{"ref": "main"}})
		case r.Method == http.MethodGet && strings.Contains(path, "/compare/"):
			_, head, _ := strings.Cut(path[strings.Index(path, "/compare/")+len("/compare/"):], "...")
			cmp, ok := a.compares[head]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(cmp)
		case r.Method == http.MethodGet && strings.Contains(path, "/commits/"):
			commit, ok := a.commits[path[strings.LastIndex(path, "/")+1:]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(commit)
		default:
			t.Errorf("unexpected GitHub API call: %s %s", r.Method, path)
			http.NotFound(w, r)
		}
	})
}

// agentMergeCommit is a merge commit as GitHub reports it: author and
// committer logins, whether GitHub verified a signature, its date and parents.
func agentMergeCommit(sha, author, committer string, verified bool, date string, parents ...string) map[string]any {
	ps := make([]map[string]any, 0, len(parents))
	for _, p := range parents {
		ps = append(ps, map[string]any{"sha": p})
	}
	verification := map[string]any{"verified": verified}
	if !verified {
		verification["reason"] = "unsigned"
	}
	return map[string]any{"sha": sha, "author": map[string]any{"login": author}, "committer": map[string]any{"login": committer},
		"commit": map[string]any{"verification": verification, "committer": map[string]any{"date": date}}, "parents": ps}
}

func agentMergeCompare(mergeBase, blob string) map[string]any {
	return map[string]any{"status": "ahead", "merge_base_commit": map[string]any{"sha": mergeBase}, "files": refreshFiles(blob)}
}

const (
	agentMergeHeadA   = "a3b3e59a"
	agentMergeHeadB   = "d07b6853"
	agentMergeBaseTip = "ea78948d"
	agentMergeOwner   = "repo-owner"
	agentMergeBody    = "Please make these changes:\n1. keep the timeout\n2. add a test"
	agentMergeAILogin = "hive-clanker"
)

func agentMergeOwnerCR() map[string]any {
	return map[string]any{"id": 77, "state": "CHANGES_REQUESTED", "commit_id": agentMergeHeadA, "body": agentMergeBody,
		"html_url": "https://github.com/acme/widget/pull/7#pullrequestreview-77",
		"user":     map[string]string{"login": agentMergeOwner, "type": "User"}, "submitted_at": "2026-11-29T01:37:05Z"}
}

func newAgentMergeEngine(t *testing.T, repo *agentMergeRepo) (*Engine, *review.HumanChangeRequests) {
	t.Helper()
	server := httptest.NewServer(repo.handler(t))
	t.Cleanup(server.Close)
	store := review.NewHumanChangeRequests("")
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, server.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	policy := StageLabelPolicy{HiveAuthor: func(login string) bool {
		return strings.EqualFold(login, agentMergeAILogin) || strings.EqualFold(login, testHiveAppBotLogin)
	}}
	c := New(client, Options{HeadFirstSeen: NewHeadFirstSeenTracker(), StageTracker: NewStageTracker(), HumanChangeRequests: store,
		StageLabelPolicy: func() StageLabelPolicy { return policy },
		MergerAuthorizer: func(login string) bool { return login == agentMergeOwner }})
	c.headSightings = NewHeadSightings("")
	return c, store
}

func needsOwnerMergePR(head string, updated time.Time) *gh.PullRequest {
	return &gh.PullRequest{Number: gh.Ptr(7), User: &gh.User{Login: gh.Ptr(testHiveAppBotLogin)}, Head: &gh.PullRequestBranch{SHA: gh.Ptr(head)},
		UpdatedAt: &gh.Timestamp{Time: updated}, Labels: []*gh.Label{{Name: gh.Ptr(hgithub.HumanMergePathLabel)}, {Name: gh.Ptr("author/hive")}}}
}

// planFixKicks runs the review planner over the PR's head with whatever
// change request the store holds for it, the way the governor plans it.
func planFixKicks(store review.HumanChangeRequestStore, head string) []review.DispatchKick {
	pr := review.PullRequest{Repo: "acme/widget", Number: 7, Title: "fix: inspect deadline", Author: testHiveAppBotLogin, HeadSHA: head,
		URL: "https://github.com/acme/widget/pull/7", Labels: []string{hgithub.HumanMergePathLabel, "author/hive"},
		HumanChangeRequest: review.HumanChangeRequestFor(store, "acme/widget", 7, head)}
	opts := review.DispatchOptions{RequireApproval: true, FanOut: true, ProjectOrg: "acme", AppLogin: testHiveAppBotLogin,
		Agents: []review.AgentCapability{{Name: review.DefaultFixerAgent, Enabled: true, UsesKick: true, Role: "reviewer"}}}
	return review.PlanDispatch([]review.PullRequest{pr}, review.Artifact{}, review.DispatchState{}, opts).FixKicks
}

// The repository owner asked for changes on head A of a hive-authored PR
// that needs the owner's merge (needs-owner-merge). A hive agent then pushed
// head B, which only merges the base branch into A: its own `git merge`,
// committed under the App's noreply address and unsigned, so GitHub
// attributes it to the App but never verified it. The change request used
// to stop counting on B (it was carried over the App's GitHub-verified
// update-branch merge only), the lane reason fell back to
// human-merge-required and no fixer was ever kicked. It now stays in force,
// even when the agent's merge resolved conflicts and so changed the PR's
// diff (resolving a conflict is not an answer to the review): the reason is
// human-changes-requested, the record names A, and the fixer gets the
// owner's review body. A merge of anything but the base, a single-parent
// commit, or a merge by anyone outside the hive still ends it as before.
func TestOwnerChangeRequestSurvivesAnAgentsBaseMerge(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mergeB  map[string]any
		blobB   string
		carried bool
	}{
		{name: "an agent's merge of the base, diff unchanged",
			mergeB:  agentMergeCommit(agentMergeHeadB, testHiveAppBotLogin, testHiveAppBotLogin, false, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip),
			blobB:   "blob1",
			carried: true},
		// project.ai_author is a real account the agent commits as, so
		// GitHub links the merge to it.
		{name: "an agent's merge linked to an account-backed ai_author, diff unchanged",
			mergeB:  agentMergeCommit(agentMergeHeadB, agentMergeAILogin, agentMergeAILogin, false, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip),
			blobB:   "blob1",
			carried: true},
		{name: "the App's verified update-branch merge (unchanged behaviour)",
			mergeB:  agentMergeCommit(agentMergeHeadB, testHiveAppBotLogin, "web-flow", true, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip),
			blobB:   "blob1",
			carried: true},
		{name: "an agent's merge that resolved conflicts and changed the PR's diff",
			mergeB:  agentMergeCommit(agentMergeHeadB, testHiveAppBotLogin, testHiveAppBotLogin, false, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip),
			blobB:   "blob9",
			carried: true},
		// With github.app_authored_prs off the agent's email may link to
		// no account: GitHub reports no author login, nothing is carried.
		{name: "an agent's merge GitHub links to no account",
			mergeB: map[string]any{"sha": agentMergeHeadB, "author": nil, "committer": nil,
				"commit":  map[string]any{"verification": map[string]any{"verified": false, "reason": "unsigned"}, "committer": map[string]any{"date": "2026-11-29T02:18:22Z"}},
				"parents": []map[string]any{{"sha": agentMergeHeadA}, {"sha": agentMergeBaseTip}}},
			blobB: "blob1"},
		{name: "an agent's merge of another branch, not the base",
			mergeB: agentMergeCommit(agentMergeHeadB, testHiveAppBotLogin, testHiveAppBotLogin, false, "2026-11-29T02:18:22Z", agentMergeHeadA, "feature9"),
			blobB:  "blob1"},
		{name: "an outside person's merge of the base",
			mergeB: agentMergeCommit(agentMergeHeadB, "mendezr", "mendezr", false, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip),
			blobB:  "blob1"},
		{name: "an outside person's update-branch merge",
			mergeB: agentMergeCommit(agentMergeHeadB, "mendezr", "web-flow", true, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip),
			blobB:  "blob1"},
		{name: "another bot's merge of the base",
			mergeB: agentMergeCommit(agentMergeHeadB, "renovate[bot]", "renovate[bot]", false, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip),
			blobB:  "blob1"},
		{name: "an agent's single-parent commit",
			mergeB: agentMergeCommit(agentMergeHeadB, testHiveAppBotLogin, testHiveAppBotLogin, false, "2026-11-29T02:18:22Z", agentMergeHeadA),
			blobB:  "blob1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &agentMergeRepo{
				head:     agentMergeHeadB,
				reviews:  []map[string]any{agentMergeOwnerCR()},
				commits:  map[string]map[string]any{agentMergeHeadB: tc.mergeB},
				compares: map[string]map[string]any{agentMergeHeadA: agentMergeCompare("e9af8596", "blob1"), agentMergeHeadB: agentMergeCompare(agentMergeBaseTip, tc.blobB)},
			}
			c, store := newAgentMergeEngine(t, repo)
			pr := needsOwnerMergePR(agentMergeHeadB, time.Date(2026, 11, 29, 2, 19, 0, 0, time.UTC))

			want := autoMergeReasonHumanMergeRequired
			if tc.carried {
				want = autoMergeReasonHumanChangesRequested
			}
			for pass := 0; pass < 2; pass++ {
				if got := c.humanMergeRequiredUnlessHumanChangesRequested(context.Background(), "acme", "widget", pr, autoMergeReasonHumanMergeRequired); got != want {
					t.Fatalf("pass %d: lane reason on %s = %q, want %q", pass, agentMergeHeadB, got, want)
				}
			}
			rec, ok := store.For("acme/widget", 7, agentMergeHeadB)
			if ok != tc.carried {
				t.Fatalf("change request recorded on %s = %v, want %v (%+v)", agentMergeHeadB, ok, tc.carried, rec)
			}
			kicks := planFixKicks(store, agentMergeHeadB)
			if !tc.carried {
				if len(kicks) != 0 {
					t.Fatalf("fix kicks = %+v, want none when the request is not carried", kicks)
				}
				return
			}
			if rec.Source != review.HumanChangeRequestSourceReview || rec.SourceID != 77 || rec.CarriedFromHead != agentMergeHeadA || rec.Actor != agentMergeOwner || rec.Body != agentMergeBody || rec.IsApproval() {
				t.Fatalf("record = %+v, want the owner's review 77 carried from %s", rec, agentMergeHeadA)
			}
			if len(kicks) != 1 {
				t.Fatalf("fix kicks = %+v, want one for the owner's review", kicks)
			}
			msg := kicks[0].Message
			for _, line := range strings.Split(agentMergeBody, "\n") {
				if !strings.Contains(msg, "> "+line+"\n") {
					t.Fatalf("fix prompt does not quote %q from the owner's review:\n%s", line, msg)
				}
			}
			if !strings.Contains(msg, "pullrequestreview-77") || !strings.Contains(msg, agentMergeOwner) {
				t.Fatalf("fix prompt does not name the owner's review:\n%s", msg)
			}
		})
	}
}

// The carry over an agent's merge rests on attribution, which anyone can
// forge, and skips the diff proof, so it may only keep a hold. The checker
// the approval and decision carries read (the workflow fence,
// DecisionCarrier) must still refuse the same unsigned merge, a
// conflict-resolving one included, after the change request was carried
// over it.
func TestAgentMergeCarryNeverReadsAsAVerifiedRefresh(t *testing.T) {
	for _, tc := range []struct{ name, blobB string }{
		{name: "merge-only, diff unchanged", blobB: "blob1"},
		{name: "conflict-resolving, diff changed", blobB: "blob9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &agentMergeRepo{
				head:     agentMergeHeadB,
				reviews:  []map[string]any{agentMergeOwnerCR()},
				commits:  map[string]map[string]any{agentMergeHeadB: agentMergeCommit(agentMergeHeadB, testHiveAppBotLogin, testHiveAppBotLogin, false, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip)},
				compares: map[string]map[string]any{agentMergeHeadA: agentMergeCompare("e9af8596", "blob1"), agentMergeHeadB: agentMergeCompare(agentMergeBaseTip, tc.blobB)},
			}
			c, _ := newAgentMergeEngine(t, repo)
			if !c.humanChangesRequestedForHead(context.Background(), "acme", "widget", 7, agentMergeHeadB) {
				t.Fatal("the owner's change request was not carried over the agent's merge")
			}
			if ok, seen := c.baseRefresh.Known("acme", "widget", 7, agentMergeHeadA, agentMergeHeadB); seen && ok {
				t.Fatal("the carry stored the agent's unsigned merge as a verified base refresh")
			}
			if ok, _ := c.baseRefresh.CheckBaseRefresh(context.Background(), c.gh.Repositories, "acme", "widget", 7, "main", agentMergeHeadA, agentMergeHeadB, testHiveAppBotLogin); ok {
				t.Fatal("an unsigned agent merge passed the verified base-refresh check an approval carry reads")
			}
		})
	}
}

// The carried request ends the way a request on the head does: when the
// owner approves the merged head, or when a real fix lands on top of it.
// Nothing then reads the PR as changes-requested and no fixer is kicked,
// so the carry cannot keep a PR in the fix lane forever.
func TestAgentMergeCarryEndsOnApprovalOrARealFix(t *testing.T) {
	const headC = "c0ffee11"
	base := func() *agentMergeRepo {
		return &agentMergeRepo{
			head:    agentMergeHeadB,
			reviews: []map[string]any{agentMergeOwnerCR()},
			commits: map[string]map[string]any{
				agentMergeHeadB: agentMergeCommit(agentMergeHeadB, testHiveAppBotLogin, testHiveAppBotLogin, false, "2026-11-29T02:18:22Z", agentMergeHeadA, agentMergeBaseTip),
				headC:           agentMergeCommit(headC, testHiveAppBotLogin, testHiveAppBotLogin, false, "2026-11-29T03:39:00Z", agentMergeHeadB),
			},
			compares: map[string]map[string]any{
				agentMergeHeadA: agentMergeCompare("e9af8596", "blob1"),
				agentMergeHeadB: agentMergeCompare(agentMergeBaseTip, "blob1"),
				headC:           agentMergeCompare(agentMergeBaseTip, "blob2"),
			},
		}
	}
	carry := func(t *testing.T, repo *agentMergeRepo) (*Engine, *review.HumanChangeRequests) {
		t.Helper()
		c, store := newAgentMergeEngine(t, repo)
		c.headSightings.Sight("acme/widget", map[int]string{7: agentMergeHeadB}, time.Date(2026, 11, 29, 2, 19, 0, 0, time.UTC))
		pr := needsOwnerMergePR(agentMergeHeadB, time.Date(2026, 11, 29, 2, 19, 0, 0, time.UTC))
		if got := c.humanMergeRequiredUnlessHumanChangesRequested(context.Background(), "acme", "widget", pr, autoMergeReasonHumanMergeRequired); got != autoMergeReasonHumanChangesRequested {
			t.Fatalf("before: lane reason = %q, want the owner's change request carried onto %s", got, agentMergeHeadB)
		}
		return c, store
	}

	t.Run("the owner approves the merged head", func(t *testing.T) {
		repo := base()
		c, store := carry(t, repo)
		repo.set(func(a *agentMergeRepo) {
			a.reviews = append(a.reviews, map[string]any{"id": 78, "state": "APPROVED", "commit_id": agentMergeHeadB, "body": "looks good",
				"user": map[string]string{"login": agentMergeOwner, "type": "User"}, "submitted_at": "2026-11-29T04:00:00Z"})
		})
		pr := needsOwnerMergePR(agentMergeHeadB, time.Date(2026, 11, 29, 4, 0, 1, 0, time.UTC))
		if got := c.humanMergeRequiredUnlessHumanChangesRequested(context.Background(), "acme", "widget", pr, autoMergeReasonHumanMergeRequired); got != autoMergeReasonHumanMergeRequired {
			t.Fatalf("after the owner's approval: lane reason = %q, want %q", got, autoMergeReasonHumanMergeRequired)
		}
		if req := review.HumanChangeRequestFor(store, "acme/widget", 7, agentMergeHeadB); req != nil {
			t.Fatalf("a change request still stands on %s after the owner approved it: %+v", agentMergeHeadB, req)
		}
		if kicks := planFixKicks(store, agentMergeHeadB); len(kicks) != 0 {
			t.Fatalf("fix kicks after the owner's approval = %+v, want none", kicks)
		}
	})

	t.Run("a real fix lands on top", func(t *testing.T) {
		repo := base()
		c, store := carry(t, repo)
		repo.set(func(a *agentMergeRepo) { a.head = headC })
		pr := needsOwnerMergePR(headC, time.Date(2026, 11, 29, 3, 39, 1, 0, time.UTC))
		if got := c.humanMergeRequiredUnlessHumanChangesRequested(context.Background(), "acme", "widget", pr, autoMergeReasonHumanMergeRequired); got != autoMergeReasonHumanMergeRequired {
			t.Fatalf("after the fix push: lane reason = %q, want %q", got, autoMergeReasonHumanMergeRequired)
		}
		if req := review.HumanChangeRequestFor(store, "acme/widget", 7, headC); req != nil {
			t.Fatalf("the change request was carried onto the fix head %s: %+v", headC, req)
		}
		if kicks := planFixKicks(store, headC); len(kicks) != 0 {
			t.Fatalf("fix kicks on the fix head = %+v, want none", kicks)
		}
	})
}
