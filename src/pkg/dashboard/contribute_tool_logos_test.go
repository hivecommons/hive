package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// #28672: the AI tool tiles on /contribute show the tools' real logos, copied
// from Lobe Icons (MIT) where it has one, and keep the hive's own symbol for the
// tools it has none for. Every logo is inlined, so the page loads nothing from
// outside, and every one can be seen on a light and a dark background.

// lobeCommit is the lobehub/lobe-icons commit the logos were copied from.
const lobeCommit = "c71762f85b4eb965f369de91a1063cd5cebbd623"

// lobeLogos maps an EMB key to its Lobe Icons file and the start of its first
// path, which only that logo has. Codex's pin is the glyph itself: the square
// behind it is dropped on purpose (see TestToolTileLogosAreInlineAndVisibleInLightAndDark).
var lobeLogos = []struct{ key, file, path string }{
	{"claude", "claudecode-color.svg", `d="M20.998 10.949H24v3.102h-3v3.028`},
	{"codex", "codex-color.svg", `d="M9.064 3.344a4.578 4.578 0 012.285-.312`},
	{"copilot", "githubcopilot.svg", `d="M19.245 5.364c1.322 1.36 1.877 3.216`},
	{"cline", "cline.svg", `d="M17.035 3.991c2.75 0 4.98 2.24 4.98 5.003`},
	{"pi", "pi.svg", `d="M1 1h16.5v11H12v5.5H6.5V23H1V1z`},
	{"goose", "goose.svg", `d="M21.595 23.61c1.167-.254 2.405-.944`},
	{"openrouter", "openrouter.svg", `d="M18.654 3.87a5.087 5.087 0 110 10.174`},
	{"vllm", "vllm-color.svg", `d="M0 4.973h9.324V23L0 4.973z"`},
	{"agy", "antigravity-color.svg", `id="lobe-icons-antigravity-0-_R_0_"`},
	{"openhands", "openhands-color.svg", `d="M4.75 6.313c.743 0 1.083.357 1.083 1.94`},
}

// embEntries reads the EMB table out of the rendered page, one entry per key.
func embEntries(t *testing.T) map[string]string {
	t.Helper()
	body := renderContributePage(t)
	start := strings.Index(body, "var EMB={\n")
	if start < 0 {
		t.Fatal("var EMB is missing")
	}
	end := strings.Index(body[start:], "\n};\n")
	if end < 0 {
		t.Fatal("var EMB is not closed")
	}
	out := map[string]string{}
	line := regexp.MustCompile(`^'?([\w-]+)'?:'(<svg .*</svg>)',?$`)
	for _, l := range strings.Split(body[start+len("var EMB={\n"):start+end], "\n") {
		m := line.FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("EMB line is not one key and one inline SVG: %.120s", l)
		}
		out[m[1]] = m[2]
	}
	return out
}

func TestToolTilesShowLobeIconsLogos(t *testing.T) {
	emb := embEntries(t)
	for _, l := range lobeLogos {
		svg, ok := emb[l.key]
		if !ok {
			t.Errorf("EMB has no entry for %s", l.key)
			continue
		}
		if !strings.Contains(svg, l.path) {
			t.Errorf("%s does not show the Lobe Icons logo %s", l.key, l.file)
		}
		if !strings.HasPrefix(svg, `<svg viewBox="0 0 24 24" aria-hidden="true"`) {
			t.Errorf("%s is not a decorative 24x24 inline SVG: %.80s", l.key, svg)
		}
	}
	// Cline had no symbol and fell back to Other's.
	if emb["cline"] == emb["other"] {
		t.Error("Cline still shows the symbol for Other")
	}
}

func TestToolTilesKeepHiveSymbolsWithoutALobeLogo(t *testing.T) {
	emb := embEntries(t)
	for _, key := range []string{"mlx", "litellm", "llm-d", "bob", "watsonx", "omp", "other"} {
		svg, ok := emb[key]
		if !ok {
			t.Errorf("EMB lost the hive symbol for %s", key)
			continue
		}
		if strings.Contains(svg, "lobe-icons") {
			t.Errorf("%s has no Lobe Icons logo but shows one", key)
		}
	}
}

func TestToolTileLogosAreInlineAndVisibleInLightAndDark(t *testing.T) {
	emb := embEntries(t)
	for key, svg := range emb {
		for _, bad := range []string{"http:", "https:", "xlink:href", "<image", "<script", "<foreignObject", " on"} {
			if strings.Contains(svg, bad) {
				t.Errorf("%s contains %q; a tile loads nothing from outside", key, bad)
			}
		}
		// #e6edf3 is the near-white the old Copilot and OpenHands symbols used:
		// it disappears on a light background.
		if strings.Contains(strings.ToLower(svg), "#e6edf3") {
			t.Errorf("%s draws in fixed near-white #e6edf3, which cannot be seen on light", key)
		}
	}
	// The Codex colour logo at Lobe Icons carries an opaque white rounded
	// square behind the glyph; on the near-black dark-skin tile it shows as a
	// white square beside the other logos, so #28672's approved look drops it
	// and keeps the gradient glyph alone. (Antigravity's SVG also contains a
	// fill="#fff", but inside its <mask>, where white means "opaque", not a
	// white shape; Codex's square was a plain path.)
	if strings.Contains(emb["codex"], `fill="#fff"`) {
		t.Error("codex keeps the white square behind the logo, which reads as a white tile in dark skins")
	}
	// The one-colour logos follow the skin's text colour.
	for _, key := range []string{"copilot", "cline", "pi", "goose", "openrouter"} {
		if !strings.Contains(emb[key], `fill="currentColor"`) {
			t.Errorf("%s does not draw in currentColor", key)
		}
	}
}

func TestToolTileLogoSourcesAreRecorded(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "assets", "logos", "SOURCES.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	if !strings.Contains(doc, "lobehub/lobe-icons") || !strings.Contains(doc, lobeCommit) {
		t.Error("SOURCES.md does not name the Lobe Icons repository and commit")
	}
	if !strings.Contains(doc, "lobe-icons/blob/"+lobeCommit+"/LICENSE") {
		t.Error("SOURCES.md does not link the Lobe Icons license at that commit")
	}
	for _, l := range lobeLogos {
		if !strings.Contains(doc, "/"+lobeCommit+"/packages/static-svg/icons/"+l.file) {
			t.Errorf("SOURCES.md does not record the source of %s", l.file)
		}
	}
}
