package dashboard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/agentaudit"
)

// S11 worker trust, red team: a hostile worker's relay attaches a relay audit
// attestation to task_complete / task_failed. The WebSocket frame is bounded
// by wsMaxMessageSize, but the row count is bounded separately by
// relayAttestMaxRows (contribute_relay_attest.go) so one attestation cannot
// stuff the shared-row store under contribAuditDirPath with an unbounded
// number of rows per task. The sibling cap on report rows (modelsUsedMaxRows)
// is pinned the same way in contribute_models_used_test.go; this file pins
// the attestation cap: rows past the limit are dropped and counted as
// dropped, never stored, and the stored file never carries more than the cap.

func TestRelayAttest_RowCountCapDropsRowsBeyondTheLimit(t *testing.T) {
	dir := redirectContribAuditDir(t)
	hub, _ := covK2Hub(t)

	total := relayAttestMaxRows + 5
	rows := make([]json.RawMessage, 0, total)
	for i := 0; i < total; i++ {
		rows = append(rows, json.RawMessage(fmt.Sprintf(
			`{"v":2,"level":"commands","event":"command","ts":"2026-12-30T00:00:%02dZ","task_id":"t-flood","op":"git","cmd":"git status","exit":0}`,
			i%60)))
	}
	task := &WSTaskAssign{TaskID: "t-flood", Repo: "myorg/repo1", Number: 43}
	hub.attestRelayAudit(attestConn(), task, &RelayAuditShare{
		Level:        "commands",
		CaptureLevel: "reasoning",
		Rows:         rows,
	})

	got := relayAuditEntries(t, hub, agentaudit.AuditRelayTaskAttested)
	if len(got) != 1 {
		t.Fatalf("relay_task_attested rows = %d, want 1", len(got))
	}
	e := got[0]
	for _, want := range []string{"rows=1000", "commands=1000", "dropped=5"} {
		if !strings.Contains(e.Detail, want) {
			t.Errorf("detail %q missing %q", e.Detail, want)
		}
	}

	raw, err := os.ReadFile(filepath.Join(dir, "ben", "t-flood.jsonl"))
	if err != nil {
		t.Fatalf("read stored rows: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != relayAttestMaxRows {
		t.Fatalf("stored %d rows, want the cap of %d", len(lines), relayAttestMaxRows)
	}
	for _, line := range lines {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("line %q is not JSON: %v", line, err)
		}
		if row["event"] != "command" {
			t.Errorf("only command rows are stored, got %v", row)
		}
	}
}
