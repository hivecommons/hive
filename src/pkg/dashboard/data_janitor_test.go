package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

type fakeJanitorReporter struct {
	tripped bool
	msg     string
	status  any
}

func (f *fakeJanitorReporter) StatusBlock() any {
	if f.status != nil {
		return f.status
	}
	return map[string]bool{"enabled": true}
}

func (f *fakeJanitorReporter) SizeGuardWarning() (bool, string) { return f.tripped, f.msg }

func dataJanitorAlert(s *Server) *SystemAlert {
	s.systemAlertsMu.RLock()
	defer s.systemAlertsMu.RUnlock()
	for i := range s.systemAlerts {
		if s.systemAlerts[i].ID == dataJanitorAlertID {
			a := s.systemAlerts[i]
			return &a
		}
	}
	return nil
}

func TestDataJanitorStatusAndSizeGuardAlert(t *testing.T) {
	s := NewServer(0, slog.Default())
	if s.dataJanitorStatus() != nil {
		t.Fatal("status reported with no janitor wired")
	}
	s.reconcileDataJanitorAlert()
	if dataJanitorAlert(s) != nil {
		t.Fatal("alert raised with no janitor wired")
	}

	r := &fakeJanitorReporter{tripped: true, msg: "/data is 91% full"}
	s.SetDataJanitor(r)
	if s.dataJanitorStatus() == nil {
		t.Fatal("status block missing once wired")
	}
	s.reconcileDataJanitorAlert()
	a := dataJanitorAlert(s)
	if a == nil || a.Severity != dataJanitorAlertSeverity || a.Message != r.msg {
		t.Fatalf("alert = %+v", a)
	}

	// Back under the threshold: the banner clears.
	r.tripped = false
	s.reconcileDataJanitorAlert()
	if dataJanitorAlert(s) != nil {
		t.Fatal("alert not cleared once the guard released")
	}

	// Unwiring clears it too.
	r.tripped = true
	s.reconcileDataJanitorAlert()
	s.SetDataJanitor(nil)
	s.reconcileDataJanitorAlert()
	if dataJanitorAlert(s) != nil || s.dataJanitorStatus() != nil {
		t.Fatal("unwired janitor still reported")
	}
}

func TestDataJanitorStatusPassesGuardDetails(t *testing.T) {
	s := NewServer(0, slog.Default())
	s.status = &StatusPayload{}
	s.SetDataJanitor(&fakeJanitorReporter{status: map[string]any{
		"size_guard": map[string]any{
			"stuck":    true,
			"top_dirs": []any{map[string]any{"path": "cache", "files": 42, "rule": "caches", "partial": true}},
		},
	}})
	rec := httptest.NewRecorder()
	s.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var body struct {
		DataJanitor struct {
			SizeGuard struct {
				Stuck   bool `json:"stuck"`
				TopDirs []struct {
					Path    string `json:"path"`
					Files   int    `json:"files"`
					Rule    string `json:"rule"`
					Partial bool   `json:"partial"`
				} `json:"top_dirs"`
			} `json:"size_guard"`
		} `json:"data_janitor"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	guard := body.DataJanitor.SizeGuard
	if rec.Code != http.StatusOK || !guard.Stuck || len(guard.TopDirs) != 1 ||
		guard.TopDirs[0].Path != "cache" || guard.TopDirs[0].Files != 42 ||
		guard.TopDirs[0].Rule != "caches" || !guard.TopDirs[0].Partial {
		t.Fatalf("status %d guard = %+v", rec.Code, guard)
	}
}

func TestWithAgentConfigLockRunsFn(t *testing.T) {
	s := NewServer(0, slog.Default())
	ran := false
	s.WithAgentConfigLock(func() { ran = true })
	if !ran {
		t.Fatal("fn not run")
	}
}

func TestRemoveTreeRemovesFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "x")
	if err := os.MkdirAll(filepath.Join(dir, "y"), 0o755); err != nil {
		t.Fatal(err)
	}
	parent, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if err := RemoveTree(parent, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("tree survived: %v", err)
	}
}
