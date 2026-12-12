package dashboard

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// TestUbersichtWidgetEveryBuiltinSkin renders the widget's palette under
// every built-in skin (RFC #22969 S-51): the Go side builds each skin's
// /api/widget/skin response with the endpoint's own helpers, and the node
// suite (ubersicht_widget.test.js) lifts the widget's pure palette resolver
// out of the canonical source and runs it against every fixture.
func TestUbersichtWidgetEveryBuiltinSkin(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — widget palette not executed")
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
			"skin":    sk.Metadata.ID,
			"digest":  sk.Digest,
			"dark":    widgetPalette(theme.ModeTokens(th, false)),
			"light":   widgetPalette(theme.ModeTokens(th, true)),
			"fonts":   widgetFonts(th),
			"radius":  widgetSkinRadius(sk),
			"density": widgetSkinDensity(sk),
		})
	}
	fixture, err := json.Marshal(specs)
	if err != nil {
		t.Fatalf("marshalling specs: %v", err)
	}
	path := t.TempDir() + "/widget-skins.json"
	if err := os.WriteFile(path, fixture, 0o600); err != nil {
		t.Fatalf("writing specs fixture: %v", err)
	}
	cmd := exec.Command(node, "--test", "ubersicht_widget.test.js")
	cmd.Env = append(os.Environ(), "HIVE_WIDGET_SPECS="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ubersicht widget node suite failed: %v\n%s", err, out)
	}
}
