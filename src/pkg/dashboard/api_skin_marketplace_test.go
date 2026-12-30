package dashboard

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/skinlib"
	skinsig "github.com/hivecommons/hive/pkg/spoke"
)

// testSkinChannelStable mirrors the hub's stable channel name.
const testSkinChannelStable = "stable"

func resetSkinMarketplaceCache(t *testing.T) {
	t.Helper()
	clear := func() {
		skinMarketplaceIndexCache.mu.Lock()
		skinMarketplaceIndexCache.body, skinMarketplaceIndexCache.etag, skinMarketplaceIndexCache.fetchedAt = nil, "", time.Time{}
		skinMarketplaceIndexCache.mu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

// skinMarketplaceServer is a spoke test server with a skin library, a hub
// URL and the spoke heartbeat credential the proxy signs hub calls with.
func skinMarketplaceServer(t *testing.T, hubURL, pubHex string) *Server {
	t.Helper()
	resetSkinMarketplaceCache(t)
	s := workflowTestServer(t, false)
	s.deps.SkinLibrary = skinlib.Open(t.TempDir())
	s.deps.Config.Workflow.Marketplace.URL = hubURL
	s.deps.Config.HiveID = "spoke-1"
	t.Setenv("HIVE_HUB_SECRET", "test-hub-secret-skins")
	t.Setenv("HIVE_ID", "spoke-1")
	t.Setenv("HIVE_SSO_PUBLIC_KEY", pubHex)
	return s
}

// skinTestSeed mints a hub signing key pair and returns (seedHex, pubHex).
func skinTestSeed(t *testing.T) (string, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(priv.Seed()), hex.EncodeToString(priv.Public().(ed25519.PublicKey))
}

func skinTestDoc(version string) *skin.Skin {
	return &skin.Skin{
		APIVersion: skin.APIVersion,
		Kind:       skin.KindSkin,
		Metadata: skin.Metadata{
			ID: "clubanderson/honey-amp", Name: "Honey Amp", Version: version,
			Author: "clubanderson", Tags: []string{"retro"}, Surfaces: []string{"spoke"},
		},
	}
}

// skinSignedBundle returns the canonical bundle bytes and signature for a
// hub seed, the way the hub publishes them.
func skinSignedBundle(t *testing.T, sk *skin.Skin, seedHex string) ([]byte, string) {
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
	return raw, skinsig.SignSkinArtifact(seedHex, skinsig.SkinSigBundleDomain, raw)
}

// fakeSkinHub is a minimal skin marketplace hub: a catalogue index, signed
// bundles, and a recorder of spoke calls.
type fakeSkinHub struct {
	t          *testing.T
	seedHex    string
	bundles    map[string][]byte
	signatures map[string]string
	channels   map[string]string
	index      []byte
	hits       int
	installs   int
	published  [][]byte
	lastAuth   string
	lastHive   string
	mu         sync.Mutex
	notFound   string
}

func newFakeSkinHub(t *testing.T) (*fakeSkinHub, *httptest.Server) {
	t.Helper()
	seedHex, _ := skinTestSeed(t)
	h := &fakeSkinHub{
		t: t, seedHex: seedHex,
		bundles: map[string][]byte{}, signatures: map[string]string{}, channels: map[string]string{},
	}
	h.publish(skinTestDoc("1.0.0"), testSkinChannelStable)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.lastAuth = r.Header.Get("Authorization")
		h.lastHive = r.Header.Get(marketplaceHiveIDHeader)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/marketplace/skins":
			h.hits++
			w.Header().Set("ETag", `"skins-1"`)
			w.Header().Set("Content-Type", "application/json")
			if h.index == nil {
				_, _ = w.Write([]byte(`{"skins":[],"total":0,"page":0,"pages":0}`))
			} else {
				_, _ = w.Write(h.index)
			}
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/bundle"):
			key := skinHubBundleKey(r.URL.Path)
			if key == h.notFound {
				http.Error(w, `{"error":"skin not found"}`, http.StatusNotFound)
				return
			}
			raw, ok := h.bundles[key]
			if !ok {
				http.Error(w, `{"error":"skin not found"}`, http.StatusNotFound)
				return
			}
			w.Header().Set(skinsig.SkinSigHeader, h.signatures[key])
			w.Header().Set("X-Hive-Skin-Digest", skinDigestOf(t, raw))
			w.Header().Set("X-Hive-Skin-Channel", h.channels[key])
			w.Header().Set("X-Hive-Skin-Tier", "community")
			_, _ = w.Write(raw)
		case r.Method == http.MethodPost && r.URL.Path == "/api/marketplace/skins/installs":
			h.installs++
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/marketplace/skins":
			body, _ := io.ReadAll(r.Body)
			h.published = append(h.published, body)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"published":"clubanderson/honey-amp@1.0.0","created":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return h, srv
}

func (h *fakeSkinHub) publish(sk *skin.Skin, channel string) {
	h.t.Helper()
	raw, sig := skinSignedBundle(h.t, sk, h.seedHex)
	key := sk.Metadata.ID + "@" + sk.Metadata.Version
	h.bundles[key] = raw
	h.signatures[key] = sig
	h.channels[key] = channel
}

// skinHubBundleKey extracts owner/slug@version from a bundle path.
func skinHubBundleKey(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	// api/marketplace/skins/<owner>/<slug>/<version>/bundle
	if len(parts) < 6 {
		return ""
	}
	return parts[3] + "/" + parts[4] + "@" + parts[5]
}

func skinDigestOf(t *testing.T, raw []byte) string {
	t.Helper()
	var sk skin.Skin
	if json.Unmarshal(raw, &sk) != nil {
		// A tampered fixture has no readable digest; the header is advisory
		// for the spoke, which verifies the bundle's embedded field.
		return ""
	}
	return sk.Digest
}

func skinOwnerReq(s *Server, method, path string, body any) *httptest.ResponseRecorder {
	return wfReq(s, method, path, body, true)
}

func TestSkinMarketplaceProxyCachesAndServesStale(t *testing.T) {
	_, hub := newFakeSkinHub(t)
	s := skinMarketplaceServer(t, hub.URL, "")

	rec := doGet(s, "/api/marketplace/skins")
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy status = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Stale bool `json:"stale"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Stale {
		t.Error("first fetch should be fresh")
	}
	// Hub down: cached body still served, marked stale. ?refresh=1 skips
	// the freshness window so the proxy has to ask the (dead) hub.
	hub.Close()
	rec = doGet(s, "/api/marketplace/skins?refresh=1")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("hub-down status = %d, want 502", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Stale {
		t.Error("hub-down response should be stale")
	}
}

func TestSkinMarketplaceInstallVerified(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	// The spoke verifies with the public key matching the hub's seed.
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)

	rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("install status = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Installed string `json:"installed"`
		Verified  bool   `json:"verified"`
		Channel   string `json:"channel"`
		Tier      string `json:"tier"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Verified || out.Installed != "clubanderson/honey-amp@1.0.0" {
		t.Fatalf("install = %+v", out)
	}
	if out.Channel != testSkinChannelStable || out.Tier != "community" {
		t.Errorf("channel/tier = %q/%q", out.Channel, out.Tier)
	}
	rec = doGet(s, "/api/marketplace/skins/installed")
	if rec.Code != http.StatusOK {
		t.Fatalf("installed status = %d", rec.Code)
	}
	var list struct {
		Skins []skinlib.SkinRecord `json:"skins"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Skins) != 1 || list.Skins[0].Selected != "1.0.0" {
		t.Fatalf("installed = %+v", list.Skins)
	}
	// The install was reported to the hub with the spoke credential.
	testutil.Eventually(t, 2*time.Second, func() bool {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		return fh.installs > 0
	}, "install was never reported to the hub")
	fh.mu.Lock()
	auth := fh.lastAuth
	fh.mu.Unlock()
	if auth == "" {
		t.Error("install report carried no bearer")
	}
}

// skinTestSeedPairFor derives the public key for a hub seed.
func skinTestSeedPairFor(t *testing.T, seedHex string) (string, string) {
	t.Helper()
	seed, err := hex.DecodeString(seedHex)
	if err != nil {
		t.Fatal(err)
	}
	return seedHex, hex.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey))
}

func TestSkinMarketplaceInstallRefusesTamperedAndUnsigned(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)

	// Tampered bundle bytes under the real signature.
	fh.mu.Lock()
	key := "clubanderson/honey-amp@1.0.0"
	raw := fh.bundles[key]
	tampered := append([]byte(nil), raw...)
	tampered[len(tampered)-2] = 'x'
	fh.bundles[key] = tampered
	fh.mu.Unlock()
	rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("tampered install status = %d, want 422", rec.Code)
	}

	// Unsigned bundle.
	fh.mu.Lock()
	fh.bundles[key] = raw
	fh.signatures[key] = ""
	fh.mu.Unlock()
	rec = skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unsigned install status = %d, want 422", rec.Code)
	}
	// Nothing was installed.
	rec = doGet(s, "/api/marketplace/skins/installed")
	var list struct {
		Skins []skinlib.SkinRecord `json:"skins"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list.Skins) != 0 {
		t.Fatalf("refused installs left records: %+v", list.Skins)
	}
	// Non-owner cannot install.
	fh.mu.Lock()
	fh.signatures[key] = skinsig.SignSkinArtifact(fh.seedHex, skinsig.SkinSigBundleDomain, raw)
	fh.mu.Unlock()
	rec = wfReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner install status = %d, want 403", rec.Code)
	}
}

func TestSkinMarketplaceInstallUnknownRelayed(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	fh.mu.Lock()
	fh.notFound = "clubanderson/honey-amp@1.0.0"
	fh.mu.Unlock()
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)
	rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown install status = %d, want 404", rec.Code)
	}
}

func TestSkinMarketplacePublish(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	s := skinMarketplaceServer(t, hub.URL, "")

	raw, _ := json.Marshal(skinTestDoc("2.0.0"))
	rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/publish", string(raw))
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish status = %d %s", rec.Code, rec.Body)
	}
	fh.mu.Lock()
	defer fh.mu.Unlock()
	if len(fh.published) != 1 {
		t.Fatalf("hub saw %d publishes, want 1", len(fh.published))
	}
	var sent skin.Skin
	if err := json.Unmarshal(fh.published[0], &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Digest == "" {
		t.Error("published skin carries no digest")
	}
	if fh.lastAuth == "" || fh.lastHive != "spoke-1" {
		t.Errorf("publish auth = %q hive = %q", fh.lastAuth, fh.lastHive)
	}
	// An invalid skin is refused before the hub is called.
	bad, _ := json.Marshal(&skin.Skin{APIVersion: "wrong", Kind: "Skin"})
	rec = skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/publish", string(bad))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid publish status = %d, want 422", rec.Code)
	}
}

func TestSkinMarketplaceRollbackAndPin(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	fh.publish(skinTestDoc("1.1.0"), testSkinChannelStable)
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)

	for _, v := range []string{"1.0.0", "1.1.0"} {
		if rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/"+v+"/install", nil); rec.Code != http.StatusCreated {
			t.Fatalf("install %s: %d %s", v, rec.Code, rec.Body)
		}
	}
	rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/rollback", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback status = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		RolledBackTo string `json:"rolledBackTo"`
		Pinned       bool   `json:"pinned"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.RolledBackTo != "1.0.0" || !out.Pinned {
		t.Fatalf("rollback = %+v", out)
	}
	// Unpin.
	rec = skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/pin", map[string]any{"pinned": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("pin status = %d %s", rec.Code, rec.Body)
	}
	// Unknown skin.
	rec = skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/nobody/nothing/rollback", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown rollback status = %d, want 404", rec.Code)
	}
}

func TestApplySkinUpdatesPatchOnlyAndPinned(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)

	if rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil); rec.Code != http.StatusCreated {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}

	// A patch update applies.
	fh.publish(skinTestDoc("1.0.1"), testSkinChannelStable)
	s.deps.Config.Dashboard.Skins.AutoUpdate = config.SkinAutoUpdatePatch
	s.ApplySkinUpdates(context.Background(), []spoke.HeartbeatSkinUpdate{
		{ID: "clubanderson/honey-amp", Version: "1.0.1", Channel: testSkinChannelStable, Digest: ""},
	})
	rec, ok := s.deps.SkinLibrary.Get("clubanderson/honey-amp")
	if !ok {
		t.Fatal("skin missing after update")
	}
	if rec.Selected != "1.0.1" {
		t.Fatalf("selected after patch update = %q, want 1.0.1", rec.Selected)
	}

	// A minor update waits for the owner.
	fh.publish(skinTestDoc("1.1.0"), testSkinChannelStable)
	s.ApplySkinUpdates(context.Background(), []spoke.HeartbeatSkinUpdate{
		{ID: "clubanderson/honey-amp", Version: "1.1.0", Channel: testSkinChannelStable},
	})
	rec, _ = s.deps.SkinLibrary.Get("clubanderson/honey-amp")
	if rec.Selected != "1.0.1" {
		t.Fatalf("minor update auto-applied: selected = %q", rec.Selected)
	}

	// A pinned skin never moves.
	if err := s.deps.SkinLibrary.Pin("clubanderson/honey-amp", true); err != nil {
		t.Fatal(err)
	}
	fh.publish(skinTestDoc("1.0.2"), testSkinChannelStable)
	s.ApplySkinUpdates(context.Background(), []spoke.HeartbeatSkinUpdate{
		{ID: "clubanderson/honey-amp", Version: "1.0.2", Channel: testSkinChannelStable},
	})
	rec, _ = s.deps.SkinLibrary.Get("clubanderson/honey-amp")
	if rec.Selected != "1.0.1" {
		t.Fatalf("pinned skin moved: selected = %q", rec.Selected)
	}

	// An update for a skin we do not have is ignored.
	s.ApplySkinUpdates(context.Background(), []spoke.HeartbeatSkinUpdate{
		{ID: "nobody/unknown", Version: "9.9.9", Channel: testSkinChannelStable},
	})
}

func TestApplySkinUpdatesRecordsFailures(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)

	if rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil); rec.Code != http.StatusCreated {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	// Serve a tampered bundle for the update: the apply fails and is queued.
	fh.mu.Lock()
	key := "clubanderson/honey-amp@1.0.1"
	fh.publish(skinTestDoc("1.0.1"), testSkinChannelStable)
	tampered := append([]byte(nil), fh.bundles[key]...)
	tampered[len(tampered)-2] = 'x'
	fh.bundles[key] = tampered
	fh.mu.Unlock()

	s.deps.Config.Dashboard.Skins.AutoUpdate = config.SkinAutoUpdatePatch
	s.ApplySkinUpdates(context.Background(), []spoke.HeartbeatSkinUpdate{
		{ID: "clubanderson/honey-amp", Version: "1.0.1", Channel: testSkinChannelStable},
	})
	failures := s.deps.SkinLibrary.TakeApplyFailures()
	if len(failures) != 1 {
		t.Fatalf("failures = %+v, want one", failures)
	}
	if failures[0].ID != "clubanderson/honey-amp" || failures[0].Version != "1.0.1" {
		t.Fatalf("failure = %+v", failures[0])
	}
	if failures[0].Reason == "" {
		t.Error("failure carries no reason")
	}
}

func TestHeartbeatSkinReport(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	fh.publish(skinTestDoc("1.1.0"), testSkinChannelStable)
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)

	skins, applies := s.HeartbeatSkinReport()
	if len(skins) != 0 || len(applies) != 0 {
		t.Fatalf("empty report = %+v/%+v", skins, applies)
	}
	for _, v := range []string{"1.0.0", "1.1.0"} {
		if rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/"+v+"/install", nil); rec.Code != http.StatusCreated {
			t.Fatalf("install %s: %d %s", v, rec.Code, rec.Body)
		}
	}
	s.deps.SkinLibrary.RecordApplyFailure("clubanderson/honey-amp", "1.1.0", "SKIN-DIGEST-001", time.Now().UTC())
	skins, applies = s.HeartbeatSkinReport()
	if len(skins) != 1 || skins[0].ID != "clubanderson/honey-amp" || skins[0].Version != "1.1.0" || skins[0].Channel != testSkinChannelStable {
		t.Fatalf("skins report = %+v", skins)
	}
	if len(applies) != 1 || applies[0].OK {
		t.Fatalf("applies report = %+v", applies)
	}
	// Failures ride one beat only.
	_, applies = s.HeartbeatSkinReport()
	if len(applies) != 0 {
		t.Fatalf("applies after take = %+v", applies)
	}
}

// TestSkinReportUsageOptOutBlocksInstallReports: report_usage off gates the
// direct install reports to the hub, not just the heartbeat report — an
// opted-out hive's per-install skin ids and versions must not be recorded on
// the hub while installs and auto-updates keep working.
func TestSkinReportUsageOptOutBlocksInstallReports(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)

	// Default (report_usage on): an install is reported to the hub.
	if rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil); rec.Code != http.StatusCreated {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	testutil.Eventually(t, 2*time.Second, func() bool {
		fh.mu.Lock()
		defer fh.mu.Unlock()
		return fh.installs == 1
	}, "default install was never reported to the hub")

	// Opt out: further installs and auto-update applies stop reporting.
	optOut := false
	s.deps.Config.Dashboard.Skins.ReportUsage = &optOut
	fh.publish(skinTestDoc("1.1.0"), testSkinChannelStable)
	if rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.1.0/install", nil); rec.Code != http.StatusCreated {
		t.Fatalf("opted-out install: %d %s", rec.Code, rec.Body)
	}
	s.deps.Config.Dashboard.Skins.AutoUpdate = config.SkinAutoUpdatePatch
	fh.publish(skinTestDoc("1.1.1"), testSkinChannelStable)
	s.ApplySkinUpdates(context.Background(), []spoke.HeartbeatSkinUpdate{
		{ID: "clubanderson/honey-amp", Version: "1.1.1", Channel: testSkinChannelStable},
	})
	if rec, ok := s.deps.SkinLibrary.Get("clubanderson/honey-amp"); !ok || rec.Selected != "1.1.1" {
		t.Fatalf("auto-update behind opt-out: %+v", rec)
	}
	// The heartbeat report stays empty for the opted-out hive.
	if skins, applies := s.HeartbeatSkinReport(); len(skins) != 0 || len(applies) != 0 {
		t.Fatalf("opted-out heartbeat report = %+v/%+v", skins, applies)
	}
	// The direct report is gated synchronously, so calling it here proves no
	// post is made for an opted-out hive (no sleep needed).
	s.reportSkinInstalls(hub.URL, []spoke.HeartbeatSkinReport{{ID: "clubanderson/honey-amp", Version: "1.1.1"}}, nil)
	fh.mu.Lock()
	installs := fh.installs
	fh.mu.Unlock()
	if installs != 1 {
		t.Fatalf("install reports after opt-out = %d, want 1", installs)
	}
}

func TestSkinMarketplaceNoHubConfigured(t *testing.T) {
	s := skinMarketplaceServer(t, "", "")
	rec := doGet(s, "/api/marketplace/skins")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no-hub status = %d, want 503", rec.Code)
	}
	// No skin library: honest 503s.
	s2 := workflowTestServer(t, false)
	s2.deps.Config.Workflow.Marketplace.URL = "http://hub.invalid"
	rec = skinOwnerReq(s2, http.MethodPost, "/api/marketplace/skins/a/b/1.0.0/install", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no-library status = %d, want 503", rec.Code)
	}
}

func TestSkinAutoUpdateAllows(t *testing.T) {
	s := workflowTestServer(t, false)
	cases := []struct {
		current, next, policy string
		want                  bool
	}{
		{"1.0.0", "1.0.1", config.SkinAutoUpdatePatch, true},
		{"1.0.0", "1.0.1", config.SkinAutoUpdateNone, false},
		{"1.0.0", "1.0.1", "bogus", false},
		{"1.0.0", "1.0.1", "", false},
		{"1.0.0", "1.1.0", config.SkinAutoUpdatePatch, false},
		{"1.0.0", "1.1.0", config.SkinAutoUpdateMinor, true},
		{"1.0.0", "2.0.0", config.SkinAutoUpdateMinor, false},
		{"1.0.1", "1.0.0", config.SkinAutoUpdatePatch, false},
		{"1.0.0", "1.0.0", config.SkinAutoUpdatePatch, false},
		{"junk", "1.0.1", config.SkinAutoUpdatePatch, false},
	}
	for _, tc := range cases {
		s.deps.Config.Dashboard.Skins.AutoUpdate = tc.policy
		if got := s.skinAutoUpdateAllows(tc.current, tc.next); got != tc.want {
			t.Errorf("skinAutoUpdateAllows(%q, %q) with policy %q = %v, want %v", tc.current, tc.next, tc.policy, got, tc.want)
		}
	}
}

func TestSkinMarketplaceInstallMinTier(t *testing.T) {
	fh, hub := newFakeSkinHub(t)
	_, pubHex := skinTestSeedPairFor(t, fh.seedHex)
	s := skinMarketplaceServer(t, hub.URL, pubHex)
	s.deps.Config.Dashboard.Skins.MinTier = config.SkinTierFeatured

	rec := skinOwnerReq(s, http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/install", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("below-min-tier install status = %d, want 403: %s", rec.Code, rec.Body)
	}
	// Nothing was installed.
	var installed struct {
		Skins []skinlib.SkinRecord `json:"skins"`
	}
	if err := json.Unmarshal(doGet(s, "/api/marketplace/skins/installed").Body.Bytes(), &installed); err != nil {
		t.Fatal(err)
	}
	if len(installed.Skins) != 0 {
		t.Fatalf("below-min-tier install left records: %+v", installed.Skins)
	}
}
