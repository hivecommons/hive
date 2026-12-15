package linuxwidget

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// widgetReadPaths mirrors the dashboard package's widgetReadPaths
// (src/pkg/dashboard/widget_token.go): the closed set of read-only endpoints a
// widget key is admitted on. It is duplicated here because this package must
// not import the dashboard; keep the two lists in step.
var widgetReadPaths = map[string]bool{
	"/api/widget/summary":         true,
	"/api/widget/skin":            true,
	"/api/widget/activity":        true,
	"/api/widget/cost":            true,
	"/api/widget/governor":        true,
	"/api/widget/contributors":    true,
	"/api/widget/customers":       true,
	"/api/widget/activity-detail": true,
}

var (
	apiPathRE     = regexp.MustCompile(`/api/[A-Za-z0-9_\-/]*`)
	httpMethodRE  = regexp.MustCompile(`['"](POST|PUT|PATCH|DELETE)['"]`)
	keyUseRE      = regexp.MustCompile(`WIDGET_KEY`)
	keyHeaderLine = regexp.MustCompile(`(setRequestHeader|request_headers\.append)\(\s*["']X-Hive-Widget-Token["']\s*,\s*Cfg\.WIDGET_KEY\s*\)`)
)

func widgetSources(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := fs.WalkDir(assetFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(p, ".qml") && !strings.HasSuffix(p, ".js") {
			return nil
		}
		data, err := fs.ReadFile(assetFS, p)
		if err != nil {
			return err
		}
		out[p] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("walking assets: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no widget sources found")
	}
	return out
}

// TestSourcesCallOnlyReadOnlyWidgetEndpoints proves, without a desktop, that
// the Linux widgets only read: every /api path they name is a read-only
// widget path (never the full /api/status), they use no write method, they
// never send Authorization, and the key appears only as the
// X-Hive-Widget-Token header value.
func TestSourcesCallOnlyReadOnlyWidgetEndpoints(t *testing.T) {
	for name, src := range widgetSources(t) {
		for _, p := range apiPathRE.FindAllString(src, -1) {
			if !widgetReadPaths[p] {
				t.Errorf("%s names %s, which is not a read-only widget path", name, p)
			}
		}
		if strings.Contains(src, "/api/status") {
			t.Errorf("%s calls the full /api/status, which a widget key cannot read", name)
		}
		if strings.Contains(strings.ToLower(src), "authorization") {
			t.Errorf("%s mentions Authorization: the key travels only in X-Hive-Widget-Token", name)
		}
		if m := httpMethodRE.FindString(src); m != "" {
			t.Errorf("%s uses the write method %s: Linux widgets only read", name, m)
		}
		for i, line := range strings.Split(src, "\n") {
			if keyUseRE.MatchString(line) && !keyHeaderLine.MatchString(line) {
				t.Errorf("%s:%d uses the widget key outside the X-Hive-Widget-Token header: %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// TestEveryDesktopSourceSendsTheKeyHeader keeps the scan above honest: each
// desktop's polling file must actually send the header it checks for.
func TestEveryDesktopSourceSendsTheKeyHeader(t *testing.T) {
	src := widgetSources(t)
	for _, name := range []string{"plasma/common/contents/ui/main.qml", "gnome/common/extension.js"} {
		body, ok := src[name]
		if !ok {
			t.Errorf("%s is missing", name)
			continue
		}
		if !keyHeaderLine.MatchString(body) {
			t.Errorf("%s does not send the key in X-Hive-Widget-Token", name)
		}
		if !strings.Contains(body, `"GET"`) && !strings.Contains(body, `'GET'`) {
			t.Errorf("%s does not issue GET requests", name)
		}
	}
}

// TestSharedCoreStaysPlainScript guards the one-source, two-dialect rule: the
// core has no module syntax and no desktop or DOM API, so the renderer's
// one-line wrappers are all it needs on either desktop.
func TestSharedCoreStaysPlainScript(t *testing.T) {
	data, err := fs.ReadFile(assetFS, corePath)
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	if !strings.Contains(src, "var HiveWidgetCore") {
		t.Fatal("the core must declare var HiveWidgetCore")
	}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*import\s`),
		regexp.MustCompile(`(?m)^\s*export\s`),
		regexp.MustCompile(`\brequire\(`),
		regexp.MustCompile(`\b(window|document|XMLHttpRequest|Soup|imports)\b`),
	} {
		if loc := re.FindStringIndex(src); loc != nil {
			t.Errorf("the core must stay plain script; found %q", src[loc[0]:loc[1]])
		}
	}
}

// preferredRepRE matches the Planar form-factor binding: a desktop applet must
// request the full card instead of leaving the choice to Plasma's size switch
// (#23878).
var preferredRepRE = regexp.MustCompile(`preferredRepresentation:\s*Plasmoid\.formFactor\s*===\s*PlasmaCore\.Types\.Planar\s*\?\s*fullRepresentation\s*:\s*compactRepresentation`)

// TestPlasmaWidgetShowsFullCardOnDesktop pins the desktop representation so a
// freshly added KDE widget shows the full card rather than only its compact
// line in an empty frame. Plasma's default size for a new desktop applet can
// fall below switchWidth/switchHeight, and without a preferredRepresentation
// the size switch picked compact (#23878).
func TestPlasmaWidgetShowsFullCardOnDesktop(t *testing.T) {
	src, ok := widgetSources(t)["plasma/common/contents/ui/main.qml"]
	if !ok {
		t.Fatal("plasma/common/contents/ui/main.qml is missing")
	}
	if !strings.Contains(src, "import org.kde.plasma.core as PlasmaCore") {
		t.Error("main.qml must import org.kde.plasma.core as PlasmaCore to name the Planar form factor")
	}
	if !preferredRepRE.MatchString(src) {
		t.Error("main.qml must set preferredRepresentation to fullRepresentation for the Planar form factor so a desktop widget shows the full card")
	}
	for _, want := range []string{"switchWidth: 220", "switchHeight: 80"} {
		if !strings.Contains(src, want) {
			t.Errorf("main.qml must set %q, the full card's minimum size, so a small desktop widget stays on the full card", want)
		}
	}
}
