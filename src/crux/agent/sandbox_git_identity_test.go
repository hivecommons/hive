package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// The sandbox's commit identity is pinned to the lane (#21145): without the
// GIT_AUTHOR_*/GIT_COMMITTER_* env the sandbox image has no identity of its
// own, the model improvises one, and the signed-commit reconciler then
// classifies the hive's own commits as a person's work and refuses to
// re-author them.

// envCaptureLauncher records the LaunchSpec the executor built.
type envCaptureLauncher struct {
	spec sandbox.LaunchSpec
}

func (l *envCaptureLauncher) Run(_ context.Context, spec sandbox.LaunchSpec) (sandbox.Result, error) {
	l.spec = spec
	if err := os.WriteFile(filepath.Join(spec.Workspace, "agent-report.json"),
		[]byte(`{"lane":"quality","kind":"summary","findings":[],"prs_opened":[],"beads_filed":[],"summary":"ok"}`), 0o660); err != nil {
		return sandbox.Result{}, err
	}
	return sandbox.Result{Stdout: "done\n"}, nil
}

func TestSandboxKickPinsGitIdentityToAppBot(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "bots.example.org")
	launcher := &envCaptureLauncher{}
	exec := &SandboxExecutor{
		Runner:   &baseRefRunner{symbolicRef: "main"},
		Launcher: launcher,
		Minter:   sandboxFakeMinter{},
		Logger:   discardLogger(),
		Now:      func() time.Time { return time.Unix(1, 0) },
	}
	spec := SandboxKickSpec{
		Agent: "quality", AgentConfig: configSnapshot{Backend: "claude"}, Message: "fix",
		Org: "kubestellar", Repo: "hive", BaseRef: "main",
		WorkspaceDir: t.TempDir(), Image: "agent-image",
	}
	spec.appBotUserID = func() int64 { return 280983584 }
	spec.appBotLogin = "hivecommons-hive"
	if _, err := exec.Run(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	env := launcher.spec.Env
	want := map[string]string{
		"GIT_AUTHOR_NAME":     "quality",
		"GIT_AUTHOR_EMAIL":    "280983584+hivecommons-hive@users.noreply.github.com",
		"GIT_COMMITTER_NAME":  "quality",
		"GIT_COMMITTER_EMAIL": "280983584+hivecommons-hive@users.noreply.github.com",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
}

// Without the App identity (app_signed_commits off, or a non-App hive) the
// lane identity from HIVE_GIT_BOT_EMAIL_DOMAIN is pinned instead, matching
// the in-pane launch (#9478).
func TestSandboxKickPinsGitIdentityToLaneDomain(t *testing.T) {
	t.Setenv("HIVE_GIT_BOT_EMAIL_DOMAIN", "bots.example.org")
	launcher := &envCaptureLauncher{}
	exec := &SandboxExecutor{
		Runner:   &baseRefRunner{symbolicRef: "main"},
		Launcher: launcher,
		Minter:   sandboxFakeMinter{},
		Logger:   discardLogger(),
		Now:      func() time.Time { return time.Unix(1, 0) },
	}
	spec := SandboxKickSpec{
		Agent: "quality", AgentConfig: configSnapshot{Backend: "claude"}, Message: "fix",
		Org: "kubestellar", Repo: "hive", BaseRef: "main",
		WorkspaceDir: t.TempDir(), Image: "agent-image",
	}
	if _, err := exec.Run(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	env := launcher.spec.Env
	if env["GIT_AUTHOR_EMAIL"] != "quality@bots.example.org" {
		t.Errorf("GIT_AUTHOR_EMAIL = %q, want quality@bots.example.org", env["GIT_AUTHOR_EMAIL"])
	}
	if env["GIT_COMMITTER_NAME"] != "quality" {
		t.Errorf("GIT_COMMITTER_NAME = %q, want quality", env["GIT_COMMITTER_NAME"])
	}
}
