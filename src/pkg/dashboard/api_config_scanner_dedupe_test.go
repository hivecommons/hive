package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
)

func TestScannerConfigPutStoresDedupeFindings(t *testing.T) {
	s := covApiServer(t)
	cfg := s.deps.Config
	cfg.SourcePath = filepath.Join(t.TempDir(), "hive.yaml")
	cfg.Scanner.Autoscale.Cooldown = "7m"
	read := func() bool {
		t.Helper()
		var body struct {
			On *bool `json:"act_on_dedupe_findings"`
		}
		rec := doGet(s, "/api/config/scanner")
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body.On == nil {
			t.Fatal("GET /api/config/scanner does not report act_on_dedupe_findings")
		}
		return *body.On
	}
	if read() {
		t.Fatal("act_on_dedupe_findings must be off by default")
	}
	if rec := doPutNoRole(s, "/api/config/scanner", `{"act_on_dedupe_findings":true}`); rec.Code != http.StatusForbidden || read() {
		t.Fatalf("non-owner PUT: status %d", rec.Code)
	}
	for _, on := range []bool{true, false} {
		if rec := doPut(s, "/api/config/scanner", map[string]any{"act_on_dedupe_findings": on}); rec.Code != http.StatusOK {
			t.Fatalf("PUT %v: %d: %s", on, rec.Code, rec.Body.String())
		}
		if cfg.Scanner.IsActOnDedupeFindings() != on || read() != on {
			t.Fatalf("PUT %v was not stored", on)
		}
		// A save that does not name the setting leaves it alone.
		if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{"max": 3}}); rec.Code != http.StatusOK || read() != on {
			t.Fatalf("an autoscale save changed act_on_dedupe_findings from %v", on)
		}
	}
	if cfg.Scanner.Autoscale.Cooldown != "7m" {
		t.Fatal("the PUT changed an unnamed autoscale field")
	}
}
