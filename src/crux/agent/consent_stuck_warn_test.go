package agent

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// consentLogBuffer serialises writes: dismissConsentIfStuck starts the dismissal
// loop in a goroutine that may log while the test reads.
type consentLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *consentLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *consentLogBuffer) count(s string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), s)
}

// A ready Claude pane whose output quotes a menu footer above the "❯" input
// line is not a consent screen: dismissInferencePrompts treats it as ready
// and returns at once, so calling it a consent screen re-ran that dismissal
// every cooldown forever (hivecommons/hive#24258).
func TestPaneShowsConsentScreen_ReadyPromptQuotingMenuText(t *testing.T) {
	ready := `● Read manager_consent.go: consentConfirmFooter = "Enter to confirm"

╭──────────────────────────────────────────╮
│ ❯                                        │
╰──────────────────────────────────────────╯
  ⏵⏵ bypass permissions on (shift+tab to cycle)`
	if paneShowsConsentScreen(ready) {
		t.Fatal("ready prompt quoting \"Enter to confirm\" must not read as a consent screen")
	}
	if !paneShowsClaudeReadyPrompt(ready) {
		t.Fatal("bypass-permissions footer must read as the ready prompt")
	}

	// The real bypass consent screen still matches, and is not "ready".
	consent := "WARNING: Claude Code running in Bypass Permissions mode\n ❯ 1. No, exit\n   2. Yes, I accept\nEnter to confirm · Esc to exit"
	if !paneShowsConsentScreen(consent) {
		t.Fatal("bypass consent screen must still read as a consent screen")
	}
	if paneShowsClaudeReadyPrompt(consent) {
		t.Fatal("bypass consent screen must not read as the ready prompt")
	}
}

// The stuck-consent WARN fires once per wedge; later passes on the same screen
// log at INFO, and a cleared screen re-arms the WARN.
func TestDismissConsentIfStuck_WarnsOncePerWedge(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{
		"vinf": {Backend: "vllm"},
	}, discardLogger(), ProjectContext{})
	logs := &consentLogBuffer{}
	m.logger = slog.New(slog.NewTextHandler(logs, nil))
	m.promptDismissTimeout = time.Millisecond
	termSeams(m).captureVisiblePane = func(*AgentProcess) string { return "" }

	m.mu.RLock()
	agent := m.agents["vinf"]
	m.mu.RUnlock()

	pass := func() {
		m.mu.Lock()
		agent.consentSeenAt = time.Now().Add(-consentStuckGracePeriod - time.Second)
		agent.lastConsentDismiss = time.Time{}
		m.mu.Unlock()
		m.dismissConsentIfStuck("vinf")
	}

	const warn = "level=WARN msg=\"agent stuck on consent screen"
	const info = "level=INFO msg=\"agent still on consent screen"

	pass()
	pass()
	pass()
	if got := logs.count(warn); got != 1 {
		t.Fatalf("WARN count after 3 passes = %d, want 1", got)
	}
	if got := logs.count(info); got != 2 {
		t.Fatalf("INFO count after 3 passes = %d, want 2", got)
	}

	m.clearConsentTracking("vinf")
	pass()
	if got := logs.count(warn); got != 2 {
		t.Fatalf("a new wedge after clearing should WARN again; WARN count = %d, want 2", got)
	}
}
