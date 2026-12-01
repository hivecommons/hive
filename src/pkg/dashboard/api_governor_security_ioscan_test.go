package dashboard

import (
	"net/http"
	"testing"
)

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
