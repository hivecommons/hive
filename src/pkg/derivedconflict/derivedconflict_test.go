package derivedconflict

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run the real runner against a local repository that stands in
// for GitHub, with a stub resolver script in the base tree that follows the
// real derived-conflict-merge.sh contract: resolve only a conflict in
// derived.txt, decline anything else, exit 2 on a clean merge.

// fixtureGit runs git for a test fixture.
func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@hive",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@hive")
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

// stubResolver is the base tree's resolver script: it merges the base and
// resolves only a conflict in derived.txt, declining any other conflict.
const stubResolver = `#!/usr/bin/env bash
set -euo pipefail
base="${1:?base}"
if git merge --no-commit --no-ff "$base" >/dev/null 2>&1; then
  git merge --abort 2>/dev/null || true
  exit 2
fi
unmerged="$(git diff --name-only --diff-filter=U)"
if [ "$unmerged" != "derived.txt" ]; then
  echo "stub resolver: declined: $unmerged is not a derived file" >&2
  git merge --abort 2>/dev/null || true
  exit 1
fi
printf 'resolved\n' > derived.txt
git add derived.txt
exit 0
`

// newConflictRemote builds a local repository whose main branch moved after
// the pr branch was cut, so merging main into pr conflicts in derived.txt.
// withOther, when true, makes the pr also conflict in other.txt, which the
// stub resolver declines.
func newConflictRemote(t *testing.T, withOther bool) (path, headSHA string) {
	t.Helper()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote")
	fixtureGit(t, "", "init", "-b", "main", remote)
	write := func(name, body string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(remote, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(remote, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("derived.txt", "base\n")
	write("other.txt", "base\n")
	script := filepath.Join(remote, ".github", "scripts", "derived-conflict-merge.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte(stubResolver), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, remote, "add", "-A")
	fixtureGit(t, remote, "commit", "-qm", "base moves")
	fixtureGit(t, remote, "checkout", "-q", "-b", "pr")
	if withOther {
		write("other.txt", "pr\n")
	}
	write("derived.txt", "pr\n")
	fixtureGit(t, remote, "commit", "-qam", "pr change")
	headSHA = strings.TrimSpace(fixtureGit(t, remote, "rev-parse", "HEAD"))
	fixtureGit(t, remote, "checkout", "-q", "main")
	write("derived.txt", "base-new\n")
	if withOther {
		write("other.txt", "base-new\n")
	}
	fixtureGit(t, remote, "commit", "-qam", "base moves again")
	return remote, headSHA
}

func runnerFor(t *testing.T) *Runner {
	t.Helper()
	return &Runner{MirrorRoot: filepath.Join(t.TempDir(), "mirror")}
}

// A conflict whose only conflicted file the resolver handles is merged,
// committed and pushed: the remote's branch moves to the new head, a
// two-parent merge whose tree carries the resolution.
func TestAttemptResolvesAndPushes(t *testing.T) {
	remote, head := newConflictRemote(t, false)
	out := runnerFor(t).Attempt(context.Background(), Request{
		Repo: "acme/widget", Number: 7, HeadRef: "pr", HeadSHA: head, BaseRef: "main",
		Remote:    remote,
		Committer: Signature{Name: "derived-conflict", Email: "dc@hive"},
	})
	if out.Status != StatusResolved {
		t.Fatalf("status = %q (%s), want resolved", out.Status, out.Reason)
	}
	if out.BaseTip == "" || out.TreeSHA == "" || out.NewHead == "" {
		t.Fatalf("outcome = %+v, want base tip, tree and new head", out)
	}
	pushed := strings.TrimSpace(fixtureGit(t, remote, "rev-parse", "refs/heads/pr"))
	if pushed != out.NewHead {
		t.Fatalf("remote pr = %s, want the pushed head %s", pushed, out.NewHead)
	}
	parents := strings.Fields(fixtureGit(t, remote, "log", "-1", "--format=%P", "refs/heads/pr"))
	if len(parents) != 2 || parents[0] != head {
		t.Fatalf("merge parents = %v, want [%s <base tip>]", parents, head)
	}
	body := fixtureGit(t, remote, "show", "refs/heads/pr:derived.txt")
	if strings.TrimSpace(body) != "resolved" {
		t.Fatalf("derived.txt = %q, want the resolver's resolution", body)
	}
	signoff := fixtureGit(t, remote, "log", "-1", "--format=%B", "refs/heads/pr")
	if !strings.Contains(signoff, "Signed-off-by: derived-conflict <dc@hive>") {
		t.Fatalf("merge message has no self sign-off:\n%s", signoff)
	}
}

// A conflict in a file the resolver does not handle is declined and nothing
// is pushed: the remote's branch still points at the classified head.
func TestAttemptDeclinesAndPushesNothing(t *testing.T) {
	remote, head := newConflictRemote(t, true)
	out := runnerFor(t).Attempt(context.Background(), Request{
		Repo: "acme/widget", Number: 7, HeadRef: "pr", HeadSHA: head, BaseRef: "main",
		Remote:    remote,
		Committer: Signature{Name: "derived-conflict", Email: "dc@hive"},
	})
	if out.Status != StatusDeclined {
		t.Fatalf("status = %q (%s), want declined", out.Status, out.Reason)
	}
	if !strings.Contains(out.Reason, "other.txt") {
		t.Fatalf("reason = %q, want it to name the non-derived conflict", out.Reason)
	}
	pushed := strings.TrimSpace(fixtureGit(t, remote, "rev-parse", "refs/heads/pr"))
	if pushed != head {
		t.Fatalf("remote pr = %s, want it untouched at %s", pushed, head)
	}
}

// A head that moved since the classification declines instead of merging a
// stale head.
func TestAttemptDeclinesAMovedHead(t *testing.T) {
	remote, _ := newConflictRemote(t, false)
	out := runnerFor(t).Attempt(context.Background(), Request{
		Repo: "acme/widget", Number: 7, HeadRef: "pr", HeadSHA: "0000000000000000000000000000000000000000", BaseRef: "main",
		Remote:    remote,
		Committer: Signature{Name: "dc", Email: "dc@hive"},
	})
	if out.Status != StatusDeclined || !strings.Contains(out.Reason, "moved") {
		t.Fatalf("outcome = %s (%s), want a moved-head decline", out.Status, out.Reason)
	}
}

// A base branch without the resolver script declines before any merge: a
// repository that never landed the resolver step costs one script check.
func TestAttemptDeclinesWithoutResolver(t *testing.T) {
	remote, head := newConflictRemote(t, false)
	// Remove the resolver from the base branch's tip, as a repository that
	// never landed (or has since dropped) the resolver step.
	fixtureGit(t, remote, "rm", "-q", ".github/scripts/derived-conflict-merge.sh")
	fixtureGit(t, remote, "commit", "-qm", "drop the resolver")
	out := runnerFor(t).Attempt(context.Background(), Request{
		Repo: "acme/widget", Number: 7, HeadRef: "pr", HeadSHA: head, BaseRef: "main",
		Remote:    remote,
		Committer: Signature{Name: "dc", Email: "dc@hive"},
	})
	if out.Status != StatusDeclined || !strings.Contains(out.Reason, "no derived-conflict resolver") {
		t.Fatalf("outcome = %s (%s), want a missing-resolver decline", out.Status, out.Reason)
	}
}

// plainEnv strips every token- and key-shaped variable and carries no
// credential header, so the resolver step cannot leak one.
func TestPlainEnvStripsTokens(t *testing.T) {
	t.Setenv("GH_TOKEN", "secret-one")
	t.Setenv("SOME_TOKEN", "secret-two")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "secret-three")
	t.Setenv("SOME_API_KEY", "leak-four")
	t.Setenv("AWS_ACCESS_KEY_ID", "leak-five")
	t.Setenv("PATH", "/usr/bin")
	env := plainEnv("/tmp/dir", "https://github.com/acme/widget.git")
	for _, kv := range env {
		up := strings.ToUpper(kv)
		if strings.Contains(up, "SECRET") || strings.Contains(up, "X-ACCESS-TOKEN") || strings.Contains(up, "AUTHORIZATION") {
			t.Fatalf("plainEnv leaks a credential: %q", kv)
		}
		if strings.HasPrefix(kv, "GH_TOKEN=") || strings.HasPrefix(kv, "SOME_TOKEN=") || strings.HasPrefix(kv, "GITHUB_") ||
			strings.HasPrefix(kv, "SOME_API_KEY=") || strings.HasPrefix(kv, "AWS_ACCESS_KEY_ID=") {
			t.Fatalf("plainEnv keeps a token- or key-shaped variable: %q", kv)
		}
	}
	found := false
	for _, kv := range env {
		if kv == "PATH=/usr/bin" {
			found = true
		}
	}
	if !found {
		t.Fatalf("plainEnv dropped PATH")
	}
}

// The resolver step's environment is exactly plainEnv at runtime, not only
// as a list: runCommand must not prepend the unfiltered process environment
// (for a duplicated name the first, unfiltered occurrence is the one the
// child reads), or every variable plainEnv strips would be handed back to
// the script and the generator it spawns. TestPlainEnvStripsTokens cannot
// catch that; it tests the list in isolation.
func TestRunCommandRunsThePlainEnvItIsGiven(t *testing.T) {
	t.Setenv("GH_TOKEN", "secret-one")
	t.Setenv("SOME_API_KEY", "leak-two")
	dir := t.TempDir()
	out, code, err := runCommand(context.Background(), dir, plainEnv(dir, "https://github.com/acme/widget.git"), "env")
	if err != nil || code != 0 {
		t.Fatalf("env: %v (exit %d)", err, code)
	}
	if strings.Contains(out, "secret-one") || strings.Contains(out, "leak-two") {
		t.Fatalf("the resolver step's environment leaks a credential plainEnv strips:\n%s", out)
	}
	if !strings.Contains(out, "PATH=") {
		t.Fatalf("the resolver step's environment dropped PATH:\n%s", out)
	}
}

// The fetch and the push carry the credential by contract and still need a
// working environment: credEnv is the process environment plus the hardened
// pairs, and plus the caller's pairs when a credential is supplied.
func TestCredEnvBuildsOnTheProcessEnvironment(t *testing.T) {
	t.Setenv("CREDENV_PROBE", "present")
	env := credEnv(Request{Remote: "https://github.com/acme/widget.git"}, "/tmp/dir")
	if !envPair(env, "CREDENV_PROBE=present") || !envPair(env, "GIT_TERMINAL_PROMPT=0") || !envPair(env, "GIT_CONFIG_NOSYSTEM=1") {
		t.Fatalf("credEnv without a credential = %v, want the process environment plus the hardened pairs", env)
	}
	called := false
	env = credEnv(Request{Remote: "https://github.com/acme/widget.git", CredEnv: func(dir string) []string {
		called = true
		return []string{"GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=probe"}
	}}, "/tmp/dir")
	if !called || !envPair(env, "CREDENV_PROBE=present") || !envPair(env, "GIT_CONFIG_VALUE_0=probe") {
		t.Fatalf("credEnv with a credential = %v, want the process environment plus the caller's pairs", env)
	}
}

// envPair reports whether kv is one entry of env.
func envPair(env []string, kv string) bool {
	for _, e := range env {
		if e == kv {
			return true
		}
	}
	return false
}

// An attempt leaves no stale worktree entries in the persistent mirror: the
// prune runs after the scratch tree is deleted, not before it, on every path
// (here a decline and a resolution off the one mirror). The mirror survives
// the attempt, so entries left behind would accumulate across attempts.
func TestAttemptPrunesTheMirrorWorktrees(t *testing.T) {
	r := runnerFor(t)
	remote, head := newConflictRemote(t, true)
	if out := r.Attempt(context.Background(), Request{
		Repo: "acme/widget", Number: 7, HeadRef: "pr", HeadSHA: head, BaseRef: "main",
		Remote:    remote,
		Committer: Signature{Name: "dc", Email: "dc@hive"},
	}); out.Status != StatusDeclined {
		t.Fatalf("status = %q (%s), want declined", out.Status, out.Reason)
	}
	remote, head = newConflictRemote(t, false)
	if out := r.Attempt(context.Background(), Request{
		Repo: "acme/widget", Number: 8, HeadRef: "pr", HeadSHA: head, BaseRef: "main",
		Remote:    remote,
		Committer: Signature{Name: "dc", Email: "dc@hive"},
	}); out.Status != StatusResolved {
		t.Fatalf("status = %q (%s), want resolved", out.Status, out.Reason)
	}
	entries, err := os.ReadDir(filepath.Join(r.MirrorRoot, "acme", "widget.git", "worktrees"))
	if err != nil {
		if os.IsNotExist(err) {
			return // the prune removed the directory itself: nothing stale
		}
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Fatalf("mirror worktrees = %v, want none left after the attempts", names)
	}
}
