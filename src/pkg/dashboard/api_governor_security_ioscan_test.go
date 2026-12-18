package dashboard

import (
	"net/http"
	"testing"
)

// At L5-L6 an empty ioscan.fail_mode resolves to closed, so the dashboard
// must store "open" as written. It used to store it as empty, which read back
// as closed and left the owner no way to choose open.
func TestGovernorSecurityOpenFailModeSticksAtL6(t *testing.T) {
	s, deps := apiServer(t)
	level := 6
	deps.Config.ACMMLevel = &level

	rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanFailMode": "open"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if deps.Config.Ioscan.FailMode != "open" || deps.Config.Ioscan.FailClosedAtLevel(6) {
		t.Fatalf("open fail mode not stored explicitly: %q", deps.Config.Ioscan.FailMode)
	}
	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanFailMode"] != "open" || sec["ioscanFailModeSetting"] != "open" {
		t.Fatalf("security section fail mode = %v / %v, want open / open", sec["ioscanFailMode"], sec["ioscanFailModeSetting"])
	}

	// Empty still means "follow the level".
	rec = doPut(s, "/api/config/governor/security", map[string]any{"ioscanFailMode": ""})
	if rec.Code != http.StatusOK || deps.Config.Ioscan.FailMode != "" || !deps.Config.Ioscan.FailClosedAtLevel(6) {
		t.Fatalf("empty fail mode should restore the L6 default: code=%d mode=%q", rec.Code, deps.Config.Ioscan.FailMode)
	}
}

func TestGovernorSecurityClassifierControlsRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	level := 6
	deps.Config.ACMMLevel = &level

	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierEnabled"] != true || sec["ioscanClassifierSetting"] != "" ||
		sec["ioscanClassifierFailMode"] != "closed" || sec["ioscanClassifierFailModeSetting"] != "" {
		t.Fatalf("L6 classifier defaults wrong: %#v", sec)
	}

	rec := doPut(s, "/api/config/governor/security", map[string]any{
		"ioscanClassifierSetting":  "off",
		"ioscanClassifierFailMode": "open",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	cl := deps.Config.Ioscan.Classifier
	if cl.Enabled == nil || *cl.Enabled || cl.FailMode != "open" {
		t.Fatalf("classifier controls not stored: enabled=%v fail_mode=%q", cl.Enabled, cl.FailMode)
	}
	sec = decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierEnabled"] != false || sec["ioscanClassifierSetting"] != "off" ||
		sec["ioscanClassifierFailMode"] != "open" || sec["ioscanClassifierFailModeSetting"] != "open" {
		t.Fatalf("classifier controls not reported back: %#v", sec)
	}

	rec = doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierSetting": "on"})
	if rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.Enabled == nil || !*deps.Config.Ioscan.Classifier.Enabled {
		t.Fatalf("classifier on not stored: code=%d enabled=%v", rec.Code, deps.Config.Ioscan.Classifier.Enabled)
	}

	rec = doPut(s, "/api/config/governor/security", map[string]any{
		"ioscanClassifierSetting":  "",
		"ioscanClassifierFailMode": "",
	})
	cl = deps.Config.Ioscan.Classifier
	if rec.Code != http.StatusOK || cl.Enabled != nil || cl.FailMode != "" {
		t.Fatalf("empty should restore the level defaults: code=%d enabled=%v fail_mode=%q", rec.Code, cl.Enabled, cl.FailMode)
	}
}

func TestGovernorSecurityRejectsInvalidClassifierValues(t *testing.T) {
	for name, body := range map[string]map[string]any{
		"switch":    {"ioscanClassifierSetting": "maybe"},
		"fail mode": {"ioscanClassifierFailMode": "panic"},
	} {
		t.Run(name, func(t *testing.T) {
			s, deps := apiServer(t)
			rec := doPut(s, "/api/config/governor/security", body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
			if cl := deps.Config.Ioscan.Classifier; cl.Enabled != nil || cl.FailMode != "" {
				t.Fatalf("invalid value mutated config: %+v", cl)
			}
		})
	}
}

func TestGovernorSecurityClassifierBackendRoundTrip(t *testing.T) {
	s, deps := apiServer(t)

	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierBackend"] != "" || sec["ioscanClassifierCliBudgetPerEval"] != float64(0) || sec["ioscanClassifierCliDailyQuota"] != float64(0) {
		t.Fatalf("classifier backend defaults wrong: %#v", sec)
	}

	rec := doPut(s, "/api/config/governor/security", map[string]any{
		"ioscanClassifierBackend":          " claude ",
		"ioscanClassifierCliBudgetPerEval": 4,
		"ioscanClassifierCliDailyQuota":    120,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	cl := deps.Config.Ioscan.Classifier
	if cl.Backend != "claude" || cl.CLIBudgetPerEval != 4 || cl.CLIDailyQuota != 120 {
		t.Fatalf("classifier backend not stored: %+v", cl)
	}
	sec = decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierBackend"] != "claude" || sec["ioscanClassifierCliBudgetPerEval"] != float64(4) || sec["ioscanClassifierCliDailyQuota"] != float64(120) {
		t.Fatalf("classifier backend not reported back: %#v", sec)
	}

	// A save that does not touch the backend keys leaves them alone.
	rec = doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierFailMode": "open"})
	if cl := deps.Config.Ioscan.Classifier; rec.Code != http.StatusOK || cl.Backend != "claude" || cl.CLIBudgetPerEval != 4 || cl.CLIDailyQuota != 120 {
		t.Fatalf("unrelated save changed backend keys: code=%d %+v", rec.Code, cl)
	}

	rec = doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierBackend": ""})
	if rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.Backend != "" {
		t.Fatalf("empty backend should restore the HTTP path: code=%d backend=%q", rec.Code, deps.Config.Ioscan.Classifier.Backend)
	}
}

func TestGovernorSecurityRejectsInvalidClassifierBackendValues(t *testing.T) {
	for name, body := range map[string]map[string]any{
		"gemini backend":    {"ioscanClassifierBackend": "gemini"},
		"codex backend":     {"ioscanClassifierBackend": "codex"},
		"negative budget":   {"ioscanClassifierCliBudgetPerEval": -1},
		"budget above 64":   {"ioscanClassifierCliBudgetPerEval": 65},
		"negative quota":    {"ioscanClassifierCliDailyQuota": -5},
		"bad with good key": {"ioscanClassifierBackend": "claude", "ioscanClassifierCliDailyQuota": -1},
	} {
		t.Run(name, func(t *testing.T) {
			s, deps := apiServer(t)
			rec := doPut(s, "/api/config/governor/security", body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
			if cl := deps.Config.Ioscan.Classifier; cl.Backend != "" || cl.CLIBudgetPerEval != 0 || cl.CLIDailyQuota != 0 {
				t.Fatalf("invalid value mutated config: %+v", cl)
			}
		})
	}
}

// At L5 the ACMM pack defaults ioscan to fail-closed, so a dashboard save of
// "open" must be stored as given and reported back as open, and every ioscan
// save must reach IoscanConfigApplied so it applies without a restart
// (#16973).
func TestGovernorSecurityIoscanFailModeOpenSticksAtL5AndApplies(t *testing.T) {
	s, deps := apiServer(t)
	level := 5
	deps.Config.ACMMLevel = &level
	applied := 0
	deps.IoscanConfigApplied = func() { applied++ }

	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanFailMode"] != "closed" {
		t.Fatalf("L5 default fail mode = %v, want closed", sec["ioscanFailMode"])
	}

	rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanFailMode": "open"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if deps.Config.Ioscan.FailMode != "open" {
		t.Fatalf("stored fail mode = %q, want open", deps.Config.Ioscan.FailMode)
	}
	if deps.Config.Ioscan.ClassifierFailClosedAtLevel(level) {
		t.Fatal("classifier still fail-closed after saving fail mode open")
	}
	sec = decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanFailMode"] != "open" {
		t.Fatalf("fail mode reported back as %v after saving open", sec["ioscanFailMode"])
	}
	if applied != 1 {
		t.Fatalf("IoscanConfigApplied calls after fail mode save = %d, want 1", applied)
	}

	rec = doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierBackend": "copilot"})
	if rec.Code != http.StatusOK || applied != 2 {
		t.Fatalf("backend save: code=%d applied=%d, want 200 and 2", rec.Code, applied)
	}

	rec = doPut(s, "/api/config/governor/security", map[string]any{"reviewFanOut": true})
	if rec.Code != http.StatusOK || applied != 2 {
		t.Fatalf("non-ioscan save: code=%d applied=%d, want 200 and 2", rec.Code, applied)
	}
}

// ioscanClassifierFailMode writes ioscan.classifier.fail_mode only: the
// classifier fails open while the hive-wide ioscan.fail_mode (the rule scan)
// keeps its L5 closed default (#20526).
func TestGovernorSecurityClassifierFailModeLeavesRuleScanAlone(t *testing.T) {
	s, deps := apiServer(t)
	level := 5
	deps.Config.ACMMLevel = &level
	applied := 0
	deps.IoscanConfigApplied = func() { applied++ }

	rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierFailMode": " Open "})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Ioscan.Classifier.FailMode; got != "open" {
		t.Fatalf("stored classifier fail mode = %q, want open", got)
	}
	if deps.Config.Ioscan.FailMode != "" {
		t.Fatalf("ioscan.fail_mode changed to %q, want untouched", deps.Config.Ioscan.FailMode)
	}
	if deps.Config.Ioscan.ClassifierFailClosedAtLevel(level) {
		t.Fatal("classifier still fail-closed after saving classifier fail mode open")
	}
	if !deps.Config.Ioscan.FailClosedAtLevel(level) {
		t.Fatal("rule scan no longer fail-closed at L5")
	}
	if applied != 1 {
		t.Fatalf("IoscanConfigApplied calls = %d, want 1", applied)
	}
	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierFailMode"] != "open" || sec["ioscanFailMode"] != "closed" {
		t.Fatalf("reported back classifier=%v ioscan=%v, want open/closed", sec["ioscanClassifierFailMode"], sec["ioscanFailMode"])
	}

	// An explicit closed override is replaced, and "" restores following
	// ioscan.fail_mode.
	deps.Config.Ioscan.Classifier.FailMode = "closed"
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierFailMode": "open"}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.FailMode != "open" {
		t.Fatalf("closed override not replaced: code=%d mode=%q", rec.Code, deps.Config.Ioscan.Classifier.FailMode)
	}
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierFailMode": ""}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.FailMode != "" {
		t.Fatalf("empty did not clear override: code=%d mode=%q", rec.Code, deps.Config.Ioscan.Classifier.FailMode)
	}

	for _, bad := range []string{"panic", "fail-open", "OPENED"} {
		deps.Config.Ioscan.Classifier.FailMode = "closed"
		rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierFailMode": bad})
		if rec.Code != http.StatusBadRequest || deps.Config.Ioscan.Classifier.FailMode != "closed" {
			t.Fatalf("%q: code=%d mode=%q, want 400 and unchanged", bad, rec.Code, deps.Config.Ioscan.Classifier.FailMode)
		}
	}
}

// ioscan.classifier.endpoint_calls_per_eval is shown and saved by Settings >
// Security > Input Defense, applies without a restart, and a value outside
// 0..4096 is refused without changing anything (#20765).
func TestGovernorSecurityClassifierEndpointCallsPerEvalRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	applied := 0
	deps.IoscanConfigApplied = func() { applied++ }

	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierEndpointCallsPerEval"] != float64(0) {
		t.Fatalf("endpoint calls per pass default = %v, want 0", sec["ioscanClassifierEndpointCallsPerEval"])
	}

	rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierEndpointCallsPerEval": 1024})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Ioscan.Classifier.EndpointCallsPerEval; got != 1024 {
		t.Fatalf("stored endpoint calls per pass = %d, want 1024", got)
	}
	if applied != 1 {
		t.Fatalf("IoscanConfigApplied calls = %d, want 1", applied)
	}
	sec = decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierEndpointCallsPerEval"] != float64(1024) {
		t.Fatalf("endpoint calls per pass reported back as %v, want 1024", sec["ioscanClassifierEndpointCallsPerEval"])
	}

	// A save that does not touch the key leaves it alone.
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierFailMode": "open"}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.EndpointCallsPerEval != 1024 {
		t.Fatalf("unrelated save changed endpoint calls per pass: code=%d value=%d", rec.Code, deps.Config.Ioscan.Classifier.EndpointCallsPerEval)
	}

	for _, bad := range []int{-1, 4097} {
		rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierEndpointCallsPerEval": bad})
		if rec.Code != http.StatusBadRequest || deps.Config.Ioscan.Classifier.EndpointCallsPerEval != 1024 {
			t.Fatalf("%d: code=%d value=%d, want 400 and unchanged", bad, rec.Code, deps.Config.Ioscan.Classifier.EndpointCallsPerEval)
		}
	}

	// 0 restores the default.
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierEndpointCallsPerEval": 0}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.EndpointCallsPerEval != 0 {
		t.Fatalf("0 did not clear endpoint calls per pass: code=%d value=%d", rec.Code, deps.Config.Ioscan.Classifier.EndpointCallsPerEval)
	}
}

// ioscan.classifier.timeout_s is shown and saved by Settings > Security >
// Input Defense next to endpoint_calls_per_eval, the response carries the
// effective timeout for the card, and a value outside 0..300 is refused
// without changing anything (#20784).
func TestGovernorSecurityClassifierTimeoutRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	applied := 0
	deps.IoscanConfigApplied = func() { applied++ }

	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierTimeoutS"] != float64(0) || sec["ioscanClassifierEffectiveTimeoutS"] != float64(20) {
		t.Fatalf("timeout default = %v (effective %v), want 0 (effective 20)", sec["ioscanClassifierTimeoutS"], sec["ioscanClassifierEffectiveTimeoutS"])
	}

	rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierTimeoutS": 90})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Ioscan.Classifier.TimeoutS; got != 90 {
		t.Fatalf("stored timeout = %d, want 90", got)
	}
	if applied != 1 {
		t.Fatalf("IoscanConfigApplied calls = %d, want 1", applied)
	}
	sec = decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierTimeoutS"] != float64(90) || sec["ioscanClassifierEffectiveTimeoutS"] != float64(90) {
		t.Fatalf("timeout reported back as %v (effective %v), want 90", sec["ioscanClassifierTimeoutS"], sec["ioscanClassifierEffectiveTimeoutS"])
	}

	// A save that does not touch the key leaves it alone.
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierEndpointCallsPerEval": 512}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.TimeoutS != 90 {
		t.Fatalf("unrelated save changed the timeout: code=%d value=%d", rec.Code, deps.Config.Ioscan.Classifier.TimeoutS)
	}

	for _, bad := range []int{-1, 301} {
		rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierTimeoutS": bad})
		if rec.Code != http.StatusBadRequest || deps.Config.Ioscan.Classifier.TimeoutS != 90 {
			t.Fatalf("%d: code=%d value=%d, want 400 and unchanged", bad, rec.Code, deps.Config.Ioscan.Classifier.TimeoutS)
		}
	}

	// 0 restores the default.
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierTimeoutS": 0}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.TimeoutS != 0 {
		t.Fatalf("0 did not clear the timeout: code=%d value=%d", rec.Code, deps.Config.Ioscan.Classifier.TimeoutS)
	}
}

// ioscan.classifier.reasoning_effort is shown and saved by Settings >
// Security > Input Defense, applies without a restart, and invalid values are
// rejected without changing anything (#23258).
func TestGovernorSecurityClassifierReasoningEffortRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	applied := 0
	deps.IoscanConfigApplied = func() { applied++ }

	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierReasoningEffort"] != "" {
		t.Fatalf("reasoning effort default = %v, want empty", sec["ioscanClassifierReasoningEffort"])
	}

	rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierReasoningEffort": " NONE "})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Ioscan.Classifier.ReasoningEffort; got != "none" {
		t.Fatalf("stored reasoning effort = %q, want %q", got, "none")
	}
	if applied != 1 {
		t.Fatalf("IoscanConfigApplied calls = %d, want 1", applied)
	}
	sec = decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierReasoningEffort"] != "none" {
		t.Fatalf("reasoning effort reported back as %v, want none", sec["ioscanClassifierReasoningEffort"])
	}

	// A save that does not touch the key leaves it alone.
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierEndpointCallsPerEval": 512}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.ReasoningEffort != "none" {
		t.Fatalf("unrelated save changed reasoning effort: code=%d value=%q", rec.Code, deps.Config.Ioscan.Classifier.ReasoningEffort)
	}

	rec = doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierReasoningEffort": "bogus"})
	if rec.Code != http.StatusBadRequest || deps.Config.Ioscan.Classifier.ReasoningEffort != "none" {
		t.Fatalf("invalid reasoning effort: code=%d value=%q, want 400 and unchanged", rec.Code, deps.Config.Ioscan.Classifier.ReasoningEffort)
	}

	// Empty restores the endpoint default (omit reasoning_effort).
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierReasoningEffort": ""}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.ReasoningEffort != "" {
		t.Fatalf("empty did not clear reasoning effort: code=%d value=%q", rec.Code, deps.Config.Ioscan.Classifier.ReasoningEffort)
	}
}

// ioscan.classifier.model is shown and saved by Settings > Security > Input
// Defense and reinstalls the classifier, so a hive that boots from its
// persisted runtime config can still change the classifier model.
func TestGovernorSecurityClassifierModelRoundTrip(t *testing.T) {
	s, deps := apiServer(t)
	applied := 0
	deps.IoscanConfigApplied = func() { applied++ }

	sec := decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierModel"] != "" {
		t.Fatalf("classifier model default = %v, want empty", sec["ioscanClassifierModel"])
	}

	rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierModel": " claude-haiku-4-5 "})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT security = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := deps.Config.Ioscan.Classifier.Model; got != "claude-haiku-4-5" {
		t.Fatalf("stored classifier model = %q, want %q", got, "claude-haiku-4-5")
	}
	if applied != 1 {
		t.Fatalf("IoscanConfigApplied calls = %d, want 1", applied)
	}
	sec = decodeJSON(t, doGet(s, "/api/config/governor"))["security"].(map[string]any)
	if sec["ioscanClassifierModel"] != "claude-haiku-4-5" {
		t.Fatalf("classifier model reported back as %v, want claude-haiku-4-5", sec["ioscanClassifierModel"])
	}

	// A save that does not touch the key leaves it alone.
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierReasoningEffort": "low"}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.Model != "claude-haiku-4-5" {
		t.Fatalf("unrelated save changed classifier model: code=%d value=%q", rec.Code, deps.Config.Ioscan.Classifier.Model)
	}

	// A refused save leaves it alone too.
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierModel": "other", "ioscanClassifierReasoningEffort": "bogus"}); rec.Code != http.StatusBadRequest || deps.Config.Ioscan.Classifier.Model != "claude-haiku-4-5" {
		t.Fatalf("refused save: code=%d value=%q, want 400 and unchanged", rec.Code, deps.Config.Ioscan.Classifier.Model)
	}

	// Empty restores the endpoint or gateway default model.
	if rec := doPut(s, "/api/config/governor/security", map[string]any{"ioscanClassifierModel": ""}); rec.Code != http.StatusOK || deps.Config.Ioscan.Classifier.Model != "" {
		t.Fatalf("empty did not clear classifier model: code=%d value=%q", rec.Code, deps.Config.Ioscan.Classifier.Model)
	}
}
