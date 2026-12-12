// Package ubersichtwidget serves the canonical Übersicht widget source
// (RFC #22969 S-51). The authoring copy lives at dashboard/ubersicht/ in the
// repository; this embedded copy is what the binary exports from, so a spoke
// can hand a ready widget file to its owner without a source checkout. A
// drift test fails when the two copies disagree, the same contract
// webassets/trackerrow keeps with its shared asset.
package ubersichtwidget

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
)

//go:embed hive-status.widget.jsx
var source string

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

// Render returns the widget source with the export's configuration baked
// in: the hive origin, the widget token, the skin mode (follow or pinned)
// and the panel list. The substitution rewrites only the four configuration
// lines at the top of the file and refuses (error) when any of them is
// missing, so a refactor of the widget header cannot silently ship a
// misconfigured export.
func Render(cfg Config) (string, error) {
	if cfg.HiveURL == "" {
		return "", fmt.Errorf("ubersichtwidget: HiveURL is required")
	}
	skinMode := cfg.SkinMode
	if skinMode == "" {
		skinMode = SkinModeFollow
	}
	panels := cfg.Panels
	if len(panels) == 0 {
		panels = DefaultPanels
	}
	out := source
	replacements := []struct {
		re   *regexp.Regexp
		line string
	}{
		{hiveURLRE, "const HIVE_URL = " + jsStringLiteral(cfg.HiveURL) + ";"},
		{widgetTokenRE, "const WIDGET_TOKEN = " + jsStringLiteral(cfg.WidgetToken) + ";"},
		{skinModeRE, "const SKIN_MODE = " + jsStringLiteral(skinMode) + ";"},
		{panelsRE, "const PANELS = " + jsArrayLiteral(panels) + ";"},
	}
	for _, r := range replacements {
		if !r.re.MatchString(out) {
			return "", fmt.Errorf("ubersichtwidget: configuration line for %s not found in the widget source", r.re.String())
		}
		out = r.re.ReplaceAllString(out, r.line)
	}
	return out, nil
}
