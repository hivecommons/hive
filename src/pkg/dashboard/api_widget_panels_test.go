package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/rotation"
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
		widgetActivityPath:       {"available", "windowHours", "since", "prsOpened", "issuesCreated", "merged", "closed", "bucketSeconds", "sparkline", "sparklinePartialOmitted", "runsKnown", "recentRuns"},
		widgetCostPath:           {"available", "totalUsd", "hourUsd", "dayUsd", "weekUsd", "monthUsd", "budgetPctUsed", "projectedPct", "windowHours", "sparkline", "usage"},
		widgetGovernorPath:       {"available", "active", "mode", "budget", "hold", "suppressedLanes", "backlogIssues", "backlogPRs", "needsHuman", "usage"},
		widgetContributorsPath:   {"available", "registered", "online", "active", "abandoned", "totalPrs", "top"},
		widgetCustomersPath:      {"derived", "total", "new7d", "new30d", "growthPct", "active7d", "active30d", "byTag", "satisfaction", "sparkline"},
		widgetActivityDetailPath: {"available", "lanes", "backlog", "backlogIssues", "backlogPRs", "needsHuman", "onHold", "moving", "total", "truncated", "items"},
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
		"sparklinePartialOmitted": true,
	}
	for k := range body {
		if !allowed[k] {
			t.Errorf("customers payload carries unexpected key %q (aggregate-only invariant)", k)
		}
	}
	// The trailing, still-filling day is dropped and reported.
	if got, _ := body["sparklinePartialOmitted"].(bool); !got {
		t.Errorf("sparklinePartialOmitted = %v, want true", body["sparklinePartialOmitted"])
	}
	if sp, _ := body["sparkline"].([]any); len(sp) != 4 {
		t.Errorf("sparkline length = %d, want the trimmed 4", len(sp))
	}
	raw := strings.ToLower(rec.Body.String())
	for _, forbidden := range []string{"\"name", "\"domain", "\"email", "\"identity", "\"login", "\"repo", "\"github"} {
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
	// The paired PR's title rides along so the widget can draw both identities:
	// the issue's own title stays on line 1, the PR's on line 2.
	if title, _ := first["prTitle"].(string); title != "its PR" {
		t.Errorf("prTitle = %q, want %q (the paired PR's title)", first["prTitle"], "its PR")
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
	if _, ok := second["prTitle"]; ok {
		t.Errorf("an unpaired row must not carry a prTitle: %v", second)
	}
}

// TestWidgetActivityDetailPRWithoutKnownIssueStaysSingle: a PR nested under an
// issue the tracker does not draw as a row must not fabricate a pair — it
// stays one single-entry row, and no prTitle is invented.
func TestWidgetActivityDetailPRWithoutKnownIssueStaysSingle(t *testing.T) {
	s := govServer(t)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		Items: []StageTrackerItem{
			{Repo: "org/repo", Number: 7, Kind: "pr", Title: "orphan PR", Stage: 50, NestedUnder: 999},
		},
	})

	body := callWidgetActivityDetail(t, s)
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %d, want the single PR row: %v", len(items), items)
	}
	row, _ := items[0].(map[string]any)
	if num, _ := row["number"].(float64); num != 7 || row["kind"] != "pr" {
		t.Errorf("row = %v, want PR #7", row)
	}
	if _, ok := row["pr"]; ok {
		t.Errorf("a PR with no known issue must not borrow a pair: %v", row)
	}
	if _, ok := row["prTitle"]; ok {
		t.Errorf("a PR with no known issue must not name a paired title: %v", row)
	}
}

// TestWidgetActivityDetailCarriesRowClaimant: the row payload carries who
// holds a live claim — kind (hive / clanker / human), compact name and claim
// age — from the same claim record the Activity Monitor renders. An unheld
// row carries none of the claimant fields, a person claim is never mislabeled
// clanker, a claim past its expiry carries nothing (an expired claim is not
// "working"), and a folded row names the paired PR's holder when the issue
// itself is unheld — the same ride-along precedence the decision uses.
func TestWidgetActivityDetailCarriesRowClaimant(t *testing.T) {
	s := govServer(t)
	now := time.Now().UTC()
	claimedAt := now.Add(-12 * time.Minute)
	expiredAt := now.Add(-time.Minute)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		Items: []StageTrackerItem{
			{Repo: "org/repo", Number: 1, Kind: "issue", Title: "clanker-held", Stage: 20, StageSince: &claimedAt,
				Claimant: &StageTrackerClaimant{Kind: claimantKindClanker, Login: "honeycomb", Since: &claimedAt}},
			{Repo: "org/repo", Number: 2, Kind: "issue", Title: "human-held", Stage: 20, StageSince: &claimedAt,
				Claimant: &StageTrackerClaimant{Kind: claimantKindPerson, Login: "alice", Since: &claimedAt}},
			{Repo: "org/repo", Number: 3, Kind: "issue", Title: "unheld", Stage: 10, StageSince: &claimedAt},
			{Repo: "org/repo", Number: 4, Kind: "issue", Title: "expired claim", Stage: 20, StageSince: &claimedAt,
				Claimant: &StageTrackerClaimant{Kind: claimantKindClanker, Login: "stale", Since: &claimedAt, ExpiresAt: &expiredAt}},
			{Repo: "org/repo", Number: 5, Kind: "issue", Title: "covered issue", Stage: 10, StageSince: &claimedAt},
			{Repo: "org/repo", Number: 6, Kind: "pr", Title: "its PR", Stage: 30, NestedUnder: 5, StageSince: &claimedAt,
				Claimant: &StageTrackerClaimant{Kind: claimantKindHiveAgent, Agent: "quality", Since: &claimedAt}},
		},
	})

	body := callWidgetActivityDetail(t, s)
	items, _ := body["items"].([]any)
	if len(items) != 5 {
		t.Fatalf("items = %d, want the 5 monitor rows: %v", len(items), items)
	}
	byTitle := map[string]map[string]any{}
	for _, raw := range items {
		it, _ := raw.(map[string]any)
		if title, _ := it["title"].(string); title != "" {
			byTitle[title] = it
		}
	}
	claimantKeys := []string{"claimantKind", "claimantName", "claimantAgeSeconds"}

	clanker := byTitle["clanker-held"]
	if clanker == nil {
		t.Fatal("clanker-held row missing from the payload")
	}
	if kind, _ := clanker["claimantKind"].(string); kind != "clanker" {
		t.Errorf("clanker-held claimantKind = %v, want clanker", clanker["claimantKind"])
	}
	if name, _ := clanker["claimantName"].(string); name != "honeycomb" {
		t.Errorf("clanker-held claimantName = %v, want honeycomb", clanker["claimantName"])
	}
	if age, _ := clanker["claimantAgeSeconds"].(float64); age < 710 || age > 730 {
		t.Errorf("clanker-held claimantAgeSeconds = %v, want ~720", clanker["claimantAgeSeconds"])
	}

	human := byTitle["human-held"]
	if human == nil {
		t.Fatal("human-held row missing from the payload")
	}
	if kind, _ := human["claimantKind"].(string); kind != "human" {
		t.Errorf("human-held claimantKind = %v, want human (a person claim is never mislabeled clanker)", human["claimantKind"])
	}
	if name, _ := human["claimantName"].(string); name != "alice" {
		t.Errorf("human-held claimantName = %v, want alice", human["claimantName"])
	}

	for title, row := range map[string]map[string]any{"unheld": byTitle["unheld"], "expired claim": byTitle["expired claim"]} {
		if row == nil {
			t.Fatalf("%s row missing from the payload", title)
		}
		for _, key := range claimantKeys {
			if _, ok := row[key]; ok {
				t.Errorf("%s row carries %s = %v; an unheld or expired claim must carry no claimant fields", title, key, row[key])
			}
		}
	}

	covered := byTitle["covered issue"]
	if covered == nil {
		t.Fatal("covered issue row missing from the payload")
	}
	if kind, _ := covered["claimantKind"].(string); kind != "hive" {
		t.Errorf("covered issue claimantKind = %v, want hive (the paired PR's holder)", covered["claimantKind"])
	}
	if name, _ := covered["claimantName"].(string); name != "quality" {
		t.Errorf("covered issue claimantName = %v, want quality (the paired PR's agent)", covered["claimantName"])
	}
}

func callWidgetPanel(t *testing.T, s *Server, path string, handler func(*Server, http.ResponseWriter, *http.Request)) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	handler(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d: %s", path, rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s decode: %v", path, err)
	}
	return body
}

// TestWidgetActivityDetailBacklogSplitByKind: the BP header splits the whole
// backlog into issues and PRs by Kind, defaulting an absent kind to zero.
func TestWidgetActivityDetailBacklogSplitByKind(t *testing.T) {
	s := govServer(t)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		NeedsHuman: 1,
		Items: []StageTrackerItem{
			{Kind: "issue", Number: 1},
			{Kind: "issue", Number: 2},
			{Kind: "pr", Number: 3},
			{Kind: "", Number: 4}, // unknown kind counts as neither
		},
	})
	body := callWidgetActivityDetail(t, s)
	if got, _ := body["backlogIssues"].(float64); got != 2 {
		t.Errorf("backlogIssues = %v, want 2", body["backlogIssues"])
	}
	if got, _ := body["backlogPRs"].(float64); got != 1 {
		t.Errorf("backlogPRs = %v, want 1", body["backlogPRs"])
	}
}

// TestWidgetActivityDetailBacklogSplitUnaffectedByTruncation: the split counts
// the full item set, not the 40-row list the card draws.
func TestWidgetActivityDetailBacklogSplitUnaffectedByTruncation(t *testing.T) {
	s := govServer(t)
	const issues, prs = 30, 15
	items := make([]StageTrackerItem, 0, issues+prs)
	for i := 0; i < issues; i++ {
		items = append(items, StageTrackerItem{Kind: "issue", Number: i + 1})
	}
	for i := 0; i < prs; i++ {
		items = append(items, StageTrackerItem{Kind: "pr", Number: issues + i + 1})
	}
	seedWidgetTrackerCache(t, s, StageTrackerResponse{Items: items})

	body := callWidgetActivityDetail(t, s)
	if got, _ := body["backlogIssues"].(float64); got != issues {
		t.Errorf("backlogIssues = %v, want %d", body["backlogIssues"], issues)
	}
	if got, _ := body["backlogPRs"].(float64); got != prs {
		t.Errorf("backlogPRs = %v, want %d", body["backlogPRs"], prs)
	}
	if got, _ := body["items"].([]any); len(got) != widgetActivityDetailMaxItems {
		t.Errorf("items = %d, want truncation to %d", len(got), widgetActivityDetailMaxItems)
	}
}

// TestWidgetActivityDetailBacklogSplitAbsentKinds: an empty or kind-less set
// still reports 0/0 so the widget's plain fallback renders.
func TestWidgetActivityDetailBacklogSplitAbsentKinds(t *testing.T) {
	s := govServer(t)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		Items: []StageTrackerItem{{Kind: "issue", Number: 1}},
	})
	body := callWidgetActivityDetail(t, s)
	if got, _ := body["backlogIssues"].(float64); got != 1 {
		t.Errorf("backlogIssues = %v, want 1", body["backlogIssues"])
	}
	if got, _ := body["backlogPRs"].(float64); got != 0 {
		t.Errorf("backlogPRs = %v, want 0", body["backlogPRs"])
	}
}

// TestWidgetActivityDetailCarriesMergedLedger pins the merge counter data:
// the widget's merged block is the durable ledger's own all-time/today count
// (the number the dashboard's Merged chip shows), and its recent list is the
// monitor's settlement union — the ledger's newest entries plus the tracker's
// recently_merged window, deduped by repo#number and carrying identities only.
func TestWidgetActivityDetailCarriesMergedLedger(t *testing.T) {
	s := govServer(t)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		Merged: StageTrackerMergedSummary{
			Today:    3,
			Total7d:  9,
			AllTime:  1234,
			TZ:       "UTC",
			DayStart: time.Now().UTC(),
			Recent: []MergedLedgerEntry{
				{Repo: "hivecommons/hive", Number: 7},
				{Repo: "acme/widgets", Number: 3},
			},
		},
		RecentlyMerged: []StageTrackerMerged{
			{Repo: "hivecommons/hive", Number: 7}, // already in the ledger: deduped
			{Repo: "acme/widgets", Number: 9},
		},
	})

	body := callWidgetActivityDetail(t, s)
	merged, ok := body["merged"].(map[string]any)
	if !ok {
		t.Fatalf("merged = %v, want the ledger block", body["merged"])
	}
	if got, _ := merged["allTime"].(float64); got != 1234 {
		t.Errorf("merged.allTime = %v, want 1234 (the ledger's count)", merged["allTime"])
	}
	if got, _ := merged["today"].(float64); got != 3 {
		t.Errorf("merged.today = %v, want 3", merged["today"])
	}
	if got, _ := merged["week"].(float64); got != 9 {
		t.Errorf("merged.week = %v, want 9 (the ledger's rolling 7-day total)", merged["week"])
	}
	if merged["tz"] != "UTC" {
		t.Errorf("merged.tz = %v, want UTC", merged["tz"])
	}
	// The card applies the ledger's midnight to a merge it watched land, so
	// the payload must carry that instant, not only the zone name.
	if ds, _ := merged["dayStart"].(string); ds == "" {
		t.Errorf("merged.dayStart = %v, want the ledger's midnight (the dashboard chip's day_start)", merged["dayStart"])
	}
	recent, _ := merged["recent"].([]any)
	if len(recent) != 3 {
		t.Fatalf("merged.recent = %v, want 3 deduped idents", merged["recent"])
	}
	first, _ := recent[0].(map[string]any)
	if first["repo"] != "hivecommons/hive" || first["number"] != float64(7) {
		t.Errorf("merged.recent[0] = %v, want hivecommons/hive#7", recent[0])
	}
	// Identities only: no PR content (title/author/url) rides in the widget.
	if strings.Contains(widgetEntryJSON(t, merged["recent"]), `"title"`) {
		t.Error("merged.recent must carry repo/number only, never PR content")
	}
}

// TestWidgetActivityDetailMergedAbsentHidesCounter pins the older-hive
// fallback: a stage-tracker payload with no merged key yields no merged block
// at all, so the widget hides its counter instead of drawing a fake zero. A
// present block with a genuine zero all-time count is still reported, because
// that is a real number, not absence.
func TestWidgetActivityDetailMergedAbsentHidesCounter(t *testing.T) {
	s := govServer(t)
	setWidgetTrackerBody(t, s, []byte(`{"items":[],"lanes":[]}`))
	body := callWidgetActivityDetail(t, s)
	if _, present := body["merged"]; present {
		t.Errorf("merged = %v, want the key absent for an older hive payload", body["merged"])
	}

	// A present ledger that has counted nothing yet is a real zero.
	seedWidgetTrackerCache(t, s, StageTrackerResponse{})
	body = callWidgetActivityDetail(t, s)
	merged, ok := body["merged"].(map[string]any)
	if !ok {
		t.Fatalf("merged = %v, want a present block for a real zero ledger", body["merged"])
	}
	if got, _ := merged["allTime"].(float64); got != 0 {
		t.Errorf("merged.allTime = %v, want 0", merged["allTime"])
	}
}

// TestWidgetActivityDetailMergedWeekOmittedWithoutWindow pins the 7-day
// counter's presence semantics: a tracker payload that has the merged block
// but no total_7d window (an older hive) omits `week`, so the widget hides
// that one counter; a genuine zero week is emitted as `"week":0` and shown.
func TestWidgetActivityDetailMergedWeekOmittedWithoutWindow(t *testing.T) {
	s := govServer(t)
	setWidgetTrackerBody(t, s, []byte(`{"merged":{"today":2,"all_time":10,"tz":"UTC","recent":[]}}`))
	body := callWidgetActivityDetail(t, s)
	merged, ok := body["merged"].(map[string]any)
	if !ok {
		t.Fatalf("merged = %v, want the ledger block", body["merged"])
	}
	if _, present := merged["week"]; present {
		t.Errorf("merged.week = %v, want absent when the tracker carries no 7-day window", merged["week"])
	}

	setWidgetTrackerBody(t, s, []byte(`{"merged":{"today":0,"total_7d":0,"all_time":10,"tz":"UTC","recent":[]}}`))
	body = callWidgetActivityDetail(t, s)
	merged, _ = body["merged"].(map[string]any)
	if got, present := merged["week"]; !present || got != float64(0) {
		t.Errorf("merged.week = %v (present %v), want an explicit 0 for a real zero window", got, present)
	}
}

// setWidgetTrackerBody seeds the memo cache with an arbitrary stage-tracker
// body, for payload shapes (an older hive) StageTrackerResponse no longer
// emits. The cache is fresh, so the widget handler serves it as-is.
func setWidgetTrackerBody(t *testing.T, s *Server, body []byte) {
	t.Helper()
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{body: body, etag: "test", generatedAt: time.Now().UTC()}
	s.stageTrackerCacheMu.Unlock()
	s.statusMu.Lock()
	s.status = &StatusPayload{}
	s.statusMu.Unlock()
}

// TestWidgetCostUsageHorseshoes: the cost payload carries a bounded usage row,
// each entry only provider + clamped pctLeft, and an absent headroom source
// yields an empty array (so the widget hides the row).
func TestWidgetCostUsageHorseshoes(t *testing.T) {
	s := govServer(t)
	s.deps.RotationMgr = fakeHeadroomReporter{response: rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{Provider: "anthropic", Limits: []rotation.LimitWindow{{Kind: "weekly", ID: "seven_day_all", PctRemaining: 140, DurationMins: 10080}}},
		{Provider: "github", Limits: []rotation.LimitWindow{{Kind: "monthly", ID: "premium_interactions", PctRemaining: 8}}},
		{Provider: "openai", Limits: []rotation.LimitWindow{
			// A model-specific weekly limit must be ignored in favour of the
			// five-hour window.
			{Kind: "weekly", ID: "seven_day_gpt5", PctRemaining: 99, DurationMins: 10080},
			{Kind: "session", ID: "five_hour", PctRemaining: 55, DurationMins: 300},
		}},
		{Provider: "google", Limits: []rotation.LimitWindow{{Kind: "daily", ID: "daily", PctRemaining: -5}}},
		{Provider: "deepseek", Limits: []rotation.LimitWindow{{Kind: "balance", ID: "balance", PctRemaining: 90}}}, // not a plan limit
		{Provider: "aws-kiro", Limits: []rotation.LimitWindow{{Kind: "weekly_all", ID: "weekly_all", PctRemaining: 70, DurationMins: 10080}}},
	}}}

	body := callWidgetPanel(t, s, widgetCostPath, (*Server).handleWidgetCost)
	usage, ok := body["usage"].([]any)
	if !ok {
		t.Fatalf("usage missing or not an array: %v", body["usage"])
	}
	if len(usage) != widgetUsageMaxProviders {
		t.Fatalf("usage = %d, want the bound %d: %v", len(usage), widgetUsageMaxProviders, usage)
	}
	allowed := map[string]bool{"provider": true, "pctLeft": true}
	byProvider := map[string]float64{}
	for _, raw := range usage {
		entry, _ := raw.(map[string]any)
		for k := range entry {
			if !allowed[k] {
				t.Errorf("usage entry carries unexpected key %q (provider+pctLeft only)", k)
			}
		}
		name, _ := entry["provider"].(string)
		pct, _ := entry["pctLeft"].(float64)
		if pct < 0 || pct > 100 {
			t.Errorf("%s pctLeft = %v, want clamped 0-100", name, pct)
		}
		byProvider[name] = pct
	}
	if got := byProvider["Claude"]; got != 100 {
		t.Errorf("Claude pctLeft = %v, want clamped 100", got)
	}
	if got := byProvider["Copilot"]; got != 8 {
		t.Errorf("Copilot pctLeft = %v, want 8 (premium interactions)", got)
	}
	if got, ok := byProvider["Codex"]; !ok || got != 55 {
		t.Errorf("Codex pctLeft = %v (present=%v), want 55 (five-hour, scoped weekly ignored)", got, ok)
	}
	if got := byProvider["Gemini"]; got != 0 {
		t.Errorf("Gemini pctLeft = %v, want clamped 0", got)
	}
}

// TestWidgetCostUsageAbsentHeadroomIsEmpty: no rotation source → usage is an
// empty array, never null, so the widget hides the horseshoe row.
func TestWidgetCostUsageAbsentHeadroomIsEmpty(t *testing.T) {
	s := govServer(t)
	s.deps.RotationMgr = nil
	s.deps.HeadroomPublisher = nil
	body := callWidgetPanel(t, s, widgetCostPath, (*Server).handleWidgetCost)
	usage, ok := body["usage"].([]any)
	if !ok || len(usage) != 0 {
		t.Errorf("usage = %v, want an empty array", body["usage"])
	}
}

// TestWidgetGovernorPartialStatusStays200 pins the panel's contract on a
// partially-populated hive: a status snapshot in surge with every lane at its
// queue ceiling, an empty covered-lanes map, zeroed budget inputs and an
// empty stage-tracker payload must still answer 200 with the sections it can
// compute and zero/null for the ones it cannot — never a 500. This class of
// report once sent operators hunting for a handler panic that did not exist
// (the real 500s came from the hub auth gate during rollout windows); the
// test keeps the handler honest about partial data regardless.
func TestWidgetGovernorPartialStatusStays200(t *testing.T) {
	s := govServer(t)

	// Seventeen lanes, each at queue depth 12 — the surge ceiling shape.
	const laneCount, laneDepth = 17, 12
	depths := make(map[string]int, laneCount)
	for i := 0; i < laneCount; i++ {
		depths["agent-"+string(rune('a'+i))] = laneDepth
	}
	// An empty (but present) tracker cache: the memoised payload unmarshals
	// to no items, so the backlog split must read as zero, not fail the
	// response — and a widget poll must never become the synchronous
	// builder, which is why the cache is seeded rather than left absent.
	seedWidgetTrackerCache(t, s, StageTrackerResponse{})
	s.statusMu.Lock()
	s.status = &StatusPayload{
		Governor: FrontendGovernor{
			Active:          true,
			Mode:            "surge",
			LaneQueueDepths: depths,
			// CoveredLanes, SuppressedLanes, LanePauseReasons all empty.
		},
		// Budget and Hold left at their zero values.
	}
	s.statusMu.Unlock()

	body := callWidgetPanel(t, s, widgetGovernorPath, (*Server).handleWidgetGovernor)

	if body["available"] != true {
		t.Errorf("available = %v, want true: a partially-populated snapshot is still a snapshot", body["available"])
	}
	if mode, _ := body["mode"].(string); mode != "surge" {
		t.Errorf("mode = %v, want surge", body["mode"])
	}
	depthsOut, _ := body["laneQueueDepths"].(map[string]any)
	if len(depthsOut) != laneCount {
		t.Fatalf("laneQueueDepths has %d lanes, want %d", len(depthsOut), laneCount)
	}
	for lane, depth := range depthsOut {
		if got, _ := depth.(float64); got != laneDepth {
			t.Errorf("laneQueueDepths[%s] = %v, want the ceiling depth %d", lane, depth, laneDepth)
		}
	}
	// The sections the snapshot cannot populate must be present and empty,
	// never absent and never a 500.
	if covered, _ := body["coveredLanes"].(map[string]any); covered == nil || len(covered) != 0 {
		t.Errorf("coveredLanes = %v, want an empty object", body["coveredLanes"])
	}
	budget, _ := body["budget"].(map[string]any)
	if budget == nil {
		t.Fatalf("budget block missing from a partial payload: %v", body)
	}
	for _, k := range []string{"pctUsed", "projectedPct", "hoursRemaining"} {
		if got, _ := budget[k].(float64); got != 0 {
			t.Errorf("budget.%s = %v, want 0 on zeroed budget inputs", k, budget[k])
		}
	}
	if budget["exhausted"] == true {
		t.Errorf("budget.exhausted = %v, want false on zeroed budget inputs", budget["exhausted"])
	}
	for _, k := range []string{"backlogIssues", "backlogPRs", "needsHuman"} {
		if got, _ := body[k].(float64); got != 0 {
			t.Errorf("%s = %v, want 0 with an empty tracker payload", k, body[k])
		}
	}
	if body["breakerEngaged"] == true {
		t.Errorf("breakerEngaged = %v, want false on a clean fleet", body["breakerEngaged"])
	}
	if agents, _ := body["breakerAgents"].([]any); len(agents) != 0 {
		t.Errorf("breakerAgents = %v, want an empty array on a clean fleet", body["breakerAgents"])
	}
}

// TestWidgetGovernorCarriesBacklogSplitAndUsage: the governor payload reuses
// the activity-detail kind split and the cost usage row.
func TestWidgetGovernorCarriesBacklogSplitAndUsage(t *testing.T) {
	s := govServer(t)
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		NeedsHuman: 2,
		Items: []StageTrackerItem{
			{Kind: "issue", Number: 1},
			{Kind: "pr", Number: 2},
			{Kind: "pr", Number: 3},
		},
	})
	s.deps.RotationMgr = fakeHeadroomReporter{response: rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{Provider: "anthropic", Limits: []rotation.LimitWindow{{Kind: "weekly", ID: "weekly_all", PctRemaining: 42, DurationMins: 10080}}},
	}}}

	body := callWidgetPanel(t, s, widgetGovernorPath, (*Server).handleWidgetGovernor)
	if got, _ := body["backlogIssues"].(float64); got != 1 {
		t.Errorf("backlogIssues = %v, want 1", body["backlogIssues"])
	}
	if got, _ := body["backlogPRs"].(float64); got != 2 {
		t.Errorf("backlogPRs = %v, want 2", body["backlogPRs"])
	}
	if got, _ := body["needsHuman"].(float64); got != 2 {
		t.Errorf("needsHuman = %v, want 2", body["needsHuman"])
	}
	usage, _ := body["usage"].([]any)
	if len(usage) != 1 {
		t.Fatalf("usage = %v, want 1 entry", body["usage"])
	}
	entry, _ := usage[0].(map[string]any)
	if entry["provider"] != "Claude" {
		t.Errorf("usage provider = %v, want Claude", entry["provider"])
	}
	if pct, _ := entry["pctLeft"].(float64); pct != 42 {
		t.Errorf("usage pctLeft = %v, want 42", entry["pctLeft"])
	}
	if strings.Contains(strings.ToLower(widgetEntryJSON(t, entry)), "token") {
		t.Errorf("usage entry carries a token-like field: %v", entry)
	}
}

func widgetEntryJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// TestWidgetCostSparklineStaysMonotonic: a cumulative series can never fall; a
// partial/stale sample is replaced by its predecessor so the widget draws no
// phantom cliff, while real growth is preserved.
func TestWidgetCostSparklineStaysMonotonic(t *testing.T) {
	s := govServer(t)
	now := time.Now()
	s.SeedCostHistory([]CostHistoryEntry{
		{Timestamp: now.Add(-30 * time.Minute).UnixMilli(), USD: 9710.40},
		{Timestamp: now.Add(-20 * time.Minute).UnixMilli(), USD: 7881.59}, // the glitch
		{Timestamp: now.Add(-10 * time.Minute).UnixMilli(), USD: 9722.81},
	})

	body := callWidgetPanel(t, s, widgetCostPath, (*Server).handleWidgetCost)
	points, _ := body["sparkline"].([]any)
	if len(points) < 3 {
		t.Fatalf("sparkline = %v, want at least 3 points", body["sparkline"])
	}
	prev := -1.0
	for i, raw := range points {
		p, _ := raw.(map[string]any)
		usdVal, _ := p["usd"].(float64)
		if prev >= 0 && usdVal < prev {
			t.Errorf("sparkline point %d = %v fell below predecessor %v", i, usdVal, prev)
		}
		prev = usdVal
	}
	// The glitch sample is carried forward from its predecessor.
	second, _ := points[1].(map[string]any)
	if got, _ := second["usd"].(float64); got != 9710.40 {
		t.Errorf("glitch sample = %v, want predecessor 9710.40", got)
	}
	third, _ := points[2].(map[string]any)
	if got, _ := third["usd"].(float64); got != 9722.81 {
		t.Errorf("growth sample = %v, want 9722.81", got)
	}
}

// TestTrimPartialSparkline pins the partial-bucket rule: the trailing
// still-filling interval is dropped (it reads as a false collapse), a series
// is never emptied, and the trim is reported.
func TestTrimPartialSparkline(t *testing.T) {
	cases := []struct {
		in      []int
		want    []int
		trimmed bool
	}{
		{[]int{}, []int{}, false},
		{[]int{5}, []int{5}, false},
		{[]int{3, 0}, []int{3}, true},
		{[]int{2, 4, 0}, []int{2, 4}, true},
	}
	for _, c := range cases {
		got, trimmed := trimPartialSparkline(c.in)
		if len(got) != len(c.want) {
			t.Fatalf("trim(%v) len = %d, want %d", c.in, len(got), len(c.want))
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("trim(%v) = %v, want %v", c.in, got, c.want)
			}
		}
		if trimmed != c.trimmed {
			t.Fatalf("trim(%v) reported %v, want %v", c.in, trimmed, c.trimmed)
		}
	}
}

// TestWidgetActivityDetailHoldAndDecisions pins the decision contract: a held
// row carries onHold plus Release hold, a moving row carries the Hold control,
// and a parked row's allowlisted decision options ride along with the server's
// own labels and enabled flags. Verbs that need a dashboard dialog (direction,
// close) stay out of the widget, and a merged row offers no hold control.
func TestWidgetActivityDetailHoldAndDecisions(t *testing.T) {
	s := govServer(t)
	parked := &StageTrackerDecision{Options: []StageTrackerDecisionOption{
		{Action: decisionActionDelegate, Label: "Let hive decide", Enabled: false, ReasonIfDisabled: "On hold — release the hold first"},
		{Action: decisionActionApprove, Label: "Approve", Enabled: true},
		{Action: decisionActionQueueMerge, Label: "Approve and let hive merge", Enabled: true},
		{Action: decisionActionDirection, Label: "Give direction", Enabled: true},
	}}
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		Items: []StageTrackerItem{
			{Repo: "org/repo", Number: 1, Kind: "issue", Title: "held parked issue", Stage: 45,
				OnHold: true, Modifiers: []string{"hold", "needs-decision"}, DecisionNeeded: parked},
			{Repo: "org/repo", Number: 2, Kind: "pr", Title: "moving PR", Stage: 30},
			{Repo: "org/repo", Number: 3, Kind: "pr", Title: "merged PR", Stage: 110},
		},
	})

	body := callWidgetActivityDetail(t, s)
	items, _ := body["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("items = %d, want 3", len(items))
	}
	byNumber := map[float64]map[string]any{}
	for _, raw := range items {
		it, _ := raw.(map[string]any)
		num, _ := it["number"].(float64)
		byNumber[num] = it
	}

	held := byNumber[1]
	if onHold, _ := held["onHold"].(bool); !onHold {
		t.Errorf("held row onHold = %v, want true", held["onHold"])
	}
	type decision struct {
		action  string
		label   string
		enabled bool
		reason  string
	}
	decode := func(it map[string]any) []decision {
		list, _ := it["decisions"].([]any)
		out := make([]decision, 0, len(list))
		for _, raw := range list {
			d, _ := raw.(map[string]any)
			action, _ := d["action"].(string)
			label, _ := d["label"].(string)
			enabled, _ := d["enabled"].(bool)
			reason, _ := d["reason"].(string)
			out = append(out, decision{action: action, label: label, enabled: enabled, reason: reason})
		}
		return out
	}

	heldDecisions := decode(held)
	if len(heldDecisions) != 4 {
		t.Fatalf("held row decisions = %v, want delegate, approve, queue-merge, release", heldDecisions)
	}
	if heldDecisions[0].action != decisionActionDelegate || heldDecisions[0].label != "Let hive decide" {
		t.Errorf("held row first decision = %+v, want Let hive decide", heldDecisions[0])
	}
	if heldDecisions[0].enabled || heldDecisions[0].reason != "On hold — release the hold first" {
		t.Errorf("held row delegate = %+v, want disabled with the server reason", heldDecisions[0])
	}
	if heldDecisions[1].action != decisionActionApprove || heldDecisions[1].label != "Approve" || !heldDecisions[1].enabled {
		t.Errorf("held row approve = %+v, want enabled Approve", heldDecisions[1])
	}
	if heldDecisions[2].action != decisionActionQueueMerge || heldDecisions[2].label != "Approve and let hive merge" {
		t.Errorf("held row queue-merge = %+v, want the monitor's Approve and let hive merge", heldDecisions[2])
	}
	if heldDecisions[3].action != decisionActionRelease || heldDecisions[3].label != widgetActivityDetailReleaseLabel {
		t.Errorf("held row hold control = %+v, want Release hold", heldDecisions[3])
	}
	for _, d := range heldDecisions {
		if d.action == decisionActionDirection {
			t.Error("the widget must not surface verbs that need a dashboard dialog")
		}
	}

	movingDecisions := decode(byNumber[2])
	if len(movingDecisions) != 1 || movingDecisions[0].action != decisionActionHold || movingDecisions[0].label != widgetActivityDetailHoldLabel {
		t.Errorf("moving row decisions = %v, want only Hold", movingDecisions)
	}
	if onHold, _ := byNumber[2]["onHold"].(bool); onHold {
		t.Error("a moving row must not carry onHold")
	}

	for _, d := range decode(byNumber[3]) {
		if d.action == decisionActionHold || d.action == decisionActionRelease {
			t.Errorf("merged row offers a hold control: %+v", d)
		}
	}
}

// TestWidgetActivityDetailDecisionsFromPairedPR: an issue row whose own
// decision field is absent takes the paired PR's decision, so folding the PR
// into the issue's line never hides its ask.
func TestWidgetActivityDetailDecisionsFromPairedPR(t *testing.T) {
	s := govServer(t)
	prDecision := &StageTrackerDecision{Options: []StageTrackerDecisionOption{
		{Action: decisionActionDelegate, Label: "Let hive decide", Enabled: true},
		{Action: decisionActionApprove, Label: "Approve", Enabled: true},
	}}
	seedWidgetTrackerCache(t, s, StageTrackerResponse{
		Items: []StageTrackerItem{
			{Repo: "org/repo", Number: 10, Kind: "issue", Title: "covered issue", Stage: 10},
			{Repo: "org/repo", Number: 11, Kind: "pr", Title: "its parked PR", Stage: 85, NestedUnder: 10,
				NeedsHuman: true, DecisionNeeded: prDecision},
		},
	})

	body := callWidgetActivityDetail(t, s)
	items, _ := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %d, want the issue's one folded row", len(items))
	}
	row, _ := items[0].(map[string]any)
	list, _ := row["decisions"].([]any)
	found := false
	for _, raw := range list {
		d, _ := raw.(map[string]any)
		if action, _ := d["action"].(string); action == decisionActionDelegate {
			found = true
		}
	}
	if !found {
		t.Errorf("paired row decisions = %v, want the nested PR's Let hive decide", list)
	}
}

// callWidgetActivity invokes the activity panel handler directly and decodes
// its JSON, the way callWidgetActivityDetail does for the detail panel.
func callWidgetActivity(t *testing.T, s *Server) map[string]any {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetActivityPath, nil)
	s.handleWidgetActivity(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("activity = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

// TestWidgetActivityCountsDocumentedSources pins what each activity stat
// measures, the audit behind widgetActivityResponse's doc comment: every
// count shares the same trailing 24h window; Merged is any-author pr_merged
// (a hive merge path or a poller-observed human merge), one per PR even when
// the hive's merge and its own observation are both recorded; PRsOpened is
// agent-opened PRs only; IssuesCreated is hive-filed issues only (agent and
// hive); Closed is pr_closed. Entries outside the window are excluded
// whichever stat they feed.
func TestWidgetActivityCountsDocumentedSources(t *testing.T) {
	s := govServer(t)
	// Keep the counts on the in-memory ring: a machine that happens to have
	// the production audit file must not feed this test from it.
	oldAuditPath := prThroughputAuditPath
	prThroughputAuditPath = filepath.Join(t.TempDir(), "audit.jsonl")
	t.Cleanup(func() { prThroughputAuditPath = oldAuditPath })

	now := time.Now().UTC()
	ts := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }

	// PRs: only agent-opened PRs count; one opened before the window does not.
	s.audit.LogRecordAt(ts(time.Hour), "system", github.AuditActionAgentPRCreated, "url=https://example.com/1", "scanner", "myorg/repo1", 1)
	s.audit.LogRecordAt(ts(25*time.Hour), "system", github.AuditActionAgentPRCreated, "url=https://example.com/9", "scanner", "myorg/repo1", 9)

	// Issues: agent-filed and hive-filed both count; one before the window
	// does not.
	s.audit.LogRecordAt(ts(2*time.Hour), "system", github.AuditActionAgentIssueCreated, "file-refs=x.go", "scanner", "myorg/repo1", 2)
	s.audit.LogRecordAt(ts(3*time.Hour), "system", github.AuditActionHiveIssueCreated, "advisory", "governor", "myorg/repo1", 3)
	s.audit.LogRecordAt(ts(25*time.Hour), "system", github.AuditActionAgentIssueCreated, "file-refs=y.go", "scanner", "myorg/repo1", 8)

	// Merges: a sweep merge of PR 10, the poller's observed twin of the same
	// merge (counted once), an observed human merge of PR 11 (counted: any
	// author), and a merge before the window (not counted). The counted
	// timestamps sit more than an hour back so neither lands in the
	// still-filling bucket the sparkline trims.
	s.audit.LogRecordAt(ts(100*time.Minute), "system", github.AuditActionPRMerged, "repo=myorg/repo1, number=10, path=hive, actor=hive-bot", "governor", "", 0)
	s.audit.LogRecordAt(ts(90*time.Minute), "system", github.AuditActionPRMerged, "method=squash, path=sweep", "governor", "myorg/repo1", 10)
	s.audit.LogRecordAt(ts(70*time.Minute), "system", github.AuditActionPRMerged, "repo=myorg/repo1, number=11, path=human, actor=alice", "governor", "", 0)
	s.audit.LogRecordAt(ts(25*time.Hour), "system", github.AuditActionPRMerged, "method=squash, path=sweep", "governor", "myorg/repo1", 7)

	// Closed: a PR closed without merging counts; a merged PR never does.
	s.audit.LogRecordAt(ts(10*time.Minute), "system", github.AuditActionPRClosed, "path=relay, reason=observed_closed", "governor", "myorg/repo1", 12)

	body := callWidgetActivity(t, s)
	if got := body["windowHours"]; got != float64(widgetActivityWindowHours) {
		t.Errorf("windowHours = %v, want %d", got, widgetActivityWindowHours)
	}
	since, _ := body["since"].(string)
	sinceT, err := time.Parse(time.RFC3339, since)
	if err != nil {
		t.Fatalf("since %q does not parse: %v", since, err)
	}
	if d := sinceT.Sub(now.Add(-time.Duration(widgetActivityWindowHours) * time.Hour)); d < -time.Minute || d > time.Minute {
		t.Errorf("since = %v, want ~%v (the window start every count shares)", sinceT, now.Add(-time.Duration(widgetActivityWindowHours)*time.Hour))
	}
	for stat, want := range map[string]float64{
		"merged":        2,
		"prsOpened":     1,
		"issuesCreated": 2,
		"closed":        1,
	} {
		if got := body[stat]; got != want {
			t.Errorf("%s = %v, want %v (the documented source's count)", stat, got, want)
		}
	}

	// The sparkline is the per-bucket Merged count over the same window: an
	// hourly bucket (24h window) whose kept buckets sum to exactly the merged
	// total, with the still-filling trailing bucket reported as trimmed.
	if got := body["bucketSeconds"]; got != float64(int(time.Hour.Seconds())) {
		t.Errorf("bucketSeconds = %v, want %v (an hourly bucket on a 24h window)", got, int(time.Hour.Seconds()))
	}
	spark, _ := body["sparkline"].([]any)
	sum := 0
	for _, v := range spark {
		f, _ := v.(float64)
		sum += int(f)
	}
	if sum != 2 {
		t.Errorf("sparkline sums to %d over %d buckets, want 2 (one point per counted merge)", sum, len(spark))
	}
	if got := body["sparklinePartialOmitted"]; got != true {
		t.Errorf("sparklinePartialOmitted = %v, want true (the current hour is still filling)", got)
	}
}

// TestWidgetActivityRunsKnownDistinguishesMissingHistory pins the field that
// keeps "no runs" honest: a status snapshot without a RunHistory block means
// the run-history source is absent (runsKnown false: the widget must say the
// history is unavailable, never that nothing happened), while a RunHistory
// that projected runs makes runsKnown true and carries its most recent
// finished runs newest first.
func TestWidgetActivityRunsKnownDistinguishesMissingHistory(t *testing.T) {
	s := govServer(t)

	// No status snapshot at all: the counts still serve; runs do not.
	body := callWidgetActivity(t, s)
	if got := body["runsKnown"]; got != false {
		t.Errorf("runsKnown without a snapshot = %v, want false", got)
	}

	// A snapshot whose spoke could not project runs: still false, never a
	// fake zero rendered as "no runs".
	s.statusMu.Lock()
	s.status = &StatusPayload{}
	s.statusMu.Unlock()
	body = callWidgetActivity(t, s)
	if got := body["runsKnown"]; got != false {
		t.Errorf("runsKnown without RunHistory = %v, want false", got)
	}
	if runs, _ := body["recentRuns"].([]any); len(runs) != 0 {
		t.Errorf("recentRuns = %v, want none", runs)
	}

	// A projected history: known, and the finished runs ride newest first.
	s.statusMu.Lock()
	s.status = &StatusPayload{RunHistory: &RunHistory{Recent: []RunHistoryEntry{
		{Title: "older run", Repo: "myorg/repo1", Stage: "review"},
		{Title: "newer run", Repo: "myorg/repo1", Stage: "merge", Outcome: RunOutcomeMerged},
	}}}
	s.statusMu.Unlock()
	body = callWidgetActivity(t, s)
	if got := body["runsKnown"]; got != true {
		t.Errorf("runsKnown with RunHistory = %v, want true", got)
	}
	runs, _ := body["recentRuns"].([]any)
	if len(runs) != 2 {
		t.Fatalf("recentRuns = %v, want the two finished runs", runs)
	}
	first, _ := runs[0].(map[string]any)
	if got, _ := first["title"].(string); got != "newer run" {
		t.Errorf("recentRuns[0].title = %q, want the newest first", got)
	}
}
