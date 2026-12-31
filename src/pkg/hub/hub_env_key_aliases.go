package hub

import "github.com/hivecommons/hive/pkg/hub/spoke"

// Dedicated spoke-side env vars. A hub-hosted spoke is provisioned with ONLY the
// derived sub-keys it needs (heartbeat + session + sso); it never receives the
// master HIVE_HUB_SECRET. Impersonation is a hub-only capability, so no spoke key
// exists for it — a spoke simply cannot mint or verify an impersonation grant.
//
// Every name that exists on both sides is declared as an ALIAS of the spoke
// leaf (spoke/keys.go), never as an independent literal — the #6719 regression
// shape, extended to the whole set by #29169: the hub provisions these names
// onto spokes and the spoke reads them back, so a divergent spelling compiles
// green on both sides and breaks key agreement only at runtime, on live hives.
// TestHubEnvConstantsAliasTheSpokeDefinitions and
// TestHubEnvConstantsAreDeclaredAsAliasesNotLiterals pin the link.
const (
	EnvHeartbeatKey = spoke.EnvHeartbeatKey
	EnvSessionKey   = spoke.EnvSessionKey
	// EnvSSOPublicKey carries the Ed25519 PUBLIC key a spoke verifies SSO handoff
	// tokens with (C2 follow-up). It replaces the old symmetric HIVE_SSO_KEY: a
	// spoke holding only the public key can verify hub-minted tokens but CANNOT mint
	// any. EnvSSOKeyLegacy is still read for one release so spokes rolling on an old
	// Deployment (symmetric HIVE_SSO_KEY, pre-cutover hub) keep working until the hub
	// re-provisions them with the public key.
	EnvSSOPublicKey = spoke.EnvSSOPublicKey
	// EnvSSOKeyLegacy is hub-only — the legacy symmetric name the hub still reads
	// during the cutover window — so it has no spoke counterpart to alias.
	EnvSSOKeyLegacy = "HIVE_SSO_KEY"
	// EnvInviteKey carries the per-hive contributor-invite signing key. The spoke
	// both mints and verifies invite tokens with it, so it is symmetric; it exists
	// so inviteSigningSecret() no longer has to read the raw master.
	EnvInviteKey = spoke.EnvInviteKey
	// EnvCustomerMatchKey carries the per-hive customers hub import match key.
	EnvCustomerMatchKey = spoke.EnvCustomerMatchKey
)
