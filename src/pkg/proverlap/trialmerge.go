package proverlap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Trial merges on a local mirror (hivecommons/hive#26264). The file-list
// levels above are predictions; a trial merge is git's own answer, and it
// needs the commits, so the hive keeps one bare mirror per repository and
// never pushes from it. One pass is:
//
//   - one `git fetch` of each compared head's `refs/pull/<n>/head` and the
//     base branches (the git protocol, not the REST budget);
//   - one `git merge-tree --write-tree` of each head onto the base tip;
//   - one `merge-tree` per pair the file index already relates, between the
//     two heads' merged results, never between the raw heads;
//   - for each train, a fold of all members' merged results, for
//     Consolidation.TrialMerge.
//
// The measurements land in the Store, keyed by the base tip they were made
// against, and the next Analyze upgrades the measured pairs to LevelConflict
// (or lowers them to LevelFile when git merged the two cleanly) through
// Options.TrialMerge and Options.TrainTrial.
//
// Why pairs are merged as their results on the base, never as raw heads:
// two raw heads cut from different points of the base merge against their
// oldest common ancestor, so every commit the base gained in between is
// replayed as if the newer pull request had authored it — a pull request
// that merely needs a rebase then "conflicts" with every pull request
// opened after it. On the v6 queue that turned 6 real pairwise conflicts
// into 108 and labelled 20 of 22 pull requests (hivecommons/hive#9319, the
// same rule the retired `.github/scripts/pr-overlap.sh` recorded at its
// line 177).

// TrialMergeCommandTimeout bounds one merge-tree or commit-tree run.
const TrialMergeCommandTimeout = 2 * time.Minute

// TrialMergeFetchTimeout bounds one mirror fetch; a cold mirror clones the
// whole repository, an incremental one moves a few objects.
const TrialMergeFetchTimeout = 20 * time.Minute

// trialMergeAuthorEnv names the identity of the synthetic commits a trial
// makes, so nothing in the mirror is attributable to a person.
var trialMergeAuthorEnv = []string{
	"GIT_AUTHOR_NAME=pr-overlap-trial",
	"GIT_AUTHOR_EMAIL=pr-overlap-trial@hive",
	"GIT_COMMITTER_NAME=pr-overlap-trial",
	"GIT_COMMITTER_EMAIL=pr-overlap-trial@hive",
}

// gitRunner runs one git command in dir and returns its combined output,
// its exit status and the error for a command git could not complete. An
// exit status of 1 is a completed command — a conflict, for merge-tree —
// not an error.
type gitRunner func(ctx context.Context, dir string, env []string, args ...string) (output string, code int, err error)

// runGitCommand is the default gitRunner. Its environment is the process's
// plus env (the hardened pairs and the token header the caller built), and
// a fetch is allowed to run far longer than a merge.
func runGitCommand(ctx context.Context, dir string, env []string, args ...string) (string, int, error) {
	timeout := TrialMergeCommandTimeout
	if len(args) > 0 && args[0] == "fetch" {
		timeout = TrialMergeFetchTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code, err = ee.ExitCode(), nil
		}
	}
	return out.String(), code, err
}

// IsProcessStartFailure reports whether err is the host refusing to start a
// git process at all (fork/exec failing with EAGAIN or ENOMEM: the process,
// thread or memory limit is exhausted). That says nothing about the
// repository or the mirror and clears when the host's load does, so the
// caller should stop forking for this pass and retry on the next one
// (hivecommons/hive#27260).
func IsProcessStartFailure(err error) bool {
	return err != nil && (errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENOMEM))
}

// TrialPassStats says what one trial-merge pass did.
type TrialPassStats struct {
	// Heads is how many heads were merged onto their base tip; Skipped how
	// many conflict with the base itself, so their pairs stay predictions.
	Heads   int `json:"heads"`
	Skipped int `json:"skipped"`
	// Pairs and Trains are the pair and train trials made this pass, and
	// Runs the merge-tree runs the budget paid for (a train fold is one run
	// per member after the first).
	Pairs  int `json:"pairs"`
	Trains int `json:"trains"`
	Runs   int `json:"runs"`
}

// TrialMerger runs the trial merges on a read-only local mirror. It is safe
// for concurrent use as far as git is: one merger is meant to be owned by
// one pass loop, like the sweep that drives it.
type TrialMerger struct {
	// Root is the mirror's root directory; each repository's mirror is a
	// bare repository at Root/<owner>/<name>.git.
	Root string
	// MaxBytes bounds the mirror's size on disk. A pass that finds the
	// mirror past the bound stops before fetching: nothing is deleted and
	// nothing is written until an operator raises the bound or clears the
	// directory. Zero means no bound.
	MaxBytes int64
	// Env is appended to every git command's environment (nil for none):
	// the hardened, token-carrying pairs the caller built.
	Env []string
	// Run replaces the git invocation (tests).
	Run gitRunner
	// Log receives one line for every skipped or failed step.
	Log func(msg string, args ...any)
}

func (m *TrialMerger) log(msg string, args ...any) {
	if m != nil && m.Log != nil {
		m.Log(msg, args...)
	}
}

func (m *TrialMerger) run(ctx context.Context, dir string, env []string, args ...string) (string, int, error) {
	run := m.Run
	if run == nil {
		run = runGitCommand
	}
	return run(ctx, dir, env, args...)
}

// env returns a copy of the merger's base environment plus extra.
func (m *TrialMerger) env(extra ...string) []string {
	out := make([]string, 0, len(m.Env)+len(extra))
	out = append(out, m.Env...)
	return append(out, extra...)
}

// repoPart is one character a repository's owner or name may carry.
func repoPart(part string) bool {
	if part == "" || part == "." || part == ".." {
		return false
	}
	for _, r := range part {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// refPart is a branch name a base ref may carry: the repository charset
// plus the slash of a nested branch ("release/v6"), and none of the
// characters git reads as ref syntax.
func refPart(base string) bool {
	base = strings.TrimSpace(base)
	if base == "" || strings.HasPrefix(base, "-") || strings.HasPrefix(base, "/") || strings.HasSuffix(base, "/") ||
		strings.Contains(base, "..") || strings.Contains(base, "//") || strings.ContainsAny(base, " ~^:?*[\\\x00") {
		return false
	}
	if base == "@" || strings.Contains(base, "@{") {
		return false
	}
	for _, part := range strings.Split(base, "/") {
		if !repoPart(part) {
			return false
		}
	}
	return true
}

// Dir is the mirror of repo ("owner/name"), a bare repository under Root.
func (m *TrialMerger) Dir(repo string) (string, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || !repoPart(owner) || !repoPart(name) {
		return "", fmt.Errorf("trial merge: %q is not an owner/name repository", repo)
	}
	return filepath.Join(m.Root, owner, name+".git"), nil
}

// dirSizeBytes is a directory's size on disk.
func dirSizeBytes(path string) (int64, error) {
	var total int64
	err := filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// pullRef is where a pull request's head is mirrored.
func pullRef(number int) string { return "refs/pull/" + strconv.Itoa(number) + "/head" }

// firstLine is a command's first output line, trimmed.
func firstLine(out string) string {
	line, _, _ := strings.Cut(out, "\n")
	return strings.TrimSpace(line)
}

// Fetch updates the mirror of repo from url with one git fetch of the base
// branches and the numbered pull-request heads. A head whose pull ref is
// not advertised (a pull request listed before GitHub published its ref) is
// fetched by SHA. A refspec the remote does not have costs the batch its
// success, so a failed batch is retried one refspec at a time and only the
// refspecs that still fail are lost. A host that cannot start git at all
// (IsProcessStartFailure) is not a lost refspec: the fetch fails so the
// sweep can back off for the pass.
func (m *TrialMerger) Fetch(ctx context.Context, repo, url string, bases []string, heads map[int]string) error {
	dir, err := m.Dir(repo)
	if err != nil {
		return err
	}
	url = strings.TrimSpace(url)
	if url == "" || strings.HasPrefix(url, "-") {
		return fmt.Errorf("trial merge: refusing to fetch from %q", url)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if _, code, err := m.run(ctx, "", nil, "init", "--bare", dir); err != nil {
		return fmt.Errorf("trial merge: mirror init failed: %w", err)
	} else if code != 0 {
		return fmt.Errorf("trial merge: mirror init exited %d", code)
	}
	numbers := make([]int, 0, len(heads))
	for n := range heads {
		if n > 0 {
			numbers = append(numbers, n)
		}
	}
	sort.Ints(numbers)
	type wanted struct {
		spec   string
		number int // > 0 for a pull-request refspec
	}
	var wanteds []wanted
	for _, base := range bases {
		if refPart(base) {
			wanteds = append(wanteds, wanted{spec: "+" + baseRef(base) + ":" + baseRef(base)})
		}
	}
	for _, n := range numbers {
		wanteds = append(wanteds, wanted{spec: "+" + pullRef(n) + ":" + pullRef(n), number: n})
	}
	if len(wanteds) == 0 {
		return nil
	}
	specs := make([]string, 0, len(wanteds))
	for _, w := range wanteds {
		specs = append(specs, w.spec)
	}
	args := append([]string{"fetch", "--no-tags", url}, specs...)
	if _, code, err := m.run(ctx, dir, m.env(), args...); err == nil && code == 0 {
		return nil
	} else if IsProcessStartFailure(err) {
		return fmt.Errorf("trial merge: fetch failed: %w", err)
	}
	// Salvage the refspecs the batch lost, one fetch each, and fall back to
	// the known SHA for a pull ref the remote does not advertise.
	for _, w := range wanteds {
		if _, code, err := m.run(ctx, dir, m.env(), "fetch", "--no-tags", url, w.spec); err != nil || code != 0 {
			if IsProcessStartFailure(err) {
				return fmt.Errorf("trial merge: fetch failed: %w", err)
			}
			if w.number == 0 {
				m.log("trial merge: base branch unavailable in the mirror", "repo", repo, "spec", w.spec)
				continue
			}
			sha := strings.TrimSpace(heads[w.number])
			if sha == "" {
				m.log("trial merge: pull ref and SHA both unavailable", "repo", repo, "pr", w.number)
				continue
			}
			if _, code, err := m.run(ctx, dir, m.env(), "fetch", "--no-tags", url, "+"+sha+":"+pullRef(w.number)); err != nil || code != 0 {
				if IsProcessStartFailure(err) {
					return fmt.Errorf("trial merge: fetch failed: %w", err)
				}
				m.log("trial merge: head unavailable in the mirror", "repo", repo, "pr", w.number)
			}
		}
	}
	return nil
}

// baseRef is a base branch's mirror ref.
func baseRef(base string) string { return "refs/heads/" + base }

// Pass measures one repository: it fetches the mirror, merges every
// compared head onto its base tip, trials the pairs the file index relates
// and the trains the comparison shows, and stores the results. budget is
// the number of merge-tree runs the pass may spend; opts is the
// comparison's own options (its TrialMerge and TrainTrial hooks are
// ignored: this pass is what fills them). Nothing is pushed and no
// measurement is made for a head whose pull ref no longer matches the head
// the file list was read for.
func (m *TrialMerger) Pass(ctx context.Context, repo, url string, store *Store, opts Options, budget int) (TrialPassStats, error) {
	var stats TrialPassStats
	if m == nil || store == nil || budget <= 0 {
		return stats, nil
	}
	heads := store.CurrentHeads(repo)
	if len(heads) == 0 {
		return stats, nil
	}
	dir, err := m.Dir(repo)
	if err != nil {
		return stats, err
	}
	if m.MaxBytes > 0 {
		if size, err := dirSizeBytes(dir); err == nil && size > m.MaxBytes {
			return stats, fmt.Errorf("trial merge: mirror %s is %d bytes, past the %d-byte bound; raise auto_merge.pr_overlap.trial_merge.max_mirror_size_mb or clear the directory", dir, size, m.MaxBytes)
		}
	}
	byNumber := make(map[int]Head, len(heads))
	bases := []string{}
	for _, h := range heads {
		byNumber[h.Number] = h
		if h.Base != "" && refPart(h.Base) && !contains(bases, h.Base) {
			bases = append(bases, h.Base)
		}
	}
	sort.Strings(bases)
	headSHAs := make(map[int]string, len(heads))
	for _, h := range heads {
		headSHAs[h.Number] = h.SHA
	}
	if err := m.Fetch(ctx, repo, url, bases, headSHAs); err != nil {
		return stats, err
	}

	// The base tips this pass measures against; every measurement is keyed
	// by them, so a moved base re-measures instead of answering for a tip
	// it never saw.
	tipOf := map[string]string{}
	for _, base := range bases {
		out, code, err := m.run(ctx, dir, m.env(), "rev-parse", "--verify", baseRef(base))
		if IsProcessStartFailure(err) {
			return stats, err
		}
		if err != nil || code != 0 {
			m.log("trial merge: base branch not in the mirror", "repo", repo, "base", base)
			continue
		}
		tip := firstLine(out)
		tipOf[base] = tip
		store.RecordBaseTip(repo, base, tip)
	}
	if len(tipOf) == 0 {
		return stats, nil
	}
	trialMerge := func(a, b int) (bool, bool) {
		ha, hb := byNumber[a], byNumber[b]
		tip := tipOf[ha.Base]
		if tip == "" || ha.Base != hb.Base {
			return false, false
		}
		t, ok := store.PairTrial(repo, tip, ha.SHA, hb.SHA)
		return t.Conflict, ok
	}
	trainTrial := func(members []int) (bool, bool) {
		if len(members) == 0 {
			return false, false
		}
		base := byNumber[members[0]].Base
		tip := tipOf[base]
		if tip == "" {
			return false, false
		}
		memberSHAs := make(map[int]string, len(members))
		for _, n := range members {
			memberSHAs[n] = byNumber[n].SHA
		}
		t, ok := store.TrainTrial(repo, tip, memberSHAs)
		return t.Conflict, ok
	}

	// Candidates are every pair the file index relates, before any
	// measurement: a pair a clean trial lowered to LevelFile last pass is a
	// candidate again, and the store's tip-keyed lookup keeps it measured
	// while the tip stands. The trains are taken from the comparison as the
	// tracker will show it, with the measurements already stored; a pair
	// this pass measures shows in a train one pass later.
	predicted := Analyze(heads, opts)
	measuredOpts := opts
	measuredOpts.TrialMerge = trialMerge
	measuredOpts.TrainTrial = trainTrial
	asShown := Analyze(heads, measuredOpts)

	numbers := make([]int, 0, len(byNumber))
	for n := range byNumber {
		numbers = append(numbers, n)
	}
	sort.Ints(numbers)
	onBase := map[int]string{}
	for _, n := range numbers {
		if stats.Runs >= budget {
			break
		}
		h := byNumber[n]
		tip := tipOf[h.Base]
		if tip == "" {
			continue
		}
		out, code, err := m.run(ctx, dir, m.env(), "rev-parse", "--verify", pullRef(n))
		if IsProcessStartFailure(err) {
			return stats, err
		}
		if err != nil || code != 0 || firstLine(out) != h.SHA {
			// The pull request moved between the listing and the fetch;
			// its file list is being re-read, and the next pass measures
			// the new head.
			continue
		}
		out, code, err = m.run(ctx, dir, m.env(), "merge-tree", "--write-tree", baseRef(h.Base), pullRef(n))
		if IsProcessStartFailure(err) {
			return stats, err
		}
		if err != nil {
			m.log("trial merge: head-on-base merge failed", "repo", repo, "pr", n, "error", err)
			continue
		}
		stats.Runs++
		if code == 1 {
			// Conflicts with the base itself: until it merges cleanly, its
			// conflicts with siblings cannot be told apart from base drift.
			stats.Skipped++
			continue
		}
		if code != 0 {
			m.log("trial merge: head-on-base merge failed", "repo", repo, "pr", n, "code", code)
			continue
		}
		commit, err := m.commitTree(ctx, dir, firstLine(out), tip, h.SHA)
		if IsProcessStartFailure(err) {
			return stats, err
		}
		if err != nil {
			m.log("trial merge: head-on-base commit failed", "repo", repo, "pr", n, "error", err)
			continue
		}
		onBase[n] = commit
		stats.Heads++
	}

	type candidate struct{ lo, hi int }
	var candidates []candidate
	for _, n := range numbers {
		pr := predicted.PRs[n]
		if pr == nil {
			continue
		}
		for _, p := range pr.Overlaps {
			if p.With > n {
				candidates = append(candidates, candidate{n, p.With})
			}
		}
	}
	for _, c := range candidates {
		if stats.Runs >= budget {
			break
		}
		lo, hi := byNumber[c.lo], byNumber[c.hi]
		tip := tipOf[lo.Base]
		if tip == "" || lo.Base != hi.Base {
			continue
		}
		if onBase[c.lo] == "" || onBase[c.hi] == "" {
			continue
		}
		if _, ok := store.PairTrial(repo, tip, lo.SHA, hi.SHA); ok {
			continue
		}
		conflict, err := m.mergePair(ctx, dir, onBase[c.lo], onBase[c.hi])
		if IsProcessStartFailure(err) {
			return stats, err
		}
		if err != nil {
			m.log("trial merge: pair merge failed", "repo", repo, "pr", c.lo, "other", c.hi, "error", err)
			continue
		}
		stats.Runs++
		stats.Pairs++
		store.RecordPairTrial(repo, tip, lo.SHA, hi.SHA, conflict)
	}

	for _, train := range asShown.Trains {
		if stats.Runs >= budget {
			break
		}
		tip := tipOf[train.Base]
		if tip == "" || len(train.Members) < 2 {
			continue
		}
		memberSHAs := make(map[int]string, len(train.Members))
		commits := make([]string, 0, len(train.Members))
		for _, n := range train.Members {
			if onBase[n] == "" {
				commits = nil
				break
			}
			memberSHAs[n] = byNumber[n].SHA
			commits = append(commits, onBase[n])
		}
		if commits == nil {
			continue
		}
		if _, ok := store.TrainTrial(repo, tip, memberSHAs); ok {
			continue
		}
		conflict, ran, complete, err := m.fold(ctx, dir, commits, budget-stats.Runs)
		stats.Runs += ran
		if IsProcessStartFailure(err) {
			return stats, err
		}
		if err != nil {
			m.log("trial merge: train trial failed", "repo", repo, "train", train.ID, "error", err)
			continue
		}
		if !complete {
			// The budget stopped the fold midway: the runs are spent, the
			// verdict is not recorded, and nothing later fits either.
			break
		}
		stats.Trains++
		store.RecordTrainTrial(repo, tip, memberSHAs, conflict)
	}
	store.Prune()
	return stats, nil
}

// mergePair trials two heads' merged results: exit status 1 is a conflict,
// 0 a clean merge, anything else an error.
func (m *TrialMerger) mergePair(ctx context.Context, dir, a, b string) (conflict bool, err error) {
	_, code, err := m.run(ctx, dir, m.env(), "merge-tree", "--write-tree", a, b)
	if err != nil {
		return false, err
	}
	switch code {
	case 0:
		return false, nil
	case 1:
		return true, nil
	}
	return false, fmt.Errorf("merge-tree exited %d", code)
}

// fold merges every member's merged result together, in member order, and
// reports whether the whole train merges. ran is the merge-tree runs spent;
// budget is how many it may spend, and complete is false when the budget
// stopped the fold midway — its verdict is then the caller's not to record.
func (m *TrialMerger) fold(ctx context.Context, dir string, commits []string, budget int) (conflict bool, ran int, complete bool, err error) {
	cur := commits[0]
	for _, next := range commits[1:] {
		if ran >= budget {
			return false, ran, false, nil
		}
		out, code, err := m.run(ctx, dir, m.env(), "merge-tree", "--write-tree", cur, next)
		if err != nil {
			return false, ran, false, err
		}
		ran++
		if code == 1 {
			return true, ran, true, nil
		}
		if code != 0 {
			return false, ran, false, fmt.Errorf("merge-tree exited %d", code)
		}
		if cur, err = m.commitTree(ctx, dir, firstLine(out), cur, next); err != nil {
			return false, ran, false, err
		}
	}
	return false, ran, true, nil
}

// commitTree materializes a merge result as a commit with the given
// parents, under the pass's synthetic identity.
func (m *TrialMerger) commitTree(ctx context.Context, dir, tree string, parents ...string) (string, error) {
	args := []string{"commit-tree", tree}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	args = append(args, "-m", "pr-overlap trial merge")
	out, code, err := m.run(ctx, dir, m.env(trialMergeAuthorEnv...), args...)
	if err != nil || code != 0 {
		return "", fmt.Errorf("commit-tree exited %d: %w", code, err)
	}
	return firstLine(out), nil
}

// contains reports whether s is in list.
func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
