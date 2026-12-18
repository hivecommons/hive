package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMeetingsSettingsDocsKapa pins the project-docs workspace fields of the
// meetings settings API (meetings.docs_kapa): the site id and URL are read
// and written, the API key is write-only (only docs_kapa_key_set shows it),
// and an empty key clears it.
func TestMeetingsSettingsDocsKapa(t *testing.T) {
	s, deps := apiServer(t)
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "docs")
	deps.Config.Meetings.DocsKapa.APIKeyFile = keyFile
	var got MeetingsSettings
	rec := doOwnerGet(s, "/api/meetings/settings")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body.String())
	}
	if got.DocsKapaSiteID != "" || got.DocsKapaIntegrationID != "" || got.DocsKapaKeySet || got.DocsKapaURL != "https://api.kapa.ai" ||
		got.Effective["meetings.docs_kapa.api_key_file"] != keyFile {
		t.Fatalf("defaults %+v", got)
	}
	rec = meetingsOwnerPost(s, "/api/meetings/settings", `{"docs_kapa_site_id":"ws-1","docs_kapa_integration_id":"integ-1","docs_kapa_url":"https://docs.example/","docs_kapa_api_key":"kapa-secret"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "kapa-secret") {
		t.Fatalf("post = %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.DocsKapaSiteID != "ws-1" || got.DocsKapaIntegrationID != "integ-1" || got.DocsKapaURL != "https://docs.example" || !got.DocsKapaKeySet || !got.RestartRequired {
		t.Fatalf("after post %+v", got)
	}
	if deps.Config.Meetings.DocsKapa.SiteID != "ws-1" || deps.Config.Meetings.DocsKapa.IntegrationID != "integ-1" || deps.Config.Meetings.DocsKapa.URL != "https://docs.example" {
		t.Fatalf("config not updated: %+v", deps.Config.Meetings.DocsKapa)
	}
	if fi, err := os.Stat(keyFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v, %v", fi, err)
	}
	if v, err := deps.Config.Meetings.DocsKapaAPIKey(context.Background()); err != nil || v != "kapa-secret" {
		t.Fatalf("stored key = %q, %v", v, err)
	}
	if rec := doOwnerGet(s, "/api/meetings/settings"); strings.Contains(rec.Body.String(), "kapa-secret") {
		t.Fatal("GET must never echo the docs API key")
	}
	// A site id that is not a bare workspace id is rejected.
	if rec := meetingsOwnerPost(s, "/api/meetings/settings", `{"docs_kapa_site_id":"a/b"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad site id = %d", rec.Code)
	}
	// An empty key clears it.
	rec = meetingsOwnerPost(s, "/api/meetings/settings", `{"docs_kapa_api_key":""}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.DocsKapaKeySet {
		t.Fatal("an empty key clears it")
	}
	if _, err := os.Stat(keyFile); !os.IsNotExist(err) {
		t.Fatalf("cleared key file still present: %v", err)
	}
}
