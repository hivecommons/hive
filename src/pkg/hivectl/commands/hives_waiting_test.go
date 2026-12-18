package commands

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hivectl"
)

func withWaiting(t *testing.T, h *hivesHarness, fn func(hub, token string) (string, []hivectl.WaitingItem, error)) {
	t.Helper()
	prev := hivesDepsFor
	hivesDepsFor = func(env *commandEnv) (*hivesDeps, error) {
		deps, err := prev(env)
		if err != nil {
			return nil, err
		}
		deps.waiting = func(_ context.Context, hub, token string) (string, []hivectl.WaitingItem, error) {
			return fn(hub, token)
		}
		return deps, nil
	}
	t.Cleanup(func() { hivesDepsFor = prev })
}

func TestHivesWaiting(t *testing.T) {
	started := time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC)
	item := hivectl.WaitingItem{
		ID: "11111111-1111-4111-8111-111111111111", Kind: "question", Contributor: "c1", Hive: "acme",
		Repo: "acme/app", Number: 7, URL: "https://github.com/acme/app/issues/7", Summary: "Waiting on you", StartedAt: started,
	}
	// acme serves the endpoint; other's hub predates it.
	fetch := func(hub, token string) (string, []hivectl.WaitingItem, error) {
		if strings.Contains(hub, "other") {
			return hivectl.WaitingStatusUnsupported, nil, nil
		}
		return hivectl.WaitingStatusOK, []hivectl.WaitingItem{item}, nil
	}
	tests := []struct {
		name       string
		args       []string
		wantErr    bool
		wantStatus map[string]string
		wantTable  []string
	}{
		{
			name:       "all hives: unsupported is a status, not an error",
			args:       []string{"hives", "waiting", "-o", "json"},
			wantStatus: map[string]string{"acme": "ok", "other": "unsupported"},
		},
		{
			name:       "single supported hive",
			args:       []string{"hives", "waiting", "acme", "-o", "json"},
			wantStatus: map[string]string{"acme": "ok"},
		},
		{
			name:    "single unsupported hive exits non-zero",
			args:    []string{"hives", "waiting", "other"},
			wantErr: true,
		},
		{
			name:    "unknown hive",
			args:    []string{"hives", "waiting", "nope"},
			wantErr: true,
		},
		{
			name:      "table lists the item and the unsupported hive",
			args:      []string{"hives", "waiting"},
			wantTable: []string{"acme:", "question", "acme/app", item.ID, "other: unsupported"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHivesHarness(t)
			h.seed(t, twoHives())
			withWaiting(t, h, fetch)
			err := h.run(t, "", tc.args...)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			for _, want := range tc.wantTable {
				if !strings.Contains(h.out.String(), want) {
					t.Errorf("table output missing %q:\n%s", want, h.out.String())
				}
			}
			if tc.wantStatus == nil {
				return
			}
			var report hivectl.WaitingReport
			if err := json.Unmarshal(h.out.Bytes(), &report); err != nil {
				t.Fatalf("json output: %v\n%s", err, h.out.String())
			}
			if report.Schema != hivectl.WaitingReportSchemaV1 || len(report.Hives) != len(tc.wantStatus) {
				t.Fatalf("report = %+v", report)
			}
			for _, hive := range report.Hives {
				if hive.Status != tc.wantStatus[hive.Name] {
					t.Errorf("%s status = %s, want %s", hive.Name, hive.Status, tc.wantStatus[hive.Name])
				}
				if hive.Status == "ok" && (len(hive.Items) != 1 || hive.Items[0].ID != item.ID) {
					t.Errorf("%s items = %+v, want the item with its hub id", hive.Name, hive.Items)
				}
				if hive.Status != "ok" && hive.Items == nil {
					t.Errorf("%s items is null, want []", hive.Name)
				}
			}
		})
	}
}

func TestHivesWaitingSendsEachHivesOwnToken(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	seen := map[string]string{}
	withWaiting(t, h, func(hub, token string) (string, []hivectl.WaitingItem, error) {
		seen[hub] = token
		return hivectl.WaitingStatusOK, nil, nil
	})
	if err := h.run(t, "", "hives", "waiting"); err != nil {
		t.Fatal(err)
	}
	if seen["wss://acme.example/contribute"] != "tok-acme" || seen["wss://other.example/contribute"] != "tok-other" {
		t.Errorf("tokens by hub = %v", seen)
	}
}
