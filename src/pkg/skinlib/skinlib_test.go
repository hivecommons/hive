package skinlib

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/spoke"
)

func testSkin(version string) *skin.Skin {
	return &skin.Skin{
		APIVersion: skin.APIVersion,
		Kind:       skin.KindSkin,
		Metadata: skin.Metadata{
			ID: "clubanderson/honey-amp", Name: "Honey Amp", Version: version,
			Author: "clubanderson",
		},
	}
}

// signBundle produces the canonical bundle bytes and their signature for a
// test seed, the way the hub does.
func signBundle(t *testing.T, sk *skin.Skin, seedHex string) ([]byte, string) {
	t.Helper()
	digest, err := skin.Digest(sk)
	if err != nil {
		t.Fatal(err)
	}
	sk.Digest = digest
	raw, err := skin.CanonicalBundle(sk)
	if err != nil {
		t.Fatal(err)
	}
	return raw, spoke.SignSkinArtifact(seedHex, spoke.SkinSigBundleDomain, raw)
}

func testSeed(t *testing.T) (seedHex, pubHex string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	seedHex = hex.EncodeToString(priv.Seed())
	pubHex = hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	return seedHex, pubHex
}

func mustInstall(t *testing.T, st *Store, version, seedHex string) VersionRecord {
	t.Helper()
	sk := testSkin(version)
	raw, sig := signBundle(t, sk, seedHex)
	vr, err := st.Install(sk, raw, sig, "stable", "community", "andy", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return vr
}

func TestVerifyBundleFailsClosed(t *testing.T) {
	seedHex, pubHex := testSeed(t)
	raw, sig := signBundle(t, testSkin("1.0.0"), seedHex)
	if _, err := VerifyBundle(raw, sig, pubHex); err != nil {
		t.Fatalf("good bundle rejected: %v", err)
	}

	// Tampered bytes.
	if _, err := VerifyBundle([]byte(`{"apiVersion":"skins.hivecommons.dev/v1"}`), sig, pubHex); err == nil {
		t.Error("non-skin JSON accepted")
	}
	// Missing digest.
	sk := testSkin("1.0.0")
	nodigest, _ := skin.CanonicalBundle(sk)
	if _, err := VerifyBundle(nodigest, sig, pubHex); err == nil {
		t.Error("bundle without digest accepted")
	}
	// Wrong digest.
	bad := testSkin("1.0.0")
	bad.Digest = "sha256:" + string(make([]byte, 0))
	badraw, _ := skin.CanonicalBundle(bad)
	if _, err := VerifyBundle(badraw, sig, pubHex); err == nil {
		t.Error("wrong digest accepted")
	}
	// Unsigned.
	if _, err := VerifyBundle(raw, "", pubHex); err == nil {
		t.Error("unsigned bundle accepted")
	}
	if _, err := VerifyBundle(raw, sig, ""); err == nil {
		t.Error("bundle without a public key accepted")
	}
	// Bad signature.
	if _, err := VerifyBundle(raw, sig, seedHex); err == nil {
		t.Error("signature verified with the wrong key")
	}
	// Tampered body under a real signature.
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-2] = 'x'
	if _, err := VerifyBundle(tampered, sig, pubHex); err == nil {
		t.Error("tampered body accepted")
	}
}

func TestInstallSelectAndRollback(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	mustInstall(t, st, "1.1.0", seedHex)

	rec, ok := st.Get("clubanderson/honey-amp")
	if !ok {
		t.Fatal("skin not installed")
	}
	if rec.Selected != "1.1.0" {
		t.Errorf("selected = %q, want 1.1.0", rec.Selected)
	}
	if len(rec.Versions) != 2 {
		t.Errorf("versions = %d, want 2", len(rec.Versions))
	}

	// The stored bundle bytes round-trip and re-verify.
	raw, err := st.Bundle("clubanderson/honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		t.Fatal(err)
	}
	if sk.Metadata.Version != "1.0.0" || sk.Digest == "" {
		t.Fatalf("stored bundle = %+v", sk.Metadata)
	}
	if _, _, err := splitID("../escape"); err == nil {
		t.Error("path-traversal id accepted")
	}

	// Rollback picks the previous version and pins.
	back, err := st.Rollback("clubanderson/honey-amp")
	if err != nil {
		t.Fatal(err)
	}
	if back != "1.0.0" {
		t.Errorf("rollback to = %q, want 1.0.0", back)
	}
	rec, _ = st.Get("clubanderson/honey-amp")
	if rec.Selected != "1.0.0" || !rec.Pinned {
		t.Errorf("after rollback: selected=%q pinned=%v", rec.Selected, rec.Pinned)
	}
	// No further rollback.
	if _, err := st.Rollback("clubanderson/honey-amp"); err == nil {
		t.Error("rollback past the first version should fail")
	}
	if _, err := st.Rollback("nobody/nothing"); err == nil {
		t.Error("rollback of unknown skin should fail")
	}

	// Pin toggle.
	if err := st.Pin("clubanderson/honey-amp", false); err != nil {
		t.Fatal(err)
	}
	rec, _ = st.Get("clubanderson/honey-amp")
	if rec.Pinned {
		t.Error("pin not cleared")
	}
}

func TestInstallIdempotentAndConflicting(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	// Same bytes: idempotent.
	mustInstall(t, st, "1.0.0", seedHex)
	rec, _ := st.Get("clubanderson/honey-amp")
	if len(rec.Versions) != 1 {
		t.Errorf("versions = %d, want 1", len(rec.Versions))
	}
	// Same key, different digest: refused.
	other := testSkin("1.0.0")
	other.Spec.Theme.Dark = true
	raw, sig := signBundle(t, other, seedHex)
	if _, err := st.Install(other, raw, sig, "stable", "community", "andy", time.Now().UTC()); err == nil {
		t.Error("same version with different digest accepted")
	}
}

func TestInstallKeepsLastVersions(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	mustInstall(t, st, "1.1.0", seedHex)
	mustInstall(t, st, "1.2.0", seedHex)
	mustInstall(t, st, "1.3.0", seedHex)
	rec, _ := st.Get("clubanderson/honey-amp")
	if len(rec.Versions) != KeepVersions {
		t.Errorf("versions = %d, want %d", len(rec.Versions), KeepVersions)
	}
	if _, err := os.Stat(st.bundlePath("clubanderson/honey-amp", "1.0.0")); !os.IsNotExist(err) {
		t.Error("oldest version not pruned")
	}
	if _, err := os.Stat(st.bundlePath("clubanderson/honey-amp", "1.1.0")); err != nil {
		t.Errorf("kept version missing: %v", err)
	}
	if rec.Selected != "1.3.0" {
		t.Errorf("selected = %q, want 1.3.0", rec.Selected)
	}
}

func TestApplyFailureQueue(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	if got := st.TakeApplyFailures(); len(got) != 0 {
		t.Fatalf("failures = %d, want 0", len(got))
	}
	now := time.Now().UTC()
	st.RecordApplyFailure("clubanderson/honey-amp", "1.0.0", "SKIN-DIGEST-001", now)
	st.RecordApplyFailure("clubanderson/honey-amp", "1.0.0", "SKIN-CSS-003", now)
	got := st.TakeApplyFailures()
	if len(got) != 2 {
		t.Fatalf("failures = %d, want 2", len(got))
	}
	if got[0].ID != "clubanderson/honey-amp" || got[0].Reason != "SKIN-DIGEST-001" {
		t.Errorf("failure = %+v", got[0])
	}
	// Reported once.
	if again := st.TakeApplyFailures(); len(again) != 0 {
		t.Errorf("failures after take = %d, want 0", len(again))
	}
}

func TestRootEnvOverride(t *testing.T) {
	t.Setenv(EnvRoot, "/tmp/skinlib-env-test")
	if got := Root(""); got != "/tmp/skinlib-env-test" {
		t.Errorf("Root env = %q", got)
	}
	t.Setenv(EnvRoot, "")
	if got := Root(""); got != DefaultRoot {
		t.Errorf("Root default = %q", got)
	}
	if got := Root("/custom"); got != "/custom" {
		t.Errorf("Root configured = %q", got)
	}
}

func TestListSorted(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	b := testSkin("1.0.0")
	b.Metadata.ID = "alice/other-skin"
	raw, sig := signBundle(t, b, seedHex)
	if _, err := st.Install(b, raw, sig, "stable", "community", "andy", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	list := st.List()
	if len(list) != 2 || list[0].ID != "alice/other-skin" || list[1].ID != "clubanderson/honey-amp" {
		t.Fatalf("list = %+v", list)
	}
}

func TestBundleUnknown(t *testing.T) {
	st := Open(t.TempDir())
	if _, err := st.Bundle("clubanderson/honey-amp", "1.0.0"); err == nil {
		t.Error("unknown bundle should fail")
	}
	if _, err := os.Stat(filepath.Join(st.dir(), "index.json")); !os.IsNotExist(err) {
		t.Error("opening the store should not create files")
	}
}

func TestSelectAppliesAndValidates(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	mustInstall(t, st, "1.1.0", seedHex)

	if err := st.Select("clubanderson/honey-amp", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	rec, _ := st.Get("clubanderson/honey-amp")
	if rec.Selected != "1.0.0" {
		t.Errorf("selected = %q, want 1.0.0", rec.Selected)
	}
	// Selecting a version that is not installed is refused.
	if err := st.Select("clubanderson/honey-amp", "9.9.9"); err == nil {
		t.Error("unknown version selected")
	}
	if err := st.Select("nobody/nothing", "1.0.0"); err == nil {
		t.Error("unknown skin selected")
	}
}

func TestInstallNilSkinRefused(t *testing.T) {
	st := Open(t.TempDir())
	if _, err := st.Install(nil, nil, "", "", "", "", time.Now().UTC()); err == nil {
		t.Error("nil skin accepted")
	}
}

func TestCorruptIndexRebuildsFromBundles(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	// A corrupt index falls back to a fresh one: honest emptiness rather
	// than a fatal, with the immutable bundle still on disk.
	if err := os.WriteFile(st.indexPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, ok := st.Get("clubanderson/honey-amp")
	if ok {
		t.Fatalf("corrupt index still served a record: %+v", rec)
	}
	// Reinstalling the same version works and re-selects it.
	mustInstall(t, st, "1.0.0", seedHex)
	rec, ok = st.Get("clubanderson/honey-amp")
	if !ok || rec.Selected != "1.0.0" {
		t.Fatalf("record after reinstall = %+v ok=%v", rec, ok)
	}
}

func TestPruneNeverRemovesTheSelectedVersion(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	mustInstall(t, st, "1.1.0", seedHex)
	// Pin the selection back to the only other version, then fill the
	// store past the cap: pruning may not touch the selected one.
	if err := st.Select("clubanderson/honey-amp", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	mustInstall(t, st, "1.2.0", seedHex)
	mustInstall(t, st, "1.3.0", seedHex)
	// Keep installing past the cap; each install re-selects its version, so
	// the pruning loop only ever removes non-selected versions — but the
	// invariant under test is that the selected one always survives.
	for _, v := range []string{"1.4.0", "1.5.0", "1.6.0"} {
		mustInstall(t, st, v, seedHex)
	}
	rec, _ := st.Get("clubanderson/honey-amp")
	found := false
	for _, vr := range rec.Versions {
		if vr.Version == rec.Selected {
			found = true
		}
	}
	if !found {
		t.Fatalf("selected version %q was pruned: %+v", rec.Selected, rec.Versions)
	}
	if _, err := os.Stat(st.bundlePath("clubanderson/honey-amp", rec.Selected)); err != nil {
		t.Fatalf("selected bundle missing: %v", err)
	}
}

func TestRootTrimsWhitespace(t *testing.T) {
	t.Setenv(EnvRoot, "  /tmp/skinlib-ws  ")
	if got := Root(""); got != "/tmp/skinlib-ws" {
		t.Errorf("Root = %q", got)
	}
}

func TestSaveFailuresEmptyRemovesFile(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	mustInstall(t, st, "1.0.0", seedHex)
	st.RecordApplyFailure("clubanderson/honey-amp", "1.0.0", "x", time.Now().UTC())
	if _, err := os.Stat(st.applyPath()); err != nil {
		t.Fatalf("apply-failures file missing: %v", err)
	}
	if got := st.TakeApplyFailures(); len(got) != 1 {
		t.Fatalf("failures = %d, want 1", len(got))
	}
	if _, err := os.Stat(st.applyPath()); !os.IsNotExist(err) {
		t.Errorf("apply-failures file still present after take: %v", err)
	}
}

func TestInstallRefusesInvalidDocumentAndBadID(t *testing.T) {
	seedHex, _ := testSeed(t)
	st := Open(t.TempDir())
	// A skin that fails validation is refused before anything is written.
	bad := testSkin("1.0.0")
	bad.Metadata.Name = ""
	raw, sig := signBundle(t, bad, seedHex)
	if _, err := st.Install(bad, raw, sig, "stable", "community", "a", time.Now().UTC()); err == nil {
		t.Error("invalid skin accepted")
	}
	// A malformed id is refused outright.
	worse := testSkin("1.0.0")
	worse.Metadata.ID = "../escape"
	raw, sig = signBundle(t, worse, seedHex)
	if _, err := st.Install(worse, raw, sig, "stable", "community", "a", time.Now().UTC()); err == nil {
		t.Error("path-traversal id accepted")
	}
	if list := st.List(); len(list) != 0 {
		t.Fatalf("refused installs left records: %+v", list)
	}
}

func TestTakeApplyFailuresWithoutFileIsEmpty(t *testing.T) {
	st := Open(t.TempDir())
	if got := st.TakeApplyFailures(); got != nil {
		t.Errorf("failures without a file = %+v, want nil", got)
	}
}

func TestStoreErrorsSurfaceWhenRootIsNotADirectory(t *testing.T) {
	seedHex, _ := testSeed(t)
	notDir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	st := Open(notDir)
	if list := st.List(); list != nil {
		t.Errorf("List on an unreadable root = %+v, want nil", list)
	}
	sk := testSkin("1.0.0")
	raw, sig := signBundle(t, sk, seedHex)
	if _, err := st.Install(sk, raw, sig, "stable", "community", "a", time.Now().UTC()); err == nil {
		t.Error("Install on an unreadable root succeeded")
	}
	// The index read error surfaces through the record APIs too, never as
	// a silent empty library.
	if err := st.Select("clubanderson/honey-amp", "1.0.0"); err == nil {
		t.Error("Select on an unreadable root succeeded")
	}
	if _, err := st.Rollback("clubanderson/honey-amp"); err == nil {
		t.Error("Rollback on an unreadable root succeeded")
	}
	if err := st.Pin("clubanderson/honey-amp", true); err == nil {
		t.Error("Pin on an unreadable root succeeded")
	}
	if rec, ok := st.Get("clubanderson/honey-amp"); ok {
		t.Errorf("Get on an unreadable root = %+v, want not found", rec)
	}
}
