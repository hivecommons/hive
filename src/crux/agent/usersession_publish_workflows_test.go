package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/pushbroker"
)

// workflowTierScoper records the token tier each push token is minted at.
type workflowTierScoper struct{ tiers []agentmode.TokenTier }

func (s *workflowTierScoper) ScopedTokenForRepos(_ context.Context, tier agentmode.TokenTier, _ []string) (string, error) {
	s.tiers = append(s.tiers, tier)
	return testPushToken, nil
}

func workflowsAllowed() bool { return true }

// The caller's answer must cover everything the pushed commit can hold, so it
// is asked only once the hive holds that commit, and before any token exists.
func TestUserSessionPushSessionBranchAsksForWorkflowsAfterTheBundle(t *testing.T) {
	f := newPushFixture(t)
	asked := 0
	_, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, func() bool {
		asked++
		if _, ok := f.call("rev-parse"); !ok {
			t.Error("asked before the hive held the commit")
		}
		if len(f.minter.repos) != 0 {
			t.Error("asked after the token was minted")
		}
		return true
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Errorf("asked %d times, want once", asked)
	}
}

// Only the trusted tier asks GitHub for `workflows: write`, so a branch that
// changes .github/workflows/ can be pushed only with a trusted-tier token.
// The push answers with the tier it used, for the log and the audit.
func TestUserSessionPushSessionBranchWorkflowsTier(t *testing.T) {
	for _, tc := range []struct {
		workflows bool
		want      agentmode.TokenTier
		wantTier  string
	}{
		{true, agentmode.TokenTierTrusted, crux.UserSessionPushTierWorkflows},
		{false, agentmode.TokenTierContributor, crux.UserSessionPushTierContributor},
	} {
		f := newPushFixture(t)
		scoper := &workflowTierScoper{}
		f.r.cloneMinter = pushbroker.GitHubAppMinter{Auth: scoper}
		_, tier, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, func() bool { return tc.workflows }, nil)
		if err != nil {
			t.Fatalf("workflows=%v: %v", tc.workflows, err)
		}
		if tier != tc.wantTier {
			t.Errorf("workflows=%v answered tier %q, want %q", tc.workflows, tier, tc.wantTier)
		}
		want := []agentmode.TokenTier{tc.want}
		if tc.workflows {
			want = []agentmode.TokenTier{pushbroker.ReadOnlyTier, tc.want}
		}
		if !slices.Equal(scoper.tiers, want) {
			t.Errorf("workflows=%v minted tiers %v, want %v", tc.workflows, scoper.tiers, want)
		}
		f.assertNoTokenAnywhere(t)
	}
}

func TestUserSessionPushSessionBranchRequiresWorkflowConfirmation(t *testing.T) {
	const path = ".github/workflows/ci.yml"
	for _, tc := range []struct {
		name      string
		confirmed *crux.UserSessionWorkflowConfirmation
		wantPush  bool
	}{
		{"absent", nil, false},
		{"stale head", &crux.UserSessionWorkflowConfirmation{Commit: strings.Repeat("a", 40), Files: []string{path}}, false},
		{"missing path", &crux.UserSessionWorkflowConfirmation{Commit: testPushCommit}, false},
		{"confirmed", &crux.UserSessionWorkflowConfirmation{Commit: testPushCommit, Files: []string{path}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPushFixture(t)
			scoper := &workflowTierScoper{}
			f.r.cloneMinter = pushbroker.GitHubAppMinter{Auth: scoper}
			git := f.r.git
			f.r.git = func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
				if pushSubcommand(args) == "log" {
					return []byte(path + "\x00"), nil
				}
				return git(ctx, dir, env, args...)
			}
			_, tier, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, workflowsAllowed, tc.confirmed)
			_, pushed := f.call("push")
			if tc.wantPush {
				if err != nil || !pushed || tier != crux.UserSessionPushTierWorkflows || !slices.Equal(scoper.tiers, []agentmode.TokenTier{pushbroker.ReadOnlyTier, agentmode.TokenTierTrusted}) {
					t.Fatalf("confirmed push: err=%v pushed=%v tier=%s minted=%v", err, pushed, tier, scoper.tiers)
				}
			} else {
				var changes *crux.UserSessionWorkflowConfirmation
				if !errors.As(err, &changes) || changes.Commit != testPushCommit || !slices.Equal(changes.Files, []string{path}) {
					t.Fatalf("missing confirmation request: %v", err)
				}
				if pushed || !slices.Equal(scoper.tiers, []agentmode.TokenTier{pushbroker.ReadOnlyTier}) {
					t.Fatalf("unconfirmed: pushed=%v minted=%v", pushed, scoper.tiers)
				}
			}
			f.assertNoTokenAnywhere(t)
		})
	}
}

func TestUserSessionPushSessionBranchFailsClosedOnWorkflowInspectionError(t *testing.T) {
	for _, sub := range []string{"ls-remote", "log"} {
		f := newPushFixture(t)
		scoper := &workflowTierScoper{}
		f.r.cloneMinter = pushbroker.GitHubAppMinter{Auth: scoper}
		git := f.r.git
		f.r.git = func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
			if pushSubcommand(args) == sub {
				return nil, errors.New("cannot inspect changes")
			}
			return git(ctx, dir, env, args...)
		}
		_, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, workflowsAllowed, nil)
		if _, pushed := f.call("push"); err == nil || pushed || !slices.Equal(scoper.tiers, []agentmode.TokenTier{pushbroker.ReadOnlyTier}) {
			t.Fatalf("%s failed: err=%v pushed=%v minted=%v", sub, err, pushed, scoper.tiers)
		}
		f.assertNoTokenAnywhere(t)
	}
}

// Exercise Git's actual path and revision handling, including a move out of
// the directory, an edit later reverted, and an already published change.
func TestUserSessionWorkflowFiles(t *testing.T) {
	w := newRealGitWorkspace(t)
	origin := filepath.Join(w.dir, "origin")
	const ref = "refs/heads/hive-session/abc"
	const old = ".github/workflows/old.yml"
	const added = ".github/workflows/build café.yml"
	if err := os.MkdirAll(filepath.Join(origin, ".github/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.commitFile(origin, old, "old\n")
	repo := filepath.Join(w.dir, "session")
	w.git(w.dir, "clone", "-q", origin, repo)
	git := func(args ...string) ([]byte, error) {
		return execUserSessionGit(context.Background(), repo, w.env, args...)
	}
	check := func(commit string, want []string) {
		t.Helper()
		files, err := sessionWorkflowFiles(git, nil, origin, ref, commit)
		if err != nil || !slices.Equal(files, want) {
			t.Fatalf("workflow files = %q, err=%v, want %q", files, err, want)
		}
	}
	// A newer default branch outside the bundle must not cause a prompt.
	w.commitFile(origin, old, "updated upstream\n")
	check(w.commitFile(repo, "README", "ordinary change\n"), nil)
	w.commitFile(repo, added, "new\n")
	w.git(repo, "mv", old, "old.yml")
	w.git(repo, "commit", "-qm", "move workflow")
	w.commitFile(repo, added, "edited\n")
	commit := w.commitFile(repo, added, "new\n")
	check(commit, []string{added, old})
	w.git(repo, "push", "-q", origin, "HEAD:"+ref)
	check(w.commitFile(repo, "README", "more ordinary changes\n"), nil)
}

// GitHub's refusal alone does not tell the person what to do next.
func TestUserSessionPushSessionBranchExplainsWorkflowRefusal(t *testing.T) {
	const refusal = "! [remote rejected] (refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission)"
	f := newPushFixture(t)
	git := f.r.git
	f.r.git = func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
		if pushSubcommand(args) == "push" {
			return []byte(refusal), errors.New("exit 1")
		}
		return git(ctx, dir, env, args...)
	}
	_, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, nil, nil)
	if err == nil {
		t.Fatal("a refused push reported success")
	}
	if !strings.Contains(err.Error(), "push the branch yourself") {
		t.Errorf("the workflow refusal does not say what to do next: %v", err)
	}
	if !strings.Contains(err.Error(), ".github/workflows/ci.yml") {
		t.Errorf("the error lost GitHub's own message: %v", err)
	}
	f.assertNoTokenAnywhere(t)
}

// The Workflows tier is not the caller's alone to grant: the sessions group
// shares the clone, so the runtime keeps the tier only when it can show the
// session's branch was moved only from its own closed worktree, and pushes at
// the contributor tier when it cannot.
func TestUserSessionPushSessionBranchWorkflowsNeedsOwnBranch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
	}{
		{"branch or worktree another session could have written", userSessionPushWorkflowsOwnScript},
		{"branch moved elsewhere, or worktree not clean on it", userSessionPushWorkflowsCleanScript},
	} {
		f := newPushFixture(t)
		f.priv.failOn = tc.script
		scoper := &workflowTierScoper{}
		f.r.cloneMinter = pushbroker.GitHubAppMinter{Auth: scoper}
		if _, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, workflowsAllowed, nil); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(scoper.tiers) != 1 || scoper.tiers[0] != agentmode.TokenTierContributor {
			t.Errorf("%s: minted tiers %v, want one contributor token", tc.name, scoper.tiers)
		}
		if _, ok := f.call("push"); !ok {
			t.Errorf("%s: the push did not run at the contributor tier", tc.name)
		}
		f.assertNoTokenAnywhere(t)
	}
}

// The provenance check runs as root for the ref and the worktree's inodes and
// as the session uid for the worktree's state, always before any token is
// minted.
func TestUserSessionPushSessionBranchWorkflowsCheck(t *testing.T) {
	f := newPushFixture(t)
	if _, _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, workflowsAllowed, nil); err != nil {
		t.Fatal(err)
	}
	org, name, err := splitUserSessionRepo(testWorkspaceRepo)
	if err != nil {
		t.Fatal(err)
	}
	clone := userSessionWorkspaceDir(org, name)
	ws := userSessionWorktreeDir(testSessionID, org, name)
	branch := userSessionWorktreeBranch(testSessionID)
	own := privCallsWithScript(f.priv, userSessionPushWorkflowsOwnScript)
	if len(own) != 1 {
		t.Fatalf("the ownership check ran %d times, want 1", len(own))
	}
	if own[0].user != userSessionRootSpec {
		t.Errorf("the ownership check ran as %q, want root", own[0].user)
	}
	if want := []string{clone, "refs/heads/" + branch, strconv.Itoa(testSessionUID), testPushCommit, ws}; !slices.Equal(own[0].argv[4:], want) {
		t.Errorf("the ownership check took %v, want %v", own[0].argv[4:], want)
	}
	clean := privCallsWithScript(f.priv, userSessionPushWorkflowsCleanScript)
	if len(clean) != 1 {
		t.Fatalf("the clean check ran %d times, want 1", len(clean))
	}
	if want := userSessionSpec(testSessionUID); clean[0].user != want {
		t.Errorf("the clean check ran as %q, want %q", clean[0].user, want)
	}
	if want := []string{clone, ws, branch, testPushCommit}; !slices.Equal(clean[0].argv[4:], want) {
		t.Errorf("the clean check took %v, want %v", clean[0].argv[4:], want)
	}
	if f.mintedByCheck {
		t.Error("the token was minted before the provenance check ran")
	}
}

// commitFile commits one file in a worktree the way a person does.
func (w *realGitWorkspace) commitFile(ws, name, content string) string {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
	w.git(ws, "add", name)
	w.git(ws, "commit", "-qm", "change "+name)
	return w.git(ws, "rev-parse", "HEAD")
}

// The ownership script itself, run for real against a shared clone made the
// way the hive makes one: what it accepts and what it refuses.
func TestUserSessionWorkflowsOwnScript(t *testing.T) {
	w := newRealGitWorkspace(t)
	branch := userSessionWorktreeBranch(testSessionID)
	ws, _ := w.add("own", branch)
	first := w.git(ws, "rev-parse", "HEAD")
	ref := "refs/heads/" + branch
	refFile := filepath.Join(w.clone, ".git", ref)
	me := strconv.Itoa(os.Getuid())
	other := strconv.Itoa(os.Getuid() + 1)
	script, clone := userSessionPushWorkflowsOwnScript, w.clone

	w.script(script, clone, ref, me, first, ws)

	// An ordinary commit makes git write the ref group-writable; the session
	// must still pass, or no session that did any work ever would.
	commit := w.commitFile(ws, "work.txt", "work\n")
	if m := modeOf(t, refFile); m.Perm()&0o020 == 0 {
		t.Fatalf("the ref is %v after a commit; this test no longer covers a group-writable one", m)
	}
	// So does a file the hive's hand-over scripts leave group-writable.
	if err := os.MkdirAll(filepath.Join(ws, userSessionOutboundDir), 0o770); err != nil {
		t.Fatal(err)
	}
	handover := filepath.Join(ws, userSessionOutboundDir, ".gitignore")
	if err := os.WriteFile(handover, []byte("*\n"), 0o660); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(handover, 0o660); err != nil {
		t.Fatal(err)
	}
	w.script(script, clone, ref, me, commit, ws)

	refused := func(what string, args ...string) {
		t.Helper()
		if _, err := w.scriptErr(script, args...); err == nil {
			t.Errorf("%s passed", what)
		}
	}
	refused("a ref naming a commit other than the bundled one", clone, ref, me, first, ws)
	refused("a ref and worktree of another uid", clone, ref, other, commit, ws)
	refused("a missing worktree", clone, ref, me, commit, ws+"-gone")
	if err := os.Chmod(ws, 0o770); err != nil {
		t.Fatal(err)
	}
	refused("a worktree other sessions can write", clone, ref, me, commit, ws)
	if err := os.Chmod(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	w.script(script, clone, ref, me, commit, ws)

	aside := filepath.Join(w.dir, "ref-aside")
	if err := os.Rename(refFile, aside); err != nil {
		t.Fatal(err)
	}
	refused("a ref with no loose file", clone, ref, me, commit, ws)
	if err := os.Symlink(aside, refFile); err != nil {
		t.Fatal(err)
	}
	refused("a symlinked ref", clone, ref, me, commit, ws)

	// The same for the directory the session branches are in.
	if err := os.Remove(refFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(aside, refFile); err != nil {
		t.Fatal(err)
	}
	w.script(script, clone, ref, me, commit, ws)
	dir := filepath.Dir(refFile)
	if err := os.Rename(dir, dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"-moved", dir); err != nil {
		t.Fatal(err)
	}
	refused("a ref below a symlinked directory", clone, ref, me, commit, ws)
}

// The clean script itself: the session's own worktree, on its own branch,
// with nothing uncommitted that a push would not carry anyway.
func TestUserSessionWorkflowsCleanScript(t *testing.T) {
	w := newRealGitWorkspace(t)
	branch := userSessionWorktreeBranch(testSecondSessionID)
	ws, _ := w.add("clean", branch)
	script, clone := userSessionPushWorkflowsCleanScript, w.clone
	commit := w.commitFile(ws, "work.txt", "work\n")
	refused := func(what string) {
		t.Helper()
		if _, err := w.scriptErr(script, clone, ws, branch, commit); err == nil {
			t.Errorf("%s passed", what)
		}
	}

	w.script(script, clone, ws, branch, commit)

	// An untracked file alone changes nothing a push carries.
	if err := os.WriteFile(filepath.Join(ws, "untracked.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.script(script, clone, ws, branch, commit)

	if err := os.WriteFile(filepath.Join(ws, "README"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("a worktree with uncommitted changes to tracked files")
	w.git(ws, "checkout", "-q", "--", "README")

	// A status git cannot read is a doubt, not a clean worktree.
	index := w.git(ws, "rev-parse", "--path-format=absolute", "--git-path", "index")
	good, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte("not an index"), 0o644); err != nil {
		t.Fatal(err)
	}
	refused("a worktree whose status git cannot read")
	if err := os.WriteFile(index, good, 0o644); err != nil {
		t.Fatal(err)
	}
	w.script(script, clone, ws, branch, commit)

	// The index and the reflog are only the session's while the entry is closed.
	entry := w.git(ws, "rev-parse", "--absolute-git-dir")
	if err := os.Chmod(entry, 0o755); err != nil {
		t.Fatal(err)
	}
	refused("a worktree entry other sessions can reach")
	// A resume closes it again.
	w.add("clean", branch)
	w.script(script, clone, ws, branch, commit)

	// A worktree on another branch says nothing about the session's own.
	w.git(ws, "checkout", "-q", "-b", "another")
	refused("a worktree on another branch")
}

// The reflog test: whatever the session does to its branch in its own worktree
// passes, and a branch moved from anywhere else does not, even once the
// session has committed on top of it.
func TestUserSessionWorkflowsCleanScriptFollowsTheBranch(t *testing.T) {
	w := newRealGitWorkspace(t)
	branch := userSessionWorktreeBranch(testSessionID)
	ws, _ := w.add("follow", branch)
	script, clone := userSessionPushWorkflowsCleanScript, w.clone
	head := func() string { return w.git(ws, "rev-parse", "HEAD") }
	accepted := func(after string) {
		t.Helper()
		if out, err := w.scriptErr(script, clone, ws, branch, head()); err != nil {
			t.Errorf("refused after %s: %v: %s", after, err, out)
		}
	}

	accepted("the worktree was added")
	w.commitFile(ws, "one", "1\n")
	w.git(ws, "commit", "-q", "--amend", "-m", "amended")
	accepted("an amend")
	w.git(ws, "checkout", "-q", "-b", "side", "HEAD~1")
	w.commitFile(ws, "side", "s\n")
	w.git(ws, "checkout", "-q", branch)
	w.git(ws, "merge", "-q", "--no-edit", "side")
	accepted("a merge")
	w.git(ws, "reset", "-q", "--hard", "HEAD~1")
	w.git(ws, "rebase", "-q", "side")
	accepted("a reset and a rebase")
	w.git(ws, "checkout", "-q", "side")
	w.git(ws, "checkout", "-q", "-")
	w.git(ws, "checkout", "-q", "--detach")
	w.git(ws, "checkout", "-q", branch)
	accepted("switching away and back")

	// Another session writes the group-writable ref in place: the owner, the
	// mode and the inode stay as they were.
	refFile := filepath.Join(clone, ".git", "refs", "heads", branch)
	planted := w.git(ws, "commit-tree", "-p", "HEAD", "-m", "planted", "HEAD^{tree}")
	if err := os.WriteFile(refFile, []byte(planted+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.scriptErr(script, clone, ws, branch, planted); err == nil {
		t.Error("a branch another session repointed passed")
	}
	w.commitFile(ws, "two", "2\n")
	if _, err := w.scriptErr(script, clone, ws, branch, head()); err == nil {
		t.Error("a commit on top of a planted one passed")
	}
}

// A write to the branch while the session has another one checked out leaves no
// gap in the reflog: the switch back logs the planted commit as its target.
func TestUserSessionWorkflowsCleanScriptRefusesAWriteWhileAway(t *testing.T) {
	for name, back := range map[string]func(w *realGitWorkspace, ws, branch string){
		"checkout": func(w *realGitWorkspace, ws, branch string) { w.git(ws, "checkout", "-q", branch) },
		"checkout and a commit": func(w *realGitWorkspace, ws, branch string) {
			w.git(ws, "checkout", "-q", branch)
			w.commitFile(ws, "two", "2\n")
		},
		"rebase":       func(w *realGitWorkspace, ws, branch string) { w.git(ws, "rebase", "-q", "topic", branch) },
		"symbolic-ref": func(w *realGitWorkspace, ws, branch string) { w.git(ws, "symbolic-ref", "HEAD", "refs/heads/"+branch) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newRealGitWorkspace(t)
			branch := userSessionWorktreeBranch(testSessionID)
			ws, _ := w.add("away", branch)
			w.commitFile(ws, "one", "1\n")
			w.git(ws, "checkout", "-q", "-b", "topic")
			planted := w.git(ws, "commit-tree", "-p", "HEAD", "-m", "planted", "HEAD^{tree}")
			if err := os.WriteFile(filepath.Join(w.clone, ".git", "refs", "heads", branch), []byte(planted+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			back(w, ws, branch)
			if _, err := w.scriptErr(userSessionPushWorkflowsCleanScript, w.clone, ws, branch, w.git(ws, "rev-parse", "HEAD")); err == nil {
				t.Error("a branch planted while the session was away passed")
			}
		})
	}
}

// A branch kept without a worktree could have been moved by anyone meanwhile,
// so a worktree added for it later never passes.
func TestUserSessionWorkflowsCleanScriptRefusesAKeptBranch(t *testing.T) {
	w := newRealGitWorkspace(t)
	branch := userSessionWorktreeBranch(testSessionID)
	ws, _ := w.add("kept", branch)
	w.commitFile(ws, "one", "1\n")
	if out := w.remove(ws, branch); !strings.Contains(out, "kept branch "+branch) {
		t.Fatalf("the branch was not kept: %q", out)
	}
	ws, _ = w.add("kept", branch)
	for _, after := range []string{"the add", "a commit"} {
		if after == "a commit" {
			w.commitFile(ws, "two", "2\n")
		}
		if _, err := w.scriptErr(userSessionPushWorkflowsCleanScript, w.clone, ws, branch, w.git(ws, "rev-parse", "HEAD")); err == nil {
			t.Errorf("a re-added kept branch passed after %s", after)
		}
	}
}

// Closing the worktree and its entry must not close what sessions share: the
// objects, refs and reflogs a session adds to the clone stay group-writable,
// and git still works beside an entry it cannot read.
func TestUserSessionClosedWorktreeKeepsTheCloneShared(t *testing.T) {
	w := newRealGitWorkspace(t)
	own := filepath.Join(w.dir, "handed")
	if err := os.Mkdir(own, 0o700); err != nil {
		t.Fatal(err)
	}
	me, gid := strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid())
	w.script(userSessionWorktreeOwnScript, own, me, gid, me)
	if m := modeOf(t, own); m.Perm() != 0o700 {
		t.Errorf("a handed-over worktree is %v, want 0700", m)
	}
	// A resume closes a worktree an earlier release left group-writable.
	if err := os.Chmod(own, 0o770); err != nil {
		t.Fatal(err)
	}
	w.script(userSessionWorktreeOwnScript, own, me, gid, me)
	if m := modeOf(t, own); m.Perm() != 0o700 {
		t.Errorf("a resumed worktree is %v, want 0700", m)
	}

	ws, _ := w.add("a", "hive-session/aaaa")
	sharedDirs := func() []string {
		var dirs []string
		for _, root := range []string{"objects", "refs/heads", "logs/refs/heads"} {
			err := filepath.WalkDir(filepath.Join(w.clone, ".git", root), func(p string, d os.DirEntry, err error) error {
				if err == nil && d.IsDir() {
					dirs = append(dirs, p)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		return dirs
	}
	before := sharedDirs()
	w.git(ws, "checkout", "-q", "-b", "topic/one")
	w.commitFile(ws, "a", "a\n")
	added := 0
	for _, dir := range sharedDirs() {
		if slices.Contains(before, dir) {
			continue
		}
		added++
		if m := modeOf(t, dir); m.Perm()&0o020 == 0 {
			t.Errorf("%s is %v: other sessions cannot write in it", dir, m)
		}
	}
	if added == 0 {
		t.Error("the commit added no directory to the clone; this test checks nothing")
	}

	entry := w.git(ws, "rev-parse", "--absolute-git-dir")
	if m := modeOf(t, entry); m.Perm() != 0o700 {
		t.Errorf("worktree entry %s is %v, want 0700", entry, m)
	}
	if os.Getuid() == 0 {
		return // root reads it whatever the mode
	}
	if err := os.Chmod(entry, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(entry, 0o700) })
	second, _ := w.add("b", "hive-session/bbbb")
	w.commitFile(second, "b", "b\n")
	if err := os.Chmod(entry, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := w.git(ws, "status", "--porcelain"); got != "" {
		t.Errorf("the closed worktree changed: %q", got)
	}
}
