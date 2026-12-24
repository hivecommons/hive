package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// helperWatchdogRe matches the helper's overall watchdog constant, e.g.
// `export const INTERNAL_TIMEOUT_MS = 30_000;`.
var helperWatchdogRe = regexp.MustCompile(`(?m)^(?:export\s+)?const\s+INTERNAL_TIMEOUT_MS\s*=\s*([0-9_]+)\s*;`)

// TestCopilotSDKProbeTimeoutExceedsHelperWatchdog pins the ordering both
// files document: the Go exec budget sits ABOVE the helper's own watchdog, so
// a slow probe reports "timed out after Nms while <phase>" (#19922) instead of
// being SIGKILLed with no phase. #26854 widened both; this keeps a future
// change to one side from silently inverting them.
func TestCopilotSDKProbeTimeoutExceedsHelperWatchdog(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "bin", "copilot-models.mjs"))
	if err != nil {
		t.Fatalf("read helper: %v", err)
	}
	m := helperWatchdogRe.FindSubmatch(src)
	if m == nil {
		t.Fatal("INTERNAL_TIMEOUT_MS not found in bin/copilot-models.mjs")
	}
	ms, err := strconv.Atoi(strings.ReplaceAll(string(m[1]), "_", ""))
	if err != nil {
		t.Fatalf("parse INTERNAL_TIMEOUT_MS %q: %v", m[1], err)
	}
	watchdog := time.Duration(ms) * time.Millisecond
	if copilotSDKProbeTimeout <= watchdog {
		t.Fatalf("copilotSDKProbeTimeout %s must exceed the helper watchdog %s", copilotSDKProbeTimeout, watchdog)
	}
	// #26854: a CPU-starved spoke's CLI cold start outran 15 s.
	if watchdog <= 15*time.Second {
		t.Fatalf("helper watchdog %s regressed to the budget #26854 outran", watchdog)
	}
}
