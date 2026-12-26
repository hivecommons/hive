package rotation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// agyProbeTimeout is longer than probeTimeout: agy renews its access token and
// loads its settings before it answers.
const agyProbeTimeout = 30 * time.Second

// agySignInRetryInterval is how soon the standalone publisher looks again while
// agy is signed out, and agySignInRetryFor how long it keeps doing that. Every
// start of agy writes a small log file, so an agy that stays signed out goes
// back to pollInterval.
const (
	agySignInRetryInterval = 30 * time.Second
	agySignInRetryFor      = time.Hour
)

// agySignInMessage is what agy prints on stderr when it is signed out. It then
// waits a minute for the sign-in.
var agySignInMessage = []byte("Authentication required")

// runAgyUsage asks agy for its usage and returns its stdout. agy prints notices
// on stderr, so the two are kept apart. The errors never carry agy's stderr:
// the sign-in message has a one-time link in it.
func runAgyUsage(ctx context.Context, env []string) (string, error) {
	limited, cancel := context.WithTimeout(ctx, agyProbeTimeout)
	defer cancel()
	runCtx, stop := context.WithCancel(limited)
	defer stop()
	cmd := exec.CommandContext(runCtx, "agy", "--print", "/usage", "--output-format", "json")
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.WaitDelay = probeWaitDelay
	var stdout bytes.Buffer
	stderr := &agySignInWatcher{stop: stop}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	switch {
	case err == nil:
		return stdout.String(), nil
	case stderr.signedOut:
		return "", withCause(ProbeCauseNoCredentials, errors.New("agy usage: agy is signed out"))
	case errors.Is(limited.Err(), context.DeadlineExceeded):
		return "", withCause(ProbeCauseTimeout, errors.New("agy usage: agy did not answer in time"))
	default:
		return "", fmt.Errorf("agy probe failed: %w", err)
	}
}

// agySignInWatcher reads agy's stderr and calls stop when agy asks for a
// sign-in: nobody can answer it here.
type agySignInWatcher struct {
	stop      context.CancelFunc
	tail      []byte
	signedOut bool
}

func (w *agySignInWatcher) Write(p []byte) (int, error) {
	if w.signedOut {
		return len(p), nil
	}
	w.tail = append(w.tail, p...)
	if bytes.Contains(w.tail, agySignInMessage) {
		w.signedOut = true
		w.tail = nil
		w.stop()
		return len(p), nil
	}
	// Keep only what the start of a split message could be in.
	if keep := len(agySignInMessage) - 1; len(w.tail) > keep {
		w.tail = append([]byte(nil), w.tail[len(w.tail)-keep:]...)
	}
	return len(p), nil
}

// agySignInRetryWanted reports whether a publisher for backend may look at a
// signed-out agy more often than pollInterval. A signed-out agy opens its
// sign-in page with xdg-open (or macOS's open) on every start, so it may not
// where that would open a browser. The contributor image has no xdg-open.
func agySignInRetryWanted(backend string) bool {
	if !strings.EqualFold(strings.TrimSpace(backend), "agy") || runtime.GOOS != "linux" {
		return false
	}
	_, err := exec.LookPath("xdg-open")
	return err != nil
}

// agySignInRetry returns a channel that fires when agy is worth asking again
// before the next poll, or nil (never) when it is not. Only pollLoop calls it.
func (m *Manager) agySignInRetry() <-chan time.Time {
	if !m.agyRetrySignedOut {
		return nil
	}
	m.mu.RLock()
	cause := m.headroom["google"].ProbeErrCause
	m.mu.RUnlock()
	if cause != ProbeCauseNoCredentials {
		m.agySignedOutSince = time.Time{}
		return nil
	}
	if m.agySignedOutSince.IsZero() {
		m.agySignedOutSince = time.Now()
	}
	if time.Since(m.agySignedOutSince) >= agySignInRetryFor {
		return nil
	}
	return time.After(agySignInRetryInterval)
}
