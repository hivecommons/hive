package tokens

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func readCCUsageFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "ccusage", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestParseCCUsageSessions_ClaudeShape pins the focused `ccusage claude
// session --json` shape of the pinned release: session ID, project path,
// model names, token counts and cost. A ccusage upgrade that moves or drops
// any of them fails here before it can change metering.
func TestParseCCUsageSessions_ClaudeShape(t *testing.T) {
	got, err := parseCCUsageSessions(readCCUsageFixture(t, "claude-session-20.0.20.json"), "claude")
	if err != nil {
		t.Fatal(err)
	}
	want := []ccusageSession{
		{
			SessionID:     "sess-beta-1",
			ProjectPath:   "-data-agents-scanner",
			FirstActivity: time.Date(2025, 12, 31, 23, 50, 0, 0, time.UTC).UnixMilli(),
			LastActivity:  time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC).UnixMilli(),
			TotalCost:     0.5676065,
			Models: []ccusageModelUsage{
				{Model: "claude-sonnet-4-20250514", Input: 1453, Output: 454, CacheRead: 9000, CacheCreate: 50},
				{Model: "claude-opus-4-20250514", Input: 900, Output: 400, CacheRead: 7000, CacheCreate: 200},
			},
		},
		{
			SessionID:     "sess-alpha-1",
			ProjectPath:   "-Users-dev-alpha",
			FirstActivity: time.Date(2026, 1, 3, 8, 0, 0, 0, time.UTC).UnixMilli(),
			LastActivity:  time.Date(2026, 1, 3, 8, 5, 0, 0, time.UTC).UnixMilli(),
			TotalCost:     0.00016,
			Models: []ccusageModelUsage{
				{Model: "claude-haiku-4-5-20251001", Input: 50, Output: 20, CacheRead: 100},
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed sessions:\n got %+v\nwant %+v", got, want)
	}
}

func TestParseCCUsageSessions_UnifiedShape(t *testing.T) {
	got, err := parseCCUsageSessions(readCCUsageFixture(t, "unified-session-20.0.20.json"), "copilot")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].SessionID != "copilot-sess-1" || got[0].ProjectPath != "/data/agents/reviewer/work" {
		t.Fatalf("unified session: %+v", got)
	}
	if got[0].LastActivity != time.Date(2026, 4, 21, 12, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("lastActivity from metadata: %d", got[0].LastActivity)
	}
	// A unified row for another agent in a focused report is a failure, not
	// usage to attribute to the wrong backend.
	if _, err := parseCCUsageSessions(readCCUsageFixture(t, "unified-session-20.0.20.json"), "claude"); err == nil {
		t.Fatal("copilot row accepted in a claude report")
	}
}

// TestParseCCUsageSessions_ShapeViolations removes or corrupts each required
// field: every case must fail the whole report rather than read as zero.
func TestParseCCUsageSessions_ShapeViolations(t *testing.T) {
	base := string(readCCUsageFixture(t, "claude-session-20.0.20.json"))
	cases := map[string]string{
		"session id":     strings.Replace(base, `"sessionId": "sess-beta-1"`, `"sessionId": ""`, 1),
		"input tokens":   strings.Replace(base, `"inputTokens": 2353,`, ``, 1),
		"cache read":     strings.Replace(base, `"cacheReadTokens": 16000,`, ``, 1),
		"total tokens":   strings.Replace(base, `"totalTokens": 19457`, `"other": 1`, 1),
		"total cost":     strings.Replace(base, `"totalCost": 0.5676065,`, ``, 1),
		"model name":     strings.Replace(base, `"modelName": "claude-sonnet-4-20250514",`, ``, 1),
		"model cost":     strings.Replace(base, `"cost": 0.5098565,`, ``, 1),
		"model output":   strings.Replace(base, `"outputTokens": 454,`, ``, 1),
		"negative count": strings.Replace(base, `"inputTokens": 1453`, `"inputTokens": -1`, 1),
		"bad timestamp":  strings.Replace(base, `"2026-01-02T10:00:00.000Z"`, `"yesterday"`, 1),
		"duplicate id":   strings.Replace(base, `"sess-alpha-1"`, `"sess-beta-1"`, 1),
		"renamed array":  strings.Replace(base, `"sessions":`, `"rows":`, 1),
		"not json":       base[:len(base)/2],
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			if doc == base {
				t.Fatal("case did not change the fixture")
			}
			if got, err := parseCCUsageSessions([]byte(doc), "claude"); err == nil {
				t.Fatalf("accepted: %+v", got)
			}
		})
	}
	// An empty report is valid: no usage, not a failure.
	if got, err := parseCCUsageSessions([]byte(`{"sessions": [], "totals": null}`), "claude"); err != nil || len(got) != 0 {
		t.Fatalf("empty report: %v %v", got, err)
	}
}

func TestCCUsageProjectAgent(t *testing.T) {
	for path, want := range map[string]string{
		"-data-agents-scanner":       "scanner",
		"-data-agents-guide-work":    "guide",
		"/data/agents/reviewer/work": "reviewer",
		"/data/agents/reviewer-2/x":  "reviewer-2",
		"-Users-dev-alpha":           "unknown",
		"":                           "unknown",
	} {
		if got := (ccusageAttribution{}).agent(path); got != want {
			t.Errorf("agent(%q) = %q, want %q", path, got, want)
		}
	}
}

type fakeCCUsage struct {
	calls   [][]string
	envs    [][]string
	version string
	report  []byte
	err     error
}

func (f *fakeCCUsage) run(_ context.Context, path string, args, env []string, _ int) ([]byte, error) {
	f.calls = append(f.calls, append([]string{path}, args...))
	f.envs = append(f.envs, env)
	if len(args) == 1 && args[0] == "--version" {
		return []byte(f.version + "\n"), nil
	}
	return f.report, f.err
}

func newTestCCUsageSource(t *testing.T, backend string, fake *fakeCCUsage) *ccusageSource {
	t.Helper()
	src, err := NewCCUsageSource(backend, "/usr/local/bin/ccusage", "20.0.20", []string{"HOME=/data/home"})
	if err != nil {
		t.Fatal(err)
	}
	s := src.(*ccusageSource)
	s.run = fake.run
	s.now = func() time.Time { return testCCUsageNow }
	return s
}

// testCCUsageNow is the clock the test sources run at; the scanners' 30-day
// window opens on testCCUsageSince.
var testCCUsageNow = time.Date(2026, 12, 28, 9, 30, 0, 0, time.UTC)

const testCCUsageSince = "20261128"

// testCCUsageEnv is what the binary must receive for the test sources'
// HOME-only env: that env plus the fixed interpreter search path.
var testCCUsageEnv = []string{"HOME=/data/home", "PATH=/usr/local/bin:" + ccusageSystemPath}

func TestCCUsageSource_ScanAttributesAndAggregates(t *testing.T) {
	fake := &fakeCCUsage{version: "20.0.20", report: readCCUsageFixture(t, "claude-session-20.0.20.json")}
	src := newTestCCUsageSource(t, "claude", fake)
	if src.Name() != "claude" {
		t.Fatalf("Name() = %q", src.Name())
	}
	agg, err := src.Scan()
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := [][]string{
		{"/usr/local/bin/ccusage", "--version"},
		{"/usr/local/bin/ccusage", "claude", "session", "--json", "--offline", "--since", testCCUsageSince},
	}
	if !reflect.DeepEqual(fake.calls, wantCalls) {
		t.Fatalf("calls = %q, want %q", fake.calls, wantCalls)
	}
	// Both the version check and the report get the fixed PATH: without one
	// the `#!/usr/bin/env node` launcher cannot find its interpreter.
	if len(fake.envs) != len(wantCalls) {
		t.Fatalf("envs = %q", fake.envs)
	}
	for _, env := range fake.envs {
		if !reflect.DeepEqual(env, testCCUsageEnv) {
			t.Fatalf("env = %q, want %q", env, testCCUsageEnv)
		}
	}
	// The multi-model session splits per model; totals are the sum of the
	// four counts, as the Hive scanners compute them.
	if agg.SessionCount != 3 {
		t.Fatalf("SessionCount = %d, want 3: %+v", agg.SessionCount, agg.Sessions)
	}
	if agg.TotalTokens != 19457+170 {
		t.Fatalf("TotalTokens = %d", agg.TotalTokens)
	}
	if agg.ByAgent["scanner"] != 19457 || agg.ByAgent["unknown"] != 170 {
		t.Fatalf("ByAgent = %v", agg.ByAgent)
	}
	if agg.ByModel["claude-opus-4-20250514"] != 900+400+7000+200 {
		t.Fatalf("ByModel = %v", agg.ByModel)
	}
	ids := map[string]bool{}
	for _, s := range agg.Sessions {
		ids[s.SessionID] = true
		if s.Backend != "claude" {
			t.Fatalf("session %q backend %q", s.SessionID, s.Backend)
		}
	}
	for _, id := range []string{"sess-beta-1/claude-sonnet-4-20250514", "sess-beta-1/claude-opus-4-20250514", "sess-alpha-1"} {
		if !ids[id] {
			t.Fatalf("missing session %q in %v", id, ids)
		}
	}

	// The version check runs once per source.
	if _, err := src.Scan(); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 3 {
		t.Fatalf("second scan re-ran the version check: %q", fake.calls)
	}
}

func TestCCUsageSource_Failures(t *testing.T) {
	t.Run("version mismatch", func(t *testing.T) {
		fake := &fakeCCUsage{version: "ccusage 20.1.4", report: readCCUsageFixture(t, "claude-session-20.0.20.json")}
		if _, err := newTestCCUsageSource(t, "claude", fake).Scan(); err == nil || !strings.Contains(err.Error(), "pinned") {
			t.Fatalf("err = %v", err)
		}
		if len(fake.calls) != 1 {
			t.Fatalf("report ran despite the version mismatch: %q", fake.calls)
		}
	})
	t.Run("run error", func(t *testing.T) {
		fake := &fakeCCUsage{version: "v20.0.20", err: errors.New("exit status 1")}
		if _, err := newTestCCUsageSource(t, "claude", fake).Scan(); err == nil {
			t.Fatal("run error accepted")
		}
	})
	t.Run("parse error", func(t *testing.T) {
		fake := &fakeCCUsage{version: "20.0.20", report: []byte(`{"sessions": [{"sessionId": "x"}]}`)}
		if agg, err := newTestCCUsageSource(t, "claude", fake).Scan(); err == nil || agg != nil {
			t.Fatalf("partial report accepted: %+v %v", agg, err)
		}
	})
}

func TestNewCCUsageSource_Refuses(t *testing.T) {
	if _, err := NewCCUsageSource("bob", "/usr/local/bin/ccusage", "20.0.20", nil); err == nil {
		t.Fatal("bob has no ccusage adapter")
	}
	if _, err := NewCCUsageSource("claude", "ccusage", "20.0.20", nil); err == nil {
		t.Fatal("relative path accepted")
	}
	if _, err := NewCCUsageSource("claude", "/usr/local/bin/ccusage", " ", nil); err == nil {
		t.Fatal("missing version accepted")
	}
	src, err := NewCCUsageSource("claude", "/usr/local/bin/ccusage", "20.0.20", nil)
	if err != nil {
		t.Fatal(err)
	}
	env := src.(*ccusageSource).env
	if len(env) != 2 || !strings.HasPrefix(env[0], "HOME=") || env[1] != "NO_COLOR=1" {
		t.Fatalf("default env = %q", env)
	}
}

// TestCCUsageExecEnv pins the interpreter search path. The bundled ccusage is
// an npm `#!/usr/bin/env node` launcher, and the source's environment is
// explicit, so an env with no PATH left env(1) to its built-in /bin:/usr/bin
// default: node lives in /usr/local/bin in the image, and every parallel run
// failed with "env: 'node': No such file or directory" (#26111).
func TestCCUsageExecEnv(t *testing.T) {
	got := ccusageExecEnv([]string{"HOME=/data/home", "NO_COLOR=1"}, "/opt/tools/bin/ccusage")
	want := []string{"HOME=/data/home", "NO_COLOR=1", "PATH=/opt/tools/bin:" + ccusageSystemPath}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("env = %q, want %q", got, want)
	}
	// A caller's own PATH is kept as is, and the input is never modified.
	own := []string{"PATH=/custom", "HOME=/h"}
	if got := ccusageExecEnv(own, "/usr/local/bin/ccusage"); !reflect.DeepEqual(got, []string{"PATH=/custom", "HOME=/h"}) {
		t.Fatalf("own PATH replaced: %q", got)
	}
	base := make([]string, 1, 4)
	base[0] = "HOME=/h"
	_ = ccusageExecEnv(base, "/usr/local/bin/ccusage")
	if extended := base[:2]; extended[1] != "" {
		t.Fatalf("input env's backing array was written: %q", extended)
	}
	// Nothing is taken from this process's PATH.
	t.Setenv("PATH", "/leaked/from/hive")
	for _, kv := range ccusageExecEnv(nil, "/usr/local/bin/ccusage") {
		if strings.Contains(kv, "/leaked/from/hive") {
			t.Fatalf("process PATH inherited: %q", kv)
		}
	}
}

// TestRunCCUsage_FindsInterpreterThroughExecEnv runs a real `#!/usr/bin/env`
// launcher whose interpreter sits next to it, outside env(1)'s default search
// path: it fails with the bare environment the source used to pass and runs
// with ccusageExecEnv's.
func TestRunCCUsage_FindsInterpreterThroughExecEnv(t *testing.T) {
	if _, err := os.Stat("/usr/bin/env"); err != nil {
		t.Skip("no /usr/bin/env")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	dir := t.TempDir()
	const interpreter = "hive-test-ccusage-interp"
	if err := os.WriteFile(filepath.Join(dir, interpreter), []byte("#!/bin/sh\nprintf '20.0.20'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, "ccusage")
	if err := os.WriteFile(launcher, []byte("#!/usr/bin/env "+interpreter+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	bare := []string{"HOME=" + dir, "NO_COLOR=1"}
	ctx := context.Background()
	if out, err := runCCUsage(ctx, launcher, []string{"--version"}, bare, 64); err == nil {
		t.Fatalf("launcher ran without a PATH (%q): the test no longer reproduces the failure", out)
	}
	out, err := runCCUsage(ctx, launcher, []string{"--version"}, ccusageExecEnv(bare, launcher), 64)
	if err != nil || string(out) != "20.0.20" {
		t.Fatalf("launcher with the fixed PATH: %q %v", out, err)
	}
}

// TestCCUsageSince pins the report window to the scanners' 30-day window, as
// a UTC day.
func TestCCUsageSince(t *testing.T) {
	if maxSessionAgeDays != 30 {
		t.Fatalf("maxSessionAgeDays = %d: update the expected dates below", maxSessionAgeDays)
	}
	for now, want := range map[time.Time]string{
		testCCUsageNow: testCCUsageSince,
		time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC):                          "20261216",
		time.Date(2027, 1, 15, 22, 0, 0, 0, time.FixedZone("west", -5*60*60)): "20261217",
	} {
		if got := ccusageSince(now); got != want {
			t.Errorf("ccusageSince(%s) = %q, want %q", now, got, want)
		}
	}
}

// TestCCUsageSource_Limits proves the configured timeout and output bound
// reach the run, and that zero keeps the defaults.
func TestCCUsageSource_Limits(t *testing.T) {
	fake := &fakeCCUsage{version: "20.0.20", report: readCCUsageFixture(t, "claude-session-20.0.20.json")}
	src := newTestCCUsageSource(t, "claude", fake)
	if src.timeout != DefaultCCUsageTimeout || src.limit != DefaultCCUsageMaxOutput {
		t.Fatalf("defaults = %s / %d", src.timeout, src.limit)
	}
	src.setLimits(0, 0)
	if src.timeout != DefaultCCUsageTimeout || src.limit != DefaultCCUsageMaxOutput {
		t.Fatalf("zero changed the limits: %s / %d", src.timeout, src.limit)
	}
	const wantLimit = 3 << 20
	src.setLimits(7*time.Minute, wantLimit)
	var gotLimit int
	var gotDeadline time.Duration
	src.run = func(ctx context.Context, _ string, args, _ []string, limit int) ([]byte, error) {
		if len(args) == 1 && args[0] == "--version" {
			return []byte("20.0.20\n"), nil
		}
		gotLimit = limit
		if dl, ok := ctx.Deadline(); ok {
			gotDeadline = time.Until(dl)
		}
		return fake.report, nil
	}
	if _, err := src.Scan(); err != nil {
		t.Fatal(err)
	}
	if gotLimit != wantLimit {
		t.Fatalf("output bound at run = %d, want %d", gotLimit, wantLimit)
	}
	if gotDeadline < 6*time.Minute || gotDeadline > 7*time.Minute {
		t.Fatalf("deadline at run = %s, want just under 7m", gotDeadline)
	}
}

func TestCCUsageVersionMatches(t *testing.T) {
	for out, want := range map[string]bool{
		"20.0.20\n":       true,
		"v20.0.20":        true,
		"ccusage 20.0.20": true,
		"20.0.2":          false,
		"20.0.201":        false,
		"ccusage v20.1.4": false,
		"":                false,
	} {
		if got := ccusageVersionMatches([]byte(out), "20.0.20"); got != want {
			t.Errorf("ccusageVersionMatches(%q) = %v, want %v", out, got, want)
		}
	}
}

// TestRunCCUsage_Bounds exercises the real exec path with /bin/sh standing in
// for the binary: oversize output, a non-zero exit and the timeout all fail.
func TestRunCCUsage_Bounds(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	ctx := context.Background()
	out, err := runCCUsage(ctx, "/bin/sh", []string{"-c", "printf ok"}, nil, 16)
	if err != nil || string(out) != "ok" {
		t.Fatalf("ok run: %q %v", out, err)
	}
	if _, err := runCCUsage(ctx, "/bin/sh", []string{"-c", "while :; do printf xxxxxxxx; done"}, nil, 1024); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize output: %v", err)
	}
	if _, err := runCCUsage(ctx, "/bin/sh", []string{"-c", "echo boom >&2; exit 3"}, nil, 1024); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("non-zero exit: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := runCCUsage(short, "/bin/sh", []string{"-c", "sleep 30"}, nil, 1024); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("timeout did not stop the process")
	}
	// The environment is exactly what was passed, and nil means empty:
	// nothing is inherited from the hive process.
	t.Setenv("HIVE_TEST_SECRET", "leaked")
	out, err = runCCUsage(ctx, "/bin/sh", []string{"-c", "printf %s \"${HIVE_TEST_SECRET-unset}\""}, nil, 64)
	if err != nil || string(out) != "unset" {
		t.Fatalf("env leaked: %q %v", out, err)
	}
}
