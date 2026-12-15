package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// TestLinuxWidgetCoreEveryBuiltinSkinAndPanel drives the node suite for the
// Linux widgets' shared logic core (#23679). Go builds the inputs from the
// real code: the /api/widget/skin response of every built-in skin (with the
// endpoint's own helpers) and the response of every read-only widget panel
// the Linux widgets poll, recorded from the handlers. The node suite
// (linux_widget_core.test.js) loads the embedded core and checks that every
// skin gives a complete light and dark palette and every recorded panel
// parses into a card.
func TestLinuxWidgetCoreEveryBuiltinSkinAndPanel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: Linux widget core not executed")
	}
	builtins, err := skin.Builtins()
	if err != nil {
		t.Fatalf("built-in skins: %v", err)
	}
	if len(builtins) == 0 {
		t.Fatal("no built-in skins found")
	}
	specs := make([]map[string]any, 0, len(builtins))
	for _, sk := range builtins {
		th, err := skin.ResolvedTheme(sk)
		if err != nil {
			t.Fatalf("resolving %s: %v", sk.Metadata.ID, err)
		}
		specs = append(specs, map[string]any{
			"target":  widgetTargetKDE,
			"skin":    sk.Metadata.ID,
			"digest":  sk.Digest,
			"dark":    widgetPalette(theme.ModeTokens(th, false)),
			"light":   widgetPalette(theme.ModeTokens(th, true)),
			"fonts":   widgetFonts(th),
			"radius":  widgetSkinRadius(sk),
			"density": widgetSkinDensity(sk),
		})
	}

	s := govServer(t)
	routes := map[string]func(*Server, http.ResponseWriter, *http.Request){
		widgetSummaryPath: (*Server).handleWidgetSummary,
	}
	for path, h := range widgetPanelRoutes {
		routes[path] = h
	}
	payloads := map[string]json.RawMessage{}
	for path, h := range routes {
		rec := httptest.NewRecorder()
		h(s, rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		payloads[path] = json.RawMessage(rec.Body.Bytes())
	}

	fixture, err := json.Marshal(map[string]any{"skins": specs, "payloads": payloads})
	if err != nil {
		t.Fatalf("marshalling fixture: %v", err)
	}
	path := t.TempDir() + "/linux-widget-fixtures.json"
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatalf("writing fixture: %v", err)
	}
	cmd := exec.Command(node, "--test", "linux_widget_core.test.js")
	cmd.Env = append(os.Environ(), "HIVE_LINUX_WIDGET_FIXTURES="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Linux widget core node suite failed: %v\n%s", err, out)
	}
}
