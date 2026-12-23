package proverlap

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// trialGit runs git for a test fixture. The engine's own commands go
// through TrialMerger.Run; this is only the scaffolding that builds the
// repository the mirror fetches from.
func trialGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=trial", "GIT_AUTHOR_EMAIL=trial@hive",
		"GIT_COMMITTER_NAME=trial", "GIT_COMMITTER_EMAIL=trial@hive")
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

func trialWrite(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newTrialRemote builds a local repository whose refs/pull/<n>/head stand
// in for GitHub's pull refs. Pull requests 1 and 2 change the same line of
// f.txt (they conflict), 3 changes a line far apart in the same file (it
// merges cleanly with both), and 4 was cut before the base moved and adds
// the new file h.txt the base also added, so it conflicts with the base tip
// itself and shares no file with the others.
func newTrialRemote(t *testing.T) (path string, heads map[int]string) {
	t.Helper()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote")
	trialGit(t, "", "init", "-b", "main", remote)
	trialWrite(t, remote, "f.txt", "one\ntwo\nthree\nfour\nfive\nsix\n")
	trialGit(t, remote, "add", "-A")
	trialGit(t, remote, "commit", "-qm", "base")
	head := func(n int) string {
		sha := firstLine(trialGit(t, remote, "rev-parse", "HEAD"))
		trialGit(t, remote, "update-ref", pullRef(n), sha)
		return sha
	}
	// PR 4 first, cut from the base before it moves, adding h.txt.
	trialGit(t, remote, "checkout", "-q", "-b", "pr4")
	trialWrite(t, remote, "h.txt", "pr4\n")
	trialGit(t, remote, "add", "-A")
	trialGit(t, remote, "commit", "-qm", "pr4")
	trialGit(t, remote, "checkout", "-q", "main")
	// The base moves over the same new file, so PR 4 conflicts with it.
	trialWrite(t, remote, "h.txt", "base\n")
	trialGit(t, remote, "add", "-A")
	trialGit(t, remote, "commit", "-qm", "base moves")
	heads = map[int]string{}
	newPR := func(n int, old, new string) {
		trialGit(t, remote, "checkout", "-q", "-b", "pr"+strings.Repeat("x", n))
		body := trialRead(t, remote, "f.txt")
		trialWrite(t, remote, "f.txt", strings.Replace(body, old, new, 1))
		trialGit(t, remote, "commit", "-qam", "pr")
		heads[n] = head(n)
		trialGit(t, remote, "checkout", "-q", "main")
	}
	newPR(1, "three", "three-pr1")
	newPR(2, "three", "three-pr2")
	newPR(3, "six", "six-pr3")
	trialGit(t, remote, "checkout", "-q", "pr4")
	heads[4] = head(4)
	return remote, heads
}

func trialRead(t *testing.T, dir, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// trialStore observes the fixture's heads the way the automerge lanes do:
// PRs 1, 2 and 3 change f.txt (1 and 2 the same line, 3 a line apart), PR 4
// changes h.txt only, so the file index relates 1, 2 and 3 and leaves 4
// alone.
func trialStore(t *testing.T, heads map[int]string) *Store {
	t.Helper()
	store, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	observe := func(n int, path string, start, end int) {
		store.Observe(Head{Repo: "acme/repo", Number: n, Base: "main", SHA: heads[n],
			Files: []FileChange{{Path: path, Ranges: []LineRange{{Start: start, End: end}}, RangesKnown: true}}})
	}
	observe(1, "f.txt", 3, 3)
	observe(2, "f.txt", 3, 3)
	observe(3, "f.txt", 6, 6)
	observe(4, "h.txt", 1, 1)
	return store
}

// trialOptions is what the tracker's adapter builds: the comparison's own
// options plus the trial hooks that read the store's measurements.
func trialOptions(store *Store, opts Options) Options {
	heads := store.CurrentHeads("acme/repo")
	byNumber := make(map[int]Head, len(heads))
	for _, h := range heads {
		byNumber[h.Number] = h
	}
	opts.TrialMerge = func(a, b int) (bool, bool) {
		ha, hb := byNumber[a], byNumber[b]
		if ha.Base != hb.Base {
			return false, false
		}
		tip, ok := store.BaseTip("acme/repo", ha.Base)
		if !ok {
			return false, false
		}
		trial, ok := store.PairTrial("acme/repo", tip.SHA, ha.SHA, hb.SHA)
		return trial.Conflict, ok
	}
	opts.TrainTrial = func(members []int) (bool, bool) {
		if len(members) == 0 {
			return false, false
		}
		tip, ok := store.BaseTip("acme/repo", byNumber[members[0]].Base)
		if !ok {
			return false, false
		}
		memberSHAs := make(map[int]string, len(members))
		for _, n := range members {
			memberSHAs[n] = byNumber[n].SHA
		}
		trial, ok := store.TrainTrial("acme/repo", tip.SHA, memberSHAs)
		return trial.Conflict, ok
	}
	return opts
}

// One pass measures what the file index relates: the conflicting pair at
// conflict, the clean pair at same-file with the measured flag, the train
// together, and nothing for a head that conflicts with the base itself.
func TestTrialMergerPassMeasuresPairsAndTrains(t *testing.T) {
	remote, heads := newTrialRemote(t)
	store := trialStore(t, heads)
	merger := &TrialMerger{Root: filepath.Join(t.TempDir(), "mirror")}
	stats, err := merger.Pass(context.Background(), "acme/repo", remote, store, Options{AdjacentLines: 0, GroupBy: GroupByFiles}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Heads != 3 || stats.Skipped != 1 {
		t.Fatalf("heads %d skipped %d, want 3 merged and 1 conflicting with the base itself", stats.Heads, stats.Skipped)
	}
	if stats.Pairs != 3 || stats.Trains != 1 {
		t.Fatalf("pairs %d trains %d, want the 3 related pairs and the 1 train measured", stats.Pairs, stats.Trains)
	}
	if stats.Runs != 4+3+1 {
		t.Fatalf("runs %d, want 4 head merges (the base-conflicting one spends its run too), 3 pair trials and 1 fold run", stats.Runs)
	}

	report := Analyze(store.CurrentHeads("acme/repo"), trialOptions(store, Options{AdjacentLines: 0, GroupBy: GroupByFiles}))
	pairWith := func(n, with int) Pair {
		t.Helper()
		for _, p := range report.PRs[n].Overlaps {
			if p.With == with {
				return p
			}
		}
		t.Fatalf("PR %d has no relation with %d: %+v", n, with, report.PRs[n].Overlaps)
		return Pair{}
	}
	if p := pairWith(1, 2); p.Level != LevelConflict || !p.Measured {
		t.Fatalf("the conflicting pair = %+v, want conflict measured", p)
	}
	if p := pairWith(2, 1); p.Level != LevelConflict || !p.Measured {
		t.Fatalf("the conflicting pair seen from #2 = %+v, want conflict measured", p)
	}
	if p := pairWith(1, 3); p.Level != LevelFile || !p.Measured {
		t.Fatalf("the clean pair = %+v, want same-file measured", p)
	}
	// The measured conflict still orders the train: #2 is behind #1.
	if got := report.PRs[2].RebaseAfter; len(got) != 1 || got[0] != 1 {
		t.Fatalf("#2 rebase_after %v, want [1] behind the measured conflict", got)
	}
	if got := report.PRs[1].ForcesRebaseOf; len(got) != 1 || got[0] != 2 {
		t.Fatalf("#1 forces_rebase_of %v, want [2]", got)
	}
	// #4 shares no file, relates to nothing and conflicts with the base.
	if pr := report.PRs[4]; len(pr.Overlaps) != 0 || pr.Train != nil {
		t.Fatalf("#4 = %+v, want no relation", pr)
	}
	if len(report.Trains) != 1 || len(report.Trains[0].Members) != 3 {
		t.Fatalf("trains = %+v, want one of three members", report.Trains)
	}
	if got := report.Trains[0].Consolidation.TrialMerge; got != TrialMergeConflict {
		t.Fatalf("train trial merge = %q, want %q", got, TrialMergeConflict)
	}
}

// A second pass against the same base tip re-merges the heads (the base may
// have been rewritten between fetches) and reuses the pair and train
// measurements keyed by that tip.
func TestTrialMergerPassReusesMeasurements(t *testing.T) {
	remote, heads := newTrialRemote(t)
	store := trialStore(t, heads)
	merger := &TrialMerger{Root: filepath.Join(t.TempDir(), "mirror")}
	if _, err := merger.Pass(context.Background(), "acme/repo", remote, store, Options{AdjacentLines: 0, GroupBy: GroupByFiles}, 100); err != nil {
		t.Fatal(err)
	}
	stats, err := merger.Pass(context.Background(), "acme/repo", remote, store, Options{AdjacentLines: 0, GroupBy: GroupByFiles}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Pairs != 0 || stats.Trains != 0 {
		t.Fatalf("pairs %d trains %d, want both reused", stats.Pairs, stats.Trains)
	}
	if stats.Heads != 3 || stats.Skipped != 1 || stats.Runs != 4 {
		t.Fatalf("heads %d skipped %d runs %d, want only the head merges re-run", stats.Heads, stats.Skipped, stats.Runs)
	}
}

// The budget stops the pass: the head merges come first (the head that
// conflicts with the base itself spends its run too), then the pairs in
// number order, and what does not fit stays a prediction until a later
// pass.
func TestTrialMergerPassBudget(t *testing.T) {
	remote, heads := newTrialRemote(t)
	store := trialStore(t, heads)
	merger := &TrialMerger{Root: filepath.Join(t.TempDir(), "mirror")}
	stats, err := merger.Pass(context.Background(), "acme/repo", remote, store, Options{AdjacentLines: 0, GroupBy: GroupByFiles}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Runs > 5 {
		t.Fatalf("runs %d, want at most the budget of 5", stats.Runs)
	}
	tip, ok := store.BaseTip("acme/repo", "main")
	if !ok {
		t.Fatal("the base tip was recorded")
	}
	if _, ok := store.PairTrial("acme/repo", tip.SHA, heads[1], heads[2]); !ok {
		t.Fatal("the first pair in number order was measured")
	}
	if _, ok := store.PairTrial("acme/repo", tip.SHA, heads[2], heads[3]); ok {
		t.Fatal("a pair past the budget was not measured")
	}
	if _, ok := store.TrainTrial("acme/repo", tip.SHA, map[int]string{1: heads[1], 2: heads[2], 3: heads[3]}); ok {
		t.Fatal("the train trial was not reached")
	}
}

// A mirror past its size bound stops before fetching: nothing is written
// and nothing is deleted.
func TestTrialMergerPassSizeBound(t *testing.T) {
	remote, heads := newTrialRemote(t)
	store := trialStore(t, heads)
	root := t.TempDir()
	dir := filepath.Join(root, "acme", "repo.git")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	trialWrite(t, dir, "too-big", strings.Repeat("x", 1024))
	merger := &TrialMerger{Root: root, MaxBytes: 512}
	if _, err := merger.Pass(context.Background(), "acme/repo", remote, store, Options{}, 100); err == nil || !strings.Contains(err.Error(), "bound") {
		t.Fatalf("err = %v, want the size bound", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "too-big")); err != nil {
		t.Fatalf("the bound must not delete anything: %v", err)
	}
}

// A repository that is not owner/name, or a URL that could be read as an
// option, is refused before any git command runs.
func TestTrialMergerRefusesBadNames(t *testing.T) {
	merger := &TrialMerger{Root: t.TempDir()}
	if _, err := merger.Dir("not-a-repo"); err == nil {
		t.Fatal("a name without an owner must be refused")
	}
	if _, err := merger.Dir("../../etc"); err == nil {
		t.Fatal("a path escape must be refused")
	}
	if _, err := merger.Dir("acme/repo"); err != nil {
		t.Fatalf("owner/name must be accepted: %v", err)
	}
	if err := merger.Fetch(context.Background(), "acme/repo", "-rf /", nil, nil); err == nil {
		t.Fatal("a URL that starts with a dash must be refused")
	}
}

// refPart accepts the branch names a base ref carries and refuses the ones
// git would read as ref syntax.
func TestRefPart(t *testing.T) {
	for _, ok := range []string{"main", "v6", "release/v6", "a-b_c.d"} {
		if !refPart(ok) {
			t.Fatalf("%q must be a valid base ref", ok)
		}
	}
	for _, bad := range []string{"", " ", "-main", "main/", "/main", "a..b", "a//b", "a~b", "a^b", "a:b", "refs/heads/main\x00", "@"} {
		if refPart(bad) {
			t.Fatalf("%q must be refused as a base ref", bad)
		}
	}
}

// The batch fetch carries every refspec at once; a refspec the remote does
// not have costs the batch its success, and the salvage path fetches the
// rest one at a time, falling back to the known SHA for a pull ref.
func TestTrialMergerFetchSalvagesRefspecs(t *testing.T) {
	dir := t.TempDir()
	var calls [][]string
	batchFailed := false
	merger := &TrialMerger{Root: dir, Run: func(_ context.Context, _ string, _ []string, args ...string) (string, int, error) {
		if args[0] == "fetch" {
			calls = append(calls, args)
			if len(args) > 4 { // the batch: fetch --no-tags <url> <spec>...
				batchFailed = true
				return "", 128, nil
			}
			if spec := args[len(args)-1]; spec == "+refs/pull/2/head:refs/pull/2/head" {
				return "", 128, nil
			}
		}
		return "", 0, nil
	}}
	heads := map[int]string{1: "aaa", 2: "bbb"}
	if err := merger.Fetch(context.Background(), "acme/repo", "/remote", []string{"main"}, heads); err != nil {
		t.Fatal(err)
	}
	if !batchFailed || len(calls) < 2 {
		t.Fatalf("calls = %v, want a failed batch followed by salvage fetches", calls)
	}
	want := []string{"fetch", "--no-tags", "/remote", "+refs/heads/main:refs/heads/main", "+refs/pull/1/head:refs/pull/1/head", "+refs/pull/2/head:refs/pull/2/head"}
	if strings.Join(calls[0], " ") != strings.Join(want, " ") {
		t.Fatalf("batch = %v, want %v", calls[0], want)
	}
	sawSHA := false
	for _, args := range calls[1:] {
		if len(args) == 4 && args[3] == "+bbb:refs/pull/2/head" {
			sawSHA = true
		}
	}
	if !sawSHA {
		t.Fatalf("the failed pull ref was not retried by SHA: %v", calls)
	}
}

// Store round trip for the trial records, and their pruning: a measurement
// ages out with everything else.
func TestStoreTrialRecords(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	if _, ok := store.BaseTip("acme/repo", "main"); ok {
		t.Fatal("no base tip is recorded yet")
	}
	store.RecordBaseTip("acme/repo", "main", "tip1")
	tip, ok := store.BaseTip("acme/repo", "main")
	if !ok || tip.SHA != "tip1" || tip.At != at {
		t.Fatalf("base tip = %+v ok %v, want tip1 at the fixed clock", tip, ok)
	}
	store.RecordPairTrial("acme/repo", "tip1", "bbb", "aaa", true)
	trial, ok := store.PairTrial("acme/repo", "tip1", "aaa", "bbb")
	if !ok || !trial.Conflict {
		t.Fatalf("pair trial = %+v ok %v, want a conflict regardless of SHA order", trial, ok)
	}
	// Another tip: the same pair is a different measurement.
	store.RecordPairTrial("acme/repo", "tip2", "aaa", "bbb", false)
	if trial, ok := store.PairTrial("acme/repo", "tip2", "aaa", "bbb"); !ok || trial.Conflict {
		t.Fatalf("pair trial against tip2 = %+v, want the clean one", trial)
	}
	members := map[int]string{1: "aaa", 2: "bbb"}
	store.RecordTrainTrial("acme/repo", "tip1", members, true)
	if trial, ok := store.TrainTrial("acme/repo", "tip1", members); !ok || !trial.Conflict {
		t.Fatalf("train trial = %+v ok %v, want a conflict", trial, ok)
	}
	if _, ok := store.TrainTrial("acme/repo", "tip1", map[int]string{1: "aaa", 2: "ccc"}); ok {
		t.Fatal("another member set is another train trial")
	}
	// A stale store file keeps loading: the new maps are created on demand.
	at = at.Add(2 * DefaultRetention)
	store.Prune()
	if _, ok := store.PairTrial("acme/repo", "tip1", "aaa", "bbb"); ok {
		t.Fatal("an aged-out measurement is a prediction again")
	}
	if _, ok := store.TrainTrial("acme/repo", "tip1", members); ok {
		t.Fatal("an aged-out train trial is gone")
	}
}

// CurrentHeads returns only the pull requests whose observed file list is
// the head last sighted: the ones a trial pass can measure.
func TestStoreCurrentHeads(t *testing.T) {
	store, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	store.Observe(Head{Repo: "acme/repo", Number: 1, Base: "main", SHA: "a1", Files: []FileChange{{Path: "f"}}})
	store.Observe(Head{Repo: "acme/repo", Number: 2, Base: "main", SHA: "b1", Files: []FileChange{{Path: "g"}}})
	store.Sight("acme/repo", 2, "b2") // pushed past its file list
	store.Observe(Head{Repo: "other/repo", Number: 3, Base: "main", SHA: "c1", Files: []FileChange{{Path: "h"}}})
	heads := store.CurrentHeads("acme/repo")
	if len(heads) != 1 || heads[0].Number != 1 || heads[0].SHA != "a1" {
		t.Fatalf("current heads = %+v, want only #1 at a1", heads)
	}
}
