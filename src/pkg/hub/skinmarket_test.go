package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/spoke"
)

// skinTestHub returns a handler hub with an isolated skin marketplace dir and
// a registered spoke, mirroring marketplaceTestHub.
func skinTestHub(t *testing.T) *HubServer {
	t.Helper()
	cleanup := helperSetupTempDirs(t)
	t.Cleanup(cleanup)
	old := hubMarketplaceDir
	hubMarketplaceDir = filepath.Join(t.TempDir(), "marketplace")
	t.Cleanup(func() { hubMarketplaceDir = old })
	s := newHandlerHub()
	s.registry.Hives = append(s.registry.Hives, RegistryEntry{ID: mktTestHive, Name: "Hive", Online: true})
	mkUser(t, hubAdminUsername)
	mkUser(t, "someuser")
	mkUser(t, "clubanderson")
	return s
}

func mktSkin(t *testing.T, version string) *skin.Skin {
	t.Helper()
	return &skin.Skin{
		APIVersion: skin.APIVersion,
		Kind:       skin.KindSkin,
		Metadata: skin.Metadata{
			ID: "clubanderson/honey-amp", Name: "Honey Amp", Version: version,
			Author: "clubanderson", License: "CC-BY-4.0", Tags: []string{"retro"},
			Surfaces: []string{"spoke"},
		},
	}
}

func mktSkinJSON(t *testing.T, version string) string {
	t.Helper()
	raw, err := json.Marshal(mktSkin(t, version))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// skinReq builds a request against the skin marketplace routes.
func skinReq(method, target, body string) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

func skinUserReq(method, target, body, user string) *http.Request {
	r := skinReq(method, target, body)
	r.AddCookie(testAuthCookie(user))
	r.Header.Set("Origin", "http://localhost")
	return r
}

func skinCSRFHeader(s *HubServer, r *http.Request, user string) *http.Request {
	r.Header.Set("X-Hive-CSRF", s.skinCSRFToken(user))
	return r
}

func skinDo(s *HubServer, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.mux = http.NewServeMux()
	s.registerSkinMarketplaceRoutes()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func skinStoreSigned(t *testing.T) *skinStore {
	t.Helper()
	seed := deriveDomainKey(testHubSecret, infoSSOEd25519Seed)
	return newSkinStore(filepath.Join(t.TempDir(), "skins"), seed)
}

// --- store: publish, immutability, signing ---

func TestSkinStorePublishSignsAndIndexes(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	entry, created, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, "")
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("first publish should create")
	}
	if entry.Tier != skinTierCommunity {
		t.Errorf("tier = %q, want community", entry.Tier)
	}
	if entry.Digest == "" || !strings.HasPrefix(entry.Digest, "sha256:") {
		t.Errorf("digest = %q, want sha256:...", entry.Digest)
	}
	if entry.Signature == "" {
		t.Fatal("bundle not signed")
	}
	if !entry.InChannel(skinChannelEdge) || entry.InChannel(skinChannelStable) {
		t.Errorf("channels = %v, want edge only", entry.Channels)
	}

	// The stored bundle carries the digest and verifies against the entry's
	// signature with the public key derived from the same seed.
	raw, got, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != entry.Digest {
		t.Errorf("Get digest = %q, want %q", got.Digest, entry.Digest)
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		t.Fatal(err)
	}
	if sk.Digest != entry.Digest {
		t.Errorf("stored bundle digest = %q, want %q", sk.Digest, entry.Digest)
	}
	pub := ssoPublicKeyFromSeed(deriveDomainKey(testHubSecret, infoSSOEd25519Seed))
	if !spoke.VerifySkinArtifact(pub, spoke.SkinSigBundleDomain, entry.Signature, raw) {
		t.Error("stored bundle signature does not verify")
	}
	// The document itself must validate with the digest set.
	if err := skin.Validate(&sk); err != nil {
		t.Fatalf("stored skin does not validate: %v", err)
	}
}

func TestSkinStorePublishImmutable(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Now().UTC()
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "a", now, ""); err != nil {
		t.Fatal(err)
	}
	// Same bytes: idempotent.
	_, created, err := st.Publish(mktSkin(t, "1.0.0"), "a", now, "")
	if err != nil || created {
		t.Fatalf("republish = (%v, %v), want (nil, false)", err, created)
	}
	// Different bytes, same key: conflict.
	other := mktSkin(t, "1.0.0")
	other.Metadata.Name = "Honey Amp Redux"
	if _, _, err := st.Publish(other, "a", now, ""); err == nil {
		t.Fatal("republish with different bytes should conflict")
	}
}

func TestSkinStorePublishRefusesReservedAndInvalid(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Now().UTC()
	for _, id := range []string{"hive/honey", "me/honey", "local/honey", "hivecommons"} {
		sk := mktSkin(t, "1.0.0")
		sk.Metadata.ID = id
		if _, _, err := st.Publish(sk, "a", now, ""); err == nil {
			t.Errorf("publish %q should be refused", id)
		}
	}
	sk := mktSkin(t, "1.0.0")
	sk.Metadata.Version = "not semver"
	if _, _, err := st.Publish(sk, "a", now, ""); err == nil {
		t.Error("invalid version should be refused")
	}
	sk = mktSkin(t, "1.0.0")
	sk.Metadata.Name = ""
	if _, _, err := st.Publish(sk, "a", now, ""); err == nil {
		t.Error("invalid skin should be refused")
	}
}

// --- store: social ---

func TestSkinStoreVotesAndSelfVote(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Now().UTC()
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.Vote("clubanderson", "honey-amp", "alice", true, now); err != nil {
		t.Fatal(err)
	}
	if err := st.Vote("clubanderson", "honey-amp", "clubanderson", true, now); err == nil {
		t.Error("self-vote should be refused")
	}
	// Double vote is a no-op, not a second count.
	if err := st.Vote("clubanderson", "honey-amp", "alice", true, now); err != nil {
		t.Fatal(err)
	}
	_, entry, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Votes != 1 {
		t.Errorf("votes = %d, want 1", entry.Votes)
	}
	if err := st.Vote("clubanderson", "honey-amp", "alice", false, now); err != nil {
		t.Fatal(err)
	}
	_, entry, err = st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Votes != 0 {
		t.Errorf("votes after removal = %d, want 0", entry.Votes)
	}
}

func TestSkinStoreRateAndReviews(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Now().UTC()
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.Rate("clubanderson", "honey-amp", "alice", 5, "great", now); err != nil {
		t.Fatal(err)
	}
	if err := st.Rate("clubanderson", "honey-amp", "bob", 1, "", now); err != nil {
		t.Fatal(err)
	}
	if err := st.Rate("clubanderson", "honey-amp", "carol", 9, "", now); err == nil {
		t.Error("stars above the scale should be refused")
	}
	if err := st.Rate("clubanderson", "honey-amp", "dave", 3, strings.Repeat("x", 281), now); err == nil {
		t.Error("overlong review should be refused")
	}
	reviews, err := st.Reviews("clubanderson", "honey-amp")
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 2 {
		t.Fatalf("reviews = %d, want 2", len(reviews))
	}
	_, entry, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Ratings != 2 || entry.RatingsSum != 6 {
		t.Errorf("ratings = %d/%d, want 2/6", entry.Ratings, entry.RatingsSum)
	}
}

func TestSkinStoreReportThresholdHides(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Now().UTC()
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"alice", "bob"} {
		if _, _, err := st.Report("clubanderson", "honey-amp", user, "1.0.0", "copies a trademark", now); err != nil {
			t.Fatal(err)
		}
	}
	_, entry, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Hidden {
		t.Error("two reports should not hide yet")
	}
	if _, hidden, err := st.Report("clubanderson", "honey-amp", "carol", "1.0.0", "copies a trademark", now); err != nil || !hidden {
		t.Fatalf("third report = (%v, %v), want hidden", err, hidden)
	}
	_, entry, err = st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if !entry.Hidden || entry.Reports != 3 {
		t.Errorf("entry after threshold: hidden=%v reports=%d, want true/3", entry.Hidden, entry.Reports)
	}
}

// --- store: downloads, installs, applies ---

func TestSkinStoreDownloadDedupe(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Now().UTC()
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	first, err := st.RecordDownload("clubanderson", "honey-amp", "1.0.0", "ip-a", now)
	if err != nil || !first {
		t.Fatalf("first download = (%v, %v)", err, first)
	}
	first, err = st.RecordDownload("clubanderson", "honey-amp", "1.0.0", "ip-a", now)
	if err != nil || first {
		t.Fatalf("same IP same day = (%v, %v), want no count", err, first)
	}
	first, err = st.RecordDownload("clubanderson", "honey-amp", "1.0.0", "ip-b", now)
	if err != nil || !first {
		t.Fatalf("other IP same day = (%v, %v), want count", err, first)
	}
	next := now.Add(26 * time.Hour)
	first, err = st.RecordDownload("clubanderson", "honey-amp", "1.0.0", "ip-a", next)
	if err != nil || !first {
		t.Fatalf("same IP next day = (%v, %v), want count", err, first)
	}
	_, entry, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Downloads != 3 {
		t.Errorf("downloads = %d, want 3", entry.Downloads)
	}
}

func TestSkinStoreInstallsAndApplies(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Now().UTC()
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	install := []skinInstallReport{{ID: "clubanderson/honey-amp", Version: "1.0.0"}}
	if err := st.RecordInstalls("hive-a", install, install, nil, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordInstalls("hive-b", install, install, nil, now); err != nil {
		t.Fatal(err)
	}
	_, entry, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Installs != 2 {
		t.Errorf("installs = %d, want 2 distinct hives", entry.Installs)
	}
	// Apply failures land per version and block promotion later.
	failure := []skinApplyReport{{ID: "clubanderson/honey-amp", Version: "1.0.0", OK: false, Reason: "SKIN-DIGEST-001"}}
	if err := st.RecordInstalls("hive-a", nil, nil, failure, now); err != nil {
		t.Fatal(err)
	}
	// Unknown skins are ignored, not an error.
	if err := st.RecordInstalls("hive-a", []skinInstallReport{{ID: "nobody/unknown", Version: "1.0.0"}}, nil, nil, now); err != nil {
		t.Fatalf("unknown skin should be ignored, got %v", err)
	}
}

// --- store: channels, soak promotion ---

func TestSkinStoreSoakPromotion(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	// Author promotes edge → candidate.
	if err := st.Promote("clubanderson", "honey-amp", "1.0.0", "clubanderson", now); err != nil {
		t.Fatal(err)
	}
	// Too early: no promotion.
	promoted, err := st.SoakPromotions(now.Add(skinSoakHours * time.Hour / 2))
	if err != nil {
		t.Fatal(err)
	}
	if len(promoted) != 0 {
		t.Fatalf("promoted early = %v, want none", promoted)
	}
	// After the soak: promoted to stable.
	promoted, err = st.SoakPromotions(now.Add(skinSoakHours * time.Hour).Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(promoted) != 1 || promoted[0].Key != "clubanderson/honey-amp@1.0.0" {
		t.Fatalf("promoted = %v, want honey-amp@1.0.0", promoted)
	}
	_, entry, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if !entry.InChannel(skinChannelStable) {
		t.Errorf("channels after soak = %v, want stable present", entry.Channels)
	}
}

func TestSkinStoreSoakBlockedByReportAndApplyFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  func(st *skinStore, now time.Time)
	}{
		{"report", func(st *skinStore, now time.Time) {
			_, _, err := st.Report("clubanderson", "honey-amp", "alice", "1.0.0", "bad", now.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"apply failure", func(st *skinStore, now time.Time) {
			err := st.RecordInstalls("hive-a", nil, nil, []skinApplyReport{{ID: "clubanderson/honey-amp", Version: "1.0.0", OK: false}}, now.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := skinStoreSigned(t)
			now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
			if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
				t.Fatal(err)
			}
			if err := st.Promote("clubanderson", "honey-amp", "1.0.0", "clubanderson", now); err != nil {
				t.Fatal(err)
			}
			tc.act(st, now)
			promoted, err := st.SoakPromotions(now.Add(skinSoakHours * time.Hour).Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if len(promoted) != 0 {
				t.Fatalf("promotion should be blocked by %s", tc.name)
			}
		})
	}
}

func TestSkinStoreModeration(t *testing.T) {
	st := skinStoreSigned(t)
	now := time.Now().UTC()
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.Moderate("clubanderson", "honey-amp", "1.0.0", "feature", "admin", now); err != nil {
		t.Fatal(err)
	}
	_, entry, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Tier != skinTierFeatured {
		t.Errorf("tier after feature = %q, want featured", entry.Tier)
	}
	if err := st.Moderate("clubanderson", "honey-amp", "1.0.0", "unlist", "admin", now); err != nil {
		t.Fatal(err)
	}
	if err := st.TakeDown("clubanderson", "honey-amp", "admin", now); err != nil {
		t.Fatal(err)
	}
	_, entry, err = st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if !entry.Hidden {
		t.Error("takedown should hide every version")
	}
	if err := st.Moderate("clubanderson", "honey-amp", "1.0.0", "nonsense", "admin", now); err == nil {
		t.Error("unknown moderation action should be refused")
	}
}

// --- ranking ---

func TestSkinRankTrendingAndTop(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	hot := skinListEntry{skinIndexEntry: skinIndexEntry{ID: "a/hot", Version: "1.0.0",
		Days: map[string]skinDayCounters{"2026-12-10": {Votes: 10, Installs: 4, Downloads: 10}}}}
	cold := skinListEntry{skinIndexEntry: skinIndexEntry{ID: "a/cold", Version: "1.0.0",
		Days: map[string]skinDayCounters{"2026-12-01": {Votes: 10, Installs: 4, Downloads: 10}}}}
	rows := []skinListEntry{cold, hot}
	skinRank(rows, "trending", now)
	if rows[0].ID != "a/hot" {
		t.Errorf("trending first = %s, want a/hot", rows[0].ID)
	}
	if rows[0].Trending <= rows[1].Trending {
		t.Errorf("trending scores %v/%v, hot should outrank cold", rows[0].Trending, rows[1].Trending)
	}

	top := skinListEntry{skinIndexEntry: skinIndexEntry{ID: "a/top", Version: "1.0.0", RatingsSum: 50, Ratings: 10}}
	low := skinListEntry{skinIndexEntry: skinIndexEntry{ID: "a/low", Version: "1.0.0", RatingsSum: 2, Ratings: 1}}
	rows = []skinListEntry{low, top}
	skinRank(rows, "top", now)
	if rows[0].ID != "a/top" {
		t.Errorf("top first = %s, want a/top", rows[0].ID)
	}
	// A skin with one 5-star rating must not outrank ten 5-star ratings:
	// the Bayesian mean pulls the small sample toward the prior.
	if rows[0].Rating <= rows[1].Rating {
		t.Errorf("bayesian ratings %v/%v, want the larger sample higher", rows[0].Rating, rows[1].Rating)
	}
}

// --- routes ---

func TestSkinMarketplaceStorefrontWrites(t *testing.T) {
	s := skinTestHub(t)
	const origin = "https://skins.example.test"
	t.Setenv(skinStorefrontOriginEnv, origin)
	t.Setenv(skinBlockedWordsEnv, "")
	const catalogue = "/api/marketplace/skins"
	const skinPath = catalogue + "/clubanderson/honey-amp"
	for _, route := range []struct {
		name, method, path, body, user string
		wantStatus                     int
	}{
		{"publish", http.MethodPost, catalogue, mktSkinJSON(t, "1.0.0"), "clubanderson", http.StatusCreated},
		{"rate", http.MethodPut, skinPath + "/rating", `{"stars":5}`, "someuser", http.StatusOK},
		{"vote", http.MethodPut, skinPath + "/vote", "", "someuser", http.StatusOK},
		{"remove vote", http.MethodDelete, skinPath + "/vote", "", "someuser", http.StatusOK},
		{"report", http.MethodPost, skinPath + "/report", `{"version":"1.0.0","reason":"spam"}`, "someuser", http.StatusOK},
	} {
		t.Run(route.name, func(t *testing.T) {
			token := s.skinCSRFToken(route.user)
			for _, tt := range []struct {
				name, origin, token, authorization string
				wantStatus                         int
			}{
				{"missing token", origin, "", "", http.StatusForbidden},
				{"wrong token", origin, "wrong", "", http.StatusForbidden},
				{"authorization header without token", origin, "", "Basic invalid", http.StatusForbidden},
				{"lookalike origin", origin + ".evil.test", token, "", http.StatusForbidden},
				{"default origin when overridden", skinStorefrontOriginDefault, token, "", http.StatusForbidden},
				{"configured origin with token", origin, token, "", route.wantStatus},
			} {
				t.Run(tt.name, func(t *testing.T) {
					req := skinUserReq(route.method, route.path, route.body, route.user)
					req.Header.Set("Origin", tt.origin)
					req.Header.Set("X-Hive-CSRF", tt.token)
					if tt.authorization != "" {
						req.Header.Set("Authorization", tt.authorization)
					}
					rec := skinDo(s, req)
					if rec.Code != tt.wantStatus {
						t.Fatalf("status = %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body)
					}
					if rec.Header().Get("Access-Control-Allow-Origin") != origin ||
						rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
						t.Errorf("unexpected response CORS headers: %v", rec.Header())
					}
				})
			}
		})
	}

	// Promote shares publish auth but the storefront exception ends at publish.
	req := skinUserReq(http.MethodPost, skinPath+"/1.0.0/promote", "", "clubanderson")
	req.Header.Set("Origin", origin)
	rec := skinDo(s, skinCSRFHeader(s, req, "clubanderson"))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "CSRF check failed") {
		t.Fatalf("unexpected promote response: %d %s", rec.Code, rec.Body)
	}
}

func TestSkinMarketplaceStorefrontPreflight(t *testing.T) {
	s := skinTestHub(t)
	t.Setenv(skinStorefrontOriginEnv, "")
	const origin = skinStorefrontOriginDefault
	const catalogue = "/api/marketplace/skins"
	const skinPath = catalogue + "/clubanderson/honey-amp"
	for _, tt := range []struct {
		name, path, origin, method, allowMethods string
		wantStatus                               int
	}{
		{"publish", catalogue, origin, http.MethodPost, "POST", http.StatusNoContent},
		{"rate", skinPath + "/rating", origin, http.MethodPut, "PUT", http.StatusNoContent},
		{"vote", skinPath + "/vote", origin, http.MethodPut, "PUT, DELETE", http.StatusNoContent},
		{"remove vote", skinPath + "/vote", origin, http.MethodDelete, "PUT, DELETE", http.StatusNoContent},
		{"report", skinPath + "/report", origin, http.MethodPost, "POST", http.StatusNoContent},
		{"wrong origin", skinPath + "/vote", origin + ".evil.test", http.MethodPut, "", http.StatusForbidden},
		{"wrong scheme", skinPath + "/vote", "http://docs.hivecommons.dev", http.MethodPut, "", http.StatusForbidden},
		{"wrong method", skinPath + "/vote", origin, http.MethodPost, "", http.StatusForbidden},
		{"promote", skinPath + "/1.0.0/promote", origin, http.MethodPost, "", http.StatusMethodNotAllowed},
		{"installs", catalogue + "/installs", origin, http.MethodPost, "", http.StatusMethodNotAllowed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := skinReq(http.MethodOptions, tt.path, "")
			req.Header.Set("Origin", tt.origin)
			req.Header.Set("Access-Control-Request-Method", tt.method)
			req.Header.Set("Access-Control-Request-Headers", "content-type,x-hive-csrf")
			rec := skinDo(s, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body)
			}
			var wantOrigin, wantCredentials, wantHeaders string
			if tt.wantStatus == http.StatusNoContent {
				wantOrigin, wantCredentials, wantHeaders = origin, "true", "Content-Type, X-Hive-CSRF"
			}
			headers := rec.Header()
			if headers.Get("Access-Control-Allow-Origin") != wantOrigin ||
				headers.Get("Access-Control-Allow-Credentials") != wantCredentials ||
				headers.Get("Access-Control-Allow-Methods") != tt.allowMethods ||
				headers.Get("Access-Control-Allow-Headers") != wantHeaders {
				t.Errorf("unexpected preflight headers: %v", headers)
			}
		})
	}
}

func TestSkinMarketplacePublishViaSpokeAndSession(t *testing.T) {
	s := skinTestHub(t)

	// Spoke bearer publishes.
	req := skinReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "1.0.0"))
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	rec := skinDo(s, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("spoke publish status = %d %s", rec.Code, rec.Body)
	}

	// Session publish under someone else's prefix is refused.
	req = skinUserReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "1.0.0"), "someuser")
	rec = skinDo(s, skinCSRFHeader(s, req, "someuser"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong-prefix publish status = %d, want 403", rec.Code)
	}

	// Session publish under the caller's own prefix works.
	own := mktSkin(t, "1.1.0")
	own.Metadata.ID = "someuser/my-skin"
	raw, _ := json.Marshal(own)
	req = skinUserReq(http.MethodPost, "/api/marketplace/skins", string(raw), "someuser")
	rec = skinDo(s, skinCSRFHeader(s, req, "someuser"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("own-prefix publish status = %d %s", rec.Code, rec.Body)
	}

	// Session mutation without the CSRF token is refused.
	req = skinUserReq(http.MethodPost, "/api/marketplace/skins", string(raw), "someuser")
	rec = skinDo(s, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no-CSRF publish status = %d, want 403", rec.Code)
	}

	// Anonymous publish is refused: the Origin check fails first, exactly
	// like the workflow marketplace's session lane.
	rec = skinDo(s, skinReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "2.0.0")))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous publish status = %d, want 403", rec.Code)
	}
}

func TestSkinMarketplaceListSortFilterETag(t *testing.T) {
	s := skinTestHub(t)
	req := skinReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "1.0.0"))
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	if rec := skinDo(s, req); rec.Code != http.StatusCreated {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}

	rec := skinDo(s, skinReq(http.MethodGet, "/api/marketplace/skins?sort=new&tag=retro", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
	var list struct {
		Skins []skinListEntry `json:"skins"`
		Total int             `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 1 || len(list.Skins) != 1 || list.Skins[0].ID != "clubanderson/honey-amp" {
		t.Fatalf("list = %+v", list)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("list should carry an ETag")
	}
	req = skinReq(http.MethodGet, "/api/marketplace/skins", "")
	req.Header.Set("If-None-Match", etag)
	rec = skinDo(s, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("etag revalidation = %d, want 304", rec.Code)
	}
	// A filter that matches nothing yields an empty page, not 404.
	rec = skinDo(s, skinReq(http.MethodGet, "/api/marketplace/skins?q=zzz-nothing", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered list status = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 0 {
		t.Fatalf("filtered total = %d, want 0", list.Total)
	}
}

func TestSkinMarketplaceDetailAndRemixTree(t *testing.T) {
	s := skinTestHub(t)
	publish := func(body string) {
		t.Helper()
		req := skinReq(http.MethodPost, "/api/marketplace/skins", body)
		req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
		req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
		if rec := skinDo(s, req); rec.Code != http.StatusCreated {
			t.Fatalf("publish: %d %s", rec.Code, rec.Body)
		}
	}
	publish(mktSkinJSON(t, "1.0.0"))
	remix := mktSkin(t, "1.0.0")
	remix.Metadata.ID = "someuser/remix"
	remix.Metadata.RemixOf = "clubanderson/honey-amp@1.0.0"
	raw, _ := json.Marshal(remix)
	publish(string(raw))

	rec := skinDo(s, skinReq(http.MethodGet, "/api/marketplace/skins/clubanderson/honey-amp", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status = %d", rec.Code)
	}
	var detail struct {
		Versions      []skinIndexEntry `json:"versions"`
		RemixChildren []string         `json:"remixChildren"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Versions) != 1 {
		t.Fatalf("versions = %d, want 1", len(detail.Versions))
	}
	if len(detail.RemixChildren) != 1 || detail.RemixChildren[0] != "someuser/remix" {
		t.Fatalf("remix children = %v", detail.RemixChildren)
	}
	rec = skinDo(s, skinReq(http.MethodGet, "/api/marketplace/skins/nobody/nothing", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown skin status = %d, want 404", rec.Code)
	}
}

func TestSkinMarketplaceBundleDownloadSignature(t *testing.T) {
	s := skinTestHub(t)
	req := skinReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "1.0.0"))
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	if rec := skinDo(s, req); rec.Code != http.StatusCreated {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}
	rec := skinDo(s, skinReq(http.MethodGet, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/bundle", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("bundle status = %d", rec.Code)
	}
	sig := rec.Header().Get(spoke.SkinSigHeader)
	digest := rec.Header().Get("X-Hive-Skin-Digest")
	if sig == "" || digest == "" {
		t.Fatalf("bundle headers: sig=%q digest=%q", sig, digest)
	}
	pub := ssoPublicKeyFromSeed(deriveDomainKey(testHubSecret, infoSSOEd25519Seed))
	if !spoke.VerifySkinArtifact(pub, spoke.SkinSigBundleDomain, sig, rec.Body.Bytes()) {
		t.Error("served bundle signature does not verify")
	}
	if rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Errorf("cache-control = %q", rec.Header().Get("Cache-Control"))
	}
}

func TestSkinMarketplaceSocialRoutes(t *testing.T) {
	s := skinTestHub(t)
	req := skinReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "1.0.0"))
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	if rec := skinDo(s, req); rec.Code != http.StatusCreated {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}

	// Rate.
	req = skinUserReq(http.MethodPut, "/api/marketplace/skins/clubanderson/honey-amp/rating", `{"stars":5,"review":"lovely"}`, "someuser")
	if rec := skinDo(s, skinCSRFHeader(s, req, "someuser")); rec.Code != http.StatusOK {
		t.Fatalf("rate status = %d %s", rec.Code, rec.Body)
	}
	rec := skinDo(s, skinReq(http.MethodGet, "/api/marketplace/skins/clubanderson/honey-amp/reviews", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("reviews status = %d", rec.Code)
	}
	var out struct {
		Reviews []skinRating `json:"reviews"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Reviews) != 1 || out.Reviews[0].Stars != 5 {
		t.Fatalf("reviews = %+v", out.Reviews)
	}

	// Vote, then the session reports it back.
	req = skinUserReq(http.MethodPut, "/api/marketplace/skins/clubanderson/honey-amp/vote", "", "someuser")
	if rec := skinDo(s, skinCSRFHeader(s, req, "someuser")); rec.Code != http.StatusOK {
		t.Fatalf("vote status = %d %s", rec.Code, rec.Body)
	}
	rec = skinDo(s, skinUserReq(http.MethodGet, "/api/marketplace/skins/session", "", "someuser"))
	if rec.Code != http.StatusOK {
		t.Fatalf("session status = %d", rec.Code)
	}
	var sess struct {
		User    string         `json:"user"`
		CSRF    string         `json:"csrf"`
		Votes   map[string]int `json:"votes"`
		Ratings map[string]int `json:"ratings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil {
		t.Fatal(err)
	}
	if sess.User != "someuser" || sess.CSRF == "" {
		t.Fatalf("session = %+v", sess)
	}
	if sess.Votes["clubanderson/honey-amp"] != 1 {
		t.Fatalf("votes = %+v", sess.Votes)
	}
	if sess.Ratings["clubanderson/honey-amp"] != 5 {
		t.Fatalf("ratings = %+v", sess.Ratings)
	}

	// Report hides after the threshold; three distinct accounts here.
	for _, user := range []string{"alice", "bob", "carol"} {
		mkUser(t, user)
		req = skinUserReq(http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/report", `{"version":"1.0.0","reason":"spam"}`, user)
		if rec := skinDo(s, skinCSRFHeader(s, req, user)); rec.Code != http.StatusOK {
			t.Fatalf("report by %s status = %d %s", user, rec.Code, rec.Body)
		}
	}
	rec = skinDo(s, skinReq(http.MethodGet, "/api/marketplace/skins", ""))
	var list struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 0 {
		t.Fatalf("hidden skin still listed: total = %d", list.Total)
	}
}

func TestSkinMarketplaceInstallsRoute(t *testing.T) {
	s := skinTestHub(t)
	req := skinReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "1.0.0"))
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	if rec := skinDo(s, req); rec.Code != http.StatusCreated {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}
	body := `{"installs":[{"id":"clubanderson/honey-amp","version":"1.0.0"}],"applies":[{"id":"clubanderson/honey-amp","version":"1.0.0","ok":true}]}`
	req = skinReq(http.MethodPost, "/api/marketplace/skins/installs", body)
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	if rec := skinDo(s, req); rec.Code != http.StatusOK {
		t.Fatalf("installs status = %d %s", rec.Code, rec.Body)
	}
	// Without the bearer: refused (the Origin check fails first).
	if rec := skinDo(s, skinReq(http.MethodPost, "/api/marketplace/skins/installs", body)); rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous installs status = %d, want 403", rec.Code)
	}
	_, entry, err := s.skinMarketplace().Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Installs != 1 {
		t.Errorf("installs = %d, want 1", entry.Installs)
	}
}

func TestSkinMarketplacePromoteYankModerate(t *testing.T) {
	s := skinTestHub(t)
	req := skinReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "1.0.0"))
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	if rec := skinDo(s, req); rec.Code != http.StatusCreated {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}

	// The author promotes to candidate.
	req = skinUserReq(http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/promote", "", "clubanderson")
	if rec := skinDo(s, skinCSRFHeader(s, req, "clubanderson")); rec.Code != http.StatusOK {
		t.Fatalf("author promote status = %d %s", rec.Code, rec.Body)
	}
	// Someone else may not.
	req = skinUserReq(http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/promote", "", "someuser")
	if rec := skinDo(s, skinCSRFHeader(s, req, "someuser")); rec.Code != http.StatusForbidden {
		t.Fatalf("stranger promote status = %d, want 403", rec.Code)
	}

	// Yank hides the version from new installs.
	req = skinUserReq(http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/yank", "", "clubanderson")
	if rec := skinDo(s, skinCSRFHeader(s, req, "clubanderson")); rec.Code != http.StatusOK {
		t.Fatalf("yank status = %d %s", rec.Code, rec.Body)
	}
	rec := skinDo(s, skinReq(http.MethodGet, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/bundle", ""))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("yanked bundle status = %d, want 404", rec.Code)
	}

	// Moderation is admin-only; the review queue lists what to look at.
	req = skinUserReq(http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/moderate", `{"action":"restore"}`, "someuser")
	if rec := skinDo(s, skinCSRFHeader(s, req, "someuser")); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin moderate status = %d, want 403", rec.Code)
	}
	req = skinUserReq(http.MethodPost, "/api/marketplace/skins/clubanderson/honey-amp/1.0.0/moderate", `{"action":"restore"}`, hubAdminUsername)
	if rec := skinDo(s, skinCSRFHeader(s, req, hubAdminUsername)); rec.Code != http.StatusOK {
		t.Fatalf("admin moderate status = %d %s", rec.Code, rec.Body)
	}
	rec = skinDo(s, skinUserReq(http.MethodGet, "/api/marketplace/skins/review", "", hubAdminUsername))
	if rec.Code != http.StatusOK {
		t.Fatalf("review queue status = %d", rec.Code)
	}
	var queue struct {
		Queue []skinListEntry `json:"queue"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &queue); err != nil {
		t.Fatal(err)
	}
	if len(queue.Queue) != 1 || queue.Queue[0].ID != "clubanderson/honey-amp" {
		t.Fatalf("queue = %+v", queue.Queue)
	}
	rec = skinDo(s, skinUserReq(http.MethodGet, "/api/marketplace/skins/review", "", "someuser"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin review queue status = %d, want 403", rec.Code)
	}
}

func TestSkinMarketplaceBlockedWordsScreen(t *testing.T) {
	s := skinTestHub(t)
	t.Setenv(skinBlockedWordsEnv, "mario, zelda")
	sk := mktSkin(t, "1.0.0")
	sk.Metadata.Name = "Mario World"
	raw, _ := json.Marshal(sk)
	req := skinReq(http.MethodPost, "/api/marketplace/skins", string(raw))
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	if rec := skinDo(s, req); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("blocked-word publish status = %d, want 422", rec.Code)
	}
}

// --- heartbeat skin_updates ---

func TestNoteHeartbeatSkinsAnswersUpdates(t *testing.T) {
	s := skinTestHub(t)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	st := s.skinMarketplace()
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Publish(mktSkin(t, "1.1.0"), "clubanderson", now.Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	// Promote 1.1.0 all the way to stable so a stable-channel spoke may get it.
	if err := st.Promote("clubanderson", "honey-amp", "1.1.0", "clubanderson", now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SoakPromotions(now.Add(2 * time.Hour).Add(skinSoakHours * time.Hour)); err != nil {
		t.Fatal(err)
	}

	updates := s.noteHeartbeatSkins(mktTestHive, []HeartbeatSkinReport{
		{ID: "clubanderson/honey-amp", Version: "1.0.0", Channel: skinChannelStable},
	}, nil, now.Add(72*time.Hour).Add(time.Minute))
	if len(updates) != 1 {
		t.Fatalf("updates = %+v, want one", updates)
	}
	if updates[0].Version != "1.1.0" || updates[0].Channel != skinChannelStable {
		t.Fatalf("update = %+v", updates[0])
	}
	// A spoke already on 1.1.0 gets nothing.
	updates = s.noteHeartbeatSkins(mktTestHive, []HeartbeatSkinReport{
		{ID: "clubanderson/honey-amp", Version: "1.1.0", Channel: skinChannelStable},
	}, nil, now.Add(72*time.Hour).Add(time.Minute))
	if len(updates) != 0 {
		t.Fatalf("updates after catch-up = %+v, want none", updates)
	}
	// A stable-channel spoke is not offered an edge-only version.
	if _, _, err := st.Publish(mktSkin(t, "2.0.0"), "clubanderson", now.Add(3*time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	updates = s.noteHeartbeatSkins(mktTestHive, []HeartbeatSkinReport{
		{ID: "clubanderson/honey-amp", Version: "1.1.0", Channel: skinChannelStable},
	}, nil, now.Add(72*time.Hour).Add(time.Minute))
	if len(updates) != 0 {
		t.Fatalf("stable spoke offered edge version: %+v", updates)
	}
	// Usage was recorded: the spoke counts as an install.
	_, entry, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Installs != 1 {
		t.Errorf("installs = %d, want 1 (the heartbeat report)", entry.Installs)
	}
}

func TestSanitizeHeartbeatSkins(t *testing.T) {
	in := []HeartbeatSkinReport{
		{ID: "clubanderson/honey-amp", Version: "1.0.0", Channel: skinChannelStable},
		{ID: "not an id", Version: "1.0.0"},
		{ID: "clubanderson/honey-amp", Version: "1.0.0"},    // duplicate
		{ID: "a/b", Version: "../escape", Channel: "weird"}, // bad version and channel
		{ID: "clubanderson/second", Version: "2.0.0", ActiveHives: -3},
	}
	out := sanitizeHeartbeatSkins(in)
	if len(out) != 2 {
		t.Fatalf("sanitized = %+v, want 2 entries", out)
	}
	if out[0].ID != "clubanderson/honey-amp" || out[0].Channel != skinChannelStable {
		t.Errorf("first = %+v", out[0])
	}
	if out[1].ActiveHives != 0 {
		t.Errorf("negative active_hives not clamped: %+v", out[1])
	}
	// Over the cap: truncated, never trusted.
	many := make([]HeartbeatSkinReport, skinHeartbeatMaxSkins+5)
	for i := range many {
		many[i] = HeartbeatSkinReport{ID: "clubanderson/skin-" + strings.Repeat("a", i%3), Version: "1.0.0"}
	}
	// IDs repeat, so the count is below the cap after dedupe; the point is
	// that the slice never exceeds it.
	if got := len(sanitizeHeartbeatSkins(many)); got > skinHeartbeatMaxSkins {
		t.Errorf("sanitized length = %d, want <= %d", got, skinHeartbeatMaxSkins)
	}
}

func TestSkinPromotionPauseEnv(t *testing.T) {
	t.Setenv(skinPromotionPauseEnv, "true")
	if !skinPromotionPaused() {
		t.Error("pause env not parsed")
	}
	t.Setenv(skinPromotionPauseEnv, "")
	if skinPromotionPaused() {
		t.Error("empty pause env should not pause")
	}
}

func TestSkinIPHashStable(t *testing.T) {
	a, b := skinIPHash("1.2.3.4:5678"), skinIPHash("1.2.3.4:9999")
	if a != b {
		t.Errorf("ip hash should ignore the port: %q vs %q", a, b)
	}
	if a == skinIPHash("5.6.7.8:1") {
		t.Error("different addresses hash the same")
	}
}

func TestSkinMarketplaceIndexSigned(t *testing.T) {
	s := skinTestHub(t)
	req := skinReq(http.MethodPost, "/api/marketplace/skins", mktSkinJSON(t, "1.0.0"))
	req.Header.Set("Authorization", heartbeatBearer(testHubSecret, mktTestHive))
	req.Header.Set(marketplaceHiveIDHeader, mktTestHive)
	if rec := skinDo(s, req); rec.Code != http.StatusCreated {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}
	idx, raw, _, err := s.skinMarketplace().Index()
	if err != nil {
		t.Fatal(err)
	}
	if idx.Signature == "" || idx.PublicKey == "" {
		t.Fatal("index not signed")
	}
	pub := ssoPublicKeyFromSeed(deriveDomainKey(testHubSecret, infoSSOEd25519Seed))
	if !spoke.VerifySkinArtifact(pub, spoke.SkinSigIndexDomain, idx.Signature, indexSignBytes(t, raw)) {
		t.Error("index signature does not verify")
	}
}

// indexSignBytes strips the signature and public key fields from the served
// index bytes, reproducing what the hub signed.
func indexSignBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var idx skinIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatal(err)
	}
	idx.Signature = ""
	idx.PublicKey = ""
	out, err := json.Marshal(&idx)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSkinMarketplaceStoreUnsignedSeed(t *testing.T) {
	// A keyless hub still stores and serves, but unsigned.
	st := newSkinStore(filepath.Join(t.TempDir(), "skins"), "")
	entry, created, err := st.Publish(mktSkin(t, "1.0.0"), "a", time.Now().UTC(), "")
	if err != nil || !created {
		t.Fatalf("publish = (%v, %v)", err, created)
	}
	if entry.Signature != "" {
		t.Errorf("keyless hub signed: %q", entry.Signature)
	}
	if _, err := os.Stat(st.indexPath()); err != nil {
		t.Fatalf("index not written: %v", err)
	}
}
