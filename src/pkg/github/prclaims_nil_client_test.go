package github

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

// A forge-only hive runs the eval cycle with no GitHub client, so the
// persisted ledger is the guard's only path there. That is not a degraded
// state and must not warn every cycle (hivecommons/hive#20515).
func TestApplyDuplicatePRGuardNilClientDoesNotWarn(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ledger := NewClaimLedger(filepath.Join(t.TempDir(), "l.json"), testLogger())

	if got := ApplyDuplicatePRGuard(context.Background(), nil, ledger, HiveIdentity{AIAuthor: "x"},
		&ActionableResult{}, nil, logger); got != 0 {
		t.Fatalf("nil client should suppress nothing, got %d", got)
	}
	out := buf.String()
	if strings.Contains(out, "level=WARN") || strings.Contains(out, "claim fetch failed") {
		t.Fatalf("a nil GitHub client must not warn, got:\n%s", out)
	}
	if !strings.Contains(out, "no GitHub client") {
		t.Fatalf("the persisted-ledger path must be logged at debug level, got:\n%s", out)
	}
}
