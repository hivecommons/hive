package dashboard

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/datajanitor"
)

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

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "blob"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	set := datajanitor.DefaultSettings(root)
	set.CapacityBytes = 1024 // 4 KiB on a 1 KiB volume: over any guard
	j := datajanitor.New(set, nil)
	s.SetDataJanitor(j)
	j.CheckSize(context.Background())

	st := s.dataJanitorStatus()
	if st == nil || st.Usage == nil || !st.SizeGuard.Tripped {
		t.Fatalf("status = %+v", st)
	}
	s.reconcileDataJanitorAlert()
	a := dataJanitorAlert(s)
	if a == nil || a.Severity != dataJanitorAlertSeverity || a.Message != st.SizeGuard.Message {
		t.Fatalf("alert = %+v", a)
	}

	// Back under the threshold: the banner clears.
	clean := datajanitor.DefaultSettings(t.TempDir())
	clean.CapacityBytes = 1 << 60 // far above any disk's used bytes
	j2 := datajanitor.New(clean, nil)
	s.SetDataJanitor(j2)
	j2.CheckSize(context.Background())
	s.reconcileDataJanitorAlert()
	if dataJanitorAlert(s) != nil {
		t.Fatal("alert not cleared once the guard released")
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
