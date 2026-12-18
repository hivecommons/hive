package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net"
	"sync"
	"time"
)

// authFailSummaryWindow is how long relay auth failures from one source are
// folded into a single summary line (hivecommons/hive#24132).
var authFailSummaryWindow = time.Minute

// authFailEntry is one source's pending failures within the open window.
type authFailEntry struct {
	count       int
	reason      string
	fingerprint string
	backend     string
	relay       string
}

// authFailTracker rate-limits the log for relay token failures: a relay that
// reconnects every couple of seconds with a bad token yields one summary per
// source per window, carrying the count, instead of a line per attempt or
// silence. The zero value is ready to use.
type authFailTracker struct {
	mu      sync.Mutex
	pending map[string]*authFailEntry
}

// tokenFingerprint is a short non-reversible identifier for a presented
// token, so repeat offenders can be matched without logging the secret.
func tokenFingerprint(token string) string {
	if token == "" {
		return "none"
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:4])
}

// remoteHost is the peer IP of a connection without the port.
func remoteHost(addr net.Addr) string {
	if addr == nil {
		return "unknown"
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return addr.String()
	}
	return host
}

// recordAuthFailure counts a missing or invalid token failure. The first
// failure from a source opens a window; one INFO summary with the count is
// logged when it closes.
func (h *ContributeWSHub) recordAuthFailure(remote net.Addr, token, reason string, msg WSMessage) {
	if h == nil {
		return
	}
	source := remoteHost(remote)
	t := &h.authFails
	t.mu.Lock()
	if t.pending == nil {
		t.pending = make(map[string]*authFailEntry)
	}
	e, open := t.pending[source]
	if !open {
		e = &authFailEntry{}
		t.pending[source] = e
	}
	e.count++
	e.reason = reason
	e.fingerprint = tokenFingerprint(token)
	e.backend = auditRelayText(msg.CLIBackend)
	e.relay = auditRelayText(msg.ProtocolVersion)
	t.mu.Unlock()
	if open {
		return
	}
	logger := h.logger
	window := authFailSummaryWindow
	time.AfterFunc(window, func() {
		t.mu.Lock()
		done := t.pending[source]
		delete(t.pending, source)
		t.mu.Unlock()
		if done == nil {
			return
		}
		logger.LogAttrs(context.Background(), slog.LevelInfo, "[contribute-ws] relay auth failures",
			slog.String("remote", source),
			slog.Int("count", done.count),
			slog.Int("window_seconds", int(window/time.Second)),
			slog.String("reason", done.reason),
			slog.String("token_fingerprint", done.fingerprint),
			slog.String("cli_backend", done.backend),
			slog.String("relay_version", done.relay))
	})
}
