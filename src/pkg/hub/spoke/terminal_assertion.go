package spoke

import (
	"time"

	"github.com/hivecommons/hive/pkg/terminalassert"
)

// Short-lived signed terminal assertion (finding C3 follow-up).
//
// This is the principled upgrade over the static per-hive username allowlist
// that finding C3 (#2756) shipped: instead of "is this hub user statically
// listed on this hive", the Node proxy in front of ttyd verifies a FRESH,
// EXPIRING, role-carrying grant the spoke minted for THIS user on THIS hive at
// session time, binding {user, hive_id, role, expiry}.
//
// WHY IT DOES NOT SHARE THE SSO SIGNING PATH (C2 coordination): the SSO
// handoff token is ASYMMETRIC (Ed25519, #2761) — only the hub may mint it —
// while the terminal assertion is SYMMETRIC and SPOKE-LOCAL: the spoke both
// MINTS it and the proxy on the same spoke VERIFIES it, with a key the spoke
// legitimately holds. See pkg/terminalassert for the full rationale.
//
// #29168: this file used to be a full hand-kept copy of the leaf — its own
// version string, TTL, signer and claims — and it had already diverged: it
// lacked the leaf's lane-3 persisted fallback (#6489), so it resolved "" on a
// standalone, non-hub-provisioned spoke exactly where the leaf (and the mint
// path in pkg/dashboard) resolved a live key. It is now a thin, wire-compatible
// DELEGATION to pkg/terminalassert, the single owner of the resolution order,
// the wire shape (v/u/r/h/iat/exp, "hive-terminal-v1", 15-minute TTL) and the
// signer. Keep it that way: a change to any of those belongs in the leaf, and
// a second Go implementation of this key is how the redaction gap this
// delegation closed was shipped in the first place.

const (
	// InfoTerminalKey is the domain-separation label for the terminal
	// assertion's symmetric signing sub-key. It aliases the leaf's InfoKey so
	// the hub's provisioning path (provisionTerminalKey) and the spoke's
	// self-derive lane cannot drift: the hub derives the key it injects as
	// HIVE_TERMINAL_KEY with the same label the leaf self-derives with.
	InfoTerminalKey = terminalassert.InfoKey

	// EnvTerminalKey is the dedicated spoke-side env var carrying the PER-HIVE
	// terminal signing key (provisionTerminalKey). Aliases the leaf's
	// EnvTerminalKey: the hub writes this variable and the spoke reads it, so
	// a divergent spelling would silently deliver the key to a name nothing
	// reads.
	EnvTerminalKey = terminalassert.EnvTerminalKey
)

// TerminalSigningKey resolves the symmetric key the spoke mints — and the
// proxy verifies — terminal assertions with. It delegates to
// terminalassert.SigningKey, the single owner of the resolution order:
//
//  1. HIVE_TERMINAL_KEY — the hub-injected per-hive sub-key.
//  2. Self-derived per-hive key, from HIVE_HUB_SECRET + HIVE_ID.
//  3. A lazily generated, persisted per-instance random key (#6489) for a
//     standalone, non-hub-provisioned spoke.
//
// !! AUDIT N3 MUST NOT REGRESS: no lane resolves to a FLEET-UNIFORM value —
// see the leaf's SigningKey doc for the deleted lanes and the fail-closed
// guarantees. !!
//
// The Node proxy's TERMINAL_SIGNING_KEY (src/proxy/server.js) resolves only
// the two env-derived lanes and is computed once at module load, so it can
// never see lane 3's file. The two sides converge on a standalone spoke only
// because src/deploy/entrypoint.sh eagerly resolves or creates the lane-3 key
// and exports it as HIVE_TERMINAL_KEY before either process starts — that
// entrypoint, not any doc comment here, is the actual convergence point, and
// a change to the resolution order must be carried there too.
func TerminalSigningKey() string {
	return terminalassert.SigningKey()
}

// MintTerminalAssertion creates a short-lived, HMAC-signed assertion binding
// {username, role, hiveID, expiry} for opening a terminal on a SINGLE hive,
// using the resolved terminal signing key. Delegates to terminalassert.Mint;
// returns "" if the key is empty or identity is missing.
func MintTerminalAssertion(key, username, role, hiveID string, now time.Time) string {
	return terminalassert.Mint(key, username, role, hiveID, now)
}

// VerifyTerminalAssertion validates a terminal assertion against key and the
// verifier's own hiveID, returning the carried username and role. It fails
// closed on any mismatch: bad signature, wrong version (an SSO handoff token
// is NOT a terminal grant), expired/not-yet-valid, or a hiveID that is not
// THIS hive. Delegates to terminalassert.Verify; `now` is the verifier's clock.
func VerifyTerminalAssertion(key, token, expectedHiveID string, now time.Time) (username, role string, err error) {
	return terminalassert.Verify(key, token, expectedHiveID, now)
}
