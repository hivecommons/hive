package linuxwidget

import (
	"encoding/json"
	"encoding/xml"
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// gschema is the part of a GSettings schema file the opacity setting needs.
type gschema struct {
	Schemas []struct {
		ID   string `xml:"id,attr"`
		Path string `xml:"path,attr"`
		Keys []struct {
			Name    string `xml:"name,attr"`
			Type    string `xml:"type,attr"`
			Default string `xml:"default"`
			Range   struct {
				Min string `xml:"min,attr"`
				Max string `xml:"max,attr"`
			} `xml:"range"`
		} `xml:"key"`
	} `xml:"schema"`
}

// coreOpacityMin reads the readability floor the shared core enforces, so the
// schema's range cannot drift from it.
func coreOpacityMin(t *testing.T) string {
	t.Helper()
	core, err := fs.ReadFile(assetFS, corePath)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`var OPACITY_MIN = (\d+);`).FindStringSubmatch(string(core))
	if m == nil {
		t.Fatal("hive-widget-core.js declares no OPACITY_MIN")
	}
	return m[1]
}

// TestGNOMEPackagesShipTheOpacitySchemaAndPrefs: every GNOME widget carries
// its own compiled-on-install GSettings schema (named after its
// metadata.json settings-schema, so getSettings() finds it) and a GNOME 45+
// preferences page, so the card opacity can change after install (#23885).
func TestGNOMEPackagesShipTheOpacitySchemaAndPrefs(t *testing.T) {
	floor := coreOpacityMin(t)
	for _, id := range WidgetIDs() {
		pkg := render(t, TargetGNOME, id)
		schemaID := "org.gnome.shell.extensions.hive-" + fixtureHiveSlug + "-" + id

		meta, _ := fileOf(pkg, "metadata.json")
		var m struct {
			Schema string `json:"settings-schema"`
		}
		if err := json.Unmarshal([]byte(meta), &m); err != nil || m.Schema != schemaID {
			t.Errorf("%s: metadata settings-schema = %q (err %v), want %q", id, m.Schema, err, schemaID)
		}
		if _, ok := fileOf(pkg, gnomeSchemaTemplate); ok {
			t.Errorf("%s: the schema template itself must not ship", id)
		}

		raw, ok := fileOf(pkg, "schemas/"+schemaID+".gschema.xml")
		if !ok {
			t.Fatalf("%s: no schemas/%s.gschema.xml", id, schemaID)
		}
		if strings.Contains(raw, "@SCHEMA_") {
			t.Errorf("%s: schema still holds a template placeholder:\n%s", id, raw)
		}
		var doc gschema
		if err := xml.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("%s: schema does not parse: %v", id, err)
		}
		if len(doc.Schemas) != 1 {
			t.Fatalf("%s: %d schemas, want 1", id, len(doc.Schemas))
		}
		s := doc.Schemas[0]
		if s.ID != schemaID || s.Path != "/org/gnome/shell/extensions/hive-"+fixtureHiveSlug+"-"+id+"/" {
			t.Errorf("%s: schema id=%q path=%q", id, s.ID, s.Path)
		}
		found := false
		for _, k := range s.Keys {
			if k.Name != "card-opacity" {
				continue
			}
			found = true
			if k.Type != "i" || strings.TrimSpace(k.Default) != "100" {
				t.Errorf("%s: card-opacity type=%q default=%q, want i and 100 (opaque, today's look)", id, k.Type, k.Default)
			}
			if k.Range.Min != floor || k.Range.Max != "100" {
				t.Errorf("%s: card-opacity range %s..%s, want the core's floor %s..100", id, k.Range.Min, k.Range.Max, floor)
			}
		}
		if !found {
			t.Errorf("%s: schema has no card-opacity key", id)
		}

		prefs, ok := fileOf(pkg, "prefs.js")
		if !ok {
			t.Fatalf("%s: no prefs.js", id)
		}
		for _, want := range []string{
			"export default class",
			"extends ExtensionPreferences",
			"resource:///org/gnome/Shell/Extensions/js/extensions/prefs.js",
			"fillPreferencesWindow(window)",
			"import HiveWidgetCore from './hive-widget-core.js'",
			"HiveWidgetCore.OPACITY_STEPS",
			"'card-opacity'",
		} {
			if !strings.Contains(prefs, want) {
				t.Errorf("%s: prefs.js missing %q", id, want)
			}
		}
	}
}

// TestGNOMETranslucencyTouchesOnlyItsOwnPopup is the static check that the
// extension makes its own popup see-through only while the card is
// translucent, and never restyles another Shell menu or the global theme.
func TestGNOMETranslucencyTouchesOnlyItsOwnPopup(t *testing.T) {
	src := widgetSources(t)["gnome/common/extension.js"]
	if src == "" {
		t.Fatal("gnome/common/extension.js is missing")
	}
	for _, want := range []string{
		// the core's opacity drives it: translucent only below 100%
		"this._applyPopupTranslucency(C.opacity < 100);",
		// translucent: the inline style; opaque again: back to the Shell theme
		"this._button.menu.box.set_style(translucent ? MENU_TRANSLUCENT_STYLE : null);",
		"this._item.set_style(translucent ? ITEM_TRANSLUCENT_STYLE : null);",
		// the opacity the user picks reaches the core, and a change re-renders
		"HiveWidgetCore.card(Cfg.WIDGET_ID, this._results, this._skinSpec, this._preferDark(), 'css', Cfg.HIVE_LABEL, this._cardOpacity())",
		"connect('changed::card-opacity'",
		"C.textShadow ? TEXT_SHADOW_STYLE : ''",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("extension.js missing %q", want)
		}
	}
	for _, line := range regexp.MustCompile(`(?m)^.*\bmenu\.box\b.*$`).FindAllString(src, -1) {
		if !strings.Contains(line, "this._button.menu.box") {
			t.Errorf("extension.js touches a menu box other than its own indicator's: %s", strings.TrimSpace(line))
		}
	}
	allowed := map[string]bool{"this._button.menu.box": true, "this._item": true, "this._cardBox": true, "this._dot": true}
	for _, m := range regexp.MustCompile(`([A-Za-z_$][\w$.]*)\.set_style\(`).FindAllStringSubmatch(src, -1) {
		if !allowed[m[1]] {
			t.Errorf("extension.js styles %s, which is not one of its own actors", m[1])
		}
	}
	for _, banned := range []string{"statusArea", "PopupMenu.PopupMenu.prototype", "load_stylesheet", "St.ThemeContext", "uiGroup", "add_style_class_name"} {
		if strings.Contains(src, banned) {
			t.Errorf("extension.js uses %s: the translucency must stay on this indicator's own popup", banned)
		}
	}
	for _, style := range []string{"MENU_TRANSLUCENT_STYLE", "ITEM_TRANSLUCENT_STYLE"} {
		if n := strings.Count(src, style); n != 2 {
			t.Errorf("%s appears %d times, want its declaration and its one use", style, n)
		}
	}
}
