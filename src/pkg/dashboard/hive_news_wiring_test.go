package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The Hive News routes (hivecommons/hive#28901) answer on the dashboard's
// own mux, and the extractor hands the hive's records to the hivenews
// package without a code-host call.

func TestRegisterHiveNewsRoutesServesTodaysEdition(t *testing.T) {
	s := newTestServer()
	s.UpdateStatus(minimalPayload())
	registerHiveNewsRoutes(s)

	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/hive-news", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hive-news status = %d, body %s", rec.Code, rec.Body)
	}
	var ed struct {
		Live  bool   `json:"live"`
		Date  string `json:"date"`
		Repos []struct {
			Repo  string `json:"repo"`
			Quiet bool   `json:"quiet"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ed); err != nil {
		t.Fatalf("today's edition is not JSON: %v", err)
	}
	if !ed.Live {
		t.Error("today's front page must be marked live")
	}
	if want := time.Now().UTC().Format("2006-01-02"); ed.Date != want {
		t.Errorf("date = %q, want today %q", ed.Date, want)
	}
}

func TestRegisterHiveNewsRoutesServeArchiveAndEdition(t *testing.T) {
	s := newTestServer()
	s.UpdateStatus(minimalPayload())
	registerHiveNewsRoutes(s)

	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/hive-news/archive", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hive-news/archive status = %d", rec.Code)
	}
	var archive struct {
		Days []json.RawMessage `json:"days"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &archive); err != nil {
		t.Fatalf("archive is not JSON: %v", err)
	}
	if archive.Days == nil {
		t.Error("archive must answer an empty list, not null")
	}

	// A past day with no published edition answers 404; a malformed date
	// answers 400.
	req := httptest.NewRequest(http.MethodGet, "/api/hive-news/edition/2020-01-02", nil)
	req.SetPathValue("date", "2020-01-02")
	rec = httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unpublished edition status = %d, want 404", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/hive-news/edition/not-a-date", nil)
	req.SetPathValue("date", "not-a-date")
	rec = httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malformed date status = %d, want 400", rec.Code)
	}
}

// A server whose dependencies were never wired publishes nothing, so a
// bare Start() (a test boot) can never write editions onto a live host's
// data volume.
func TestStartHiveNewsPublisherSkipsUnwiredServer(t *testing.T) {
	s := newTestServer()
	startHiveNewsPublisher(s, context.Background())
}

// The extractor reads the merge ledger for what was merged and the status
// snapshot for the managed repositories, mapping both onto the hivenews
// records.
func TestHiveNewsSourcesMapLedgerAndRepos(t *testing.T) {
	s := newTestServer()
	s.UpdateStatus(minimalPayload())

	src := hiveNewsSources(s)
	if src.MergedSince == nil || src.OpenItems == nil || src.Repos == nil || src.IsPublic == nil || src.Now == nil {
		t.Fatal("hiveNewsSources must fill every source function")
	}

	merged := src.MergedSince(time.Now().UTC().Add(-24*time.Hour), time.Now().UTC())
	if merged != nil {
		t.Errorf("an empty merge record must yield no entries, got %d", len(merged))
	}

	repos := src.Repos()
	if len(repos) != 0 {
		t.Errorf("a status with no repositories must yield none, got %d", len(repos))
	}

	// A payload with one repository maps it through with its name, and the
	// private flag agrees with the public test.
	payload := minimalPayload()
	payload.Repos = []FrontendRepo{{Name: "acme/widget", Full: "acme/widget"}}
	s.UpdateStatus(payload)
	repos = src.Repos()
	if len(repos) != 1 || repos[0].Name != "acme/widget" {
		t.Fatalf("repos = %+v, want the status snapshot's repository", repos)
	}
	if want := !src.IsPublic("acme/widget"); repos[0].Private != want {
		t.Errorf("repo private = %v, want %v (the public test's answer)", repos[0].Private, want)
	}
}
