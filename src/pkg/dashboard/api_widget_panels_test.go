package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Focused desktop widgets (RFC #22969 S-51 follow-up): the five panel handlers.
// Each is aggregate-only, read-only, and admitted by the widget token exactly
// like /api/widget/summary and /api/widget/skin.

// widgetPanelRoutes is the focused-panel path → handler map every test walks.
// The paths are the same ones widgetReadPaths admits. The values are method
// expressions so a test can call the handler directly on its own server, the
// way the skin tests do.
var widgetPanelRoutes = map[string]func(*Server, http.ResponseWriter, *http.Request){
	widgetActivityPath:       (*Server).handleWidgetActivity,
	widgetCostPath:           (*Server).handleWidgetCost,
	widgetGovernorPath:       (*Server).handleWidgetGovernor,
	widgetContributorsPath:   (*Server).handleWidgetContributors,
	widgetCustomersPath:      (*Server).handleWidgetCustomers,
	widgetActivityDetailPath: (*Server).handleWidgetActivityDetail,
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
		widgetActivityPath:       {"available", "windowHours", "prsOpened", "issuesCreated", "merged", "closed", "sparkline", "recentRuns"},
		widgetCostPath:           {"available", "totalUsd", "hourUsd", "dayUsd", "weekUsd", "monthUsd", "budgetPctUsed", "projectedPct", "windowHours", "sparkline"},
		widgetGovernorPath:       {"available", "active", "mode", "budget", "hold", "suppressedLanes"},
		widgetContributorsPath:   {"available", "registered", "online", "active", "abandoned", "totalPrs", "top"},
		widgetCustomersPath:      {"derived", "total", "new7d", "new30d", "growthPct", "active7d", "active30d", "byTag", "satisfaction", "sparkline"},
		widgetActivityDetailPath: {"available", "lanes", "backlog", "needsHuman", "onHold", "moving", "total", "truncated", "items"},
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

// seedWidgetTrackerCache stores a ready stage-tracker payload in the server's
// memo cache and gives the server a status snapshot, so the activity-detail
// handler reads it without building the live tracker (which its test deps do
// not wire). The cache is fresh, so stageTrackerPayloadFrom serves it as-is.
func seedWidgetTrackerCache(t *testing.T, s *Server, resp StageTrackerResponse) {
	t.Helper()
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal tracker: %v", err)
	}
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{body: body, etag: "test", generatedAt: time.Now().UTC()}
	s.stageTrackerCacheMu.Unlock()
	s.statusMu.Lock()
	s.status = &StatusPayload{}
	s.statusMu.Unlock()
}

func callWidgetActivityDetail(t *testing.T, s *Server) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetActivityDetailPath, nil)
	s.handleWidgetActivityDetail(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("activity-detail = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

// TestWidgetActivityDetailLanesMirrorTheMonitorStrip pins the lane sequence to
// the Activity Monitor's chevron columns: Open → Actionable → Claimed →
// PR in progress → CI / Review → Merge queue → Merged (the trackerColumn*
// numbers), so the widget never invents a taxonomy of its own.
func TestWidgetActivityDetailLanesMirrorTheMonitorStrip(t *testing.T) {
	s := govServer(t)
	body := callWidgetActivityDetail(t, s)
	lanes, _ := body["lanes"].([]any)
	want := []struct {
		number float64
		name   string
	}{
		{0, "Open"}, {10, "Actionable"}, {20, "Claimed"}, {30, "PR in progress"},
		{50, "CI / Review"}, {80, "Merge queue"}, {110, "Merged"},
	}
	if len(lanes) != len(want) {
		t.Fatalf("lanes = %d, want %d: %v", len(lanes), len(want), lanes)
	}
	for i, w := range want {
		lane, _ := lanes[i].(map[string]any)
		if num, _ := lane["number"].(float64); num != w.number {
			t.Errorf("lane %d number = %v, want %v", i, lane["number"], w.number)
		}
		if name, _ := lane["name"].(string); name != w.name {
			t.Errorf("lane %d name = %q, want %q", i, lane["name"], w.name)
		}
	}
}

// TestWidgetActivityDetailCountsNeedsHuman: needs-human items are flagged on
// the item, first in the list, and counted in the header; a normal item keeps
// its lane index and age. The header counts the monitor's rows.
func TestWidgetActivityDetailCountsNeedsHuman(t *testing.T) {
	s := govServer(t)
	now := time.Now().UTC()
	since := now.Add(-5 * time.Minute)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		NeedsHuman: 1,
		OnHold:     0,
		Items: []StageTrackerItem{
			{Repo: "org/repo", Number: 1, Kind: "issue", Title: "claimed issue", Stage: 20, StageSince: &since},
			{Repo: "org/repo", Number: 2, Kind: "pr", Title: "normal PR", Stage: 30, StageSince: &since},
			{Repo: "org/repo", Number: 3, Kind: "pr", Title: "asking PR", Stage: 100,
				NeedsHuman: true, NeedsHumanWhy: &StageTrackerNeedsHumanWhy{Reason: "needs approval"}, StageSince: &since},
		},
	})

	body := callWidgetActivityDetail(t, s)
	if got, _ := body["needsHuman"].(float64); got != 1 {
		t.Errorf("header needsHuman = %v, want 1", body["needsHuman"])
	}
	if got, _ := body["backlog"].(float64); got != 3 {
		t.Errorf("backlog = %v, want 3", body["backlog"])
	}
	if got, _ := body["moving"].(float64); got != 2 {
		t.Errorf("moving = %v, want 2", body["moving"])
	}
	items, _ := body["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("items = %d, want 3", len(items))
	}
	first, _ := items[0].(map[string]any)
	if nh, _ := first["needsHuman"].(bool); !nh {
		t.Errorf("first item should be the needs-human item: %v", first)
	}
	if reason, _ := first["needsHumanReason"].(string); reason != "needs approval" {
		t.Errorf("needsHumanReason = %q, want %q", reason, "needs approval")
	}
	// Stage 100 (merge queue) resolves to the Merge gate lane (index 5).
	if lane, _ := first["lane"].(float64); lane != 5 {
		t.Errorf("needs-human item lane = %v, want 5", first["lane"])
	}
	if name, _ := first["laneName"].(string); name != "Merge queue" {
		t.Errorf("laneName = %q, want %q", name, "Merge queue")
	}
	if age, _ := first["ageSeconds"].(float64); age < 290 || age > 320 {
		t.Errorf("ageSeconds = %v, want ~300", first["ageSeconds"])
	}
	// The claimed issue sits at Claimed (index 2); the normal PR at PR in
	// progress (index 3).
	two, _ := items[1].(map[string]any)
	if lane, _ := two["lane"].(float64); lane != 3 {
		t.Errorf("normal PR lane = %v, want 3", two["lane"])
	}
	three, _ := items[2].(map[string]any)
	if lane, _ := three["lane"].(float64); lane != 2 {
		t.Errorf("claimed issue lane = %v, want 2", three["lane"])
	}
}

// TestWidgetActivityDetailBoundsItemCount: a big queue is truncated to the
// named bound while the header counts still describe the whole queue.
func TestWidgetActivityDetailBoundsItemCount(t *testing.T) {
	s := govServer(t)
	total := widgetActivityDetailMaxItems + 5
	items := make([]StageTrackerItem, 0, total)
	for i := 0; i < total; i++ {
		items = append(items, StageTrackerItem{Repo: "org/repo", Number: i + 1, Kind: "issue", Title: "item", Stage: 10})
	}
	seedWidgetTrackerCache(t, s, StageTrackerResponse{Items: items})

	body := callWidgetActivityDetail(t, s)
	got, _ := body["items"].([]any)
	if len(got) != widgetActivityDetailMaxItems {
		t.Errorf("items = %d, want bound %d", len(got), widgetActivityDetailMaxItems)
	}
	if trunc, _ := body["truncated"].(bool); !trunc {
		t.Errorf("truncated = %v, want true", body["truncated"])
	}
	if tot, _ := body["total"].(float64); tot != float64(total) {
		t.Errorf("total = %v, want %d", body["total"], total)
	}
	if mv, _ := body["moving"].(float64); mv != float64(total) {
		t.Errorf("moving = %v, want %d", body["moving"], total)
	}
}

// TestWidgetActivityDetailCountsMonitorRows: the widget's queue is the
// Activity Monitor's row count, not len(items) (hivecommons/hive#23622). A PR
// drawn on its issue's row is one line — the issue's, carrying the PR's lane,
// age and ask — and a standing meta issue is no line at all, even when it
// wears needs-human.
func TestWidgetActivityDetailCountsMonitorRows(t *testing.T) {
	s := govServer(t)
	now := time.Now().UTC()
	issueSince := now.Add(-10 * time.Minute)
	prSince := now.Add(-2 * time.Minute)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		NeedsHuman: 2,
		Rows:       2,
		Items: []StageTrackerItem{
			{Repo: "org/repo", Number: 1, Kind: "issue", Title: "covered issue", Stage: 10, StageSince: &issueSince},
			{Repo: "org/repo", Number: 2, Kind: "pr", Title: "its PR", Stage: 50, NestedUnder: 1, StageSince: &prSince,
				NeedsHuman: true, NeedsHumanWhy: &StageTrackerNeedsHumanWhy{Reason: "needs approval"}},
			{Repo: "org/repo", Number: 3, Kind: "issue", Title: "Dependency Dashboard", Bucket: repoWorkBucketDependencyDashboard, NeedsHuman: true},
			{Repo: "org/repo", Number: 4, Kind: "issue", Title: "claimed issue", Stage: 20, StageSince: &issueSince},
		},
	})

	body := callWidgetActivityDetail(t, s)
	for field, want := range map[string]float64{"total": 2, "backlog": 2, "needsHuman": 1, "moving": 1, "onHold": 0} {
		if got, _ := body[field].(float64); got != want {
			t.Errorf("%s = %v, want %v", field, body[field], want)
		}
	}
	if trunc, _ := body["truncated"].(bool); trunc {
		t.Errorf("truncated = true with every row listed")
	}
	items, _ := body["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items = %d, want the 2 monitor rows: %v", len(items), items)
	}
	first, _ := items[0].(map[string]any)
	if num, _ := first["number"].(float64); num != 1 || first["kind"] != "issue" {
		t.Fatalf("first row = %v, want issue #1 (its PR's ask leads)", first)
	}
	if pr, _ := first["pr"].(float64); pr != 2 {
		t.Errorf("pr = %v, want 2 (the PR drawn on the row)", first["pr"])
	}
	if nh, _ := first["needsHuman"].(bool); !nh || first["needsHumanReason"] != "needs approval" {
		t.Errorf("row needsHuman/reason = %v/%v, want the nested PR's ask", first["needsHuman"], first["needsHumanReason"])
	}
	if lane, _ := first["lane"].(float64); lane != 4 || first["laneName"] != "CI / Review" {
		t.Errorf("row lane = %v %v, want the PR's CI / Review (4)", first["lane"], first["laneName"])
	}
	if age, _ := first["ageSeconds"].(float64); age < 110 || age > 140 {
		t.Errorf("ageSeconds = %v, want the PR's ~120", first["ageSeconds"])
	}
	second, _ := items[1].(map[string]any)
	if num, _ := second["number"].(float64); num != 4 {
		t.Errorf("second row = %v, want issue #4", second)
	}
	if _, ok := second["pr"]; ok {
		t.Errorf("a row with no PR drawn on it names one: %v", second)
	}
}
