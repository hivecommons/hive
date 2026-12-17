package dashboard

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func federationPost(t *testing.T, s *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	return w
}

// listedHives decodes GET /api/hives as raw entries, so a test sees which
// fields are present rather than Go zero values.
func listedHives(t *testing.T, s *Server) map[string]map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hives", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Hives []map[string]any `json:"hives"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, h := range body.Hives {
		out[h["id"].(string)] = h
	}
	return out
}

func TestHivesListingCarriesDescriptionAndOpenWork(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	if w := federationPost(t, s, "/api/hives/register", `{"project_name":"forager","org":"hivecommons","hub_url":"wss://f.example/contribute","description":"  Desktop app for lending your AI tool to a hive.  "}`); w.Code != http.StatusOK {
		t.Fatalf("register: %d %s", w.Code, w.Body.String())
	}
	if w := federationPost(t, s, "/api/hives/register", `{"project_name":"bare","org":"hivecommons","hub_url":"wss://b.example/contribute"}`); w.Code != http.StatusOK {
		t.Fatalf("register bare: %d %s", w.Code, w.Body.String())
	}

	hives := listedHives(t, s)
	forager := hives["hive-hivecommons-forager"]
	if forager["description"] != "Desktop app for lending your AI tool to a hive." {
		t.Fatalf("description = %#v", forager["description"])
	}
	if _, ok := forager["open_work"]; ok {
		t.Fatalf("open_work listed before any heartbeat reported it: %#v", forager["open_work"])
	}
	bare := hives["hive-hivecommons-bare"]
	if _, ok := bare["description"]; ok {
		t.Fatalf("unset description listed: %#v", bare["description"])
	}

	before := time.Now().UTC().Add(-time.Second)
	if w := federationPost(t, s, "/api/hives/hive-hivecommons-forager/heartbeat", `{"actionable_items":14}`); w.Code != http.StatusOK {
		t.Fatalf("heartbeat: %d %s", w.Code, w.Body.String())
	}
	// A heartbeat without actionable_items says nothing about open work.
	if w := federationPost(t, s, "/api/hives/hive-hivecommons-bare/heartbeat", `{"active_agents":2}`); w.Code != http.StatusOK {
		t.Fatalf("heartbeat bare: %d %s", w.Code, w.Body.String())
	}

	hives = listedHives(t, s)
	work, ok := hives["hive-hivecommons-forager"]["open_work"].(map[string]any)
	if !ok || work["count"] != float64(14) {
		t.Fatalf("open_work = %#v", hives["hive-hivecommons-forager"]["open_work"])
	}
	asOf, err := time.Parse(time.RFC3339, work["as_of"].(string))
	if err != nil || asOf.Before(before.Truncate(time.Second)) {
		t.Fatalf("as_of = %#v (%v)", work["as_of"], err)
	}
	if _, ok := hives["hive-hivecommons-bare"]["open_work"]; ok {
		t.Fatalf("open_work listed for a hive that never reported it")
	}
	// The description survives a heartbeat that does not send one.
	if hives["hive-hivecommons-forager"]["description"] != "Desktop app for lending your AI tool to a hive." {
		t.Fatalf("description lost on heartbeat: %#v", hives["hive-hivecommons-forager"]["description"])
	}
}

func TestHivesListingOmitsStaleOpenWork(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	stale := time.Now().UTC().Add(-federationOpenWorkMaxAge - time.Minute).Format(time.RFC3339)
	fresh := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	reg := &FederationRegistry{Hives: []FederationHive{
		{ID: "stale", ProjectName: "s", Org: "o", HubURL: "https://s.example", OpenWork: &FederationOpenWork{Count: 3, AsOf: stale}},
		{ID: "fresh", ProjectName: "f", Org: "o", HubURL: "https://f.example", OpenWork: &FederationOpenWork{Count: 0, AsOf: fresh}},
		{ID: "garbled", ProjectName: "g", Org: "o", HubURL: "https://g.example", OpenWork: &FederationOpenWork{Count: 5, AsOf: "yesterday"}},
	}}
	if err := saveFederationRegistry(reg); err != nil {
		t.Fatal(err)
	}

	hives := listedHives(t, s)
	if _, ok := hives["stale"]["open_work"]; ok {
		t.Fatal("stale open_work listed")
	}
	if _, ok := hives["garbled"]["open_work"]; ok {
		t.Fatal("open_work with an unparseable as_of listed")
	}
	work, ok := hives["fresh"]["open_work"].(map[string]any)
	if !ok || work["count"] != float64(0) {
		t.Fatalf("fresh zero open_work = %#v", hives["fresh"]["open_work"])
	}
	// Listing filters the response only; the stored figure is untouched.
	if loadFederationRegistry().Hives[0].OpenWork == nil {
		t.Fatal("listing rewrote the stored registry")
	}
}

func TestHivesDescriptionRejectsMarkupLinksAndLength(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	for name, desc := range map[string]string{
		"html":      "<b>bold</b> hive",
		"link":      "see https://example.com",
		"www":       "see www.example.com",
		"markdown":  "a [link](x) here",
		"multiline": "line one\nline two",
		"too long":  strings.Repeat("a", config.HiveDescriptionMaxRunes+1),
	} {
		descJSON, _ := json.Marshal(desc)
		w := federationPost(t, s, "/api/hives/register", `{"project_name":"p","org":"o","hub_url":"wss://p.example/c","description":`+string(descJSON)+`}`)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: register accepted description %q: %d", name, desc, w.Code)
		}
	}
	if w := federationPost(t, s, "/api/hives/register", `{"project_name":"p","org":"o","hub_url":"wss://p.example/c","description":"`+strings.Repeat("é", config.HiveDescriptionMaxRunes)+`"}`); w.Code != http.StatusOK {
		t.Fatalf("200-character description refused: %d %s", w.Code, w.Body.String())
	}

	// A heartbeat may update the description; an unusable one is ignored.
	federationPost(t, s, "/api/hives/hive-o-p/heartbeat", `{"description":"Plain words."}`)
	federationPost(t, s, "/api/hives/hive-o-p/heartbeat", `{"description":"<script>x</script>"}`)
	if got := listedHives(t, s)["hive-o-p"]["description"]; got != "Plain words." {
		t.Fatalf("description = %#v", got)
	}
}

func TestContributeStatusServesProjectDescription(t *testing.T) {
	s, deps := apiServer(t)
	description := func() any {
		rec := doGet(s, "/api/contribute/status")
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body["description"]
	}
	if got := description(); got != "" {
		t.Fatalf("unset description = %#v, want empty", got)
	}
	deps.Config.Project.Description = " Ships the hive. "
	if got := description(); got != "Ships the hive." {
		t.Fatalf("description = %#v", got)
	}
}
