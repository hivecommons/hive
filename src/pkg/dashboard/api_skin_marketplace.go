package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/skinlib"
	skinsig "github.com/hivecommons/hive/pkg/spoke"
)

// RFC #22969 S-38: the spoke's skin marketplace surface — a proxy to the hub
// catalogue, verified install, publish, rollback and pin, and the auto-update
// apply driven by the heartbeat skin_updates callback. The workflow
// marketplace proxy (api_workflows_marketplace.go) is the pattern; routes
// live in their own file so concurrent work on the workflows or the skin
// engine only needs the one-line registration hook.

const (
	// skinHubTimeout bounds one spoke→hub call (shared shape with the
	// workflow marketplace, kept separate so one can be tuned alone).
	skinHubTimeout = 20 * time.Second
	// skinMaxBody caps bundle, index and publish payloads.
	skinMaxBody = skin.MaxBundleBytes
	// skinProxyTTL is how long the cached catalogue stays fresh between
	// ETag revalidations.
	skinProxyTTL = time.Minute
)

// skinHubHTTP is the client used for hub calls; tests swap it.
var skinHubHTTP = &http.Client{Timeout: skinHubTimeout}

// skinMarketplaceCache is the spoke's ETag-validated copy of the hub's skin
// catalogue index.
type skinMarketplaceCache struct {
	mu        sync.Mutex
	etag      string
	body      []byte
	fetchedAt time.Time
}

var skinMarketplaceIndexCache skinMarketplaceCache

func (s *Server) registerSkinMarketplaceRoutes() {
	s.mux.HandleFunc("GET /api/marketplace/skins", s.handleSkinMarketplaceProxy)
	s.mux.HandleFunc("GET /api/marketplace/skins/installed", s.handleSkinMarketplaceInstalled)
	s.mux.HandleFunc("POST /api/marketplace/skins/{owner}/{slug}/{version}/install", s.handleSkinMarketplaceInstall)
	s.mux.HandleFunc("POST /api/marketplace/skins/publish", s.handleSkinMarketplacePublish)
	s.mux.HandleFunc("POST /api/marketplace/skins/{owner}/{slug}/rollback", s.handleSkinMarketplaceRollback)
	s.mux.HandleFunc("POST /api/marketplace/skins/{owner}/{slug}/pin", s.handleSkinMarketplacePin)
}

// skinHubBase is the hub base URL for skin marketplace calls:
// the skins policy's marketplace_url, else the workflow marketplace resolution
// (workflow.marketplace.url, else hub.url).
func (s *Server) skinHubBase() string {
	if s.deps == nil || s.deps.Config == nil {
		return ""
	}
	base := strings.TrimSpace(s.deps.Config.Dashboard.Skins.MarketplaceURL)
	if base == "" {
		base = s.deps.Config.MarketplaceURL()
	}
	if u, err := url.Parse(base); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return base
}

func (s *Server) requireSkinHub(w http.ResponseWriter) (string, bool) {
	base := s.skinHubBase()
	if base == "" {
		jsonError(w, "skin marketplace has no hub URL (workflow.marketplace.url or hub.url)", http.StatusServiceUnavailable)
		return "", false
	}
	return base, true
}

// skinLibrary returns the installed-skin store, or nil (with a 503 written)
// when the spoke has none.
func (s *Server) skinLibrary(w http.ResponseWriter) *skinlib.Store {
	if s.deps == nil || s.deps.SkinLibrary == nil {
		jsonError(w, "skin library not enabled", http.StatusServiceUnavailable)
		return nil
	}
	return s.deps.SkinLibrary
}

// skinHubPublicKey is the hub's skin-signing public key: the same Ed25519
// public key the spoke already verifies heartbeat responses and SSO tokens
// with, so no new distribution is needed.
func skinHubPublicKey() string {
	return spoke.SpokeSSOPublicKey()
}

// --- proxy ---

// handleSkinMarketplaceProxy proxies the hub's skin catalogue with an ETag
// cache, mirroring the workflow marketplace index proxy: when the hub is
// unreachable it answers 502 carrying the last cached index and stale:true.
func (s *Server) handleSkinMarketplaceProxy(w http.ResponseWriter, r *http.Request) {
	base, ok := s.requireSkinHub(w)
	if !ok {
		return
	}
	c := &skinMarketplaceIndexCache
	c.mu.Lock()
	defer c.mu.Unlock()
	fresh := c.body != nil && time.Since(c.fetchedAt) < skinProxyTTL && r.URL.Query().Get("refresh") == ""
	if !fresh {
		ctx, cancel := context.WithTimeout(r.Context(), skinHubTimeout)
		defer cancel()
		u := base + "/api/marketplace/skins" + skinProxyQuery(r)
		req, err := s.hubRequest(ctx, http.MethodGet, u, nil)
		if err != nil {
			jsonError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if c.etag != "" {
			req.Header.Set("If-None-Match", c.etag)
		}
		resp, err := skinHubHTTP.Do(req)
		if err != nil {
			skinWriteProxyIndex(w, c, true, "hub unreachable: "+err.Error())
			return
		}
		defer closeHTTPBody(resp.Body)
		switch resp.StatusCode {
		case http.StatusNotModified:
			c.fetchedAt = time.Now()
		case http.StatusOK:
			body, err := io.ReadAll(io.LimitReader(resp.Body, skinMaxBody+1))
			if err != nil || len(body) > skinMaxBody || !json.Valid(body) {
				skinWriteProxyIndex(w, c, true, "hub catalogue unreadable")
				return
			}
			c.body = body
			c.etag = resp.Header.Get("ETag")
			c.fetchedAt = time.Now()
		default:
			skinWriteProxyIndex(w, c, true, fmt.Sprintf("hub returned HTTP %d", resp.StatusCode))
			return
		}
	}
	skinWriteProxyIndex(w, c, false, "")
}

// skinProxyQuery forwards the catalogue query parameters verbatim.
func skinProxyQuery(r *http.Request) string {
	q := r.URL.Query()
	q.Del("refresh")
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func skinWriteProxyIndex(w http.ResponseWriter, c *skinMarketplaceCache, stale bool, errMsg string) {
	out := map[string]any{"stale": stale}
	if c.body != nil {
		out["index"] = json.RawMessage(c.body)
		out["etag"] = c.etag
		out["fetchedAt"] = c.fetchedAt.UTC()
	} else {
		out["index"] = map[string]any{"skins": []any{}}
	}
	if errMsg != "" {
		out["error"] = errMsg
	}
	if stale {
		jsonStatusResponse(w, marketplaceStatusStale, out)
		return
	}
	jsonResponse(w, out)
}

// --- installed library ---

// handleSkinMarketplaceInstalled lists the skins this hive installed from the
// marketplace, with the applied version, the pin and the remix attribution.
func (s *Server) handleSkinMarketplaceInstalled(w http.ResponseWriter, r *http.Request) {
	st := s.skinLibrary(w)
	if st == nil {
		return
	}
	jsonResponse(w, map[string]any{"skins": st.List()})
}

// --- verified install ---

// handleSkinMarketplaceInstall fetches a bundle from the hub, verifies the
// digest, the document and the hub's Ed25519 signature, and installs it.
// Owner; audited. The hub's error body is relayed verbatim so the owner sees
// why a yanked or unknown skin was refused.
func (s *Server) handleSkinMarketplaceInstall(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	base, ok := s.requireSkinHub(w)
	if !ok {
		return
	}
	st := s.skinLibrary(w)
	if st == nil {
		return
	}
	owner, slug, version := r.PathValue("owner"), r.PathValue("slug"), r.PathValue("version")
	id := owner + "/" + slug
	raw, meta, code, err := s.fetchHubSkinBundle(r.Context(), base, owner, slug, version)
	if err != nil {
		jsonError(w, err.Error(), code)
		return
	}
	if !s.skinTierAllowed(meta.Tier) {
		jsonError(w, fmt.Sprintf("the skin's tier %q is below this hive's minimum skin tier %q", meta.Tier, s.skinMinTier()), http.StatusForbidden)
		return
	}
	if meta.Channel == "" {
		meta.Channel = s.skinChannelDefault()
	}
	rec, err := s.installVerifiedSkin(st, raw, meta, requestUser(r))
	if err != nil {
		if errors.Is(err, skinlib.ErrVerification) {
			jsonError(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Report the install to the hub (batched, best-effort): installs feed
	// the catalogue's counters and the storefront's "Install on my hive".
	s.reportSkinInstalls(base, []spoke.HeartbeatSkinReport{{
		ID: id, Version: rec.Version, Channel: rec.Channel,
	}}, nil)
	skinMarketplaceIndexCache.mu.Lock()
	skinMarketplaceIndexCache.fetchedAt = time.Time{}
	skinMarketplaceIndexCache.mu.Unlock()
	s.auditFromRequest(r, "skin_install", fmt.Sprintf("%s@%s digest=%s channel=%s tier=%s", id, rec.Version, shortHash(rec.Digest), rec.Channel, rec.Tier), "")
	jsonStatusResponse(w, http.StatusCreated, map[string]any{
		"installed": id + "@" + rec.Version,
		"digest":    rec.Digest,
		"verified":  true,
		"channel":   rec.Channel,
		"tier":      rec.Tier,
		"remixOf":   rec.RemixOf,
	})
}

// installVerifiedSkin is the one verified-install path shared by the owner
// route and the auto-update apply: verify, then store. meta carries the
// hub-reported channel, tier and signature from the download response.
func (s *Server) installVerifiedSkin(st *skinlib.Store, raw []byte, meta skinBundleMeta, by string) (skinlib.VersionRecord, error) {
	sk, err := skinlib.VerifyBundle(raw, meta.Signature, skinHubPublicKey())
	if err != nil {
		return skinlib.VersionRecord{}, err
	}
	return st.Install(sk, raw, meta.Signature, meta.Channel, meta.Tier, by, time.Now().UTC())
}

// skinBundleMeta is what the hub's bundle download response says about the
// bundle besides its bytes.
type skinBundleMeta struct {
	Signature string
	Channel   string
	Tier      string
}

// fetchHubSkinBundle downloads one signed bundle from the hub.
func (s *Server) fetchHubSkinBundle(ctx context.Context, base, owner, slug, version string) ([]byte, skinBundleMeta, int, error) {
	u := base + "/api/marketplace/skins/" + url.PathEscape(owner) + "/" + url.PathEscape(slug) + "/" + url.PathEscape(version) + "/bundle"
	req, err := s.hubRequest(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, skinBundleMeta{}, http.StatusInternalServerError, err
	}
	resp, err := skinHubHTTP.Do(req)
	if err != nil {
		return nil, skinBundleMeta{}, http.StatusBadGateway, fmt.Errorf("hub unreachable: %w", err)
	}
	defer closeHTTPBody(resp.Body)
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, skinMaxBody+1))
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(hubErrorMessage(body))
		if msg == "" {
			msg = resp.Status
		}
		code := http.StatusBadGateway
		switch resp.StatusCode {
		case http.StatusNotFound:
			code = http.StatusNotFound
		case http.StatusUnauthorized, http.StatusForbidden:
			code = http.StatusForbidden
		}
		return nil, skinBundleMeta{}, code, errors.New(msg)
	}
	if readErr != nil || len(body) > skinMaxBody {
		return nil, skinBundleMeta{}, http.StatusBadGateway, errors.New("hub bundle unreadable or too large")
	}
	return body, skinBundleMeta{
		Signature: resp.Header.Get(skinsig.SkinSigHeader),
		Channel:   resp.Header.Get(skinsig.SkinChannelHeader),
		Tier:      resp.Header.Get(skinsig.SkinTierHeader),
	}, http.StatusOK, nil
}

// reportSkinInstalls posts one batched install/active/apply report to the
// hub. Best-effort: a failure is logged, never surfaced as an install error.
// Reports also ride every heartbeat (HeartbeatSkinReport), so a lost post
// here is eventually counted anyway. A skins policy with report_usage off
// opts the hive out entirely (the same gate HeartbeatSkinReport applies):
// no install or apply report is posted, so the direct path cannot record
// skin ids and versions on the hub for an opted-out hive.
func (s *Server) reportSkinInstalls(base string, active []spoke.HeartbeatSkinReport, applies []spoke.HeartbeatSkinApply) {
	if base == "" || (len(active) == 0 && len(applies) == 0) {
		return
	}
	if s.deps != nil && s.deps.Config != nil && !s.deps.Config.Dashboard.Skins.ReportUsageEnabled() {
		return
	}
	installs := make([]skinInstallShim, 0, len(active))
	for _, a := range active {
		installs = append(installs, skinInstallShim{ID: a.ID, Version: a.Version})
	}
	appliesShim := make([]skinApplyShim, 0, len(applies))
	for _, a := range applies {
		appliesShim = append(appliesShim, skinApplyShim(a))
	}
	body, err := json.Marshal(map[string]any{
		"installs": installs,
		"active":   installs,
		"applies":  appliesShim,
	})
	if err != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), skinHubTimeout)
		defer cancel()
		req, err := s.hubRequest(ctx, http.MethodPost, base+"/api/marketplace/skins/installs", body)
		if err != nil {
			return
		}
		resp, err := skinHubHTTP.Do(req)
		if err != nil {
			if s.logger != nil {
				s.logger.Warn("skin marketplace: install report failed", "error", err)
			}
			return
		}
		closeHTTPBody(resp.Body)
	}()
}

// skinInstallShim and skinApplyShim are the wire shapes of the hub's
// /api/marketplace/skins/installs body.
type skinInstallShim struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

type skinApplyShim struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	Reason  string `json:"reason,omitempty"`
}

// --- publish ---

// handleSkinMarketplacePublish validates a skin document and posts it to the
// hub with the spoke's heartbeat credential. Owner; audited. The hub sets the
// digest and signs the bundle; the spoke relays the hub's answer verbatim.
func (s *Server) handleSkinMarketplacePublish(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	base, ok := s.requireSkinHub(w)
	if !ok {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, skinMaxBody+1))
	if err != nil || len(raw) > skinMaxBody {
		jsonError(w, "skin too large or unreadable", http.StatusRequestEntityTooLarge)
		return
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		jsonError(w, "not a skin document: "+err.Error(), http.StatusBadRequest)
		return
	}
	if sk.Digest == "" {
		digest, err := skin.Digest(&sk)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		sk.Digest = digest
		raw, err = skin.CanonicalBundle(&sk)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if err := skin.Validate(&sk); err != nil {
		jsonError(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), skinHubTimeout)
	defer cancel()
	req, err := s.hubRequest(ctx, http.MethodPost, base+"/api/marketplace/skins", raw)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	resp, err := skinHubHTTP.Do(req)
	if err != nil {
		jsonError(w, "hub unreachable: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer closeHTTPBody(resp.Body)
	body, _ := io.ReadAll(io.LimitReader(resp.Body, skinMaxBody))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		code := http.StatusBadGateway
		switch resp.StatusCode {
		case http.StatusConflict:
			code = http.StatusConflict
		case http.StatusUnauthorized, http.StatusForbidden:
			code = http.StatusForbidden
		case http.StatusUnprocessableEntity, http.StatusBadRequest:
			code = http.StatusUnprocessableEntity
		}
		jsonError(w, fmt.Sprintf("hub refused publish (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(hubErrorMessage(body))), code)
		return
	}
	skinMarketplaceIndexCache.mu.Lock()
	skinMarketplaceIndexCache.fetchedAt = time.Time{}
	skinMarketplaceIndexCache.mu.Unlock()
	s.auditFromRequest(r, "skin_publish", fmt.Sprintf("%s@%s to %s", sk.Metadata.ID, sk.Metadata.Version, base), "")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(body)
}

// --- rollback and pin ---

// handleSkinMarketplaceRollback re-applies the previous version of an
// installed skin and pins it, so auto-update cannot immediately undo the
// rollback. Owner; audited.
func (s *Server) handleSkinMarketplaceRollback(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	st := s.skinLibrary(w)
	if st == nil {
		return
	}
	id := r.PathValue("owner") + "/" + r.PathValue("slug")
	version, err := st.Rollback(id)
	if errors.Is(err, skinlib.ErrNotInstalled) {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		jsonError(w, err.Error(), http.StatusConflict)
		return
	}
	s.auditFromRequest(r, "skin_rollback", id+" -> "+version+" (pinned)", "")
	jsonResponse(w, map[string]any{"rolledBackTo": version, "pinned": true})
}

// handleSkinMarketplacePin pins or unpins a skin against auto-update.
// Owner; audited.
func (s *Server) handleSkinMarketplacePin(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	st := s.skinLibrary(w)
	if st == nil {
		return
	}
	var body struct {
		Pinned bool `json:"pinned"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	id := r.PathValue("owner") + "/" + r.PathValue("slug")
	if err := st.Pin(id, body.Pinned); errors.Is(err, skinlib.ErrNotInstalled) {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	} else if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "skin_pin", fmt.Sprintf("%s pinned=%v", id, body.Pinned), "")
	jsonResponse(w, map[string]any{"pinned": body.Pinned})
}

// --- heartbeat: report and auto-update ---

// skinMinTier is the effective minimum catalogue tier from the skins policy.
func (s *Server) skinMinTier() string {
	if s.deps == nil || s.deps.Config == nil {
		return config.SkinTierCommunity
	}
	return s.deps.Config.Dashboard.Skins.MinTierOrDefault()
}

// skinChannelDefault is the effective release channel from the skins policy.
func (s *Server) skinChannelDefault() string {
	if s.deps == nil || s.deps.Config == nil {
		return config.SkinChannelStable
	}
	return s.deps.Config.Dashboard.Skins.ChannelOrDefault()
}

// skinTierAllowed reports whether tier meets the skins policy's minimum tier.
// Higher is more trusted: built-in > featured > curated > community.
func (s *Server) skinTierAllowed(tier string) bool {
	rank := map[string]int{
		config.SkinTierBuiltin: 3, config.SkinTierFeatured: 2,
		config.SkinTierCurated: 1, config.SkinTierCommunity: 0,
	}
	return rank[tier] >= rank[s.skinMinTier()]
}

// HeartbeatSkinReport builds the installed-skin report for the heartbeat:
// every installed marketplace skin with its applied version and channel, plus
// the apply failures waiting to ride this beat. Reading the failures clears
// the queue, so each is reported once. A skins policy with report_usage
// off opts the hive out entirely: no installed-skin list (and so no
// skin_updates answers) and no apply reports ride the beat.
func (s *Server) HeartbeatSkinReport() ([]spoke.HeartbeatSkinReport, []spoke.HeartbeatSkinApply) {
	if s.deps == nil || s.deps.SkinLibrary == nil {
		return nil, nil
	}
	if s.deps.Config != nil && !s.deps.Config.Dashboard.Skins.ReportUsageEnabled() {
		return nil, nil
	}
	st := s.deps.SkinLibrary
	records := st.List()
	skins := make([]spoke.HeartbeatSkinReport, 0, len(records))
	for _, rec := range records {
		if rec.Selected == "" {
			continue
		}
		channel := ""
		for _, v := range rec.Versions {
			if v.Version == rec.Selected {
				channel = v.Channel
				break
			}
		}
		skins = append(skins, spoke.HeartbeatSkinReport{ID: rec.ID, Version: rec.Selected, Channel: channel})
	}
	failures := st.TakeApplyFailures()
	applies := make([]spoke.HeartbeatSkinApply, 0, len(failures))
	for _, f := range failures {
		applies = append(applies, spoke.HeartbeatSkinApply{ID: f.ID, Version: f.Version, OK: false, Reason: f.Reason})
	}
	return skins, applies
}

// ApplySkinUpdates is the skin_updates callback target: for every update of
// a skin this hive has installed, fetch the bundle from the hub, verify it
// and install it, subject to the auto-update policy (patch versions apply;
// minor and major wait for the owner) and the pin. Failures are queued as
// apply reports for the next heartbeat. Called off the beat loop.
func (s *Server) ApplySkinUpdates(ctx context.Context, updates []spoke.HeartbeatSkinUpdate) {
	if s.deps == nil || s.deps.SkinLibrary == nil || len(updates) == 0 {
		return
	}
	base := s.skinHubBase()
	if base == "" {
		return
	}
	st := s.deps.SkinLibrary
	var installed []spoke.HeartbeatSkinReport
	for _, u := range updates {
		rec, ok := st.Get(u.ID)
		if !ok || rec.Pinned {
			continue
		}
		if rec.Selected == u.Version {
			continue
		}
		if !s.skinAutoUpdateAllows(rec.Selected, u.Version) {
			continue
		}
		owner, slug, ok := strings.Cut(u.ID, "/")
		if !ok {
			continue
		}
		raw, meta, code, err := s.fetchHubSkinBundle(ctx, base, owner, slug, u.Version)
		if err != nil {
			st.RecordApplyFailure(u.ID, u.Version, fmt.Sprintf("fetch HTTP %d: %v", code, err), time.Now().UTC())
			continue
		}
		if meta.Channel == "" {
			meta.Channel = u.Channel
		}
		vr, err := s.installVerifiedSkin(st, raw, meta, "auto-update")
		if err != nil {
			st.RecordApplyFailure(u.ID, u.Version, err.Error(), time.Now().UTC())
			continue
		}
		installed = append(installed, spoke.HeartbeatSkinReport{ID: u.ID, Version: vr.Version, Channel: vr.Channel})
		if s.logger != nil {
			s.logger.Info("skin auto-updated", "id", u.ID, "version", vr.Version, "channel", u.Channel)
		}
	}
	if len(installed) > 0 {
		s.reportSkinInstalls(base, installed, nil)
		skinMarketplaceIndexCache.mu.Lock()
		skinMarketplaceIndexCache.fetchedAt = time.Time{}
		skinMarketplaceIndexCache.mu.Unlock()
	}
}

// skinAutoUpdateAllows reports whether the skins policy's auto_update permits
// moving from current to next: none never updates, patch allows same
// major.minor, minor allows same major; majors always ask the owner
// (RFC #22969 §12).
func (s *Server) skinAutoUpdateAllows(current, next string) bool {
	policy := config.SkinAutoUpdateNone
	if s.deps != nil && s.deps.Config != nil {
		policy = s.deps.Config.Dashboard.Skins.AutoUpdateOrDefault()
	}
	if policy == config.SkinAutoUpdateNone || skin.CompareVersions(current, next) >= 0 {
		return false
	}
	cMajor, cMinor, _ := skinVersionTriple(current)
	nMajor, nMinor, _ := skinVersionTriple(next)
	switch policy {
	case config.SkinAutoUpdatePatch:
		return cMajor == nMajor && cMinor == nMinor
	case config.SkinAutoUpdateMinor:
		return cMajor == nMajor
	default:
		return false
	}
}

// skinVersionTriple splits a version into major, minor and patch; malformed
// parts are -1, which never equals a well-formed counterpart.
func skinVersionTriple(v string) (int, int, int) {
	var out [3]int
	parts := strings.Split(strings.SplitN(v, "-", 2)[0], ".")
	if len(parts) != 3 {
		return -1, -1, -1
	}
	for i, p := range parts {
		n := 0
		for _, c := range p {
			if c < '0' || c > '9' {
				return -1, -1, -1
			}
			n = n*10 + int(c-'0')
		}
		out[i] = n
	}
	return out[0], out[1], out[2]
}
