package proxy

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/relaystats"
)

// captureDefaultLog swaps the process's default slog logger for one writing to
// logs, because noteRelayRefusal warns through slog.Warn, not the proxy's own
// logger. The relaystats counters it reads and records are global too, so the
// test resets them first.
func captureDefaultLog(t *testing.T) *lockedBuffer {
	t.Helper()
	relaystats.Reset()
	t.Cleanup(relaystats.Reset)
	var logs lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

// During a read-credential mint outage the 503 refusal WARN — the log line the
// sandbox_relay_refused self-report keys on — must carry the underlying mint
// error, or the report says only "unavailable" with neither cause nor remedy
// (hivecommons/hive#25778: the mint error was logged at Info, below the slog
// feed's WARN floor, so the fleet issue carried no diagnostics for it).
func TestSandboxReadRefusalWarnCarriesMintCause(t *testing.T) {
	logs := captureDefaultLog(t)
	h := newRelayHarness(t, func() (string, error) {
		return "", fmt.Errorf("no GitHub App auth to mint a read token")
	})
	user, release := enrollKey(t, h.relay, "deps")
	defer release()

	tc, _ := h.connect(t, user, "api.github.com:443")
	resp := roundTrip(t, tc, "GET", "api.github.com", "/repos/o/r", nil)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
	got := logs.String()
	if !strings.Contains(got, sandboxRelayRefusedMsg) {
		t.Fatalf("no refusal WARN logged:\n%s", got)
	}
	if !strings.Contains(got, "credential_mint_error=") || !strings.Contains(got, "no GitHub App auth to mint a read token") {
		t.Fatalf("503 refusal WARN lacks the credential mint cause:\n%s", got)
	}
}

// The mint cause belongs to the 503 (credential or upstream unavailable), not
// to a 407 bad-key refusal that shares the same WARN message.
func TestSandboxReadRefusalWarnMintCauseOn503Only(t *testing.T) {
	logs := captureDefaultLog(t)
	relaystats.RecordMintFailure("no GitHub App auth to mint a read token")

	noteRelayRefusal(http.StatusProxyAuthRequired, "proxy authentication required")
	if got := logs.String(); strings.Contains(got, "credential_mint_error") {
		t.Fatalf("407 refusal WARN carries the mint cause:\n%s", got)
	}

	noteRelayRefusal(http.StatusServiceUnavailable, sandboxReadCredentialUnavailable)
	if got := logs.String(); !strings.Contains(got, "credential_mint_error=") {
		t.Fatalf("503 refusal WARN lacks the mint cause:\n%s", got)
	}
}

// A mint that recovers clears the recorded cause, so a later refusal cannot
// report a stale outage as its reason.
func TestSandboxReadMintCauseClearedOnRecovery(t *testing.T) {
	relaystats.Reset()
	t.Cleanup(relaystats.Reset)
	var fail atomic.Bool
	fail.Store(true)
	h := newRelayHarness(t, func() (string, error) {
		if fail.Load() {
			return "", fmt.Errorf("mint failed")
		}
		return testReadToken, nil
	})
	now := time.Now()
	h.relay.now = func() time.Time { return now }

	if tok := h.relay.readToken(); tok != "" {
		t.Fatalf("token = %q during an outage", tok)
	}
	if got := relaystats.LastMintFailure(); got != "mint failed" {
		t.Fatalf("mint failure = %q, want the recorded cause", got)
	}

	fail.Store(false)
	now = now.Add(sandboxReadTokenRetryAfter + time.Second)
	if tok := h.relay.readToken(); tok != testReadToken {
		t.Fatalf("token after recovery = %q, want the read token", tok)
	}
	if got := relaystats.LastMintFailure(); got != "" {
		t.Fatalf("mint failure after recovery = %q, want empty", got)
	}
}
