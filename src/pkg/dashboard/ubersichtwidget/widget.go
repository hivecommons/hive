// Package ubersichtwidget serves the canonical Übersicht widget source
// (RFC #22969 S-51). The authoring copy lives at dashboard/ubersicht/ in the
// repository; this embedded copy is what the binary exports from, so a spoke
// can hand a ready widget file to its owner without a source checkout. A
// drift test fails when the two copies disagree, the same contract
// webassets/trackerrow keeps with its shared asset.
package ubersichtwidget

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
)

//go:embed hive-status.widget.jsx
var source string

// The focused widgets (RFC #22969 S-51 follow-up) are embedded too, so the
// source endpoint can hand any shipped widget its own latest file. Each is a
// byte-for-byte copy of its authoring file under dashboard/ubersicht/, which
// the drift test enforces.
//
//go:embed activity.widget.jsx
var activitySource string

//go:embed activity-detail.widget.jsx
var activityDetailSource string

//go:embed contributors.widget.jsx
var contributorsSource string

//go:embed cost.widget.jsx
var costSource string

//go:embed customers.widget.jsx
var customersSource string

//go:embed governor.widget.jsx
var governorSource string

// widgetSources maps the name a widget asks for (GET /api/widget/source/<name>,
// and the URL path segment the updater builds) to its embedded source. It is
// the closed allowlist: a name not in it is never served.
var widgetSources = map[string]string{
	"hive-status":     source,
	"activity":        activitySource,
	"activity-detail": activityDetailSource,
	"contributors":    contributorsSource,
	"cost":            costSource,
	"customers":       customersSource,
	"governor":        governorSource,
}

// versionMarkerRE matches the line the updater compares and the endpoint
// rewrites. The digest is computed over the source with this whole line
// removed, so the marker can carry the digest without the digest depending on
// itself, and re-rendering the line never changes the digest.
var versionMarkerRE = regexp.MustCompile(`(?m)^// hive-widget-version: .*$`)

// VersionMarkerPrefix is the literal the widget's updater greps for.
const VersionMarkerPrefix = "// hive-widget-version:"

// Digest returns the release digest of a named widget: the SHA-256 of its
// embedded source with the version-marker line removed. Empty name or an
// unknown name returns an empty digest.
func Digest(name string) string {
	src, ok := widgetSources[name]
	if !ok {
		return ""
	}
	sum := sha256.Sum256([]byte(versionMarkerRE.ReplaceAllString(src, "")))
	return hex.EncodeToString(sum[:])
}

// DigestLine is the marker line a widget carries, "// hive-widget-version:
// sha256:<hex>". The updater compares it with the X-Hive-Widget-Version
// response header.
func DigestLine(name string) string {
	d := Digest(name)
	if d == "" {
		return ""
	}
	return VersionMarkerPrefix + " sha256:" + d
}

// SourceFor returns a named widget's embedded source with its version marker
// rewritten to the current digest, and that digest. ok is false for the empty
// name and any name outside the shipped allowlist.
func SourceFor(name string) (src, digest string, ok bool) {
	raw, found := widgetSources[name]
	if !found {
		return "", "", false
	}
	digest = Digest(name)
	return versionMarkerRE.ReplaceAllString(raw, DigestLine(name)), digest, true
}

// Known reports whether name is a shipped widget. It is the endpoint's and the
// auth allowlist's name check.
func Known(name string) bool {
	_, ok := widgetSources[name]
	return ok
}

// Names returns the shipped widget names, sorted, for tests and docs.
func Names() []string {
	out := make([]string, 0, len(widgetSources))
	for name := range widgetSources {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// SkinModeFollow tracks the hive's current look; any other value is a pinned
// skin reference ("<owner>/<slug>[@version]").
const SkinModeFollow = "follow"

// DefaultPanels is the panel list the widget renders when the export does not
// narrow it (every panel, display order).
var DefaultPanels = []string{"governor", "agents", "repos"}

// Config is what the export bakes into the widget file.
type Config struct {
	// HiveURL is the origin the widget polls (scheme + host[:port]).
	HiveURL string
	// WidgetToken is the hive's read-only widget token; it authenticates
	// exactly the widget's read-only endpoints and is revocable from the
	// dashboard.
	WidgetToken string
	// SkinMode is SkinModeFollow or a pinned skin reference.
	SkinMode string
	// Panels narrows the rendered panels; empty means every panel.
	Panels []string
}

// Source returns the canonical widget source with the authoring placeholders
// in place (empty HIVE_URL, no token, follow mode, every panel).
func Source() string { return source }

var (
	hiveURLRE     = regexp.MustCompile(`(?m)^const HIVE_URL = ".*";$`)
	widgetTokenRE = regexp.MustCompile(`(?m)^const WIDGET_TOKEN = ".*";$`)
	skinModeRE    = regexp.MustCompile(`(?m)^const SKIN_MODE = ".*";$`)
	panelsRE      = regexp.MustCompile(`(?m)^const PANELS = \[.*\];$`)
)

func jsStringLiteral(value string) string {
	// A JSON string is a valid JavaScript string literal, and json.Marshal
	// escapes everything that could break out of one.
	out, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(out)
}

func jsArrayLiteral(values []string) string {
	out, err := json.Marshal(values)
	if err != nil {
		return "[]"
	}
	return string(out)
}

// Render returns the combined hive-status widget source with the export's
// configuration baked in: the hive origin, the widget token, the skin mode
// (follow or pinned) and the panel list. The substitution rewrites only the
// four configuration lines at the top of the file and refuses (error) when
// any of them (or the version marker line the updater compares) is missing,
// so a refactor of the widget header cannot silently ship a misconfigured
// export. The version marker is stamped with this build's release digest, the
// same value the source endpoint returns, so an installed widget does not
// rewrite itself immediately after export.
func Render(cfg Config) (string, error) {
	panels := cfg.Panels
	if len(panels) == 0 {
		panels = DefaultPanels
	}
	return bake(cfg, source, "hive-status", &panels)
}

// RenderNamed returns ONE shipped widget's source with the export's
// configuration baked in: the hive origin, the widget token and the skin mode.
// The focused widgets carry those three settings but no panel list (each
// renders its own panel), so unlike Render it never touches PANELS. An empty
// or unknown name is an error; callers that answer HTTP use Known first so a
// bad name becomes a 400 rather than a server error.
func RenderNamed(name string, cfg Config) (string, error) {
	raw, ok := widgetSources[name]
	if !ok {
		return "", fmt.Errorf("ubersichtwidget: unknown widget %q", name)
	}
	return bake(cfg, raw, name, nil)
}

// bake substitutes the export configuration into one widget source. A nil
// panels means the source has no PANELS line (the focused widgets); a non-nil
// slice requires and rewrites it (the combined hive-status widget).
func bake(cfg Config, raw, digestName string, panels *[]string) (string, error) {
	if cfg.HiveURL == "" {
		return "", fmt.Errorf("ubersichtwidget: HiveURL is required")
	}
	skinMode := cfg.SkinMode
	if skinMode == "" {
		skinMode = SkinModeFollow
	}
	type configLine struct {
		re   *regexp.Regexp
		line string
	}
	out := raw
	replacements := []configLine{
		{hiveURLRE, "const HIVE_URL = " + jsStringLiteral(cfg.HiveURL) + ";"},
		{widgetTokenRE, "const WIDGET_TOKEN = " + jsStringLiteral(cfg.WidgetToken) + ";"},
		{skinModeRE, "const SKIN_MODE = " + jsStringLiteral(skinMode) + ";"},
	}
	if panels != nil {
		replacements = append(replacements, configLine{panelsRE, "const PANELS = " + jsArrayLiteral(*panels) + ";"})
	}
	for _, r := range replacements {
		if !r.re.MatchString(out) {
			return "", fmt.Errorf("ubersichtwidget: configuration line for %s not found in the widget source", r.re.String())
		}
		out = r.re.ReplaceAllString(out, r.line)
	}
	// Stamp the exported file with the same release digest the source
	// endpoint serves, so an installed widget's updater compares equal to the
	// hive it was exported from and does not rewrite itself immediately.
	if !versionMarkerRE.MatchString(out) {
		return "", fmt.Errorf("ubersichtwidget: version marker line not found in the widget source")
	}
	out = versionMarkerRE.ReplaceAllString(out, DigestLine(digestName))
	return out, nil
}
