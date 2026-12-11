package ubersichtwidget

import (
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
	authoring := "../../../dashboard/ubersicht/hive-status.widget.jsx"
	data, err := os.ReadFile(authoring)
	if err != nil {
		if os.IsNotExist(err) {
			t.Skip("authoring widget copy not present (module-only checkout)")
		}
		t.Fatalf("reading %s: %v", authoring, err)
	}
	if string(data) != source {
		t.Fatalf("embedded hive-status.widget.jsx differs from %s — copy the authoring file into src/pkg/dashboard/ubersichtwidget/ in the same change", authoring)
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
