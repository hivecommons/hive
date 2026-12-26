package dashboard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// #4918 remaining-backend confinement. #5011 closed the gap for claude and
// litellm only, via Claude Code's native sandbox. This file pins the rest of
// the backend matrix:
//
//   - copilot: has its own OS-enforced sandbox (--sandbox, MXC: Seatbelt on
//     macOS, bubblewrap on Linux). Wired the same way the claude sandbox is —
//     gated on the installed CLI actually supporting the flag, with an
//     explicit dangerous-bypass escape hatch.
//   - opencode: has NO OS sandbox, but does have a real command-deny
//     mechanism (permission.bash pattern config) that survives --auto. Wired
//     as a floor, matching the claude host-state deny-list precedent — and
//     the local-mode banner must never call this "confined", only
//     "denylisted", because it is not a filesystem boundary.
//   - muse: has its own OS-enforced sandbox (bubblewrap/seccomp on Linux,
//     seatbelt on macOS), ON by default. Local mode narrows it — workspace
//     root, network posture, no foreign personal context — and turns off the
//     approval prompt with --approval-mode never, NOT --yolo (which muse
//     documents as disabling approval and sandboxing together).
//   - bob: no sandbox, but deny-listed since #24445 (settings plus a PreToolUse
//     guard hook), pending live validation.
//   - goose, agy, pi, aider, kilo: verified against each CLI's own current
//     docs to have no sandbox, no filesystem allowlist, and no deny
//     mechanism at all. Local mode for these MUST refuse to launch without
//     an explicit per-backend HIVE_<BACKEND>_DANGEROUSLY_RUN_UNCONFINED=1 —
//     an honest refusal, not a silent unconfined launch.
//
// backendsConfSource/runBackendsConf below shell out to bash the same way
// contribute_local_mode_warning_test.go's claudeLocalSandboxArgs does.

func backendsConfSource(t *testing.T) string {
	t.Helper()
	return fileSource(t, "config/backends.conf")
}

// runBackendsConfFunc sources backends.conf, calls fn with args, and returns
// (stdout, exit code). A non-zero exit is a real failure mode here (the
// unconfined-backend refusal), not a test-harness error, so callers assert
// on it rather than treating it as fatal.
func runBackendsConfFunc(t *testing.T, fn string, args []string, extraEnv ...string) (string, int) {
	t.Helper()
	script := "source ../../../config/backends.conf\n" + fn
	for _, a := range args {
		script += " " + a
	}
	script += "\n"
	cmd := exec.Command("bash", "-c", script)
	for _, entry := range os.Environ() {
		skip := false
		for _, prefix := range []string{
			"HIVE_WORKSPACE_DIR=", "HIVE_COPILOT_DANGEROUSLY_",
			"HIVE_OPENCODE_DANGEROUSLY_", "HIVE_GOOSE_DANGEROUSLY_",
			"HIVE_AGY_DANGEROUSLY_", "HIVE_BOB_DANGEROUSLY_",
			"HIVE_PI_DANGEROUSLY_", "HIVE_AIDER_DANGEROUSLY_",
			"HIVE_KILO_DANGEROUSLY_", "HIVE_MUSE_DANGEROUSLY_",
		} {
			if strings.HasPrefix(entry, prefix) {
				skip = true
				break
			}
		}
		if !skip {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			t.Fatalf("running %s: %v\n%s", fn, err, out)
		}
	}
	return string(out), exitCode
}

type localConfinementPosture string

const (
	postureSandboxed    localConfinementPosture = "sandboxed"
	postureDenylisted   localConfinementPosture = "denylisted"
	postureRefusalGated localConfinementPosture = "refusal-gated"
)

// localBackendPostures is deliberately a closed declaration, not a fallback.
// TestEveryKnownBackendDeclaresLocalConfinementPosture compares it with the
// production KNOWN_BACKENDS list in both directions. Adding a backend without
// deciding whether local mode sandboxes it, deny-lists host-state commands, or
// refuses to launch therefore fails the suite instead of silently selecting an
// unconfined default (#5076). The category-specific tests below execute the
// production sandbox, deny-list, and refusal helpers; this table is the join
// that makes those tests exhaustive over the production backend registry.
var localBackendPostures = map[string]localConfinementPosture{
	"cline":     postureRefusalGated,
	"claude":    postureSandboxed,
	"copilot":   postureSandboxed,
	"goose":     postureRefusalGated,
	"codex":     postureSandboxed,
	"agy":       postureRefusalGated,
	"bob":       postureDenylisted,
	"pi":        postureRefusalGated,
	"aider":     postureRefusalGated,
	"litellm":   postureSandboxed,
	"opencode":  postureDenylisted,
	"kilo":      postureRefusalGated,
	"muse":      postureSandboxed,
	"omp":       postureRefusalGated,
	"openhands": postureRefusalGated,
	"omnigent":  postureRefusalGated,
	"qwen":      postureRefusalGated,
	"crush":     postureRefusalGated,
	"droid":     postureRefusalGated,
	"codewhale": postureRefusalGated,
	"kiro":      postureRefusalGated,
	"grok":      postureRefusalGated,
	"hermes":    postureRefusalGated,
	// The fake-hub fixture's test double (#24541): no real tool behind it.
	"fakeclaude": postureRefusalGated,
	"openclaw":   postureRefusalGated,
}

func shellKnownLocalBackends(t *testing.T) []string {
	t.Helper()
	out, code := runBackendsConfFunc(t, `printf '%s' "$KNOWN_BACKENDS"`, nil)
	if code != 0 {
		t.Fatalf("reading KNOWN_BACKENDS from config/backends.conf exited %d: %q", code, out)
	}
	backends := strings.Fields(out)
	if len(backends) == 0 {
		t.Fatal("KNOWN_BACKENDS is empty; confinement-posture coverage would assert nothing")
	}
	return backends
}

func localBackendPostureProblems(knownBackends []string, declared map[string]localConfinementPosture) []string {
	known := make(map[string]bool)
	var problems []string
	for _, backend := range knownBackends {
		known[backend] = true
		posture, ok := declared[backend]
		if !ok {
			problems = append(problems, backend+" is in KNOWN_BACKENDS but has no declared local confinement posture")
			continue
		}
		switch posture {
		case postureSandboxed, postureDenylisted, postureRefusalGated:
		default:
			problems = append(problems, backend+" has unknown local confinement posture "+string(posture))
		}
	}
	for backend := range declared {
		if !known[backend] {
			problems = append(problems, backend+" has a stale local confinement posture but is not in KNOWN_BACKENDS")
		}
	}
	sort.Strings(problems)
	return problems
}

func TestEveryKnownBackendDeclaresLocalConfinementPosture(t *testing.T) {
	if problems := localBackendPostureProblems(shellKnownLocalBackends(t), localBackendPostures); len(problems) > 0 {
		t.Fatalf("local backend confinement posture coverage is incomplete:\n  %s", strings.Join(problems, "\n  "))
	}
}

// TestPostureCoverageFailsForANewUnclassifiedBackend proves the guard is not a
// green assertion over today's list. It models the exact #5076 regression: a
// new backend is registered but no sandbox, deny-list, or refusal posture is
// declared for local mode.
func TestPostureCoverageFailsForANewUnclassifiedBackend(t *testing.T) {
	known := append(shellKnownLocalBackends(t), "future-backend")
	problems := localBackendPostureProblems(known, localBackendPostures)
	if got := strings.Join(problems, "\n"); !strings.Contains(got, "future-backend is in KNOWN_BACKENDS") {
		t.Fatalf("unclassified future backend did not fail posture coverage: %q", problems)
	}
}

func refusalGatedLocalBackends(t *testing.T) []struct{ backend, envVar string } {
	t.Helper()
	var backends []struct{ backend, envVar string }
	for _, backend := range shellKnownLocalBackends(t) {
		if localBackendPostures[backend] != postureRefusalGated {
			continue
		}
		out, code := runBackendsConfFunc(t, "unconfined_local_backend_env_var", []string{backend})
		if code != 0 {
			t.Fatalf("resolve refusal gate for %s: exited %d: %q", backend, code, out)
		}
		envVar := strings.TrimSpace(out)
		want := "HIVE_" + strings.ToUpper(backend) + "_DANGEROUSLY_RUN_UNCONFINED"
		if envVar != want {
			t.Fatalf("%s is declared refusal-gated but maps to %q, want its own %q gate", backend, envVar, want)
		}
		backends = append(backends, struct{ backend, envVar string }{backend, envVar})
	}
	return backends
}

// ── Backends with no confinement mechanism at all ──────────────────────

func TestUnconfinedBackendsRefuseToLaunchByDefault(t *testing.T) {
	for _, tc := range refusalGatedLocalBackends(t) {
		t.Run(tc.backend, func(t *testing.T) {
			out, code := runBackendsConfFunc(t, "unconfined_local_perm_flag_shell", []string{tc.backend})
			if code == 0 {
				t.Fatalf("%s local launch did not refuse without %s; output: %q", tc.backend, tc.envVar, out)
			}
			if !strings.Contains(out, "Refusing to launch") {
				t.Errorf("%s refusal message does not say it refused to launch: %q", tc.backend, out)
			}
			if !strings.Contains(out, tc.envVar) {
				t.Errorf("%s refusal message does not name its own escape hatch %s: %q", tc.backend, tc.envVar, out)
			}
			if !strings.Contains(out, "no sandbox") {
				t.Errorf("%s refusal message does not say honestly that there is no sandbox: %q", tc.backend, out)
			}
		})
	}
}

func TestUnconfinedBackendsLaunchWithExplicitOptIn(t *testing.T) {
	for _, tc := range refusalGatedLocalBackends(t) {
		t.Run(tc.backend, func(t *testing.T) {
			_, code := runBackendsConfFunc(t, "unconfined_local_perm_flag_shell", []string{tc.backend}, tc.envVar+"=1")
			if code != 0 {
				t.Fatalf("%s local launch still refused with %s=1 set", tc.backend, tc.envVar)
			}
		})
	}
}

// TestEveryUnconfinedBackendHasItsOwnEscapeHatch guards against a copy-paste
// slip where two backends share one env var name — that would let opting
// into one silently opt into another with no confinement either.
func TestEveryUnconfinedBackendHasItsOwnEscapeHatch(t *testing.T) {
	seen := map[string]string{}
	for _, tc := range refusalGatedLocalBackends(t) {
		if prior, ok := seen[tc.envVar]; ok {
			t.Fatalf("escape hatch %s is claimed by both %s and %s", tc.envVar, prior, tc.backend)
		}
		seen[tc.envVar] = tc.backend
	}
}

// ── copilot: real OS-enforced sandbox, gated on CLI support ────────────

func TestCopilotLocalSandboxWiredWhenCLISupportsIt(t *testing.T) {
	fakeBin := t.TempDir()
	writeFakeCopilot(t, fakeBin, "--sandbox is a real flag\n--add-dir <path>\n")

	workspace := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	out, code := runBackendsConfFunc(t, "copilot_local_perm_flag_shell", nil,
		"PATH="+fakeBin+":"+os.Getenv("PATH"), "HIVE_WORKSPACE_DIR="+workspace)
	if code != 0 {
		t.Fatalf("copilot local sandbox wiring failed: %q", out)
	}
	if !strings.Contains(out, "--sandbox") {
		t.Fatalf("copilot local argv missing --sandbox: %q", out)
	}
	if strings.Contains(out, "WARNING") {
		t.Fatalf("unexpected fallback warning with a CLI that supports --sandbox: %q", out)
	}
}

func TestCopilotLocalSandboxFallsBackWhenCLILacksFlag(t *testing.T) {
	fakeBin := t.TempDir()
	writeFakeCopilot(t, fakeBin, "an old copilot CLI with no sandbox support\n")

	out, code := runBackendsConfFunc(t, "copilot_local_perm_flag_shell", nil,
		"PATH="+fakeBin+":"+os.Getenv("PATH"))
	if code != 0 {
		t.Fatalf("copilot fallback path should not itself fail: %q", out)
	}
	if !strings.Contains(out, "WARNING") || !strings.Contains(out, "--sandbox") {
		t.Fatalf("old-CLI fallback did not warn honestly about the missing flag: %q", out)
	}
	// The warning text itself names the missing --sandbox flag, so check the
	// EMITTED ARGV (the last line) rather than the whole output for the flag.
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	argvLine := lines[len(lines)-1]
	if strings.Contains(argvLine, "--sandbox") {
		t.Fatalf("fallback argv must not claim --sandbox when the installed CLI does not support it: %q", argvLine)
	}
	if !strings.Contains(argvLine, "--allow-all") {
		t.Fatalf("fallback argv should be the plain unconfined copilot posture: %q", argvLine)
	}
}

func TestCopilotLocalSandboxExplicitBypassSkipsTheCLIProbe(t *testing.T) {
	fakeBin := t.TempDir()
	writeFakeCopilot(t, fakeBin, "an old copilot CLI with no sandbox support\n")

	out, code := runBackendsConfFunc(t, "copilot_local_perm_flag_shell", nil,
		"PATH="+fakeBin+":"+os.Getenv("PATH"), "HIVE_COPILOT_DANGEROUSLY_BYPASS_SANDBOX=1")
	if code != 0 {
		t.Fatalf("explicit bypass should not fail: %q", out)
	}
	if strings.Contains(out, "WARNING") {
		t.Fatalf("explicit bypass should not also print the unsolicited warning: %q", out)
	}
}

func writeFakeCopilot(t *testing.T, dir, helpOutput string) {
	t.Helper()
	path := filepath.Join(dir, "copilot")
	script := "#!/usr/bin/env bash\nif [[ \"$1\" == \"--help\" ]]; then cat <<'EOF'\n" + helpOutput + "EOF\nexit 0\nfi\nexit 0\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// ── muse: its own OS-enforced sandbox, narrowed further ────────────────

func TestMuseLocalModeKeepsItsOwnSandbox(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	out, code := runBackendsConfFunc(t, "muse_local_perm_flag_shell", nil,
		"HIVE_WORKSPACE_DIR="+workspace)
	if code != 0 {
		t.Fatalf("muse local sandbox wiring failed: %q", out)
	}
	// --yolo is muse's "disable approval AND sandboxing" flag. Local mode must
	// never reach for it: that is the exact "sounds unattended, is actually
	// unconfined" mistake #4918 exists to prevent.
	if strings.Contains(out, "--yolo") || strings.Contains(out, "--disable-sandbox") {
		t.Fatalf("muse local argv disables its own sandbox: %q", out)
	}
	for _, want := range []string{
		"--approval-mode never",
		"--user-input-auto-resolve",
		"--sandbox-network proxy-only",
		"--no-foreign-personal-context",
		"--workspace",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("muse local argv missing %q: %q", want, out)
		}
	}
}

// TestMuseLocalModeRequiresAWorkspace pins that muse's local sandbox refuses
// rather than silently launching with no workspace root to confine writes to,
// the same contract claude_family_local_perm_flag_shell holds.
func TestMuseLocalModeRequiresAWorkspace(t *testing.T) {
	out, code := runBackendsConfFunc(t, "muse_local_perm_flag_shell", nil, "HIVE_WORKSPACE_DIR=")
	if code == 0 {
		t.Fatalf("muse local mode launched with no workspace root: %q", out)
	}
	if !strings.Contains(out, "HIVE_WORKSPACE_DIR") {
		t.Errorf("muse refusal does not name the missing variable: %q", out)
	}
}

// TestMuseWorkspaceSurvivesShellRequoting guards the whitespace trap already
// documented for Codex's --add-dir: this argv is re-parsed by the tmux
// send-keys consumer, so a workspace path containing a space must come back as
// ONE argv word, not three.
func TestMuseWorkspaceSurvivesShellRequoting(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "work space")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	out, code := runBackendsConfFunc(t, "muse_local_perm_flag_shell", nil,
		"HIVE_WORKSPACE_DIR="+workspace)
	if code != 0 {
		t.Fatalf("muse local sandbox wiring failed: %q", out)
	}
	script := filepath.Join(t.TempDir(), "unquote.sh")
	body := "out='" + strings.ReplaceAll(out, "'", `'\''`) + "'\neval \"set -- $out\"\nprintf '%s\\0' \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command("bash", script).Output()
	if err != nil {
		t.Fatalf("re-quoting muse argv: %v", err)
	}
	args := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	var got string
	for i, a := range args {
		if a == "--workspace" && i+1 < len(args) {
			got = args[i+1]
		}
	}
	if got != workspace {
		t.Fatalf("--workspace did not survive re-quoting: got %q, want %q", got, workspace)
	}
}

// TestMuseExplicitBypassDropsTheSandboxFlags proves the escape hatch is real
// and is the ONLY way to get the unnarrowed posture.
func TestMuseExplicitBypassDropsTheSandboxFlags(t *testing.T) {
	out, code := runBackendsConfFunc(t, "muse_local_perm_flag_shell", nil,
		"HIVE_MUSE_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX=1")
	if code != 0 {
		t.Fatalf("explicit muse bypass should not fail: %q", out)
	}
	if strings.Contains(out, "--workspace") || strings.Contains(out, "--no-foreign-personal-context") {
		t.Fatalf("bypass still emitted the local narrowing flags: %q", out)
	}
}

// ── opencode: command deny-list, not a sandbox ──────────────────────────

func TestOpencodeLocalModeDeniesHostStateCommands(t *testing.T) {
	out, code := runBackendsConfFunc(t, "opencode_local_perm_env_shell", nil)
	if code != 0 {
		t.Fatalf("opencode local deny-list wiring failed: %q", out)
	}
	if !strings.HasPrefix(out, "OPENCODE_PERMISSION=") {
		t.Fatalf("opencode local environment missing OPENCODE_PERMISSION: %q", out)
	}
	// The flags carry no assignment: one after the binary is an argument,
	// not an environment variable (see TestOpencodeLocalLaunchSetsPermissionInTheEnvironment).
	flags, code := runBackendsConfFunc(t, "opencode_local_perm_flag_shell", nil)
	if code != 0 || strings.TrimSpace(flags) != "--auto" {
		t.Fatalf("opencode local flags = %q (exit %d), want just --auto", flags, code)
	}

	// Unquote the shell-escaped output the same way the real consumers do
	// (tmux send-keys / heredoc re-parse): `eval "set -- $out"`. Written to a
	// script file, rather than interpolated into a -c string, so the JSON's
	// own quoting cannot collide with Go's command-string construction.
	script := filepath.Join(t.TempDir(), "unquote.sh")
	if err := os.WriteFile(script, []byte("out='"+strings.ReplaceAll(out, "'", `'\''`)+"'\neval \"set -- $out\"\nprintf '%s\\0' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	unquoteCmd := exec.Command("bash", script)
	raw, err := unquoteCmd.Output()
	if err != nil {
		t.Fatalf("unquote opencode local argv: %v", err)
	}
	words := strings.Split(string(raw), "\x00")
	words = words[:len(words)-1]
	var permJSON string
	for _, w := range words {
		if strings.HasPrefix(w, "OPENCODE_PERMISSION=") {
			permJSON = strings.TrimPrefix(w, "OPENCODE_PERMISSION=")
		}
	}
	if permJSON == "" {
		t.Fatalf("OPENCODE_PERMISSION assignment not found among unquoted words: %q", words)
	}
	// Confirm it actually denies the same host-state family the claude list
	// covers, and does not deny everything (which would just be a
	// differently-shaped unconfined refusal).
	var perm struct {
		Bash map[string]string `json:"bash"`
	}
	if err := json.Unmarshal([]byte(permJSON), &perm); err != nil {
		t.Fatalf("OPENCODE_PERMISSION is not valid JSON: %v\n%s", err, permJSON)
	}
	if perm.Bash["*"] != "allow" {
		t.Errorf(`expected catch-all "*" to be "allow" (deny-list, not allow-list), got %q`, perm.Bash["*"])
	}
	for _, pattern := range []string{"sudo *", "pkexec *", "rpm-ostree *", "bootc *"} {
		if perm.Bash[pattern] != "deny" {
			t.Errorf("expected opencode permission.bash to deny %q, got %q", pattern, perm.Bash[pattern])
		}
	}
}

func TestOpencodeHostStateOptOutDropsTheDenyList(t *testing.T) {
	out, code := runBackendsConfFunc(t, "opencode_local_perm_env_shell", nil,
		"HIVE_OPENCODE_DANGEROUSLY_ALLOW_HOST_STATE=1")
	if code != 0 {
		t.Fatalf("opencode opt-out should not fail: %q", out)
	}
	if strings.Contains(out, "OPENCODE_PERMISSION=") {
		t.Fatalf("explicit host-state opt-out should drop the deny-list entirely: %q", out)
	}
}

// TestOpencodeLocalLaunchSetsPermissionInTheEnvironment runs the launch line
// local mode builds (environment, binary, flags) against a stub opencode on
// PATH. The deny-list used to ride in the flag string, which the Justfile
// appends AFTER the binary: the shell then handed `OPENCODE_PERMISSION={...}`
// to opencode as a positional argument (its project directory), opencode
// exited, and the relay relaunched it in a loop with no denials applied.
func TestOpencodeLocalLaunchSetsPermissionInTheEnvironment(t *testing.T) {
	env, code := runBackendsConfFunc(t, "opencode_local_perm_env_shell", nil)
	if code != 0 || !strings.HasPrefix(env, "OPENCODE_PERMISSION=") {
		t.Fatalf("opencode local environment = %q (exit %d)", env, code)
	}
	flags, code := runBackendsConfFunc(t, "opencode_local_perm_flag_shell", nil)
	if code != 0 {
		t.Fatalf("opencode local flags failed: %q", flags)
	}
	dir := t.TempDir()
	stub := "#!/bin/sh\nprintf 'ENV=%s\\n' \"$OPENCODE_PERMISSION\"\nfor a in \"$@\"; do printf 'ARG=%s\\n' \"$a\"; done\n"
	if err := os.WriteFile(filepath.Join(dir, "opencode"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(env) + " opencode " + strings.TrimSpace(flags)
	cmd := exec.Command("bash", "-c", line)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("launch line failed: %v\n%s", err, raw)
	}
	got := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(got) != 2 || !strings.HasPrefix(got[0], `ENV={"bash":`) || got[1] != "ARG=--auto" {
		t.Fatalf("opencode saw %q; want OPENCODE_PERMISSION in its environment and --auto as its only argument", got)
	}
}

// TestLocalModeBannerNeverCallsOpencodeConfined pins the honesty requirement
// directly: the banner text must distinguish opencode's command-deny floor
// from an actual sandbox, using the same distinct-message contract
// TestLocalModeDistinguishesConfinedAndUnconfinedBackends already pins for
// claude/codex.
func TestLocalModeBannerNeverCallsOpencodeConfined(t *testing.T) {
	block := contributeHiveLocalBranch(t)
	for _, want := range []string{
		`_LOCAL_POSTURE="denylisted"`,
		"opencode has no OS sandbox and no filesystem write-allowlist",
		"not a boundary",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("local-mode posture branch does not contain %q", want)
		}
	}
}

// TestLocalModeBannerNamesCopilotSandbox pins that copilot gets the
// "sandboxed" banner branch, backed by its own --sandbox flag, not lumped in
// with the generic unconfined warning.
func TestLocalModeBannerNamesCopilotSandbox(t *testing.T) {
	block := contributeHiveLocalBranch(t)
	for _, want := range []string{
		"copilot)",
		"HIVE_COPILOT_DANGEROUSLY_BYPASS_SANDBOX",
		"Seatbelt on macOS",
		"bubblewrap on Linux",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("local-mode posture branch does not contain %q", want)
		}
	}
}

// TestBackendsConfDocumentsWhyUnconfinedBackendsHaveNoWiring guards the honesty
// requirement at the source: the "no confinement mechanism at all" block
// must exist and must not silently shrink: every backend with no OS-level
// sandbox has to stay named there. kilo joined the list in #5081.
func TestBackendsConfDocumentsWhyUnconfinedBackendsHaveNoWiring(t *testing.T) {
	src := backendsConfSource(t)
	for _, want := range []string{
		"goose, agy, pi, aider, kilo, omp, openhands, omnigent, qwen, crush, droid, codewhale, kiro, grok, hermes, and openclaw expose no OS-level sandbox",
		"unconfined_local_backend_env_var",
		"unconfined_local_perm_flag_shell",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("config/backends.conf no longer documents %q", want)
		}
	}
}

// ── omnigent: launch line must reach the agent REPL and stay local ─────

// TestOmnigentLaunchWordsPinRunSubcommandAndLocalServer pins the two words
// backend_perm_flag emits for omnigent, because every launch path builds
// `$CMD $PERM_FLAG [$MODEL_FLAG]` from them (contributor-agent.sh tmux line,
// agent-launch.sh argv, the Justfile local-mode line):
//
//   - `run`: a bare `omnigent` on a TTY is rewritten upstream to `omnigent
//     start` (background server, returns to the shell) and a bare
//     `omnigent --model X` is a root-level UsageError (exit 2). Only
//     `omnigent run` opens the agent REPL the relay types tasks into.
//   - `--server local`: without it `run` falls back to the `server:` default
//     `omnigent login <url>` persists in ~/.omnigent/config.yaml, moving the
//     session to a REMOTE server whose runners write to GitHub outside the
//     Hive container and proxy. Hive's proxy must stay authoritative on
//     GitHub writes (#14094), so the local sentinel is pinned on every launch.
func TestOmnigentLaunchWordsPinRunSubcommandAndLocalServer(t *testing.T) {
	out, code := runBackendsConfFunc(t, "backend_perm_flag", []string{"omnigent"})
	if code != 0 {
		t.Fatalf("backend_perm_flag omnigent exited %d: %q", code, out)
	}
	if got := strings.TrimSpace(out); got != "run --server local" {
		t.Fatalf("backend_perm_flag omnigent = %q, want %q", got, "run --server local")
	}

	// The same words must survive the shell-quoting variant local mode uses
	// once the operator has accepted the unconfined risk.
	out, code = runBackendsConfFunc(t, "unconfined_local_perm_flag_shell", []string{"omnigent"},
		"HIVE_OMNIGENT_DANGEROUSLY_RUN_UNCONFINED=1")
	if code != 0 {
		t.Fatalf("unconfined_local_perm_flag_shell omnigent exited %d with opt-in set: %q", code, out)
	}
	if got := strings.TrimSpace(out); got != "run --server local" {
		t.Fatalf("unconfined_local_perm_flag_shell omnigent = %q, want %q", got, "run --server local")
	}
}

// TestOpencodeLocalModeRunsHeadlessWithTheDenyList pins the local launch of
// opencode: the relay has no pane classifier for it, so an interactive tmux
// launch never read as ready and no task was sent. Local mode selects
// headless for it, and exports the deny-list into the relay's environment,
// which each `opencode run` it starts inherits.
func TestOpencodeLocalModeRunsHeadlessWithTheDenyList(t *testing.T) {
	src := justfileSource(t)
	start := strings.Index(src, "PERM_ENV=$(opencode_local_perm_env_shell)")
	if start < 0 {
		t.Fatal("local mode no longer takes opencode's deny-list from opencode_local_perm_env_shell")
	}
	branch := src[start:]
	if end := strings.Index(branch, ";;"); end > 0 {
		branch = branch[:end]
	}
	for _, want := range []string{"export CONTRIBUTOR_MODE=headless", `eval "export $PERM_ENV"`} {
		if !strings.Contains(branch, want) {
			t.Errorf("the local opencode branch does not contain %q:\n%s", want, branch)
		}
	}
	// Container mode too (#19009 review): the host side exports headless for
	// opencode and openhands (#27192: neither has interactive pane wiring)
	// next to cline, or it offers a tmux attach to a container with no session
	// and takes the interactive krun branch.
	if !strings.Contains(src, "if [[ \"$BACKEND\" == \"opencode\" || \"$BACKEND\" == \"openhands\" ]]; then\n      export CONTRIBUTOR_MODE=headless\n    fi") {
		t.Error("contribute-hive must export CONTRIBUTOR_MODE=headless for opencode and openhands in every mode, as it does for cline")
	}
	if !strings.Contains(src, `if [[ "$BACKEND" != "cline" && "${CONTRIBUTOR_MODE:-}" != "headless" ]]; then`) {
		t.Error("local mode must not start a tmux pane for a headless backend: the relay never reads it")
	}

	// The eval restores the raw JSON the shell-quoted assignment carries.
	script := filepath.Join(t.TempDir(), "export.sh")
	body := "source ../../../config/backends.conf\nPERM_ENV=$(opencode_local_perm_env_shell)\neval \"export $PERM_ENV\"\nprintf '%s' \"$OPENCODE_PERMISSION\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "HIVE_OPENCODE_DANGEROUSLY_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("exporting the opencode deny-list failed: %v\n%s", err, raw)
	}
	var perm struct {
		Bash map[string]string `json:"bash"`
	}
	if err := json.Unmarshal(raw, &perm); err != nil {
		t.Fatalf("exported OPENCODE_PERMISSION is not the deny-list JSON: %v\n%q", err, raw)
	}
	if perm.Bash["sudo *"] != "deny" || perm.Bash["*"] != "allow" {
		t.Fatalf("exported deny-list = %v", perm.Bash)
	}
}

// ── bob: command deny-list via workspace settings + guard hook (#24445) ──

func stubBobGuard(t *testing.T, body string) (binDir, logFile string) {
	t.Helper()
	binDir = t.TempDir()
	logFile = filepath.Join(binDir, "calls.log")
	script := "#!/bin/sh\necho \"$@\" >> " + logFile + "\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(binDir, "hive-bob-guard"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return binDir, logFile
}

func TestBobLocalGuardInstallsIntoEveryDirectory(t *testing.T) {
	binDir, logFile := stubBobGuard(t, "exit 0")
	_, code := runBackendsConfFunc(t, "bob_local_guard_install /a /b", nil, "PATH="+binDir+":"+os.Getenv("PATH"))
	if code != 0 {
		t.Fatalf("bob_local_guard_install exit = %d, want 0", code)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"install --dir /a", "install --dir /b"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("guard calls = %q, want %q", raw, want)
		}
	}
}

func TestBobLocalGuardFailsClosed(t *testing.T) {
	binDir, _ := stubBobGuard(t, "exit 1")
	out, code := runBackendsConfFunc(t, "bob_local_guard_install /a", nil, "PATH="+binDir+":"+os.Getenv("PATH"))
	if code == 0 {
		t.Fatalf("a failing install must refuse the launch, got exit 0: %q", out)
	}
	if !strings.Contains(out, "Refusing to launch") {
		t.Errorf("refusal should say so: %q", out)
	}
}

func TestBobLocalGuardOptOutSkipsInstall(t *testing.T) {
	binDir, logFile := stubBobGuard(t, "exit 1")
	_, code := runBackendsConfFunc(t, "bob_local_guard_install /a", nil,
		"PATH="+binDir+":"+os.Getenv("PATH"), "HIVE_BOB_DANGEROUSLY_ALLOW_HOST_STATE=1")
	if code != 0 {
		t.Fatalf("opt-out exit = %d, want 0", code)
	}
	if _, err := os.Stat(logFile); err == nil {
		t.Error("opt-out must not run the guard")
	}
}

func TestBobLocalLaunchInstallsGuardBeforeLaunching(t *testing.T) {
	raw, err := os.ReadFile("../../../Justfile")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	start := strings.Index(src, "        bob)\n          # Deny-listed, not sandboxed")
	if start < 0 {
		t.Fatal("Justfile local mode lost its bob deny-list branch")
	}
	branch := src[start:]
	branch = branch[:strings.Index(branch, "          ;;")]
	if !strings.Contains(branch, `bob_local_guard_install "$HIVE_AGENT_CWD" "$HIVE_WORKSPACE_DIR" || exit 1`) {
		t.Errorf("bob local branch must install the guard and exit on failure:\n%s", branch)
	}
}
