package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Focused desktop widgets (RFC #22969 S-51 follow-up): the five panel handlers.
// Each is aggregate-only, read-only, and admitted by the widget token exactly
// like /api/widget/summary and /api/widget/skin.

// widgetPanelRoutes is the focused-panel path → handler map every test walks.
// The paths are the same ones widgetReadPaths admits. The values are method
// expressions so a test can call the handler directly on its own server, the
// way the skin tests do.
var widgetPanelRoutes = map[string]func(*Server, http.ResponseWriter, *http.Request){
	widgetActivityPath:     (*Server).handleWidgetActivity,
	widgetCostPath:         (*Server).handleWidgetCost,
	widgetGovernorPath:     (*Server).handleWidgetGovernor,
	widgetContributorsPath: (*Server).handleWidgetContributors,
	widgetCustomersPath:    (*Server).handleWidgetCustomers,
}

func TestWidgetPanelsAdmitOnlyTheWidgetToken(t *testing.T) {
	s := serverWithWidgetToken(t)
	token := mintWidgetTokenAsOwner(t, s)["token"].(string)
	h := s.Handler()

	for path := range widgetPanelRoutes {
		// The dedicated header admits a GET.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set(widgetTokenHeader, token)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s with widget token = %d, want 200; body=%q", path, rec.Code, rec.Body.String())
		}

		// No token, and the token in Authorization, are both refused.
		for _, bearer := range []bool{false, true} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if bearer {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("GET %s (authorization=%v) = %d, want 401", path, bearer, rec.Code)
			}
		}

		// A non-GET method is never admitted, even with a valid token.
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Header.Set(widgetTokenHeader, token)
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			t.Errorf("POST %s with widget token = 200, want a refusal", path)
		}
	}
}

func TestWidgetPanelsShape(t *testing.T) {
	s := govServer(t)

	for path, keys := range map[string][]string{
		widgetActivityPath:     {"available", "windowHours", "prsOpened", "issuesCreated", "merged", "closed", "sparkline", "recentRuns"},
		widgetCostPath:         {"available", "totalUsd", "hourUsd", "dayUsd", "weekUsd", "monthUsd", "budgetPctUsed", "projectedPct", "windowHours", "sparkline"},
		widgetGovernorPath:     {"available", "active", "mode", "budget", "hold", "suppressedLanes"},
		widgetContributorsPath: {"available", "registered", "online", "active", "abandoned", "totalPrs", "top"},
		widgetCustomersPath:    {"derived", "total", "new7d", "new30d", "growthPct", "active7d", "active30d", "byTag", "satisfaction", "sparkline"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		widgetPanelRoutes[path](s, rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", path, rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s decode: %v", path, err)
		}
		for _, k := range keys {
			if _, ok := body[k]; !ok {
				t.Errorf("%s missing %q: %v", path, k, body)
			}
		}
	}
}

// aggregateCustomersService is the customers adapter's aggregate-only face,
// without implementing the whole people store (the embedded fake stands in for
// it). It returns only the numeric aggregate.
type aggregateCustomersService struct {
	fakeCustomersService
	agg CustomerAggregate
}

func (a *aggregateCustomersService) CustomerAggregate() (CustomerAggregate, bool) {
	return a.agg, true
}

// TestWidgetCustomersCarriesOnlyAggregates pins the data-sharing rule at the
// handler boundary: the customers panel emits counts and distributions only,
// so no identifier — however the service is seeded — can reach the payload.
func TestWidgetCustomersCarriesOnlyAggregates(t *testing.T) {
	s := govServer(t)
	s.SetCustomersService(&aggregateCustomersService{agg: CustomerAggregate{
		Total:        42,
		New7d:        3,
		New30d:       9,
		Previous30d:  6,
		Active7d:     11,
		Active30d:    20,
		ByTag:        map[string]int{"customer": 30, "prospect": 12},
		Satisfaction: map[string]int{"satisfied": 10, "neutral": 22, "at_risk": 4, "unknown": 6},
		Sparkline:    []int{0, 1, 0, 2, 3},
	}})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetCustomersPath, nil)
	s.handleWidgetCustomers(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("customers = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["derived"] != true {
		t.Errorf("derived label = %v, want true", body["derived"])
	}
	// Growth is 9 vs 6 → +50%.
	if got, _ := body["growthPct"].(float64); got < 49.9 || got > 50.1 {
		t.Errorf("growthPct = %v, want 50", body["growthPct"])
	}
	// Structural guard: only aggregate keys, none naming an identifier.
	allowed := map[string]bool{
		"derived": true, "total": true, "new7d": true, "new30d": true, "previous30d": true,
		"growthPct": true, "active7d": true, "active30d": true, "byTag": true,
		"satisfaction": true, "pendingSuggestions": true, "sparkline": true,
	}
	for k := range body {
		if !allowed[k] {
			t.Errorf("customers payload carries unexpected key %q (aggregate-only invariant)", k)
		}
	}
	raw := strings.ToLower(rec.Body.String())
	for _, forbidden := range []string{"name", "domain", "email", "identity", "login", "repo", "github"} {
		if strings.Contains(raw, `"`+forbidden) {
			t.Errorf("customers payload carries forbidden field %q: %s", forbidden, rec.Body.String())
		}
	}
}

// TestWidgetCustomersWithoutServiceIsDerivedAndEmpty: a hive with the people
// store off still gets a valid, derived-labelled, empty aggregate so the widget
// renders its plain fallback rather than an error.
func TestWidgetCustomersWithoutServiceIsDerivedAndEmpty(t *testing.T) {
	s := govServer(t)
	s.SetCustomersService(nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetCustomersPath, nil)
	s.handleWidgetCustomers(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("customers = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["derived"] != true {
		t.Errorf("derived = %v, want true", body["derived"])
	}
	if total, _ := body["total"].(float64); total != 0 {
		t.Errorf("total = %v, want 0", body["total"])
	}
}

// TestWidgetPanelsOfflineAreValidJSON keeps the widget's plain fallback honest:
// with no status snapshot the handlers still answer 200 with available=false.
func TestWidgetPanelsOfflineAreValidJSON(t *testing.T) {
	s := govServer(t)
	s.statusMu.Lock()
	s.status = nil
	s.statusMu.Unlock()

	for path := range widgetPanelRoutes {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		widgetPanelRoutes[path](s, rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s offline = %d: %s", path, rec.Code, rec.Body.String())
		}
		if !json.Valid(rec.Body.Bytes()) {
			t.Errorf("%s offline body is not valid JSON", path)
		}
	}
}
