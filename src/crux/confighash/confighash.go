// Package confighash records the content hash of every configuration artifact
// a kick or launch consumes (AGENTS.md, the skills injected into a prompt, the
// MCP tool list), and makes a change visible (GHSA-5vwv-36q6-63ww residual,
// hivecommons/hive#24005).
//
// The point is defense in depth, not an exploit fix: config text that reaches
// an agent as instructions should not change without an operator being able to
// see that it changed. Observe hashes the bytes as consumed, remembers the last
// hash per (kind, name), and on a first sight or a change writes one log line
// and one audit entry. It never blocks, rewrites or withholds anything; callers
// keep consuming exactly the bytes they always did.
//
// The audit sink is installed once at boot (Configure) with the dashboard's
// AuditLog-backed closure, following the precedent of agentsmd.RecordStatus and
// pkg/scheduler's AuditFunc: crux does not import pkg/dashboard.
package confighash

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"
	"sync"
)

// ActionChanged is the audit-log action recorded when an artifact's hash is
// first seen or changes. It matches the audit log's snake_case vocabulary.
const ActionChanged = "config_artifact_hash"

// auditAgent is the audit-log attribution for a config hash event. Config is
// consumed by a kick or a launch, not authored by one agent, so it is
// attributed to the hive itself.
const auditAgent = "hive"

// Sink records one audit entry. It must not block. A nil sink records no audit
// entry but the log line and the hash still work.
type Sink func(agent, action, detail string)

var (
	mu     sync.Mutex
	logger *slog.Logger
	sink   Sink
	seen   = map[string]string{}
)

// Configure installs the process-wide logger and audit sink. Called once at
// boot, before kicks start. Either argument may be nil.
func Configure(l *slog.Logger, s Sink) {
	mu.Lock()
	defer mu.Unlock()
	logger, sink = l, s
}

// Sum returns the canonical "sha256:<hex>" hash of content.
func Sum(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Observe hashes content, records the hash under (kind, name), and reports a
// first sight or a change. It returns the hash. kind is a short artifact class
// ("agentsmd", "skills", "mcp-tools"); name identifies the instance (a repo, an
// agent/backend pair). A change is logged at warn and audited; a first sight is
// logged at info and audited, so the baseline is visible too. Safe for
// concurrent use.
func Observe(kind, name string, content []byte) string {
	kind = strings.TrimSpace(kind)
	name = strings.TrimSpace(name)
	if kind == "" || name == "" {
		return Sum(content)
	}
	sum := Sum(content)
	key := kind + "|" + name

	mu.Lock()
	prev, had := seen[key]
	changed := !had || prev != sum
	if changed {
		seen[key] = sum
	}
	l, s := logger, sink
	mu.Unlock()

	if !changed {
		return sum
	}
	detail := "kind=" + kind + ", name=" + name + ", sha256=" + sum
	if had {
		detail += ", previous=" + prev
		if l != nil {
			l.Warn("config artifact changed", "kind", kind, "name", name, "sha256", sum, "previous", prev)
		}
	} else if l != nil {
		l.Info("config artifact hashed", "kind", kind, "name", name, "sha256", sum)
	}
	if s != nil {
		s(auditAgent, ActionChanged, detail)
	}
	return sum
}

// Reset clears the remembered hashes. Tests use it; production never does.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	seen = map[string]string{}
}
