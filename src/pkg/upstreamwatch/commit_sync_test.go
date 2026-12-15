package upstreamwatch

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeCommitSource is a Source that also implements CommitListSource.
type fakeCommitSource struct {
	*fakeSource
	branch    string
	commits   []BranchCommit
	commitErr error
	sinces    []time.Time

	contains      map[string]bool
	containsErr   error
	containsCalls []string
}

func (f *fakeCommitSource) ResolveBranch(_ context.Context, branch string) (string, error) {
	if f.branch != "" {
		return f.branch, nil
	}
	if branch != "" {
		return branch, nil
	}
	return "main", nil
}

func (f *fakeCommitSource) ListBranchCommits(_ context.Context, branch string, since time.Time) (BranchListing, error) {
	f.sinces = append(f.sinces, since)
	if f.commitErr != nil {
		return BranchListing{}, f.commitErr
	}
	out := BranchListing{Branch: branch}
	for _, c := range f.commits {
		if c.Timestamp.After(since) {
			out.Commits = append(out.Commits, c)
		}
	}
	return out, nil
}

func (f *fakeCommitSource) ForkContains(_ context.Context, sha string) (bool, error) {
	f.containsCalls = append(f.containsCalls, sha)
	if f.containsErr != nil {
		return false, f.containsErr
	}
	return f.contains[sha], nil
}

func branchCommit(sha, subject string, at time.Time, files ...string) BranchCommit {
	return BranchCommit{
		SHA: sha, Subject: subject, Timestamp: at,
		HTMLURL: "https://github.com/NetHack/NetHack/commit/" + sha, Files: files,
	}
}

func commitWatch(src *fakeCommitSource, store Store, filer Filer, opts Options) *Watch {
	opts.Repo = "nethack"
	opts.Upstream = "NetHack/NetHack"
	opts.Label = "upstream/port"
	opts.Commits = true
	opts.Branch = "NetHack-5.0"
	return New(opts, src, &fakeContents{}, store, filer)
}

// An upstream branch with three commits not associated with any pull request
// under sources: [commits] produces one sync issue listing all three; a later
// run with one more commit updates that issue instead of filing another.
func TestWatchCommitsSyncFilesOneRollingIssue(t *testing.T) {
	store := &memStore{state: State{}}
	src := &fakeCommitSource{
		fakeSource: &fakeSource{},
		branch:     "NetHack-5.0",
		commits: []BranchCommit{
			branchCommit("aaa1111", "fix: first", t0.Add(time.Hour), "src/a.c"),
			branchCommit("bbb2222", "feat: second", t0.Add(2*time.Hour), "src/b.c", "include/b.h"),
			branchCommit("ccc3333", "chore: third", t0.Add(3*time.Hour)),
		},
	}
	filer := &fakeFiler{}
	w := commitWatch(src, store, filer, Options{StartFrom: t0})

	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(filer.filed) != 1 {
		t.Fatalf("filed %d issues, want 1", len(filer.filed))
	}
	issue := filer.filed[0]
	if !strings.Contains(issue.Title, "upstream: sync NetHack/NetHack@NetHack-5.0") {
		t.Errorf("title = %q", issue.Title)
	}
	for _, want := range []string{"aaa111", "bbb222", "ccc333", "fix: first", "feat: second", "chore: third", "`src/a.c`", "`include/b.h`", "upstream-ref: NetHack/NetHack@NetHack-5.0"} {
		if !strings.Contains(issue.Body, want) {
			t.Errorf("body missing %q:\n%s", want, issue.Body)
		}
	}
	if !reflect.DeepEqual(res.Filed, []string{"commits:NetHack-5.0"}) {
		t.Errorf("Filed = %v", res.Filed)
	}
	if !reflect.DeepEqual(res.SyncUpdated, []string{"commits:NetHack-5.0"}) {
		t.Errorf("SyncUpdated = %v", res.SyncUpdated)
	}
	rs := store.state["nethack"]
	bs := rs.Branches["NetHack-5.0"]
	if bs == nil {
		t.Fatal("branch state not recorded")
	}
	if bs.IssueNumber != 100 || len(bs.Listed) != 3 || bs.LastSHA != "ccc3333" {
		t.Errorf("branch state = %+v", bs)
	}
	if !bs.Watermark.Equal(t0.Add(3 * time.Hour)) {
		t.Errorf("branch watermark = %v", bs.Watermark)
	}
	// The first pass sets the PR/release window to start_from; the commits
	// source keeps its own per-branch watermark and must not move it further.
	if !rs.Watermark.Equal(t0) {
		t.Errorf("commits moved the global watermark to %v, want %v", rs.Watermark, t0)
	}

	src.commits = append(src.commits, branchCommit("ddd4444", "fix: fourth", t0.Add(4*time.Hour), "src/d.c"))
	res, err = w.Run(context.Background())
	if err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if len(filer.filed) != 1 {
		t.Fatalf("second run filed %d issues, want no new one", len(filer.filed))
	}
	if len(filer.updates) != 1 || filer.updateNums[0] != 100 {
		t.Fatalf("updates = %v %v, want issue 100 updated once", filer.updateNums, len(filer.updates))
	}
	body := filer.updates[0].Body
	for _, want := range []string{"aaa111", "ddd444", "fix: fourth", "`src/d.c`", "New upstream commits", "upstream-ref: NetHack/NetHack@NetHack-5.0"} {
		if !strings.Contains(body, want) {
			t.Errorf("updated body missing %q:\n%s", want, body)
		}
	}
	if bs := store.state["nethack"].Branches["NetHack-5.0"]; len(bs.Listed) != 4 || bs.LastSHA != "ddd4444" {
		t.Errorf("branch state after update = %+v", bs)
	}

	res, err = w.Run(context.Background())
	if err != nil {
		t.Fatalf("third Run: %v", err)
	}
	if len(filer.updates) != 1 {
		t.Errorf("a run without new commits updated the issue again")
	}
}

// Commits skipped by the source (merged PR or fork origin) and commits the
// fork already carries are never listed.
func TestWatchCommitsSyncDropsHandledAndPresentCommits(t *testing.T) {
	present := branchCommit("eee5555", "fix: already here", t0.Add(2*time.Hour), "src/e.c")
	direct := branchCommit("fff6666", "fix: direct push", t0.Add(3*time.Hour), "src/f.c")
	history := &fakeHistory{
		upstream: map[string]Commit{present.SHA: {SHA: present.SHA, AuthorDate: present.Timestamp, CommitDate: present.Timestamp}},
		fork:     []Commit{{SHA: present.SHA, AuthorDate: present.Timestamp, CommitDate: present.Timestamp}},
	}
	src := &fakeCommitSource{
		fakeSource: &fakeSource{},
		branch:     "NetHack-5.0",
		commits: []BranchCommit{
			{SHA: "aaa1111", Subject: "fix: via PR", Timestamp: t0.Add(time.Hour), Skip: "merged pull request handled by the prs source"},
			{SHA: "bbb2222", Subject: "fix: from fork", Timestamp: t0.Add(90 * time.Minute), Skip: "merged pull request came from the watching fork"},
			present,
			direct,
		},
	}
	filer := &fakeFiler{}
	w := commitWatch(src, &memStore{state: State{}}, filer, Options{StartFrom: t0, History: history})
	if _, err := w.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(filer.filed) != 1 {
		t.Fatalf("filed %d issues, want 1", len(filer.filed))
	}
	body := filer.filed[0].Body
	if strings.Contains(body, "aaa111") || strings.Contains(body, "bbb222") || strings.Contains(body, "eee555") {
		t.Errorf("body lists a commit that is already handled:\n%s", body)
	}
	if !strings.Contains(body, "fff666") || !strings.Contains(body, "fix: direct push") {
		t.Errorf("body missing the direct commit:\n%s", body)
	}
}

// max_issues_per_run counts the rolling sync issue like any other filing.
func TestWatchCommitsSyncRespectsIssueCap(t *testing.T) {
	store := &memStore{state: State{}}
	src := &fakeCommitSource{
		fakeSource: &fakeSource{items: []Item{prItem(1, t0.Add(time.Hour))}},
		branch:     "NetHack-5.0",
		commits:    []BranchCommit{branchCommit("aaa1111", "fix: direct", t0.Add(2*time.Hour), "a.go")},
	}
	filer := &fakeFiler{}
	w := commitWatch(src, store, filer, Options{StartFrom: t0, MaxIssuesPerRun: 1})
	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(filer.filed) != 1 || !reflect.DeepEqual(res.Filed, []string{"upstream#1"}) {
		t.Fatalf("filed = %v, want only the PR issue", res.Filed)
	}
	if !res.Capped || res.Remaining != 1 {
		t.Errorf("Capped/Remaining = %v/%d, want true/1", res.Capped, res.Remaining)
	}
	if bs := store.state["nethack"].Branches["NetHack-5.0"]; !bs.Watermark.IsZero() {
		t.Errorf("capped commits moved the branch watermark to %v", bs.Watermark)
	}
}

// Once the fork's default branch contains the newest listed commit, the watch
// closes the rolling issue as completed and records the branch ported.
func TestWatchCommitsSyncClosesRollingIssue(t *testing.T) {
	store := &memStore{state: State{}}
	rs := store.state.Repo("nethack")
	rs.Refs = map[string]*RefRecord{"commits:NetHack-5.0": {Ref: "commits:NetHack-5.0", Status: StatusFiled, IssueNumber: 100}}
	bs := rs.Branch("NetHack-5.0")
	bs.IssueNumber = 100
	bs.Watermark = t0.Add(3 * time.Hour)
	bs.ListedThrough = t0.Add(3 * time.Hour)
	bs.Listed = []string{"ccc3333"}
	bs.LastSHA = "ccc3333"
	src := &fakeCommitSource{fakeSource: &fakeSource{}, branch: "NetHack-5.0", contains: map[string]bool{"ccc3333": true}}
	filer := &fakeFiler{issues: map[int]IssueOutcome{100: {Open: true}}}
	w := commitWatch(src, store, filer, Options{})
	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !reflect.DeepEqual(filer.closes, []int{100}) {
		t.Fatalf("closes = %v, want [100]", filer.closes)
	}
	if !reflect.DeepEqual(res.Ported, []string{"commits:NetHack-5.0"}) {
		t.Errorf("Ported = %v", res.Ported)
	}
	if bs := store.state["nethack"].Branches["NetHack-5.0"]; bs.IssueNumber != 0 || bs.FinishedIssue != 100 || len(bs.Listed) != 0 {
		t.Errorf("branch state after close = %+v", bs)
	}
	if rec, ok := store.state["nethack"].Refs["commits:NetHack-5.0"]; !ok || rec.Status != StatusPorted {
		t.Errorf("ref record = %+v, want ported", rec)
	}
}

// A rolling issue dismissed as not planned is recorded dismissed and never
// updated again; the next new commit opens a fresh issue.
func TestWatchCommitsSyncDismissesRollingIssue(t *testing.T) {
	store := &memStore{state: State{}}
	rs := store.state.Repo("nethack")
	rs.Refs = map[string]*RefRecord{"commits:NetHack-5.0": {Ref: "commits:NetHack-5.0", Status: StatusFiled, IssueNumber: 100}}
	bs := rs.Branch("NetHack-5.0")
	bs.IssueNumber = 100
	bs.Watermark = t0.Add(3 * time.Hour)
	bs.ListedThrough = t0.Add(3 * time.Hour)
	bs.Listed = []string{"ccc3333"}
	bs.LastSHA = "ccc3333"
	src := &fakeCommitSource{
		fakeSource: &fakeSource{},
		branch:     "NetHack-5.0",
		commits:    []BranchCommit{branchCommit("ddd4444", "fix: after dismissal", t0.Add(4*time.Hour), "d.c")},
	}
	filer := &fakeFiler{issues: map[int]IssueOutcome{100: {Dismissed: true}}}
	w := commitWatch(src, store, filer, Options{})
	res, err := w.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(filer.filed) != 0 || len(filer.updates) != 0 {
		t.Fatalf("dismissed issue was filed/updated: filed %d updates %d", len(filer.filed), len(filer.updates))
	}
	if !reflect.DeepEqual(res.Dismissed, []string{"commits:NetHack-5.0"}) {
		t.Errorf("Dismissed = %v", res.Dismissed)
	}
	bs = store.state["nethack"].Branches["NetHack-5.0"]
	if bs.IssueNumber != 0 || bs.FinishedIssue != 100 || len(bs.Listed) != 0 {
		t.Errorf("branch state after dismissal = %+v", bs)
	}

	// The next pass sees the new commit and opens a fresh issue rather than
	// re-adopting the dismissed one.
	filer.issues = map[int]IssueOutcome{100: {Dismissed: true}}
	if _, err := w.Run(context.Background()); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if len(filer.filed) != 1 {
		t.Fatalf("filed %d issues after dismissal, want 1", len(filer.filed))
	}
	if !strings.Contains(filer.filed[0].Body, "ddd444") {
		t.Errorf("new issue does not list the post-dismissal commit:\n%s", filer.filed[0].Body)
	}
}
