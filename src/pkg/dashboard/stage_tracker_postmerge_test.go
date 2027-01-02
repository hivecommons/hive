package dashboard

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

// postMergeFollowFixture is a server whose repository myorg/repo1 is bound
// to a model declaring one post-merge pipeline, with fake forge reads and
// a counting snapshot reader.
func postMergeFollowFixture(t *testing.T, status func(number int) *stageengine.PostMergeFacts) (*Server, *Dependencies, *int) {
	t.Helper()
	isolateDashboardState(t)
	isolateMergedLedger(t)

	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
	s := NewServer(0, logger)
	deps := testDeps(t)
	cfg := deps.Config
	cfg.Project.WorkflowBindings = []config.WorkflowBinding{{Repo: "myorg/repo1", Name: "followed", Version: "1"}}

	// A model whose main-ci state binds a GitHub Actions pipeline: it
	// declares something to read after merge.
	m := workflowmodel.Bind(workflowmodel.Scope{Forge: "github", Repository: "myorg/repo1"}, []workflowmodel.Pipeline{{
		ID:   workflowmodel.PipelineID(workflowmodel.SystemGitHubActions, ".github/workflows/main.yml"),
		Name: "main", System: workflowmodel.SystemGitHubActions, Path: ".github/workflows/main.yml",
		Role: workflowmodel.RolePushVerify,
	}}, nil, workflowmodel.Coverage{})
	m.Metadata.Name = "followed"
	m.Spec.Meta.Version = "1"
	store := wfstore.Open(t.TempDir())
	if _, err := store.Save(m, "test", time.Now()); err != nil {
		t.Fatalf("save model: %v", err)
	}
	deps.WorkflowStore = store

	var mu sync.Mutex
	snapshots := 0
	deps.WorkflowItemSnapshot = func(ctx context.Context, repo string, number int) (ghpkg.WorkflowItemSnapshot, error) {
		mu.Lock()
		snapshots++
		mu.Unlock()
		return ghpkg.WorkflowItemSnapshot{Kind: "pr", MergeCommitSHA: "c1", DefaultBranch: "main"}, nil
	}
	deps.WorkflowPostMerge = func(ctx context.Context, repo string, m *workflowmodel.Model, defaultBranch string, prs []workflowmodel.MergedPR) (map[int]*stageengine.PostMergeFacts, error) {
		if repo != "myorg/repo1" || defaultBranch != "main" {
			t.Errorf("observed %q @ %q, want myorg/repo1 @ main", repo, defaultBranch)
		}
		out := map[int]*stageengine.PostMergeFacts{}
		for _, pr := range prs {
			f := status(pr.Number)
			if f == nil {
				f = &stageengine.PostMergeFacts{Status: workflowmodel.PostMergeGreen}
			}
			out[pr.Number] = f
		}
		return out, nil
	}
	s.RegisterAPI(deps)
	return s, deps, &snapshots
}

var postMergeFollowNow = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

// The follow reads a bound repository's merged pull requests inside the
// window and records their post-merge status; one outside the window and
// one of an unbound repository are not followed.
func TestStageTrackerPostMergeObserveFollowsWithinWindow(t *testing.T) {
	s, _, snapshots := postMergeFollowFixture(t, func(int) *stageengine.PostMergeFacts { return nil })
	now := postMergeFollowNow
	led := s.mergedLedger()
	led.Record(MergedLedgerEntry{Repo: "myorg/repo1", Number: 1, MergedAt: now.Add(-time.Hour)}, now)
	led.Record(MergedLedgerEntry{Repo: "myorg/repo1", Number: 2, MergedAt: now.Add(-stageTrackerPostMergeFollowWindow - time.Hour)}, now)
	led.Record(MergedLedgerEntry{Repo: "myorg/other", Number: 7, MergedAt: now.Add(-time.Hour)}, now)

	facts := s.stageTrackerPostMergeObserve(context.Background(), now, s.deps, led)
	f, ok := facts[stageTrackerPostMergeKey("myorg/repo1", 1)]
	if !ok || f.Status != workflowmodel.PostMergeGreen {
		t.Fatalf("repo1#1: %+v", f)
	}
	if !f.FollowedUntil.Equal(now.Add(-time.Hour).Add(stageTrackerPostMergeFollowWindow)) {
		t.Fatalf("followed until %v, want merge + window", f.FollowedUntil)
	}
	if _, ok := facts[stageTrackerPostMergeKey("myorg/repo1", 2)]; ok {
		t.Fatal("a merge outside the follow window is not followed")
	}
	if _, ok := facts[stageTrackerPostMergeKey("myorg/other", 7)]; ok {
		t.Fatal("an unbound repository is not followed")
	}
	if *snapshots != 1 {
		t.Fatalf("read %d snapshots, want 1", *snapshots)
	}
}

// A pull request the follow already read as green has reached its done
// state: the fact is kept and nothing is read for it again.
func TestStageTrackerPostMergeObserveKeepsGreenWithoutRereading(t *testing.T) {
	s, _, snapshots := postMergeFollowFixture(t, func(int) *stageengine.PostMergeFacts { return nil })
	now := postMergeFollowNow
	led := s.mergedLedger()
	led.Record(MergedLedgerEntry{Repo: "myorg/repo1", Number: 1, MergedAt: now.Add(-time.Hour)}, now)

	first := s.stageTrackerPostMergeObserve(context.Background(), now, s.deps, led)
	if *snapshots != 1 {
		t.Fatalf("first pass read %d snapshots, want 1", *snapshots)
	}
	s.postMergeFollow.mu.Lock()
	s.postMergeFollow.observed = first
	s.postMergeFollow.mu.Unlock()

	again := s.stageTrackerPostMergeObserve(context.Background(), now.Add(stageTrackerPostMergeRefresh), s.deps, led)
	if *snapshots != 1 {
		t.Fatalf("green pull request was read again: %d snapshots", *snapshots)
	}
	if f := again[stageTrackerPostMergeKey("myorg/repo1", 1)]; f == nil || f.Status != workflowmodel.PostMergeGreen {
		t.Fatalf("green fact not kept: %+v", f)
	}
}

// The follow is capped: at most stageTrackerPostMergeFollowMax pull
// requests are observed per refresh.
func TestStageTrackerPostMergeObserveCapsFollowed(t *testing.T) {
	s, _, snapshots := postMergeFollowFixture(t, func(int) *stageengine.PostMergeFacts { return nil })
	now := postMergeFollowNow
	led := s.mergedLedger()
	for i := 1; i <= stageTrackerPostMergeFollowMax+1; i++ {
		led.Record(MergedLedgerEntry{Repo: "myorg/repo1", Number: i, MergedAt: now.Add(-time.Hour)}, now)
	}
	facts := s.stageTrackerPostMergeObserve(context.Background(), now, s.deps, led)
	if len(facts) != stageTrackerPostMergeFollowMax {
		t.Fatalf("followed %d, want the cap %d", len(facts), stageTrackerPostMergeFollowMax)
	}
	if *snapshots != stageTrackerPostMergeFollowMax {
		t.Fatalf("read %d snapshots, want the cap %d", *snapshots, stageTrackerPostMergeFollowMax)
	}
}

// Missing evidence never counts as passed: a failed observation is
// recorded as unknown with its reason. The follow window stays anchored
// to the merge time, so a failed read does not extend it.
func TestStageTrackerPostMergeObserveRecordsFailedRead(t *testing.T) {
	s, deps, snapshots := postMergeFollowFixture(t, nil)
	deps.WorkflowPostMerge = func(ctx context.Context, repo string, m *workflowmodel.Model, defaultBranch string, prs []workflowmodel.MergedPR) (map[int]*stageengine.PostMergeFacts, error) {
		return nil, context.DeadlineExceeded
	}
	now := postMergeFollowNow
	led := s.mergedLedger()
	led.Record(MergedLedgerEntry{Repo: "myorg/repo1", Number: 1, MergedAt: now.Add(-time.Hour)}, now)

	facts := s.stageTrackerPostMergeObserve(context.Background(), now, s.deps, led)
	f := facts[stageTrackerPostMergeKey("myorg/repo1", 1)]
	if f == nil || f.Status != workflowmodel.PostMergeUnknown || f.Reason == "" {
		t.Fatalf("failed read: %+v", f)
	}
	if !f.FollowedUntil.Equal(now.Add(-time.Hour).Add(stageTrackerPostMergeFollowWindow)) {
		t.Fatalf("followed until %v, want merge + window", f.FollowedUntil)
	}
	if *snapshots != 1 {
		t.Fatalf("read %d snapshots, want 1", *snapshots)
	}
}

// The per-refresh cap bounds forge reads, not facts: a pull request
// whose snapshot read fails still spends one of them, so a repository
// whose reads all fail cannot spend one per merged pull request in the
// window.
func TestStageTrackerPostMergeObserveCapsFailedSnapshotReads(t *testing.T) {
	s, deps, _ := postMergeFollowFixture(t, func(int) *stageengine.PostMergeFacts { return nil })
	reads := 0
	deps.WorkflowItemSnapshot = func(ctx context.Context, repo string, number int) (ghpkg.WorkflowItemSnapshot, error) {
		reads++
		return ghpkg.WorkflowItemSnapshot{}, errors.New("snapshot read failed")
	}
	now := postMergeFollowNow
	led := s.mergedLedger()
	for i := 1; i <= stageTrackerPostMergeFollowMax+1; i++ {
		led.Record(MergedLedgerEntry{
			Repo:     "myorg/repo1",
			Number:   i,
			MergedAt: now.Add(-time.Hour - time.Duration(i)*time.Second),
		}, now)
	}

	facts := s.stageTrackerPostMergeObserve(context.Background(), now, s.deps, led)
	if reads != stageTrackerPostMergeFollowMax {
		t.Fatalf("spent %d snapshot reads, want the cap %d", reads, stageTrackerPostMergeFollowMax)
	}
	if len(facts) != stageTrackerPostMergeFollowMax {
		t.Fatalf("recorded %d facts, want one per spent read (%d)", len(facts), stageTrackerPostMergeFollowMax)
	}
	for i := 1; i <= stageTrackerPostMergeFollowMax; i++ {
		f := facts[stageTrackerPostMergeKey("myorg/repo1", i)]
		if f == nil || f.Status != workflowmodel.PostMergeUnknown {
			t.Fatalf("repo1#%d: %+v, want unknown", i, f)
		}
	}
}

// A completed refresh installs its facts, and the tracker build attaches
// them to the merged lists: the merged row's post_merge hook.
func TestStageTrackerPostMergeAttachedToMergedLists(t *testing.T) {
	s, _, _ := postMergeFollowFixture(t, func(int) *stageengine.PostMergeFacts {
		return &stageengine.PostMergeFacts{Status: workflowmodel.PostMergeRed, Column: "release", Reason: "release: run 9 failed"}
	})
	now := postMergeFollowNow
	s.mergedLedger().Record(MergedLedgerEntry{Repo: "myorg/repo1", Number: 1, MergedAt: now.Add(-5 * time.Minute)}, now)

	s.stageTrackerPostMergeRefresh(now, s.deps, s.mergedLedger())
	resp := s.buildStageTracker(nil, nil, now)
	var carried int
	for _, list := range [][]StageTrackerMerged{resp.Merged24h, resp.RecentlyMerged} {
		for _, e := range list {
			if e.Repo != "myorg/repo1" || e.Number != 1 {
				continue
			}
			carried++
			if e.PostMerge == nil || e.PostMerge.Status != workflowmodel.PostMergeRed || e.PostMerge.Column != "release" {
				t.Fatalf("merged list entry carries %+v", e.PostMerge)
			}
		}
	}
	if carried != 2 {
		t.Fatalf("the merge appears %d times in the merged lists, want 2", carried)
	}

	// The memo serves the facts without a new refresh inside the interval.
	if facts := s.stageTrackerPostMergeFacts(now.Add(time.Minute)); facts[stageTrackerPostMergeKey("myorg/repo1", 1)] == nil {
		t.Fatal("the follow's memo did not serve the recorded fact")
	}
}
