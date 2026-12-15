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
	"runtime/debug"
	"sort"
	"strconv"
	"time"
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

// builtAtMarkerRE matches the installed-build line. It is rewritten by the
// endpoint and the export to the running binary's build time, and stripped
// from the digest for the same reason as the version marker: the value
// changes with every build while the widget source may not, so it must not
// move the digest.
var builtAtMarkerRE = regexp.MustCompile(`(?m)^const WIDGET_BUILT_AT = [0-9]+;$`)

// BuiltAtMarkerPrefix is the literal the widget's updater greps for.
const BuiltAtMarkerPrefix = "const WIDGET_BUILT_AT = "

// buildTimeStamp is the source build time in unix seconds, stamped by the
// release build with
//
//	-ldflags "-X github.com/hivecommons/hive/pkg/dashboard/ubersichtwidget.buildTimeStamp=<unix>"
//
// where <unix> is the source commit time (`git log -1 --format=%ct`). The
// image builds compile outside a git checkout (source in /src, `.git` only
// copied to /repo), so Go's own vcs.time is unavailable there; this ldflag is
// the source of truth for a shipped image. A plain `go build` in a checkout
// leaves it empty and detectBuildTimeUnix falls back to vcs.time.
var buildTimeStamp = ""

// buildTimeUnix is the running binary's build time in unix seconds. Source of
// truth, in order: the release build's buildTimeStamp ldflag (the source
// commit time), else Go's embedded `vcs.time` build setting (the same
// committer timestamp, for a checkout build). Both are stable across restarts
// for one build and advance with newer commits, which is exactly the
// monotonic order the widget's updater needs to refuse a downgrade from a
// hive that runs an older build. A build with neither (plain tarball,
// -buildvcs=false) reports 0 and the source endpoint omits the header, so the
// widget falls back to its conservative rule (never downgrade an install that
// already recorded a built-at).
//
// It is a var so tests can pin a deterministic value.
var buildTimeUnix = detectBuildTimeUnix()

// detectBuildTimeUnix resolves the build time from the ldflag stamp, then
// vcs.time.
func detectBuildTimeUnix() int64 {
	if buildTimeStamp != "" {
		if t, err := strconv.ParseInt(buildTimeStamp, 10, 64); err == nil && t > 0 {
			return t
		}
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return 0
	}
	for _, kv := range info.Settings {
		if kv.Key != "vcs.time" || kv.Value == "" {
			continue
		}
		if t, err := time.Parse(time.RFC3339, kv.Value); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// BuiltAt returns the running binary's build time in unix seconds, or 0 when
// the build carries no vcs.time. It is the value the source endpoint sends in
// X-Hive-Widget-Built-At and stamps into the served source.
func BuiltAt() int64 { return buildTimeUnix }

// BuiltAtLine is the source line a widget carries, "const WIDGET_BUILT_AT =
// <unix>;". A build with no known time writes 0 ("unknown").
func BuiltAtLine() string {
	if buildTimeUnix <= 0 {
		return BuiltAtMarkerPrefix + "0;"
	}
	return BuiltAtMarkerPrefix + strconv.FormatInt(buildTimeUnix, 10) + ";"
}

// Digest returns the release digest of a named widget: the SHA-256 of its
// embedded source with the version-marker and built-at lines removed. Empty
// name or an unknown name returns an empty digest.
func Digest(name string) string {
	src, ok := widgetSources[name]
	if !ok {
		return ""
	}
	stripped := builtAtMarkerRE.ReplaceAllString(versionMarkerRE.ReplaceAllString(src, ""), "")
	sum := sha256.Sum256([]byte(stripped))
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
// rewritten to the current digest and its built-at line stamped with this
// binary's build time, plus that digest. ok is false for the empty name and
// any name outside the shipped allowlist.
func SourceFor(name string) (src, digest string, ok bool) {
	raw, found := widgetSources[name]
	if !found {
		return "", "", false
	}
	digest = Digest(name)
	src = versionMarkerRE.ReplaceAllString(raw, DigestLine(name))
	src = builtAtMarkerRE.ReplaceAllString(src, BuiltAtLine())
	return src, digest, true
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
	// Stamp the build time too, so the freshly exported file records the
	// hive that wrote it and the updater can order it against later hives.
	if !builtAtMarkerRE.MatchString(out) {
		return "", fmt.Errorf("ubersichtwidget: built-at line not found in the widget source")
	}
	out = builtAtMarkerRE.ReplaceAllString(out, BuiltAtLine())
	return out, nil
}
