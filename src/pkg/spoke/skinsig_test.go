package spoke

import (
	"crypto/ed25519"
	"encoding/hex"
	"strings"
	"testing"
)

func skinSigTestSeed(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(priv.Seed())
}

func skinSigTestPub(t *testing.T, seedHex string) string {
	t.Helper()
	seed, err := hex.DecodeString(seedHex)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey))
}

func TestSkinSigSignVerifyRoundTrip(t *testing.T) {
	seed := skinSigTestSeed(t)
	pub := skinSigTestPub(t, seed)
	body := []byte(`{"metadata":{"id":"clubanderson/honey-amp"}}`)

	sig := SignSkinArtifact(seed, SkinSigBundleDomain, body)
	if sig == "" {
		t.Fatal("SignSkinArtifact returned empty for a valid seed")
	}
	if !VerifySkinArtifact(pub, SkinSigBundleDomain, sig, body) {
		t.Fatal("signature did not verify")
	}
}

func TestSkinSigRejectsTamperedBody(t *testing.T) {
	seed := skinSigTestSeed(t)
	pub := skinSigTestPub(t, seed)
	body := []byte("canonical bytes")
	sig := SignSkinArtifact(seed, SkinSigBundleDomain, body)
	if VerifySkinArtifact(pub, SkinSigBundleDomain, sig, []byte("canonical bytez")) {
		t.Fatal("tampered body verified")
	}
	if VerifySkinArtifact(pub, SkinSigBundleDomain, "bogus", body) {
		t.Fatal("malformed signature verified")
	}
}

func TestSkinSigDomainsDoNotCross(t *testing.T) {
	seed := skinSigTestSeed(t)
	pub := skinSigTestPub(t, seed)
	body := []byte("canonical bytes")
	sig := SignSkinArtifact(seed, SkinSigBundleDomain, body)
	if VerifySkinArtifact(pub, SkinSigIndexDomain, sig, body) {
		t.Fatal("bundle signature verified in the index domain")
	}
	// An SSO-token-style signature over the same bytes with no skin domain
	// must not verify as a skin artifact either.
	raw := SignBody(seed, body)
	if VerifySkinArtifact(pub, SkinSigBundleDomain, raw, body) {
		t.Fatal("undomained signature verified as a skin signature")
	}
}

func TestSkinSigFailsClosed(t *testing.T) {
	seed := skinSigTestSeed(t)
	pub := skinSigTestPub(t, seed)
	body := []byte("canonical bytes")
	if sig := SignSkinArtifact("", SkinSigBundleDomain, body); sig != "" {
		t.Fatal("empty seed produced a signature")
	}
	if sig := SignSkinArtifact("not-hex", SkinSigBundleDomain, body); sig != "" {
		t.Fatal("invalid seed produced a signature")
	}
	// NOTE: a public key passed as the seed is also 32 bytes, so it signs
	// with a DIFFERENT (useless) key rather than failing — the same property
	// SignBody has; verification with the real public key is what catches it.
	sig := SignSkinArtifact(seed, SkinSigBundleDomain, body)
	for _, tc := range []struct{ pub, domain, sig string }{
		{"", SkinSigBundleDomain, sig},
		{pub, "", sig},
		{pub, SkinSigBundleDomain, ""},
		{strings.Repeat("zz", 32), SkinSigBundleDomain, sig},
		{pub, SkinSigBundleDomain, "!!!not-base64!!!"},
	} {
		if VerifySkinArtifact(tc.pub, tc.domain, tc.sig, body) {
			t.Fatalf("verified with pub=%q domain=%q sig=%q", tc.pub, tc.domain, tc.sig)
		}
	}
}
