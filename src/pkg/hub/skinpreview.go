package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// Hub skin preview renderer (RFC #22969 S-36). /skins/preview serves a
// read-only fixture dashboard dressed in one skin, for the marketplace
// listing pages' iframes: every catalogue skin, every built-in, and — over
// POST — an arbitrary unsaved document (Skin Studio drafts). The page is
// presentation only: fixture data, no viewer data, no scripts, and a CSP
// that lets nothing load and lets only the hub itself and the storefront
// frame the result. Skins are re-validated before rendering whatever the
// store said at publish time, so a hand-edited bundle can never reach a
// browser through this route.
//
// The captured screenshots the listing pages show live beside the bundles
// in the catalogue (screens/<version>/<ff>-<mode>.webp under each skin),
// written by src/scripts/skin-preview-shots.mjs; this file serves them.

const (
	// skinPreviewDefaultSurface is the surface a preview shows when the
	// caller did not pick one and the skin declares none: the spoke
	// dashboard is the primary skinning surface.
	skinPreviewDefaultSurface = "spoke"
	// skinPreviewScreenNameRe is the filename grammar of a captured
	// screenshot: <form factor>-<mode>.webp, e.g. phone-dark.webp.
	skinPreviewScreenNameRe = `^[a-z0-9-]+-(light|dark)[.]webp$`
	// skinPreviewRateMax bounds POST previews (unsaved drafts) per viewer
	// per window; GETs are cheap cacheable renders of validated bundles.
	skinPreviewRateMax = 30
	// skinPreviewRateWindow is the sliding window POST previews are counted
	// in, matching the spoke's draft-preview cadence (RFC #22969 §6).
	skinPreviewRateWindow = time.Minute
)

// skinPreviewSurfaces and skinPreviewFormFactors mirror the values the skin
// document may declare (pkg/dashboard/skin); the preview answers 400 for
// anything else rather than silently rendering a made-up view.
var (
	skinPreviewSurfaces    = []string{"spoke", "hub", "contributor", "widget"}
	skinPreviewFormFactors = []string{"base", "phone", "tablet", "desktop", "wide", "tv"}
	skinPreviewModes       = []string{"light", "dark"}
	skinPreviewScreenRe    = regexp.MustCompile(skinPreviewScreenNameRe)
)

func (s *HubServer) registerSkinPreviewRoutes() {
	// More specific than the S-45 storefront redirect at /skins/{path...},
	// so the preview keeps its own namespace under /skins.
	s.mux.HandleFunc("GET /skins/preview/{owner}/{slug}/{version}", s.handleSkinPreview)
	s.mux.HandleFunc("GET /skins/preview/{owner}/{slug}/{version}/screen/{name}", s.handleSkinPreviewScreen)
	s.mux.HandleFunc("POST /skins/preview", s.handleSkinPreviewPost)
}

// skinPreviewRequest is one resolved preview view: the skin, the surface it
// dresses, the form factor and colour mode the fixture chrome renders, the
// compiled CSS, and the cache policy for the answer.
type skinPreviewRequest struct {
	skin      skin.Skin
	surface   string
	ff        string
	mode      string
	css       string
	immutable bool
	// unsaved marks the POST lane (a Skin Studio draft): rendered, never
	// stored, answered no-store.
	unsaved bool
}

// handleSkinPreview serves the fixture dashboard for one skin version.
// Built-ins (hive/<theme>) resolve through the shared skin package;
// everything else is a catalogue bundle. Yanked and hidden versions stay
// visible to hub admins only, like the bundle route.
func (s *HubServer) handleSkinPreview(w http.ResponseWriter, r *http.Request) {
	owner, slug, version := r.PathValue("owner"), r.PathValue("slug"), r.PathValue("version")
	sk, immutable, err := s.resolveSkinPreviewSkin(owner, slug, version, isHubAdmin(s.getRealAuthUser(r)))
	if err != nil {
		skinPreviewWriteError(w, err)
		return
	}
	view, err := s.newSkinPreviewView(sk, r.URL.Query(), immutable)
	if err != nil {
		skinPreviewWriteError(w, err)
		return
	}
	etag := skinPreviewETag(sk.Digest, view.surface, view.ff, view.mode)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		// Built-in CSS can change with a hub release, so revalidate.
		w.Header().Set("Cache-Control", "public, max-age=60, must-revalidate")
	}
	w.Header().Set("ETag", etag)
	skinPreviewSecurityHeaders(w)
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	s.writeSkinPreviewPage(w, view)
}

// handleSkinPreviewPost renders an arbitrary unsaved skin document — the
// Skin Studio draft lane. The document is validated, rendered and dropped:
// nothing is stored, and the answer is no-store. Rate-limited per viewer
// because unlike the GET lane nothing here was ever screened.
func (s *HubServer) handleSkinPreviewPost(w http.ResponseWriter, r *http.Request) {
	if reason := hubSkinPreviewRate.reserve(skinIPHash(r.RemoteAddr), time.Now().UTC()); reason != "" {
		writeJSONError(w, http.StatusTooManyRequests, "too many preview requests, "+reason)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, skin.MaxBundleBytes+1))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "read error")
		return
	}
	if len(raw) > skin.MaxBundleBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "skin document too large")
		return
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		writeJSONError(w, http.StatusBadRequest, "not a skin document: "+err.Error())
		return
	}
	if err := skin.Validate(&sk); err != nil {
		writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	view, err := s.newSkinPreviewView(sk, r.URL.Query(), false)
	if err != nil {
		skinPreviewWriteError(w, err)
		return
	}
	view.unsaved = true
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	skinPreviewSecurityHeaders(w)
	s.writeSkinPreviewPage(w, view)
}

// handleSkinPreviewScreen serves one captured screenshot from the
// catalogue's screens/ tree. Only marketplace skins have captured screens
// (built-ins are shot into the repo by the S-08 matrix); the name must
// match the <ff>-<mode>.webp grammar so the route can never be walked off
// the tree.
func (s *HubServer) handleSkinPreviewScreen(w http.ResponseWriter, r *http.Request) {
	owner, slug, version, name := r.PathValue("owner"), r.PathValue("slug"), r.PathValue("version"), r.PathValue("name")
	if !skinValidKey(owner, slug, version) || !skinPreviewScreenRe.MatchString(name) {
		writeJSONError(w, http.StatusNotFound, "skin not found")
		return
	}
	st := s.skinMarketplace()
	path := filepath.Join(st.root, owner, slug, "screens", version, name)
	data, err := os.ReadFile(path)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "skin not found")
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(data)
}

// resolveSkinPreviewSkin finds the skin a preview names. hive/<theme> is a
// built-in; anything else must be a published catalogue version.
func (s *HubServer) resolveSkinPreviewSkin(owner, slug, version string, admin bool) (skin.Skin, bool, error) {
	if owner == skin.BuiltinOwner {
		if version != skin.BuiltinVersion {
			return skin.Skin{}, false, errSkinPreviewNotFound
		}
		sk, ok := skin.Builtin(owner + "/" + slug + "@" + version)
		if !ok {
			return skin.Skin{}, false, errSkinPreviewNotFound
		}
		return sk, false, nil
	}
	if !skinValidKey(owner, slug, version) {
		return skin.Skin{}, false, errSkinPreviewBadRequest
	}
	raw, entry, err := s.skinMarketplace().Get(owner, slug, version)
	if err != nil {
		return skin.Skin{}, false, err
	}
	if (entry.Yanked || entry.Hidden) && !admin {
		return skin.Skin{}, false, errSkinPreviewNotFound
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		return skin.Skin{}, false, err
	}
	// Defense in depth: the store validated at publish, but this route
	// re-validates whatever is on disk before it reaches a browser.
	if err := skin.Validate(&sk); err != nil {
		return skin.Skin{}, false, err
	}
	return sk, true, nil
}

// errSkinPreviewNotFound, errSkinPreviewBadRequest and
// errSkinPreviewUnrenderable keep the preview's status codes stable for
// the API tests and docs.
var (
	errSkinPreviewNotFound     = errors.New("skin preview: skin not found")
	errSkinPreviewBadRequest   = errors.New("skin preview: unknown surface, form factor or mode")
	errSkinPreviewUnrenderable = errors.New("skin preview: the skin cannot be rendered")
)

func skinPreviewWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errSkinPreviewNotFound), errors.Is(err, errSkinNotFound):
		writeJSONError(w, http.StatusNotFound, "skin not found")
	case errors.Is(err, errSkinPreviewBadRequest), errors.Is(err, errSkinBadKey):
		writeJSONError(w, http.StatusBadRequest, errSkinPreviewBadRequest.Error())
	case errors.Is(err, errSkinReserved):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errSkinPreviewUnrenderable):
		writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		var ve *skin.ValidationError
		if errors.As(err, &ve) {
			writeJSONError(w, http.StatusUnprocessableEntity, ve.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	}
}

// newSkinPreviewView resolves the query parameters against the skin:
// surface defaults to the skin's own first declared surface, the mode
// defaults to the skin's native one, and an explicit value the skin does
// not cover is a 404-shaped error, not a silently wrong render.
func (s *HubServer) newSkinPreviewView(sk skin.Skin, q map[string][]string, immutable bool) (skinPreviewRequest, error) {
	surface := firstQueryParam(q, "surface")
	if surface == "" {
		surface = skinPreviewDefaultSurfaceFor(sk)
	}
	if !skinPreviewContains(skinPreviewSurfaces, surface) {
		return skinPreviewRequest{}, errSkinPreviewBadRequest
	}
	if !sk.HasSurface(surface) {
		return skinPreviewRequest{}, errSkinPreviewNotFound
	}
	ff := firstQueryParam(q, "ff")
	if ff == "" {
		ff = "base"
	}
	if !skinPreviewContains(skinPreviewFormFactors, ff) {
		return skinPreviewRequest{}, errSkinPreviewBadRequest
	}
	mode := firstQueryParam(q, "mode")
	if mode == "" {
		th, err := skin.ResolvedTheme(sk)
		if err != nil {
			return skinPreviewRequest{}, err
		}
		if th.Dark {
			mode = "dark"
		} else {
			mode = "light"
		}
	}
	if !skinPreviewContains(skinPreviewModes, mode) {
		return skinPreviewRequest{}, errSkinPreviewBadRequest
	}
	// Compile here, before any header is written, so a skin that cannot
	// render (a document with no usable theme) answers 422 instead of a
	// half-answered 500. The compile is the same one /api/skin.css uses.
	css, err := skin.CSS(sk)
	if err != nil {
		return skinPreviewRequest{}, fmt.Errorf("%w: %v", errSkinPreviewUnrenderable, err)
	}
	return skinPreviewRequest{skin: sk, surface: surface, ff: ff, mode: mode, css: css, immutable: immutable}, nil
}

// skinPreviewDefaultSurfaceFor picks the surface a preview shows when the
// caller did not choose: the first one the skin declares, else the spoke.
func skinPreviewDefaultSurfaceFor(sk skin.Skin) string {
	if len(sk.Metadata.Surfaces) > 0 {
		return sk.Metadata.Surfaces[0]
	}
	return skinPreviewDefaultSurface
}

func skinPreviewContains(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

func firstQueryParam(q map[string][]string, key string) string {
	if vs, ok := q[key]; ok && len(vs) > 0 {
		return strings.TrimSpace(vs[0])
	}
	return ""
}

// skinPreviewETag derives a strong ETag from the skin digest and the view
// parameters, so a different form factor or mode revalidates separately.
func skinPreviewETag(digest, surface, ff, mode string) string {
	sum := sha256.Sum256([]byte(digest + "\x00" + surface + "\x00" + ff + "\x00" + mode))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// skinPreviewSecurityHeaders locks the preview page down: nothing may
// load, no form may submit, and only the hub itself and the storefront may
// frame it (the whole point of the route).
func skinPreviewSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self' "+skinStorefrontOrigin())
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// --- rendering ---

// skinPreviewPageData feeds skinPreviewPageTemplate. Every text field is
// escaped by html/template; SkinCSS is the compiled, sanitized stylesheet
// (the theme pipeline strips <, > and </style, so it cannot leave the
// style element).
type skinPreviewPageData struct {
	Name    string
	Ref     string
	Surface string
	FF      string
	Mode    string
	Light   bool
	Unsaved bool
	SkinCSS template.CSS
	Author  string
}

// writeSkinPreviewPage renders the fixture dashboard from the view's
// compiled CSS, so what the preview shows is what an install serves.
func (s *HubServer) writeSkinPreviewPage(w http.ResponseWriter, view skinPreviewRequest) {
	data := skinPreviewPageData{
		Name:    view.skin.Metadata.Name,
		Ref:     view.skin.Metadata.ID + "@" + view.skin.Metadata.Version,
		Surface: view.surface,
		FF:      view.ff,
		Mode:    view.mode,
		Light:   view.mode == "light",
		Unsaved: view.unsaved,
		SkinCSS: template.CSS(view.css),
		Author:  view.skin.Metadata.Author,
	}
	if err := skinPreviewPageTemplate.Execute(w, data); err != nil && s.logger != nil {
		s.logger.Warn("skin preview: render failed", "error", err)
	}
}

// skinPreviewPageTemplate is the fixture dashboard: one page, four surface
// blocks (the requested one shows), ADR-0018 token consumers only — the
// skin's own compiled CSS in the first style element supplies every
// colour and font, and the second element is layout-only fixture chrome
// that never sets a colour.
var skinPreviewPageTemplate = template.Must(template.New("skin-preview").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hive skin preview — {{.Name}}</title>
<style>{{.SkinCSS}}</style>
<style>
.fx-body{margin:0;min-height:100vh;background:var(--bg,#111);color:var(--text,#eee);font-family:var(--font-ui,ui-sans-serif,system-ui);display:flex;flex-direction:column;color-scheme:dark;}
.fx-body.light-mode{color-scheme:light;}
.fx-skip{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0);}
.fx-topbar{display:flex;align-items:center;gap:12px;padding:10px 16px;background:var(--surface-1,var(--panel));border-bottom:1px solid var(--line-subtle,var(--line));}
.fx-brand{font-weight:700;color:var(--accent,var(--brand));letter-spacing:.02em;}
.fx-chip{font-size:.72rem;padding:2px 10px;border:1px solid var(--line-subtle,var(--line));border-radius:999px;color:var(--text-muted,var(--muted));}
.fx-search{flex:1;max-width:280px;height:26px;border:1px solid var(--line-subtle,var(--line));border-radius:8px;background:var(--surface-0,var(--bg));}
.fx-avatar{width:26px;height:26px;border-radius:50%;background:var(--accent,var(--brand));opacity:.85;margin-left:auto;}
.fx-main{flex:1;width:100%;max-width:1080px;margin:0 auto;padding:20px 16px 40px;display:flex;flex-direction:column;gap:18px;}
.fx-section{background:var(--surface-2,var(--card-bg));border:1px solid var(--line-subtle,var(--line));border-radius:12px;padding:16px;display:flex;flex-direction:column;gap:12px;}
.fx-section h2{margin:0;font-size:1rem;color:var(--text,var(--fg));}
.fx-tiles{display:grid;grid-template-columns:repeat(4,1fr);gap:10px;}
.fx-tile{background:var(--surface-1,var(--panel));border:1px solid var(--line-subtle,var(--line));border-radius:10px;padding:10px 12px;display:flex;flex-direction:column;gap:4px;}
.fx-tile-n{font-size:1.3rem;font-weight:700;font-variant-numeric:tabular-nums;color:var(--text,var(--fg));}
.fx-tile-label{font-size:.68rem;text-transform:uppercase;letter-spacing:.05em;color:var(--text-muted,var(--muted));}
.fx-tile.ok .fx-tile-n{color:var(--status-ok,var(--green));}
.fx-tile.warn .fx-tile-n{color:var(--status-warn,var(--amber));}
.fx-bars{display:flex;align-items:flex-end;gap:6px;height:90px;}
.fx-bars i{flex:1;background:var(--accent,var(--brand));border-radius:3px 3px 0 0;opacity:.9;}
.fx-bars i:nth-child(1){height:35%;}.fx-bars i:nth-child(2){height:55%;}.fx-bars i:nth-child(3){height:42%;}.fx-bars i:nth-child(4){height:70%;}.fx-bars i:nth-child(5){height:58%;}.fx-bars i:nth-child(6){height:82%;}.fx-bars i:nth-child(7){height:64%;}.fx-bars i:nth-child(8){height:90%;}.fx-bars i:nth-child(9){height:48%;}.fx-bars i:nth-child(10){height:66%;}.fx-bars i:nth-child(11){height:38%;}.fx-bars i:nth-child(12){height:74%;}
.fx-table{width:100%;border-collapse:collapse;font-size:.85rem;}
.fx-table th{text-align:left;font-size:.68rem;text-transform:uppercase;letter-spacing:.05em;color:var(--text-muted,var(--muted));padding:4px 8px;border-bottom:1px solid var(--line-subtle,var(--line));}
.fx-table td{padding:7px 8px;border-bottom:1px solid var(--line-subtle,var(--line));color:var(--text,var(--fg));}
.fx-pill{font-size:.68rem;font-weight:700;padding:2px 9px;border-radius:999px;border:1px solid var(--status-ok,var(--green));color:var(--status-ok,var(--green));}
.fx-pill.warn{border-color:var(--status-warn,var(--amber));color:var(--status-warn,var(--amber));}
.fx-pill.err{border-color:var(--status-error,var(--red));color:var(--status-error,var(--red));}
.fx-feed{margin:0;padding:0;list-style:none;display:flex;flex-direction:column;gap:8px;font-size:.85rem;}
.fx-feed li{display:flex;gap:10px;align-items:baseline;color:var(--text,var(--fg));}
.fx-feed time{font-family:var(--font-mono,monospace);font-size:.72rem;color:var(--text-muted,var(--muted));}
.fx-hives{display:grid;grid-template-columns:repeat(3,1fr);gap:10px;}
.fx-hive{background:var(--surface-1,var(--panel));border:1px solid var(--line-subtle,var(--line));border-radius:10px;padding:12px;display:flex;flex-direction:column;gap:6px;}
.fx-hive-name{font-weight:700;color:var(--text,var(--fg));}
.fx-profile{display:flex;gap:14px;align-items:center;}
.fx-profile-avatar{width:48px;height:48px;border-radius:50%;background:var(--accent,var(--brand));opacity:.85;}
.fx-widget{max-width:360px;}
.fx-foot{padding:10px 16px;border-top:1px solid var(--line-subtle,var(--line));font-size:.72rem;color:var(--text-muted,var(--muted));font-family:var(--font-mono,monospace);}
.fx-spoke,.fx-hub,.fx-contributor,.fx-widget{display:none;}
body[data-surface="spoke"] .fx-spoke{display:flex;flex-direction:column;gap:18px;}
body[data-surface="hub"] .fx-hub{display:flex;flex-direction:column;gap:18px;}
body[data-surface="contributor"] .fx-contributor{display:flex;flex-direction:column;gap:18px;}
body[data-surface="widget"] .fx-widget{display:flex;flex-direction:column;gap:12px;}
body[data-ff="phone"] .fx-tiles{grid-template-columns:repeat(2,1fr);}
body[data-ff="phone"] .fx-hives{grid-template-columns:1fr;}
body[data-ff="phone"] .fx-main{padding:12px 10px 32px;}
body[data-ff="tablet"] .fx-tiles{grid-template-columns:repeat(2,1fr);}
body[data-ff="tablet"] .fx-hives{grid-template-columns:repeat(2,1fr);}
body[data-ff="tv"]{font-size:1.6rem;}
body[data-ff="tv"] .fx-main{max-width:1600px;}
body[data-ff="tv"] .fx-tiles{grid-template-columns:repeat(4,1fr);}
</style>
</head>
<body class="fx-body{{if .Light}} light-mode{{end}}" data-surface="{{.Surface}}" data-ff="{{.FF}}">
<p class="fx-skip">Fixture preview of {{.Ref}} — sample data only.</p>
<header class="fx-topbar">
  <span class="fx-brand">&#9670; Hive</span>
  <span class="fx-chip">{{.Surface}}</span>
  <span class="fx-chip">{{.FF}}</span>
  <span class="fx-search" aria-hidden="true"></span>
  <span class="fx-avatar" aria-hidden="true"></span>
</header>
<main class="fx-main">
  <div class="fx-spoke">
    <section class="fx-section">
      <h2>Overview</h2>
      <div class="fx-tiles">
        <div class="fx-tile"><span class="fx-tile-n">12</span><span class="fx-tile-label">agents</span></div>
        <div class="fx-tile"><span class="fx-tile-n">148</span><span class="fx-tile-label">prs merged</span></div>
        <div class="fx-tile ok"><span class="fx-tile-n">76%</span><span class="fx-tile-label">first-try ci</span></div>
        <div class="fx-tile warn"><span class="fx-tile-n">$412</span><span class="fx-tile-label">est. cost</span></div>
      </div>
    </section>
    <section class="fx-section">
      <h2>PR throughput</h2>
      <div class="fx-bars" aria-hidden="true"><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i><i></i></div>
    </section>
    <section class="fx-section">
      <h2>Agents</h2>
      <table class="fx-table">
        <tr><th>agent</th><th>model</th><th>state</th></tr>
        <tr><td>scout</td><td>glm-5.3</td><td><span class="fx-pill">running</span></td></tr>
        <tr><td>reviewer</td><td>glm-5.3</td><td><span class="fx-pill warn">waiting</span></td></tr>
        <tr><td>fixer</td><td>haiku</td><td><span class="fx-pill err">failed</span></td></tr>
      </table>
    </section>
    <section class="fx-section">
      <h2>Activity</h2>
      <ul class="fx-feed">
        <li><time>09:41</time> merged #2312 &ldquo;skins: local library&rdquo;</li>
        <li><time>09:12</time> review requested on #2315</li>
        <li><time>08:57</time> ci green on #2309</li>
      </ul>
    </section>
  </div>
  <div class="fx-hub">
    <section class="fx-section">
      <h2>My Hives</h2>
      <div class="fx-hives">
        <div class="fx-hive"><span class="fx-hive-name">production</span><span class="fx-pill">online</span></div>
        <div class="fx-hive"><span class="fx-hive-name">staging</span><span class="fx-pill warn">drifting</span></div>
        <div class="fx-hive"><span class="fx-hive-name">playground</span><span class="fx-pill">online</span></div>
      </div>
    </section>
  </div>
  <div class="fx-contributor">
    <section class="fx-section">
      <div class="fx-profile">
        <span class="fx-profile-avatar" aria-hidden="true"></span>
        <div><h2>contributor</h2><p>148 merged &middot; 12 repos &middot; level 5</p></div>
      </div>
      <div class="fx-tiles">
        <div class="fx-tile"><span class="fx-tile-n">148</span><span class="fx-tile-label">merged</span></div>
        <div class="fx-tile ok"><span class="fx-tile-n">92%</span><span class="fx-tile-label">ci pass</span></div>
      </div>
    </section>
  </div>
  <div class="fx-widget">
    <section class="fx-section fx-widget-card">
      <h2>Fleet</h2>
      <div class="fx-tiles">
        <div class="fx-tile"><span class="fx-tile-n">3</span><span class="fx-tile-label">hives</span></div>
        <div class="fx-tile ok"><span class="fx-tile-n">2</span><span class="fx-tile-label">healthy</span></div>
      </div>
    </section>
  </div>
</main>
<footer class="fx-foot">{{if .Unsaved}}unsaved draft &middot; {{end}}fixture preview &middot; {{.Ref}}{{if .Author}} &middot; {{.Author}}{{end}} &middot; surface {{.Surface}} &middot; {{.FF}} &middot; {{.Mode}} &middot; sample data only</footer>
</body>
</html>
`))

// --- POST rate limiting ---

// skinPreviewRateLimiter is the feedback limiter's shape: a sliding window
// per viewer key (the hashed remote address — raw IPs are never stored).
type skinPreviewRateLimiter struct {
	mu   sync.Mutex
	seen map[string][]time.Time
}

var hubSkinPreviewRate skinPreviewRateLimiter

// reserve records a POST preview from key and reports why it was refused,
// or "" when allowed.
func (l *skinPreviewRateLimiter) reserve(key string, now time.Time) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string][]time.Time{}
	}
	window := skinPreviewRateWindow
	cutoff := now.Add(-window)
	kept := l.seen[key][:0]
	for _, t := range l.seen[key] {
		if !t.Before(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.seen, key)
	} else {
		l.seen[key] = kept
	}
	if len(kept) >= skinPreviewRateMax {
		return "try again in at most a minute"
	}
	l.seen[key] = append(l.seen[key], now)
	return ""
}
