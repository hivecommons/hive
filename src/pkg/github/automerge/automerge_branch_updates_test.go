package automerge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// strictBasePR is one open pull request of strictBaseAPI.
type strictBasePR struct {
	number int
	author string
	head   string
	// base is the base tip the head contains; GitHub reports the pull
	// request behind whenever it is not the live tip.
	base    int
	pending bool // required CI on the head is still running
	merged  bool
	updates int
}

// strictBaseAPI is a repository whose base requires up-to-date branches:
// every merge moves the tip and leaves every other open pull request behind,
// an update-branch gives the pull request a new head on the live tip, and a
// behind head cannot merge.
type strictBaseAPI struct {
	mu  sync.Mutex
	tip int
	prs map[int]*strictBasePR
	// updateOrder lists the pull requests in the order they were updated.
	updateOrder []int
	// pendingAfterUpdate leaves required CI running on an updated head until
	// the test calls finishCI.
	pendingAfterUpdate bool
}

func newStrictBaseAPI(author string, numbers ...int) *strictBaseAPI {
	a := &strictBaseAPI{tip: 1, prs: map[int]*strictBasePR{}}
	for _, n := range numbers {
		a.prs[n] = &strictBasePR{number: n, author: author, head: "sha" + strconv.Itoa(n)}
	}
	return a
}

func (a *strictBaseAPI) finishCI(number int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prs[number].pending = false
}

func (a *strictBaseAPI) updatesOf(number int) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prs[number].updates
}

func (a *strictBaseAPI) mergedNumbers() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []int
	for n, pr := range a.prs {
		if pr.merged {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func (a *strictBaseAPI) updated() []int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.updateOrder)
}

func (a *strictBaseAPI) byHead(head string) *strictBasePR {
	for _, pr := range a.prs {
		if pr.head == head {
			return pr
		}
	}
	return nil
}

func (a *strictBaseAPI) payload(pr *strictBasePR) map[string]any {
	state, mergeable := "open", "clean"
	if pr.merged {
		state = "closed"
	}
	if pr.base != a.tip {
		mergeable = "behind"
	}
	return map[string]any{
		"number":          pr.number,
		"state":           state,
		"merged":          pr.merged,
		"title":           "strict base fixture " + strconv.Itoa(pr.number),
		"mergeable_state": mergeable,
		"mergeable":       mergeable == "clean",
		"changed_files":   1,
		"user":            map[string]string{"login": pr.author},
		"head":            map[string]any{"sha": pr.head, "ref": "branch-" + strconv.Itoa(pr.number), "repo": map[string]string{"full_name": "acme/widget"}},
		"base":            map[string]any{"ref": "main", "sha": "base" + strconv.Itoa(a.tip), "repo": map[string]string{"full_name": "acme/widget"}},
		"labels":          []map[string]string{},
	}
}

func (a *strictBaseAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	const pulls = "/repos/acme/widget/pulls/"
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servePRCommitsSigned(w, r) {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		path := r.URL.Path
		encode := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		prAt := func(suffix string) *strictBasePR {
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, pulls), suffix))
			return a.prs[n]
		}
		switch {
		case r.Method == http.MethodGet && path == "/repos/acme/widget/pulls":
			// GitHub lists newest first.
			var numbers []int
			for n, pr := range a.prs {
				if !pr.merged {
					numbers = append(numbers, n)
				}
			}
			slices.SortFunc(numbers, func(x, y int) int { return y - x })
			out := []map[string]any{}
			for _, n := range numbers {
				out = append(out, a.payload(a.prs[n]))
			}
			encode(out)
		case r.Method == http.MethodGet && strings.HasPrefix(path, pulls) && strings.HasSuffix(path, "/reviews"):
			encode([]map[string]any{})
		case r.Method == http.MethodGet && strings.HasPrefix(path, pulls) && strings.HasSuffix(path, "/files"):
			encode([]map[string]string{{"filename": "pkg/" + strconv.Itoa(prAt("/files").number) + ".go"}})
		case r.Method == http.MethodPut && strings.HasPrefix(path, pulls) && strings.HasSuffix(path, "/update-branch"):
			pr := prAt("/update-branch")
			pr.updates++
			pr.head = fmt.Sprintf("sha%d-u%d", pr.number, pr.updates)
			pr.base = a.tip
			pr.pending = a.pendingAfterUpdate
			a.updateOrder = append(a.updateOrder, pr.number)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"message":"Updating pull request branch."}`))
		case r.Method == http.MethodPut && strings.HasPrefix(path, pulls) && strings.HasSuffix(path, "/merge"):
			pr := prAt("/merge")
			if pr.base != a.tip {
				w.WriteHeader(http.StatusMethodNotAllowed)
				encode(map[string]any{"message": "Head branch is out of date"})
				return
			}
			pr.merged = true
			a.tip++
			encode(map[string]any{"merged": true, "sha": "merge" + strconv.Itoa(pr.number)})
		case r.Method == http.MethodGet && strings.HasPrefix(path, pulls):
			pr := prAt("")
			if pr == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			encode(a.payload(pr))
		case r.Method == http.MethodGet && path == "/repos/acme/widget/branches/main":
			encode(map[string]any{"name": "main", "commit": map[string]string{"sha": "base" + strconv.Itoa(a.tip)}})
		case r.Method == http.MethodGet && path == "/repos/acme/widget/branches/main/protection/required_status_checks":
			// Classic protection, which an App cannot read: the lanes learn
			// the up-to-date requirement from mergeable_state alone.
			w.WriteHeader(http.StatusNotFound)
			encode(map[string]any{"message": "Branch not protected"})
		case r.Method == http.MethodGet && path == "/repos/acme/widget/rules/branches/main":
			encode([]any{})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/commits/") && strings.HasSuffix(path, "/status"):
			state := "success"
			if pr := a.byHead(strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widget/commits/"), "/status")); pr != nil && pr.pending {
				state = "pending"
			}
			encode(map[string]any{"state": state, "total_count": 1, "statuses": []map[string]string{{"context": "ci/build", "state": state}}})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/commits/") && strings.HasSuffix(path, "/check-runs"):
			runs := []map[string]string{}
			if pr := a.byHead(strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widget/commits/"), "/check-runs")); pr == nil || !pr.pending {
				runs = append(runs, map[string]string{"name": "build", "status": "completed", "conclusion": "success"})
			}
			encode(map[string]any{"total_count": len(runs), "check_runs": runs})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/commits/") && strings.Count(path, "/") == 5:
			// The front's refreshed head, read to tell the hive's refresh from
			// a push (hivecommons/hive#26258). No parents: not judgeable.
			encode(map[string]any{"sha": strings.TrimPrefix(path, "/repos/acme/widget/commits/"), "parents": []any{}})
		case r.Method == http.MethodGet && path == "/repos/acme/widget/actions/runs":
			encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/compare/main..."):
			behind := 0
			if pr := a.byHead(strings.TrimPrefix(path, "/repos/acme/widget/compare/main...")); pr != nil && pr.base != a.tip {
				behind = a.tip - pr.base
			}
			encode(map[string]any{"behind_by": behind, "ahead_by": 1, "base_commit": map[string]string{"sha": "base" + strconv.Itoa(a.tip)},
				"merge_base_commit": map[string]string{"sha": "base0"}, "files": []map[string]string{{"filename": "pkg/other.go"}}})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/acme/widget/compare/"):
			// Ancestry probes between two heads or a base and a head.
			encode(map[string]any{"status": "ahead", "ahead_by": 1, "files": []map[string]string{{"filename": "pkg/other.go"}}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

// strictBaseEngine builds an engine over api with the review gate enforcing:
// approved lists the pull requests the swarm approved (on whatever head they
// are at, as the approval carry leaves them). It serves the self-authored
// lane for the App's pull requests and the trusted-author lane for alice's.
func strictBaseEngine(t *testing.T, apiURL string, store *stagelabels.Store, tracker *StageTracker, policy BranchUpdatePolicy, approved ...int) *Engine {
	t.Helper()
	hgithub.ResetREST404NegativeCacheForTest()
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, apiURL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	trusted := TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}
	return New(client, Options{
		BasePreparation: NewBasePreparationStore(filepath.Join(t.TempDir(), "base-preparation")),
		HeadFirstSeen:   NewHeadFirstSeenTracker(),
		StageStore:      store,
		StageTracker:    tracker,
		StageLabelPolicy: func() StageLabelPolicy {
			return StageLabelPolicy{Enabled: true}
		},
		SentinelLabel: func() string { return defaultSentinelLabel },
		MergerAuthorizer: func(login string) bool {
			return testTrustedMergers[strings.ToLower(strings.TrimSpace(login))]
		},
		TrustedAuthorPolicy: func() TrustedAuthorPolicy { return trusted },
		TrustedAuthorizer: func(login, requireRole string) TrustedAuthorDecision {
			return TrustedAuthorDecision{Allowed: login == "alice", Role: requireRole}
		},
		BranchUpdates: func() BranchUpdatePolicy { return policy },
		ReviewGate: &ReviewGate{
			Mode: func() string { return ReviewGateModeEnforce },
			Verdict: func(_ string, number int, _ string) ReviewGateVerdict {
				if slices.Contains(approved, number) {
					return ReviewGateVerdict{Loaded: true, Found: true, Approved: true, Verdict: "approve"}
				}
				return ReviewGateVerdict{Loaded: true}
			},
		},
	})
}

// laneReasons drains tracker into lane's last reason per pull request.
func laneReasons(tracker *StageTracker, lane string) map[int]string {
	out := map[int]string{}
	for _, list := range tracker.drain() {
		for _, o := range list {
			if o.Lane == lane {
				out[o.Number] = o.Reason
			}
		}
	}
	return out
}

func sweepSelfStrict(t *testing.T, c *Engine) *AutoMergeSweepResult {
	t.Helper()
	result, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges: %v", err)
	}
	return result
}

// hivecommons/hive#26219: on a base that requires up-to-date branches, with
// four unreviewed newer pull requests and three approved older ones all
// behind, a sweep updates exactly one approved pull request (the one that
// waited longest) and none of the unreviewed ones; nothing else is updated
// while its checks run; once it merges, the next approved one is updated.
func TestStrictBaseUpdatesOneMergeReadyPullRequestAtATime(t *testing.T) {
	approved := []int{11, 12, 13}
	unreviewed := []int{21, 22, 23, 24}
	api := newStrictBaseAPI(testHiveAppBotLogin, append(slices.Clone(approved), unreviewed...)...)
	api.pendingAfterUpdate = true
	srv := api.server(t)
	defer srv.Close()

	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil)
	for _, n := range approved {
		// What the lanes recorded before: approved, green, behind, waiting
		// for an update at the merge queue.
		store.ObserveHead(stageKey("acme", "widget", n), "sha"+strconv.Itoa(n), stagelabels.MergeQueue, autoMergeReasonBehindBudgetExhausted)
	}
	policy := BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true}
	tracker := NewStageTracker()
	c := strictBaseEngine(t, srv.URL, store, tracker, policy, approved...)

	first := sweepSelfStrict(t, c)
	reasons := laneReasons(tracker, stageLaneSelf)
	if reasons[11] != basePreparationReady {
		t.Fatalf("PR 11 reason = %q, want %q", reasons[11], basePreparationReady)
	}
	for _, n := range []int{12, 13} {
		// The row keeps saying why it waits and behind which pull request.
		// The fixture pull requests change different files: what makes them
		// wait is GitHub's up-to-date rule, and the reason says so.
		if reasons[n] != basePreparationGitHubCurrent {
			t.Fatalf("approved PR %d reason = %q, want %q", n, reasons[n], basePreparationGitHubCurrent)
		}
	}
	for _, n := range unreviewed {
		if !strings.HasPrefix(reasons[n], autoMergeReasonReviewGatePrefix) {
			t.Fatalf("unreviewed PR %d reason = %q, want its review-gate reason, not a branch-update one", n, reasons[n])
		}
	}
	if got := api.updated(); !slices.Equal(got, []int{11}) {
		t.Fatalf("first sweep updated %v, want only the longest-waiting approved PR [11]", got)
	}
	if first.UpdatedBranches != 1 || len(first.Merged) != 0 {
		t.Fatalf("first sweep: UpdatedBranches=%d merged=%d, want 1 and 0", first.UpdatedBranches, len(first.Merged))
	}
	for _, n := range unreviewed {
		if api.updatesOf(n) != 0 {
			t.Fatalf("unreviewed PR %d was updated", n)
		}
	}

	// Its checks are still running: nothing else is updated, nothing merges.
	second := sweepSelfStrict(t, c)
	if got := api.updated(); !slices.Equal(got, []int{11}) {
		t.Fatalf("while PR 11's checks run the sweep updated %v, want still [11]", got)
	}
	if second.UpdatedBranches != 0 || len(second.Merged) != 0 {
		t.Fatalf("second sweep: UpdatedBranches=%d merged=%d, want 0 and 0", second.UpdatedBranches, len(second.Merged))
	}

	// Checks pass: it merges, and the next approved one in line is updated,
	// in that sweep or the one after.
	api.finishCI(11)
	sweepSelfStrict(t, c)
	sweepSelfStrict(t, c)
	if got := api.mergedNumbers(); !slices.Equal(got, []int{11}) {
		t.Fatalf("merged = %v, want [11]", got)
	}
	if got := api.updated(); !slices.Equal(got, []int{11, 12}) {
		t.Fatalf("after PR 11 merged the updates were %v, want [11 12]", got)
	}
	for _, n := range unreviewed {
		if api.updatesOf(n) != 0 {
			t.Fatalf("unreviewed PR %d was updated", n)
		}
	}
}

// The strict-base rule is a switch: off, the lane updates every behind pull
// request it may, reviewed or not, as it did before (and the budget bounds
// it).
func TestStrictBaseRuleOffUpdatesEveryBehindPullRequest(t *testing.T) {
	api := newStrictBaseAPI(testHiveAppBotLogin, 11, 12, 21, 22)
	srv := api.server(t)
	defer srv.Close()
	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil)
	c := strictBaseEngine(t, srv.URL, store, NewStageTracker(), BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: false}, 11, 12)

	result := sweepSelfStrict(t, c)
	if got := api.updated(); !slices.Equal(got, []int{22, 21, 12, 11}) {
		t.Fatalf("updated %v, want every behind PR in listing order [22 21 12 11]", got)
	}
	if result.UpdatedBranches != 4 {
		t.Fatalf("UpdatedBranches = %d, want 4", result.UpdatedBranches)
	}
	if c.requireCurrentBaseFor("acme/widget") {
		t.Fatal("the rule is off, but the repository reads as under the current-base gate")
	}
}

// The budget is configurable and counted per repository and sweep: with the
// strict-base rule off and a budget of two, two of four behind pull requests
// are updated and the others keep the budget reason.
func TestBranchUpdateBudgetIsConfigurablePerRepository(t *testing.T) {
	api := newStrictBaseAPI(testHiveAppBotLogin, 31, 32, 33, 34)
	srv := api.server(t)
	defer srv.Close()
	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil)
	tracker := NewStageTracker()
	c := strictBaseEngine(t, srv.URL, store, tracker, BranchUpdatePolicy{MaxPerRepoPerSweep: 2})

	result := sweepSelfStrict(t, c)
	if got := api.updated(); !slices.Equal(got, []int{34, 33}) {
		t.Fatalf("updated %v, want the first two listed [34 33]", got)
	}
	reasons := laneReasons(tracker, stageLaneSelf)
	for _, n := range []int{32, 31} {
		if reasons[n] != autoMergeReasonBehindBudgetExhausted {
			t.Fatalf("PR %d past the budget recorded %q, want %q", n, reasons[n], autoMergeReasonBehindBudgetExhausted)
		}
	}
	if result.UpdatedBranches != 2 {
		t.Fatalf("UpdatedBranches = %d, want 2", result.UpdatedBranches)
	}
	// A second sweep starts a fresh budget.
	sweepSelfStrict(t, c)
	if got := api.updated(); len(got) != 4 {
		t.Fatalf("after a second sweep the updates were %v, want all four", got)
	}
}

// The trusted-author lane had no budget and updated every behind pull
// request it listed, reviewed or not (twelve in one repository within 45
// seconds, hivecommons/hive#26219). On a strict base it now updates only the
// approved one; with the rule off the budget still bounds it and the pull
// request past the budget says so.
func TestStrictBaseTrustedAuthorLane(t *testing.T) {
	for _, tc := range []struct {
		name        string
		policy      BranchUpdatePolicy
		wantUpdated []int
		wantReasons map[int]string
	}{
		{
			name:        "rule on updates only the approved pull request",
			policy:      BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true},
			wantUpdated: []int{41},
			wantReasons: map[int]string{41: basePreparationReady, 51: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeNoBundle, 52: autoMergeReasonReviewGatePrefix + ReviewGateOutcomeNoBundle},
		},
		{
			name:        "rule off updates within the budget and names it past the budget",
			policy:      BranchUpdatePolicy{MaxPerRepoPerSweep: 2},
			wantUpdated: []int{52, 51},
			wantReasons: map[int]string{52: "check-pending", 51: "check-pending", 41: autoMergeReasonBehindBudgetExhausted},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newStrictBaseAPI("alice", 41, 51, 52)
			srv := api.server(t)
			defer srv.Close()
			store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil)
			tracker := NewStageTracker()
			c := strictBaseEngine(t, srv.URL, store, tracker, tc.policy, 41)
			if _, err := c.SweepTrustedAuthorAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
				t.Fatalf("SweepTrustedAuthorAutoMerges: %v", err)
			}
			if got := api.updated(); !slices.Equal(got, tc.wantUpdated) {
				t.Fatalf("updated %v, want %v", got, tc.wantUpdated)
			}
			reasons := laneReasons(tracker, stageLaneTrusted)
			for n, want := range tc.wantReasons {
				if reasons[n] != want {
					t.Fatalf("PR %d reason = %q, want %q (all: %v)", n, reasons[n], want, reasons)
				}
			}
		})
	}
}

// The contributor lane follows the same rule: a behind head on a strict base
// is updated only once it is green, soaked and approved, a relay evaluation
// never updates, and with the rule off a spent budget is named.
func TestStrictBaseContributorLane(t *testing.T) {
	strict := BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true}
	for _, tc := range []struct {
		name        string
		policy      BranchUpdatePolicy
		headStatus  string
		relay       bool
		spent       bool
		wantReason  string
		wantCIRed   bool
		wantUpdates int
	}{
		{name: "rule on, merge-ready head is updated through base preparation", policy: strict, wantReason: basePreparationReady, wantUpdates: 1},
		{name: "rule on, red head is left alone", policy: strict, headStatus: "failure", wantCIRed: true},
		{name: "rule on, relay evaluation holds without updating", policy: strict, relay: true, wantReason: "behind"},
		{name: "rule on, spent budget is named and nothing is updated", policy: strict, spent: true, wantReason: autoMergeReasonBehindBudgetExhausted},
		{name: "rule off, red head is still updated as before", headStatus: "failure", wantReason: "check-pending", wantUpdates: 1},
		{name: "rule off, spent budget is named and nothing is updated", spent: true, wantReason: autoMergeReasonBehindBudgetExhausted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.baseRef = "main"
			fx.mergeableState = "behind"
			fx.headStatus = tc.headStatus
			fx.behindBy = 2
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			policy := defaultContributorLanePolicy()
			clock := &contributorLaneClock{at: time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)}
			branchUpdates := tc.policy
			opts := Options{
				BasePreparation: NewBasePreparationStore(filepath.Join(t.TempDir(), "base-preparation")),
				ContributorSoak: soakedTracker(clock),
				BranchUpdates:   func() BranchUpdatePolicy { return branchUpdates },
			}
			engine := newContributorLaneEngine(api.URL, policy, clock, opts)
			ctx := engine.contextWithBranchUpdateBudget(context.Background())
			if tc.spent {
				for b := branchUpdateBudgetFrom(ctx); b.allows(); {
					b.spend()
				}
			}
			var reason string
			var err error
			if tc.relay {
				_, reason, err = engine.evaluateContributorLanePR(ctx, "widget", "acme", "widget", 7, policy, true)
			} else {
				_, reason, err = engine.trySweepContributorLanePR(ctx, "widget", "acme", "widget", 7, policy)
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantCIRed {
				if got := classifyCIReason(reason); got != ciReasonRed {
					t.Fatalf("reason = %q classified %v, want a red CI reason", reason, got)
				}
			} else if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			if fx.updates != tc.wantUpdates || fx.merges != 0 {
				t.Fatalf("updates, merges = %d, %d; want %d, 0", fx.updates, fx.merges, tc.wantUpdates)
			}
		})
	}
}

func TestBranchUpdateBudget(t *testing.T) {
	var none *branchUpdateBudget
	if !none.allows() {
		t.Fatal("a nil budget must allow: callers outside a sweep loop are not budgeted")
	}
	none.spend() // must not panic

	c := New(nil, Options{BranchUpdates: func() BranchUpdatePolicy { return BranchUpdatePolicy{MaxPerRepoPerSweep: 2} }})
	ctx := c.contextWithBranchUpdateBudget(context.Background())
	b := branchUpdateBudgetFrom(ctx)
	if b == nil || !b.allows() {
		t.Fatal("a fresh budget of 2 must allow")
	}
	b.spend()
	if !b.allows() {
		t.Fatal("one of two spent must still allow")
	}
	b.spend()
	if b.allows() {
		t.Fatal("two of two spent must refuse")
	}
	// Another repository's context starts its own count.
	if other := branchUpdateBudgetFrom(c.contextWithBranchUpdateBudget(context.Background())); !other.allows() {
		t.Fatal("a second repository's budget must not share the first one's count")
	}
	if branchUpdateBudgetFrom(context.Background()) != nil {
		t.Fatal("a context without a budget must read as none")
	}
}

func TestBranchUpdatePolicyDefaults(t *testing.T) {
	if got := (*Engine)(nil).branchUpdatePolicyNow(); got != DefaultBranchUpdatePolicy {
		t.Fatalf("nil engine policy = %+v, want the default", got)
	}
	c := New(nil, Options{})
	if got := c.branchUpdatePolicyNow(); got.MaxPerRepoPerSweep != DefaultBranchUpdatesMaxPerRepoPerSweep || got.MergeReadyOnlyOnStrictBase {
		t.Fatalf("unset policy = %+v, want the default budget and the strict-base rule off", got)
	}
	c = New(nil, Options{BranchUpdates: func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true} }})
	if got := c.branchUpdatePolicyNow(); got.MaxPerRepoPerSweep != DefaultBranchUpdatesMaxPerRepoPerSweep || !got.MergeReadyOnlyOnStrictBase {
		t.Fatalf("policy with no budget = %+v, want the default budget and the rule on", got)
	}
	if DefaultBranchUpdatesMaxPerRepoPerSweep != config.DefaultBranchUpdatesMaxPerRepoPerSweep {
		t.Fatalf("automerge default budget %d != config default %d", DefaultBranchUpdatesMaxPerRepoPerSweep, config.DefaultBranchUpdatesMaxPerRepoPerSweep)
	}
}

// A repository is under the current-base discipline only while GitHub keeps
// reporting one of its pull requests behind, only with the rule on, and only
// for a "behind" GitHub itself reported.
func TestStrictBaseObservation(t *testing.T) {
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	on := true
	c := New(nil, Options{
		Now:           func() time.Time { return now },
		BranchUpdates: func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: on} },
	})
	behind := &gh.PullRequest{MergeableState: gh.Ptr("behind")}
	clean := &gh.PullRequest{MergeableState: gh.Ptr("clean")}

	if c.requireCurrentBaseFor("acme/widget") || c.requireCurrentBaseStrictFor("acme/widget") {
		t.Fatal("nothing observed yet, but the repository reads as gated")
	}
	if c.strictBaseBehind("acme", "widget", clean) || c.strictBaseBehind("acme", "widget", nil) {
		t.Fatal("a head GitHub does not report behind must not mark the base strict")
	}
	if c.requireCurrentBaseFor("acme/widget") {
		t.Fatal("a clean head put the repository under the gate")
	}
	if !c.strictBaseBehind("acme", "widget", behind) {
		t.Fatal("a behind head with the rule on must be left to the current-base gate")
	}
	if !c.requireCurrentBaseFor("Acme/Widget") || !c.requireCurrentBaseStrictFor("acme/widget") {
		t.Fatal("after a behind head the repository must be gated, and strictly: GitHub would refuse a stale head")
	}
	if c.requireCurrentBaseFor("acme/other") {
		t.Fatal("another repository must not be gated")
	}
	if !c.githubRequiresCurrentBase("acme", "widget", behind) || c.githubRequiresCurrentBase("acme", "widget", clean) || c.githubRequiresCurrentBase("acme", "other", behind) {
		t.Fatal("githubRequiresCurrentBase must hold exactly for a behind head of an observed repository")
	}

	// Switched off, the observation counts for nothing.
	on = false
	if c.requireCurrentBaseFor("acme/widget") || c.strictBaseBehind("acme", "widget", behind) {
		t.Fatal("with the rule off the repository must not be gated and the lane keeps its own update")
	}
	on = true

	// The observation runs out unless a sweep renews it.
	now = now.Add(strictBaseObservationTTL - time.Second)
	if !c.requireCurrentBaseFor("acme/widget") {
		t.Fatal("the observation ran out before its TTL")
	}
	now = now.Add(time.Second)
	if c.requireCurrentBaseFor("acme/widget") {
		t.Fatal("the observation outlived its TTL")
	}
	if !c.strictBaseBehind("acme", "widget", behind) || !c.requireCurrentBaseFor("acme/widget") {
		t.Fatal("a new behind head must renew the observation")
	}

	// An explicit config gate still answers on its own.
	explicit := New(nil, Options{RequireCurrentBase: func(repo string) bool { return repo == "acme/listed" }, RequireCurrentBaseStrict: func(repo string) bool { return repo == "acme/listed" }})
	if !explicit.requireCurrentBaseFor("acme/listed") || !explicit.requireCurrentBaseStrictFor("acme/listed") || explicit.requireCurrentBaseFor("acme/widget") {
		t.Fatal("auto_merge.require_current_base must keep deciding for listed repositories")
	}
}

// On a base GitHub requires up-to-date branches for, a ready successor never
// passes the head that is preparing: the second refresh would be paid again
// after the first merges.
func TestPreparationMayPassRefusesOnStrictBase(t *testing.T) {
	c := New(nil, Options{BranchUpdates: func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true} }})
	c.strictBaseBehind("acme", "widget", &gh.PullRequest{MergeableState: gh.Ptr("behind")})
	// No GitHub client: reaching any read would panic, so a false here is
	// the strict-base refusal.
	if c.preparationMayPass(context.Background(), "acme", "widget", "main", &gh.PullRequest{}, &gh.PullRequest{}, stageLaneSelf, stageLaneSelf) {
		t.Fatal("a successor passed the preparing head on a strict base")
	}
}

func TestOrderBranchUpdateLine(t *testing.T) {
	pr := func(n int) *gh.PullRequest { return &gh.PullRequest{Number: gh.Ptr(n)} }
	numbers := func(prs []*gh.PullRequest) []int {
		var out []int
		for _, p := range prs {
			out = append(out, p.GetNumber())
		}
		return out
	}
	store := stagelabels.NewStore(filepath.Join(t.TempDir(), "stages.json"), nil)
	store.ObserveHead(stageKey("acme", "widget", 5), "h5", stagelabels.MergeQueue, autoMergeReasonBehindBudgetExhausted)
	store.ObserveHead(stageKey("acme", "widget", 3), "h3", stagelabels.ReviewPending, preparationQueued(5))
	store.ObserveHead(stageKey("acme", "widget", 7), "h7", stagelabels.MergeQueue, "behind")
	store.ObserveHead(stageKey("acme", "widget", 8), "h8", stagelabels.ReviewPending, "check-pending")
	listed := []*gh.PullRequest{pr(9), pr(8), pr(7), pr(5), pr(3)}

	on := New(nil, Options{StageStore: store, BranchUpdates: func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true} }})
	if got := numbers(on.orderBranchUpdateLine("acme", "widget", slices.Clone(listed))); !slices.Equal(got, []int{3, 5, 7, 9, 8}) {
		t.Fatalf("ordered = %v, want the waiting PRs longest-open first, then the rest as listed [3 5 7 9 8]", got)
	}
	// Another repository's records do not move anything.
	if got := numbers(on.orderBranchUpdateLine("acme", "other", slices.Clone(listed))); !slices.Equal(got, []int{9, 8, 7, 5, 3}) {
		t.Fatalf("ordered for a repository with no waiting PR = %v, want the listing order", got)
	}
	off := New(nil, Options{StageStore: store})
	if got := numbers(off.orderBranchUpdateLine("acme", "widget", slices.Clone(listed))); !slices.Equal(got, []int{9, 8, 7, 5, 3}) {
		t.Fatalf("ordered with the rule off = %v, want the listing order", got)
	}
	if !branchUpdateLineReason(autoMergeReasonBehindBudgetExhausted) || !branchUpdateLineReason(basePreparationReady) || branchUpdateLineReason("check-pending") || branchUpdateLineReason("") {
		t.Fatal("branchUpdateLineReason must hold exactly for the budget reason and the base-refresh reasons")
	}
}

// A base move that only touched the changelog leaves a head current for the
// hive's own gate, but GitHub still refuses a behind head on a base that
// requires up-to-date branches: there the head is refreshed, not sent to a
// merge that cannot succeed.
func TestCurrentBaseGateChangelogOnlyMoveOnStrictBase(t *testing.T) {
	const head = "sha-head"
	const mergeBase = "sha-mergebase"
	for _, tc := range []struct {
		name         string
		state        string
		wantStop     bool
		wantReason   string
		wantCompares int
		wantUpdates  int
	}{
		{name: "GitHub reports behind: refreshed", state: "behind", wantStop: true, wantReason: basePreparationReady, wantCompares: 1, wantUpdates: 1},
		{name: "GitHub does not report behind: current", state: "clean", wantCompares: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			compares, updates := 0, 0
			payload := map[string]any{"number": 7, "state": "open", "mergeable_state": tc.state, "head": map[string]string{"sha": head}, "base": map[string]string{"ref": "main", "sha": "base1"}}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
					_ = json.NewEncoder(w).Encode(payload)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/compare/main..."+head:
					compares++
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "diverged", "behind_by": 1, "ahead_by": 1,
						"files": []map[string]any{{"filename": "pkg/a.go"}}, "merge_base_commit": map[string]string{"sha": mergeBase}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/compare/"+mergeBase+"...main":
					compares++
					_ = json.NewEncoder(w).Encode(map[string]any{"status": "ahead", "ahead_by": 1, "total_commits": 1, "files": []map[string]any{{"filename": "CHANGELOG.md"}}})
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/branches/main":
					_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]string{"sha": "base1"}})
				case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widget/pulls/7/update-branch":
					updates++
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"message":"Updating pull request branch."}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			c := newAutoMergeSweepClient(srv.URL)
			c.branchUpdatePolicy = func() BranchUpdatePolicy { return BranchUpdatePolicy{MergeReadyOnlyOnStrictBase: true} }
			// Another pull request of the repository was seen behind.
			c.strictBaseBehind("acme", "widget", &gh.PullRequest{MergeableState: gh.Ptr("behind")})
			pr := &gh.PullRequest{Number: gh.Ptr(7), MergeableState: gh.Ptr(tc.state), Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")}}
			_, reason, stop, err := c.currentBaseGate(context.Background(), "acme/widget", "acme", "widget", 7, "main", head, true, "behind", pr)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if stop != tc.wantStop || reason != tc.wantReason {
				t.Fatalf("stop, reason = %v, %q; want %v, %q", stop, reason, tc.wantStop, tc.wantReason)
			}
			mu.Lock()
			defer mu.Unlock()
			if compares != tc.wantCompares || updates != tc.wantUpdates {
				t.Fatalf("compares, updates = %d, %d; want %d, %d", compares, updates, tc.wantCompares, tc.wantUpdates)
			}
		})
	}
}

// Every update a lane makes goes through updateBranchAndSkip, so the budget
// holds for the updates no gate asked about first (a merge GitHub refused
// for expected checks): a spent budget sends nothing and names itself, and
// an update that is sent is counted.
func TestUpdateBranchAndSkipHonoursTheBudget(t *testing.T) {
	fx := trustedSweepFixture{mergeableState: "behind"}
	api := newTrustedSweepAPI(t, &fx)
	defer api.Close()
	engine := newTrustedSweepEngine(api.URL, TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}, Options{
		BranchUpdates: func() BranchUpdatePolicy { return BranchUpdatePolicy{MaxPerRepoPerSweep: 1} },
	})
	pr := &gh.PullRequest{Number: gh.Ptr(7), MergeableState: gh.Ptr("behind"), Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")}}
	ctx := engine.contextWithBranchUpdateBudget(context.Background())

	event, reason, err := engine.updateBranchAndSkip(ctx, "widget", "acme", "widget", 7, "sha7", "base1", "required-checks-expected", pr)
	if err != nil || !event.BranchUpdated || reason != "check-pending" || fx.updates != 1 {
		t.Fatalf("within the budget: event=%+v reason=%q err=%v updates=%d, want one update", event, reason, err, fx.updates)
	}
	if branchUpdateBudgetFrom(ctx).allows() {
		t.Fatal("the update was not counted against the budget of one")
	}
	event, reason, err = engine.updateBranchAndSkip(ctx, "widget", "acme", "widget", 7, "sha7", "base1", "required-checks-expected", pr)
	if err != nil || event.BranchUpdated || reason != autoMergeReasonBehindBudgetExhausted || fx.updates != 1 {
		t.Fatalf("past the budget: event=%+v reason=%q err=%v updates=%d, want %q and no second update", event, reason, err, fx.updates, autoMergeReasonBehindBudgetExhausted)
	}
}
