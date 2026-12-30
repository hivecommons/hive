package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/dashboard/theme"
	skinsig "github.com/hivecommons/hive/pkg/spoke"
)

// Widget feel metrics (RFC #22969 §2 corners mapping, middle step of each
// range) as the flat values a desktop widget styles itself with.
const (
	widgetRadiusSharp = 2
	widgetRadiusSoft  = 6
	widgetRadiusRound = 12
)

// Übersicht widget surface (RFC #22969 S-51): GET /api/widget/skin serves the
// resolved palette, fonts, feel metrics and panel list a desktop widget
// renders from, instead of the hard-coded colours hive-status.widget.jsx
// carried. The response is presentation only — the same values /api/theme.css
// writes as tokens — so the widget token (or a normal session) may read it.

// widgetTargetUbersicht is the macOS Übersicht widget, the default target.
const widgetTargetUbersicht = "ubersicht"

// The Linux desktop widget targets (#23679): KDE Plasma and GNOME Shell get
// the same palette, fonts and feel metrics as the macOS widget.
const (
	widgetTargetKDE   = "kde"
	widgetTargetGNOME = "gnome"
)

// widgetTargets is the set of targets the skin endpoint answers for.
var widgetTargets = map[string]bool{
	widgetTargetUbersicht: true,
	widgetTargetKDE:       true,
	widgetTargetGNOME:     true,
}

// widgetSkinDevice is the device scope a desktop widget follows. Every widget
// target draws on a desktop, so a widget that follows the hive resolves the
// desktop form factor's selection.
const widgetSkinDevice = "desktop"

// skinDigestHeader carries the digest of the look a widget follows on every
// widget read response, so a widget can tell its cached palette is stale
// without re-reading the palette endpoint. A header (not a body field) keeps
// the per-panel wire shapes unchanged and cannot collide with a panel's own
// keys.
const skinDigestHeader = skinsig.SkinDigestHeader

// widgetPanels lists the panels the widget renders, in display order: the
// governor readouts (mode gauge, MTTR, budget), the agent cards and the repo
// chips. A skin's widget layout (when the format grows one) or ?panels=
// trims this set; per-panel widget exports (api_widget_export.go) name them
// one by one.
var widgetPanels = []string{"governor", "agents", "repos"}

// widgetPanelCharts is the chart kind per chart-bearing panel. The widget
// carries no charts yet; the map stays in the response so a skin that picks
// chart kinds (RFC #22969 §5 widget surface) has somewhere to land.
var widgetPanelCharts = map[string]string{}

// widgetSkinResponse is the wire shape of /api/widget/skin. The palette maps
// are flat colour strings, not token names, so a widget outside the browser
// (Übersicht's webview) can inline them without a stylesheet.
type widgetSkinResponse struct {
	Target  string            `json:"target"`
	Skin    string            `json:"skin"`
	Digest  string            `json:"digest,omitempty"`
	Dark    map[string]string `json:"dark"`
	Light   map[string]string `json:"light"`
	Fonts   map[string]string `json:"fonts"`
	Radius  int               `json:"radius"`
	Density string            `json:"density"`
	Panels  []string          `json:"panels"`
	Charts  map[string]string `json:"charts"`
}

// handleWidgetSkin serves the resolved widget palette for ?target=ubersicht
// (the default), kde or gnome.
// With no ?skin= it resolves the look the caller's effective selection names
// (widgetSkinSelection documents the order), so a widget that follows the
// dashboard tracks the owner's choice; ?skin=<ref> pins one look (the export
// flow bakes a pin into the widget file). The widget token admits this path in
// authenticate; a session works too. A widget with no credentials gets the
// dashboard's 401 and keeps its offline palette — the plain fallback.
func (s *Server) handleWidgetSkin(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("target"))
	if target == "" {
		target = widgetTargetUbersicht
	}
	if !widgetTargets[target] {
		jsonError(w, "unknown widget target "+target, http.StatusBadRequest)
		return
	}
	ref := strings.TrimSpace(r.URL.Query().Get("skin"))
	sk, id, err := s.resolveWidgetSkinForRequest(r, ref)
	if err != nil {
		status := http.StatusInternalServerError
		var unknown errUnknownSkin
		if errors.As(err, &unknown) {
			status = http.StatusNotFound
		}
		jsonError(w, err.Error(), status)
		return
	}
	th, err := skin.ResolvedTheme(sk)
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	panels, err := widgetPanelsForQuery(r.URL.Query().Get("panels"))
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	resp := widgetSkinResponse{
		Target:  target,
		Skin:    id,
		Digest:  sk.Digest,
		Dark:    widgetPalette(theme.ModeTokens(th, false)),
		Light:   widgetPalette(theme.ModeTokens(th, true)),
		Fonts:   widgetFonts(th),
		Radius:  widgetSkinRadius(sk),
		Density: widgetSkinDensity(sk),
		Panels:  panels,
		Charts:  widgetPanelCharts,
	}
	// The same digest a following widget compares against its cached palette.
	if sk.Digest != "" {
		w.Header().Set(skinDigestHeader, sk.Digest)
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, resp)
}

// resolveWidgetSkinForRequest resolves the skin a request follows: an explicit
// ?skin= ref, else the caller's effective selection (widgetSkinSelection),
// else the hive default.
func (s *Server) resolveWidgetSkinForRequest(r *http.Request, ref string) (skin.Skin, string, error) {
	if ref == "" {
		ref = s.widgetSkinSelection(r)
	}
	return s.resolveWidgetSkin(ref)
}

// widgetSkinSelection is the skin id the request's viewer/device selection
// names, or "" when nothing is selected (the caller then uses the hive
// default). A hive with no skins configured, or a selection naming a deleted
// skin, also reads as "".
//
// This is the widget skin resolution order (RFC #22969 S-51). A widget that
// follows the hive (SKIN_MODE=follow, the default) must render the SAME look
// the owner sees in the dashboard after a quick skin pick, so this is the
// dashboard's own order (config.DashboardSkinsConfig.Resolve), not the
// hive-wide default alone:
//
//  1. person  — dashboard.skins.by_user[<viewer>]
//  2. device  — dashboard.skins.by_device["desktop"]
//  3. hive    — dashboard.skins.selection. With
//     dashboard.skins.viewer_choice = false the hive pins every viewer to
//     this selection and steps 1 and 2 are skipped, the dashboard's own rule.
//  4. default — the hive default: dashboard.skin, else the dashboard.theme
//     mapping (local/overrides for a customised theme, hive/<theme>
//     otherwise). That is config.DashboardSkinRef, the look /api/skin.css
//     serves when nothing is selected; it is what resolveWidgetSkin("")
//     returns when this function reports no selection.
//
// Step 1 is the one the theme menu's quick picker writes (js/skins.js
// choose(), scope "person"), which is why a widget that used to resolve only
// the default kept the old look after a quick pick.
func (s *Server) widgetSkinSelection(r *http.Request) string {
	cfg, ok := s.skinsConfig()
	if !ok {
		return ""
	}
	id, _ := cfg.Resolve(s.widgetSkinViewer(r), widgetSkinDevice)
	return id
}

// widgetSkinViewer names the person whose selection a widget follows: the
// minting owner for a widget token or Linux widget key, else the signed-in
// viewer (requestUser, "local" on an unproxied hive).
//
// A widget token carries the read-only actor identity, not a person; the
// record's CreatedBy is the owner whose dashboard the widget sits beside. The
// credential stays read-only — this only decides which stored selection to
// read, so the widget shows the look that owner sees.
func (s *Server) widgetSkinViewer(r *http.Request) string {
	user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	switch {
	case user == widgetTokenActor:
		rec, err := loadWidgetTokenRecord()
		if err != nil || rec == nil {
			return ""
		}
		return strings.TrimSpace(rec.CreatedBy)
	case strings.HasPrefix(user, widgetKeyActorPrefix):
		if file, err := loadWidgetKeys(); err == nil {
			if rec, ok := file.Keys[strings.TrimPrefix(user, widgetKeyActorPrefix)]; ok {
				return strings.TrimSpace(rec.CreatedBy)
			}
		}
		return ""
	}
	return strings.TrimSpace(requestUser(r))
}

// widgetSkinDigest is the digest of the look a widget following the hive
// renders, for the X-Hive-Skin-Digest response header. Empty when the skin
// cannot be resolved (the caller then omits the header, and the widget falls
// back to its time-based refresh).
//
// Resolution is in-process (config maps plus a built-in's canonical digest,
// and the widget credential's small record file), with no network call, so it
// is cheap enough for the widget poll cadence.
func (s *Server) widgetSkinDigest(r *http.Request) string {
	sk, _, err := s.resolveWidgetSkinForRequest(r, "")
	if err != nil {
		return ""
	}
	return sk.Digest
}

// setWidgetSkinDigest publishes the followed skin's digest on a widget read
// response so a widget can detect a changed look without polling the palette
// endpoint itself.
func (s *Server) setWidgetSkinDigest(w http.ResponseWriter, r *http.Request) {
	if digest := s.widgetSkinDigest(r); digest != "" {
		w.Header().Set(skinDigestHeader, digest)
	}
}

// resolveWidgetSkin resolves a widget skin reference to the skin document and
// its id@version label. An empty ref resolves the hive's default look —
// local/overrides when the owner customised the theme, the built-in
// hive/<theme> otherwise — exactly the way the skin CSS endpoint does.
func (s *Server) resolveWidgetSkin(ref string) (skin.Skin, string, error) {
	if ref == "" {
		ref = s.defaultSkinID()
	}
	if ref == localOverridesSkinID {
		th, err := s.currentDashboardTheme()
		if err != nil {
			return skin.Skin{}, "", err
		}
		sk, err := skin.FromTheme(th)
		if err != nil {
			return skin.Skin{}, "", err
		}
		// The operator palette keeps its own name; the wrapped theme id is
		// an implementation detail of the digest.
		return sk, localOverridesSkinID, nil
	}
	if sk, ok := skin.Builtin(ref); ok {
		return sk, sk.Metadata.ID + "@" + sk.Metadata.Version, nil
	}
	// A saved document (Skin Studio, dashboard.skins.documents) is what a
	// person's own pick usually names, so it resolves before the shared
	// library store. A saved document that no longer validates falls through
	// to the default, the same fallback GET /api/skins reports.
	if doc, ok := s.savedSkinDoc(ref); ok && skin.Validate(&doc) == nil {
		if doc.Digest == "" {
			if digest, err := skin.Digest(&doc); err == nil {
				doc.Digest = digest
			}
		}
		return doc, doc.Metadata.ID + "@" + doc.Metadata.Version, nil
	}
	if sk, ok, err := s.skins().Get(ref); err == nil && ok {
		return sk, sk.Metadata.ID + "@" + sk.Metadata.Version, nil
	}
	return skin.Skin{}, "", errUnknownSkin{ref: ref}
}

// savedSkinDoc returns the saved skin document with id ref, if any.
func (s *Server) savedSkinDoc(ref string) (skin.Skin, bool) {
	cfg, ok := s.skinsConfig()
	if !ok {
		return skin.Skin{}, false
	}
	doc, found := cfg.Document(ref)
	if !found || doc == nil {
		return skin.Skin{}, false
	}
	return *doc, true
}

// widgetPaletteKeys maps the widget's palette slots onto the ADR-0018 tokens
// the theme layer resolves for each mode.
var widgetPaletteKeys = map[string]string{
	"background": "--surface-0",
	"surface":    "--surface-2",
	"text":       "--text",
	"muted":      "--text-muted",
	"border":     "--line-subtle",
	"ok":         "--status-ok",
	"warn":       "--status-warn",
	"error":      "--status-error",
	"info":       "--status-info",
	"accent":     "--brand",
}

// widgetPalette extracts the widget's colour slots from one mode's resolved
// token map. Values that are not literal colours (a var() chain, a gradient)
// fall back to the plain default so the widget never renders an empty slot.
func widgetPalette(tokens map[string]string) map[string]string {
	fallback := plainWidgetPalette()
	out := make(map[string]string, len(widgetPaletteKeys))
	for slot, token := range widgetPaletteKeys {
		value := strings.TrimSpace(tokens[token])
		if value == "" || strings.Contains(value, "var(") {
			value = fallback[slot]
		}
		out[slot] = value
	}
	return out
}

// plainWidgetPalette is the widget's own neutral dark palette, used when a
// token cannot resolve and as the offline fallback baked into the widget
// file. It mirrors the hard-coded colours hive-status.widget.jsx shipped
// before skins existed.
func plainWidgetPalette() map[string]string {
	return map[string]string{
		"background": "rgba(15, 15, 25, 0.88)",
		"surface":    "rgba(255,255,255,0.04)",
		"text":       "#e2e8f0",
		"muted":      "#8b949e",
		"border":     "rgba(255,255,255,0.08)",
		"ok":         "#3fb950",
		"warn":       "#d29922",
		"error":      "#f85149",
		"info":       "#58a6ff",
		"accent":     "#39d2c0",
	}
}

// widgetFonts returns the theme's font stacks with plain defaults for a
// theme that does not set them.
func widgetFonts(th theme.Theme) map[string]string {
	ui := strings.TrimSpace(th.Fonts.UI)
	mono := strings.TrimSpace(th.Fonts.Mono)
	if ui == "" {
		ui = "system-ui, sans-serif"
	}
	if mono == "" {
		mono = "'SF Mono', 'JetBrains Mono', monospace"
	}
	return map[string]string{"ui": ui, "mono": mono}
}

// widgetSkinRadius maps a skin's feel corners onto the middle radius of the
// RFC feel mapping (sharp 2, soft 6, round 12 px). Theme-wrapped built-ins
// carry no feel block and read as soft, the value the widget shipped with.
func widgetSkinRadius(sk skin.Skin) int {
	if sk.Spec.Feel == nil {
		return widgetRadiusSoft
	}
	switch strings.TrimSpace(sk.Spec.Feel.Corners) {
	case "sharp":
		return widgetRadiusSharp
	case "round":
		return widgetRadiusRound
	default:
		return widgetRadiusSoft
	}
}

// widgetSkinDensity is the feel density (compact, cozy, roomy) with a cozy
// default for theme-wrapped built-ins that carry no feel block.
func widgetSkinDensity(sk skin.Skin) string {
	if sk.Spec.Feel != nil && strings.TrimSpace(sk.Spec.Feel.Density) != "" {
		return strings.TrimSpace(sk.Spec.Feel.Density)
	}
	return "cozy"
}

// widgetPanelsForQuery trims the panel list to the ?panels= subset (comma
// separated, order preserved). An empty query keeps the full set.
func widgetPanelsForQuery(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return append([]string(nil), widgetPanels...), nil
	}
	allowed := map[string]bool{}
	for _, p := range widgetPanels {
		allowed[p] = true
	}
	var out []string
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !allowed[name] {
			return nil, fmt.Errorf("unknown widget panel %q", name)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("panels selects no known widget panel")
	}
	return out, nil
}
