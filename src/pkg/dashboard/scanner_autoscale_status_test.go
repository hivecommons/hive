package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// TestScannerAutoscaleStatusBlock pins the /api/status.scannerAutoscale
// contract (hivecommons/hive#21236): the lane's snapshot is served when
// enabled and omitted when off.
func TestScannerAutoscaleStatusBlock(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{ScannerAutoscaleStatus: func() autoscale.Status {
		return autoscale.Status{Enabled: true, Agent: "scanner", Min: 1, Max: 3, Current: 2, Target: 1, Backlog: 0}
	}}
	out := s.statusWithOverviewBands(&StatusPayload{}, time.Now())
	if out.ScannerAutoscale == nil || out.ScannerAutoscale.Agent != "scanner" || out.ScannerAutoscale.Current != 2 {
		t.Fatalf("scannerAutoscale = %+v", out.ScannerAutoscale)
	}
	payload, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), `"scannerAutoscale"`) {
		t.Fatalf("status JSON has no scannerAutoscale block: %s", payload)
	}

	s.deps.ScannerAutoscaleStatus = func() autoscale.Status { return autoscale.Status{} }
	if out := s.statusWithOverviewBands(&StatusPayload{}, time.Now()); out.ScannerAutoscale != nil {
		t.Fatalf("disabled lane must omit the block: %+v", out.ScannerAutoscale)
	}
}

func TestAutoscaleRestartReasonStatus(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{
		ScannerAutoscaleStatus: func() autoscale.Status {
			return autoscale.Status{Enabled: true, RestartRequired: true, RestartReason: "scanner-2 requires restart"}
		},
		ReviewerAutoscaleStatus: func() autoscale.Status {
			return autoscale.Status{Enabled: true, RestartRequired: true, RestartReason: "reviewer-2 requires restart"}
		},
	}
	payload, err := json.Marshal(s.statusWithOverviewBands(&StatusPayload{}, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"restartRequired":true`, `"restartReason":"scanner-2 requires restart"`, `"restartReason":"reviewer-2 requires restart"`} {
		if !strings.Contains(string(payload), want) {
			t.Errorf("status missing %s: %s", want, payload)
		}
	}
}
