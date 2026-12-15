// Package linuxwidget builds the Hive desktop widgets for Linux: seven KDE
// Plasma 6 plasmoids and seven GNOME Shell 45+ extensions (hive status,
// activity, activity detail, contributors, cost, customers, governor).
//
// The authoring copy lives at dashboard/linux/ in the repository; assets/ is
// a byte-identical embedded copy, so a spoke can hand a ready package to its
// owner without a source checkout. A drift test fails when the two copies
// disagree, the same contract ubersichtwidget keeps with dashboard/ubersicht/.
//
// The sources are never patched. Each package is the target's common files,
// the widget's own metadata, the shared logic core wrapped for the target's
// script dialect, and one generated config.js holding the hive address, the
// widget key, the hive label, the skin mode and the refresh interval as JSON literals. A
// reviewer can therefore see that a package's only per-hive content is that
// one file.
package linuxwidget

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

//go:embed all:assets
var assets embed.FS

// assetFS is the tree packages are built from. It is a package var so tests
// can swap in a fake tree.
var assetFS fs.FS = mustSub(assets, "assets")

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// Targets.
const (
	TargetKDE   = "kde"
	TargetGNOME = "gnome"
)

// SkinModeFollow tracks the hive's current look; any other value is a pinned
// skin reference ("<owner>/<slug>[@version]").
const SkinModeFollow = "follow"

// Widget is one exportable widget and its default refresh interval.
type Widget struct {
	ID        string
	RefreshMs int
}

// widgets is the closed widget list in the macOS order. RefreshMs copies each
// macOS widget's REFRESH_MS (dashboard/ubersicht/*.widget.jsx), so a Linux
// widget polls no more often than its macOS counterpart.
var widgets = []Widget{
	{ID: "hive-status", RefreshMs: 5000},
	{ID: "activity", RefreshMs: 15000},
	{ID: "activity-detail", RefreshMs: 30000},
	{ID: "contributors", RefreshMs: 30000},
	{ID: "cost", RefreshMs: 30000},
	{ID: "customers", RefreshMs: 60000},
	{ID: "governor", RefreshMs: 10000},
}

// Widgets returns the widget list in display order.
func Widgets() []Widget { return append([]Widget(nil), widgets...) }

// WidgetIDs returns the widget ids in display order.
func WidgetIDs() []string {
	out := make([]string, 0, len(widgets))
	for _, w := range widgets {
		out = append(out, w.ID)
	}
	return out
}

func lookupWidget(id string) (Widget, bool) {
	for _, w := range widgets {
		if w.ID == id {
			return w, true
		}
	}
	return Widget{}, false
}

// targetDir is the asset directory of each target.
func targetDir(target string) (string, bool) {
	switch target {
	case TargetKDE:
		return "plasma", true
	case TargetGNOME:
		return "gnome", true
	}
	return "", false
}

// IsTarget reports whether target is a Linux widget target.
func IsTarget(target string) bool {
	_, ok := targetDir(target)
	return ok
}

// Available reports whether the target ships packages: its common files and
// a metadata.json for every widget are embedded.
func Available(target string) bool {
	dir, ok := targetDir(target)
	if !ok {
		return false
	}
	if _, err := fs.Stat(assetFS, dir+"/common"); err != nil {
		return false
	}
	for _, w := range widgets {
		if _, err := fs.Stat(assetFS, dir+"/"+w.ID+"/metadata.json"); err != nil {
			return false
		}
	}
	if _, err := fs.Stat(assetFS, corePath); err != nil {
		return false
	}
	return true
}

const corePath = "shared/hive-widget-core.js"

// gnomeSchemaTemplate is the GSettings schema every GNOME widget ships (card
// opacity, #23885). Render writes it as schemas/<settings-schema>.gschema.xml,
// the id and dconf path taken from the widget's metadata.json, so each Hive
// widget keeps its own values and getSettings() finds the schema it names.
const gnomeSchemaTemplate = "schemas/hive-widget.gschema.xml.in"

// gsettingsSchemaID admits a dotted lowercase GSettings schema id, which also
// maps to a valid dconf path (/a/b-c/).
var gsettingsSchemaID = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)

// Config is what an export puts into one package.
type Config struct {
	Target   string
	Widget   string
	HiveURL  string
	Key      string
	SkinMode string
	// HiveLabel is the short hive name shown on the card, the tooltip, the
	// Plasma title and the GNOME indicator name; empty shows no label.
	HiveLabel string
	// RefreshMs overrides the widget's default refresh; 0 keeps the default.
	RefreshMs int
	// Opacity is the KDE card's default opacity in percent (#23879); 0 keeps
	// it fully opaque. The core snaps it to a step and applies the floor.
	Opacity int
}

// Card opacity rules (#23879). The widget core (hive-widget-core.js) owns the
// steps a settings page offers; these mirror them for the export API, and
// TestOpacityRulesMatchTheCoreAndDialog pins Go, the core and the export
// dialog together.
const (
	// OpacityMin is the readability floor, in percent.
	OpacityMin = 40
	// OpacityMax is fully opaque, the default.
	OpacityMax = 100
	// OpacityStep is the gap between offered steps.
	OpacityStep = 10
)

// ValidOpacity reports whether pct is one of the offered steps.
func ValidOpacity(pct int) bool {
	return pct >= OpacityMin && pct <= OpacityMax && pct%OpacityStep == 0
}

// OpacityHint is the sentence the export API returns for a refused value.
func OpacityHint() string {
	var steps []string
	for n := OpacityMin; n <= OpacityMax; n += OpacityStep {
		steps = append(steps, fmt.Sprintf("%d", n))
	}
	return "opacity must be one of " + strings.Join(steps, ", ")
}

// File is one file of a package, path relative to the package root.
type File struct {
	Name     string `json:"name"`
	Contents string `json:"contents"`
}

// Package is a rendered widget package.
type Package struct {
	// Name is the package's directory name: hive-<widget> for KDE and the
	// extension uuid for GNOME.
	Name string
	// ID is what the desktop knows the installed widget by: the plasmoid id
	// for KDE and the extension uuid for GNOME.
	ID     string
	Target string
	Widget string
	Files  []File
}

// Extension is the archive suffix the desktop's install tool expects.
func (p Package) Extension() string {
	if p.Target == TargetKDE {
		return ".plasmoid"
	}
	return ".zip"
}

// Render builds one widget package. It refuses an unknown target or widget,
// an empty hive address or key, and a package whose metadata.json is missing
// or lacks the id the install command relies on, so a broken asset tree can
// never ship a misconfigured export.
func Render(cfg Config) (Package, error) {
	dir, ok := targetDir(cfg.Target)
	if !ok {
		return Package{}, fmt.Errorf("linuxwidget: unknown target %q", cfg.Target)
	}
	w, ok := lookupWidget(cfg.Widget)
	if !ok {
		return Package{}, fmt.Errorf("linuxwidget: unknown widget %q", cfg.Widget)
	}
	if strings.TrimSpace(cfg.HiveURL) == "" {
		return Package{}, fmt.Errorf("linuxwidget: HiveURL is required")
	}
	if strings.TrimSpace(cfg.Key) == "" {
		return Package{}, fmt.Errorf("linuxwidget: Key is required")
	}
	skinMode := strings.TrimSpace(cfg.SkinMode)
	if skinMode == "" {
		skinMode = SkinModeFollow
	}
	refresh := w.RefreshMs
	if cfg.RefreshMs > 0 {
		refresh = cfg.RefreshMs
	}

	opacity := cfg.Opacity
	if !ValidOpacity(opacity) {
		opacity = OpacityMax
	}

	files := map[string]string{}
	for _, root := range []string{dir + "/common", dir + "/" + w.ID} {
		err := fs.WalkDir(assetFS, root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || d.Name() == ".gitkeep" {
				return nil
			}
			data, err := fs.ReadFile(assetFS, p)
			if err != nil {
				return err
			}
			files[strings.TrimPrefix(p, root+"/")] = string(data)
			return nil
		})
		if err != nil {
			return Package{}, fmt.Errorf("linuxwidget: reading %s: %w", root, err)
		}
	}
	core, err := fs.ReadFile(assetFS, corePath)
	if err != nil {
		return Package{}, fmt.Errorf("linuxwidget: reading the shared core: %w", err)
	}

	meta, ok := files["metadata.json"]
	if !ok {
		return Package{}, fmt.Errorf("linuxwidget: %s/%s has no metadata.json", dir, w.ID)
	}
	var pkg Package
	pkg.Target = cfg.Target
	pkg.Widget = w.ID
	values := []configValue{
		{"HIVE_URL", jsString(cfg.HiveURL)},
		{"WIDGET_KEY", jsString(cfg.Key)},
		{"SKIN_MODE", jsString(skinMode)},
		{"HIVE_LABEL", jsString(strings.TrimSpace(cfg.HiveLabel))},
		{"REFRESH_MS", fmt.Sprintf("%d", refresh)},
		{"WIDGET_ID", jsString(w.ID)},
		{"TARGET", jsString(cfg.Target)},
	}
	switch cfg.Target {
	case TargetKDE:
		var m struct {
			KPlugin struct {
				ID string `json:"Id"`
			} `json:"KPlugin"`
		}
		if err := json.Unmarshal([]byte(meta), &m); err != nil || m.KPlugin.ID == "" {
			return Package{}, fmt.Errorf("linuxwidget: %s/%s/metadata.json has no KPlugin.Id", dir, w.ID)
		}
		if _, ok := files["contents/ui/main.qml"]; !ok {
			return Package{}, fmt.Errorf("linuxwidget: %s has no contents/ui/main.qml", dir)
		}
		pkg.ID = m.KPlugin.ID
		pkg.Name = "hive-" + w.ID
		files["contents/code/hive-widget-core.js"] = ".pragma library\n" + string(core)
		kdeValues := append(append([]configValue{}, values...), configValue{"OPACITY", fmt.Sprintf("%d", opacity)})
		files["contents/code/config.js"] = renderConfig(".pragma library\n", "var ", kdeValues)
	case TargetGNOME:
		var m struct {
			UUID   string `json:"uuid"`
			Schema string `json:"settings-schema"`
		}
		if err := json.Unmarshal([]byte(meta), &m); err != nil || m.UUID == "" {
			return Package{}, fmt.Errorf("linuxwidget: %s/%s/metadata.json has no uuid", dir, w.ID)
		}
		if !gsettingsSchemaID.MatchString(m.Schema) {
			return Package{}, fmt.Errorf("linuxwidget: %s/%s/metadata.json has no valid settings-schema", dir, w.ID)
		}
		if _, ok := files["extension.js"]; !ok {
			return Package{}, fmt.Errorf("linuxwidget: %s has no extension.js", dir)
		}
		schema, ok := files[gnomeSchemaTemplate]
		if !ok {
			return Package{}, fmt.Errorf("linuxwidget: %s has no %s", dir, gnomeSchemaTemplate)
		}
		delete(files, gnomeSchemaTemplate)
		files["schemas/"+m.Schema+".gschema.xml"] = strings.NewReplacer(
			"@SCHEMA_ID@", m.Schema,
			"@SCHEMA_PATH@", "/"+strings.ReplaceAll(m.Schema, ".", "/")+"/",
		).Replace(schema)
		pkg.ID = m.UUID
		pkg.Name = m.UUID
		files["hive-widget-core.js"] = string(core) + "\nexport default HiveWidgetCore;\n"
		files["config.js"] = renderConfig("", "export const ", values)
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		pkg.Files = append(pkg.Files, File{Name: name, Contents: files[name]})
	}
	return pkg, nil
}

type configValue struct {
	name    string
	literal string
}

// renderConfig writes the generated configuration file. Every value is a JSON
// literal: a JSON string is a valid JavaScript string literal in both QML and
// GJS, and json.Marshal escapes quotes, backslashes, newlines and the line
// separators that could end one.
func renderConfig(header, decl string, values []configValue) string {
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("// Generated by the hive's widget export. Re-export the widget from the\n")
	b.WriteString("// dashboard (Linux widgets) to change any of these values.\n")
	for _, v := range values {
		b.WriteString(decl)
		b.WriteString(v.name)
		b.WriteString(" = ")
		b.WriteString(v.literal)
		b.WriteString(";\n")
	}
	return b.String()
}

func jsString(value string) string {
	out, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(out)
}

// archiveTime is the fixed modification time of every archive entry, so the
// same package always gives the same bytes.
var archiveTime = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// Archive zips a package with its files at the archive root, the layout
// kpackagetool6 and gnome-extensions both install.
func Archive(pkg Package) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range pkg.Files {
		name := path.Clean(f.Name)
		if name == "." || strings.HasPrefix(name, "../") || strings.HasPrefix(name, "/") {
			return nil, fmt.Errorf("linuxwidget: unsafe file name %q", f.Name)
		}
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: archiveTime}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(f.Contents)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// InstallCommand is the one line an owner pastes into a terminal. It decodes
// the archive embedded in it to a temporary file and hands that file to the
// desktop's own install tool: kpackagetool6 (upgrading a widget that is
// already installed) or gnome-extensions (install, then enable). The command
// is built only from the archive's base64 (whose alphabet has no quote or
// shell metacharacter), the package id (checked below) and fixed text, so no
// export value can reach the shell unquoted.
func InstallCommand(pkg Package, archive []byte) (string, error) {
	if !safeID(pkg.ID) {
		return "", fmt.Errorf("linuxwidget: unsafe package id %q", pkg.ID)
	}
	b64 := base64.StdEncoding.EncodeToString(archive)
	switch pkg.Target {
	case TargetKDE:
		return "t=$(mktemp --suffix=.plasmoid) && printf '%s' '" + b64 + "' | base64 -d > \"$t\" && " +
			"if kpackagetool6 -t Plasma/Applet -s " + pkg.ID + " >/dev/null 2>&1; then " +
			"kpackagetool6 -t Plasma/Applet -u \"$t\"; " +
			"else " +
			"kpackagetool6 -t Plasma/Applet -i \"$t\"; " +
			"fi; " +
			"rm -f \"$t\"", nil
	case TargetGNOME:
		return "t=$(mktemp --suffix=.zip) && printf '%s' '" + b64 + "' | base64 -d > \"$t\" && " +
			"gnome-extensions install --force \"$t\" && " +
			"(gnome-extensions enable " + pkg.ID + " 2>/dev/null || echo 'Installed. Log out and back in, then run: gnome-extensions enable " + pkg.ID + "'); " +
			"rm -f \"$t\"", nil
	}
	return "", fmt.Errorf("linuxwidget: unknown target %q", pkg.Target)
}

// safeID admits the characters a plasmoid id or extension uuid uses.
func safeID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == '_', r == '@':
		default:
			return false
		}
	}
	return true
}
