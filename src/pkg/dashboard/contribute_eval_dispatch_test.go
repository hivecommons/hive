package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Eval endpoint and settings tests (hivecommons/hive#22354, family #22316).
// Dispatch itself is v6's eval_assign protocol (#22369) and is covered by
// contribute_eval_select_test.go; what remains here is the family's read
// surface: the scored results, the judge's default-off posture, and the
// settings/UI parity ratchets.

// evalEndpointFixture: a hub and server for the eval read endpoints, plus a
// connection able to receive eval work.
func evalEndpointFixture(t *testing.T) (*ContributeWSHub, *Server, *ContributorConnection) {
	t.Helper()
	hub, s := covK2Hub(t)
	s.contributeHub = hub
	if s.deps == nil || s.deps.Config == nil {
		t.Fatal("test server has no config")
	}
	s.deps.Config.Hub.ContributeEvalEnabled = true
	conn := &ContributorConnection{
		profile:         &ContributorProfile{GitHubUsername: "Karibhou", ContributorID: "cid-1"},
		cliBackend:      "claude",
		model:           "claude-sonnet-5.5",
		reasoningEffort: "high",
	}
	return hub, s, conn
}

// evalOptedConn declares the eval capability on a connection.
func evalOptedConn(c *ContributorConnection, maxPerDay int) *ContributorConnection {
	c.capabilities = &ContributorCapabilities{
		Eval: &ContributorEvalDeclaration{OptIn: true, MaxPerDay: maxPerDay},
	}
	return c
}

// TestEvalEffectiveModelsUnchangedByEvalTraffic: the production
// effective-models endpoint answers from the task-run log and PR data; the
// eval log's presence changes nothing.
func TestEvalEffectiveModelsUnchangedByEvalTraffic(t *testing.T) {
	hub, s, _ := evalEndpointFixture(t)
	hub.appendEvalRun(EvalRunRecord{
		EvalID: "ev-1", TaskID: "t-1", Username: "Karibhou",
		Model: "eval-only-model", Outcome: evalOutcomeCompleted,
	})
	rec := doOwnerGet(s, "/api/contribute/effective-models?window=7d")
	if rec.Code != http.StatusOK {
		t.Fatalf("effective-models: %d - %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "eval-only-model") {
		t.Fatal("an eval-only model appeared in the production effective-models response")
	}
	// The eval endpoints, by contrast, do serve it.
	rec = doOwnerGet(s, "/api/contribute/eval-results")
	if rec.Code != http.StatusOK {
		t.Fatalf("eval-results: %d - %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "eval-only-model") {
		t.Fatal("eval-results does not serve the eval model")
	}
}

// TestEvalJudgeDisabledByDefaultEnvironment: with no judge configuration,
// the judge endpoint is refused and no HTTP call is made.
func TestEvalJudgeDisabledByDefaultEnvironment(t *testing.T) {
	t.Setenv("HIVE_EVAL_JUDGE_ENDPOINT", "")
	t.Setenv("HIVE_EVAL_JUDGE_MODEL", "")
	t.Setenv("HIVE_EVAL_JUDGE_MAX_PER_DAY", "")
	_, s, _ := evalEndpointFixture(t)
	s.deps.Config.Hub.EvalJudgeModel = ""
	s.deps.Config.Hub.EvalJudgeMaxPerDay = 0
	called := false
	orig := evalJudgeHTTPPost
	evalJudgeHTTPPost = func(ctx context.Context, endpoint, model, apiKey, prompt string) (string, error) {
		called = true
		return "A", nil
	}
	t.Cleanup(func() { evalJudgeHTTPPost = orig })
	rec := doOwnerPost(s, "/api/contribute/eval-judge", map[string]any{})
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("judge POST while disabled: %d, want 412", rec.Code)
	}
	if called {
		t.Fatal("a judge HTTP call was made with no configuration")
	}
}

// TestEvalHubSettingsRoundTrip: the new config leaves round-trip through the
// governor hub settings API and validate (settings parity for the family).
func TestEvalHubSettingsRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	h := &deps.Config.Hub
	rec := doPut(s, governorHubPath, map[string]any{
		"contribute_eval_enabled": true,
		"eval_judge_model":        "gpt-6.2-sol",
		"eval_judge_max_per_day":  25,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d - %s", rec.Code, rec.Body.String())
	}
	if !h.ContributeEvalEnabled || h.EvalJudgeModel != "gpt-6.2-sol" || h.EvalJudgeMaxPerDay != 25 {
		t.Fatalf("eval settings not applied: %+v", h)
	}
	st, _ := hubSettingsFromGet(t, s)
	if st["contribute_eval_enabled"] != true || st["eval_judge_model"] != "gpt-6.2-sol" ||
		st["eval_judge_max_per_day"] != float64(25) {
		t.Fatalf("GET does not reflect the eval settings: %v", st)
	}
	// Out of range is refused.
	for _, bad := range []map[string]any{
		{"eval_judge_max_per_day": -1},
		{"eval_judge_max_per_day": 100000},
		{"eval_judge_model": strings.Repeat("m", 200)},
	} {
		rec = doPut(s, governorHubPath, bad)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: %d, want 400", bad, rec.Code)
		}
	}
	// Defaults restore off.
	rec = doPut(s, governorHubPath, map[string]any{
		"contribute_eval_enabled": false, "eval_judge_model": "", "eval_judge_max_per_day": 0,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("defaults PUT: %d - %s", rec.Code, rec.Body.String())
	}
	if h.ContributeEvalEnabled || h.EvalJudgeModel != "" || h.EvalJudgeMaxPerDay != 0 {
		t.Fatalf("defaults not restored: %+v", h)
	}
	var hc config.HubConfig
	if err := config.ValidateHubSettings(hc); err != nil {
		t.Fatalf("zero hub config must validate: %v", err)
	}
}

// TestEvalSettingsRenderInHubTab: every new config leaf renders with its
// YAML-key hint in the Hub settings surface (the settings-parity ratchet).
func TestEvalSettingsRenderInHubTab(t *testing.T) {
	html := indexHTML(t)
	body := extractJSFunction(t, html, "renderHubSettingsParity")
	for _, c := range []struct{ yaml, key string }{
		{"hub.contribute_eval_enabled", "contribute_eval_enabled"},
		{"hub.eval_judge_model", "eval_judge_model"},
		{"hub.eval_judge_max_per_day", "eval_judge_max_per_day"},
	} {
		if !strings.Contains(body, "('"+c.key+"', ") || !strings.Contains(body, "'"+c.yaml+"'") {
			t.Errorf("%s has no Hub control with its YAML hint", c.yaml)
		}
	}
}

// renderContributePageEval renders /contribute with hub.contribute_eval_enabled
// set to evalEnabled, so the page tests below can pin both sides of the switch
// (#28741): the default-off server of renderContributePage cannot, because its
// deps are nil and the flag reads as off.
func renderContributePageEval(t *testing.T, evalEnabled bool) string {
	t.Helper()
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	deps := testDeps(t)
	deps.Config.Hub.ContributeEvalEnabled = evalEnabled
	s.deps = deps
	s.registerContributeRoutes()
	req := httptest.NewRequest(http.MethodGet, "/contribute", nil)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	return rec.Body.String()
}

// TestEvalHeadToHeadCardOnOperationsPage: with evaluation mode switched on,
// the Operations page carries the Head-to-head (eval) card beside the
// effective-models card, clearly labelled as evaluation results
// (#22316/#22358).
func TestEvalHeadToHeadCardOnOperationsPage(t *testing.T) {
	body := renderContributePageEval(t, true)
	for _, want := range []string{
		`id="eval-head-to-head-card"`,
		`Head-to-head (eval)`,
		`id="eval-head-to-head-rows"`,
		`EVALUATION results, kept separate from production`,
		`/api/contribute/eval-head-to-head?window=30d`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Operations page missing %q", want)
		}
	}
	// It sits directly after the effective-models card, its production twin.
	modelsIdx := strings.Index(body, `id="effective-models-card"`)
	evalIdx := strings.Index(body, `id="eval-head-to-head-card"`)
	if modelsIdx < 0 || evalIdx < modelsIdx {
		t.Error("the eval card does not follow the effective-models card")
	}
}

// TestEvalHeadToHeadCardHiddenWhileEvalDisabled (#28741): the card is not on
// the page while hub.contribute_eval_enabled is off — the default — so a hive
// that never turned evaluation mode on shows no empty box about rating
// statistics. The page's null-guarded loader JS stays (it is shared with the
// saved-state harness), but with no card in the DOM its mount lookup returns
// before any results request. The card markup itself must be gone.
func TestEvalHeadToHeadCardHiddenWhileEvalDisabled(t *testing.T) {
	body := renderContributePageEval(t, false)
	for _, unwanted := range []string{
		`id="eval-head-to-head-card"`,
		`id="eval-head-to-head-toggle"`,
		`id="eval-head-to-head-rows"`,
		`>Head-to-head (eval)<`,
		`EVALUATION results, kept separate from production`,
	} {
		if strings.Contains(body, unwanted) {
			t.Errorf("Operations page carries %q while evaluation mode is off", unwanted)
		}
	}
	// The production twin is unaffected: the effective-models card stays.
	if !strings.Contains(body, `id="effective-models-card"`) {
		t.Error("the effective-models card disappeared with evaluation mode off")
	}
}
