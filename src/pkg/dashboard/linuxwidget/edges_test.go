package linuxwidget

import (
	"strings"
	"testing"
	"testing/fstest"
)

func withAssets(t *testing.T, fsys fstest.MapFS) {
	t.Helper()
	saved := assetFS
	t.Cleanup(func() { assetFS = saved })
	assetFS = fsys
}

func TestRenderRefusesBrokenAssetTrees(t *testing.T) {
	core := []byte("var HiveWidgetCore = {};\n")
	kdeMeta := []byte(`{"KPlugin":{"Id":"org.hivecommons.hive.cost"}}`)
	gnomeMeta := []byte(`{"uuid":"hive-cost@hivecommons.org","settings-schema":"org.gnome.shell.extensions.hive-cost"}`)
	for name, tc := range map[string]struct {
		target string
		fsys   fstest.MapFS
	}{
		"missing common dir": {TargetKDE, fstest.MapFS{
			"shared/hive-widget-core.js": {Data: core},
			"plasma/cost/metadata.json":  {Data: kdeMeta},
		}},
		"missing shared core": {TargetKDE, fstest.MapFS{
			"plasma/common/contents/ui/main.qml": {Data: []byte("//")},
			"plasma/cost/metadata.json":          {Data: kdeMeta},
		}},
		"kde invalid json": {TargetKDE, fstest.MapFS{
			"shared/hive-widget-core.js":         {Data: core},
			"plasma/common/contents/ui/main.qml": {Data: []byte("//")},
			"plasma/cost/metadata.json":          {Data: []byte("{")},
		}},
		"kde no main.qml": {TargetKDE, fstest.MapFS{
			"shared/hive-widget-core.js": {Data: core},
			"plasma/common/README":       {Data: []byte("x")},
			"plasma/cost/metadata.json":  {Data: kdeMeta},
		}},
		"gnome no uuid": {TargetGNOME, fstest.MapFS{
			"shared/hive-widget-core.js": {Data: core},
			"gnome/common/extension.js":  {Data: []byte("//")},
			"gnome/cost/metadata.json":   {Data: []byte(`{}`)},
		}},
		"gnome invalid json": {TargetGNOME, fstest.MapFS{
			"shared/hive-widget-core.js": {Data: core},
			"gnome/common/extension.js":  {Data: []byte("//")},
			"gnome/cost/metadata.json":   {Data: []byte("nope")},
		}},
		"gnome no extension.js": {TargetGNOME, fstest.MapFS{
			"shared/hive-widget-core.js":                      {Data: core},
			"gnome/common/README":                             {Data: []byte("x")},
			"gnome/common/schemas/hive-widget.gschema.xml.in": {Data: []byte("<schemalist/>")},
			"gnome/cost/metadata.json":                        {Data: gnomeMeta},
		}},
		"gnome no settings-schema": {TargetGNOME, fstest.MapFS{
			"shared/hive-widget-core.js":                      {Data: core},
			"gnome/common/extension.js":                       {Data: []byte("//")},
			"gnome/common/schemas/hive-widget.gschema.xml.in": {Data: []byte("<schemalist/>")},
			"gnome/cost/metadata.json":                        {Data: []byte(`{"uuid":"hive-cost@hivecommons.org"}`)},
		}},
		"gnome settings-schema escapes the schemas dir": {TargetGNOME, fstest.MapFS{
			"shared/hive-widget-core.js":                      {Data: core},
			"gnome/common/extension.js":                       {Data: []byte("//")},
			"gnome/common/schemas/hive-widget.gschema.xml.in": {Data: []byte("<schemalist/>")},
			"gnome/cost/metadata.json":                        {Data: []byte(`{"uuid":"hive-cost@hivecommons.org","settings-schema":"../../etc/x"}`)},
		}},
		"gnome no schema template": {TargetGNOME, fstest.MapFS{
			"shared/hive-widget-core.js": {Data: core},
			"gnome/common/extension.js":  {Data: []byte("//")},
			"gnome/cost/metadata.json":   {Data: gnomeMeta},
		}},
	} {
		withAssets(t, tc.fsys)
		if _, err := Render(Config{Target: tc.target, Widget: "cost", HiveURL: "https://h", Key: "k"}); err == nil {
			t.Errorf("%s: Render must refuse", name)
		}
	}
}

func TestAvailableNeedsTheSharedCore(t *testing.T) {
	fsys := fstest.MapFS{"plasma/common/x": {Data: []byte("x")}}
	for _, w := range WidgetIDs() {
		fsys["plasma/"+w+"/metadata.json"] = &fstest.MapFile{Data: []byte("{}")}
	}
	withAssets(t, fsys)
	if Available(TargetKDE) {
		t.Error("a target without the shared core must not be available")
	}
}

func TestRenderRefreshOverrideWins(t *testing.T) {
	pkg, err := Render(Config{Target: TargetGNOME, Widget: "cost", HiveURL: "https://h", Key: "k", RefreshMs: 1234})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := fileOf(pkg, "config.js")
	if want := "export const REFRESH_MS = 1234;"; !strings.Contains(cfg, want) {
		t.Errorf("config missing %q:\n%s", want, cfg)
	}
}

func TestPackageExtension(t *testing.T) {
	for target, want := range map[string]string{TargetKDE: ".plasmoid", TargetGNOME: ".zip"} {
		if got := (Package{Target: target}).Extension(); got != want {
			t.Errorf("Extension(%s) = %q, want %q", target, got, want)
		}
	}
}

func TestWidgetsReturnsACopy(t *testing.T) {
	got := Widgets()
	got[0].ID = "mutated"
	if Widgets()[0].ID == "mutated" {
		t.Error("Widgets must return a copy")
	}
}

func TestArchiveRefusesUnsafeNames(t *testing.T) {
	for _, name := range []string{"../evil", "/abs", ".", "a/../../b"} {
		if _, err := Archive(Package{Files: []File{{Name: name, Contents: "x"}}}); err == nil {
			t.Errorf("Archive must refuse %q", name)
		}
	}
}

func TestInstallCommandRefusesUnknownTargetAndEmptyID(t *testing.T) {
	if _, err := InstallCommand(Package{Target: "other", ID: "ok.id"}, []byte("z")); err == nil {
		t.Error("an unknown target must be refused")
	}
	if _, err := InstallCommand(Package{Target: TargetKDE, ID: ""}, []byte("z")); err == nil {
		t.Error("an empty id must be refused")
	}
}

func TestSafeID(t *testing.T) {
	for id, want := range map[string]bool{
		"": false, "org.hive.cost": true, "hive-cost@hive_1": true,
		"a b": false, "a;b": false, "a$b": false, "é": false,
	} {
		if got := safeID(id); got != want {
			t.Errorf("safeID(%q) = %v, want %v", id, got, want)
		}
	}
}
