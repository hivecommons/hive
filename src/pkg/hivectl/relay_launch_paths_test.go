package hivectl

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

// relay_launch_paths_test.go pins the checkout-free launcher's branches the
// end-to-end launch tests in relay_launch_test.go do not reach (#24866): the
// per-backend staging rules, the sourced environment, the image bookkeeping,
// the termination report and the optional container arguments. Each test
// drives one plan method against a scripted runtime, so none of them waits
// out the container's startup grace.

// relayLockedBuffer is a bytes.Buffer safe to write from the launch's timer
// goroutines while a test reads it.
type relayLockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *relayLockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *relayLockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// relayStubRuntime records every runtime invocation and answers it from a
// script: the returned output is written to the caller's stdout.
type relayStubRuntime struct {
	mu    sync.Mutex
	calls [][]string
}

func (s *relayStubRuntime) find(word string) [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out [][]string
	for _, call := range s.calls {
		if contains(call, word) {
			out = append(out, call)
		}
	}
	return out
}

func stubRelayRuntimeCommand(t *testing.T, answer func(argv []string) (string, error)) *relayStubRuntime {
	t.Helper()
	s := &relayStubRuntime{}
	prev := relayRuntimeRunCommand
	relayRuntimeRunCommand = func(_ context.Context, _ []string, stdout, _ io.Writer, argv ...string) error {
		s.mu.Lock()
		s.calls = append(s.calls, append([]string(nil), argv...))
		s.mu.Unlock()
		if answer == nil {
			return nil
		}
		out, err := answer(argv)
		if out != "" && stdout != nil {
			_, _ = io.WriteString(stdout, out)
		}
		return err
	}
	t.Cleanup(func() { relayRuntimeRunCommand = prev })
	return s
}

// wrapRelayRuntime answers the invocations answer claims (handled=true) and
// passes the rest to the runtime seam already installed (the harness's fake).
func wrapRelayRuntime(t *testing.T, answer func(argv []string) (out string, handled bool)) {
	t.Helper()
	prev := relayRuntimeRunCommand
	relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
		if out, handled := answer(argv); handled {
			_, _ = io.WriteString(stdout, out)
			return nil
		}
		return prev(ctx, env, stdout, stderr, argv...)
	}
	t.Cleanup(func() { relayRuntimeRunCommand = prev })
}

func shortenRelayStartupGrace(t *testing.T) {
	t.Helper()
	prev := relayStartupGrace
	relayStartupGrace = time.Millisecond
	t.Cleanup(func() { relayStartupGrace = prev })
}

func writeRelayTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hasArgWithSuffix(argv []string, suffix, substr string) bool {
	for _, a := range argv {
		if strings.HasSuffix(a, suffix) && strings.Contains(a, substr) {
			return true
		}
	}
	return false
}

// newRelayTestPlan is a resolved plan over a fake HOME, without the
// projection prepareRelayLaunch performs.
func newRelayTestPlan(t *testing.T, backend string) (*relayLaunchPlan, *relayLockedBuffer) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CONTRIBUTOR_MODE", "")
	t.Setenv("GH_TOKEN", "")
	root := NewProfileStore(filepath.Join(home, ".config", "hive"))
	instance := root.InstanceStore("acme-relay")
	if err := os.MkdirAll(instance.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stderr := &relayLockedBuffer{}
	return &relayLaunchPlan{
		cfg:     RelayLaunchConfig{Name: "acme-relay", Root: root, Instance: instance},
		env:     &relayLaunchEnv{values: map[string]string{}, unsetKeys: map[string]bool{}},
		home:    home,
		image:   "img:tag",
		runtime: "podman",
		backend: backend,
		model:   "prov/model",
		hub:     "wss://hub",
		stdout:  io.Discard,
		stderr:  stderr,
	}, stderr
}

func newRelayTestStaging(t *testing.T, p *relayLaunchPlan) *relayLaunchStaging {
	t.Helper()
	st, err := p.newStaging()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, d := range st.dirs() {
			_ = os.RemoveAll(d)
		}
	})
	return st
}

// ── small helpers ──────────────────────────────────────────────────────────

func TestRelayRuntimeRunCommandExecs(t *testing.T) {
	if err := relayRuntimeRunCommand(context.Background(), nil, nil, nil); err == nil {
		t.Fatal("an empty runtime command must be refused")
	}
	out, err := relayRuntimeOutput(context.Background(), os.Environ(), "sh", "-c", "echo relay")
	if err != nil || out != "relay\n" {
		t.Fatalf("relayRuntimeOutput = %q, %v", out, err)
	}
}

func TestRelayStageRootDirAndImageRef(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	if got, err := RelayStageRootDir(); err != nil || got != filepath.Join(home, ".cache", "hive", relayStageRootName) {
		t.Fatalf("RelayStageRootDir = %q, %v", got, err)
	}
	t.Setenv(ContributorImageEnv, "")
	if got := ContributorImageRef(); got != defaultContributorImage {
		t.Errorf("ContributorImageRef = %q, want the default", got)
	}
	t.Setenv(ContributorImageEnv, "registry.example/hive:dev")
	if got := ContributorImageRef(); got != "registry.example/hive:dev" {
		t.Errorf("ContributorImageRef = %q, want the override", got)
	}
}

func TestRelayPositiveEnvSeconds(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want int
	}{{"", 60}, {"15", 15}, {"0", 0}, {"-1", 0}, {"soon", 0}} {
		if got := relayPositiveEnvSeconds(tt.in, 60); got != tt.want {
			t.Errorf("relayPositiveEnvSeconds(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestRelayLaunchEnvLayering(t *testing.T) {
	t.Setenv("RELAY_TEST_PROC", "proc")
	t.Setenv("RELAY_TEST_DROP", "drop")
	dir := t.TempDir()
	writeRelayTestFile(t, filepath.Join(dir, "gh-auth.env"), "GH_TOKEN=gh-file\n")
	writeRelayTestFile(t, filepath.Join(dir, "contributor.env"), "# comment\nexport RELAY_TEST_PROC=file\nRELAY_TEST_NEW='n'\n")
	e, err := newRelayLaunchEnv(NewProfileStore(dir))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.value("RELAY_TEST_PROC"); got != "file" {
		t.Errorf("the file must win over the process env: %q", got)
	}
	if got := e.value("RELAY_TEST_DROP"); got != "drop" || !e.has("RELAY_TEST_DROP") {
		t.Errorf("a process-only variable must still resolve: %q", got)
	}
	if e.has("RELAY_TEST_NEVER_SET_ANYWHERE") {
		t.Error("an unset variable is not present")
	}
	e.unset("RELAY_TEST_DROP")
	e.unset("RELAY_TEST_NEW")
	if e.value("RELAY_TEST_DROP") != "" || e.has("RELAY_TEST_DROP") || e.value("RELAY_TEST_NEW") != "" || e.has("RELAY_TEST_NEW") {
		t.Error("unset must drop both the file's and the process's value")
	}
	e.set("RELAY_TEST_NEW", "again")
	if !e.has("RELAY_TEST_NEW") || e.value("RELAY_TEST_NEW") != "again" {
		t.Error("set after unset must restore the variable")
	}
	environ := e.environ()
	for _, want := range []string{"RELAY_TEST_PROC=file", "RELAY_TEST_NEW=again", "GH_TOKEN=gh-file"} {
		if !contains(environ, want) {
			t.Errorf("environ lacks %q", want)
		}
	}
	for _, kv := range environ {
		if kv == "RELAY_TEST_PROC=proc" || strings.HasPrefix(kv, "RELAY_TEST_DROP=") {
			t.Errorf("environ leaks %q", kv)
		}
	}
	if _, err := newRelayLaunchEnv(NewProfileStore(t.TempDir())); err == nil || !strings.Contains(err.Error(), "gh-auth.env") {
		t.Errorf("a missing env file must be named: %v", err)
	}
}

func TestRelayStageCopyTree(t *testing.T) {
	src := t.TempDir()
	writeRelayTestFile(t, filepath.Join(src, "a.txt"), "a")
	if err := os.Chmod(filepath.Join(src, "a.txt"), 0o640); err != nil {
		t.Fatal(err)
	}
	writeRelayTestFile(t, filepath.Join(src, "sub", "b.txt"), "b")
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(src, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	// Twice: the second pass replaces an existing staged symlink.
	for i := 0; i < 2; i++ {
		if err := relayStageCopy(src, dst); err != nil {
			t.Fatalf("relayStageCopy pass %d: %v", i, err)
		}
	}
	if info, err := os.Stat(filepath.Join(dst, "a.txt")); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("a.txt not copied with its mode: %v %v", info, err)
	}
	if data, err := os.ReadFile(filepath.Join(dst, "sub", "b.txt")); err != nil || string(data) != "b" {
		t.Errorf("nested file not copied: %q %v", data, err)
	}
	if target, err := os.Readlink(filepath.Join(dst, "link")); err != nil || target != "a.txt" {
		t.Errorf("symlink not preserved: %q %v", target, err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "fifo")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a fifo must not be staged: %v", err)
	}
	if err := relayStageCopy(filepath.Join(src, "missing"), filepath.Join(dst, "missing")); err != nil {
		t.Errorf("a missing source stages nothing: %v", err)
	}

	// A top-level symlink (~/.codex -> dotfiles/codex) is staged as a COPY of
	// its target, never as a symlink the runtime would bind-mount through to
	// the real host directory read-write.
	linked := filepath.Join(t.TempDir(), ".codex")
	if err := os.Symlink(src, linked); err != nil {
		t.Fatal(err)
	}
	linkedDst := filepath.Join(t.TempDir(), "linked")
	if err := relayStageCopy(linked, linkedDst); err != nil {
		t.Fatalf("relayStageCopy via top-level symlink: %v", err)
	}
	if info, err := os.Lstat(linkedDst); err != nil || !info.IsDir() {
		t.Fatalf("top-level symlink source must be staged as a real directory: %v %v", info, err)
	}
	if data, err := os.ReadFile(filepath.Join(linkedDst, "sub", "b.txt")); err != nil || string(data) != "b" {
		t.Errorf("symlinked tree not copied: %q %v", data, err)
	}

	if relayStageCopyFile(filepath.Join(src, "missing"), filepath.Join(dst, "x")) {
		t.Error("relayStageCopyFile of a missing file reports success")
	}
	if relayStageCopyFile(filepath.Join(src, "sub"), filepath.Join(dst, "x")) {
		t.Error("relayStageCopyFile of a directory reports success")
	}
	if !relayStageCopyFile(filepath.Join(src, "a.txt"), filepath.Join(dst, "deep", "a.txt")) {
		t.Error("relayStageCopyFile of a regular file failed")
	}

	if err := copyRelayLaunchFile(filepath.Join(src, "missing"), filepath.Join(dst, "y"), 0o600); err == nil {
		t.Error("copyRelayLaunchFile of a missing file must fail")
	}
	if err := copyRelayLaunchFile(filepath.Join(src, "a.txt"), filepath.Join(dst, "no", "such", "dir", "y"), 0o600); err == nil {
		t.Error("copyRelayLaunchFile into a missing directory must fail")
	}
}

// ── per-backend staging ────────────────────────────────────────────────────

func TestStageBackendPerBackend(t *testing.T) {
	for _, tt := range []struct {
		backend     string
		setup       func(t *testing.T, home string)
		mount       string // the -v target the staged copy must be mounted at; "" for none
		staged      string // a file the staging tree must hold, relative to cliStage
		absent      string // a file the staging tree must not hold
		absentIssue string // the issue that explains why the absent file must not travel
	}{
		{
			backend: "copilot",
			setup: func(t *testing.T, home string) {
				writeRelayTestFile(t, filepath.Join(home, ".copilot", "config.json"), "{}")
				writeRelayTestFile(t, filepath.Join(home, ".copilot", ".mcp-writer.lock"), "lock")
			},
			mount: ":/home/dev/.copilot:Z", staged: ".copilot/config.json", absent: ".copilot/.mcp-writer.lock", absentIssue: "#21895",
		},
		{backend: "goose", mount: ":/home/dev/.config/goose:Z"},
		{
			backend: "codex",
			setup: func(t *testing.T, home string) {
				dir := filepath.Join(home, "codex-home")
				writeRelayTestFile(t, filepath.Join(dir, "auth.json"), "{}")
				t.Setenv("CODEX_HOME", dir)
			},
			mount: ":/home/dev/.codex:Z", staged: ".codex/auth.json",
		},
		{
			backend: "opencode",
			setup: func(t *testing.T, home string) {
				writeRelayTestFile(t, filepath.Join(home, ".local", "share", "opencode", "auth.json"), "{}")
			},
			mount: ":/home/dev/.local/share/opencode:Z", staged: "opencode/auth.json",
		},
		{
			backend: "openhands",
			setup: func(t *testing.T, home string) {
				dir := filepath.Join(home, "oh")
				writeRelayTestFile(t, filepath.Join(dir, "agent_settings.json"), "{}")
				writeRelayTestFile(t, filepath.Join(dir, "conversations", "c1", "events", "event-0-abc.json"), "{}")
				t.Setenv("OPENHANDS_PERSISTENCE_DIR", dir)
			},
			mount: ":/home/dev/.openhands:Z", staged: ".openhands/agent_settings.json",
			absent: ".openhands/conversations/c1/events/event-0-abc.json", absentIssue: "#27282",
		},
		{backend: "gemini"},
	} {
		t.Run(tt.backend, func(t *testing.T) {
			p, _ := newRelayTestPlan(t, tt.backend)
			stubRelayRuntimeCommand(t, nil)
			if tt.setup != nil {
				tt.setup(t, p.home)
			}
			st := newRelayTestStaging(t, p)
			out, err := p.stageBackend(context.Background(), st)
			if err != nil {
				t.Fatal(err)
			}
			if tt.mount == "" {
				if len(out.mounts) != 0 {
					t.Errorf("mounts = %v, want none", out.mounts)
				}
				return
			}
			if !hasArgWithSuffix(out.mounts, tt.mount, st.cliStage) {
				t.Errorf("mounts = %v, want the staged copy at %s", out.mounts, tt.mount)
			}
			if tt.staged != "" && !relayFileExists(filepath.Join(st.cliStage, tt.staged)) {
				t.Errorf("%s was not staged", tt.staged)
			}
			if tt.absent != "" && relayFileExists(filepath.Join(st.cliStage, tt.absent)) {
				t.Errorf("%s must not be staged (%s)", tt.absent, tt.absentIssue)
			}
		})
	}
}

func TestStagePiNarrowsTheProvider(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "pi")
	p.runtime = "docker"
	p.model = "mlx/llama"
	writeRelayTestFile(t, filepath.Join(p.home, ".pi", "agent", "models.json"), "{}")
	t.Setenv("OPENAI_API_KEY", "sk-test")
	stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		switch {
		case contains(argv, "--unselected-env-names"):
			return "OPENAI_API_KEY GEMINI_API_KEY\n", nil
		case contains(argv, "--stage"):
			return "", nil
		}
		return "ready\n", nil
	})
	st := newRelayTestStaging(t, p)
	out, err := p.stagePi(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	if !out.netHost {
		t.Error("pi always gets host networking")
	}
	if !contains(out.mounts, "-v="+filepath.Join(st.cliStage, ".pi")+":/home/dev/.pi") {
		t.Errorf("mounts = %v", out.mounts)
	}
	if !relayFileExists(filepath.Join(st.cliStage, ".pi", "agent", "models.json")) {
		t.Error("~/.pi was not staged")
	}
	if p.env.has("OPENAI_API_KEY") {
		t.Error("an unselected provider's credential must not reach the container (#5039)")
	}
	if !strings.Contains(stderr.String(), "HIVE_BACKEND_READINESS=ready") {
		t.Errorf("readiness not reported:\n%s", stderr.String())
	}
}

func TestStagePiFailures(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "pi")
	stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		return "no key for prov", errors.New("exit status 1")
	})
	st := newRelayTestStaging(t, p)
	if _, err := p.stagePi(context.Background(), st); err == nil || !strings.Contains(err.Error(), "pi is not ready") {
		t.Fatalf("err = %v, want the readiness refusal", err)
	}
	if !strings.Contains(stderr.String(), "no key for prov") {
		t.Errorf("the readiness output was not shown:\n%s", stderr.String())
	}
	writeRelayTestFile(t, filepath.Join(p.home, ".pi", "agent", "models.json"), "{}")
	if _, err := p.stagePi(context.Background(), st); err == nil || !strings.Contains(err.Error(), "narrow the staged") {
		t.Fatalf("err = %v, want the --stage failure", err)
	}
}

func TestStageAgyPersistence(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "agy")
	data := filepath.Join(p.home, "data")
	t.Setenv("XDG_DATA_HOME", data)
	p.env.set("HIVE_AGY_PERSIST_AUTH", "1")
	stub := stubRelayRuntimeCommand(t, nil)
	st := newRelayTestStaging(t, p)
	out, err := p.stageAgy(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	if !out.agyPersist || out.agyStore != filepath.Join(data, "hive", "instances", "acme-relay", "agy-auth") {
		t.Errorf("persist = %v, store = %q", out.agyPersist, out.agyStore)
	}
	if len(stub.find("/usr/local/bin/agy-backend.js")) != 1 {
		t.Error("the opted-in store was not staged from the image")
	}
	if !contains(out.mounts, "-v="+filepath.Join(st.cliStage, ".gemini")+":/home/dev/.gemini:Z") {
		t.Errorf("mounts = %v", out.mounts)
	}

	stubRelayRuntimeCommand(t, func([]string) (string, error) { return "", errors.New("boom") })
	if out, _ = p.stageAgy(context.Background(), newRelayTestStaging(t, p)); out.agyPersist {
		t.Error("a failed store stage must not persist")
	}
	if !strings.Contains(stderr.String(), "could not stage the container-only agy credential store") {
		t.Errorf("the failed stage was not reported:\n%s", stderr.String())
	}

	t.Setenv("XDG_DATA_HOME", "")
	p.cfg.Name = "has space"
	out, _ = p.stageAgy(context.Background(), newRelayTestStaging(t, p))
	if out.agyPersist || out.agyStore != filepath.Join(p.home, ".local", "share", "hive", "agy-auth") {
		t.Errorf("an invalid instance name must not persist: %v %q", out.agyPersist, out.agyStore)
	}
	if !strings.Contains(stderr.String(), "needs an instance name") {
		t.Errorf("the invalid name was not reported:\n%s", stderr.String())
	}
}

func TestStageClaudeWithoutAUsableLogin(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "claude")
	writeRelayTestFile(t, filepath.Join(p.home, ".claude", ".credentials.json"),
		`{"claudeAiOauth":{"accessToken":"old","refreshToken":"r","expiresAt":1}}`)
	writeRelayTestFile(t, filepath.Join(p.home, ".claude", "settings.json"), "{}")
	// The helper succeeds but writes nothing: the staged copy is unusable.
	stubRelayRuntimeCommand(t, nil)

	out, err := p.stageClaude(context.Background(), newRelayTestStaging(t, p))
	if err != nil {
		t.Fatalf("interactive mode warns, never fails: %v", err)
	}
	if !out.claudeRestage || len(out.mounts) != 2 {
		t.Errorf("stage = %+v", out)
	}
	for _, want := range []string{"settings.json", "No usable Claude credential", "access token has expired"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}

	p.env.set("CONTRIBUTOR_MODE", "headless")
	st := newRelayTestStaging(t, p)
	if _, err := p.stageClaude(context.Background(), st); err == nil || !strings.Contains(err.Error(), "has expired") {
		t.Fatalf("err = %v, want the headless refusal naming the expiry", err)
	}
	if dirExists(st.cliStage) {
		t.Error("the credential staging copy must be removed on the refusal")
	}

	p.env.set("ANTHROPIC_API_KEY", "sk-ant")
	if _, err := p.stageClaude(context.Background(), newRelayTestStaging(t, p)); err != nil {
		t.Errorf("an API key is a complete alternative to the OAuth login: %v", err)
	}
}

func TestStageOmpNetworkingAndFailures(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "omp")
	p.runtime = "docker"
	stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		if contains(argv, "--needs-host-network") {
			return "local/qwen\n", nil
		}
		return "", nil
	})
	out, err := p.stageOmp(context.Background(), newRelayTestStaging(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if out.netHost || len(out.mounts) != 0 {
		t.Errorf("no opt-in and no ~/.omp/agent: %+v", out)
	}
	for _, want := range []string{"does not exist", "stays on bridge networking"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
		}
	}
	p.env.set("HIVE_OMP_HOST_NETWORK", "1")
	if out, _ = p.stageOmp(context.Background(), newRelayTestStaging(t, p)); !out.netHost {
		t.Error("the opt-in must give omp host networking")
	}

	if err := os.MkdirAll(filepath.Join(p.home, ".omp", "agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	stubRelayRuntimeCommand(t, func([]string) (string, error) { return "", errors.New("sqlite locked") })
	st := newRelayTestStaging(t, p)
	if _, err := p.stageOmp(context.Background(), st); err == nil || !strings.Contains(err.Error(), "could not stage") {
		t.Fatalf("err = %v, want the stage failure", err)
	}
	if dirExists(st.cliStage) {
		t.Error("a failed omp stage must not leave the credential copy behind")
	}
}

// ── container arguments and reports ────────────────────────────────────────

func TestContainerEnvArgsOptionalArguments(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "codex")
	t.Setenv("OPENAI_API_KEY", "sk-test")
	pool := filepath.Join(t.TempDir(), "pool")
	for k, v := range map[string]string{
		"AGENT_MODEL":                                     "gpt-5",
		"HIVE_LOCAL_MODEL_URL":                            "http://localhost:11434/v1",
		"HIVE_LOCAL_MODEL_KEY_ENV":                        "MY_LOCAL_KEY",
		"MY_LOCAL_KEY":                                    "local-secret",
		"HIVE_CONTRIBUTOR_QUOTA_POOL_DIR":                 pool,
		"HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT":             "acct",
		"HIVE_SESSION":                                    "",
		"HIVE_FIX_ONLY":                                   "1",
		"HIVE_AGENT_STRIP_AI_COAUTHORS":                   "off",
		"HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT": "10",
	} {
		p.env.set(k, v)
	}
	stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		if argv[len(argv)-1] != "host.containers.internal" {
			return "", errors.New("wrong host alias for podman")
		}
		return "http://host.containers.internal:11434/v1\n", nil
	})
	args, err := p.containerEnvArgs(context.Background(), &relayBackendStage{envArgs: []string{"-e=EXTRA=1"}}, &relayLaunchStaging{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"-e=GH_TOKEN=", "-e=OPENAI_API_KEY", "-e=AGENT_MODEL=gpt-5",
		"-e=HIVE_LOCAL_MODEL_ENDPOINT=http://host.containers.internal:11434/v1",
		"-e=HIVE_LOCAL_MODEL_KEY",
		"-v=" + pool + ":/home/dev/.hive-quota-pool:z",
		"-e=HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=/home/dev/.hive-quota-pool",
		"-e=HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT",
		"-e=HIVE_SESSION=", "-e=HIVE_FIX_ONLY=1", "-e=HIVE_AGENT_STRIP_AI_COAUTHORS=off",
		"-e=HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT=10",
	} {
		if !contains(args, want) {
			t.Errorf("args lack %q:\n%v", want, args)
		}
	}
	if args[len(args)-1] != "-e=EXTRA=1" {
		t.Errorf("the stage's env args must come last: %v", args)
	}
	if p.env.value("HIVE_LOCAL_MODEL_KEY") != "local-secret" {
		t.Error("the local model key must travel by name from the launch env")
	}
	if !dirExists(pool) {
		t.Error("the quota pool directory was not created")
	}
	if !strings.Contains(stderr.String(), "Local model server: http://host.containers.internal:11434/v1") {
		t.Errorf("the local endpoint was not reported:\n%s", stderr.String())
	}

	// A helper refusal names the URL; docker reaches the host by its alias.
	p.runtime = "docker"
	stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		if argv[len(argv)-1] != "host.docker.internal" {
			return "wrong alias", nil
		}
		return "public host refused", errors.New("exit status 1")
	})
	if _, err := p.containerEnvArgs(context.Background(), &relayBackendStage{}, &relayLaunchStaging{}); err == nil || !strings.Contains(err.Error(), "public host refused") {
		t.Errorf("err = %v, want the helper's refusal", err)
	}
	p.backend = "gemini"
	if _, err := p.containerEnvArgs(context.Background(), &relayBackendStage{}, &relayLaunchStaging{}); err == nil || !strings.Contains(err.Error(), "no base-URL route") {
		t.Errorf("err = %v, want the backend refusal", err)
	}
}

func TestContainerEnvArgsPiForwardsOnlyItsProvider(t *testing.T) {
	p, _ := newRelayTestPlan(t, "pi")
	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv("RELAY_TEST_PI_KEY", "pi-key")
	t.Setenv("GH_TOKEN", "gh")
	stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		if contains(argv, "--env-names") {
			return "RELAY_TEST_PI_KEY\n", nil
		}
		return "", nil
	})
	args, err := p.containerEnvArgs(context.Background(), &relayBackendStage{}, &relayLaunchStaging{})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(args, "-e=RELAY_TEST_PI_KEY") || contains(args, "-e=OPENAI_API_KEY") || !contains(args, "-e=GH_TOKEN") {
		t.Errorf("pi args = %v", args)
	}
}

func TestReportTermination(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "codex")
	oom, oomErr := "true", error(nil)
	stubRelayRuntimeCommand(t, func(argv []string) (string, error) { return oom, oomErr })

	p.reportTermination(context.Background(), "c", "137")
	if !strings.Contains(stderr.String(), "OOM-killed") || !strings.Contains(stderr.String(), "4g (raise") {
		t.Errorf("OOM with a limit:\n%s", stderr.String())
	}
	p.env.set("HIVE_CONTAINER_MEMORY", "none")
	p.reportTermination(context.Background(), "c", "137")
	if !strings.Contains(stderr.String(), "unlimited by Hive") {
		t.Errorf("OOM without a limit:\n%s", stderr.String())
	}
	oom = "false"
	p.reportTermination(context.Background(), "c", "137")
	if !strings.Contains(stderr.String(), "SIGKILL (exit 137)") {
		t.Errorf("SIGKILL:\n%s", stderr.String())
	}
	before := stderr.String()
	oomErr = errors.New("no such container")
	p.reportTermination(context.Background(), "c", "137")
	if stderr.String() != before {
		t.Error("an unreadable state must report nothing")
	}
}

func TestCheckAdmission(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "codex")
	stub := stubRelayRuntimeCommand(t, func([]string) (string, error) { return "note: model admitted\n", nil })
	if err := p.checkAdmission(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls := stub.find("--check-admission")
	if len(calls) != 1 || !contains(calls[0], "-e=HIVE_HUB=wss://hub") {
		t.Fatalf("admission calls = %v", calls)
	}
	if !strings.Contains(stderr.String(), "note: model admitted") {
		t.Errorf("the admission notes were not shown:\n%s", stderr.String())
	}

	stubRelayRuntimeCommand(t, func([]string) (string, error) { return "model x is not admitted", errors.New("exit status 2") })
	if err := p.checkAdmission(context.Background()); err == nil || !strings.Contains(err.Error(), "admission check") {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if !strings.Contains(stderr.String(), "model x is not admitted") {
		t.Errorf("the refusal was not shown:\n%s", stderr.String())
	}

	// The preflight mounts no host file: it gets the hub, the selection and
	// the registration token as environment, the token by name only (its
	// value stays off the runtime's command line), and nothing else.
	p.env.set("HIVE_REGISTRATION_TOKEN", "reg-secret")
	p.env.set("AGENT_MODEL", "prov/model")
	p.env.set("ANTHROPIC_API_KEY", "provider-key")
	stub = stubRelayRuntimeCommand(t, nil)
	if err := p.checkAdmission(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls = stub.find("--check-admission")
	if len(calls) != 1 || !contains(calls[0], "-e=HIVE_REGISTRATION_TOKEN") || !contains(calls[0], "-e=AGENT_MODEL=prov/model") {
		t.Fatalf("admission calls = %v", calls)
	}
	for _, arg := range calls[0] {
		if strings.Contains(arg, "reg-secret") || strings.Contains(arg, "provider-key") || strings.HasPrefix(arg, "-v=") {
			t.Errorf("the admission check leaks %q into the runtime argv: %v", arg, calls[0])
		}
	}
}

// ── image bookkeeping ──────────────────────────────────────────────────────

func TestPullImageMaintainsTheLedger(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "codex")
	t.Setenv("HIVE_SKIP_PULL", "")
	ledger := filepath.Join(t.TempDir(), "ledger")
	t.Setenv("HIVE_CONTRIBUTOR_IMAGE_STATE", ledger)
	writeRelayTestFile(t, ledger, "sha256:stale\nsha256:inuse\nsha256:tagged\nnot valid!\n")
	ids := []string{"sha256:old", "sha256:new"}
	idCalls := 0
	stub := stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		args := strings.Join(argv[1:], " ")
		switch {
		case strings.HasPrefix(args, "image inspect --format {{.Id}}"):
			id := ids[min(idCalls, 1)]
			idCalls++
			return id + "\n", nil
		case strings.HasPrefix(args, "pull"):
			return "", errors.New("offline")
		case strings.HasPrefix(args, "ps --all"):
			if contains(argv, "ancestor=sha256:inuse") {
				return "abc123\n", nil
			}
			return "", nil
		case strings.HasPrefix(args, "image inspect --format {{.RepoTags}}"):
			if argv[len(argv)-1] == "sha256:tagged" {
				return "[img:tag]\n", nil
			}
			return "[]\n", nil
		}
		return "", nil
	})
	if err := p.pullImage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "Pull failed") {
		t.Errorf("a failed pull must fall back to the local image:\n%s", stderr.String())
	}
	var removed []string
	for _, call := range stub.find("rmi") {
		removed = append(removed, call[len(call)-1])
	}
	if !equalStrings(removed, []string{"sha256:old", "sha256:stale"}) {
		t.Errorf("removed = %v, want the superseded and the stale dangling image only", removed)
	}
	if got := relayImageLedgerIDs(); !equalStrings(got, []string{"sha256:new", "sha256:tagged", "sha256:inuse"}) {
		t.Errorf("ledger = %v", got)
	}

	stub = stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		if argv[1] == "ps" {
			return "", errors.New("daemon down")
		}
		return "not an id!\n", nil
	})
	if id := p.imageID(context.Background()); id != "" {
		t.Errorf("an invalid image id must read as unknown: %q", id)
	}
	p.removeImage(context.Background(), "sha256:unknown")
	p.removeImage(context.Background(), "bad id")
	if len(stub.find("rmi")) != 0 {
		t.Error("an image whose use cannot be determined must be left alone")
	}
}

func TestRelayImageLedgerPathFallbacks(t *testing.T) {
	t.Setenv("HIVE_CONTRIBUTOR_IMAGE_STATE", "")
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	if path, ok := relayImageLedgerPath(); !ok || path != filepath.Join(state, "hive", "contributor-images") {
		t.Errorf("XDG_STATE_HOME ledger = %q, %v", path, ok)
	}
	t.Setenv("XDG_STATE_HOME", "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	path, ok := relayImageLedgerPath()
	if !ok || path != filepath.Join(home, ".local", "state", "hive", "contributor-images") {
		t.Errorf("HOME ledger = %q, %v", path, ok)
	}
	relayImageLedgerForget("sha256:none") // no ledger yet: nothing to do
	relayImageLedgerRecord("bad id")
	relayImageLedgerRecord("sha256:only")
	relayImageLedgerForget("sha256:only")
	if data, err := os.ReadFile(path); err != nil || len(data) != 0 {
		t.Errorf("forgetting the only entry must leave an empty ledger: %q %v", data, err)
	}
	if got := relayImageLedgerIDs(); len(got) != 0 {
		t.Errorf("ledger = %v", got)
	}
	if lastLine("") != "" {
		t.Error("lastLine of nothing")
	}
}

// ── timers and cleanup ─────────────────────────────────────────────────────

func TestClaudeRestageTimerRunsInGo(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "claude")
	stub := stubRelayRuntimeCommand(t, nil)
	st := newRelayTestStaging(t, p)
	writeRelayTestFile(t, filepath.Join(p.home, ".claude", ".credentials.json"),
		`{"claudeAiOauth":{"accessToken":"host-token","refreshToken":"secret","expiresAt":9999999999999}}`)
	staged := filepath.Join(st.cliStage, ".claude", ".credentials.json")
	writeRelayTestFile(t, staged, `{"claudeAiOauth":{"accessToken":"old","expiresAt":1}}`)
	stop := p.startClaudeRestageTimer(st, 5*time.Millisecond, 10*time.Minute)
	testutil.Eventually(t, 5*time.Second, func() bool {
		return strings.Contains(stderr.String(), "Re-staged the host's Claude login")
	}, "no re-stage pass ran")
	stop()
	data, err := os.ReadFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"accessToken":"host-token"`) || strings.Contains(string(data), "secret") {
		t.Errorf("staged copy after the re-stage = %s, want the host's access token without its refresh token", data)
	}
	// The pass runs on the host: no helper container ever sees the host
	// file, and nothing relabels the tree the running container mounts.
	if calls := stub.find("run"); len(calls) != 0 {
		t.Errorf("the re-stage ran a container: %v", calls)
	}
	if strings.Contains(stderr.String(), "host-token") {
		t.Errorf("the audit line carries token material:\n%s", stderr.String())
	}
}

func TestOmpSyncTimerReportsAFailedSyncBack(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "omp")
	p.env.set("HIVE_OMP_CREDENTIAL_SYNC_SECONDS", "1")
	stubRelayRuntimeCommand(t, func([]string) (string, error) { return "", errors.New("locked") })
	st := newRelayTestStaging(t, p)
	stop := p.startOmpSyncTimer(st)
	testutil.Eventually(t, 10*time.Second, func() bool {
		return strings.Contains(stderr.String(), "could not write the container's refreshed omp sign-in")
	}, "the failed sync-back was not reported")
	stop()
}

func TestCleanupSyncsBackAndHandsStagesBack(t *testing.T) {
	p, stderr := newRelayTestPlan(t, "agy")
	p.rootless = true
	p.runtime = "docker"
	stub := stubRelayRuntimeCommand(t, func(argv []string) (string, error) {
		if contains(argv, "--sync-back") {
			return "", errors.New("store unwritable")
		}
		return "", nil
	})
	st := newRelayTestStaging(t, p)
	if err := os.MkdirAll(filepath.Join(st.cliStage, ".gemini"), 0o700); err != nil {
		t.Fatal(err)
	}
	st.agyPersist, st.agyStore = true, filepath.Join(p.home, "agy-store")
	st.rootlessStages = st.dirs()
	p.cleanup(st, "0")
	if chown := stub.find("chown"); len(chown) != 2 {
		t.Errorf("chown calls = %v, want the .gemini hand-back and the final one", chown)
	}
	if !strings.Contains(stderr.String(), "could not save the container's agy sign-in") {
		t.Errorf("the failed agy save was not reported:\n%s", stderr.String())
	}
	for _, d := range st.dirs() {
		if dirExists(d) {
			t.Errorf("staging dir %s survived the cleanup", d)
		}
	}

	p.backend, p.rootless = "omp", false
	st = newRelayTestStaging(t, p)
	writeRelayTestFile(t, filepath.Join(st.cliStage, ".omp", "agent", "agent.db"), "db")
	p.cleanup(st, "")
	if !strings.Contains(stderr.String(), "could not write the container's refreshed omp sign-in") {
		t.Errorf("the failed omp sync-back was not reported:\n%s", stderr.String())
	}
}

// ── prepare and launch branches ────────────────────────────────────────────

func TestPrepareRelayLaunchRefusals(t *testing.T) {
	if _, err := prepareRelayLaunch(context.Background(), RelayLaunchConfig{Name: "x"}); err == nil || !strings.Contains(err.Error(), "no saved hive") {
		t.Errorf("err = %v, want the unknown-relay refusal", err)
	}
	for _, tt := range []struct {
		name    string
		backend string
		setup   func(t *testing.T, h *relayLaunchHarness)
		relay   string
		want    string
	}{
		{name: "no gh-auth", backend: "codex", want: "not set up yet", setup: func(t *testing.T, h *relayLaunchHarness) {
			if err := os.Remove(filepath.Join(h.store.dir, "gh-auth.env")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unknown relay", backend: "codex", relay: "ghost", want: "project the relay's instance directory"},
		{name: "litellm", backend: "litellm", want: "HIVE_LITELLM_ENDPOINT", setup: func(t *testing.T, _ *relayLaunchHarness) {
			t.Setenv("HIVE_LITELLM_ENDPOINT", "")
		}},
		{name: "unsupported runtime", backend: "codex", want: "is not supported", setup: func(t *testing.T, _ *relayLaunchHarness) {
			t.Setenv("HIVE_CONTAINER_RUNTIME", "lxc")
		}},
		{name: "no runtime", backend: "codex", want: "no container runtime found", setup: func(t *testing.T, _ *relayLaunchHarness) {
			t.Setenv("HIVE_CONTAINER_RUNTIME", "")
			t.Setenv("PATH", t.TempDir())
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newRelayLaunchHarness(t, tt.backend)
			if tt.setup != nil {
				tt.setup(t, h)
			}
			name := "acme-relay"
			if tt.relay != "" {
				name = tt.relay
			}
			_, err := prepareRelayLaunch(context.Background(), RelayLaunchConfig{
				Name: name, Root: h.store, Instance: h.store.InstanceStore("acme-relay"),
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to name %q", err, tt.want)
			}
		})
	}
}

func TestPrepareRelayLaunchRootlessDockerAndSignIn(t *testing.T) {
	h := newRelayLaunchHarness(t, "opencode")
	t.Setenv("HIVE_CONTAINER_RUNTIME", "docker")
	t.Setenv("CONTRIBUTOR_MODE", "")
	t.Setenv(RelayQuotaReserveEnv, "")
	writeRelayTestFile(t, filepath.Join(h.store.dir, "gh", "hosts.yml"), "github.com: {}\n")
	wrapRelayRuntime(t, func(argv []string) (string, bool) {
		return "[name=seccomp name=rootless]", len(argv) > 1 && argv[1] == "info"
	})
	cfg := RelayLaunchConfig{Name: "acme-relay", Root: h.store, Instance: h.store.InstanceStore("acme-relay")}
	plan, err := prepareRelayLaunch(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.rootless || plan.runtime != "docker" {
		t.Errorf("rootless = %v, runtime = %q", plan.rootless, plan.runtime)
	}
	if plan.env.value("CONTRIBUTOR_MODE") != "headless" {
		t.Error("opencode runs headless only")
	}
	instanceHosts := filepath.Join(cfg.Instance.dir, "gh", "hosts.yml")
	if !relayFileExists(instanceHosts) {
		t.Fatal("the gh sign-in did not follow gh-auth.env into the instance")
	}
	if err := os.Remove(filepath.Join(h.store.dir, "gh", "hosts.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRelayLaunch(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if relayFileExists(instanceHosts) {
		t.Error("after a sign-out the instance copy of the gh sign-in must go")
	}
}

func TestLaunchRelayContainerRootlessDocker(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	shortenRelayStartupGrace(t)
	t.Setenv("HIVE_CONTAINER_RUNTIME", "docker")
	writeRelayTestFile(t, filepath.Join(h.home, ".config", "gh", "hosts.yml"), "github.com: {}\n")
	wrapRelayRuntime(t, func(argv []string) (string, bool) {
		return "[name=rootless]", len(argv) > 1 && argv[1] == "info"
	})
	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	chown := h.fake.find("chown")
	if len(chown) != 2 || !contains(chown[0], "1000:1000") || !contains(chown[1], "0:0") {
		t.Errorf("chown calls = %v, want 1000:1000 before the run and 0:0 at cleanup", chown)
	}
	run := h.containerRunCall(t)
	if !hasArgWithSuffix(run, ":/home/dev/.config/hive", "hive-config-stage.") {
		t.Errorf("the config is not a staged copy under rootless docker: %v", run)
	}
	if !hasArgWithSuffix(run, ":/home/dev/.config/gh:ro", "hive-gh-stage.") {
		t.Errorf("the host gh config is not a staged copy under rootless docker: %v", run)
	}
	if !strings.Contains(h.stderr.String(), "Rootless Docker detected") {
		t.Errorf("rootless docker not reported:\n%s", h.stderr.String())
	}
	if left := h.stageDirs(t); len(left) != 0 {
		t.Errorf("staging dirs left behind: %v", left)
	}
}

func TestLaunchRelayContainerSignInAndNonzeroExit(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	shortenRelayStartupGrace(t)
	writeRelayTestFile(t, filepath.Join(h.store.dir, "gh", "hosts.yml"), "github.com: {}\n")
	wrapRelayRuntime(t, func(argv []string) (string, bool) {
		if len(argv) > 3 && argv[1] == "inspect" {
			switch argv[3] {
			case "{{.State.ExitCode}}":
				return "137", true
			case "{{.State.OOMKilled}}":
				return "false", true
			}
		}
		return "", false
	})
	if err := h.launch(t); err != nil {
		t.Fatalf("a container that ran is not a failed launch: %v", err)
	}
	run := h.containerRunCall(t)
	if !hasArgWithSuffix(run, ":/home/dev/.config/hive/gh:ro,Z", "hive-gh-stage.") ||
		!hasArgWithSuffix(run, ":/home/dev/.config/gh:ro,Z", "hive-gh-stage.") {
		t.Errorf("the gh sign-in is not staged over both gh paths: %v", run)
	}
	for _, want := range []string{"exited with code 137", "SIGKILL (exit 137)"} {
		if !strings.Contains(h.stderr.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, h.stderr.String())
		}
	}
}

func TestLaunchRelayContainerAgySavesTheSignInAfterACleanExit(t *testing.T) {
	h := newRelayLaunchHarness(t, "agy")
	shortenRelayStartupGrace(t)
	t.Setenv("HIVE_AGY_PERSIST_AUTH", "1")
	t.Setenv("XDG_DATA_HOME", "")
	wrapRelayRuntime(t, func(argv []string) (string, bool) {
		return "0", len(argv) > 3 && argv[1] == "inspect" && argv[3] == "{{.State.ExitCode}}"
	})
	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	if sync := h.fake.find("--sync-back"); len(sync) != 1 || !contains(sync[0], "/usr/local/bin/agy-backend.js") {
		t.Errorf("agy --sync-back calls = %v, want one after the clean exit (#23818)", sync)
	}
}

func TestLaunchRelayContainerClaudeRestageOff(t *testing.T) {
	h := newRelayLaunchHarness(t, "claude")
	shortenRelayStartupGrace(t)
	t.Setenv("HIVE_CLAUDE_RESTAGE_SECONDS", "0")
	t.Setenv("ANTHROPIC_API_KEY", "")
	writeRelayTestFile(t, filepath.Join(h.home, ".claude", ".credentials.json"),
		`{"claudeAiOauth":{"accessToken":"host-token","refreshToken":"secret","expiresAt":9999999999999}}`)
	if err := h.launch(t); err != nil {
		t.Fatalf("launch: %v\n%s", err, h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "Re-stage: off (HIVE_CLAUDE_RESTAGE_SECONDS)") {
		t.Errorf("the disabled re-stage was not reported:\n%s", h.stderr.String())
	}
}

func TestLaunchRelayContainerAdmissionRefusalStartsNothing(t *testing.T) {
	h := newRelayLaunchHarness(t, "codex")
	prev := relayRuntimeRunCommand
	relayRuntimeRunCommand = func(ctx context.Context, env []string, stdout, stderr io.Writer, argv ...string) error {
		if contains(argv, "--check-admission") {
			_, _ = io.WriteString(stdout, "model refused by the hub")
			return errors.New("exit status 1")
		}
		return prev(ctx, env, stdout, stderr, argv...)
	}
	t.Cleanup(func() { relayRuntimeRunCommand = prev })
	err := h.launch(t)
	if err == nil || !strings.Contains(err.Error(), "admission check") {
		t.Fatalf("err = %v, want the admission refusal", err)
	}
	if h.fake.find("-d") != nil {
		t.Error("no container may start after an admission refusal")
	}
}
