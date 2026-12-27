package escalation

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLoadStrictTellsAMissingLedgerFromABrokenOne(t *testing.T) {
	at := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		data    string // "" writes no file
		dir     bool   // the path is a directory, which cannot be read
		wantErr bool
		wantAt  bool
	}{
		{name: "missing"},
		{name: "null", data: "null"},
		{name: "recorded", data: `{"org/repo#7":{"label_applied":true,"label_applied_at":"2026-09-01T12:00:00Z"}}`, wantAt: true},
		{name: "corrupt", data: `{"org/repo#7":`, wantErr: true},
		{name: "unreadable", dir: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "streaks.json")
			var err error
			if tc.dir {
				err = os.Mkdir(path, 0o700)
			} else if tc.data != "" {
				err = os.WriteFile(path, []byte(tc.data), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			s, err := LoadStrict(path)
			if tc.wantErr {
				if err == nil || s != nil {
					t.Fatalf("LoadStrict = %v, %v, want no store and an error", s, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadStrict: %v", err)
			}
			got, ok := s.LabelAppliedAt("org/repo", 7)
			if ok != tc.wantAt || (ok && !got.Equal(at)) {
				t.Fatalf("LabelAppliedAt = %v, %v, want recorded = %v", got, ok, tc.wantAt)
			}
		})
	}
}
