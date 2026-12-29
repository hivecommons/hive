package dashboard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// oneSectionSkin is one shipped skin as one_section.test.js reads it: the
// layout the server compiles for each device.
type oneSectionSkin struct {
	ID      string                   `json:"id"`
	Layouts skin.LayoutsByFormFactor `json:"layouts"`
}

// TestOneSectionLayout runs one_section.test.js: the layout that shows one
// dashboard section at a time (hivecommons/hive#27845), its routing, which
// sections load and draw, each section's scroll place, the Overview tiles,
// the setting, the overlays, and the long page unchanged with the setting
// off. Every skin in the binary is compiled here and run through it, so a
// skin added later is covered without touching the test.
func TestOneSectionLayout(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the one-section layout was NOT executed by this run")
	}
	builtins, err := skin.Builtins()
	if err != nil {
		t.Fatalf("load the shipped skins: %v", err)
	}
	const spoke = "spoke"
	var skins []oneSectionSkin
	for _, s := range builtins {
		if !s.HasSurface(spoke) {
			continue
		}
		_, layouts, _, err := skin.CompileCSS(&s, spoke)
		if err != nil {
			t.Fatalf("compile %s: %v", s.Metadata.ID, err)
		}
		skins = append(skins, oneSectionSkin{ID: s.Metadata.ID, Layouts: layouts})
	}
	if len(skins) == 0 {
		t.Fatal("no shipped skin was compiled")
	}
	data, err := json.Marshal(skins)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "skins.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "--test", "one_section.test.js")
	cmd.Env = append(os.Environ(), "HIVE_SKIN_LAYOUTS="+file)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("one-section suite failed: %v\n%s", err, out)
	}
}
