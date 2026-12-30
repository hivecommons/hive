package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/spoke"
)

// RFC #22969 S-33/S-34/S-37: hub skin marketplace routes.
//
//	GET  /api/marketplace/skins                            catalogue (sort/filter/page, ETag)
//	GET  /api/marketplace/skins/session                    identity + CSRF token + my votes/ratings
//	GET  /api/marketplace/skins/review                     admin review queue
//	GET  /api/marketplace/skins/{owner}/{slug}             versions, stats, remix tree, tier
//	GET  /api/marketplace/skins/{owner}/{slug}/reviews     ratings + reviews
//	GET  /api/marketplace/skins/{owner}/{slug}/{version}/bundle  signed bundle (deduped download count)
//	POST /api/marketplace/skins                            publish (hub session or spoke bearer)
//	PUT  /api/marketplace/skins/{owner}/{slug}/rating      one rating per account
//	PUT  /api/marketplace/skins/{owner}/{slug}/vote        one vote per account, no self-votes
//	DELETE /api/marketplace/skins/{owner}/{slug}/vote
//	POST /api/marketplace/skins/{owner}/{slug}/report      moderation report
//	POST /api/marketplace/skins/installs                   spoke install/active/apply batches
//	POST /api/marketplace/skins/{owner}/{slug}/{version}/promote   author or admin, one channel up
//	POST /api/marketplace/skins/{owner}/{slug}/{version}/yank      author or admin
//	POST /api/marketplace/skins/{owner}/{slug}/{version}/moderate  admin moderation tools
//	POST /api/marketplace/skins/{owner}/{slug}/takedown    admin, whole skin
//
// Sessions come from the hub's own cookie (getRealAuthUser); spoke installs
// and publishes authenticate with the heartbeat bearer bound to X-Hive-ID,
// exactly like the workflow marketplace. Session mutations are CSRF-checked
// twice: the Origin check and a token from /session. The storefront at
// docs.hivecommons.dev is a different origin on the same site, so its
// credentialed requests can carry the hub's SameSite=Lax cookie.

const (
	// skinPageSize is the catalogue page size (RFC #22969 §10).
	skinPageSize = 24
	// skinRatingPriorDefault is the neutral prior used while a skin has no
	// ratings: the middle of the 1..5 star scale.
	skinRatingPriorDefault = 3.0
	// skinCSRFInfo domain-separates the per-user CSRF token minted for the
	// storefront.
	skinCSRFInfo = "hive-skin-csrf-v1"
	// skinStorefrontOriginEnv overrides the CORS origin the session and
	// mutation routes allow (default: the docs storefront).
	skinStorefrontOriginEnv = "HIVE_HUB_SKIN_STOREFRONT_ORIGIN"
	// skinStorefrontOriginDefault is the storefront the RFC names.
	skinStorefrontOriginDefault = "https://docs.hivecommons.dev"
	// skinBlockedWordsEnv is a comma-separated deny list screened at publish
	// (trademark keywords in hub config, RFC #22969 §12).
	skinBlockedWordsEnv = "HIVE_HUB_SKIN_BLOCKED_WORDS"
	// skinMaxPublishBytes caps one publish body (the skin bundle limit).
	skinMaxPublishBytes = skin.MaxBundleBytes
	// skinUpdatesMaxPerBeat caps how many updates one heartbeat may carry.
	skinUpdatesMaxPerBeat = 8
)

var skinSorts = []string{"top", "trending", "downloads", "installs", "new", "featured"}

func (s *HubServer) registerSkinMarketplaceRoutes() {
	s.mux.HandleFunc("GET /api/marketplace/skins", s.handleSkinMarketplaceList)
	s.mux.HandleFunc("GET /api/marketplace/skins/session", s.handleSkinMarketplaceSession)
	s.mux.HandleFunc("GET /api/marketplace/skins/review", s.handleSkinMarketplaceReviewQueue)
	s.mux.HandleFunc("GET /api/marketplace/skins/{owner}/{slug}", s.handleSkinMarketplaceDetail)
	s.mux.HandleFunc("GET /api/marketplace/skins/{owner}/{slug}/reviews", s.handleSkinMarketplaceReviews)
	s.mux.HandleFunc("GET /api/marketplace/skins/{owner}/{slug}/{version}/bundle", s.handleSkinMarketplaceBundle)
	s.mux.HandleFunc("POST /api/marketplace/skins", s.handleSkinMarketplacePublish)
	s.mux.HandleFunc("PUT /api/marketplace/skins/{owner}/{slug}/rating", s.handleSkinMarketplaceRate)
	s.mux.HandleFunc("PUT /api/marketplace/skins/{owner}/{slug}/vote", s.handleSkinMarketplaceVote)
	s.mux.HandleFunc("DELETE /api/marketplace/skins/{owner}/{slug}/vote", s.handleSkinMarketplaceVote)
	s.mux.HandleFunc("POST /api/marketplace/skins/{owner}/{slug}/report", s.handleSkinMarketplaceReport)
	s.mux.HandleFunc("POST /api/marketplace/skins/installs", s.handleSkinMarketplaceInstalls)
	s.mux.HandleFunc("POST /api/marketplace/skins/{owner}/{slug}/{version}/promote", s.handleSkinMarketplacePromote)
	s.mux.HandleFunc("POST /api/marketplace/skins/{owner}/{slug}/{version}/yank", s.handleSkinMarketplaceYank)
	s.mux.HandleFunc("POST /api/marketplace/skins/{owner}/{slug}/{version}/moderate", s.handleSkinMarketplaceModerate)
	s.mux.HandleFunc("POST /api/marketplace/skins/{owner}/{slug}/takedown", s.handleSkinMarketplaceTakeDown)
	s.mux.HandleFunc("OPTIONS /api/marketplace/skins", skinPreflight(http.MethodPost))
	s.mux.HandleFunc("OPTIONS /api/marketplace/skins/{owner}/{slug}/rating", skinPreflight(http.MethodPut))
	s.mux.HandleFunc("OPTIONS /api/marketplace/skins/{owner}/{slug}/vote", skinPreflight(http.MethodPut, http.MethodDelete))
	s.mux.HandleFunc("OPTIONS /api/marketplace/skins/{owner}/{slug}/report", skinPreflight(http.MethodPost))
}

// skinMarketplace is the catalogue store, signed with the same Ed25519 seed
// the hub signs SSO tokens and heartbeat responses with (see pkg/spoke
// skinsig.go): no new key material, and every spoke that verifies heartbeat
// signatures can verify skin bundles.
func (s *HubServer) skinMarketplace() *skinStore {
	s.skinMarketplaceOnce.Do(func() {
		if s.skinMarketplaceStore == nil {
			s.skinMarketplaceStore = newSkinStore(
				hubSkinMarketplaceDir(),
				deriveDomainKey(s.mintingSecret(), infoSSOEd25519Seed),
			)
		}
	})
	return s.skinMarketplaceStore
}

// hubSkinMarketplaceDir is the skin catalogue root: a skins/ subtree of the
// workflow marketplace root, so both catalogues share one volume, one backup
// and one test redirect of hubMarketplaceDir.
func hubSkinMarketplaceDir() string {
	return filepath.Join(hubMarketplaceDir, "skins")
}

// --- CORS and CSRF ---

// skinStorefrontOrigin is the origin session and mutation routes allow with
// credentials. Public GETs answer any origin without credentials.
func skinStorefrontOrigin() string {
	if v := strings.TrimSpace(os.Getenv(skinStorefrontOriginEnv)); v != "" {
		return v
	}
	return skinStorefrontOriginDefault
}

// skinCORS sets the storefront CORS headers. credentials=true allows the hub
// session cookie from the storefront origin only; otherwise any origin may
// read without credentials.
func skinCORS(w http.ResponseWriter, credentials bool) {
	if credentials {
		w.Header().Set("Access-Control-Allow-Origin", skinStorefrontOrigin())
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Add("Vary", "Origin")
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
}

// skinFromStorefront matches the configured browser Origin exactly.
func skinFromStorefront(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] != "null" && origins[0] == skinStorefrontOrigin()
}

// skinPreflight lets the storefront send credentialed writes on routes that
// check the session CSRF token. Browser preflights carry no session cookie.
func skinPreflight(methods ...string) http.HandlerFunc {
	allowMethods := strings.Join(methods, ", ")
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Access-Control-Request-Method")
		if !skinFromStorefront(r) || !slices.Contains(methods, r.Header.Get("Access-Control-Request-Method")) {
			w.Header().Add("Vary", "Origin")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		skinCORS(w, true)
		w.Header().Set("Access-Control-Allow-Methods", allowMethods)
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Hive-CSRF")
		w.WriteHeader(http.StatusNoContent)
	}
}

// skinCSRFToken mints the per-user token the storefront presents on
// mutations. It is an HMAC over the login with the session domain key, so it
// is bound to both the user and the hub's key material and needs no storage.
func (s *HubServer) skinCSRFToken(login string) string {
	return deriveDomainKey(s.sessionKey(), skinCSRFInfo+"|"+login)
}

// skinSessionAuth resolves the signed-in user or returns a refusal. Mutation
// callers must also verify the session CSRF token.
func (s *HubServer) skinSessionAuth(r *http.Request, mutation bool) (string, bool, int, string) {
	user := s.getRealAuthUser(r)
	if user == "" {
		return "", false, http.StatusUnauthorized, "sign in to the hub first"
	}
	if mutation && !skinFromStorefront(r) && !isCSRFSafe(r) {
		return "", false, http.StatusForbidden, "CSRF check failed"
	}
	return user, true, 0, ""
}

// skinCheckCSRFToken enforces the /session token on session mutations. The
// storefront is a different origin, so the Origin check alone is not enough:
// a top-level navigation or a same-site subresource could carry the cookie.
func (s *HubServer) skinCheckCSRFToken(r *http.Request, user string) bool {
	if !skinFromStorefront(r) && r.Header.Get("Authorization") != "" {
		// Preserve the existing shortcut outside the storefront origin. A
		// storefront write using the session lane always requires a token.
		return true
	}
	want := s.skinCSRFToken(user)
	got := strings.TrimSpace(r.Header.Get("X-Hive-CSRF"))
	return want != "" && got != "" && secureCompareHub(want, got)
}

// --- catalogue ---

// skinListEntry is one catalogue row: the index entry plus the ranking the
// sort modes order by.
type skinListEntry struct {
	skinIndexEntry
	Rating   float64 `json:"rating"`
	Trending float64 `json:"trending"`
}

// handleSkinMarketplaceList serves the catalogue: sort (top, trending,
// downloads, installs, new, featured), filters (surface, ff, tag, q,
// channel), 24 per page, ETag on the index.
func (s *HubServer) handleSkinMarketplaceList(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, false)
	q := r.URL.Query()
	sortMode := strings.TrimSpace(q.Get("sort"))
	if sortMode == "" {
		sortMode = skinSorts[0]
	}
	if !skinSortContains(sortMode) {
		writeJSONError(w, http.StatusBadRequest, "unknown sort "+sortMode)
		return
	}
	idx, _, etag, err := s.skinMarketplace().Index()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "index unavailable: "+err.Error())
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if match := r.Header.Get("If-None-Match"); match != "" && marketplaceETagMatches(match, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	now := skinMarketplaceNow()
	rows := make([]skinListEntry, 0, len(idx.Entries))
	for _, e := range idx.Entries {
		if e.Yanked || e.Hidden {
			continue
		}
		if !skinFilterMatch(e, q) {
			continue
		}
		rows = append(rows, skinListEntry{skinIndexEntry: e})
	}
	skinRank(rows, sortMode, now)
	total := len(rows)
	pages := (total + skinPageSize - 1) / skinPageSize
	page := skinPageParam(q.Get("page"), pages)
	start := page * skinPageSize
	end := start + skinPageSize
	if start > total {
		start = total
	}
	if end > total {
		end = total
	}
	out := map[string]any{
		"skins":       rows[start:end],
		"page":        page,
		"pages":       pages,
		"total":       total,
		"sort":        sortMode,
		"generatedAt": idx.GeneratedAt,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func skinSortContains(mode string) bool {
	for _, m := range skinSorts {
		if m == mode {
			return true
		}
	}
	return false
}

// skinPageParam parses the 1-based ?page= into a 0-based page index.
func skinPageParam(v string, pages int) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 1 {
		return 0
	}
	if n > pages && pages > 0 {
		return pages - 1
	}
	return n - 1
}

// skinFilterMatch applies the surface, ff, tag, q and channel filters. A
// skin with no surfaces declared matches any surface filter (base-only skins
// apply everywhere); the same holds for form factors.
func skinFilterMatch(e skinIndexEntry, q url.Values) bool {
	if v := strings.TrimSpace(q.Get("surface")); v != "" && !skinListContains(e.Surfaces, v, true) {
		return false
	}
	if v := strings.TrimSpace(q.Get("ff")); v != "" && !skinListContains(e.FormFactors, v, true) {
		return false
	}
	if v := strings.TrimSpace(q.Get("tag")); v != "" && !skinListContains(e.Tags, v, false) {
		return false
	}
	if v := strings.TrimSpace(q.Get("channel")); v != "" && !e.InChannel(v) {
		return false
	}
	if needle := strings.TrimSpace(q.Get("q")); needle != "" {
		needle = strings.ToLower(needle)
		hay := strings.ToLower(e.ID + " " + e.Name + " " + e.Description + " " + e.Author + " " + strings.Join(e.Tags, " "))
		if !strings.Contains(hay, needle) {
			return false
		}
	}
	return true
}

// skinListContains reports whether list contains value; empty means "any".
func skinListContains(list []string, value string, emptyMatches bool) bool {
	if len(list) == 0 {
		return emptyMatches
	}
	for _, v := range list {
		if strings.EqualFold(v, value) {
			return true
		}
	}
	return false
}

// skinRank computes the display rating and trending score for every row and
// orders them by the requested sort mode.
func skinRank(rows []skinListEntry, mode string, now time.Time) {
	prior := skinRatingPrior(rows)
	for i := range rows {
		e := &rows[i]
		e.Rating = skinBayesian(e.RatingsSum, e.Ratings, prior)
		e.Trending = skinTrending(e.Days, now)
	}
	less := func(a, b skinListEntry) bool { return a.Key() < b.Key() }
	switch mode {
	case "trending":
		less = func(a, b skinListEntry) bool {
			if a.Trending != b.Trending {
				return a.Trending > b.Trending
			}
			return a.Key() < b.Key()
		}
	case "downloads":
		less = func(a, b skinListEntry) bool {
			if a.Downloads != b.Downloads {
				return a.Downloads > b.Downloads
			}
			return a.Key() < b.Key()
		}
	case "installs":
		less = func(a, b skinListEntry) bool {
			if a.Installs != b.Installs {
				return a.Installs > b.Installs
			}
			return a.Key() < b.Key()
		}
	case "new":
		less = func(a, b skinListEntry) bool {
			if !a.PublishedAt.Equal(b.PublishedAt) {
				return a.PublishedAt.After(b.PublishedAt)
			}
			return a.Key() < b.Key()
		}
	case "featured":
		less = func(a, b skinListEntry) bool {
			ar, br := skinTierRank(a.Tier), skinTierRank(b.Tier)
			if ar != br {
				return ar < br
			}
			if a.Rating != b.Rating {
				return a.Rating > b.Rating
			}
			return a.Key() < b.Key()
		}
	default: // top
		less = func(a, b skinListEntry) bool {
			if a.Rating != b.Rating {
				return a.Rating > b.Rating
			}
			return a.Key() < b.Key()
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return less(rows[i], rows[j]) })
}

// skinTierRank orders tiers for the featured sort.
func skinTierRank(tier string) int {
	switch tier {
	case skinTierFeatured:
		return 0
	case skinTierCurated:
		return 1
	case skinTierCommunity:
		return 2
	default:
		return 3
	}
}

// skinRatingPrior is the catalogue-wide mean rating skins with no ratings
// regress to: the Bayesian prior m in (10 × m + Σ stars) / (10 + n).
func skinRatingPrior(rows []skinListEntry) float64 {
	var sum float64
	var n int
	for _, e := range rows {
		if e.Ratings > 0 {
			sum += float64(e.RatingsSum) / float64(e.Ratings)
			n++
		}
	}
	if n == 0 {
		return skinRatingPriorDefault
	}
	return sum / float64(n)
}

func skinBayesian(sum, count int64, prior float64) float64 {
	if count <= 0 && prior == 0 {
		return 0
	}
	return (skinBayesianPriorWeight*prior + float64(sum)) / (skinBayesianPriorWeight + float64(count))
}

// skinTrending is Σ over the window of (vote + 0.5 × install + 0.1 ×
// download) × e^(−age days / 3) (RFC #22969 §10).
func skinTrending(days map[string]skinDayCounters, now time.Time) float64 {
	var score float64
	for day, d := range days {
		t, err := time.ParseInLocation("2006-01-02", day, time.UTC)
		if err != nil {
			continue
		}
		age := now.Sub(t.Add(24*time.Hour)).Hours() / 24
		if age < 0 {
			age = 0
		}
		if age > skinTrendingDays {
			continue
		}
		events := skinTrendingVoteWeight*float64(d.Votes) +
			skinTrendingInstallWeight*float64(d.Installs) +
			skinTrendingDownloadWeight*float64(d.Downloads)
		score += events * math.Exp(-age/skinTrendingHalfLifeDays)
	}
	return score
}

// --- session ---

// handleSkinMarketplaceSession tells the storefront who is signed in, hands
// out the CSRF token mutations must present, and returns the caller's votes
// and ratings so the UI can render their state.
func (s *HubServer) handleSkinMarketplaceSession(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, true)
	user, ok, code, msg := s.skinSessionAuth(r, false)
	if !ok {
		writeJSONError(w, code, msg)
		return
	}
	idx, _, _, err := s.skinMarketplace().Index()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "index unavailable: "+err.Error())
		return
	}
	votes := map[string]int{}
	ratings := map[string]int{}
	for _, e := range idx.Entries {
		if e.Votes != 0 {
			// Vote state is per skin (owner/slug), resolved from the store.
			if v, ok := s.skinMarketplace().voteOf(e.Owner, e.Slug, user); ok {
				votes[e.ID] = v
			}
		}
	}
	for _, e := range idx.Entries {
		if stars, ok := s.skinMarketplace().ratingOf(e.Owner, e.Slug, user); ok {
			ratings[e.ID] = stars
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"user":    user,
		"admin":   isHubAdmin(user),
		"csrf":    s.skinCSRFToken(user),
		"votes":   votes,
		"ratings": ratings,
	})
}

// --- detail, reviews, bundle ---

// handleSkinMarketplaceDetail serves one skin: versions, channels, stats,
// remix parent and children, tier.
func (s *HubServer) handleSkinMarketplaceDetail(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, false)
	owner, slug := r.PathValue("owner"), r.PathValue("slug")
	idx, _, _, err := s.skinMarketplace().Index()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "index unavailable: "+err.Error())
		return
	}
	admin := isHubAdmin(s.getRealAuthUser(r))
	var versions []skinIndexEntry
	var current *skinIndexEntry
	for _, e := range idx.Entries {
		if e.Owner != owner || e.Slug != slug {
			continue
		}
		if (e.Yanked || e.Hidden) && !admin {
			continue
		}
		le := skinListEntry{skinIndexEntry: e}
		versions = append(versions, le.skinIndexEntry)
		if current == nil || skin.CompareVersions(e.Version, current.Version) > 0 {
			current = &versions[len(versions)-1]
		}
	}
	if len(versions) == 0 {
		writeJSONError(w, http.StatusNotFound, "skin not found")
		return
	}
	sort.Slice(versions, func(i, j int) bool {
		return versions[i].PublishedAt.After(versions[j].PublishedAt)
	})
	detail := map[string]any{"versions": versions}
	if current != nil {
		rows := []skinListEntry{{skinIndexEntry: *current}}
		prior := skinRatingPrior(rows)
		detail["rating"] = skinBayesian(current.RatingsSum, current.Ratings, prior)
		detail["tier"] = current.Tier
		detail["remixOf"] = current.RemixOf
		// Remix children: skins whose remix_of points here.
		var children []string
		seen := map[string]bool{}
		for _, e := range idx.Entries {
			if e.RemixOf != "" && !seen[e.ID] {
				parent, _, _ := strings.Cut(e.RemixOf, "@")
				if parent == current.ID {
					children = append(children, e.ID)
					seen[e.ID] = true
				}
			}
		}
		sort.Strings(children)
		if len(children) > 0 {
			detail["remixChildren"] = children
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(detail)
}

// handleSkinMarketplaceReviews lists ratings and reviews, oldest first.
func (s *HubServer) handleSkinMarketplaceReviews(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, false)
	reviews, err := s.skinMarketplace().Reviews(r.PathValue("owner"), r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if reviews == nil {
		reviews = []skinRating{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"reviews": reviews})
}

// handleSkinMarketplaceBundle serves one immutable signed bundle and counts
// the download once per IP hash per day.
func (s *HubServer) handleSkinMarketplaceBundle(w http.ResponseWriter, r *http.Request) {
	owner, slug, version := r.PathValue("owner"), r.PathValue("slug"), r.PathValue("version")
	raw, entry, err := s.skinMarketplace().Get(owner, slug, version)
	switch {
	case errors.Is(err, errSkinNotFound):
		writeJSONError(w, http.StatusNotFound, "skin not found")
		return
	case errors.Is(err, errSkinBadKey):
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	admin := isHubAdmin(s.getRealAuthUser(r))
	if (entry.Yanked || entry.Hidden) && !admin {
		writeJSONError(w, http.StatusNotFound, "skin not found")
		return
	}
	ipHash := skinIPHash(r.RemoteAddr)
	if _, err := s.skinMarketplace().RecordDownload(owner, slug, version, ipHash, skinMarketplaceNow()); err != nil &&
		!errors.Is(err, errSkinNotFound) {
		// A counting failure must not block the download; the log names it.
		if s.logger != nil {
			s.logger.Warn("skin marketplace: download count failed", "error", err)
		}
	}
	if entry.Signature != "" {
		w.Header().Set(spoke.SkinSigHeader, entry.Signature)
	}
	w.Header().Set(spoke.SkinDigestHeader, entry.Digest)
	// Channel and tier travel as headers so an installing spoke can record
	// them without a second catalogue round-trip.
	w.Header().Set(spoke.SkinChannelHeader, skinMostStableChannel(entry.Channels))
	w.Header().Set(spoke.SkinTierHeader, entry.Tier)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(raw)
}

// skinIPHash hashes the remote address so stats never store raw IPs.
func skinIPHash(remote string) string {
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	sum := sha256.Sum256([]byte("hive-skin-ip\x00" + host))
	return hex.EncodeToString(sum[:8])
}

// --- publish ---

// skinPublisher is who may publish: a hub session (login) or a registered
// spoke with its heartbeat bearer (recorded as hive:<id>).
type skinPublisher struct {
	name  string
	login string // set for session publishers
	admin bool
	// hiveID is the authenticated spoke identity on the bearer lane.
	hiveID string
}

func (s *HubServer) skinPublishAuth(r *http.Request, allowStorefront bool) (skinPublisher, int, string) {
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		if s.hubSecret == "" {
			return skinPublisher{}, http.StatusServiceUnavailable, "publishing requires a configured hub secret"
		}
		hiveID := sanitizeHeartbeatField(r.Header.Get(marketplaceHiveIDHeader))
		if hiveID == "" || hiveID != r.Header.Get(marketplaceHiveIDHeader) || !isValidName(hiveID) {
			return skinPublisher{}, http.StatusBadRequest, "invalid " + marketplaceHiveIDHeader
		}
		if !s.verifyHeartbeatBearer(strings.TrimPrefix(auth, "Bearer "), hiveID) {
			return skinPublisher{}, http.StatusUnauthorized, "unauthorized"
		}
		if !s.npsHiveRegistered(hiveID) {
			return skinPublisher{}, http.StatusForbidden, "unknown hive - heartbeat first"
		}
		return skinPublisher{name: "hive:" + hiveID, hiveID: hiveID}, 0, ""
	}
	if !(allowStorefront && skinFromStorefront(r)) && !isCSRFSafe(r) {
		return skinPublisher{}, http.StatusForbidden, "CSRF check failed"
	}
	user := s.getRealAuthUser(r)
	if user == "" {
		return skinPublisher{}, http.StatusUnauthorized, "sign in to the hub to publish"
	}
	return skinPublisher{name: user, login: user, admin: isHubAdmin(user)}, 0, ""
}

// handleSkinMarketplacePublish validates, signs and stores a skin bundle.
// Session publishers must own the id prefix (their GitHub login); spokes
// publish with their heartbeat bearer and may use any non-reserved prefix.
func (s *HubServer) handleSkinMarketplacePublish(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, true)
	who, code, msg := s.skinPublishAuth(r, true)
	if code != 0 {
		writeJSONError(w, code, msg)
		return
	}
	if who.login != "" && !s.skinCheckCSRFToken(r, who.login) {
		writeJSONError(w, http.StatusForbidden, "missing or wrong CSRF token")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, skinMaxPublishBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "read error")
		return
	}
	if len(raw) > skinMaxPublishBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "bundle too large")
		return
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		writeJSONError(w, http.StatusBadRequest, "not a skin document: "+err.Error())
		return
	}
	if who.login != "" {
		owner, _, err := splitSkinID(sk.Metadata.ID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !strings.EqualFold(owner, who.login) {
			writeJSONError(w, http.StatusForbidden, "the id prefix must be your GitHub login")
			return
		}
	}
	if blocked := skinBlockedWordHit(&sk); blocked != "" {
		writeJSONError(w, http.StatusUnprocessableEntity, "the skin names "+blocked+", which the hub does not list; rename it")
		return
	}
	entry, created, err := s.skinMarketplace().Publish(&sk, who.name, skinMarketplaceNow(), "")
	switch {
	case errors.Is(err, errSkinConflict):
		writeJSONError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, errSkinBadKey), errors.Is(err, errSkinReserved):
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		var ve *skin.ValidationError
		if errors.As(err, &ve) {
			writeJSONError(w, http.StatusUnprocessableEntity, ve.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.logger != nil {
		s.logger.Info("skin marketplace publish", "key", entry.Key(), "tier", entry.Tier, "by", who.name, "created", created)
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"published": entry.Key(), "created": created, "entry": entry})
}

// skinBlockedWordHit reports the first blocked word (HIVE_HUB_SKIN_BLOCKED_
// WORDS) the skin's name, description or id contains, or "".
func skinBlockedWordHit(sk *skin.Skin) string {
	list := strings.Split(os.Getenv(skinBlockedWordsEnv), ",")
	var fields []string
	if sk != nil {
		fields = []string{sk.Metadata.ID, sk.Metadata.Name, sk.Metadata.Description}
	}
	for _, word := range list {
		word = strings.ToLower(strings.TrimSpace(word))
		if word == "" {
			continue
		}
		for _, f := range fields {
			if f != "" && strings.Contains(strings.ToLower(f), word) {
				return word
			}
		}
	}
	return ""
}

// --- social ---

// handleSkinMarketplaceRate stores one rating (and optional review) per
// account; a later rating replaces the earlier one. The RFC restricts
// self-votes, not self-ratings, so an author may rate their own skin.
func (s *HubServer) handleSkinMarketplaceRate(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, true)
	user, ok, code, msg := s.skinSessionAuth(r, true)
	if !ok {
		writeJSONError(w, code, msg)
		return
	}
	if !s.skinCheckCSRFToken(r, user) {
		writeJSONError(w, http.StatusForbidden, "missing or wrong CSRF token")
		return
	}
	var body struct {
		Stars  int    `json:"stars"`
		Review string `json:"review"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	err := s.skinMarketplace().Rate(r.PathValue("owner"), r.PathValue("slug"), user, body.Stars, body.Review, skinMarketplaceNow())
	skinWriteStoreError(w, err)
}

// handleSkinMarketplaceVote records or removes the caller's vote.
func (s *HubServer) handleSkinMarketplaceVote(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, true)
	user, ok, code, msg := s.skinSessionAuth(r, true)
	if !ok {
		writeJSONError(w, code, msg)
		return
	}
	if !s.skinCheckCSRFToken(r, user) {
		writeJSONError(w, http.StatusForbidden, "missing or wrong CSRF token")
		return
	}
	err := s.skinMarketplace().Vote(r.PathValue("owner"), r.PathValue("slug"), user, r.Method == http.MethodPut, skinMarketplaceNow())
	if err != nil && strings.Contains(err.Error(), "own skin") {
		writeJSONError(w, http.StatusForbidden, err.Error())
		return
	}
	skinWriteStoreError(w, err)
}

// handleSkinMarketplaceReport files a moderation report.
func (s *HubServer) handleSkinMarketplaceReport(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, true)
	user, ok, code, msg := s.skinSessionAuth(r, true)
	if !ok {
		writeJSONError(w, code, msg)
		return
	}
	if !s.skinCheckCSRFToken(r, user) {
		writeJSONError(w, http.StatusForbidden, "missing or wrong CSRF token")
		return
	}
	var body struct {
		Version string `json:"version"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	report, hidden, err := s.skinMarketplace().Report(r.PathValue("owner"), r.PathValue("slug"), user, body.Version, body.Reason, skinMarketplaceNow())
	if err != nil {
		skinWriteStoreError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"report": report.ID, "hidden": hidden})
}

// --- spoke batches ---

// handleSkinMarketplaceInstalls folds one spoke's batched install, active and
// apply reports into the catalogue. Spoke bearer + X-Hive-ID only: a session
// publisher identity (who.login set) is not a hive.
func (s *HubServer) handleSkinMarketplaceInstalls(w http.ResponseWriter, r *http.Request) {
	who, code, msg := s.skinPublishAuth(r, false)
	if code != 0 {
		writeJSONError(w, code, msg)
		return
	}
	if who.login != "" {
		writeJSONError(w, http.StatusUnauthorized, "spoke bearer required")
		return
	}
	hiveID := who.hiveID
	var body struct {
		Installs []skinInstallReport `json:"installs"`
		Active   []skinInstallReport `json:"active"`
		Applies  []skinApplyReport   `json:"applies"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.skinMarketplace().RecordInstalls(hiveID, body.Installs, body.Active, body.Applies, skinMarketplaceNow()); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// --- channels and moderation ---

// handleSkinMarketplacePromote moves a version one channel up. The author
// (session login matching the id prefix) or a hub admin may promote; stable
// is only reached through the soak job.
func (s *HubServer) handleSkinMarketplacePromote(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, true)
	who, code, msg := s.skinPublishAuth(r, false)
	if code != 0 {
		writeJSONError(w, code, msg)
		return
	}
	owner := r.PathValue("owner")
	if !who.admin && (who.login == "" || !strings.EqualFold(owner, who.login)) {
		writeJSONError(w, http.StatusForbidden, "only the author or a hub admin may promote")
		return
	}
	err := s.skinMarketplace().Promote(owner, r.PathValue("slug"), r.PathValue("version"), who.name, skinMarketplaceNow())
	skinWriteStoreError(w, err)
}

// handleSkinMarketplaceYank withdraws a version from new installs (the
// author or a hub admin); existing installs keep working with a warning.
func (s *HubServer) handleSkinMarketplaceYank(w http.ResponseWriter, r *http.Request) {
	skinCORS(w, true)
	who, code, msg := s.skinPublishAuth(r, false)
	if code != 0 {
		writeJSONError(w, code, msg)
		return
	}
	owner := r.PathValue("owner")
	if !who.admin && (who.login == "" || !strings.EqualFold(owner, who.login)) {
		writeJSONError(w, http.StatusForbidden, "only the author or a hub admin may yank")
		return
	}
	err := s.skinMarketplace().Moderate(owner, r.PathValue("slug"), r.PathValue("version"), "yank", who.name, skinMarketplaceNow())
	skinWriteStoreError(w, err)
}

// handleSkinMarketplaceModerate applies a moderation action (approve,
// feature, unlist, restore) to one version. Hub admin only.
func (s *HubServer) handleSkinMarketplaceModerate(w http.ResponseWriter, r *http.Request) {
	who, code, msg := s.skinPublishAuth(r, false)
	if code != 0 {
		writeJSONError(w, code, msg)
		return
	}
	if !who.admin {
		writeJSONError(w, http.StatusForbidden, "hub admin required")
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil || strings.TrimSpace(body.Action) == "" {
		writeJSONError(w, http.StatusBadRequest, "action is required")
		return
	}
	err := s.skinMarketplace().Moderate(r.PathValue("owner"), r.PathValue("slug"), r.PathValue("version"), strings.TrimSpace(body.Action), who.name, skinMarketplaceNow())
	skinWriteStoreError(w, err)
}

// handleSkinMarketplaceTakeDown hides every version of a skin. Hub admin
// only.
func (s *HubServer) handleSkinMarketplaceTakeDown(w http.ResponseWriter, r *http.Request) {
	who, code, msg := s.skinPublishAuth(r, false)
	if code != 0 {
		writeJSONError(w, code, msg)
		return
	}
	if !who.admin {
		writeJSONError(w, http.StatusForbidden, "hub admin required")
		return
	}
	err := s.skinMarketplace().TakeDown(r.PathValue("owner"), r.PathValue("slug"), who.name, skinMarketplaceNow())
	skinWriteStoreError(w, err)
}

// handleSkinMarketplaceReviewQueue lists what moderation should look at:
// hidden skins, skins with reports, and unreviewed community submissions,
// newest first. Hub admin only.
func (s *HubServer) handleSkinMarketplaceReviewQueue(w http.ResponseWriter, r *http.Request) {
	user := s.getRealAuthUser(r)
	if user == "" || !isHubAdmin(user) {
		writeJSONError(w, http.StatusForbidden, "hub admin required")
		return
	}
	idx, _, _, err := s.skinMarketplace().Index()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "index unavailable: "+err.Error())
		return
	}
	rows := []skinListEntry{}
	for _, e := range idx.Entries {
		if e.Hidden || e.Reports > 0 || e.Tier == skinTierCommunity {
			rows = append(rows, skinListEntry{skinIndexEntry: e})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].PublishedAt.After(rows[j].PublishedAt)
	})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"queue": rows})
}

func skinWriteStoreError(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	case errors.Is(err, errSkinNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errSkinBadKey), errors.Is(err, errSkinReserved):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errSkinConflict):
		writeJSONError(w, http.StatusConflict, err.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	}
}

// skinMarketplaceNow is the clock every skin marketplace and spotlight
// handler reads: the rankers (trending decay, the Skin of the Week window)
// and the timestamps writes record. A var so the golden API test
// (skinmarket_golden_test.go) can pin it; production never reassigns it.
var skinMarketplaceNow = func() time.Time { return time.Now().UTC() }
