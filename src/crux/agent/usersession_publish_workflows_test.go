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

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/crux/pushbroker"
)

// workflowTierScoper records the token tier each push token is minted at.
type workflowTierScoper struct{ tiers []agentmode.TokenTier }

func (s *workflowTierScoper) ScopedTokenForRepos(_ context.Context, tier agentmode.TokenTier, _ []string) (string, error) {
	s.tiers = append(s.tiers, tier)
	return testPushToken, nil
}

// Only the trusted tier asks GitHub for `workflows: write`, so a branch that
// changes .github/workflows/ can be pushed only with a trusted-tier token.
func TestUserSessionPushSessionBranchWorkflowsTier(t *testing.T) {
	for _, tc := range []struct {
		workflows bool
		want      agentmode.TokenTier
	}{
		{true, agentmode.TokenTierTrusted},
		{false, agentmode.TokenTierContributor},
	} {
		f := newPushFixture(t)
		scoper := &workflowTierScoper{}
		f.r.cloneMinter = pushbroker.GitHubAppMinter{Auth: scoper}
		if _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, tc.workflows); err != nil {
			t.Fatalf("workflows=%v: %v", tc.workflows, err)
		}
		if len(scoper.tiers) != 1 {
			t.Fatalf("workflows=%v minted %d tokens, want 1", tc.workflows, len(scoper.tiers))
		}
		if scoper.tiers[0] != tc.want {
			t.Errorf("workflows=%v minted tier %q, want %q", tc.workflows, scoper.tiers[0], tc.want)
		}
		f.assertNoTokenAnywhere(t)
	}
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
	_, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, false)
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
// session's branch and worktree are its own uid's work alone, and pushes at
// the contributor tier when it cannot.
func TestUserSessionPushSessionBranchWorkflowsNeedsOwnBranch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
	}{
		{"branch or worktree not the session's own uid's work", userSessionPushWorkflowsOwnScript},
		{"worktree not clean on its own branch", userSessionPushWorkflowsCleanScript},
	} {
		f := newPushFixture(t)
		f.priv.failOn = tc.script
		scoper := &workflowTierScoper{}
		f.r.cloneMinter = pushbroker.GitHubAppMinter{Auth: scoper}
		if _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, true); err != nil {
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
	if _, err := f.r.PushSessionBranch(context.Background(), testSessionID, testWorkspaceRepo, true); err != nil {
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
	if want := []string{clone, ws, branch}; !slices.Equal(clean[0].argv[4:], want) {
		t.Errorf("the clean check took %v, want %v", clean[0].argv[4:], want)
	}
	if f.mintedByCheck {
		t.Error("the token was minted before the provenance check ran")
	}
}

// The ownership script itself, run for real against a shared clone made the
// way the hive makes one: what it accepts and what it refuses.
func TestUserSessionWorkflowsOwnScript(t *testing.T) {
	w := newRealGitWorkspace(t)
	branch := userSessionWorktreeBranch(testSessionID)
	ws, _ := w.add("own", branch)
	commit := w.git(ws, "rev-parse", "HEAD")
	// The fixture has a single commit, so make another one that no ref names.
	otherCommit := w.git(ws, "commit-tree", "-p", "HEAD", "-m", "other", "HEAD^{tree}")
	ref := "refs/heads/" + branch
	refFile := filepath.Join(w.clone, ".git", ref)
	me := strconv.Itoa(os.Getuid())
	other := strconv.Itoa(os.Getuid() + 1)
	script, clone := userSessionPushWorkflowsOwnScript, w.clone

	w.script(script, clone, ref, me, commit, ws) // the session's own work alone

	if _, err := w.scriptErr(script, clone, ref, me, otherCommit, ws); err == nil {
		t.Error("a ref naming a commit other than the bundled one passed")
	}
	if _, err := w.scriptErr(script, clone, ref, other, commit, ws); err == nil {
		t.Error("a worktree with an inode another uid wrote passed")
	}
	readme := filepath.Join(ws, "README")
	if err := os.Chmod(readme, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := w.scriptErr(script, clone, ref, me, commit, ws); err == nil {
		t.Error("a group-writable worktree file passed")
	}
	if err := os.Chmod(readme, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(refFile, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := w.scriptErr(script, clone, ref, me, commit, ws); err == nil {
		t.Error("a group-writable ref passed")
	}
	if err := os.Chmod(refFile, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(refFile); err != nil {
		t.Fatal(err)
	}
	if _, err := w.scriptErr(script, clone, ref, me, commit, ws); err == nil {
		t.Error("a ref with no loose file passed")
	}
}

// The clean script itself: the session's own worktree, on its own branch,
// with nothing uncommitted that a push would not carry anyway.
func TestUserSessionWorkflowsCleanScript(t *testing.T) {
	w := newRealGitWorkspace(t)
	branch := userSessionWorktreeBranch(testSecondSessionID)
	ws, _ := w.add("clean", branch)
	script, clone := userSessionPushWorkflowsCleanScript, w.clone

	w.script(script, clone, ws, branch)

	// An untracked file alone changes nothing a push carries.
	if err := os.WriteFile(filepath.Join(ws, "untracked.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.script(script, clone, ws, branch)

	// An uncommitted change to a tracked file: a file another session planted
	// and removed after the owner's session committed it leaves exactly this.
	if err := os.WriteFile(filepath.Join(ws, "README"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := w.scriptErr(script, clone, ws, branch); err == nil {
		t.Error("a worktree with uncommitted changes to tracked files passed")
	}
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
	if _, err := w.scriptErr(script, clone, ws, branch); err == nil {
		t.Error("a worktree whose status git cannot read passed")
	}
	if err := os.WriteFile(index, good, 0o644); err != nil {
		t.Fatal(err)
	}
	w.script(script, clone, ws, branch)

	// A worktree on another branch says nothing about the session's own.
	w.git(ws, "checkout", "-q", "-b", "another")
	if _, err := w.scriptErr(script, clone, ws, branch); err == nil {
		t.Error("a worktree on another branch passed")
	}
}
