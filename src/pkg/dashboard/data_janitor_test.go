package dashboard

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

type fakeJanitorReporter struct {
	tripped bool
	msg     string
}

func (f *fakeJanitorReporter) StatusBlock() any { return map[string]bool{"enabled": true} }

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

func TestWithAgentConfigLockRunsFn(t *testing.T) {
	s := NewServer(0, slog.Default())
	ran := false
	s.WithAgentConfigLock(func() { ran = true })
	if !ran {
		t.Fatal("fn not run")
	}
}

func TestRemoveTreeRemovesFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "x")
	if err := os.MkdirAll(filepath.Join(dir, "y"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("tree survived: %v", err)
	}
}
