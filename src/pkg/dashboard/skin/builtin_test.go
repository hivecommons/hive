package skin

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// Every theme preset must wrap into a valid hive/<id> skin whose CSS is
// byte-identical to the theme's own (gate G1: zero visual change), and the
// authored launch collection rides along behind it.
func TestBuiltinsWrapEveryPresetByteIdentical(t *testing.T) {
	skins, err := Builtins()
	if err != nil {
		t.Fatalf("Builtins: %v", err)
	}
	cat := theme.Catalog()
	launch, err := Launchskins()
	if err != nil {
		t.Fatalf("Launchskins: %v", err)
	}
	if len(skins) != len(cat)+len(launch) {
		t.Fatalf("Builtins returned %d skins for %d presets and %d launch skins", len(skins), len(cat), len(launch))
	}
	for _, th := range cat {
		id := BuiltinOwner + "/" + th.ID
		sk, ok := Builtin(id)
		if !ok {
			t.Fatalf("Builtin(%q) not found", id)
		}
		if err := Validate(&sk); err != nil {
			t.Errorf("%s does not validate: %v", id, err)
		}
		want, err := theme.CSS(th)
		if err != nil {
			t.Fatalf("theme.CSS(%s): %v", th.ID, err)
		}
		got, err := CSS(sk)
		if err != nil {
			t.Fatalf("CSS(%s): %v", id, err)
		}
		if got != want {
			t.Errorf("%s CSS differs from theme %s CSS", id, th.ID)
		}
		d, err := Digest(&sk)
		if err != nil || d != sk.Digest {
			t.Errorf("%s digest %q, recomputed %q (%v)", id, sk.Digest, d, err)
		}
	}
}

func TestBuiltinResolvesRefsAndAliases(t *testing.T) {
	for _, ref := range []string{"hive/nord", "hive/nord@1.0.0", "nord", " hive/nord "} {
		sk, ok := Builtin(ref)
		if !ok || sk.Metadata.ID != "hive/nord" {
			t.Errorf("Builtin(%q) = %q, %v; want hive/nord", ref, sk.Metadata.ID, ok)
		}
	}
	if sk, ok := Builtin("openclaw"); !ok || sk.Metadata.ID != "hive/hive-dark" {
		t.Errorf("legacy alias openclaw = %q, %v; want hive/hive-dark", sk.Metadata.ID, ok)
	}
	for _, ref := range []string{"", "hive/nope", "someone/nord", "hive/nord@2.0.0", "local/overrides"} {
		if _, ok := Builtin(ref); ok {
			t.Errorf("Builtin(%q) resolved, want not found", ref)
		}
	}
	if _, ok := Builtin(DefaultID); !ok {
		t.Errorf("default skin %s is not a built-in", DefaultID)
	}
}

func TestBuiltinSurfacesFollowThemeScopes(t *testing.T) {
	if got := themeSurfaces(nil); len(got) != 1 || got[0] != "spoke" {
		t.Errorf("no scopes -> %v, want [spoke]", got)
	}
	got := themeSurfaces([]string{"dashboard", "contributor", "dashboard"})
	if strings.Join(got, ",") != "spoke,contributor" {
		t.Errorf("dashboard+contributor -> %v", got)
	}
	sk := Skin{Metadata: Metadata{Surfaces: []string{"contributor"}}}
	if sk.HasSurface("spoke") || !sk.HasSurface("contributor") || !sk.HasSurface("") {
		t.Errorf("HasSurface wrong for contributor-only skin")
	}
}

func TestResolvedThemeLayersOnBase(t *testing.T) {
	base, ok := theme.Builtin("nord")
	if !ok {
		t.Fatal("nord preset missing")
	}
	sk := Skin{Spec: Spec{Theme: ThemeSpec{Base: "nord", Theme: theme.Theme{
		ID:     "mine",
		Tokens: map[string]string{"--accent": "#123456"},
	}}}}
	th, err := ResolvedTheme(sk)
	if err != nil {
		t.Fatalf("ResolvedTheme: %v", err)
	}
	if th.ID != "mine" || th.Tokens["--accent"] != "#123456" {
		t.Errorf("own id/token not applied: %s %q", th.ID, th.Tokens["--accent"])
	}
	for k, v := range base.Tokens {
		if k != "--accent" && th.Tokens[k] != v {
			t.Errorf("base token %s = %q, want %q", k, th.Tokens[k], v)
		}
	}
	if base.Tokens["--accent"] == "#123456" {
		t.Fatal("base preset was mutated")
	}
	if _, err := ResolvedTheme(Skin{Spec: Spec{Theme: ThemeSpec{Base: "no-such"}}}); err == nil {
		t.Error("unknown base resolved without error")
	}
}
