package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#22728: in LOCAL mode the agent got no git identity. Container
// mode writes user.name/user.email into the container's own global git config
// (bin/contributor-agent.sh); the local-mode path set nothing, so on a host
// without a global identity every task's first commit failed with "Author
// identity unknown" and the agent then picked an author and DCO sign-off of its
// own, written into the clone's shared .git/config.
//
// The fix derives the identity from the authenticated GitHub account
// (bin/lib/git-identity.sh) and hands it to the agent as GIT_AUTHOR_* and
// GIT_COMMITTER_* on the launch line, leaving any identity the host already
// configures untouched.

// gitIdentityEnv returns a clean environment for running git and the helper:
// no inherited GIT_* identity, no system config, and a global config file the
// test controls.
func gitIdentityEnv(t *testing.T, globalConfig string, extra ...string) []string {
	t.Helper()
	var env []string
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "GIT_") || strings.HasPrefix(entry, "HOME=") ||
			strings.HasPrefix(entry, "XDG_CONFIG_HOME=") || strings.HasPrefix(entry, "EMAIL=") {
			continue
		}
		env = append(env, entry)
	}
	home := t.TempDir()
	env = append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+globalConfig)
	return append(env, extra...)
}

// runLocalGitIdentityVars runs local_git_identity_vars from the real helper and
// returns its VAR=value lines.
func runLocalGitIdentityVars(t *testing.T, env []string, dir, id, login string) []string {
	t.Helper()
	helper, err := filepath.Abs(filepath.Join("..", "..", "..", "bin", "lib", "git-identity.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `source "$1"; local_git_identity_vars "$2" "$3" "$4"`, "bash", helper, dir, id, login)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("local_git_identity_vars: %v", err)
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

func writeGitConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestLocalGitIdentityLetsFirstCommitSucceed is the regression: with no host
// identity, the variables the helper produces must be enough for a signed-off
// commit to succeed, authored as the account's noreply address.
func TestLocalGitIdentityLetsFirstCommitSucceed(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	global := writeGitConfig(t, "")
	workspace := t.TempDir()
	env := gitIdentityEnv(t, global)

	vars := runLocalGitIdentityVars(t, env, workspace, "12345", "octo-cat")
	want := []string{
		"GIT_AUTHOR_NAME=octo-cat",
		"GIT_COMMITTER_NAME=octo-cat",
		"GIT_AUTHOR_EMAIL=12345+octo-cat@users.noreply.github.com",
		"GIT_COMMITTER_EMAIL=12345+octo-cat@users.noreply.github.com",
	}
	if strings.Join(vars, "\n") != strings.Join(want, "\n") {
		t.Fatalf("identity vars = %q, want %q", vars, want)
	}

	repo := filepath.Join(workspace, "repo")
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(append([]string{}, env...), vars...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init", "-q")
	run("-c", "user.useConfigOnly=true", "commit", "-q", "-s", "--allow-empty", "-m", "first")
	got := run("log", "-1", "--format=%an <%ae>|%cn <%ce>|%b")
	ident := "octo-cat <12345+octo-cat@users.noreply.github.com>"
	if !strings.HasPrefix(got, ident+"|"+ident+"|") || !strings.Contains(got, "Signed-off-by: "+ident) {
		t.Fatalf("commit identity = %q, want author, committer and sign-off %q", got, ident)
	}
	if cfg, err := os.ReadFile(filepath.Join(repo, ".git", "config")); err == nil && strings.Contains(string(cfg), "[user]") {
		t.Fatalf("the identity must come from the environment, not the clone's shared .git/config:\n%s", cfg)
	}
}

// TestLocalGitIdentityKeepsHostIdentity: an identity the host already configured
// always wins, field by field, whether it comes from git config or from an
// existing GIT_* variable.
func TestLocalGitIdentityKeepsHostIdentity(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	workspace := t.TempDir()

	full := writeGitConfig(t, "[user]\n\tname = Host Person\n\temail = host@example.com\n")
	if vars := runLocalGitIdentityVars(t, gitIdentityEnv(t, full), workspace, "12345", "octo-cat"); len(vars) != 0 {
		t.Errorf("host git config has a full identity, yet the helper overrode it: %q", vars)
	}

	nameOnly := writeGitConfig(t, "[user]\n\tname = Host Person\n")
	vars := runLocalGitIdentityVars(t, gitIdentityEnv(t, nameOnly), workspace, "12345", "octo-cat")
	if strings.Join(vars, "\n") != "GIT_AUTHOR_EMAIL=12345+octo-cat@users.noreply.github.com\nGIT_COMMITTER_EMAIL=12345+octo-cat@users.noreply.github.com" {
		t.Errorf("host configures only user.name: only the emails should be filled, got %q", vars)
	}

	empty := writeGitConfig(t, "")
	vars = runLocalGitIdentityVars(t, gitIdentityEnv(t, empty, "GIT_AUTHOR_EMAIL=preset@example.com"), workspace, "12345", "octo-cat")
	for _, v := range vars {
		if strings.HasPrefix(v, "GIT_AUTHOR_EMAIL=") {
			t.Errorf("GIT_AUTHOR_EMAIL was already set by the host and must not be replaced: %q", vars)
		}
	}
	if len(vars) != 3 {
		t.Errorf("expected the three unset fields to be filled, got %q", vars)
	}
}

// TestLocalGitIdentityNeedsAValidLogin: when the GitHub account cannot be read
// the helper sets nothing rather than inventing a placeholder identity.
func TestLocalGitIdentityNeedsAValidLogin(t *testing.T) {
	env := gitIdentityEnv(t, writeGitConfig(t, ""))
	for _, login := range []string{"", "bad login", "-x", "a;b"} {
		if vars := runLocalGitIdentityVars(t, env, t.TempDir(), "12345", login); len(vars) != 0 {
			t.Errorf("login %q: expected no identity, got %q", login, vars)
		}
	}
}

// TestLocalModeLaunchCarriesGitIdentity pins the wiring: the Justfile's local
// branch must feed the helper's output into BUILD_CACHE_ENV (what
// AGENT_LAUNCH_CMD types into the pane) before the launch command is built, and
// must never write the host's global git config the way the container does.
func TestLocalModeLaunchCarriesGitIdentity(t *testing.T) {
	src := justfileSource(t)
	source := strings.Index(src, `source "${SCRIPT_DIR}/lib/git-identity.sh"`)
	call := strings.Index(src, `local_git_identity_vars "$HIVE_WORKSPACE_DIR"`)
	launch := strings.Index(src, "export AGENT_LAUNCH_CMD=")
	if source < 0 || call < 0 || launch < 0 {
		t.Fatal("contribute-hive local mode must source bin/lib/git-identity.sh and call local_git_identity_vars (#22728)")
	}
	if !(source < call && call < launch) {
		t.Fatal("the git identity must be resolved before AGENT_LAUNCH_CMD is assembled, or it never reaches the pane")
	}
	if !strings.Contains(src[source:launch], `BUILD_CACHE_ENV="$BUILD_CACHE_ENV ${_kv%%=*}=`) {
		t.Error("the identity variables must be appended to BUILD_CACHE_ENV so they travel on the launch line")
	}
	if strings.Contains(src[source:launch], "git config --global") {
		t.Error("local mode must not write the contributor's global git config")
	}
}
