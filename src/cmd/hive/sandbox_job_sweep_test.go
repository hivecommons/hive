package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/config"
)

type fakeJobSweeper struct {
	opts  kubejob.SweepOptions
	calls int
	swept []kubejob.SweptJob
	err   error
}

func (f *fakeJobSweeper) SweepOrphans(_ context.Context, opts kubejob.SweepOptions) ([]kubejob.SweptJob, error) {
	f.calls++
	f.opts = opts
	return f.swept, f.err
}

func jobSweepConfig() *config.Config {
	on := true
	return &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{
		AgentSandbox: config.AgentSandboxConfig{Enabled: true, Image: "img"},
		Agents: map[string]config.AgentConfig{
			"reviewer": {Backend: "claude", Sandbox: &config.AgentSandboxOverride{Enabled: &on, Runtime: "job", TimeoutS: 7200}},
			"scanner":  {Backend: "claude"},
		},
	}}
}

func TestSandboxJobBootSweepAuditsEachReap(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	sw := &fakeJobSweeper{swept: []kubejob.SweptJob{{Name: "hive-kick-reviewer-1", Agent: "hive-reviewer-sandbox", Age: 11 * 24 * time.Hour, Reason: kubejob.SweepReasonPendingPastDeadline}}}
	var audits []string
	audit := func(user, action, detail, agent string) {
		audits = append(audits, user+"|"+action+"|"+agent+"|"+detail)
	}
	cfg := jobSweepConfig()
	n := runSandboxJobBootSweep(context.Background(), sandboxJobSweepMaxAge(cfg), []string{"reviewer", "scanner"}, nil, sw, audit, logger)
	if n != 1 || sw.calls != 1 {
		t.Fatalf("reaped = %d, calls = %d", n, sw.calls)
	}
	if sw.opts.MaxAge != 2*time.Hour {
		t.Fatalf("MaxAge = %s, want the longest Job-runtime kick timeout", sw.opts.MaxAge)
	}
	if len(audits) != 1 || !strings.Contains(audits[0], "hive|sandbox_job_reaped|hive-reviewer-sandbox|job=hive-kick-reviewer-1") {
		t.Fatalf("audits = %v", audits)
	}
	if !strings.Contains(logBuf.String(), "reaped orphaned sandbox job") {
		t.Fatalf("reap not logged: %s", logBuf.String())
	}
	if sw.opts.Live == nil || sw.opts.Live("hive-reviewer-sandbox") {
		t.Fatal("with no runtime, no Job is live")
	}
}

func TestSandboxJobBootSweepStartsOnlyWithJobRuntime(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{}
	cfg.Agents = map[string]config.AgentConfig{"scanner": {Backend: "claude"}}
	if startSandboxJobBootSweep(context.Background(), cfg, nil, nil, quiet) {
		t.Fatal("sweep started with no Job runtime configured")
	}
	if startSandboxJobBootSweep(context.Background(), nil, nil, nil, quiet) {
		t.Fatal("nil config must not sweep")
	}
	sw := &fakeJobSweeper{}
	done := make(chan struct{})
	prev := newSandboxJobSweeper
	newSandboxJobSweeper = func(ns string) sandboxJobSweeper { return sw }
	t.Cleanup(func() { newSandboxJobSweeper = prev })
	audit := func(string, string, string, string) {}
	if !startSandboxJobBootSweep(context.Background(), jobSweepConfig(), nil, audit, slog.New(slog.NewTextHandler(&signalWriter{done: done}, nil))) {
		t.Fatal("sweep did not start with a Job runtime configured")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("background sweep never finished")
	}
	if sw.calls != 1 || sw.opts.MaxAge != 2*time.Hour {
		t.Fatalf("sweep calls = %d, MaxAge = %s", sw.calls, sw.opts.MaxAge)
	}

	// A nil sweeper falls back to the factory.
	sw2 := &fakeJobSweeper{}
	newSandboxJobSweeper = func(ns string) sandboxJobSweeper { return sw2 }
	runSandboxJobBootSweep(context.Background(), time.Hour, nil, nil, nil, nil, quiet)
	if sw2.calls != 1 {
		t.Fatal("nil sweeper did not use the factory")
	}
}

// signalWriter closes done on the first write: the background sweep's
// completion log line.
type signalWriter struct {
	once sync.Once
	done chan struct{}
}

func (w *signalWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "sandbox job boot sweep") {
		w.once.Do(func() { close(w.done) })
	}
	return len(p), nil
}

func TestSandboxJobBootSweepLogsError(t *testing.T) {
	var logBuf bytes.Buffer
	sw := &fakeJobSweeper{err: errors.New("jobs.batch is forbidden")}
	cfg := &config.Config{}
	cfg.AgentSandbox = config.AgentSandboxConfig{Runtime: "job"}
	if !sandboxJobRuntimeConfigured(cfg) {
		t.Fatal("a global job runtime must count as configured")
	}
	runSandboxJobBootSweep(context.Background(), sandboxJobSweepMaxAge(cfg), nil, nil, sw, nil, slog.New(slog.NewTextHandler(&logBuf, nil)))
	if !strings.Contains(logBuf.String(), "sandbox job boot sweep incomplete") {
		t.Fatalf("error not logged: %s", logBuf.String())
	}
	if sw.opts.MaxAge != kubejob.DefaultKickTimeout {
		t.Fatalf("MaxAge = %s, want default", sw.opts.MaxAge)
	}
}

func TestSandboxJobLiveChecksRunningAgents(t *testing.T) {
	cfg := jobSweepConfig()
	rt := cruxtest.NewRuntime(cfg.Agents, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), crux.ProjectContext{})
	live := sandboxJobLive([]string{"reviewer", "scanner"}, rt)
	// Freshly built agents are stopped, so nothing is live.
	if live("hive-reviewer-sandbox") {
		t.Fatal("a stopped agent's Job must not count as live")
	}
	if live("crux-run-abc") {
		t.Fatal("a label matching no agent must not count as live")
	}
}

// TestSandboxJobNamespaceReachesTheBootChecks (#27248): with
// agent_sandbox.job.namespace set, the boot sweep and the admission checks
// build their launchers for that namespace, so they sweep and probe where the
// Jobs run, not where hive's own pod does.
func TestSandboxJobNamespaceReachesTheBootChecks(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	var sweepNS, jobNS, copyNS string
	prevSweep, prevJob, prevCopy := newSandboxJobSweeper, newJobAdmissionVerifier, newCopyAdmissionVerifier
	t.Cleanup(func() {
		newSandboxJobSweeper, newJobAdmissionVerifier, newCopyAdmissionVerifier = prevSweep, prevJob, prevCopy
	})
	newSandboxJobSweeper = func(ns string) sandboxJobSweeper { sweepNS = ns; return &fakeJobSweeper{} }
	newJobAdmissionVerifier = func(ns string) jobAdmissionVerifier { jobNS = ns; return &fakeJobAdmissionVerifier{} }
	newCopyAdmissionVerifier = func(ns string) copyAdmissionVerifier {
		copyNS = ns
		return &fakeCopyAdmissionVerifier{calls: make(chan struct{}, 1)}
	}

	cfg := jobSweepConfig()
	cfg.AgentSandbox.Job = &config.SandboxJobConfig{Namespace: "hive-jobs"}
	startSandboxJobBootSweep(context.Background(), cfg, nil, nil, quiet)
	startSandboxJobAdmissionCheck(context.Background(), cfg, &fakeJobAdmissionAlerts{}, quiet)
	for _, ns := range []string{sweepNS, jobNS} {
		if ns != "hive-jobs" {
			t.Fatalf("boot check namespace = %q, want hive-jobs", ns)
		}
	}
	// The copy check runs only for a copy-transport agent, and not at all
	// before one is configured.
	if startSandboxCopyAdmissionCheck(context.Background(), cfg, quiet) {
		t.Fatal("the copy check must not run before a copy-transport agent exists")
	}
	if copyNS != "" {
		t.Fatalf("copy check namespace = %q, want none before a copy agent exists", copyNS)
	}
	reviewer := cfg.Agents["reviewer"]
	reviewer.Sandbox.Job = &config.SandboxJobConfig{WorkspaceTransport: "copy"}
	cfg.Agents["reviewer"] = reviewer
	startSandboxCopyAdmissionCheck(context.Background(), cfg, quiet)
	if copyNS != "hive-jobs" {
		t.Fatalf("copy check namespace = %q, want hive-jobs", copyNS)
	}
}

type fakeCopyAdmissionVerifier struct {
	err   error
	calls chan struct{}
}

func (f *fakeCopyAdmissionVerifier) VerifyCopyAdmission(context.Context) error {
	f.calls <- struct{}{}
	return f.err
}

// lockedBuffer is a bytes.Buffer safe to write from the background check
// while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestSandboxCopyAdmissionCheckRunsOnlyForTheCopyTransport (#19971): the
// boot check probes only when a Job-runtime agent uses the copy transport,
// and a refusal is logged at ERROR.
func TestSandboxCopyAdmissionCheckRunsOnlyForTheCopyTransport(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	v := &fakeCopyAdmissionVerifier{calls: make(chan struct{}, 1), err: errors.New("kubejob: workspace_transport: copy is refused: probe admitted")}
	prev := newCopyAdmissionVerifier
	newCopyAdmissionVerifier = func(ns string) copyAdmissionVerifier { return v }
	t.Cleanup(func() { newCopyAdmissionVerifier = prev })

	if startSandboxCopyAdmissionCheck(context.Background(), nil, quiet) {
		t.Fatal("nil config must not probe")
	}
	if startSandboxCopyAdmissionCheck(context.Background(), jobSweepConfig(), quiet) {
		t.Fatal("the claim transport must not probe")
	}

	cfg := jobSweepConfig()
	reviewer := cfg.Agents["reviewer"]
	override := *reviewer.Sandbox
	override.Job = &config.SandboxJobConfig{WorkspaceTransport: "copy"}
	reviewer.Sandbox = &override
	cfg.Agents["reviewer"] = reviewer
	var logBuf lockedBuffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	if !startSandboxCopyAdmissionCheck(context.Background(), cfg, logger) {
		t.Fatal("the copy transport must probe at boot")
	}
	select {
	case <-v.calls:
	case <-time.After(10 * time.Second):
		t.Fatal("the boot admission check never ran")
	}
	testutil.Eventually(t, 10*time.Second, func() bool {
		return strings.Contains(logBuf.String(), "level=ERROR")
	}, "refusal never logged at ERROR")
	if got := logBuf.String(); !strings.Contains(got, "level=ERROR") || !strings.Contains(got, "probe admitted") {
		t.Fatalf("refusal not logged at ERROR: %s", got)
	}
}

// fakeJobAdmissionVerifier fails its first len(errs) checks, then passes.
type fakeJobAdmissionVerifier struct {
	mu   sync.Mutex
	errs []error
}

func (f *fakeJobAdmissionVerifier) VerifyJobAdmission(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.errs) == 0 {
		return nil
	}
	err := f.errs[0]
	f.errs = f.errs[1:]
	return err
}

// fakeJobAdmissionAlerts records the alerts as "add:<severity>" and "clear".
type fakeJobAdmissionAlerts struct {
	mu     sync.Mutex
	events []string
}

func (f *fakeJobAdmissionAlerts) AddSystemAlert(id, severity, _ string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "add:"+severity+":"+id)
}

func (f *fakeJobAdmissionAlerts) ClearSystemAlert(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "clear:"+id)
}

func (f *fakeJobAdmissionAlerts) String() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.events, " ")
}

// TestSandboxJobAdmissionCheckAtBoot (#27248): the boot check runs only with
// the Job runtime configured. It reports a missing policy in the log and on
// the dashboard, as a warning by default and as an error when an agent sets
// admission_policy: require, and clears the alert once the policy is enforced.
func TestSandboxJobAdmissionCheckAtBoot(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	prev, prevRecheck := newJobAdmissionVerifier, sandboxJobAdmissionRecheck
	t.Cleanup(func() { newJobAdmissionVerifier, sandboxJobAdmissionRecheck = prev, prevRecheck })
	sandboxJobAdmissionRecheck = time.Millisecond
	newJobAdmissionVerifier = func(ns string) jobAdmissionVerifier { return &fakeJobAdmissionVerifier{} }
	if startSandboxJobAdmissionCheck(t.Context(), nil, &fakeJobAdmissionAlerts{}, quiet) {
		t.Fatal("nil config must not probe")
	}
	noJobs := &config.Config{}
	noJobs.Agents = map[string]config.AgentConfig{"scanner": {Backend: "claude"}}
	if startSandboxJobAdmissionCheck(t.Context(), noJobs, &fakeJobAdmissionAlerts{}, quiet) {
		t.Fatal("a hive with no Job-runtime agent must not probe")
	}

	require := jobSweepConfig()
	require.AgentSandbox.Job = &config.SandboxJobConfig{AdmissionPolicy: "require"}
	globalOnly := &config.Config{}
	globalOnly.AgentSandbox.Runtime = "job"
	globalRequire := &config.Config{}
	globalRequire.AgentSandbox.Runtime = "job"
	globalRequire.AgentSandbox.Job = &config.SandboxJobConfig{AdmissionPolicy: "require"}
	missing := []error{errors.New("probe admitted"), errors.New("probe admitted")}
	const id = sandboxJobAdmissionAlertID
	for _, tc := range []struct {
		name       string
		cfg        *config.Config
		errs       []error
		wantLog    string
		wantAlerts string
	}{
		{"enforced", jobSweepConfig(), nil, "level=INFO", ""},
		{"missing", jobSweepConfig(), missing, "level=WARN", "add:warning:" + id + " clear:" + id},
		{"missing, required", require, missing, "level=ERROR", "add:error:" + id + " clear:" + id},
		{"missing, no Job agent yet", globalOnly, missing, "level=WARN", "add:warning:" + id + " clear:" + id},
		{"missing, no Job agent yet, required", globalRequire, missing, "level=ERROR", "add:error:" + id + " clear:" + id},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifier := &fakeJobAdmissionVerifier{errs: tc.errs}
			newJobAdmissionVerifier = func(ns string) jobAdmissionVerifier { return verifier }
			var logBuf lockedBuffer
			alerts := &fakeJobAdmissionAlerts{}
			if !startSandboxJobAdmissionCheck(t.Context(), tc.cfg, alerts, slog.New(slog.NewTextHandler(&logBuf, nil))) {
				t.Fatal("the Job runtime must probe at boot")
			}
			testutil.Eventually(t, 10*time.Second, func() bool {
				return strings.Contains(logBuf.String(), "policy is enforced")
			}, "boot check never saw the policy enforced")
			if !strings.Contains(logBuf.String(), tc.wantLog) {
				t.Errorf("log = %q, want %s", logBuf.String(), tc.wantLog)
			}
			if got := alerts.String(); got != tc.wantAlerts {
				t.Errorf("alerts = %q, want %q", got, tc.wantAlerts)
			}
		})
	}
}
