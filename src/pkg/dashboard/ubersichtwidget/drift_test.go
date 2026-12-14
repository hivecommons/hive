package ubersichtwidget

import (
	"crypto/sha256"
	"os"
	"strings"
	"testing"
)

// TestEmbeddedWidgetMatchesAuthoringCopy fails when the embedded widget
// source drifts from the authoring copy at dashboard/ubersicht/. Both must
// be edited together (or the authoring copy regenerated into src/), the
// same contract webassets/trackerrow keeps with its shared asset. The test
// skips when the repository tree is not present (a module-only checkout).
func TestEmbeddedWidgetMatchesAuthoringCopy(t *testing.T) {
	for _, name := range Names() {
		file := name + ".widget.jsx"
		authoring := "../../../dashboard/ubersicht/" + file
		data, err := os.ReadFile(authoring)
		if err != nil {
			if os.IsNotExist(err) {
				t.Skip("authoring widget copy not present (module-only checkout)")
			}
			t.Fatalf("reading %s: %v", authoring, err)
		}
		embedded, ok := widgetSources[name]
		if !ok {
			t.Fatalf("%s: no embedded source", name)
		}
		if string(data) != embedded {
			t.Fatalf("embedded %s differs from %s — copy the authoring file into src/pkg/dashboard/ubersichtwidget/ in the same change", file, authoring)
		}
	}
}

// TestSourceForRewritesVersionMarker: the endpoint serves the digest it also
// returns in the header, and the served body carries the matching marker
// line. The digest itself must not depend on the marker's value.
func TestSourceForRewritesVersionMarker(t *testing.T) {
	for _, name := range Names() {
		src, digest, ok := SourceFor(name)
		if !ok {
			t.Fatalf("%s: SourceFor reported unknown", name)
		}
		if len(digest) != sha256.Size*2 {
			t.Fatalf("%s: digest = %q, want %d hex chars", name, digest, sha256.Size*2)
		}
		want := VersionMarkerPrefix + " sha256:" + digest
		if !strings.Contains(src, want) {
			t.Errorf("%s: served source is missing %q", name, want)
		}
		if strings.Contains(src, "sha256:unknown") {
			t.Errorf("%s: served source still carries the authoring placeholder", name)
		}
		// Stable across calls and equal to the marker-independent digest.
		if _, again, _ := SourceFor(name); again != digest {
			t.Errorf("%s: digest is not stable", name)
		}
	}
	if _, _, ok := SourceFor(""); ok {
		t.Error("empty name must not resolve")
	}
	if _, _, ok := SourceFor("../etc/passwd"); ok {
		t.Error("a path-shaped name must not resolve")
	}
	if _, _, ok := SourceFor("hive-status/../activity"); ok {
		t.Error("a traversal-shaped name must not resolve")
	}
}

// TestRenderBakesConfiguration covers the export substitution: every
// configuration line is rewritten, the rest of the file is untouched, and a
// missing header line is an error rather than a silently misconfigured
// export.
func TestRenderBakesConfiguration(t *testing.T) {
	cfg := Config{
		HiveURL:     "https://hive.example.com",
		WidgetToken: "hwt_testtoken",
		SkinMode:    "hive/nord@1.0.0",
		Panels:      []string{"agents"},
	}
	out, err := Render(cfg)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{
		`const HIVE_URL = "https://hive.example.com";`,
		`const WIDGET_TOKEN = "hwt_testtoken";`,
		`const SKIN_MODE = "hive/nord@1.0.0";`,
		`const PANELS = ["agents"];`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered widget missing %s", want)
		}
	}
	// The authoring placeholders must be gone.
	for _, stale := range []string{`const HIVE_URL = "";`, `const SKIN_MODE = "follow";`, `const PANELS = ["governor", "agents", "repos"];`} {
		if strings.Contains(out, stale) {
			t.Errorf("rendered widget still carries the authoring placeholder %s", stale)
		}
	}
	// The body is untouched.
	if !strings.Contains(out, "export const render") {
		t.Error("rendered widget lost its render export")
	}
}

// TestKnownAndDigestLine pins the small accessors the source endpoint and the
// auth allowlist share, including their unknown-name branches.
func TestKnownAndDigestLine(t *testing.T) {
	if !Known("hive-status") {
		t.Error("hive-status must be known")
	}
	if Known("nope") {
		t.Error("an unknown name must not be known")
	}
	if Known("") {
		t.Error("the empty name must not be known")
	}
	if got := DigestLine("nope"); got != "" {
		t.Errorf("DigestLine(unknown) = %q, want empty", got)
	}
	if got := DigestLine("activity"); !strings.HasPrefix(got, VersionMarkerPrefix+" sha256:") {
		t.Errorf("DigestLine(activity) = %q, want the marker prefix and digest", got)
	}
	names := Names()
	if len(names) != len(widgetSources) {
		t.Errorf("Names() returned %d names, want %d", len(names), len(widgetSources))
	}
	for i := 1; i < len(names); i++ {
		if names[i-1] > names[i] {
			t.Errorf("Names() is not sorted: %q before %q", names[i-1], names[i])
		}
	}
	if len(names) == 0 || names[0] != "activity" {
		t.Errorf("Names()[0] = %v, want activity", names)
	}
}

// TestRenderStampsVersionMarker: an exported file carries the same release
// marker the source endpoint serves, so its updater compares equal on the
// first run instead of rewriting the freshly exported file.
func TestRenderStampsVersionMarker(t *testing.T) {
	out, err := Render(Config{HiveURL: "https://hive.example.com", WidgetToken: "hwt_x"})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(out, DigestLine("hive-status")) {
		t.Errorf("rendered widget is missing %q", DigestLine("hive-status"))
	}
	if strings.Contains(out, "sha256:unknown") {
		t.Error("rendered widget still carries the authoring placeholder marker")
	}
	if got := Digest("hive-status"); got == "" {
		t.Error("hive-status has no digest")
	}
	if Digest("nope") != "" {
		t.Error("an unknown widget must have no digest")
	}
}

// TestRenderDefaults covers the follow-mode default and the full panel list.
func TestRenderDefaults(t *testing.T) {
	out, err := Render(Config{HiveURL: "http://localhost:3001", WidgetToken: "hwt_x"})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(out, `const SKIN_MODE = "follow";`) {
		t.Error("empty SkinMode must default to follow")
	}
	if !strings.Contains(out, `const PANELS = ["governor","agents","repos"];`) {
		t.Error("empty Panels must default to every panel")
	}
}

// TestRenderRequiresHiveURL keeps an unconfigured export from producing a
// widget that polls a relative URL.
func TestRenderRequiresHiveURL(t *testing.T) {
	if _, err := Render(Config{}); err == nil {
		t.Error("Render must refuse an empty HiveURL")
	}
}

// TestWidgetPaletteFunctionPresent guards the marker pair the node test
// (dashboard package, ubersicht_widget.test.js) extracts the pure palette
// function with; a renamed marker would silently stop that test from
// exercising the real widget code.
func TestWidgetPaletteFunctionPresent(t *testing.T) {
	for _, marker := range []string{"// hive-widget-palette:start", "// hive-widget-palette:end"} {
		if !strings.Contains(source, marker) {
			t.Errorf("widget source lost the %s marker", marker)
		}
	}
}

// TestSourceReturnsEmbeddedCopy pins the Source accessor: the export path
// serves exactly the embedded bytes.
func TestSourceReturnsEmbeddedCopy(t *testing.T) {
	got := Source()
	if got == "" {
		t.Fatal("Source() returned an empty widget source")
	}
	if got != source {
		t.Error("Source() must return the embedded copy verbatim")
	}
}

// TestRenderRefusesMissingConfigurationLine covers the guard that refuses to
// export when a widget refactor dropped one of the four configuration lines:
// the substitution must error rather than ship a misconfigured file. The
// embedded source is swapped for a truncated copy for the duration of the
// test and restored afterwards.
func TestRenderRefusesMissingConfigurationLine(t *testing.T) {
	saved := source
	defer func() { source = saved }()
	for _, line := range []string{
		`const HIVE_URL = "";`,
		`const WIDGET_TOKEN = "";`,
		`const SKIN_MODE = "follow";`,
		`const PANELS = ["governor", "agents", "repos"];`,
	} {
		source = strings.Replace(saved, line, "", 1)
		if _, err := Render(Config{HiveURL: "https://hive.example.com", WidgetToken: "hwt_x"}); err == nil {
			t.Errorf("Render must refuse a widget source missing %q", line)
		}
	}
}

// TestRenderNamedBakesConfigurationForEveryShippedWidget covers the
// per-widget export path: each allowlisted name renders its own source with
// the origin, token, skin mode and that widget's release digest, and none
// ships the authoring version placeholder.
func TestRenderNamedBakesConfigurationForEveryShippedWidget(t *testing.T) {
	cfg := Config{HiveURL: "https://hive.example.com", WidgetToken: "hwt_named"}
	for _, name := range Names() {
		out, err := RenderNamed(name, cfg)
		if err != nil {
			t.Fatalf("%s: RenderNamed: %v", name, err)
		}
		for _, want := range []string{
			`const HIVE_URL = "https://hive.example.com";`,
			`const WIDGET_TOKEN = "hwt_named";`,
			`const SKIN_MODE = "follow";`,
			DigestLine(name),
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: rendered widget missing %q", name, want)
			}
		}
		if strings.Contains(out, "sha256:unknown") {
			t.Errorf("%s: rendered widget still carries the authoring version placeholder", name)
		}
		// The focused widgets have no PANELS line; RenderNamed must leave
		// whichever panel setting the source carries alone.
		if name != "hive-status" && strings.Contains(out, "const PANELS = ") {
			t.Errorf("%s: RenderNamed must not inject a PANELS line", name)
		}
	}
}

// TestRenderNamedUnknown: a name outside the allowlist is an error, never a
// best-effort render of another widget.
func TestRenderNamedUnknown(t *testing.T) {
	for _, name := range []string{"", "nope", "../etc/passwd", "hive-status/../activity"} {
		if _, err := RenderNamed(name, Config{HiveURL: "https://hive.example.com", WidgetToken: "hwt_x"}); err == nil {
			t.Errorf("RenderNamed(%q) must refuse an unknown widget", name)
		}
	}
}

// TestRenderNamedRequiresHiveURL keeps an unconfigured per-widget export from
// producing a widget that polls a relative URL.
func TestRenderNamedRequiresHiveURL(t *testing.T) {
	if _, err := RenderNamed("activity", Config{}); err == nil {
		t.Error("RenderNamed must refuse an empty HiveURL")
	}
}
