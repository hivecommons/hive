package hub

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

func storedImprove(t *testing.T, s *HubServer, id string) *HeartbeatImprove {
	t.Helper()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, h := range s.registry.Hives {
		if h.ID == id {
			return h.Improve
		}
	}
	t.Fatalf("hive %q not in registry", id)
	return nil
}

func TestHeartbeatImprove_StoredSanitizedAndCarriedForward(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()

	body := `{"hive_id":"h1","org":"hivecommons","improve":{"open":2,"filed":-3,"resolved":1,` +
		`"deltas":[{"theme":"deploy operator|chat","measuredAt":"2026-12-01T10:00:00+02:00","rateBefore":0.5,"rateAfter":0.25,"deltaPts":-25}],` +
		`"themes":[" Deploy   Operator|chat ","deploy operator|chat",""]}}`
	if rec := postHeartbeat(t, s, body); rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	im := storedImprove(t, s, "h1")
	if im == nil || im.Open != 2 || im.Filed != 0 || im.Resolved != 1 {
		t.Fatalf("counts not stored/clamped: %+v", im)
	}
	if len(im.Themes) != 1 || im.Themes[0] != "deploy operator|chat" {
		t.Fatalf("themes not normalized/deduped: %+v", im.Themes)
	}
	if len(im.Deltas) != 1 || im.Deltas[0].MeasuredAt != "2026-12-01T08:00:00Z" || im.Deltas[0].DeltaPts != -25 {
		t.Fatalf("delta not stored: %+v", im.Deltas)
	}

	// A beat with no improve key (old spoke, loop off) keeps the summary.
	postHeartbeat(t, s, `{"hive_id":"h1","org":"hivecommons"}`)
	if im := storedImprove(t, s, "h1"); im == nil || im.Open != 2 {
		t.Fatalf("summary not carried forward: %+v", im)
	}
}

// TestSpokeImproveWireCompat pins that the spoke's improve block decodes into
// the hub's HeartbeatImprove field-for-field and survives sanitizing.
func TestSpokeImproveWireCompat(t *testing.T) {
	in := spoke.HeartbeatPayload{Improve: &spoke.HeartbeatImprove{
		Open: 1, Filed: 2, Resolved: 3, Themes: []string{"deploy operator|chat"},
		Deltas: []spoke.HeartbeatImproveDelta{{Theme: "deploy operator|chat", MeasuredAt: "2026-12-01T00:00:00Z", RateBefore: 0.5, RateAfter: 0.2, DeltaPts: -30}},
	}}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out HeartbeatPayload
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	got := sanitizeImprove(out.Improve)
	want := HeartbeatImproveDelta{Theme: "deploy operator|chat", MeasuredAt: "2026-12-01T00:00:00Z", RateBefore: 0.5, RateAfter: 0.2, DeltaPts: -30}
	if got == nil || got.Open != 1 || got.Filed != 2 || got.Resolved != 3 || len(got.Themes) != 1 || len(got.Deltas) != 1 || got.Deltas[0] != want {
		t.Fatalf("improve did not round-trip: %+v", got)
	}

	raw, err = json.Marshal(spoke.HeartbeatPayload{})
	if err != nil {
		t.Fatal(err)
	}
	out = HeartbeatPayload{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Improve != nil {
		t.Fatalf("a beat without improve must decode as no data: %+v", out.Improve)
	}
}

func TestSanitizeImprove_Bounds(t *testing.T) {
	if sanitizeImprove(nil) != nil {
		t.Fatal("nil must stay nil")
	}
	in := &HeartbeatImprove{Open: 1 << 40}
	for i := 0; i < maxImproveThemes+5; i++ {
		in.Themes = append(in.Themes, strings.Repeat("t", maxImproveThemeRunes+10)+strings.Repeat("x", i))
	}
	for i := 0; i < maxImproveDeltas+5; i++ {
		in.Deltas = append(in.Deltas, HeartbeatImproveDelta{Theme: "t", RateBefore: -1, RateAfter: 7, DeltaPts: 1e9, MeasuredAt: "garbage"})
	}
	in.Deltas[0].DeltaPts = math.NaN()
	out := sanitizeImprove(in)
	if out.Open != maxImproveCount {
		t.Errorf("open not clamped: %d", out.Open)
	}
	if len(out.Themes) != 1 {
		t.Errorf("clipped themes should collapse to one key, got %d", len(out.Themes))
	}
	for _, th := range out.Themes {
		if len([]rune(th)) > maxImproveThemeRunes {
			t.Errorf("theme not clipped: %d runes", len([]rune(th)))
		}
	}
	if len(out.Deltas) != maxImproveDeltas {
		t.Fatalf("deltas = %d, want %d", len(out.Deltas), maxImproveDeltas)
	}
	d := out.Deltas[0]
	if d.RateBefore != 0 || d.RateAfter != 1 || d.DeltaPts != maxImproveDeltaPts || d.MeasuredAt != "" {
		t.Errorf("delta not clamped (NaN delta should be dropped): %+v", d)
	}
}

func TestBuildImproveRollup_Aggregates(t *testing.T) {
	hives := []RegistryEntry{
		{ID: "b", Name: "B", Online: true, DashboardURL: "https://b.example", Improve: &HeartbeatImprove{
			Open: 2, Filed: 1, Resolved: 3,
			Deltas: []HeartbeatImproveDelta{
				{Theme: "deploy operator", MeasuredAt: "2026-12-02T00:00:00Z", DeltaPts: -20},
				{Theme: "release schedule", MeasuredAt: "2026-11-01T00:00:00Z", DeltaPts: 5},
			},
		}},
		{ID: "a", Improve: &HeartbeatImprove{Open: 1, Resolved: 1,
			Deltas: []HeartbeatImproveDelta{{Theme: "deploy operator", MeasuredAt: "2026-12-03T00:00:00Z", DeltaPts: -10}},
		}},
		{ID: "c", Improve: &HeartbeatImprove{}},
		{ID: "d"},
	}
	r := buildImproveRollup(hives)
	if r.Spokes != 4 || r.ReportingSpokes != 3 {
		t.Fatalf("spokes/reporting = %d/%d, want 4/3", r.Spokes, r.ReportingSpokes)
	}
	if r.Open != 3 || r.Filed != 1 || r.Resolved != 4 {
		t.Fatalf("totals = %d/%d/%d, want 3/1/4", r.Open, r.Filed, r.Resolved)
	}
	if len(r.Hives) != 3 || r.Hives[0].ID != "a" || r.Hives[1].ID != "b" || r.Hives[2].ID != "c" {
		t.Fatalf("hives = %+v", r.Hives)
	}
	if b := r.Hives[1]; b.Name != "B" || !b.Online || b.Open != 2 || len(b.Deltas) != 2 {
		t.Fatalf("hive b row = %+v", b)
	}
	if r.Hives[2].Deltas == nil {
		t.Fatal("a reporting hive with no deltas should carry an empty list")
	}
	if len(r.RecentDeltas) != 3 || r.RecentDeltas[0].HiveID != "a" || r.RecentDeltas[1].HiveID != "b" || r.RecentDeltas[2].DeltaPts != 5 {
		t.Fatalf("recent deltas should be newest first across hives: %+v", r.RecentDeltas)
	}
}

func TestBuildImproveRollup_RecentDeltasBounded(t *testing.T) {
	var hives []RegistryEntry
	for i := 0; i < maxImproveRecentFleet; i++ {
		hives = append(hives, RegistryEntry{ID: string(rune('a' + i)), Improve: &HeartbeatImprove{
			Deltas: []HeartbeatImproveDelta{{MeasuredAt: "2026-12-01T00:00:00Z"}, {MeasuredAt: "2026-12-02T00:00:00Z"}},
		}})
	}
	r := buildImproveRollup(hives)
	if len(r.RecentDeltas) != maxImproveRecentFleet {
		t.Fatalf("recent deltas = %d, want %d", len(r.RecentDeltas), maxImproveRecentFleet)
	}
	for _, d := range r.RecentDeltas {
		if d.MeasuredAt != "2026-12-02T00:00:00Z" {
			t.Fatalf("an older delta displaced a newer one: %+v", r.RecentDeltas)
		}
	}
}

func TestBuildImproveRollup_NoData(t *testing.T) {
	for name, hives := range map[string][]RegistryEntry{
		"nil":          nil,
		"no reporters": {{ID: "a"}, {ID: "b"}},
	} {
		r := buildImproveRollup(hives)
		if r.ReportingSpokes != 0 || r.Open != 0 || r.Filed != 0 || r.Resolved != 0 {
			t.Fatalf("%s: rollup = %+v", name, r)
		}
		if r.Hives == nil || r.RecentDeltas == nil || r.Themes == nil {
			t.Fatalf("%s: lists must be empty, not nil: %+v", name, r)
		}
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		for _, key := range []string{`"hives":[]`, `"recentDeltas":[]`, `"themes":[]`} {
			if !strings.Contains(string(raw), key) {
				t.Fatalf("%s: %s missing from %s", name, key, raw)
			}
		}
	}
}

func TestDedupeImproveThemes_AcrossHives(t *testing.T) {
	hives := []RegistryEntry{
		{ID: "c", Improve: &HeartbeatImprove{Themes: []string{"deploy operator|chat", "release schedule"}}},
		{ID: "a", Improve: &HeartbeatImprove{Themes: []string{"Deploy  Operator|chat", "deploy operator|chat", "meeting retention"}}},
		{ID: "b", Improve: &HeartbeatImprove{Themes: []string{"deploy operator|chat", "release schedule", ""}}},
		{ID: "d"},
	}
	got := dedupeImproveThemes(hives)
	want := []ImproveRollupTheme{
		{Theme: "deploy operator|chat", Hives: []string{"a", "b", "c"}},
		{Theme: "release schedule", Hives: []string{"b", "c"}},
		{Theme: "meeting retention", Hives: []string{"a"}},
	}
	if len(got) != len(want) {
		t.Fatalf("themes = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Theme != want[i].Theme || strings.Join(got[i].Hives, ",") != strings.Join(want[i].Hives, ",") {
			t.Fatalf("theme %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if r := buildImproveRollup(hives); len(r.Themes) != 3 || r.Themes[0].Theme != "deploy operator|chat" {
		t.Fatalf("rollup themes = %+v", r.Themes)
	}
}

func TestDedupeImproveThemes_NoData(t *testing.T) {
	for name, hives := range map[string][]RegistryEntry{
		"nil":         nil,
		"no improve":  {{ID: "a"}},
		"no themes":   {{ID: "a", Improve: &HeartbeatImprove{Open: 1}}},
		"blank theme": {{ID: "a", Improve: &HeartbeatImprove{Themes: []string{" ", ""}}}},
	} {
		got := dedupeImproveThemes(hives)
		if got == nil || len(got) != 0 {
			t.Fatalf("%s: themes = %#v, want empty non-nil", name, got)
		}
	}
}

// TestRegistryOmitsImprove pins the admin-only contract on the public
// registry: improvement themes derive from attendee questions.
func TestRegistryOmitsImprove(t *testing.T) {
	srv := newHubServerForTest(t)
	srv.mu.Lock()
	srv.registry.Hives = []RegistryEntry{{
		ID: "public-1", IsPublic: true, Online: true,
		LastHeartbeat: time.Now().Format(time.RFC3339),
		Improve:       &HeartbeatImprove{Open: 1, Themes: []string{"deploy operator"}},
	}}
	srv.mu.Unlock()

	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/registry", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), `"improve"`) {
		t.Fatalf("public registry leaked the improve summary: %s", w.Body.String())
	}
	if im := storedImprove(t, srv, "public-1"); im == nil || im.Open != 1 {
		t.Fatalf("stored improve was mutated by the handler: %+v", im)
	}
}
