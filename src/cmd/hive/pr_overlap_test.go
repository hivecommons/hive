package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/proverlap"
)

func prOverlapSeed(t *testing.T, at *time.Time) *proverlap.Store {
	t.Helper()
	store, err := proverlap.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	store.SetClock(func() time.Time { return *at })
	see := func(n int, sha string, files ...proverlap.FileChange) {
		store.Sight("acme/widget", n, sha)
		store.Observe(proverlap.Head{Repo: "acme/widget", Number: n, Base: "v6", SHA: sha, Files: files})
	}
	lines := func(path string, start, end int) proverlap.FileChange {
		return proverlap.FileChange{Path: path, Ranges: []proverlap.LineRange{{Start: start, End: end}}, RangesKnown: true}
	}
	see(1, "a1", lines("a.go", 10, 20), lines("f1.go", 1, 1), lines("f2.go", 1, 1), lines("f3.go", 1, 1), lines("f4.go", 1, 1), lines("f5.go", 1, 1), lines("f6.go", 1, 1))
	see(2, "b1", lines("a.go", 12, 14), lines("f1.go", 1, 1), lines("f2.go", 1, 1), lines("f3.go", 1, 1), lines("f4.go", 1, 1), lines("f5.go", 1, 1), lines("f6.go", 1, 1))
	see(3, "c1", lines("a.go", 900, 901))
	see(4, "d1", lines("solo.go", 1, 2))
	see(9, "m1", lines("a.go", 13, 13))
	return store
}

// The adapter turns the store's comparison into the tracker's rows and
// summary: relations with a bounded file list, the merge-train seat in the
// order readiness, priority and age give, per-member heads, the
// consolidation signal, and the outcome of a merged pull request.
func TestPROverlapDashSourceHeadOverlaps(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	start := at
	store := prOverlapSeed(t, &at)
	cfg := config.PROverlapAutoMergeConfig{}
	src := prOverlapDashSource{store: store, cfg: func() config.PROverlapAutoMergeConfig { return cfg }}
	prs := []dashboard.HeadOverlapPR{
		{Number: 1, Head: "a1", Base: "v6", CreatedAt: start, Issues: []int{7}, AuthorKind: "clanker"},
		{Number: 2, Head: "b1", Base: "v6", Ready: true, CreatedAt: start.Add(time.Hour), Issues: []int{7}, AuthorKind: "clanker"},
		{Number: 3, Head: "c1", Base: "v6"},
		{Number: 4, Head: "d1", Base: "v6"},
		{Number: 5, Head: "never-read", Base: "v6"},
		{Number: 9, Head: "m1", Base: "v6"},
	}
	rows, summary, ok := src.HeadOverlaps("acme/widget", prs, nil)
	if !ok || summary.Compared != 5 || summary.Pending != 1 {
		t.Fatalf("ok %v compared %d pending %d, want true, 5 and 1", ok, summary.Compared, summary.Pending)
	}
	if rows[5] != nil {
		t.Fatal("a head whose file list was never read has no row")
	}
	if rows[4] == nil || len(rows[4].With) != 0 || rows[4].Train != nil || rows[4].Heads != 1 || rows[4].FirstHeadAt == nil {
		t.Fatalf("unrelated #4 = %+v, want a row with no relation and no train", rows[4])
	}
	first := rows[1]
	if first.Head != "a1" || first.Train == nil || first.Train.ID != "v6#1" || first.Train.Position != 2 || first.Train.Size != 3 || first.Train.ConsolidationCandidate {
		t.Fatalf("row #1 seat = %+v, want 2nd of 3 in v6#1 behind the ready #2", first.Train)
	}
	if !reflect.DeepEqual(first.RebaseAfter, []int{2}) || !reflect.DeepEqual(first.ForcesRebaseOf, []int{9}) {
		t.Fatalf("row #1 rebase_after %v forces %v, want [2] and [9]", first.RebaseAfter, first.ForcesRebaseOf)
	}
	pair := first.With[0]
	if pair.Number != 2 || pair.Level != proverlap.LevelLines || pair.FilesTotal != 7 || len(pair.Files) != prOverlapFilesShown || pair.Files[0] != "a.go" {
		t.Fatalf("pair of #1 with #2 = %+v, want %d of 7 files, a.go first", pair, prOverlapFilesShown)
	}
	if len(summary.Trains) != 1 {
		t.Fatalf("trains = %+v, want one", summary.Trains)
	}
	train := summary.Trains[0]
	var order []int
	for _, m := range train.Members {
		order = append(order, m.Number)
	}
	if !reflect.DeepEqual(order, []int{2, 1, 9}) || !train.Members[0].Ready || train.Heads != 3 || train.FirstHeadAt == nil || !train.FirstHeadAt.Equal(start) {
		t.Fatalf("train = %+v, want members 2,1,9 with three heads", train)
	}
	if c := train.Consolidation; c.Candidate || c.Members != 3 || c.TrialMerge != proverlap.TrialMergeNotRun || len(c.SameIssues) != 0 {
		// #9 closes no issue and has no author kind: not a candidate.
		t.Fatalf("consolidation = %+v", c)
	}

	// #9 merges 45 minutes later; #1 changed the same lines and pushes a new
	// head, which the summary counts as a rebase the merge caused.
	at = at.Add(45 * time.Minute)
	open := []dashboard.HeadOverlapPR{prs[0], prs[1], prs[2], prs[3]}
	merged := []dashboard.HeadOverlapMerged{{Number: 9, MergedAt: at}, {Number: 2, MergedAt: at}}
	_, summary, _ = src.HeadOverlaps("acme/widget", open, merged)
	if summary.MergedInTrain.Merged != 1 || summary.MergedInTrain.HeadsPerPR != 1 || summary.MergedInTrain.MinutesFirstHeadToMerge != 45 || summary.MergedSolo.Merged != 0 {
		t.Fatalf("outcomes = %+v / %+v, want #9 merged out of a train after 45 minutes; the open #2 is not merged", summary.MergedInTrain, summary.MergedSolo)
	}
	store.Sight("acme/widget", 1, "a2")
	store.Observe(proverlap.Head{Repo: "acme/widget", Number: 1, Base: "v6", SHA: "a2", Files: []proverlap.FileChange{{Path: "a.go", Ranges: []proverlap.LineRange{{Start: 10, End: 20}}, RangesKnown: true}}})
	open[0].Head = "a2"
	rows, summary, _ = src.HeadOverlaps("acme/widget", open, merged)
	if rows[1].Heads != 2 || rows[1].SiblingRebases != 1 {
		t.Fatalf("row #1 after its rebase = heads %d sibling rebases %d, want 2 and 1", rows[1].Heads, rows[1].SiblingRebases)
	}
	if got := summary.Trains[0]; got.Heads != 3 || got.SiblingRebases != 1 || !got.Consolidation.Candidate || !reflect.DeepEqual(got.Consolidation.SameIssues, []int{7}) {
		t.Fatalf("train after the merge = %+v, want #2 and #1 with 3 heads, 1 sibling rebase, a same-issue candidate", got)
	}
	if summary.MergedInTrain.Merged != 1 {
		t.Fatalf("a merge listed again was counted twice: %+v", summary.MergedInTrain)
	}

	// group_by files takes the same-file pair in; the switch turns it off.
	cfg.GroupBy = config.PROverlapGroupByFiles
	if _, summary, _ = src.HeadOverlaps("acme/widget", open, nil); len(summary.Trains[0].Members) != 3 {
		t.Fatalf("group_by files: train = %+v, want #3 in it", summary.Trains[0].Members)
	}
	off := false
	cfg.Enabled = &off
	if rows, _, ok := src.HeadOverlaps("acme/widget", open, nil); ok || rows != nil {
		t.Fatal("switched off: the source must answer not ok")
	}
	if _, _, ok := (prOverlapDashSource{}).HeadOverlaps("acme/widget", open, nil); ok {
		t.Fatal("a source without a store must answer not ok")
	}
}

func TestPROverlapPolicyFollowsConfig(t *testing.T) {
	if got := prOverlapPolicy(prOverlapConfig(nil)); !got.Enabled || got.MaxFileReadsPerPass != config.DefaultPROverlapMaxFileReadsPerPass {
		t.Fatalf("policy without a config = %+v, want the defaults", got)
	}
	off := false
	cfg := &config.Config{}
	cfg.AutoMerge.PROverlap = config.PROverlapAutoMergeConfig{Enabled: &off, MaxFileReadsPerPass: 3}
	if got := prOverlapPolicy(prOverlapConfig(cfg)); got.Enabled || got.MaxFileReadsPerPass != 3 {
		t.Fatalf("policy = %+v, want off with a budget of 3", got)
	}
	if prOverlapTime(time.Time{}) != nil {
		t.Fatal("an unset time must be omitted")
	}
}

func TestPROverlapStoreFallsBackWhenStateIsUnreadable(t *testing.T) {
	prev := prOverlapStatePath
	prOverlapStatePath = t.TempDir() // a directory: unreadable as a state file
	t.Cleanup(func() { prOverlapStatePath = prev })
	if prOverlapStore() == nil {
		t.Fatal("the store must fall back to memory")
	}
}

// The train order's starvation guard is hub.priority_items.ordinary_after
// (hivecommons/hive#26260): the source hands it to the comparison, which
// interleaves one ordinary member after every that many priority ones among
// a train's not-ready members. Without a hub config the plain sort stands.
func TestPROverlapDashSourceOrdinaryAfter(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	store := prOverlapSeed(t, &at)
	src := prOverlapDashSource{store: store, cfg: func() config.PROverlapAutoMergeConfig { return config.PROverlapAutoMergeConfig{} }}
	guard := 1
	src.hub = func() config.HubConfig {
		return config.HubConfig{PriorityItems: &config.PriorityItemsConfig{OrdinaryAfter: &guard}}
	}
	if got := src.ordinaryAfter(); got != guard {
		t.Fatalf("ordinary_after = %d, want %d from hub.priority_items", got, guard)
	}
	// The seeded heads at group_by files: #2 ready fronts, then the
	// not-ready #1 (priority, oldest), #3 (priority) and #9 (ordinary,
	// newest). A plain sort puts both priority members before the ordinary
	// one; the guard interleaves one ordinary member after every single
	// priority one, so #9 does not wait behind both.
	src.cfg = func() config.PROverlapAutoMergeConfig {
		return config.PROverlapAutoMergeConfig{GroupBy: config.PROverlapGroupByFiles}
	}
	prs := []dashboard.HeadOverlapPR{
		{Number: 1, Head: "a1", Base: "v6", Priority: 1, CreatedAt: at},
		{Number: 2, Head: "b1", Base: "v6", Ready: true, CreatedAt: at.Add(time.Hour)},
		{Number: 3, Head: "c1", Base: "v6", Priority: 1, CreatedAt: at.Add(time.Hour)},
		{Number: 9, Head: "m1", Base: "v6", CreatedAt: at.Add(2 * time.Hour)},
	}
	_, summary, ok := src.HeadOverlaps("acme/widget", prs, nil)
	if !ok || len(summary.Trains) != 1 {
		t.Fatalf("ok %v trains %+v, want one", ok, summary.Trains)
	}
	var order []int
	for _, m := range summary.Trains[0].Members {
		order = append(order, m.Number)
	}
	if !reflect.DeepEqual(order, []int{2, 1, 9, 3}) {
		t.Fatalf("guarded order = %v, want [2 1 9 3]: the ready front leads, then one ordinary member after every single priority one", order)
	}
	// Without the hub config the guard is off and the plain sort stands:
	// every priority member precedes the ordinary one.
	plain := prOverlapDashSource{store: store, cfg: src.cfg}
	if got := plain.ordinaryAfter(); got != 0 {
		t.Fatalf("ordinary_after without a hub config = %d, want 0", got)
	}
	if _, summary, _ := plain.HeadOverlaps("acme/widget", prs, nil); len(summary.Trains) == 1 {
		var plainOrder []int
		for _, m := range summary.Trains[0].Members {
			plainOrder = append(plainOrder, m.Number)
		}
		if !reflect.DeepEqual(plainOrder, []int{2, 1, 3, 9}) {
			t.Fatalf("plain order = %v, want [2 1 3 9]", plainOrder)
		}
	} else {
		t.Fatalf("plain source trains = %+v, want one", summary.Trains)
	}
}

// The adapter feeds the store's trial measurements to the comparison: a
// measured pair carries the conflict level and the measured flag, and the
// train's consolidation carries the trial's verdict. Everything without a
// measurement stays a prediction.
func TestPROverlapDashSourceTrialMerges(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	store := prOverlapSeed(t, &at)
	store.RecordBaseTip("acme/widget", "v6", "tip1")
	// #1 and #2 were measured conflicting; the pairs with #9, predicted
	// same-lines, were measured clean, which takes #9 out of the train.
	store.RecordPairTrial("acme/widget", "tip1", "a1", "b1", true)
	store.RecordPairTrial("acme/widget", "tip1", "a1", "m1", false)
	store.RecordPairTrial("acme/widget", "tip1", "b1", "m1", false)
	store.RecordTrainTrial("acme/widget", "tip1", map[int]string{1: "a1", 2: "b1"}, true)
	cfg := config.PROverlapAutoMergeConfig{}
	src := prOverlapDashSource{store: store, cfg: func() config.PROverlapAutoMergeConfig { return cfg }}
	prs := []dashboard.HeadOverlapPR{
		{Number: 1, Head: "a1", Base: "v6", CreatedAt: at},
		{Number: 2, Head: "b1", Base: "v6", CreatedAt: at},
		{Number: 3, Head: "c1", Base: "v6", CreatedAt: at},
		{Number: 9, Head: "m1", Base: "v6", CreatedAt: at},
	}
	rows, summary, ok := src.HeadOverlaps("acme/widget", prs, nil)
	if !ok {
		t.Fatal("the source must answer")
	}
	pair := func(n, with int) dashboard.StageTrackerHeadOverlapPair {
		for _, p := range rows[n].With {
			if p.Number == with {
				return p
			}
		}
		t.Fatalf("row #%d has no relation with #%d", n, with)
		return dashboard.StageTrackerHeadOverlapPair{}
	}
	if p := pair(1, 2); p.Level != proverlap.LevelConflict || !p.Measured {
		t.Fatalf("the measured conflict = %+v, want conflict measured", p)
	}
	if p := pair(1, 9); p.Level != proverlap.LevelFile || !p.Measured {
		t.Fatalf("the measured clean pair = %+v, want same-file measured", p)
	}
	if p := pair(1, 3); p.Level != proverlap.LevelFile || p.Measured {
		t.Fatalf("the unmeasured pair = %+v, want same-file estimated", p)
	}
	// The measured conflict still orders the train and forces the rebase.
	if got := rows[2].RebaseAfter; !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("#2 rebase_after = %v, want [1]", got)
	}
	if got := rows[1].ForcesRebaseOf; !reflect.DeepEqual(got, []int{2}) {
		t.Fatalf("#1 forces_rebase_of = %v, want [2]", got)
	}
	if rows[1].Train == nil || rows[1].Train.Size != 2 || rows[1].Train.ConsolidationCandidate {
		t.Fatalf("row #1 train = %+v, want a train of #1 and #2 that is not a candidate", rows[1].Train)
	}
	if rows[9].Train != nil {
		t.Fatalf("#9 was measured clean with both members and must stand alone, got %+v", rows[9].Train)
	}
	var train *dashboard.StageTrackerHeadOverlapTrain
	for i := range summary.Trains {
		if len(summary.Trains[i].Members) == 2 {
			train = &summary.Trains[i]
		}
	}
	if train == nil {
		t.Fatalf("trains = %+v, want one of two members", summary.Trains)
	}
	if train.Consolidation.TrialMerge != proverlap.TrialMergeConflict {
		t.Fatalf("train trial merge = %q, want conflict", train.Consolidation.TrialMerge)
	}
	// A moved base tip makes every measurement a prediction again.
	store.RecordBaseTip("acme/widget", "v6", "tip2")
	rows, _, _ = src.HeadOverlaps("acme/widget", prs, nil)
	if p := pair(1, 2); p.Level != proverlap.LevelLines || p.Measured {
		t.Fatalf("after the base moved = %+v, want the same-lines prediction", p)
	}
}
