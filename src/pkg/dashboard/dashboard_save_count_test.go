package dashboard

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Every endpoint that saves the dashboard section reports it, so a config
// reload that is waiting keeps the save.
func TestDashboardSavesAreCounted(t *testing.T) {
	s := libraryServer(t)
	for _, tc := range []struct {
		path string
		put  func() *httptest.ResponseRecorder
	}{
		{"/api/config/dashboard", func() *httptest.ResponseRecorder {
			return doPut(s, "/api/config/dashboard", map[string]any{"experiment_lab": true})
		}},
		{"/api/config/dashboard/theme", func() *httptest.ResponseRecorder {
			return doPut(s, "/api/config/dashboard/theme", map[string]any{"theme": "hive"})
		}},
		{"/api/config/dashboard/skin", func() *httptest.ResponseRecorder {
			return doSkinPut(t, s, map[string]any{"skin": "hive/hive"}, true)
		}},
	} {
		before := config.DashboardSaveSeq()
		if rec := tc.put(); rec.Code != http.StatusOK {
			t.Fatalf("PUT %s = %d: %s", tc.path, rec.Code, rec.Body.String())
		}
		if config.DashboardSaveSeq() == before {
			t.Errorf("PUT %s was not counted as a dashboard save", tc.path)
		}
	}
}
