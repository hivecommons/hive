package dashboard

// The required-check drift rows split by audience
// (hivecommons/hive#25813 review): the PUBLIC /api/health/deep endpoint
// serves only the aggregate counts, because the per-repo findings name
// managed repositories, their required contexts and workflow job names —
// and on unknown rows the raw GitHub read error — which is not for an
// unauthenticated caller. The authenticated status payload's health summary
// keeps one row per affected repo with the exact pair and recommendation,
// marked "unknown" exactly as the deep endpoint marks its aggregate when
// nothing could be evaluated.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/checkdrift"
)

func TestRequiredCheckDriftDeepEndpointServesOnlyTheAggregate(t *testing.T) {
	t.Cleanup(func() { checkdrift.Replace(nil) })
	checkdrift.Replace([]checkdrift.Finding{
		{
			Repo: "acme/secret-widget",
			Mismatches: []checkdrift.Mismatch{{
				Required:       "test (22)",
				Kind:           checkdrift.KindMatrixDetail,
				Recommendation: "branch protection requires \"test (22)\" but the workflow publishes \"test (ubuntu-latest, 22)\"",
			}},
		},
		{
			Repo:    "acme/unreadable",
			Unknown: true,
			Detail:  "branch protection could not be read: GET https://api.github.com/repos/acme/unreadable/branches/main/protection: 403",
		},
	})
	srv := newFullServer(t)
	srv.MarkReady()
	srv.UpdateStatus(minimalPayload())

	w := httptest.NewRecorder()
	srv.handleHealthDeep(w, httptest.NewRequest(http.MethodGet, "/api/health/deep", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", w.Code)
	}
	body := w.Body.String()
	for _, leak := range []string{"acme/secret-widget", "acme/unreadable", "test (22)", "test (ubuntu-latest, 22)", "api.github.com"} {
		if strings.Contains(body, leak) {
			t.Fatalf("public /api/health/deep leaks %q:\n%s", leak, body)
		}
	}
	var result struct {
		Checks map[string]struct {
			Status string `json:"status"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if err := json.NewDecoder(strings.NewReader(body)).Decode(&result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	agg, ok := result.Checks["required_check_drift"]
	if !ok {
		t.Fatalf("no required_check_drift aggregate in /api/health/deep: %+v", result.Checks)
	}
	if agg.Status != "warn" ||
		!strings.Contains(agg.Detail, "managed repos requiring a check context no workflow publishes: 1") ||
		!strings.Contains(agg.Detail, "repos with unreadable branch protection: 1") {
		t.Fatalf("aggregate = %+v, want warn naming both counts", agg)
	}
}

func TestRequiredCheckDriftSummaryCarriesPerRepoRows(t *testing.T) {
	t.Cleanup(func() { checkdrift.Replace(nil) })
	checkdrift.Replace([]checkdrift.Finding{
		{
			Repo: "acme/secret-widget",
			Mismatches: []checkdrift.Mismatch{{
				Required:       "test (22)",
				Kind:           checkdrift.KindMatrixDetail,
				Recommendation: "branch protection requires \"test (22)\" but the workflow publishes \"test (ubuntu-latest, 22)\"",
			}},
		},
		{Repo: "acme/unreadable", Unknown: true, Detail: "branch protection could not be read"},
	})
	srv := newFullServer(t)

	rows := map[string]string{}
	for _, c := range healthChecksOf(t, srv) {
		if strings.HasPrefix(c.Name, "required_check_drift:") {
			rows[c.Name] = c.Status
		}
	}
	if len(rows) != 2 {
		t.Fatalf("drift rows = %+v, want one per affected repo", rows)
	}
	if rows["required_check_drift:acme/secret-widget"] != "warn" {
		t.Fatalf("drift row status = %+v, want warn for the drifted repo", rows)
	}
	if rows["required_check_drift:acme/unreadable"] != "unknown" {
		t.Fatalf("unknown row status = %+v, want unknown (never a warn, matching the deep endpoint)", rows)
	}
}
