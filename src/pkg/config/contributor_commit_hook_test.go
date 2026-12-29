package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#26730: a fix worker's commit landed with a coding tool as
// co-author, second signer and author. These tests run the commit step in a
// scratch repository set up the way bin/contributor-agent.sh sets up the
// container.

const (
	hookOwnSignoff = "Signed-off-by: octo <123+octo@users.noreply.github.com>"
	hookToolIdent  = "Claude Code <noreply@anthropic.com>"
)

type hookRepo struct {
	dir string
	env []string
}

func (r hookRepo) run(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = r.dir, r.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r hookRepo) mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := r.run(args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func newHookRepo(t *testing.T) hookRepo {
	t.Helper()
	for _, bin := range []string{"git", "bash"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	lib, err := filepath.Abs(filepath.Join("..", "..", "..", "bin", "lib"))
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	r := hookRepo{dir: filepath.Join(home, "repo"), env: []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + filepath.Join(home, "gitconfig"),
	}}
	if err := os.Mkdir(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.mustRun(t, "config", "--global", "user.name", "octo")
	r.mustRun(t, "config", "--global", "user.email", "123+octo@users.noreply.github.com")
	setup := exec.Command("bash", "-c", `source "$1/git-identity.sh"; configure_container_commit_hook "$1/contributor-commit-msg.sh"`, "bash", lib)
	setup.Env = r.env
	if out, err := setup.CombinedOutput(); err != nil {
		t.Fatalf("configure_container_commit_hook: %v\n%s", err, out)
	}
	r.mustRun(t, "init", "-q", "-b", "work")
	return r
}

func TestContributorCommitHasOneSignoffAndNoToolCoauthor(t *testing.T) {
	human := "Co-authored-by: dana <4+dana@users.noreply.github.com>"
	r := newHookRepo(t)
	r.mustRun(t, "commit", "-q", "--allow-empty", "-s", "-m", "fix: a\n\nWhy.\n\n"+human+
		"\nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\nAssisted-by: Codex\nSigned-off-by: "+hookToolIdent+
		"\nSigned-off-by: dana <4+dana@users.noreply.github.com>")
	want := "fix: a\n\nWhy.\n\n" + human + "\n" + hookOwnSignoff
	if got := strings.TrimSpace(r.mustRun(t, "log", "-1", "--format=%B")); got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

// An operator who turned the rule off keeps the tool's credit, never its
// sign-off (hivecommons/hive#28004).
func TestContributorCommitKeepsToolCoauthorWhenOff(t *testing.T) {
	r := newHookRepo(t)
	r.env = append(r.env, "HIVE_AGENT_STRIP_AI_COAUTHORS=off")
	tool := "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
	r.mustRun(t, "commit", "-q", "--allow-empty", "-s", "-m", "fix: a\n\n"+tool)
	want := "fix: a\n\n" + tool + "\n" + hookOwnSignoff
	if got := strings.TrimSpace(r.mustRun(t, "log", "-1", "--format=%B")); got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
}

// The commit seen on the base branch was a merge made as the tool itself.
func TestContributorMergeAsToolIsRefused(t *testing.T) {
	r := newHookRepo(t)
	r.mustRun(t, "commit", "-q", "--allow-empty", "-s", "-m", "base")
	r.mustRun(t, "checkout", "-q", "-b", "side")
	r.mustRun(t, "commit", "-q", "--allow-empty", "-s", "-m", "side")
	r.mustRun(t, "checkout", "-q", "work")
	before := r.mustRun(t, "rev-parse", "HEAD")
	out, err := r.run("-c", "user.name=Claude Code", "-c", "user.email=noreply@anthropic.com",
		"merge", "--no-ff", "--signoff", "-m", "Merge side", "side")
	if err == nil || !strings.Contains(out, "commit refused: the committer is "+hookToolIdent) {
		t.Fatalf("merge as the tool: err = %v, output %q; want a refusal", err, out)
	}
	if after := r.mustRun(t, "rev-parse", "HEAD"); after != before {
		t.Fatalf("HEAD moved from %s to %s", before, after)
	}
}

func TestContributorCommitWithOnlyAForeignSignoffIsRefused(t *testing.T) {
	r := newHookRepo(t)
	out, err := r.run("commit", "--allow-empty", "-m", "fix: a\n\nSigned-off-by: "+hookToolIdent)
	if err == nil || !strings.Contains(out, "git commit -s") {
		t.Fatalf("err = %v, output %q; want a refusal naming git commit -s", err, out)
	}
}

func TestContributorHookKeepsAnotherAuthorsMessage(t *testing.T) {
	r := newHookRepo(t)
	msg := "fix: theirs\n\nSigned-off-by: dana <dana@example.com>"
	r.mustRun(t, "commit", "-q", "--allow-empty", "--author", "dana <dana@example.com>", "-m", msg)
	if got := strings.TrimSpace(r.mustRun(t, "log", "-1", "--format=%B")); got != msg {
		t.Fatalf("message = %q, want %q", got, msg)
	}
}

func TestContributorEntrypointInstallsCommitHook(t *testing.T) {
	if !strings.Contains(readRepoFile(t, "bin", "contributor-agent.sh"), `configure_container_commit_hook "${SCRIPT_DIR}/lib/contributor-commit-msg.sh"`) {
		t.Fatal("bin/contributor-agent.sh must install the commit-msg hook (hivecommons/hive#26730)")
	}
}
