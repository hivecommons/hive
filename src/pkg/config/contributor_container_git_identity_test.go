package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hivecommons/hive#24909: a container-mode contributor whose registration
// supplied no username committed and signed off as
// `unknown <unknown@users.noreply.github.com>`, which GitHub credits to an
// unrelated real account and the sign-off gate rejects as a foreign sign-off.
// The entrypoint must derive the identity from the authenticated account, as
// local mode does (#22728), and set none rather than the placeholder.

// runContainerGitIdentity runs configure_container_git_identity from the real
// helper against a private global git config and a stub `gh` that prints
// ghUser for `gh api user` (or fails when ghUser is empty). It returns the
// helper's exit code and the resulting global config.
func runContainerGitIdentity(t *testing.T, registered, ghUser, existingConfig string) (int, map[string]string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	helper, err := filepath.Abs(filepath.Join("..", "..", "..", "bin", "lib", "git-identity.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	stubDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(stubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\nexit 1\n"
	if ghUser != "" {
		stub = "#!/bin/sh\necho '" + ghUser + "'\n"
	}
	if err := os.WriteFile(filepath.Join(stubDir, "gh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	globalConfig := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(globalConfig, []byte(existingConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + stubDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + dir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + globalConfig,
	}

	cmd := exec.Command("bash", "-c", `source "$1"; configure_container_git_identity "$2"`, "bash", helper, registered)
	cmd.Env = env
	rc := 0
	if out, err := cmd.CombinedOutput(); err != nil {
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("configure_container_git_identity: %v\n%s", err, out)
		}
		rc = exitErr.ExitCode()
	}

	list := exec.Command("git", "config", "--global", "--list")
	list.Env = env
	out, _ := list.Output()
	cfg := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			cfg[k] = v
		}
	}
	return rc, cfg
}

const placeholderIdentityConfig = "[user]\n\tname = unknown\n\temail = unknown@users.noreply.github.com\n"

func TestContainerGitIdentityUsesAuthenticatedAccount(t *testing.T) {
	rc, cfg := runContainerGitIdentity(t, "", "123 octo", placeholderIdentityConfig)
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	if cfg["user.name"] != "octo" || cfg["user.email"] != "123+octo@users.noreply.github.com" {
		t.Fatalf("identity = %q <%q>, want octo <123+octo@users.noreply.github.com>", cfg["user.name"], cfg["user.email"])
	}
	if cfg["user.useconfigonly"] != "true" {
		t.Fatalf("user.useConfigOnly = %q, want true", cfg["user.useconfigonly"])
	}
}

func TestContainerGitIdentityNeverUsesPlaceholder(t *testing.T) {
	rc, cfg := runContainerGitIdentity(t, "unknown", "", placeholderIdentityConfig)
	if rc == 0 {
		t.Fatal("rc = 0 with no readable account and the placeholder username; want a reported failure")
	}
	if name, email := cfg["user.name"], cfg["user.email"]; name != "" || email != "" {
		t.Fatalf("identity = %q <%q>, want none (never the unknown placeholder)", name, email)
	}
	if cfg["user.useconfigonly"] != "true" {
		t.Fatalf("user.useConfigOnly = %q, want true so git refuses to invent an identity", cfg["user.useconfigonly"])
	}
}

func TestContainerGitIdentityFallsBackToRegisteredLogin(t *testing.T) {
	rc, cfg := runContainerGitIdentity(t, "alice", "", "")
	if rc != 0 {
		t.Fatalf("rc = %d, want 0", rc)
	}
	if cfg["user.name"] != "alice" || cfg["user.email"] != "alice@users.noreply.github.com" {
		t.Fatalf("identity = %q <%q>, want alice <alice@users.noreply.github.com>", cfg["user.name"], cfg["user.email"])
	}
}

func TestContributorEntrypointUsesContainerGitIdentityHelper(t *testing.T) {
	entrypoint := readRepoFile(t, "bin", "contributor-agent.sh")
	if !strings.Contains(entrypoint, `configure_container_git_identity "${CONTRIBUTOR_USERNAME:-}"`) {
		t.Fatal("bin/contributor-agent.sh must set the commit identity through configure_container_git_identity (hivecommons/hive#24909)")
	}
	if strings.Contains(entrypoint, "HIVE_CONTRIBUTOR_USERNAME:-contributor}@users.noreply.github.com") {
		t.Fatal("bin/contributor-agent.sh still derives user.email from HIVE_CONTRIBUTOR_USERNAME, which defaults to the \"unknown\" placeholder (hivecommons/hive#24909)")
	}
}
