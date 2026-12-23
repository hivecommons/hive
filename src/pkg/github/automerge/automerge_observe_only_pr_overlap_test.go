package automerge

import (
	"context"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/proverlap"
)

// observeOnlyOpenPRs serves one ready forgestate snapshot, so the
// observe-only pass lists its pull requests without a /pulls read.
type observeOnlyOpenPRs struct {
	prs map[int]forgestate.Item
}

func (f observeOnlyOpenPRs) Snapshot(repo string) (forgestate.Snapshot, bool) {
	if repo != "acme/widget" {
		return forgestate.Snapshot{}, false
	}
	return forgestate.Snapshot{Repo: repo, PRs: f.prs, Ready: true}, true
}

func (f observeOnlyOpenPRs) ReadThrough(ctx context.Context, repo string, kind forgestate.Kind, n int, bound time.Duration) (forgestate.Item, bool, error) {
	it, ok := f.prs[n]
	return it, ok, nil
}

// A repo whose auto-merge is off has no merge lane, so no planner ever
// handed its heads to the early comparison and its pull requests were
// never compared (hivecommons/hive#26260). The observe-only pass reports
// them: every listed head is sighted and its file list read once, nothing
// is written to GitHub, and a switched-on repo is left to its lanes.
func TestObserveAutoMergeOffRepoReportsHeads(t *testing.T) {
	api := &prOverlapAPI{files: map[int][]*gh.CommitFile{
		40: {prOverlapFile("a.go", "@@ -10,4 +10,6 @@\n-x\n+y")},
		41: {prOverlapFile("a.go", "@@ -12,2 +12,2 @@\n-x\n+y")},
	}}
	srv := newPROverlapServer(t, api)
	c := newAutoMergeSweepClient(srv.URL)
	store, err := proverlap.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := observeOnlyOpenPRs{prs: map[int]forgestate.Item{
		40: {Kind: forgestate.KindPR, Number: 40, HeadSHA: "sha40", BaseRef: "v6", State: "open", FetchedAt: time.Now()},
		41: {Kind: forgestate.KindPR, Number: 41, HeadSHA: "sha41", BaseRef: "v6", State: "open", FetchedAt: time.Now()},
	}}
	// The pass's gates read this engine; its isolated engine (the one that
	// lists and reports) is rebuilt from the options New was given.
	c.prOverlap = store
	c.openPRs = snapshot
	c.stageLabelPolicy = func() StageLabelPolicy { return StageLabelPolicy{Enabled: true} }
	c.repoAutoMergeEnabled = func(string) bool { return false }
	c.repoAutoMergeSwitchedOff = func(string) bool { return true }
	c.integrationOptions.PROverlapRecorder = store
	c.integrationOptions.OpenPRs = snapshot
	eval := func(ctx context.Context, oc *Engine, owner, repoName string, pr *gh.PullRequest) (string, error) {
		return "", nil
	}
	c.observeAutoMergeOffRepo(context.Background(), stageLaneSelf, "acme/widget", nil, eval)
	heads, pending := store.Heads("acme/widget", map[int]string{40: "sha40", 41: "sha41"})
	if len(heads) != 2 || pending != 0 {
		t.Fatalf("heads reported by the observe-only pass = %d (pending %d), want both open PRs compared", len(heads), pending)
	}
	api.mu.Lock()
	reads40, reads41 := api.reads[40], api.reads[41]
	api.mu.Unlock()
	if reads40 != 1 || reads41 != 1 {
		t.Fatalf("file-list reads = %d/%d, want one per head", reads40, reads41)
	}

	// A repo whose auto-merge is on keeps its lanes: the observe-only pass
	// is not the writer that reports it.
	on := newAutoMergeSweepClient(srv.URL)
	onStore, err := proverlap.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	on.prOverlap = onStore
	on.openPRs = snapshot
	on.stageLabelPolicy = c.stageLabelPolicy
	on.repoAutoMergeEnabled = func(string) bool { return true }
	on.repoAutoMergeSwitchedOff = func(string) bool { return false }
	on.integrationOptions.PROverlapRecorder = onStore
	on.integrationOptions.OpenPRs = snapshot
	on.observeAutoMergeOffRepo(context.Background(), stageLaneSelf, "acme/widget", nil, eval)
	if heads, _ := onStore.Heads("acme/widget", map[int]string{40: "sha40"}); len(heads) != 0 {
		t.Fatalf("a repo with auto-merge on had %d heads reported by the observe-only pass, want none", len(heads))
	}
}
