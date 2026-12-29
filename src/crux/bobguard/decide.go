// Package bobguard enforces per-agent command deny rules for IBM Bob
// (bobshell) outside Bob's own matcher (hivecommons/hive#24445), and renders
// the settings Hive writes for Bob on the hub path and the contributor local
// path.
//
// The decision logic itself is backend-neutral and lives in crux/cmdguard
// (hivecommons/hive#27900); this package applies it with Bob's protected
// paths (`.bob/settings`, `.bob/hooks`, the hive-written workspace files) and
// renders Bob's settings and hook commands. Backends other than Bob use
// cmdguard directly.
package bobguard

import (
	"io"

	"github.com/hivecommons/hive/crux/cmdguard"
)

// Decision is the outcome of checking one command, aliasing the
// backend-neutral type so existing callers keep compiling.
type Decision = cmdguard.Decision

// Protected path markers: the files under a Bob workspace that carry the
// settings and hook enforcing the deny rules. Reading them stays allowed.
var protectedPathMarkers = []string{".bob/settings", ".bob/hooks", ".bob/hive-"}

// Test-facing bounds, aliased from the neutral package so the package's own
// tests keep constructing inputs with them.
const (
	maxCommandBytes     = cmdguard.MaxCommandBytes
	maxDepth            = cmdguard.MaxDepth
	maxHookPayloadBytes = cmdguard.MaxHookPayloadBytes
)

func guardOptions() cmdguard.Options {
	return cmdguard.Options{Protected: protectedPathMarkers}
}

// Decide reports whether command may run under Bob's deny rules. It fails
// closed: a command it cannot parse, or whose command word is not statically
// known, is denied.
func Decide(deny []string, command string) Decision {
	return cmdguard.New(deny, guardOptions()).Decide(command)
}

// CheckHook decides one PreToolUse payload read from r. A payload it cannot
// read is denied.
func CheckHook(r io.Reader, denied []string) Decision {
	return cmdguard.New(denied, guardOptions()).CheckHook(r)
}
