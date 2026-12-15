package linuxwidget

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// Pin the slug for https://hive.example.test so upgrades across releases
// continue to find the existing package.
const fixtureHiveSlug = "hdc1cf112465fc14f"

func render(t *testing.T, target, widget string) Package {
	t.Helper()
	pkg, err := Render(Config{Target: target, Widget: widget, HiveURL: "https://hive.example.test", Key: "hwk_testkey", SkinMode: "hive/nord@1.0.0", HiveLabel: "knuckle"})
	if err != nil {
		t.Fatalf("Render(%s, %s): %v", target, widget, err)
	}
	return pkg
}

func fileOf(pkg Package, name string) (string, bool) {
	for _, f := range pkg.Files {
		if f.Name == name {
			return f.Contents, true
		}
	}
	return "", false
}

func fileNames(pkg Package) []string {
	out := make([]string, 0, len(pkg.Files))
	for _, f := range pkg.Files {
		out = append(out, f.Name)
	}
	return out
}

func TestWidgetListMatchesTheMacOSSet(t *testing.T) {
	want := []string{"hive-status", "activity", "activity-detail", "contributors", "cost", "customers", "governor"}
	if got := WidgetIDs(); !slices.Equal(got, want) {
		t.Fatalf("WidgetIDs() = %v, want %v", got, want)
	}
	for _, w := range Widgets() {
		if w.RefreshMs < 5000 {
			t.Errorf("%s refreshes every %d ms, faster than any macOS widget", w.ID, w.RefreshMs)
		}
	}
}

func TestBothTargetsAreAvailable(t *testing.T) {
	for _, target := range []string{TargetKDE, TargetGNOME} {
		if !Available(target) {
			t.Errorf("Available(%q) = false, want every widget shipped", target)
		}
	}
	if Available("ubersicht") || Available("") || IsTarget("ubersicht") {
		t.Error("ubersicht is not a Linux target")
	}
}

func TestAvailableIsFalseForATargetWithoutPackages(t *testing.T) {
	saved := assetFS
	defer func() { assetFS = saved }()
	assetFS = fstest.MapFS{
		"shared/hive-widget-core.js":         {Data: []byte("var HiveWidgetCore = {};\n")},
		"plasma/common/contents/ui/main.qml": {Data: []byte("// qml\n")},
	}
	if Available(TargetKDE) {
		t.Error("KDE without per-widget metadata must not be available")
	}
	if Available(TargetGNOME) {
		t.Error("GNOME without any package must not be available")
	}
}

func TestKDEPackagesRenderForPlasma6(t *testing.T) {
	for _, id := range WidgetIDs() {
		pkg := render(t, TargetKDE, id)
		if pkg.Name != "hive-"+fixtureHiveSlug+"-"+id || pkg.ID != "org.hivecommons.hive."+fixtureHiveSlug+"."+id || pkg.Extension() != ".plasmoid" {
			t.Errorf("%s: name=%q id=%q ext=%q", id, pkg.Name, pkg.ID, pkg.Extension())
		}
		want := []string{"contents/code/config.js", "contents/code/hive-widget-core.js", "contents/config/config.qml", "contents/config/main.xml", "contents/ui/configGeneral.qml", "contents/ui/main.qml", "metadata.json"}
		if got := fileNames(pkg); !slices.Equal(got, want) {
			t.Errorf("%s: files = %v, want %v", id, got, want)
		}
		meta, _ := fileOf(pkg, "metadata.json")
		var m struct {
			KPlugin struct {
				ID   string `json:"Id"`
				Name string `json:"Name"`
			} `json:"KPlugin"`
			Structure  string `json:"KPackageStructure"`
			MinVersion string `json:"X-Plasma-API-Minimum-Version"`
		}
		if err := json.Unmarshal([]byte(meta), &m); err != nil {
			t.Fatalf("%s: metadata.json does not parse: %v", id, err)
		}
		if m.KPlugin.ID != pkg.ID || !strings.HasSuffix(m.KPlugin.Name, " (knuckle)") {
			t.Errorf("%s: KPlugin = %+v", id, m.KPlugin)
		}
		if m.Structure != "Plasma/Applet" {
			t.Errorf("%s: KPackageStructure = %q, want Plasma/Applet", id, m.Structure)
		}
		if m.MinVersion != "6.0" {
			t.Errorf("%s: X-Plasma-API-Minimum-Version = %q, want 6.0", id, m.MinVersion)
		}
		core, _ := fileOf(pkg, "contents/code/hive-widget-core.js")
		if !strings.HasPrefix(core, ".pragma library\n") || !strings.Contains(core, "var HiveWidgetCore") {
			t.Errorf("%s: KDE core is not wrapped as a QML library", id)
		}
		if strings.Contains(core, "export default") {
			t.Errorf("%s: KDE core must not carry the GNOME module wrapper", id)
		}
		cfg, _ := fileOf(pkg, "contents/code/config.js")
		for _, want := range []string{
			".pragma library\n",
			`var HIVE_URL = "https://hive.example.test";`,
			`var WIDGET_KEY = "hwk_testkey";`,
			`var SKIN_MODE = "hive/nord@1.0.0";`,
			`var HIVE_LABEL = "knuckle";`,
			`var WIDGET_ID = "` + id + `";`,
			`var TARGET = "kde";`,
			"var REFRESH_MS = ",
			"var OPACITY = 100;",
		} {
			if !strings.Contains(cfg, want) {
				t.Errorf("%s: config.js missing %q:\n%s", id, want, cfg)
			}
		}
		qml, _ := fileOf(pkg, "contents/ui/main.qml")
		for _, want := range []string{"PlasmoidItem", "ConfigurableBackground", "Plasmoid.configuration.cardOpacity", `import "../code/hive-widget-core.js" as Core`, `import "../code/config.js" as Cfg`} {
			if !strings.Contains(qml, want) {
				t.Errorf("%s: main.qml missing %q", id, want)
			}
		}
	}
}

func TestGNOMEPackagesRenderForShell45AndLater(t *testing.T) {
	for _, id := range WidgetIDs() {
		pkg := render(t, TargetGNOME, id)
		uuid := "hive-" + fixtureHiveSlug + "-" + id + "@hivecommons.org"
		if pkg.Name != uuid || pkg.ID != uuid || pkg.Extension() != ".zip" {
			t.Errorf("%s: name=%q id=%q ext=%q", id, pkg.Name, pkg.ID, pkg.Extension())
		}
		want := []string{"config.js", "extension.js", "hive-widget-core.js", "metadata.json", "prefs.js", "schemas/org.gnome.shell.extensions.hive-" + fixtureHiveSlug + "-" + id + ".gschema.xml", "stylesheet.css"}
		if got := fileNames(pkg); !slices.Equal(got, want) {
			t.Errorf("%s: files = %v, want %v", id, got, want)
		}
		meta, _ := fileOf(pkg, "metadata.json")
		var m struct {
			UUID         string   `json:"uuid"`
			Name         string   `json:"name"`
			Description  string   `json:"description"`
			ShellVersion []string `json:"shell-version"`
		}
		if err := json.Unmarshal([]byte(meta), &m); err != nil {
			t.Fatalf("%s: metadata.json does not parse: %v", id, err)
		}
		if m.UUID != uuid || !strings.HasSuffix(m.Name, " (knuckle)") || m.Description == "" {
			t.Errorf("%s: metadata = %+v", id, m)
		}
		if !slices.Contains(m.ShellVersion, "45") {
			t.Errorf("%s: shell-version %v must include 45", id, m.ShellVersion)
		}
		for _, v := range m.ShellVersion {
			n, err := strconv.Atoi(v)
			if err != nil || n < 45 {
				t.Errorf("%s: shell-version %q is below 45 (the ESM extension format)", id, v)
			}
		}
		core, _ := fileOf(pkg, "hive-widget-core.js")
		if strings.HasPrefix(core, ".pragma") || !strings.HasSuffix(core, "\nexport default HiveWidgetCore;\n") {
			t.Errorf("%s: GNOME core is not wrapped as an ES module", id)
		}
		cfg, _ := fileOf(pkg, "config.js")
		for _, want := range []string{
			`export const HIVE_URL = "https://hive.example.test";`,
			`export const WIDGET_KEY = "hwk_testkey";`,
			`export const HIVE_LABEL = "knuckle";`,
			`export const SKIN_MODE = "hive/nord@1.0.0";`,
			`export const WIDGET_ID = "` + id + `";`,
			`export const TARGET = "gnome";`,
		} {
			if !strings.Contains(cfg, want) {
				t.Errorf("%s: config.js missing %q:\n%s", id, want, cfg)
			}
		}
		ext, _ := fileOf(pkg, "extension.js")
		for _, want := range []string{"export default class", "extends Extension", "import HiveWidgetCore from './hive-widget-core.js'", "import * as Cfg from './config.js'", "disable()"} {
			if !strings.Contains(ext, want) {
				t.Errorf("%s: extension.js missing %q", id, want)
			}
		}
	}
}

func TestRenderRefreshDefaultsToTheMacOSCadence(t *testing.T) {
	for _, w := range Widgets() {
		pkg := render(t, TargetKDE, w.ID)
		cfg, _ := fileOf(pkg, "contents/code/config.js")
		if want := "var REFRESH_MS = " + strconv.Itoa(w.RefreshMs) + ";"; !strings.Contains(cfg, want) {
			t.Errorf("%s: config.js missing %q", w.ID, want)
		}
	}
}

func TestPackageIdentityFollowsTheHiveNotTheLabelOrKey(t *testing.T) {
	for _, target := range []string{TargetKDE, TargetGNOME} {
		t.Run(target, func(t *testing.T) {
			cfg := Config{Target: target, Widget: "cost", HiveURL: "https://desk.example.test", HiveLabel: "Team", Key: "old"}
			export := func() Package {
				t.Helper()
				pkg, err := Render(cfg)
				if err != nil {
					t.Fatal(err)
				}
				return pkg
			}
			first := export()
			if !safeID(first.ID) {
				t.Fatalf("unsafe package ID %q", first.ID)
			}
			cfg.HiveURL = "https://desk.example.test:8443"
			other := export()
			if first.ID == other.ID || first.Name == other.Name {
				t.Fatalf("different hives with the same label share an install ID or package name: %q / %q, %q / %q", first.ID, other.ID, first.Name, other.Name)
			}
			cfg.HiveURL, cfg.HiveLabel, cfg.Key = "https://DESK.example.test:443/", "New name", "new"
			again := export()
			if first.ID != again.ID || first.Name != again.Name {
				t.Fatalf("re-export is not an upgrade: %q / %q, %q / %q", first.ID, again.ID, first.Name, again.Name)
			}
			if target == TargetGNOME {
				schemaPath := func(pkg Package) string {
					t.Helper()
					id := strings.TrimSuffix(pkg.ID, "@hivecommons.org")
					raw, ok := fileOf(pkg, "schemas/org.gnome.shell.extensions."+id+".gschema.xml")
					var doc gschema
					if !ok || xml.Unmarshal([]byte(raw), &doc) != nil || len(doc.Schemas) != 1 {
						t.Fatalf("package %q has no usable GSettings schema", pkg.ID)
					}
					return doc.Schemas[0].Path
				}
				if schemaPath(first) == schemaPath(other) || schemaPath(first) != schemaPath(again) {
					t.Fatal("GSettings paths do not isolate hives and persist across upgrades")
				}
			}
		})
	}
}

func TestRenderDefaultsToFollowMode(t *testing.T) {
	pkg, err := Render(Config{Target: TargetGNOME, Widget: "cost", HiveURL: "http://localhost:3001", Key: "hwk_x"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := fileOf(pkg, "config.js")
	if !strings.Contains(cfg, `export const SKIN_MODE = "follow";`) {
		t.Errorf("empty SkinMode must default to follow:\n%s", cfg)
	}
}

func TestRenderRefusesBadInput(t *testing.T) {
	for name, cfg := range map[string]Config{
		"unknown target": {Target: "ubersicht", Widget: "cost", HiveURL: "https://h", Key: "k"},
		"unknown widget": {Target: TargetKDE, Widget: "bogus", HiveURL: "https://h", Key: "k"},
		"no hive url":    {Target: TargetKDE, Widget: "cost", Key: "k"},
		"no key":         {Target: TargetGNOME, Widget: "cost", HiveURL: "https://h"},
	} {
		if _, err := Render(cfg); err == nil {
			t.Errorf("%s: Render must refuse", name)
		}
	}
}

func TestRenderRefusesAPackageWithoutItsFixedSpots(t *testing.T) {
	saved := assetFS
	defer func() { assetFS = saved }()
	base := fstest.MapFS{
		"shared/hive-widget-core.js":         {Data: []byte("var HiveWidgetCore = {};\n")},
		"plasma/common/contents/ui/main.qml": {Data: []byte("// qml\n")},
		"plasma/cost/metadata.json":          {Data: []byte(`{"KPlugin":{"Name":"no id"}}`)},
		"gnome/common/extension.js":          {Data: []byte("// js\n")},
		"gnome/cost/README":                  {Data: []byte("no metadata\n")},
	}
	assetFS = base
	if _, err := Render(Config{Target: TargetKDE, Widget: "cost", HiveURL: "https://h", Key: "k"}); err == nil {
		t.Error("a KDE package whose metadata has no KPlugin.Id must be refused")
	}
	if _, err := Render(Config{Target: TargetGNOME, Widget: "cost", HiveURL: "https://h", Key: "k"}); err == nil {
		t.Error("a GNOME package with no metadata.json must be refused")
	}
}

// TestConfigSafelyHoldsHostileValues checks that any hive address, key or
// skin value stays inside its string literal: the generated line parses back
// (as JSON, which is a subset of a JS string literal) to the exact input.
func TestConfigSafelyHoldsHostileValues(t *testing.T) {
	hostile := []string{
		`https://h.example/"; alert(1); var x = "`,
		"https://h.example/\n.import evil",
		`a'b$(rm -rf ~)` + "`id`" + `\`,
		"line\u2028sep\u2029end",
		`</script><script>x</script>`,
	}
	lineRE := map[string]*regexp.Regexp{
		TargetKDE:   regexp.MustCompile(`(?m)^var (HIVE_URL|WIDGET_KEY|SKIN_MODE) = (.*);$`),
		TargetGNOME: regexp.MustCompile(`(?m)^export const (HIVE_URL|WIDGET_KEY|SKIN_MODE) = (.*);$`),
	}
	for _, target := range []string{TargetKDE, TargetGNOME} {
		for _, v := range hostile {
			pkg, err := Render(Config{Target: target, Widget: "governor", HiveURL: v, Key: v, SkinMode: v})
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			name := "config.js"
			if target == TargetKDE {
				name = "contents/code/config.js"
			}
			cfg, _ := fileOf(pkg, name)
			matches := lineRE[target].FindAllStringSubmatch(cfg, -1)
			if len(matches) != 3 {
				t.Fatalf("%s: want 3 value lines, got %d in:\n%s", target, len(matches), cfg)
			}
			for _, m := range matches {
				var got string
				if err := json.Unmarshal([]byte(m[2]), &got); err != nil {
					t.Fatalf("%s %s: literal %s does not parse: %v", target, m[1], m[2], err)
				}
				if got != v {
					t.Errorf("%s %s round-trips to %q, want %q", target, m[1], got, v)
				}
				if strings.ContainsAny(m[2], "\n\u2028\u2029") {
					t.Errorf("%s %s literal carries a raw line break", target, m[1])
				}
			}
		}
	}
}

func unzip(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("archive does not open: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		out[f.Name] = string(b)
	}
	return out
}

func TestArchiveRoundTripsThePackageAtItsRoot(t *testing.T) {
	for _, target := range []string{TargetKDE, TargetGNOME} {
		for _, id := range WidgetIDs() {
			pkg := render(t, target, id)
			data, err := Archive(pkg)
			if err != nil {
				t.Fatalf("Archive: %v", err)
			}
			got := unzip(t, data)
			if len(got) != len(pkg.Files) {
				t.Errorf("%s/%s: archive holds %d files, package %d", target, id, len(got), len(pkg.Files))
			}
			for _, f := range pkg.Files {
				if got[f.Name] != f.Contents {
					t.Errorf("%s/%s: archive %s differs from the package", target, id, f.Name)
				}
			}
			if _, ok := got["metadata.json"]; !ok {
				t.Errorf("%s/%s: metadata.json must sit at the archive root", target, id)
			}
			again, _ := Archive(pkg)
			if !bytes.Equal(data, again) {
				t.Errorf("%s/%s: the same package must archive to the same bytes", target, id)
			}
		}
	}
}

var b64RE = regexp.MustCompile(`printf '%s' '([A-Za-z0-9+/=]+)' \| base64 -d`)

func TestInstallCommandDecodesToThePackageArchive(t *testing.T) {
	for _, target := range []string{TargetKDE, TargetGNOME} {
		for _, id := range WidgetIDs() {
			pkg, err := Render(Config{Target: target, Widget: id, HiveURL: "https://h.example/$(id)`x`'q", Key: "hwk_'$(reboot)", SkinMode: "a;b|c&d", HiveLabel: `$(printf "bad-label")`})
			if err != nil {
				t.Fatal(err)
			}
			data, err := Archive(pkg)
			if err != nil {
				t.Fatal(err)
			}
			cmd, err := InstallCommand(pkg, data)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(cmd, "\n") != 0 {
				t.Errorf("%s/%s: install command must be one line", target, id)
			}
			m := b64RE.FindStringSubmatch(cmd)
			if m == nil {
				t.Fatalf("%s/%s: no embedded archive in %.120q", target, id, cmd)
			}
			decoded, err := base64.StdEncoding.DecodeString(m[1])
			if err != nil {
				t.Fatalf("%s/%s: embedded archive does not decode: %v", target, id, err)
			}
			if !bytes.Equal(decoded, data) {
				t.Errorf("%s/%s: embedded archive differs from Archive(pkg)", target, id)
			}
			files := unzip(t, decoded)
			if len(files) != len(pkg.Files) {
				t.Errorf("%s/%s: decoded archive holds %d files, want %d", target, id, len(files), len(pkg.Files))
			}
			// Outside the base64 the command is fixed text plus the package id:
			// no export value reaches the shell.
			rest := strings.Replace(cmd, m[1], "", 1)
			for _, bad := range []string{"h.example", "reboot", "a;b", "`", "bad-label"} {
				if strings.Contains(rest, bad) {
					t.Errorf("%s/%s: install command leaks %q outside the archive", target, id, bad)
				}
			}
			switch target {
			case TargetKDE:
				if !strings.Contains(cmd, "kpackagetool6 -t Plasma/Applet -i") || !strings.Contains(cmd, "kpackagetool6 -t Plasma/Applet -u") {
					t.Errorf("kde/%s: command does not install with kpackagetool6", id)
				}
			case TargetGNOME:
				if !strings.Contains(cmd, "gnome-extensions install --force") || !strings.Contains(cmd, "gnome-extensions enable "+pkg.ID) {
					t.Errorf("gnome/%s: command does not install and enable with gnome-extensions", id)
				}
			}
		}
	}
}

func TestInstallCommandRefusesAnUnsafeID(t *testing.T) {
	if _, err := InstallCommand(Package{Target: TargetGNOME, ID: "x; rm -rf ~"}, []byte("zip")); err == nil {
		t.Error("an id with shell metacharacters must be refused")
	}
}

func TestInstallCommandKDEUsesStatusCheckNotStderrRedirect(t *testing.T) {
	// The KDE install command must not use 2>/dev/null to suppress the
	// upgrade attempt's "Error: Plugin ... is not installed" message that
	// kpackagetool6 writes to stdout. Instead it must first check with -s
	// whether the plasmoid is already installed, then choose -u or -i.
	pkg := render(t, TargetKDE, "hive-status")
	data, err := Archive(pkg)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := InstallCommand(pkg, data)
	if err != nil {
		t.Fatal(err)
	}

	// Must not contain the stderr redirect that hides stdout errors
	if strings.Contains(cmd, "2>/dev/null") {
		t.Errorf("KDE install command must not use 2>/dev/null to hide upgrade errors:\n%s", cmd)
	}

	// Must use -s status check on the package ID to decide between -u and -i
	id := pkg.ID
	wantCheck := "kpackagetool6 -t Plasma/Applet -s " + id
	if !strings.Contains(cmd, wantCheck) {
		t.Errorf("KDE install command must check installation status with %q:\n%s", wantCheck, cmd)
	}

	// Must contain both -u and -i branches (guarded by the status check)
	if !strings.Contains(cmd, "kpackagetool6 -t Plasma/Applet -u ") {
		t.Errorf("KDE install command must have upgrade branch:\n%s", cmd)
	}
	if !strings.Contains(cmd, "kpackagetool6 -t Plasma/Applet -i ") {
		t.Errorf("KDE install command must have install branch:\n%s", cmd)
	}

	// The command must still be a single line
	if strings.Count(cmd, "\n") != 0 {
		t.Errorf("KDE install command must be one line:\n%s", cmd)
	}
}

func TestKDEExportCarriesTheOpacityDefault(t *testing.T) {
	pkg, err := Render(Config{Target: TargetKDE, Widget: "cost", HiveURL: "https://hive.example.test", Key: "hwk_testkey", Opacity: 70})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := fileOf(pkg, "contents/code/config.js")
	if !strings.Contains(cfg, "var OPACITY = 70;\n") {
		t.Errorf("config.js missing the opacity default:\n%s", cfg)
	}
	xml, _ := fileOf(pkg, "contents/config/main.xml")
	if !strings.Contains(xml, `name="cardOpacity"`) {
		t.Errorf("main.xml missing the cardOpacity entry:\n%s", xml)
	}
	gnome := render(t, TargetGNOME, "cost")
	if g, _ := fileOf(gnome, "config.js"); strings.Contains(g, "OPACITY") {
		t.Errorf("GNOME config.js must not carry the KDE opacity default")
	}
}

// TestOpacityRulesMatchTheCoreAndDialog pins the opacity steps the export API
// validates (Go), the widget core offers, and the export dialog sends.
func TestOpacityRulesMatchTheCoreAndDialog(t *testing.T) {
	var want []string
	for n := OpacityMax; n >= OpacityMin; n -= OpacityStep {
		want = append(want, fmt.Sprintf("%d", n))
	}
	list := strings.Join(want, ", ")

	core, err := os.ReadFile("../../../../dashboard/linux/shared/hive-widget-core.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(core), "var OPACITY_STEPS = ["+list+"];") ||
		!strings.Contains(string(core), fmt.Sprintf("var OPACITY_MIN = %d;", OpacityMin)) {
		t.Errorf("hive-widget-core.js OPACITY_STEPS/OPACITY_MIN drifted from Go (want [%s], min %d)", list, OpacityMin)
	}
	dlg, err := os.ReadFile("../static-src/js/linux-widgets.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dlg), "LINUX_WIDGET_OPACITY_STEPS = ["+list+"];") {
		t.Errorf("linux-widgets.js LINUX_WIDGET_OPACITY_STEPS drifted from Go (want [%s])", list)
	}
	for _, n := range []int{39, 45, 101, 0, -10} {
		if ValidOpacity(n) {
			t.Errorf("ValidOpacity(%d) = true", n)
		}
	}
	for n := OpacityMin; n <= OpacityMax; n += OpacityStep {
		if !ValidOpacity(n) {
			t.Errorf("ValidOpacity(%d) = false", n)
		}
	}
}
