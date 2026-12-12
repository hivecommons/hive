package skin

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestImportDTCGW3CFormat(t *testing.T) {
	// The W3C DTCG shape: $value/$type on tokens and groups, an alias, and
	// composite typography.
	raw := `{
	  "color": {
	    "$type": "color",
	    "brand": { "$value": "#f4c75f" },
	    "surface": { "$value": "{color.dark-base}" },
	    "dark-base": { "$value": "#0b0a07" },
	    "surface-2": { "$value": "#deadbeef" },
	    "text": { "$value": "#e8e2d4" },
	    "muted": { "$value": "#9aa0a6" },
	    "success": { "$value": "#2ecc71" },
	    "fancy-gradient": { "$value": "linear-gradient(red, blue)" }
	  },
	  "space": {
	    "$type": "dimension",
	    "2": { "$value": "4px" },
	    "5": { "$value": "0.75rem" },
	    "sm": { "$value": "8px" }
	  },
	  "font": {
	    "ui": { "$type": "fontFamily", "$value": ["Inter", "system-ui"] },
	    "mono": { "$type": "fontFamily", "$value": "JetBrains Mono" }
	  }
	}`
	imp, err := ImportDTCG([]byte(raw))
	if err != nil {
		t.Fatalf("ImportDTCG: %v", err)
	}
	want := map[string]string{
		"--brand":      "#f4c75f",
		"--surface-0":  "#0b0a07",
		"--surface-2":  "#deadbe",
		"--text":       "#e8e2d4",
		"--text-muted": "#9aa0a6",
		"--status-ok":  "#2ecc71",
		"--sp-2":       "4px",
		"--sp-5":       "12px",
	}
	for name, value := range want {
		if imp.Tokens[name] != value {
			t.Errorf("tokens[%s] = %q, want %q", name, imp.Tokens[name], value)
		}
	}
	if imp.Fonts["ui"] != "Inter, system-ui" {
		t.Errorf("fonts.ui = %q, want %q", imp.Fonts["ui"], "Inter, system-ui")
	}
	if imp.Fonts["mono"] != "JetBrains Mono" {
		t.Errorf("fonts.mono = %q, want %q", imp.Fonts["mono"], "JetBrains Mono")
	}
	// The alias resolved through the dark-base token, not left as a brace
	// reference; the unmappable gradient and named spacing rung are
	// reported, not silently dropped.
	for _, path := range []string{"color.brand", "color.surface", "space.2"} {
		found := false
		for _, m := range imp.Matched {
			if m == path {
				found = true
			}
		}
		if !found {
			t.Errorf("%s missing from matched: %v", path, imp.Matched)
		}
	}
	for _, path := range []string{"color.fancy-gradient", "space.sm"} {
		found := false
		for _, s := range imp.Skipped {
			if s == path {
				found = true
			}
		}
		if !found {
			t.Errorf("%s missing from skipped: %v", path, imp.Skipped)
		}
	}
}

func TestImportDTCGTokensStudioFormat(t *testing.T) {
	// Tokens Studio exports use value/type without the dollar prefix.
	raw := `{
	  "color": {
	    "primary": { "value": "#0055ff", "type": "color" },
	    "background": { "value": "#ffffff", "type": "color" }
	  },
	  "typography": {
	    "body": { "value": { "fontFamily": ["Roboto", "sans-serif"], "fontSize": "16px" }, "type": "typography" }
	  }
	}`
	imp, err := ImportDTCG([]byte(raw))
	if err != nil {
		t.Fatalf("ImportDTCG: %v", err)
	}
	if imp.Tokens["--brand"] != "#0055ff" {
		t.Errorf("--brand = %q, want #0055ff", imp.Tokens["--brand"])
	}
	if imp.Tokens["--surface-0"] != "#ffffff" {
		t.Errorf("--surface-0 = %q, want #ffffff", imp.Tokens["--surface-0"])
	}
	if imp.Fonts["ui"] != "Roboto, sans-serif" {
		t.Errorf("fonts.ui = %q, want the typography family", imp.Fonts["ui"])
	}
}

func TestImportDTCGOnlyEmitsAllowlistedTokens(t *testing.T) {
	raw := `{"color": {"chart-1": {"$value": "#ff0000"}, "purple-rain": {"$value": "#7f00ff"}}}`
	imp, err := ImportDTCG([]byte(raw))
	if err != nil {
		t.Fatalf("ImportDTCG: %v", err)
	}
	if len(imp.Tokens) != 0 {
		t.Errorf("tokens = %v, want none: unknown names must not be invented", imp.Tokens)
	}
}

func TestImportDTCGRefusesBadInput(t *testing.T) {
	if _, err := ImportDTCG([]byte(`not json`)); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	if _, err := ImportDTCG([]byte(`[1,2,3]`)); err == nil {
		t.Fatal("a JSON array accepted; the root must be an object")
	}
	if _, err := ImportDTCG(nil); err == nil {
		t.Fatal("empty payload accepted")
	}
}

func TestImportDTCGBoundsAndCycles(t *testing.T) {
	// An alias cycle must fail closed rather than spin.
	cyclic := `{"color": {"a": {"$value": "{color.b}"}, "b": {"$value": "{color.a}"}}}`
	if _, err := ImportDTCG([]byte(cyclic)); err != nil {
		t.Fatalf("cycle handling failed outright: %v", err)
	}
	imp, err := ImportDTCG([]byte(cyclic))
	if err != nil {
		t.Fatalf("ImportDTCG: %v", err)
	}
	if len(imp.Tokens) != 0 {
		t.Errorf("a cyclic alias produced tokens: %v", imp.Tokens)
	}
	// A payload over the byte bound is refused before parsing.
	big := `{"color":{"a":{"$value":"` + strings.Repeat("f", MaxDTCGBytes) + `"}}}`
	if _, err := ImportDTCG([]byte(big)); err == nil {
		t.Fatal("oversized payload accepted")
	}
}

func TestImportDTCGReportListsAreBounded(t *testing.T) {
	group := map[string]any{}
	colours := map[string]any{}
	for i := 0; i < maxDTCGReportEntries*3; i++ {
		colours[("zz" + string(rune('a'+i%26)) + string(rune('a'+i/26)))] = map[string]any{"$value": "#123456"}
	}
	group["color"] = colours
	raw, _ := json.Marshal(group)
	imp, err := ImportDTCG(raw)
	if err != nil {
		t.Fatalf("ImportDTCG: %v", err)
	}
	if len(imp.Skipped) > maxDTCGReportEntries {
		t.Fatalf("skipped list has %d entries, want at most %d", len(imp.Skipped), maxDTCGReportEntries)
	}
}

func TestNormaliseHexAndDimension(t *testing.T) {
	cases := map[string]string{"#abc": "#aabbcc", "#AABBCC": "#aabbcc", "#aabbccdd": "#aabbcc", "#aabbcc": "#aabbcc"}
	for in, want := range cases {
		if got := normaliseHex(in); got != want {
			t.Errorf("normaliseHex(%q) = %q, want %q", in, got, want)
		}
	}
	dims := map[string]string{"4px": "4px", "0.75rem": "12px", "2": "2px", "1.5rem": "24px", "-2px": "-2px"}
	for in, want := range dims {
		if got := normaliseDimension(in); got != want {
			t.Errorf("normaliseDimension(%q) = %q, want %q", in, got, want)
		}
	}
	if got := sanitiseFontStack(`Evil Font<script>; {}`); strings.ContainsAny(got, "<>;{}") {
		t.Errorf("sanitiseFontStack let dangerous characters through: %q", got)
	}
}
