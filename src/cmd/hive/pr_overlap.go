package main

import (
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/proverlap"
)

// Early head comparison wiring (pkg/proverlap, hivecommons/hive#26250). The
// automerge lanes report every listed head and the file lists they read to
// the store; the stage tracker asks it, once per build and repository,
// which open pull requests overlap. Only trainFilesReader calls GitHub, for
// the members of a drawn train the lanes have not read.

// prOverlapStatePath is the comparison's durable state on the PVC; a var so
// tests can point it elsewhere.
var prOverlapStatePath = "/data/pr-overlap.json"

// prOverlapFilesShown bounds the shared paths one related pull request
// lists on a tracker row; files_total carries the full count.
const prOverlapFilesShown = 5

var (
	prOverlapStoreOnce sync.Once
	prOverlapStoreInst *proverlap.Store
)

// prOverlapStore returns the process-wide store, creating it on first use.
func prOverlapStore() *proverlap.Store {
	prOverlapStoreOnce.Do(func() {
		st, err := proverlap.NewStore(prOverlapStatePath)
		if err != nil {
			slog.Warn("pr overlap: state unreadable; starting empty", "path", prOverlapStatePath, "error", err)
			st, _ = proverlap.NewStore("")
		}
		prOverlapStoreInst = st
	})
	return prOverlapStoreInst
}

// prOverlapConfig is auto_merge.pr_overlap, the defaults before a config is
// loaded.
func prOverlapConfig(cfg *config.Config) config.PROverlapAutoMergeConfig {
	if cfg == nil {
		return config.PROverlapAutoMergeConfig{}
	}
	return cfg.AutoMerge.PROverlap
}

// prOverlapPolicy is the automerge lanes' reading of auto_merge.pr_overlap.
func prOverlapPolicy(cfg config.PROverlapAutoMergeConfig) automerge.PROverlapPolicy {
	return automerge.PROverlapPolicy{Enabled: cfg.IsEnabled(), MaxFileReadsPerPass: cfg.EffectiveMaxFileReadsPerPass()}
}

// prOverlapAnalyzeOptions is the comparison's own reading of
// auto_merge.pr_overlap: the gap, the grouping and the consolidation share
// the tracker's answer and the trial-merge pass both use. The standing and
// the trial hooks are the caller's.
func prOverlapAnalyzeOptions(cfg config.PROverlapAutoMergeConfig) proverlap.Options {
	return proverlap.Options{
		AdjacentLines:                cfg.EffectiveAdjacentLines(),
		GroupBy:                      cfg.EffectiveGroupBy(),
		ConsolidationMinFileSharePct: cfg.EffectiveConsolidationMinFileSharePct(),
	}
}

// prOverlapDashSource adapts the store to dashboard.HeadOverlapSource.
type prOverlapDashSource struct {
	store *proverlap.Store
	cfg   func() config.PROverlapAutoMergeConfig
	// hub resolves hub.priority_items for the train order's starvation
	// guard (ordinary_after); nil keeps the plain sort.
	hub func() config.HubConfig
	// files reads the file list of a train member the lanes have not read;
	// nil leaves such a member unread.
	files *trainFilesReader
}

// prOverlapTime is t for the wire, nil when unset.
func prOverlapTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// ordinaryAfter is hub.priority_items.ordinary_after as the train order's
// starvation guard; 0 (the plain sort) without a hub config.
func (d prOverlapDashSource) ordinaryAfter() int {
	if d.hub == nil {
		return 0
	}
	return d.hub().PriorityItemsOrdinaryAfter()
}

// SharedFiles implements dashboard.TrainSharedFilesSource: the paths more
// than one of the given pull requests changes, from the stored file lists. A
// member with no list for its current head is read in the background, whether
// or not auto_merge.pr_overlap is on, and named as unread until it is there.
func (d prOverlapDashSource) SharedFiles(repo string, heads map[int]string) ([]dashboard.TrainSharedFile, []dashboard.TrainUnreadFiles, bool) {
	if d.store == nil {
		return nil, nil, false
	}
	known, _ := d.store.Heads(repo, heads)
	have := map[int]bool{}
	var unread []dashboard.TrainUnreadFiles
	for _, h := range known {
		have[h.Number] = true
		if h.Truncated {
			unread = append(unread, dashboard.TrainUnreadFiles{PR: h.Number, Why: "it changes more files than the hive reads, so only the first are compared"})
		}
	}
	for n, sha := range heads {
		if !have[n] {
			unread = append(unread, dashboard.TrainUnreadFiles{PR: n, Why: d.files.want(repo, n, sha)})
		}
	}
	slices.SortFunc(unread, func(a, b dashboard.TrainUnreadFiles) int { return a.PR - b.PR })
	shared := proverlap.SharedFiles(known)
	files := make([]dashboard.TrainSharedFile, 0, len(shared))
	for _, f := range shared {
		files = append(files, dashboard.TrainSharedFile{Path: f.Path, PRs: f.PRs})
	}
	return files, unread, true
}

// HeadOverlaps implements dashboard.HeadOverlapSource.
func (d prOverlapDashSource) HeadOverlaps(repo string, prs []dashboard.HeadOverlapPR, merged []dashboard.HeadOverlapMerged) (map[int]*dashboard.StageTrackerHeadOverlap, dashboard.StageTrackerHeadOverlapRepo, bool) {
	var summary dashboard.StageTrackerHeadOverlapRepo
	if d.store == nil || d.cfg == nil {
		return nil, summary, false
	}
	cfg := d.cfg()
	if !cfg.IsEnabled() {
		return nil, summary, false
	}
	facts := make(map[int]dashboard.HeadOverlapPR, len(prs))
	want := make(map[int]string, len(prs))
	for _, pr := range prs {
		facts[pr.Number] = pr
		want[pr.Number] = pr.Head
	}
	opts := prOverlapAnalyzeOptions(cfg)
	// The starvation guard the hand-out lanes use (hub.priority_items.
	// ordinary_after), hivecommons/hive#26260.
	opts.OrdinaryAfter = d.ordinaryAfter()
	opts.Standing = func(number int) proverlap.Standing {
		pr := facts[number]
		return proverlap.Standing{Ready: pr.Ready, Priority: pr.Priority, CreatedAt: pr.CreatedAt, Issues: pr.Issues, AuthorKind: pr.AuthorKind}
	}
	// The trial merges the pass measured, against the base tip the mirror
	// last fetched: exact where they exist, prediction elsewhere.
	opts.TrialMerge = func(a, b int) (bool, bool) {
		fa, fb := facts[a], facts[b]
		if fa.Head == "" || fb.Head == "" || fa.Base != fb.Base {
			return false, false
		}
		tip, ok := d.store.BaseTip(repo, fa.Base)
		if !ok {
			return false, false
		}
		t, ok := d.store.PairTrial(repo, tip.SHA, fa.Head, fb.Head)
		return t.Conflict, ok
	}
	opts.TrainTrial = func(members []int) (bool, bool) {
		if len(members) == 0 {
			return false, false
		}
		base := facts[members[0]].Base
		tip, ok := d.store.BaseTip(repo, base)
		if !ok {
			return false, false
		}
		memberSHAs := make(map[int]string, len(members))
		for _, n := range members {
			memberSHAs[n] = facts[n].Head
		}
		t, ok := d.store.TrainTrial(repo, tip.SHA, memberSHAs)
		return t.Conflict, ok
	}
	for _, m := range merged {
		if _, open := want[m.Number]; !open {
			d.store.Merged(repo, m.Number, m.MergedAt, opts)
		}
	}
	d.store.Prune()
	heads, pending := d.store.Heads(repo, want)
	report := proverlap.Analyze(heads, opts)
	summary.Compared, summary.Pending = len(heads), pending

	candidates := map[string]bool{}
	for _, train := range report.Trains {
		out := dashboard.StageTrackerHeadOverlapTrain{ID: train.ID, Base: train.Base, Consolidation: prOverlapConsolidation(train.Consolidation)}
		for _, number := range train.Members {
			rec, _ := d.store.Record(repo, number)
			out.Members = append(out.Members, dashboard.StageTrackerHeadOverlapMember{Number: number, Ready: facts[number].Ready, Priority: facts[number].Priority,
				Heads: rec.Heads, SiblingRebases: rec.SiblingRebases, FirstHeadAt: prOverlapTime(rec.FirstHeadAt)})
			out.Heads += rec.Heads
			out.SiblingRebases += rec.SiblingRebases
			if !rec.FirstHeadAt.IsZero() && (out.FirstHeadAt == nil || rec.FirstHeadAt.Before(*out.FirstHeadAt)) {
				out.FirstHeadAt = prOverlapTime(rec.FirstHeadAt)
			}
		}
		candidates[train.ID] = train.Consolidation.Candidate
		summary.Trains = append(summary.Trains, out)
	}
	inTrain, solo := proverlap.Summarize(d.store.Outcomes(repo))
	summary.MergedInTrain, summary.MergedSolo = prOverlapOutcomes(inTrain), prOverlapOutcomes(solo)

	rows := make(map[int]*dashboard.StageTrackerHeadOverlap, len(report.PRs))
	for number, pr := range report.PRs {
		rec, _ := d.store.Record(repo, number)
		row := &dashboard.StageTrackerHeadOverlap{Head: pr.SHA, RebaseAfter: pr.RebaseAfter, MayRebaseAfter: pr.MayRebaseAfter, ForcesRebaseOf: pr.ForcesRebaseOf,
			Heads: rec.Heads, SiblingRebases: rec.SiblingRebases, FirstHeadAt: prOverlapTime(rec.FirstHeadAt), Truncated: pr.Truncated}
		for _, pair := range pr.Overlaps {
			files := pair.Files
			if len(files) > prOverlapFilesShown {
				files = files[:prOverlapFilesShown]
			}
			row.With = append(row.With, dashboard.StageTrackerHeadOverlapPair{Number: pair.With, Level: pair.Level, Measured: pair.Measured, Files: append([]string(nil), files...), FilesTotal: len(pair.Files)})
		}
		if pr.Train != nil {
			row.Train = &dashboard.StageTrackerHeadOverlapSeat{ID: pr.Train.ID, Position: pr.Train.Position, Size: pr.Train.Size, ConsolidationCandidate: candidates[pr.Train.ID]}
		}
		rows[number] = row
	}
	return rows, summary, true
}

func prOverlapConsolidation(c proverlap.Consolidation) dashboard.StageTrackerHeadOverlapConsolidation {
	return dashboard.StageTrackerHeadOverlapConsolidation{Candidate: c.Candidate, Reasons: c.Reasons, Members: c.Members, Files: c.Files, SharedFiles: c.SharedFiles,
		SharedFileSharePct: c.SharedFileSharePct, Pairs: c.Pairs, SameLinePairs: c.SameLinePairs, SameIssues: c.SameIssues, SameAuthorKind: c.SameAuthorKind, TrialMerge: c.TrialMerge}
}

func prOverlapOutcomes(s proverlap.Summary) dashboard.StageTrackerHeadOverlapOutcomes {
	return dashboard.StageTrackerHeadOverlapOutcomes{Merged: s.Merged, HeadsPerPR: s.HeadsPerPR, SiblingRebases: s.SiblingRebases, MinutesFirstHeadToMerge: s.MinutesPerPR}
}
