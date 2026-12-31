package hub

import (
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/keyderive"
)

const (
	infoHeartbeatKey   = "hive-heartbeat-v1"
	infoSessionKey     = "hive-session-v1"
	infoSSOKey         = "hive-sso-v1"
	infoImpersonateKey = "hive-impersonate-v1"

	infoInviteKey = "hive-invite-v1"

	infoSSOEd25519Seed = "hive-sso-ed25519-v1"

	infoSessionEd25519Seed = "hive-session-ed25519-v1"
)

// deriveDomainKey returns a domain-separated sub-key of master for the given
// info label, as lowercase hex. Returns "" for an empty master so callers keep
// their existing "no secret configured → feature disabled / fail closed"
// behavior unchanged (an empty master must never derive to a usable key).
//
// THIN WRAPPER over pkg/keyderive.DomainKey (#6643). pkg/delegation's own
// deriveDomainKey wraps the same function, so the two packages can no longer
// drift the way byte-copied implementations could — a change here changes
// both. TestDeriveDomainKeyMatchesHubDerivation still pins the two wrappers
// against each other.
func deriveDomainKey(master, info string) string {
	return keyderive.DomainKey(master, info)
}

func derivePerHiveKey(master, info, hiveID string) string {
	return keyderive.PerHiveKey(master, info, hiveID)
}

// mintingSecret is the master every hub-side derivation below signs with: the
// ACTIVE generation's secret (#20102).
//
// A rotation writes the new master only to the generation set; it never
// updates s.hubSecret, which keeps holding the raw HIVE_HUB_SECRET /
// hub-secret.key value (generation 1). Deriving from s.hubSecret therefore
// kept the SSO handoff and the heartbeat signature on generation 1 after a
// rotation, while the sweep moved spokes onto the new generation's public key.
// That worked only while generation 1 was still delivered as _PREV, and broke
// sign-in and heartbeat verification on every swept spoke at retirement.
//
// s.hubSecret is used only when there is no generation set: hand-built test
// servers, and the untrusted-generations state, which keeps the documented
// single-master behaviour (see the generationsUntrusted arm in NewHubServer).
// On a hub that has never rotated the set holds one generation whose secret IS
// s.hubSecret, so every derived key is byte-identical to before.
func (s *HubServer) mintingSecret() string {
	if s == nil {
		return ""
	}
	if gs := s.currentGenerations(); gs != nil {
		return gs.currentSecret()
	}
	return s.hubSecret
}

// ssoSigningSeedForHive is the SSO-domain seed the hub signs a PER-HIVE
// artifact for hiveID with: the SSO handoff token for that hive and the
// heartbeat response signature sent to it (#20102).
//
// It is the current generation's seed, except while the sweep's last read of
// that hive's Deployment still attributed it to a previous generation that is
// still acceptable. Such a spoke holds only that generation's public key, so a
// current-generation signature would fail on it until the sweep reaches it,
// which can take hours on a large fleet. Signing it with the previous
// generation widens nothing: every verifier accepts that generation until
// verify_until anyway, and each token is bound to one hive ID. Once the sweep
// patches the spoke it holds the current key plus _PREV, so it accepts either
// signature until the next read records it on the current generation.
//
// Retirement ends this: a retired generation is not acceptable, so every hive
// gets the current generation's signature from then on. A hive with no
// observation (not swept, or the first sweep after a hub restart has not run
// yet) also gets the current generation.
func (s *HubServer) ssoSigningSeedForHive(hiveID string, now time.Time) string {
	if s == nil {
		return ""
	}
	gs := s.currentGenerations()
	if gs == nil {
		return s.ssoSigningSeed()
	}
	observed := s.observedSpokeGeneration(hiveID)
	if observed != 0 && observed != gs.Current {
		for _, g := range gs.acceptableGenerations(now) {
			if g.ID == observed {
				return deriveDomainKey(g.Secret, infoSSOEd25519Seed)
			}
		}
	}
	if observed == 0 {
		// No attribution yet: the first sweep after a hub restart has not read
		// this hive, or could not attribute it. A hive whose record predates
		// the current generation was provisioned with the previous one, and if
		// the sweep has since patched it, it also holds that key as _PREV, so
		// the previous generation verifies either way. A hive provisioned after
		// the rotation holds only the current key, so it keeps the default.
		if prev, ok := previousAcceptableGeneration(gs, now); ok && hiveProvisionedBefore(hiveID, gs) {
			return deriveDomainKey(prev.Secret, infoSSOEd25519Seed)
		}
	}
	return deriveDomainKey(gs.currentSecret(), infoSSOEd25519Seed)
}

// previousAcceptableGeneration returns the still-acceptable non-current
// generation, if any.
func previousAcceptableGeneration(gs *generationSet, now time.Time) (keyGeneration, bool) {
	for _, g := range gs.acceptableGenerations(now) {
		if g.ID != gs.Current {
			return g, true
		}
	}
	return keyGeneration{}, false
}

// hiveProvisionedBefore reports whether hiveID's SaaS record was created
// before the current generation was minted. Unknown on either side (no
// record, unparseable time, a current generation without a Created stamp)
// answers false, which keeps the current-generation default.
func hiveProvisionedBefore(hiveID string, gs *generationSet) bool {
	cur, ok := gs.currentGeneration()
	if !ok || cur.Created.IsZero() {
		return false
	}
	rec := loadSaaSHive(hiveID)
	if rec == nil {
		return false
	}
	created, err := time.Parse(time.RFC3339, strings.TrimSpace(rec.CreatedAt))
	if err != nil {
		return false
	}
	return created.Before(cur.Created)
}

// observedSpokeGeneration is the generation the last sweep attributed hiveID's
// Deployment to, or 0 when there is none.
func (s *HubServer) observedSpokeGeneration(hiveID string) int {
	if s == nil || hiveID == "" {
		return 0
	}
	s.perHiveEnvMu.RLock()
	defer s.perHiveEnvMu.RUnlock()
	return s.perHiveEnvSeen[hiveID].Generation
}

func (s *HubServer) heartbeatKey() string {
	return deriveDomainKey(s.mintingSecret(), infoHeartbeatKey)
}

func (s *HubServer) sessionKey() string {
	return deriveDomainKey(s.mintingSecret(), infoSessionKey)
}

// ssoSigningSeed returns the hex-encoded 32-byte Ed25519 SEED the hub signs SSO
// handoff tokens with (C2 follow-up: SSO is asymmetric). This is PRIVATE-key
// material and must NEVER be injected into a spoke — spokes get only the public
// key (SpokeSSOPublicKey / provisionSSOPublicKey). Returns "" for an empty master
// so minting stays fail-closed.
func (s *HubServer) ssoSigningSeed() string {
	return deriveDomainKey(s.mintingSecret(), infoSSOEd25519Seed)
}

func (s *HubServer) impersonateKey() string {
	return deriveDomainKey(s.mintingSecret(), infoImpersonateKey)
}

// sessionSigningSeed returns the hex-encoded 32-byte Ed25519 SEED the hub signs
// session cookies with (audit N2). PRIVATE key material: it must NEVER be
// injected into a spoke — spokes receive only sessionPublicKey().
func (s *HubServer) sessionSigningSeed() string {
	return deriveDomainKey(s.mintingSecret(), infoSessionEd25519Seed)
}

// sessionPublicKey returns the hex Ed25519 PUBLIC key a spoke verifies hub
// session cookies with. Safe to place in a Deployment: it verifies, it cannot
// sign.
func (s *HubServer) sessionPublicKey() string {
	return ssoPublicKeyFromSeed(s.sessionSigningSeed())
}

// provisionSessionPublicKey is the provisioning-time mirror of
// sessionPublicKey, resolved against the CURRENT generation's secret
// (provisionCurrentSecret). Before any rotation exists that is byte-identical
// to provisionMasterSecret().
func provisionSessionPublicKey() string {
	return ssoPublicKeyFromSeed(deriveDomainKey(provisionCurrentSecret(), infoSessionEd25519Seed))
}

// provisionTerminalKey returns the PER-HIVE terminal signing key injected into a
// spoke as HIVE_TERMINAL_KEY (audit N3).
//
// The terminal assertion is minted on the spoke (dashboard/session.go) and
// verified on that same spoke (proxy/server.js), so a symmetric key is the right
// shape here — unlike the hub session cookie, no other party needs to verify it.
// What was wrong was that TerminalSigningKey() fell through to HIVE_SESSION_KEY,
// which is fleet-uniform: an assertion minted with spoke A's key verified on
// spoke B, so any spoke could forge a shell grant for any user on any tenant.
//
// Binding the key to the hive ID closes that without changing the mint/verify
// code on either side — TerminalSigningKey() and the proxy's mirror already
// prefer HIVE_TERMINAL_KEY; provisioning simply never set it.
func provisionTerminalKey(hiveID string) string {
	return derivePerHiveKey(provisionCurrentSecret(), infoTerminalKey, hiveID)
}

// provisionHeartbeatKey returns the PER-HIVE heartbeat bearer injected into a
// spoke as HIVE_HEARTBEAT_KEY (audit N1).
//
// The spoke presents this to the hub, so unlike the terminal key it crosses the
// trust boundary — but it is still symmetric, because the hub can re-derive it
// on demand from the master plus the claimed hive ID. That is precisely what
// makes the identity binding possible: with a fleet-shared bearer the hub had no
// way to check that the caller was the hive it claimed to be, which is why
// handleHeartbeat trusted body-supplied hive_id and three key-delivery lanes
// became IDOR.
func provisionHeartbeatKey(hiveID string) string {
	return derivePerHiveKey(provisionCurrentSecret(), infoHeartbeatKey, hiveID)
}

// provisionInviteKey returns the PER-HIVE contributor-invite signing key injected
// into a spoke as HIVE_INVITE_KEY.
//
// Mirrors provisionTerminalKey exactly: the token is both minted and verified on
// the same spoke (dashboard/api_contribute.go), so a symmetric key is the right
// shape, and binding it to the hive ID means an invite link from one tenant is
// meaningless on another.
//
// The point of this var is removing the last spoke-side READER of the raw master:
// inviteSigningSecret() used HIVE_HUB_SECRET itself as the HMAC key, so the invite
// lane was the one place a spoke still needed the master to function. With this
// injected it does not.
func provisionInviteKey(hiveID string) string {
	return derivePerHiveKey(provisionCurrentSecret(), infoInviteKey, hiveID)
}

// provisionCustomerMatchKey returns the PER-HIVE key a spoke salts GitHub login
// hashes with for the customers hub import, injected as HIVE_CUSTOMER_MATCH_KEY.
// It is customerMatchKey against the CURRENT generation, so a re-provisioned or
// reconciled spoke moves to the current key after a master rotation (the hub
// still accepts every live generation via customerMatchKeys). Hub-hosted spokes
// never hold the master, so without this the import has no key and stays inert.
func provisionCustomerMatchKey(hiveID string) string {
	return customerMatchKey(provisionCurrentSecret(), hiveID)
}

// heartbeatKeyFor returns the per-hive heartbeat bearer the hub EXPECTS from
// hiveID. Mirror of provisionHeartbeatKey, resolved against the running hub's
// own master rather than the provisioning-time lookup.
func (s *HubServer) heartbeatKeyFor(hiveID string) string {
	return derivePerHiveKey(s.mintingSecret(), infoHeartbeatKey, hiveID)
}

// verifyHeartbeatBearer authenticates a heartbeat and BINDS it to the claimed
// hive (audit N1/F2).
//
// The ONLY accepted credential is the per-hive bearer for exactly this hiveID:
// HMAC(master, infoHeartbeatKey || 0x00 || hiveID). Because the hub re-derives
// it from the hive ID the caller claims, presenting it proves the caller is THAT
// hive — the claimed identity is self-authenticating.
//
// A fleet-wide lane used to be accepted alongside it: deriveDomainKey(master,
// infoHeartbeatKey), a pure function of the single hub master and therefore
// stamped identically into every spoke. Possession proved "some provisioned
// spoke" and never "THIS hive", and handleHeartbeat trusts the body-supplied
// hive_id, so any spoke could beat as any victim and be handed the victim's key
// material. That lane is DELETED (F2). It was retained only to avoid a flag-day
// cutover; the precondition for removal has since been met — every spoke either
// holds an injected per-hive bearer or self-derives one from the master plus its
// own HIVE_ID (SpokeHeartbeatKey), which needs no hub-side re-provisioning.
//
// Fails closed: an empty bearer, or an empty hiveID (which makes the per-hive
// derivation return ""), authenticates nothing. The comparison is constant-time.
//
// ROTATION (master-key-rotation.md, follow-on PR #2): the bearer is tried
// against the per-hive derivation from EVERY master generation the hub still
// accepts, current first. See verifyHeartbeatBearerAcrossGenerations for why
// trial verification is the only option here and why it does NOT re-open F2.
func (s *HubServer) verifyHeartbeatBearer(presented, hiveID string) bool {
	_, ok := s.verifyHeartbeatBearerGeneration(presented, hiveID)
	return ok
}

// setHubSecret replaces the hub's master AND the generation set derived from it,
// keeping the two in lockstep.
//
// These are two representations of ONE fact, and once any verifier reads the
// generation set (this PR makes the heartbeat the second such verifier, after
// the impersonation cookie), assigning s.hubSecret alone leaves the hub deriving
// keys from a master it no longer believes it has. That drift is silent: the
// build is fine, the types are fine, and the only symptom is a 401.
//
// Setting a fresh master necessarily DISCARDS any previous generations — there
// is no basis on which to keep verifying against generations of a master that is
// being replaced wholesale rather than rotated. A real rotation goes through
// generationSet.rotate, which is what preserves the outgoing generation.
func (s *HubServer) setHubSecret(secret string) {
	if s == nil {
		return
	}
	s.hubSecret = secret
	s.keyGenerations = legacyGenerationSet(secret)
}

// verifyHeartbeatBearerGeneration is verifyHeartbeatBearer with the accepting
// master generation reported, so an operator can see whether any spoke is still
// authenticating with pre-rotation material rather than having to infer it.
//
// keyGenerations is nil only in hand-built test servers. Those fall back to the
// single-master path so this stays a pure addition of a second KEY rather than
// a change to what authenticates.
func (s *HubServer) verifyHeartbeatBearerGeneration(presented, hiveID string) (int, bool) {
	if s == nil || presented == "" {
		return 0, false
	}
	// Self-service (byo-) hives (#18060): the ONLY accepted credential is the
	// random key the hub minted for exactly this ID, checked against its stored
	// hash. The master-derived paths below are never tried for a byo- ID, so no
	// holder of HIVE_HUB_SECRET or a master-derived key can beat as one, and a
	// self-service key is never compared against any other hive's record.
	if IsSelfServiceHiveID(hiveID) {
		if s.selfService.verify(hiveID, presented) {
			return selfServiceBearerGeneration, true
		}
		return 0, false
	}
	if gs := s.currentGenerations(); gs != nil {
		return verifyHeartbeatBearerAcrossGenerations(gs, presented, hiveID, time.Now())
	}
	perHive := s.heartbeatKeyFor(hiveID)
	if perHive != "" && secureCompareHub(presented, perHive) {
		return legacyGenerationID, true
	}
	return 0, false
}

// verifyHeartbeatBearerAcrossGenerations is BOUNDED TRIAL VERIFICATION of the
// heartbeat bearer against every live master generation.
//
// WHY TRIAL AND NOT A MARKER. The bearer IS the derived key, presented raw in
// the Authorization header — there is no envelope to put a "g<N>." in. Its
// format is also a contract with already-deployed spoke Deployments
// (HIVE_HEARTBEAT_KEY) and with SpokeHeartbeatKey()'s self-derive lane, so
// changing the format would make the rotation mechanism itself require the
// fleet-wide flag day it exists to avoid. Trial verification is what the design
// prescribes for exactly this class of artifact.
//
// THE BOUND IS THE WHOLE ARGUMENT. maxLiveGenerations == 2, so the worst case is
// two HMAC computations where there was one — strictly less than the rest of a
// heartbeat already costs, and an attacker cannot use it as an asymmetric-cost
// lever because the count is capped by the loader rather than by anything the
// caller supplies.
//
// !! AUDIT F2 (Critical, open across five audits) MUST NOT REGRESS. !!
//
// F2 was closed by DELETING the fleet-wide lane — deriveDomainKey(master,
// infoHeartbeatKey), a value stamped byte-identically into every spoke, whose
// possession proved "some provisioned spoke" and never "THIS hive". Because
// handleHeartbeat trusts the body-supplied hive_id, that lane let any spoke beat
// as any victim and be handed the victim's key material.
//
// This function adds a second GENERATION, not a second LANE. Every candidate
// below is derivePerHiveKey(g.Secret, infoHeartbeatKey, hiveID) — identity-bound
// under EVERY generation, and derivePerHiveKey returns "" for an empty hiveID so
// an identity-less caller authenticates nothing no matter how many generations
// exist. There is deliberately no code path here that derives without hiveID; if
// one ever appears, F2 is re-opened.
//
// TIMING. Every attempt uses secureCompareHub (subtle.ConstantTimeCompare), and
// the loop deliberately does NOT return early on a match: it ORs the results and
// evaluates every acceptable generation regardless. Early return would leak,
// through response latency, WHICH generation accepted a bearer — which is a
// (small) oracle telling an attacker whether a given spoke has converged onto
// the new key, and therefore which spokes are still holding material derived
// from a master the operator is trying to retire. Two HMACs is cheap enough that
// there is no reason to buy anything with that leak.
//
// Returns the accepting generation ID, which is 0 when nothing accepted.
func verifyHeartbeatBearerAcrossGenerations(gs *generationSet, presented, hiveID string, now time.Time) (int, bool) {
	if presented == "" || hiveID == "" {
		return 0, false
	}
	acceptable := gs.acceptableGenerations(now)
	if len(acceptable) == 0 {
		return 0, false
	}
	matched := 0
	for _, g := range acceptable {
		// F2: identity-bound under EVERY generation. Never deriveDomainKey.
		perHive := derivePerHiveKey(g.Secret, infoHeartbeatKey, hiveID)
		if perHive == "" {
			continue
		}
		// The compare is on its OWN line, unconditionally, so it runs for every
		// acceptable generation. Folding it into the `if` below as
		// `secureCompareHub(...) && matched == 0` would work today only because
		// Go evaluates the left operand first — a reordering during some future
		// tidy-up would silently reintroduce the early-exit timing leak. Keep
		// them separate.
		ok := secureCompareHub(presented, perHive)
		if ok && matched == 0 {
			matched = g.ID
		}
	}
	return matched, matched != 0
}

// heartbeatBearerIsPerHive reports whether the presented bearer is the
// identity-bound one. Retained after the F2 deletion because it still backs the
// live GET /api/saas/admin/auth-rollout telemetry (noteHeartbeatAuthPath →
// AuthRolloutStatus), which now serves a different purpose: rather than gating
// the deletion, it lets an operator SEE which hives are authenticating and
// confirm none regressed. Post-F2 a bearer that is not per-hive no longer
// verifies at all, so callers observe this only for bearers that already passed
// verifyHeartbeatBearer.
//
// ROTATION: this must consider every live generation for the same reason the
// verifier does. A spoke that has not yet been reconciled onto the new master
// presents a bearer derived from the PREVIOUS generation — still per-hive, still
// identity-bound, still accepted. Checking only the current generation would
// report it as "not per-hive" and make the auth-rollout surface show a fleet-wide
// F2 regression that has not happened, during exactly the window an operator is
// watching that surface most closely.
func (s *HubServer) heartbeatBearerIsPerHive(presented, hiveID string) bool {
	if s == nil {
		return false
	}
	// A self-service key is bound to one hive ID by construction (#18060).
	if IsSelfServiceHiveID(hiveID) {
		return s.selfService.verify(hiveID, presented)
	}
	if gs := s.currentGenerations(); gs != nil {
		_, ok := verifyHeartbeatBearerAcrossGenerations(gs, presented, hiveID, time.Now())
		return ok
	}
	perHive := s.heartbeatKeyFor(hiveID)
	return perHive != "" && secureCompareHub(presented, perHive)
}

// ssoPublicKeyFromSeed expands a hex Ed25519 seed into the hex-encoded 32-byte
// public key. Returns "" if seedHex is not a valid 32-byte seed. Used by both the
// hub-side public-key accessor and provisioning so the spoke and hub agree on the
// exact public key derived from one master.
//
// THIN WRAPPER over pkg/keyderive.Ed25519PublicKeyFromSeed (#6643), which
// pkg/delegation.PublicKeyFromSeed also wraps — one implementation instead of
// two hand-copied ones.
func ssoPublicKeyFromSeed(seedHex string) string {
	return keyderive.Ed25519PublicKeyFromSeed(seedHex)
}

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

// spokeDomainKey resolves a domain sub-key for spoke-side code. It prefers the
// dedicated per-domain env var (the modern, least-privilege provisioning path).
// If that is empty it falls back to deriving the sub-key from HIVE_HUB_SECRET —
// the backward-compatible path for (a) self-hosted hives whose operator legitimately
// holds the master and points heartbeats at their own hub, and (b) any spoke still
// rolling on an OLD Deployment that injected the master before this change. In the
// fallback the spoke still gets the CORRECT domain-separated key, so hub verification
// (which now expects the derived key) succeeds either way. Returns "" only when
// neither source is configured, preserving each caller's fail-closed behavior.
func spokeDomainKey(envVar, info string) string {
	if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
		return v
	}
	return deriveDomainKey(strings.TrimSpace(os.Getenv("HIVE_HUB_SECRET")), info)
}

// EnvHiveID is the spoke's own hive identity, injected into every hosted
// Deployment and read by loadOrGenerateHiveID as the authoritative source. It is
// the second input SpokeHeartbeatKey needs to SELF-DERIVE the per-hive bearer.
const EnvHiveID = "HIVE_ID"

// SpokeHeartbeatKey returns the bearer a spoke presents on /api/heartbeat and
// /api/task-status. Exported for use from the dashboard/heartbeat call sites.
//
// Resolution order, most to least identity-bound (audit F2):
//
//  1. HIVE_HEARTBEAT_KEY — the hub-injected value. Since the N1 provisioning
//     change this IS the per-hive bearer, so a spoke provisioned at any point
//     after that change is already identity-bound with no code involved.
//  2. Self-derived per-hive bearer, from HIVE_HUB_SECRET + HIVE_ID. This is the
//     lane that makes an IN-PLACE cutover possible without re-provisioning.
//  3. Fleet-wide derivation from HIVE_HUB_SECRET alone — the legacy value, kept
//     only for a spoke that genuinely cannot identify itself (no HIVE_ID).
//
// Lane 2 is the F2 fix. The per-hive bearer is HMAC(master, info || 0x00 ||
// hiveID) — a pure function of two things the spoke ALREADY HOLDS. Any spoke
// with both the master and its own hive ID can compute the identity-bound bearer
// itself, with no hub action, no new secret, and no re-provision. Measured on the
// live fleet, 62 of 65 spokes are already on lane 1 and the remaining 3 have
// HIVE_HEARTBEAT_KEY absent but HIVE_HUB_SECRET and HIVE_ID both present — so
// they move from the fleet-wide bearer to the per-hive one the moment they roll
// this code, which is what lets the hub's legacy lane be deleted afterwards.
//
// A spoke deriving lane 2 is strictly SAFER than one deriving lane 3: it presents
// a credential that only authenticates as itself. This does not weaken the
// self-hosted case either — a single-tenant operator's hub re-derives the same
// per-hive value from the same master, so verification succeeds unchanged.
//
// Lane 3 remains only for the degenerate "master but no identity" configuration.
// derivePerHiveKey returns "" for an empty hive ID rather than silently sharing
// one key again, so that case is detected rather than assumed away.
func SpokeHeartbeatKey() string {
	if v := strings.TrimSpace(os.Getenv(EnvHeartbeatKey)); v != "" {
		return v
	}
	master := strings.TrimSpace(os.Getenv("HIVE_HUB_SECRET"))
	if hiveID := strings.TrimSpace(os.Getenv(EnvHiveID)); hiveID != "" {
		if perHive := derivePerHiveKey(master, infoHeartbeatKey, hiveID); perHive != "" {
			return perHive
		}
	}
	return deriveDomainKey(master, infoHeartbeatKey)
}

// SpokeSessionKey returns the key a spoke uses to VERIFY the hub-minted
// `hive_hub_user` session/terminal cookie. It signs nothing on the spoke.
func SpokeSessionKey() string { return spokeDomainKey(EnvSessionKey, infoSessionKey) }

// SpokeInviteKey returns the PER-HIVE key a spoke both mints and verifies
// contributor invite tokens with (dashboard.inviteSigningSecret).
//
// Resolution order mirrors TerminalSigningKey exactly, because the two keys have
// exactly the same shape — symmetric, spoke-local, minted and verified by the
// same process:
//
//  1. HIVE_INVITE_KEY — the hub-injected per-hive key (provisionInviteKey).
//  2. Self-derived per-hive key from HIVE_HUB_SECRET + HIVE_ID.
//
// Returns "" when neither resolves, so the caller keeps its existing fail-closed
// fallback (a persisted per-instance random secret) rather than signing with an
// empty key.
//
// WHY THIS EXISTS. inviteSigningSecret's lane 2 used the RAW MASTER as the HMAC
// key — not a key derived from it, the master itself. Measured on the live fleet
// that is the lane in use on 65/65 spokes, because HIVE_INVITE_KEY is emitted by
// the provisioning template but is NOT carried by the reconcile sweep, so no live
// spoke has ever received it. Two consequences, both fixed by routing through
// here:
//
//   - The master is fleet-uniform, so every spoke signed invites with the SAME
//     key: an invite minted on one tenant verified on every other, defeating the
//     per-hive binding provisionInviteKey was introduced to provide.
//   - Using the master directly as an HMAC key gives the invite lane no domain
//     separation at all — a signing oracle over attacker-influenced input keyed
//     by the master that also protects heartbeats, sessions and SSO.
//
// ROTATION (master-key-rotation.md PR #5): as with the terminal key there is no
// trial verification and none is possible — a spoke holds one master, never a
// generation set. Rotation re-keys invites once; in-flight invite links become
// invalid, which the invite flow already tolerates (verifyInviteToken returning
// "" means "no attribution", never an error).
func SpokeInviteKey() string {
	if v := strings.TrimSpace(os.Getenv(EnvInviteKey)); v != "" {
		return v
	}
	return derivePerHiveKey(
		strings.TrimSpace(os.Getenv("HIVE_HUB_SECRET")),
		infoInviteKey,
		strings.TrimSpace(os.Getenv(EnvHiveID)),
	)
}

// SpokeSSOPublicKey returns the Ed25519 PUBLIC key a spoke uses to VERIFY a
// hub-minted SSO handoff token (C2 follow-up: SSO is asymmetric). It signs nothing
// on the spoke and — unlike the old symmetric key — cannot be used to mint a token
// even by a hostile spoke operator who reads it from the pod env.
//
// Resolution order:
//  1. HIVE_SSO_PUBLIC_KEY — the modern, least-privilege injection (public key only).
//  2. Derive from HIVE_HUB_SECRET — for self-hosted hives whose operator legitimately
//     holds the master and points SSO at their own hub, and for any spoke rolling on
//     an OLD Deployment that injected the master before the C2 change. The spoke
//     derives the SAME public key the hub signs against, so verification succeeds.
//
// It deliberately does NOT fall back to the legacy symmetric HIVE_SSO_KEY: that key
// is not an Ed25519 public key, so it can neither verify a -v2 token nor be turned
// into the correct public key without the master. A spoke that still holds only the
// legacy symmetric key will get "" here and fail SSO closed until the hub
// re-provisions it with HIVE_SSO_PUBLIC_KEY (the mint side moved to -v2 in lockstep).
func SpokeSSOPublicKey() string {
	if v := strings.TrimSpace(os.Getenv(EnvSSOPublicKey)); v != "" {
		return v
	}
	return ssoPublicKeyFromSeed(SSOSigningSeedFromMaster(strings.TrimSpace(os.Getenv("HIVE_HUB_SECRET"))))
}

// SSOSigningSeedFromMaster derives the hex Ed25519 signing SEED from a master
// secret. This is PRIVATE-key material: it can mint SSO tokens, so it must only be
// used where the caller legitimately holds the master (the hub itself, or a
// self-hosted operator's own tooling/tests). It intentionally requires the master
// — a spoke, which holds only the public key, can never produce this seed. Returns
// "" for an empty master (fail-closed).
func SSOSigningSeedFromMaster(master string) string {
	return deriveDomainKey(master, infoSSOEd25519Seed)
}

// provisionMasterSecret resolves the hub's MASTER secret at provision time, the
// same way NewHubServer does: prefer HIVE_HUB_SECRET, else the persisted
// hubSecretPath (/data/saas/hub-secret.key in production). Used ONLY to derive
// the per-domain sub-keys that get injected into a spoke — the master itself is
// never placed in the Deployment.
func provisionMasterSecret() string {
	if s := strings.TrimSpace(os.Getenv("HIVE_HUB_SECRET")); s != "" {
		return s
	}
	if data, err := os.ReadFile(hubSecretPath); err == nil {
		return strings.TrimSpace(string(data))
	}
	return ""
}

// provisionGenerationSet resolves the generation set that provision-time and
// reconcile-time derivation share.
//
// WHY THIS EXISTS AS ONE FUNCTION. saas_provision.go's template data map and
// perhive_env_reconcile.go's desiredPerHiveEnv must derive the five per-hive
// env vars byte-identically — desiredPerHiveEnv's own doc comment says so, and
// the consequence of divergence is not subtle: the sweep would see "drift" on
// every freshly provisioned hive, patch it, and roll its pod every cycle
// forever. Making them both resolve their master through THIS function means a
// rotation cannot move one side without the other.
//
// AUDIT 8 / F19 — THIS FUNCTION USED TO BE INERT.
//
// It previously read:
//
//	if gs := provisionGenerationsOverride; gs != nil { return gs }
//	return legacyGenerationSet(provisionMasterSecret())
//
// and provisionGenerationsOverride was written by NOTHING but a test helper. So
// in production it unconditionally returned generation 1 built from the raw
// /data/saas/hub-secret.key — a file rotateMasterSecret never rewrites. The
// hub's MINTING and VERIFYING side used the real persisted set
// (s.keyGenerations); this, the entire SPOKE-BOUND derivation side, used a set
// nothing could ever advance. The two were disjoint, so a rotation changed what
// the hub minted but never what the fleet held: the sweep computed "desired"
// from generation 1, saw no drift against what spokes already had, and patched
// nothing. Every one of the seven rotation PRs was dead on arrival.
//
// THE FIX is the package-level pointer below, installed by NewHubServer from
// the same load that populates s.keyGenerations. Now one set feeds both sides
// and a rotation moves them together.
//
// THREE STATES, and the third is the F20 handoff:
//
//   - INSTALLED (liveGenerations non-nil): return the hub's live set. After a
//     rotation this is the new current generation, which is the whole point.
//
//   - NOT INSTALLED (liveGenerations nil, liveGenerationsUntrusted false): no
//     HubServer has been constructed in this process. This is the state of
//     every unit test that derives keys without building a hub, and of any
//     provisioning helper invoked before NewHubServer runs. Fall back to
//     legacyGenerationSet(provisionMasterSecret()) — byte-identical to the
//     pre-F19 behaviour, which is what keeps this a no-op on an un-rotated hub.
//
//   - UNTRUSTED (liveGenerationsUntrusted true): NewHubServer could not
//     establish which generation is current (F20's generationsUntrusted). REFUSE
//     — return nil, do not re-derive our own notion from the raw master file.
//     Falling back here would be the exact silent un-rotation F20 fixed on the
//     minting side, reintroduced on the derivation side: the master file holds
//     SUPERSEDED generation-1 material once a rotation has happened, and writing
//     keys derived from it onto live Deployments would push the whole fleet
//     BACKWARDS onto a retired generation. nil propagates as "" through
//     currentSecret(), which desiredPerHiveEnv's empty-master guard already
//     turns into "skip this hive, patch nothing".
//
// Returns nil for an empty master, and currentSecret() on a nil set returns ""
// — so the fail-closed contract every caller already relies on (deriveDomainKey
// and derivePerHiveKey both return "" for an empty master) is preserved through
// the nil case rather than needing a new one.
func provisionGenerationSet() *generationSet {
	// The test seam still wins, so the ROTATED case stays drivable without
	// standing up a HubServer. See provisionGenerationsOverride.
	if gs := provisionGenerationsOverride; gs != nil {
		return gs
	}
	liveGenerationsMu.RLock()
	gs, untrusted, root := liveGenerations, liveGenerationsUntrusted, liveGenerationsRoot
	liveGenerationsMu.RUnlock()
	if untrusted {
		// FAIL CLOSED. Never re-derive from the raw master here — see above.
		return nil
	}
	ambient := provisionMasterSecret()
	// #20102. The installed set is authoritative when it was LOADED against
	// the ambient master (root) and has since changed only by rotation or
	// retirement, OR when it still holds that master. The root check is what
	// survives retirement: once generation 1 is retired the set no longer
	// contains the ambient master, which stays generation 1 forever because a
	// rotation never rewrites it. Without the root check this fell back to
	// legacyGenerationSet(ambient) and the sweep pushed the RETIRED
	// generation's keys back onto every spoke.
	if gs != nil && ((root != "" && root == ambient) || generationSetDescendsFrom(gs, ambient)) {
		return gs
	}
	return legacyGenerationSet(ambient)
}

// generationSetDescendsFrom reports whether gs is a set this process's ambient
// master could legitimately have produced — i.e. whether SOME generation in it
// holds that master.
//
// WHY THE INSTALLED SET IS NOT UNCONDITIONALLY AUTHORITATIVE. liveGenerations is
// process-global, but provisionMasterSecret() is re-read from the environment
// (HIVE_HUB_SECRET) or the file on every call. Those can disagree, and when they
// do the installed set is STALE — it descends from a master this process is no
// longer configured with. Deriving from a stale set would hand spokes keys that
// verify against nothing.
//
// The invariant that makes the check sound: rotation only ever ADDS a
// generation and demotes the outgoing one (generationSet.rotate carries the
// previous current forward), so on a correctly-installed hub the ambient master
// is still present in the set as either the current or the previous generation.
// A set that contains it is therefore a legitimate descendant; one that does not
// belongs to a different master entirely.
//
// That invariant ends at RETIREMENT, which drops the generation holding the
// ambient master. provisionGenerationSet therefore also trusts a set whose
// recorded root (liveGenerationsRoot) is the ambient master (#20102).
//
// This is what keeps the un-rotated fallback honest and is load-bearing for
// TestPerHiveEnvGenerationIsAReadPathChangeToday and friends: a test that builds
// a HubServer pins the global to that hub's master, and a LATER test using a
// different master must not silently derive from the earlier one. In production
// it covers the same shape — a second NewHubServer, or an operator changing
// HIVE_HUB_SECRET without the generations file following.
//
// Returns false for a nil set or an empty master so both fall through to the
// legacy path, which is itself nil-for-empty. Comparison is a plain string
// equality on secrets already held in memory by this process; it is not a
// verification of attacker-supplied input, so constant time is not required.
func generationSetDescendsFrom(gs *generationSet, master string) bool {
	if gs == nil || master == "" {
		return false
	}
	for _, g := range gs.Generations {
		if g.Secret == master {
			return true
		}
	}
	return false
}

// liveGenerations is the hub's live generation set as seen by the spoke-bound
// derivation path, installed by NewHubServer and replaced by rotateMasterSecret.
//
// WHY A PACKAGE-LEVEL POINTER AND NOT A RECEIVER. Every caller in the
// derivation chain — desiredPerHiveEnv, provisionHeartbeatKey,
// provisionTerminalKey, provisionInviteKey, provisionSessionPublicKey, and
// saas_provision.go's template map — is a free function, and several are called
// from template expansion that has no HubServer in scope. Threading a receiver
// through all of them is the larger refactor; the audit explicitly sanctions
// either shape. This is the smaller change and it makes the two sides share one
// object rather than two copies that can drift.
//
// A generation set is only ever REPLACED, never mutated (see
// currentGenerations), so a reader that takes this pointer holds a
// self-consistent snapshot for as long as it needs it.
var (
	liveGenerationsMu sync.RWMutex
	liveGenerations   *generationSet
	// liveGenerationsUntrusted latches the F20 generationsUntrusted outcome.
	//
	// It is a SEPARATE flag rather than a sentinel value of liveGenerations
	// because nil has to keep meaning "no hub in this process" for the unit
	// tests that never build one. Collapsing "untrusted" into "nil" would make
	// every such test take the refuse path and derive nothing.
	liveGenerationsUntrusted bool
	// liveGenerationsRoot is the ambient master the installed set was loaded
	// against by NewHubServer (#20102). Rotation and retirement keep it, since
	// both only evolve that same set; any other install clears it. It is
	// compared only with provisionMasterSecret() and never leaves the process.
	liveGenerationsRoot string
)

// setLiveGenerations installs the set the spoke-bound derivation path reads.
//
// It records no root, so provisionGenerationSet trusts the set only while it
// still holds the ambient master. NewHubServer installs through
// installLiveGenerations and rotation and retirement through
// advanceLiveGenerations, which is what lets a rotation reach the fleet (F19)
// and keeps it there after retirement (#20102). untrusted latches the
// fail-closed state and is only ever set from the generationsUntrusted branch.
func setLiveGenerations(gs *generationSet, untrusted bool) {
	liveGenerationsMu.Lock()
	defer liveGenerationsMu.Unlock()
	liveGenerations = gs
	liveGenerationsUntrusted = untrusted
	liveGenerationsRoot = ""
}

// installLiveGenerations installs the set NewHubServer loaded and records the
// ambient master it was loaded against, so provisionGenerationSet keeps
// trusting the set after the generation holding that master retires (#20102).
func installLiveGenerations(gs *generationSet, root string) {
	liveGenerationsMu.Lock()
	defer liveGenerationsMu.Unlock()
	liveGenerations = gs
	liveGenerationsUntrusted = false
	liveGenerationsRoot = strings.TrimSpace(root)
	if gs == nil {
		liveGenerationsRoot = ""
	}
}

// advanceLiveGenerations installs the result of a rotation or retirement of
// the live set. It keeps the recorded root: the new set descends from the one
// NewHubServer loaded, whether or not it still contains the ambient master.
func advanceLiveGenerations(next *generationSet) {
	liveGenerationsMu.Lock()
	defer liveGenerationsMu.Unlock()
	liveGenerations = next
	liveGenerationsUntrusted = false
	if next == nil {
		liveGenerationsRoot = ""
	}
}

// provisionGenerationsOverride replaces the resolved generation set.
//
// RETAINED DELIBERATELY after F19 wired provisionGenerationSet() to the live
// set. It is still the only way to drive the derivation path from an explicit
// set without constructing a whole HubServer, and the tests that use it
// (perhive_env_generation_test.go) are the ones that distinguish "derives from
// the CURRENT generation" from "derives from the raw master" — the exact
// test-that-passes-for-the-wrong-reason this seam prevents. Removing it would
// delete that coverage, so it stays.
//
// nil in production, set only via withProvisionGenerations in tests. Read
// without a lock because it is only ever written before the code under test
// runs, from that test's own goroutine.
var provisionGenerationsOverride *generationSet

// provisionCurrentSecret is the MINTING master at provision/reconcile time: the
// secret of the current generation. Every spoke-bound derivation goes through
// this rather than provisionMasterSecret() directly, so that after a rotation
// newly provisioned and newly reconciled spokes both receive material from the
// new current generation while the hub's dual acceptance keeps the not-yet-
// converged spokes authenticating against the demoted previous one.
func provisionCurrentSecret() string {
	return provisionGenerationSet().currentSecret()
}
