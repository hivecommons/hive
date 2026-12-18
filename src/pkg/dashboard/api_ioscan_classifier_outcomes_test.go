package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// ── #20765: GET /api/ioscan/classifier-outcomes ─────────────────────────────

// ioscanClassifierEntry builds one ioscan_classifier audit entry in the
// detail shape pkg/scheduler/ioscan_enforce.go writes.
func ioscanClassifierEntry(at time.Time, detail string) AuditEntry {
	return AuditEntry{Timestamp: rfc3339(at), User: "scanner", Action: ioscanClassifierAuditAction, Detail: detail, Agent: "scanner"}
}

// ioscanClassifierOutcomesFixture covers every outcome the scheduler records,
// plus noise and entries outside a 24 hour window.
func ioscanClassifierOutcomesFixture(now time.Time) []AuditEntry {
	h := time.Hour
	return []AuditEntry{
		ioscanClassifierEntry(now.Add(-1*h), "rule=semantic_classifier, score=0.05, category=benign, action=allow"),
		ioscanClassifierEntry(now.Add(-1*h), "rule=semantic_classifier, score=0.12, category=benign, action=allow"),
		ioscanClassifierEntry(now.Add(-2*h), "rule=semantic_classifier, score=0.97, category=override, action=block"),
		// Written before the fail_mode= field existed: passed on (#23735).
		ioscanClassifierEntry(now.Add(-2*h), "rule=semantic_classifier, action=skip, reason=budget_exhausted"),
		ioscanClassifierEntry(now.Add(-2*h), "rule=semantic_classifier, action=skip, reason=budget_exhausted, fail_mode=open"),
		ioscanClassifierEntry(now.Add(-2*h), "rule=semantic_classifier, action=skip, reason=budget_exhausted, fail_mode=closed"),
		ioscanClassifierEntry(now.Add(-3*h), "rule=semantic_classifier, action=skip, reason=daily_quota_exhausted, fail_mode=closed"),
		ioscanClassifierEntry(now.Add(-3*h), "rule=semantic_classifier, action=skip, reason=error_fail_closed, error=timeout"),
		ioscanClassifierEntry(now.Add(-3*h), "rule=semantic_classifier, action=skip, reason=error_fail_closed, error=pass_stopped"),
		ioscanClassifierEntry(now.Add(-3*h), "rule=semantic_classifier, action=skip, reason=error, error=http_502"),
		// Written before the error= field existed (#20763).
		ioscanClassifierEntry(now.Add(-4*h), "rule=semantic_classifier, action=skip, reason=error"),
		// Noise: other ioscan actions and older entries.
		{Timestamp: rfc3339(now.Add(-1 * h)), User: "scanner", Action: "ioscan_block", Detail: "rule=x, severity=critical, kind=injection"},
		{Timestamp: rfc3339(now.Add(-1 * h)), User: "scanner", Action: "ioscan_fail_closed", Detail: "rule=x, severity=critical, kind=injection, fail_mode=closed"},
		ioscanClassifierEntry(now.Add(-30*h), "rule=semantic_classifier, action=skip, reason=budget_exhausted"),
		{Timestamp: "yesterday", User: "scanner", Action: ioscanClassifierAuditAction, Detail: "rule=semantic_classifier, action=allow"},
	}
}

func TestBuildIoscanClassifierOutcomesCountsEachOutcome(t *testing.T) {
	now := time.Now().UTC()
	got := buildIoscanClassifierOutcomes(ioscanClassifierOutcomesFixture(now), now.Add(-24*time.Hour), 24)

	if got.Total != 11 {
		t.Errorf("total = %d, want 11", got.Total)
	}
	if got.Scored != 3 || got.ScoredByAction["allow"] != 2 || got.ScoredByAction["block"] != 1 {
		t.Errorf("scored = %d %v, want 3 (allow 2, block 1)", got.Scored, got.ScoredByAction)
	}
	if got.SkippedCallLimit != 3 || got.SkippedCallLimitWithheld != 1 {
		t.Errorf("skippedCallLimit = %d (withheld %d), want 3 (withheld 1)", got.SkippedCallLimit, got.SkippedCallLimitWithheld)
	}
	if got.SkippedDailyQuota != 1 || got.SkippedDailyQuotaWithheld != 1 {
		t.Errorf("skippedDailyQuota = %d (withheld %d), want 1 (withheld 1)", got.SkippedDailyQuota, got.SkippedDailyQuotaWithheld)
	}
	if got.Failed != 4 || got.FailedClosed != 2 {
		t.Errorf("failed = %d (closed %d), want 4 (closed 2)", got.Failed, got.FailedClosed)
	}
	wantCauses := map[string]int{"timeout": 1, "pass_stopped": 1, "http_502": 1, ioscanClassifierCauseUnrecorded: 1}
	if len(got.FailedByCause) != len(wantCauses) {
		t.Errorf("failedByCause = %v, want %v", got.FailedByCause, wantCauses)
	}
	for cause, n := range wantCauses {
		if got.FailedByCause[cause] != n {
			t.Errorf("failedByCause[%s] = %d, want %d", cause, got.FailedByCause[cause], n)
		}
	}
	if got.Other != 0 {
		t.Errorf("other = %d, want 0", got.Other)
	}
}

func TestBuildIoscanClassifierOutcomesUnknownSkipReasonIsOther(t *testing.T) {
	now := time.Now().UTC()
	got := buildIoscanClassifierOutcomes([]AuditEntry{
		ioscanClassifierEntry(now, "rule=semantic_classifier, action=skip, reason=something_new"),
	}, now.Add(-time.Hour), 1)
	if got.Total != 1 || got.Other != 1 || got.Scored != 0 || got.Failed != 0 {
		t.Errorf("got %+v, want one entry counted as other", got)
	}
}

func ioscanClassifierOutcomesServer(t *testing.T, auditPath string) *Server {
	t.Helper()
	prev := ioscanClassifierOutcomesAuditPath
	ioscanClassifierOutcomesAuditPath = auditPath
	t.Cleanup(func() { ioscanClassifierOutcomesAuditPath = prev })
	return &Server{audit: &AuditLog{}, deps: &Dependencies{Config: &config.Config{}}}
}

func getIoscanClassifierOutcomes(t *testing.T, s *Server, query, role string) (*httptest.ResponseRecorder, IoscanClassifierOutcomes) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/ioscan/classifier-outcomes"+query, nil)
	if role != "" {
		req.Header.Set("X-Hive-Role", role)
	}
	rec := httptest.NewRecorder()
	s.handleIoscanClassifierOutcomes(rec, req)
	var body IoscanClassifierOutcomes
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v\n%s", err, rec.Body.String())
		}
	}
	return rec, body
}

func TestIoscanClassifierOutcomesEndpointReadsAuditFile(t *testing.T) {
	now := time.Now().UTC()
	p := writeAuditFixture(t, t.TempDir(), ioscanClassifierOutcomesFixture(now))
	s := ioscanClassifierOutcomesServer(t, p)

	rec, got := getIoscanClassifierOutcomes(t, s, "", config.RoleReadWrite)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got.Hours != 24 || got.Total != 11 || got.Scored != 3 || got.SkippedCallLimit != 3 || got.SkippedDailyQuota != 1 || got.Failed != 4 {
		t.Errorf("default window: %+v", got)
	}
	if got.FailedByCause["timeout"] != 1 {
		t.Errorf("failedByCause = %v, want timeout 1", got.FailedByCause)
	}

	// A 48 hour window takes in the 30 hour old budget_exhausted skip.
	_, got = getIoscanClassifierOutcomes(t, s, "?hours=48", config.RoleReadWrite)
	if got.Hours != 48 || got.Total != 12 || got.SkippedCallLimit != 4 {
		t.Errorf("48h window: %+v", got)
	}

	// The window is clamped to the audit log's retention.
	_, got = getIoscanClassifierOutcomes(t, s, "?hours=100000", config.RoleReadWrite)
	if got.Hours != ioscanClassifierOutcomesMaxHours {
		t.Errorf("hours = %d, want clamp to %d", got.Hours, ioscanClassifierOutcomesMaxHours)
	}

	for _, bad := range []string{"?hours=0", "?hours=-3", "?hours=abc"} {
		if rec, _ := getIoscanClassifierOutcomes(t, s, bad, config.RoleReadWrite); rec.Code != http.StatusBadRequest {
			t.Errorf("%s → %d, want 400", bad, rec.Code)
		}
	}
}

func TestIoscanClassifierOutcomesFallsBackToRingWithoutFile(t *testing.T) {
	s := ioscanClassifierOutcomesServer(t, filepath.Join(t.TempDir(), "never-written.jsonl"))
	s.audit.Log("scanner", ioscanClassifierAuditAction, "rule=semantic_classifier, action=skip, reason=budget_exhausted", "scanner")
	s.audit.Log("scanner", ioscanClassifierAuditAction, "rule=semantic_classifier, score=0.10, category=benign, action=allow", "scanner")
	s.audit.Log("alice", "config_governor_security", "section=security", "")

	rec, got := getIoscanClassifierOutcomes(t, s, "", config.RoleReadWrite)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got.Total != 2 || got.Scored != 1 || got.SkippedCallLimit != 1 {
		t.Errorf("ring fallback: %+v, want one scored and one call-limit skip", got)
	}
}

func TestIoscanClassifierOutcomesRoleGate(t *testing.T) {
	s := ioscanClassifierOutcomesServer(t, "")
	for _, role := range []string{"", config.RoleRead} {
		if rec, _ := getIoscanClassifierOutcomes(t, s, "", role); rec.Code != http.StatusForbidden {
			t.Errorf("role %q → status %d, want 403", role, rec.Code)
		}
	}
}

func TestIoscanClassifierOutcomesRouteRegistered(t *testing.T) {
	s := newTestServer()
	s.RegisterAPI(&Dependencies{Config: &config.Config{}})
	req := httptest.NewRequest(http.MethodGet, "/api/ioscan/classifier-outcomes", nil)
	req.Header.Set("X-Hive-Role", config.RoleReadWrite)
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/ioscan/classifier-outcomes via mux → %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

// The Input Defense card loads the counts and renders every outcome, with the
// unscored share called out (#20765).
func TestInputDefenseCardShowsClassifierOutcomes(t *testing.T) {
	html := indexHTML(t)
	body := extractJSFunction(t, html, "renderGovSecurity")
	if !strings.Contains(body, `id="ioscan-classifier-outcomes-host"`) || !strings.Contains(body, "setTimeout(loadIoscanClassifierOutcomes, 0)") {
		t.Fatal("renderGovSecurity does not load classifier outcomes into the Input Defense card")
	}
	if loader := jsFunc(t, html, "loadIoscanClassifierOutcomes"); !strings.Contains(loader, "/api/ioscan/classifier-outcomes") {
		t.Fatal("loadIoscanClassifierOutcomes does not fetch /api/ioscan/classifier-outcomes")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH; the classifier outcome rendering was NOT executed by this run")
	}
	script := jsFunc(t, html, "esc") + "\n" + jsFunc(t, html, "renderIoscanClassifierOutcomes") + "\n" + ioscanClassifierOutcomesRenderAssertions
	path := filepath.Join(t.TempDir(), "outcomes.js")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, path).CombinedOutput(); err != nil {
		t.Fatalf("classifier outcome rendering check failed:\n%s", strings.TrimSpace(string(out)))
	}
}

const ioscanClassifierOutcomesRenderAssertions = `
let fails = 0;
function check(name, cond) { if (!cond) { fails++; console.log('FAIL ' + name); } }

const empty = renderIoscanClassifierOutcomes({ hours: 24, total: 0 });
check('zero outcomes say so', empty.includes('No classifier outcomes in the last 24 hours'));

const html = renderIoscanClassifierOutcomes({
  hours: 24, total: 10, scored: 2, skippedCallLimit: 5, skippedCallLimitWithheld: 3, skippedDailyQuota: 1,
  failed: 2, failedClosed: 1, failedByCause: { timeout: 1, '<b>x</b>': 1 },
});
check('unscored share is called out', html.includes('8 of 10 classifier outcomes (80%)'));
check('scored row', html.includes('<td>Scored</td><td>2</td>'));
check('call limit row', html.includes('budget_exhausted') && html.includes('<td>5</td><td>3 withheld (fail closed), 2 passed on unscored</td>'));
check('daily quota row', html.includes('Skipped: daily quota</td><td>1</td><td>0 withheld (fail closed), 1 passed on unscored</td>'));
check('failed row with causes', html.includes('<td>Failed</td><td>2</td>') && html.includes('timeout 1') && html.includes('1 withheld'));
check('causes are escaped', !html.includes('<b>x</b>') && html.includes('&lt;b&gt;x&lt;/b&gt;'));

const allScored = renderIoscanClassifierOutcomes({ hours: 24, total: 3, scored: 3, failedByCause: {} });
check('all scored is not a warning', allScored.includes('All 3 classifier outcomes') && !allScored.includes('warn'));

if (fails) { console.log(fails + ' classifier outcome rendering assertion(s) failed'); process.exit(1); }
`
