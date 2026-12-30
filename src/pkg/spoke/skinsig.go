// Skin-bundle and index signatures (RFC #22969, S-33): the hub signs every
// published skin bundle and the catalogue index it serves, and spokes verify
// those signatures before installing anything from the marketplace.
//
// The construction copies heartbeat_sig.go deliberately: the SAME Ed25519 key
// pair the hub already derives from its master seed for SSO/session tokens and
// heartbeat responses, with a DOMAIN SEPARATOR inside the signed message so no
// artifact from one domain verifies in another (an SSO token is not a skin
// signature and vice versa). No new key, no new distribution: spokes already
// hold the matching public key as HIVE_SSO_PUBLIC_KEY, so every provisioned
// spoke can verify skin bundles the moment it upgrades — the same property that
// let the heartbeat response signature roll out without a flag day.
//
// A hub with no signing seed (no master secret configured) emits UNSIGNED
// artifacts. Spokes fail closed on that for marketplace installs: an install
// without a verifiable signature is refused, exactly like a bad one.
package spoke

import (
	"crypto/ed25519"
	"encoding/hex"
	"strings"
)

// Skin signature domains. Carried inside the signed message (not just chosen
// by the verifier) so a signature over one artifact class can never be
// replayed as another.
const (
	// SkinSigBundleDomain signs one published skin bundle's canonical bytes.
	SkinSigBundleDomain = "hive-skin-bundle-v1"
	// SkinSigIndexDomain signs the catalogue index document.
	SkinSigIndexDomain = "hive-skin-index-v1"
)

// SkinSigHeader carries the detached bundle signature on the hub's download
// response, mirroring SigHeader for heartbeat responses.
const SkinSigHeader = "X-Hive-Skin-Signature"

// The marketplace bundle answer headers (RFC #22969 S-33): the hub's
// marketplace download route sets them beside SkinSigHeader, and an
// installing spoke reads them back without a second catalogue round-trip.
// Declared here, next to the signature they travel with, and imported by
// every writer and reader (pkg/hub skinmarket.go and skinmcp.go,
// pkg/dashboard api_skin_marketplace.go and api_widget_skin.go) so a rename
// cannot be CI-green on one side only (hivecommons/hive#28450).
const (
	// SkinDigestHeader carries the published bundle's digest.
	SkinDigestHeader = "X-Hive-Skin-Digest"
	// SkinChannelHeader carries the bundle's most stable release channel.
	SkinChannelHeader = "X-Hive-Skin-Channel"
	// SkinTierHeader carries the bundle's publish tier.
	SkinTierHeader = "X-Hive-Skin-Tier"
)

// skinSigSep separates the domain from the body inside the signed message.
// A NUL byte cannot appear in either the domain constants or canonical JSON
// (which escapes control characters), so the split is unambiguous.
const skinSigSep = "\x00"

// SignSkinArtifact returns the detached, base64url-encoded Ed25519 signature
// over domain + skinSigSep + body, for the hub's hex Ed25519 signing seed.
//
// PRIVATE MATERIAL IN, PUBLIC ARTIFACT OUT, exactly like SignBody: seedHex is
// the hub-only seed (HubServer.ssoSigningSeed); the returned signature is safe
// to publish. Returns "" — never a partial or bogus signature — for an
// empty/invalid seed, so a keyless hub emits nothing rather than junk.
func SignSkinArtifact(seedHex, domain string, body []byte) string {
	seedHex = strings.TrimSpace(seedHex)
	if seedHex == "" || domain == "" {
		return ""
	}
	seed, err := hex.DecodeString(seedHex)
	if err != nil || len(seed) != ed25519.SeedSize {
		return ""
	}
	msg := skinSigMessage(domain, body)
	priv := ed25519.NewKeyFromSeed(seed)
	return sigB64.EncodeToString(ed25519.Sign(priv, msg))
}

// VerifySkinArtifact checks a detached signature made by SignSkinArtifact
// against one hex Ed25519 public key. Fails closed on every mismatch:
// unusable key, malformed signature, wrong domain or bad signature. The
// public-key length is checked BEFORE use because ed25519.Verify panics on a
// key of the wrong size.
func VerifySkinArtifact(pubHex, domain, sig string, body []byte) bool {
	pubHex = strings.TrimSpace(pubHex)
	if pubHex == "" || domain == "" {
		return false
	}
	pub, err := hex.DecodeString(pubHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	raw, err := sigB64.DecodeString(strings.TrimSpace(sig))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return false
	}
	return ed25519.Verify(ed25519.PublicKey(pub), skinSigMessage(domain, body), raw)
}

// skinSigMessage is the exact byte string a skin signature covers.
func skinSigMessage(domain string, body []byte) []byte {
	msg := make([]byte, 0, len(domain)+1+len(body))
	msg = append(msg, domain...)
	msg = append(msg, skinSigSep...)
	msg = append(msg, body...)
	return msg
}
