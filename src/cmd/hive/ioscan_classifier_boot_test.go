package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/scheduler"
)

type fakeClassifierSink struct {
	classifier  ioscan.Classifier
	sets        int
	budget      int
	unavailable func(error)
	blockedKick func(agent string)
}

func (f *fakeClassifierSink) SetClassifier(c ioscan.Classifier, _ ioscan.Thresholds) {
	f.classifier = c
	f.sets++
}

func (f *fakeClassifierSink) SetClassifierBudgetPerEval(n int) { f.budget = n }

func (f *fakeClassifierSink) SetClassifierUnavailableFunc(fn func(error)) { f.unavailable = fn }

func (f *fakeClassifierSink) SetClassifierBlockedKickFunc(fn func(string)) { f.blockedKick = fn }

type fakeClassifierAlerts struct {
	alerts map[string]string
	adds   int
	clears int
}

func (f *fakeClassifierAlerts) AddSystemAlert(id, severity, message string) {
	if f.alerts == nil {
		f.alerts = map[string]string{}
	}
	f.alerts[id] = severity + ": " + message
	f.adds++
}

func (f *fakeClassifierAlerts) ClearSystemAlert(id string) {
	delete(f.alerts, id)
	f.clears++
}

func (f *fakeClassifierAlerts) blocked() (string, bool) {
	msg, ok := f.alerts[ioscanClassifierBlockedAlertID]
	return msg, ok
}

func ioscanBootConfig(level int, backend, failMode string) *config.Config {
	return &config.Config{
		ACMMLevel: &level,
		Ioscan: config.IoscanConfig{Classifier: config.IoscanClassifierConfig{
			Backend:  backend,
			FailMode: failMode,
		}},
	}
}

func ioscanBootLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

var ioscanBootNow = func() time.Time { return time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC) }

// A backend that cannot run tool-less (codex, gemini) is refused with one
// log line. At a fail-closed level the unavailable classifier is installed
// so untrusted text is withheld; at fail-open nothing is installed.
func TestInstallIoscanClassifier_RefusesNonToollessBackend(t *testing.T) {
	for _, backend := range []string{"codex", "gemini"} {
		t.Run(backend+" fail closed", func(t *testing.T) {
			sink := &fakeClassifierSink{}
			logger, logs := ioscanBootLogger()
			installIoscanClassifier(sink, nil, ioscanBootConfig(6, backend, ""), logger, ioscanBootNow)
			if _, ok := sink.classifier.(ioscan.UnavailableClassifier); !ok || sink.sets != 1 {
				t.Fatalf("installed %T (%d sets), want UnavailableClassifier once", sink.classifier, sink.sets)
			}
			if _, err := sink.classifier.Score(context.Background(), "text"); err == nil {
				t.Fatal("unavailable classifier should error")
			}
			if sink.budget != 0 {
				t.Fatalf("refused backend set a CLI budget: %d", sink.budget)
			}
			if n := strings.Count(logs.String(), "\n"); n != 1 || !strings.Contains(logs.String(), "backend refused") || !strings.Contains(logs.String(), "backend="+backend) {
				t.Fatalf("want exactly one refusal line, got %d:\n%s", n, logs.String())
			}
		})
		t.Run(backend+" fail open", func(t *testing.T) {
			sink := &fakeClassifierSink{}
			logger, logs := ioscanBootLogger()
			installIoscanClassifier(sink, nil, ioscanBootConfig(6, backend, "open"), logger, ioscanBootNow)
			if sink.sets != 0 {
				t.Fatalf("fail-open refusal installed %T", sink.classifier)
			}
			if n := strings.Count(logs.String(), "\n"); n != 1 || !strings.Contains(logs.String(), "backend refused") {
				t.Fatalf("want exactly one refusal line, got %d:\n%s", n, logs.String())
			}
		})
	}
}

func TestInstallIoscanClassifier_CLIBackendUsesCLIBudget(t *testing.T) {
	for _, backend := range []string{"claude", "copilot"} {
		sink := &fakeClassifierSink{}
		logger, logs := ioscanBootLogger()
		installIoscanClassifier(sink, nil, ioscanBootConfig(6, backend, ""), logger, ioscanBootNow)
		if sink.sets != 1 {
			t.Fatalf("%s: SetClassifier calls = %d, want 1", backend, sink.sets)
		}
		if _, ok := sink.classifier.(*ioscan.CachedClassifier); !ok {
			t.Fatalf("%s: installed %T, want *ioscan.CachedClassifier", backend, sink.classifier)
		}
		if sink.budget != ioscan.DefaultCLIClassifierBudgetPerEval {
			t.Fatalf("%s: budget = %d, want %d", backend, sink.budget, ioscan.DefaultCLIClassifierBudgetPerEval)
		}
		if !strings.Contains(logs.String(), "backend="+backend) || !strings.Contains(logs.String(), "backend_from_agents=false") || strings.Contains(logs.String(), "refused") {
			t.Fatalf("%s: unexpected boot log:\n%s", backend, logs.String())
		}
	}
	logger, _ := ioscanBootLogger()

	cfg := ioscanBootConfig(6, "claude", "")
	cfg.Ioscan.Classifier.CLIBudgetPerEval = 3
	sink := &fakeClassifierSink{}
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if sink.budget != 3 {
		t.Fatalf("explicit cli_budget_per_eval not used: %d", sink.budget)
	}
}

// An empty backend keeps today's HTTP path: the CLI budget is never set.
func TestInstallIoscanClassifier_EmptyBackendKeepsHTTPPath(t *testing.T) {
	sink := &fakeClassifierSink{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, nil, ioscanBootConfig(6, "", ""), logger, ioscanBootNow)
	if sink.budget != 0 {
		t.Fatalf("HTTP path set a CLI budget: %d", sink.budget)
	}
	if strings.Contains(logs.String(), "backend=") {
		t.Fatalf("HTTP path logged a backend:\n%s", logs.String())
	}
}

func TestInstallIoscanClassifier_DisabledInstallsNothing(t *testing.T) {
	sink := &fakeClassifierSink{}
	alerts := &fakeClassifierAlerts{}
	alerts.AddSystemAlert(ioscanClassifierBlockedAlertID, "error", "stale from an earlier boot")
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, ioscanBootConfig(1, "codex", ""), logger, ioscanBootNow)
	if sink.sets != 0 || logs.Len() != 0 {
		t.Fatalf("classifier off at L1 still acted: sets=%d logs=%q", sink.sets, logs.String())
	}
	if _, ok := alerts.blocked(); ok {
		t.Fatal("classifier off at L1 left a stale blocked-kick alert")
	}
}

// ioscanBootConfigWithAgents is a config with no backend set, no endpoint
// (HIVE_LITELLM_ENDPOINT cleared so the host cannot supply one) and one
// agent per listed backend.
func ioscanBootConfigWithAgents(t *testing.T, level int, backends ...string) *config.Config {
	t.Helper()
	t.Setenv(config.LiteLLMEndpointEnv, "")
	cfg := ioscanBootConfig(level, "", "")
	cfg.Agents = map[string]config.AgentConfig{}
	for i, b := range backends {
		cfg.Agents[fmt.Sprintf("agent-%d", i)] = config.AgentConfig{Backend: b}
	}
	return cfg
}

// With no backend set and no model endpoint, a hive whose agents run on a
// tool-less-capable CLI gets the classifier through that CLI (#14499): the
// most common such backend, ties by name.
func TestIoscanClassifierFallbackBackend(t *testing.T) {
	cases := map[string]struct {
		agents []string
		want   string
	}{
		"no agents":            {nil, ""},
		"only refused":         {[]string{"codex", "gemini", "litellm"}, ""},
		"copilot only":         {[]string{"copilot", "copilot"}, "copilot"},
		"majority wins":        {[]string{"copilot", "claude", "copilot", "codex"}, "copilot"},
		"tie breaks by name":   {[]string{"copilot", "claude"}, "claude"},
		"case and space trim":  {[]string{" Copilot "}, "copilot"},
		"refused do not count": {[]string{"codex", "codex", "codex", "copilot"}, "copilot"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := ioscanClassifierFallbackBackend(ioscanBootConfigWithAgents(t, 6, tc.agents...)); got != tc.want {
				t.Fatalf("fallback = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInstallIoscanClassifier_FallsBackToAgentCLIBackend(t *testing.T) {
	sink := &fakeClassifierSink{}
	alerts := &fakeClassifierAlerts{}
	alerts.AddSystemAlert(ioscanClassifierBlockedAlertID, "error", "stale from an earlier boot")
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, ioscanBootConfigWithAgents(t, 6, "copilot", "copilot", "codex"), logger, ioscanBootNow)
	if _, ok := sink.classifier.(*ioscan.CachedClassifier); !ok || sink.sets != 1 {
		t.Fatalf("installed %T (%d sets), want *ioscan.CachedClassifier once", sink.classifier, sink.sets)
	}
	if sink.budget != ioscan.DefaultCLIClassifierBudgetPerEval {
		t.Fatalf("fallback CLI backend did not set the CLI budget: %d", sink.budget)
	}
	if !strings.Contains(logs.String(), "backend=copilot") || !strings.Contains(logs.String(), "backend_from_agents=true") {
		t.Fatalf("boot log does not say the backend came from the agents:\n%s", logs.String())
	}
	if _, ok := alerts.blocked(); ok {
		t.Fatal("running classifier left the blocked-kick alert up")
	}
}

// An explicit backend or a resolved endpoint wins over the agent fallback.
func TestInstallIoscanClassifier_FallbackYieldsToExplicitConfig(t *testing.T) {
	cfg := ioscanBootConfigWithAgents(t, 6, "copilot")
	cfg.Ioscan.Classifier.Backend = "claude"
	sink := &fakeClassifierSink{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if !strings.Contains(logs.String(), "backend=claude") {
		t.Fatalf("explicit backend overridden:\n%s", logs.String())
	}

	cfg = ioscanBootConfigWithAgents(t, 6, "copilot")
	cfg.Governor.LiteLLM.Endpoint = "http://litellm.example:4000"
	sink = &fakeClassifierSink{}
	logger, logs = ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if sink.budget != ioscan.DefaultEndpointClassifierCallsPerEval || strings.Contains(logs.String(), "backend=") {
		t.Fatalf("resolved endpoint should keep the HTTP path: budget=%d\n%s", sink.budget, logs.String())
	}
}

// An endpoint classifier gets its own per-pass call limit, and
// ioscan.classifier.endpoint_calls_per_eval changes it; the CLI key does
// not (hivecommons/hive#20763).
func TestInstallIoscanClassifier_EndpointCallsPerEval(t *testing.T) {
	cfg := ioscanBootConfig(6, "", "")
	cfg.Governor.LiteLLM.Endpoint = "http://litellm.example:4000"
	cfg.Ioscan.Classifier.CLIBudgetPerEval = 3
	sink := &fakeClassifierSink{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if sink.budget != ioscan.DefaultEndpointClassifierCallsPerEval {
		t.Fatalf("endpoint budget = %d, want %d\n%s", sink.budget, ioscan.DefaultEndpointClassifierCallsPerEval, logs.String())
	}

	cfg.Ioscan.Classifier.EndpointCallsPerEval = 500
	sink = &fakeClassifierSink{}
	logger, logs = ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if sink.budget != 500 || !strings.Contains(logs.String(), "calls_per_eval=500") {
		t.Fatalf("explicit endpoint_calls_per_eval not used: budget=%d\n%s", sink.budget, logs.String())
	}
}

// ioscan.classifier.timeout_s bounds each endpoint request: unset keeps the
// 20s default, and a set value is what the installed classifier waits for
// (hivecommons/hive#20784).
func TestInstallIoscanClassifier_EndpointTimeout(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	cfg := ioscanBootConfig(6, "", "")
	cfg.Governor.LiteLLM.Endpoint = srv.URL
	sink := &fakeClassifierSink{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if want := fmt.Sprintf("timeout_s=%d", ioscan.DefaultClassifierTimeoutSeconds); !strings.Contains(logs.String(), want) {
		t.Fatalf("default timeout not logged as %s:\n%s", want, logs.String())
	}

	cfg.Ioscan.Classifier.TimeoutS = 1
	sink = &fakeClassifierSink{}
	logger, logs = ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if !strings.Contains(logs.String(), "timeout_s=1") {
		t.Fatalf("configured timeout not logged:\n%s", logs.String())
	}
	if sink.classifier == nil {
		t.Fatalf("no classifier installed:\n%s", logs.String())
	}
	start := time.Now()
	_, err := sink.classifier.Score(context.Background(), "text the hung endpoint never scores")
	if got := ioscan.ClassifierErrorReason(err); got != "timeout" {
		t.Fatalf("Score error = %v (reason %q), want a timeout", err, got)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("Score took %v, want about the configured 1s, not the 20s default", elapsed)
	}
}

// ioscanBootConfigWithAgentModels is ioscanBootConfigWithAgents with one
// agent per backend:model pair.
func ioscanBootConfigWithAgentModels(t *testing.T, level int, agents map[string]string) *config.Config {
	t.Helper()
	cfg := ioscanBootConfigWithAgents(t, level)
	for name, bm := range agents {
		backend, model, _ := strings.Cut(bm, ":")
		cfg.Agents[name] = config.AgentConfig{Backend: backend, Model: model}
	}
	return cfg
}

// omp has no default model in the classifier's isolated profile. With
// ioscan.classifier.model empty, boot passes the model most of the hive's
// omp agents run with (ties by name); claude and copilot keep their own
// CLI default and never borrow one.
func TestIoscanClassifierAgentModel(t *testing.T) {
	cases := map[string]struct {
		agents map[string]string
		want   string
	}{
		"no agents":                {nil, ""},
		"omp agents without model": {map[string]string{"a": "omp", "b": "omp"}, ""},
		"other backends ignored":   {map[string]string{"a": "claude:opus", "b": "copilot:gpt-5"}, ""},
		"single omp model":         {map[string]string{"a": "omp:anthropic/claude-sonnet-5", "b": "claude:opus"}, "anthropic/claude-sonnet-5"},
		"majority wins":            {map[string]string{"a": "omp:x/fast", "b": "omp:y/slow", "c": "omp:y/slow"}, "y/slow"},
		"tie breaks by name":       {map[string]string{"a": "omp:y/slow", "b": "omp:x/fast"}, "x/fast"},
		"case and space trim":      {map[string]string{"a": " Omp : x/fast "}, "x/fast"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := ioscanClassifierAgentModel(ioscanBootConfigWithAgentModels(t, 6, tc.agents), "omp"); got != tc.want {
				t.Fatalf("agent model = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInstallIoscanClassifier_OmpTakesModelFromAgents(t *testing.T) {
	// Explicit backend, model borrowed from the omp agents.
	cfg := ioscanBootConfigWithAgentModels(t, 6, map[string]string{"a": "omp:anthropic/claude-sonnet-5"})
	cfg.Ioscan.Classifier.Backend = "omp"
	sink, alerts := &fakeClassifierSink{}, &fakeClassifierAlerts{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, cfg, logger, ioscanBootNow)
	if _, ok := sink.classifier.(*ioscan.CachedClassifier); !ok || sink.sets != 1 {
		t.Fatalf("installed %T (%d sets), want *ioscan.CachedClassifier once", sink.classifier, sink.sets)
	}
	for _, want := range []string{"backend=omp", "model=anthropic/claude-sonnet-5", "model_from_agents=true"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("boot log lacks %s:\n%s", want, logs.String())
		}
	}
	if _, ok := alerts.blocked(); ok {
		t.Fatal("running classifier raised the blocked-kick alert")
	}

	// Backend from the agents too (no endpoint, no backend set).
	cfg = ioscanBootConfigWithAgentModels(t, 6, map[string]string{"a": "omp:x/fast", "b": "omp:x/fast", "c": "copilot:"})
	sink = &fakeClassifierSink{}
	logger, logs = ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	for _, want := range []string{"backend=omp", "backend_from_agents=true", "model=x/fast", "model_from_agents=true"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("boot log lacks %s:\n%s", want, logs.String())
		}
	}

	// An explicit classifier.model wins over the agents' model.
	cfg = ioscanBootConfigWithAgentModels(t, 6, map[string]string{"a": "omp:x/fast"})
	cfg.Ioscan.Classifier.Backend = "omp"
	cfg.Ioscan.Classifier.Model = "y/slow"
	logger, logs = ioscanBootLogger()
	installIoscanClassifier(&fakeClassifierSink{}, nil, cfg, logger, ioscanBootNow)
	if !strings.Contains(logs.String(), "model=y/slow") || !strings.Contains(logs.String(), "model_from_agents=false") {
		t.Errorf("explicit model overridden:\n%s", logs.String())
	}
}

// omp with no model anywhere is refused like a backend that cannot run
// tool-less: one log line naming the fix, the unavailable classifier and
// the blocked-kick alert at fail-closed, nothing installed at fail-open.
func TestInstallIoscanClassifier_OmpWithoutModelIsRefused(t *testing.T) {
	cfg := ioscanBootConfigWithAgentModels(t, 6, map[string]string{"a": "omp"})
	cfg.Ioscan.Classifier.Backend = "omp"
	sink, alerts := &fakeClassifierSink{}, &fakeClassifierAlerts{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, cfg, logger, ioscanBootNow)
	if _, ok := sink.classifier.(ioscan.UnavailableClassifier); !ok || sink.sets != 1 || sink.budget != 0 {
		t.Fatalf("installed %T (%d sets, budget %d), want UnavailableClassifier once with no budget", sink.classifier, sink.sets, sink.budget)
	}
	if n := strings.Count(logs.String(), "\n"); n != 1 {
		t.Fatalf("want exactly one refusal line, got %d:\n%s", n, logs.String())
	}
	for _, want := range []string{"backend refused", "no default model", "backend=omp", "ioscan.classifier.model", "agents.*.model"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("refusal log lacks %q:\n%s", want, logs.String())
		}
	}
	if msg, ok := alerts.blocked(); !ok || !strings.Contains(msg, "ioscan.classifier.model") {
		t.Fatalf("blocked-kick alert missing or silent about the model: %v", alerts.alerts)
	}

	cfg.Ioscan.Classifier.FailMode = "open"
	sink, alerts = &fakeClassifierSink{}, &fakeClassifierAlerts{}
	alerts.AddSystemAlert(ioscanClassifierBlockedAlertID, "error", "stale")
	logger, logs = ioscanBootLogger()
	installIoscanClassifier(sink, alerts, cfg, logger, ioscanBootNow)
	if sink.sets != 0 {
		t.Fatalf("fail-open refusal installed %T", sink.classifier)
	}
	if _, ok := alerts.blocked(); ok {
		t.Fatal("fail-open refusal kept the stale blocked-kick alert")
	}
	if !strings.Contains(logs.String(), "no default model") {
		t.Fatalf("fail-open refusal not logged:\n%s", logs.String())
	}
}

// A required classifier that cannot run raises one persistent dashboard
// alert naming the fixes; a fail-open hive gets no alert.
func TestInstallIoscanClassifier_RequiredButUnavailableRaisesAlert(t *testing.T) {
	sink := &fakeClassifierSink{}
	alerts := &fakeClassifierAlerts{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, ioscanBootConfigWithAgents(t, 6, "codex"), logger, ioscanBootNow)
	if _, ok := sink.classifier.(ioscan.UnavailableClassifier); !ok {
		t.Fatalf("installed %T, want UnavailableClassifier", sink.classifier)
	}
	msg, ok := alerts.blocked()
	if !ok || alerts.adds != 1 {
		t.Fatalf("blocked-kick alert not raised exactly once: adds=%d alerts=%v", alerts.adds, alerts.alerts)
	}
	for _, want := range []string{"error: ", "ACMM L6", "withheld", "ioscan.classifier.backend", "claude, copilot", "fail_mode: open", "governor.litellm",
		"Settings → Security → Input Defense", "Settings → Model Gateways", "Tried: no model endpoint"} {
		if !strings.Contains(msg, want) {
			t.Errorf("alert %q lacks %q", msg, want)
		}
	}
	if !strings.Contains(logs.String(), "kicks carrying it are blocked") {
		t.Errorf("boot log does not say kicks are blocked:\n%s", logs.String())
	}

	// A refused explicit backend at fail-closed raises the same alert.
	sink, alerts = &fakeClassifierSink{}, &fakeClassifierAlerts{}
	installIoscanClassifier(sink, alerts, ioscanBootConfig(6, "codex", ""), logger, ioscanBootNow)
	if msg, ok := alerts.blocked(); !ok || !strings.Contains(msg, "codex") || !strings.Contains(msg, "Tried: the codex CLI set in ioscan.classifier.backend") {
		t.Fatalf("refused backend did not raise the blocked-kick alert naming what was tried: %v", alerts.alerts)
	}

	// Fail-open: no alert, and a stale one is cleared.
	sink, alerts = &fakeClassifierSink{}, &fakeClassifierAlerts{}
	alerts.AddSystemAlert(ioscanClassifierBlockedAlertID, "error", "stale")
	installIoscanClassifier(sink, alerts, ioscanBootConfig(6, "", "open"), logger, ioscanBootNow)
	if _, ok := alerts.blocked(); ok || sink.sets != 0 {
		t.Fatalf("fail-open raised or kept the blocked-kick alert: %v sets=%d", alerts.alerts, sink.sets)
	}

	// No dashboard: nothing panics.
	installIoscanClassifier(&fakeClassifierSink{}, nil, ioscanBootConfigWithAgents(t, 6, "codex"), logger, ioscanBootNow)
}

func TestInstallIoscanClassifier_RuntimeUnavailableAlert(t *testing.T) {
	sink := &fakeClassifierSink{}
	alerts := &fakeClassifierAlerts{}
	logger, _ := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, ioscanBootConfig(6, "copilot", ""), logger, ioscanBootNow)
	if _, ok := alerts.blocked(); ok {
		t.Fatal("unexpected alert before runtime failure")
	}
	sink.unavailable(fmt.Errorf("authentication failed"))
	msg, ok := alerts.blocked()
	if !ok || !strings.Contains(msg, "authentication failed") {
		t.Fatalf("runtime alert = %q, present = %v", msg, ok)
	}
	sink.unavailable(nil)
	if _, ok := alerts.blocked(); ok {
		t.Fatal("runtime alert remains after successful score")
	}
}

// The blocked-kick alert names the agents whose kicks were withheld while the
// classifier was failing, once each, sorted and bounded, and links the
// Settings that fix it: exact fields by their #settings/<key> anchor (#20519),
// with a warning that the reviewer endpoint also starts the trajectory lane,
// and the Model Gateways tab (#20523). A successful score forgets the names.
func TestInstallIoscanClassifier_AlertNamesBlockedAgentsAndLinksSettings(t *testing.T) {
	sink := &fakeClassifierSink{}
	alerts := &fakeClassifierAlerts{}
	logger, _ := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, ioscanBootConfig(6, "copilot", ""), logger, ioscanBootNow)
	if sink.blockedKick == nil {
		t.Fatal("install did not attach a blocked-kick callback to the scheduler")
	}

	// A blocked kick before any error is remembered but raises nothing.
	sink.blockedKick("scanner")
	if _, ok := alerts.blocked(); ok {
		t.Fatal("blocked kick with no classifier error raised the alert")
	}
	sink.unavailable(fmt.Errorf("authentication failed"))
	sink.blockedKick("reviewer")
	sink.blockedKick("reviewer")
	sink.blockedKick(" ")
	msg, ok := alerts.blocked()
	if !ok {
		t.Fatal("alert not raised")
	}
	for _, want := range []string{
		"Kicks withheld so far for: reviewer, scanner.",
		"[Classifier backend](#settings/ioscan.classifier.backend)",
		"[Model Gateways](#config/governor/Model%20Gateways)",
		"[Reviewer endpoint](#settings/governor.trajectory.endpoint)",
		"also turns on the trajectory review lane",
		"pauses an agent that drifts",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("alert %q lacks %q", msg, want)
		}
	}
	addsBefore := alerts.adds
	sink.blockedKick("scanner")
	if alerts.adds != addsBefore {
		t.Fatalf("a repeated agent re-raised the alert: adds %d -> %d", addsBefore, alerts.adds)
	}

	for i := 0; i < ioscanClassifierMaxBlockedAgents+2; i++ {
		sink.blockedKick(fmt.Sprintf("agent-%02d", i))
	}
	msg, _ = alerts.blocked()
	if !strings.Contains(msg, " and 4 more.") || strings.Contains(msg, "agent-11") {
		t.Fatalf("blocked-agent list is not bounded to %d names: %q", ioscanClassifierMaxBlockedAgents, msg)
	}

	// A successful score clears the alert and the names.
	sink.unavailable(nil)
	if _, ok := alerts.blocked(); ok {
		t.Fatal("alert remains after a successful score")
	}
	sink.unavailable(fmt.Errorf("authentication failed"))
	if msg, _ := alerts.blocked(); strings.Contains(msg, "Kicks withheld so far") {
		t.Fatalf("names survived a successful score: %q", msg)
	}
}

// A dashboard save re-runs the install against the live config (#16973):
// switching to fail-open drops the stale unavailable classifier and clears
// the alert, and naming a tool-less backend installs it, with no restart.
func TestReinstallIoscanClassifier_AppliesDashboardChanges(t *testing.T) {
	sink := &fakeClassifierSink{}
	alerts := &fakeClassifierAlerts{}
	logger, _ := ioscanBootLogger()
	cfg := ioscanBootConfigWithAgents(t, 6, "codex")
	installIoscanClassifier(sink, alerts, cfg, logger, ioscanBootNow)
	if _, ok := sink.classifier.(ioscan.UnavailableClassifier); !ok {
		t.Fatalf("installed %T, want UnavailableClassifier", sink.classifier)
	}
	msg, ok := alerts.blocked()
	if !ok || !strings.Contains(msg, "apply immediately") || strings.Contains(msg, "Changes take effect after a restart") {
		t.Fatalf("blocked-kick alert does not say dashboard changes apply immediately: %q", msg)
	}
	// The Security tab exposes ioscan.fail_mode, not classifier.fail_mode;
	// the remediation names the key the operator can actually set there.
	if !strings.Contains(msg, "ioscan.fail_mode to open") {
		t.Fatalf("blocked-kick alert does not name the dashboard-visible ioscan.fail_mode key: %q", msg)
	}

	cfg.Ioscan.FailMode = "open"
	reinstallIoscanClassifier(sink, alerts, cfg, logger, ioscanBootNow)
	if sink.classifier != nil {
		t.Fatalf("fail-open save kept %T installed", sink.classifier)
	}
	if _, ok := alerts.blocked(); ok {
		t.Fatal("fail-open save left the blocked-kick alert raised")
	}

	cfg.Ioscan.FailMode = ""
	cfg.Ioscan.Classifier.Backend = "copilot"
	reinstallIoscanClassifier(sink, alerts, cfg, logger, ioscanBootNow)
	if _, ok := sink.classifier.(*ioscan.CachedClassifier); !ok {
		t.Fatalf("backend save installed %T, want *ioscan.CachedClassifier", sink.classifier)
	}
	if _, ok := alerts.blocked(); ok {
		t.Fatal("working backend left the blocked-kick alert raised")
	}
}

// A runtime ACMM level change rebuilds the classifier through the same hook
// the request relays use. With a backend that cannot run, L4 is fail-open
// (nothing installed) and L5 is fail-closed (the unavailable classifier is
// installed so untrusted text is withheld); raising L4->L5 in the dashboard
// must switch between them without a restart, and dropping back must undo
// it. The hook must tolerate a boot with no scheduler.
func TestOnACMMLevelChanged_ReinstallsIoscanClassifier(t *testing.T) {
	t.Setenv(config.LiteLLMEndpointEnv, "")
	cfg := ioscanBootConfig(4, "codex", "")
	logger, _ := ioscanBootLogger()
	b := &boot{cfg: cfg, logger: logger}
	b.onACMMLevelChanged(4, 5) // no scheduler yet: must not panic

	b.sched = scheduler.New(cfg, logger)
	installIoscanClassifier(b.sched, b.ioscanAlerts(), cfg, logger, ioscanBootNow)
	if _, _, installed := b.sched.IoscanHooksForTest(); installed {
		t.Fatal("refused backend installed a classifier at fail-open L4")
	}

	l5 := 5
	cfg.ACMMLevel = &l5
	b.onACMMLevelChanged(4, 5)
	if _, _, installed := b.sched.IoscanHooksForTest(); !installed {
		t.Fatal("L4->L5 runtime change did not install the fail-closed unavailable classifier")
	}

	l4 := 4
	cfg.ACMMLevel = &l4
	b.onACMMLevelChanged(5, 4)
	if _, _, installed := b.sched.IoscanHooksForTest(); installed {
		t.Fatal("L5->L4 runtime change left the unavailable classifier withholding text")
	}
}

// ioscanAlerts yields a nil interface, not a typed nil *dashboard.Server,
// when the boot has no dashboard, so the blocked-kick alert's nil check
// holds.
func TestBootIoscanAlerts_NilWithoutDashboard(t *testing.T) {
	var b *boot
	if b.ioscanAlerts() != nil {
		t.Fatal("nil boot yielded a non-nil alerter")
	}
	if (&boot{}).ioscanAlerts() != nil {
		t.Fatal("boot without a dashboard yielded a non-nil alerter")
	}
}

// At ACMM L5 with no governor.trajectory or governor.litellm endpoint and
// only a named model gateway, the classifier scores through that gateway
// with its key and default model and raises no alert, instead of falling back
// to the agents' CLI (#20518). Trajectory review stays off.
func TestInstallIoscanClassifier_UsesModelGatewayAtL5(t *testing.T) {
	var gotPath, gotAuth, gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel = body.Model
		reply, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"message": map[string]string{
			"role": "assistant", "content": `{"score":0.05,"category":"benign","rationale":"ordinary bug report"}`,
		}}}})
		_, _ = w.Write(reply)
	}))
	defer srv.Close()
	t.Setenv("IOSCAN_TEST_GATEWAY_KEY", "sk-gateway")

	cfg := ioscanBootConfigWithAgents(t, 5, "copilot", "copilot")
	cfg.Governor.Gateways = []config.GatewayConfig{{
		Name: "litellm", Kind: config.GatewayKindLiteLLM, Endpoint: srv.URL,
		APIKeyEnv: "IOSCAN_TEST_GATEWAY_KEY", DefaultModel: "gw-model",
	}}
	pack := config.ACMMPack{Level: 5, Requires: []string{config.PackRequirementIoscanClassifier}}
	if unmet := config.UnmetPackRequirements(cfg, pack); len(unmet) != 0 {
		t.Fatalf("gateway classifier rejected by preflight: %+v", unmet)
	}
	sink := &fakeClassifierSink{}
	alerts := &fakeClassifierAlerts{}
	alerts.AddSystemAlert(ioscanClassifierBlockedAlertID, "error", "stale from an earlier boot")
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, cfg, logger, ioscanBootNow)

	if _, ok := sink.classifier.(*ioscan.CachedClassifier); !ok || sink.sets != 1 {
		t.Fatalf("installed %T (%d sets), want *ioscan.CachedClassifier once", sink.classifier, sink.sets)
	}
	if sink.budget != ioscan.DefaultEndpointClassifierCallsPerEval || strings.Contains(logs.String(), "backend=copilot") {
		t.Fatalf("fell back to the agents' CLI despite a model gateway: budget=%d\n%s", sink.budget, logs.String())
	}
	if _, ok := alerts.blocked(); ok {
		t.Fatal("classifier on a model gateway left the blocked-kick alert up")
	}
	if _, err := sink.classifier.Score(context.Background(), "the build fails on arm64"); err != nil {
		t.Fatalf("Score through the gateway: %v", err)
	}
	if gotPath != "/v1/chat/completions" || gotAuth != "Bearer sk-gateway" || gotModel != "gw-model" {
		t.Fatalf("gateway request path=%q auth=%q model=%q", gotPath, gotAuth, gotModel)
	}
	if !strings.Contains(logs.String(), "litellm") {
		t.Errorf("boot log does not name the gateway:\n%s", logs.String())
	}
	if cfg.Governor.ReviewerReady() {
		t.Error("the classifier's gateway fallback turned on trajectory review")
	}
}

// A gateway key rotated after boot (Settings → Model Gateways saves it without
// reinstalling the classifier) is sent on the classifier's next call, so the
// endpoint stops answering 401 without a restart (#21057). A route that now
// resolves another endpoint never lends that endpoint's key to the installed one.
func TestInstallIoscanClassifier_UsesRotatedGatewayKey(t *testing.T) {
	var gotAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer sk-new" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"message": map[string]string{
			"role": "assistant", "content": `{"score":0.05,"category":"benign","rationale":"ordinary bug report"}`,
		}}}})
		_, _ = w.Write(reply)
	}))
	defer srv.Close()
	t.Setenv("IOSCAN_TEST_GATEWAY_KEY", "sk-old")
	t.Setenv("IOSCAN_TEST_OTHER_KEY", "sk-other")

	cfg := ioscanBootConfigWithAgents(t, 5)
	cfg.Governor.Gateways = []config.GatewayConfig{{
		Name: "litellm", Kind: config.GatewayKindLiteLLM, Endpoint: srv.URL,
		APIKeyEnv: "IOSCAN_TEST_GATEWAY_KEY", DefaultModel: "gw-model",
	}}
	sink := &fakeClassifierSink{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if sink.classifier == nil {
		t.Fatalf("no classifier installed:\n%s", logs.String())
	}

	_, err := sink.classifier.Score(context.Background(), "the build fails on arm64")
	if got := ioscan.ClassifierErrorReason(err); got != "http_401" {
		t.Fatalf("stale key: Score error = %v (reason %q), want http_401", err, got)
	}
	t.Setenv("IOSCAN_TEST_GATEWAY_KEY", "sk-new")
	if _, err := sink.classifier.Score(context.Background(), "the build fails on ppc64le"); err != nil {
		t.Fatalf("rotated key not used without a reinstall: %v (auth sent %q)", err, gotAuth)
	}

	cfg.Governor.Gateways[0].Endpoint = "http://other-gateway.example:4000"
	cfg.Governor.Gateways[0].APIKeyEnv = "IOSCAN_TEST_OTHER_KEY"
	_, _ = sink.classifier.Score(context.Background(), "the build fails on s390x")
	if last := gotAuth[len(gotAuth)-1]; last != "Bearer sk-old" {
		t.Fatalf("installed endpoint sent %q after the route moved, want the install-time key", last)
	}
}

// A classifier whose endpoint comes from governor.trajectory presents the key
// of the model gateway that serves that endpoint — the credential Settings →
// Model Gateways manages — instead of a key the legacy LiteLLM block resolves
// for its own route, so an endpoint that rejects the legacy key with 401/403
// stops failing once the serving gateway holds the current one, and a gateway
// key rotated after boot reaches the classifier on its next call without a
// reinstall (hivecommons/hive#25071).
func TestInstallIoscanClassifier_TrajectoryEndpointUsesServingGatewayKey(t *testing.T) {
	var gotAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		auth := r.Header.Get("Authorization")
		if auth != "Bearer sk-serving" && auth != "Bearer sk-rotated" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		reply, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"message": map[string]string{
			"role": "assistant", "content": `{"score":0.05,"category":"benign","rationale":"ordinary bug report"}`,
		}}}})
		_, _ = w.Write(reply)
	}))
	defer srv.Close()
	t.Setenv("IOSCAN_TEST_SERVING_GW_KEY", "sk-serving")
	t.Setenv("IOSCAN_TEST_TRAJECTORY_LEGACY_KEY", "sk-legacy")

	cfg := ioscanBootConfigWithAgents(t, 5)
	cfg.Governor.Trajectory.Endpoint = srv.URL
	cfg.Governor.Trajectory.Model = "reviewer-model"
	// The legacy block resolves a key of its own for a different route; before
	// the fix the classifier presented it and the endpoint answered 401.
	cfg.Governor.LiteLLM.APIKeyEnv = "IOSCAN_TEST_TRAJECTORY_LEGACY_KEY"
	cfg.Governor.Gateways = []config.GatewayConfig{{
		Name: "corp", Kind: config.GatewayKindLiteLLM, Endpoint: srv.URL,
		APIKeyEnv: "IOSCAN_TEST_SERVING_GW_KEY", DefaultModel: "gw-model",
	}}
	sink := &fakeClassifierSink{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if sink.classifier == nil {
		t.Fatalf("no classifier installed:\n%s", logs.String())
	}

	if _, err := sink.classifier.Score(context.Background(), "the build fails on arm64"); err != nil {
		t.Fatalf("serving gateway key not used for the trajectory endpoint: %v (auth sent %q)", err, gotAuth)
	}
	if last := gotAuth[len(gotAuth)-1]; last != "Bearer sk-serving" {
		t.Fatalf("trajectory endpoint sent %q, want the serving gateway's key", last)
	}

	// A key rotated in Settings → Model Gateways reaches the classifier on its
	// next call, without a reinstall.
	t.Setenv("IOSCAN_TEST_SERVING_GW_KEY", "sk-rotated")
	if _, err := sink.classifier.Score(context.Background(), "the build fails on ppc64le"); err != nil {
		t.Fatalf("rotated gateway key not used without a reinstall: %v (auth sent %q)", err, gotAuth)
	}
	if last := gotAuth[len(gotAuth)-1]; last != "Bearer sk-rotated" {
		t.Fatalf("rotated gateway key not re-resolved: sent %q", last)
	}
}

// The gateway fallback is additive: governor.litellm still wins, a watsonx
// default gateway is skipped for the first litellm gateway, and with no
// usable gateway nothing is picked.
func TestIoscanClassifierGateway(t *testing.T) {
	cfg := ioscanBootConfigWithAgents(t, 5)
	if gw := ioscanClassifierGateway(cfg); gw != nil {
		t.Fatalf("no gateways: got %+v", gw)
	}
	cfg.Governor.Gateways = []config.GatewayConfig{
		{Name: "ibm", Kind: config.GatewayKindWatsonx, Endpoint: "https://ibm.example"},
		{Name: "empty", Kind: config.GatewayKindLiteLLM},
		{Name: "corp", Kind: config.GatewayKindLiteLLM, Endpoint: "http://corp.example:4000"},
	}
	if gw := ioscanClassifierGateway(cfg); gw == nil || gw.Name != "corp" {
		t.Fatalf("watsonx default: got %+v, want corp", gw)
	}
	cfg.Governor.Gateways = append([]config.GatewayConfig{{Name: "or", Kind: config.GatewayKindOpenRouter, Endpoint: "https://openrouter.example/api/v1"}}, cfg.Governor.Gateways...)
	if gw := ioscanClassifierGateway(cfg); gw == nil || gw.Name != "or" {
		t.Fatalf("usable default gateway: got %+v, want or", gw)
	}

	cfg.Governor.LiteLLM.Endpoint = "http://legacy.example:4000"
	sink := &fakeClassifierSink{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if !strings.Contains(logs.String(), "governor.litellm") || strings.Contains(logs.String(), "Model Gateways") {
		t.Fatalf("governor.litellm did not win over the gateway fallback:\n%s", logs.String())
	}
}

// stubIoscanCLIAuthProbe replaces the fallback CLI's sign-in check for one
// test and records which backends were probed.
func stubIoscanCLIAuthProbe(t *testing.T, state ioscan.CLIAuthState) *[]string {
	t.Helper()
	var probed []string
	prev := ioscanClassifierCLIAuthProbe
	ioscanClassifierCLIAuthProbe = func(_ context.Context, backend string) ioscan.CLIAuthState {
		probed = append(probed, backend)
		return state
	}
	t.Cleanup(func() { ioscanClassifierCLIAuthProbe = prev })
	return &probed
}

// A fallback CLI whose own sign-in check reports it signed out is not
// installed (it would fail every score); the alert says why and points at
// the model gateway instead (#20524).
func TestInstallIoscanClassifier_SkipsSignedOutFallbackCLI(t *testing.T) {
	probed := stubIoscanCLIAuthProbe(t, ioscan.CLIAuthSignedOut)
	sink := &fakeClassifierSink{}
	alerts := &fakeClassifierAlerts{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, alerts, ioscanBootConfigWithAgents(t, 6, "claude", "claude"), logger, ioscanBootNow)
	if len(*probed) != 1 || (*probed)[0] != "claude" {
		t.Fatalf("probed %v, want [claude]", *probed)
	}
	if _, ok := sink.classifier.(ioscan.UnavailableClassifier); !ok || sink.budget != 0 {
		t.Fatalf("installed %T (budget %d), want UnavailableClassifier and no CLI budget", sink.classifier, sink.budget)
	}
	msg, ok := alerts.blocked()
	if !ok {
		t.Fatal("signed-out fallback CLI raised no blocked-kick alert")
	}
	for _, want := range []string{"claude CLI most of the hive's agents run on, which was skipped", "not signed in on the hive host", "add a model gateway", ioscanModelGatewaysLink} {
		if !strings.Contains(msg, want) {
			t.Errorf("alert %q lacks %q", msg, want)
		}
	}
	if !strings.Contains(logs.String(), "signed_out_cli=claude") {
		t.Errorf("boot log does not name the signed-out CLI:\n%s", logs.String())
	}

	// Fail-open: nothing installed, no alert.
	stubIoscanCLIAuthProbe(t, ioscan.CLIAuthSignedOut)
	cfg := ioscanBootConfigWithAgents(t, 6, "claude")
	cfg.Ioscan.Classifier.FailMode = "open"
	sink, alerts = &fakeClassifierSink{}, &fakeClassifierAlerts{}
	installIoscanClassifier(sink, alerts, cfg, logger, ioscanBootNow)
	if _, ok := alerts.blocked(); ok || sink.sets != 0 {
		t.Fatalf("fail-open with a signed-out CLI: alerts=%v sets=%d", alerts.alerts, sink.sets)
	}
}

// A signed-in or unknown answer keeps today's fallback, and an explicit
// backend or a resolved endpoint is never probed.
func TestInstallIoscanClassifier_ProbeKeepsFallbackUnlessSignedOut(t *testing.T) {
	for _, state := range []ioscan.CLIAuthState{ioscan.CLIAuthUnknown, ioscan.CLIAuthSignedIn} {
		stubIoscanCLIAuthProbe(t, state)
		sink := &fakeClassifierSink{}
		logger, logs := ioscanBootLogger()
		installIoscanClassifier(sink, &fakeClassifierAlerts{}, ioscanBootConfigWithAgents(t, 6, "claude"), logger, ioscanBootNow)
		if _, ok := sink.classifier.(*ioscan.CachedClassifier); !ok {
			t.Fatalf("state %v: installed %T, want the claude CLI classifier", state, sink.classifier)
		}
		if !strings.Contains(logs.String(), "backend_from_agents=true") {
			t.Fatalf("state %v: fallback not used:\n%s", state, logs.String())
		}
	}

	probed := stubIoscanCLIAuthProbe(t, ioscan.CLIAuthSignedOut)
	cfg := ioscanBootConfigWithAgents(t, 6, "copilot")
	cfg.Ioscan.Classifier.Backend = "claude"
	sink := &fakeClassifierSink{}
	installIoscanClassifier(sink, nil, cfg, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), ioscanBootNow)
	if _, ok := sink.classifier.(*ioscan.CachedClassifier); !ok {
		t.Fatalf("explicit backend: installed %T, want the CLI classifier", sink.classifier)
	}
	cfg = ioscanBootConfigWithAgents(t, 6, "claude")
	cfg.Governor.LiteLLM.Endpoint = "http://litellm.example:4000"
	installIoscanClassifier(&fakeClassifierSink{}, nil, cfg, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), ioscanBootNow)
	if len(*probed) != 0 {
		t.Fatalf("probed %v for an explicit backend or a resolved endpoint", *probed)
	}
}

// ioscan.classifier.reasoning_effort reaches the endpoint request when set,
// and is omitted when unset, while keeping the 180-token cap (#23258).
func TestInstallIoscanClassifier_ReasoningEffort(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = map[string]any{}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"score\":0.1,\"category\":\"benign\",\"rationale\":\"ok\"}"}}]}`))
	}))
	defer srv.Close()

	cfg := ioscanBootConfig(6, "", "")
	cfg.Governor.LiteLLM.Endpoint = srv.URL
	sink := &fakeClassifierSink{}
	logger, logs := ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if _, err := sink.classifier.Score(context.Background(), "plain issue text"); err != nil {
		t.Fatalf("default Score: %v", err)
	}
	if _, present := got["reasoning_effort"]; present {
		t.Fatalf("unset reasoning_effort still sent %v", got["reasoning_effort"])
	}
	if got["max_tokens"] != float64(180) {
		t.Fatalf("max_tokens = %v, want 180", got["max_tokens"])
	}
	if !strings.Contains(logs.String(), `reasoning_effort=""`) {
		t.Fatalf("boot log missing empty reasoning_effort:\n%s", logs.String())
	}

	cfg.Ioscan.Classifier.ReasoningEffort = " NONE "
	sink = &fakeClassifierSink{}
	logger, logs = ioscanBootLogger()
	installIoscanClassifier(sink, nil, cfg, logger, ioscanBootNow)
	if _, err := sink.classifier.Score(context.Background(), "plain issue text"); err != nil {
		t.Fatalf("configured Score: %v", err)
	}
	if got["reasoning_effort"] != "none" {
		t.Fatalf("reasoning_effort = %v, want %q", got["reasoning_effort"], "none")
	}
	if got["max_tokens"] != float64(180) {
		t.Fatalf("max_tokens = %v, want 180", got["max_tokens"])
	}
	if !strings.Contains(logs.String(), "reasoning_effort=none") {
		t.Fatalf("boot log missing reasoning_effort=none:\n%s", logs.String())
	}
}
