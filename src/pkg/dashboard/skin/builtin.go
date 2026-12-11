package skin

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// BuiltinOwner is the reserved owner of every skin shipped in the binary.
const BuiltinOwner = "hive"

// BuiltinVersion is the version every wrapped theme preset carries. A preset
// edit ships with a hive release, so the release, not this number, tells two
// copies apart; the digest still changes with the bytes.
const BuiltinVersion = "1.0.0"

// BuiltinLicense is the default licence for skins (ADR-0102 open question 4).
const BuiltinLicense = "CC-BY-4.0"

// DefaultID is the skin a viewer gets when nothing else is chosen, and the
// safe-mode skin behind ?skin=off.
const DefaultID = BuiltinOwner + "/" + theme.DefaultDarkID

// themeScopeSurfaces maps a theme's scopes to the skin surfaces they cover.
var themeScopeSurfaces = map[string]string{
	"dashboard":   "spoke",
	"contributor": "contributor",
}

// FromTheme wraps a built-in theme preset as the skin hive/<theme id>. The
// theme is carried unchanged in spec.theme, so CSS(FromTheme(th)) is
// byte-identical to theme.CSS(th).
func FromTheme(th theme.Theme) (Skin, error) {
	s := Skin{
		APIVersion: APIVersion,
		Kind:       KindSkin,
		Metadata: Metadata{
			ID:          BuiltinOwner + "/" + th.ID,
			Name:        th.Name,
			Version:     BuiltinVersion,
			Description: th.Description,
			Author:      th.Author,
			License:     BuiltinLicense,
			Surfaces:    themeSurfaces(th.Scopes),
		},
		Spec: Spec{Theme: ThemeSpec{Theme: th}},
	}
	d, err := Digest(&s)
	if err != nil {
		return Skin{}, fmt.Errorf("digest built-in skin %s: %w", s.Metadata.ID, err)
	}
	s.Digest = d
	return s, nil
}

func themeSurfaces(scopes []string) []string {
	if len(scopes) == 0 {
		return []string{"spoke"}
	}
	var out []string
	for _, sc := range scopes {
		if sfc, ok := themeScopeSurfaces[sc]; ok && !slices.Contains(out, sfc) {
			out = append(out, sfc)
		}
	}
	if len(out) == 0 {
		return []string{"spoke"}
	}
	return out
}

// Builtins returns every first-party skin sorted by id: the theme presets
// wrapped as skins plus the authored launch collection. A preset or document
// that cannot be wrapped is reported, not skipped, so the catalogue test
// fails loudly.
func Builtins() ([]Skin, error) {
	if err := theme.CatalogError(); err != nil {
		return nil, err
	}
	cat := theme.Catalog()
	launch, err := Launchskins()
	if err != nil {
		return nil, err
	}
	out := make([]Skin, 0, len(cat)+len(launch))
	for _, th := range cat {
		s, err := FromTheme(th)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	out = append(out, launch...)
	slices.SortFunc(out, func(a, b Skin) int { return strings.Compare(a.Metadata.ID, b.Metadata.ID) })
	return out, nil
}

// Builtin resolves a built-in skin by id. It accepts hive/<theme>,
// hive/<theme>@1.0.0 and, as the theme alias, a bare theme id (including
// legacy theme aliases), so ?skin=nord and ?theme=nord mean the same thing.
// The authored launch skins (hive/mixtape-2000, hive/wallboard, ...) resolve
// the same way, as a full id, a pinned version or a bare slug.
func Builtin(ref string) (Skin, bool) {
	id, version, _ := strings.Cut(strings.TrimSpace(ref), "@")
	if version != "" && version != BuiltinVersion {
		return Skin{}, false
	}
	owner, slug, hasOwner := strings.Cut(id, "/")
	if !hasOwner {
		slug = owner
	} else if owner != BuiltinOwner {
		return Skin{}, false
	}
	if th, ok := theme.Builtin(slug); ok {
		s, err := FromTheme(th)
		if err != nil {
			return Skin{}, false
		}
		return s, true
	}
	return launchBuiltin(slug)
}

// HasSurface reports whether s applies to surface; an empty surface matches.
func (s Skin) HasSurface(surface string) bool {
	if surface == "" {
		return true
	}
	if len(s.Metadata.Surfaces) == 0 {
		return surface == "spoke"
	}
	return slices.Contains(s.Metadata.Surfaces, surface)
}

// CSS compiles the look of a skin. Today that is exactly the theme CSS of
// spec.theme (gate G1: zero visual change); feel, chrome and layouts join it
// as the items that compile them land.
func CSS(s Skin) (string, error) {
	th, err := ResolvedTheme(s)
	if err != nil {
		return "", err
	}
	return theme.CSS(th)
}

// ResolvedTheme returns spec.theme with spec.theme.base, when set, as the
// preset the skin's own tokens, fonts, background and CSS are layered on.
func ResolvedTheme(s Skin) (theme.Theme, error) {
	th := s.Spec.Theme.Theme
	base := strings.TrimSpace(s.Spec.Theme.Base)
	if base == "" {
		return th, nil
	}
	b, ok := theme.Builtin(base)
	if !ok {
		return theme.Theme{}, fmt.Errorf("unknown base theme %q", base)
	}
	out := b
	if th.ID != "" {
		out.ID = th.ID
	}
	if th.Name != "" {
		out.Name = th.Name
	}
	out.Tokens = mergeTokens(b.Tokens, th.Tokens)
	out.LightTokens = mergeTokens(b.LightTokens, th.LightTokens)
	if th.Fonts.UI != "" {
		out.Fonts.UI = th.Fonts.UI
	}
	if th.Fonts.Mono != "" {
		out.Fonts.Mono = th.Fonts.Mono
	}
	if th.Background != nil {
		out.Background = th.Background
	}
	if th.CustomCSS != "" {
		out.CustomCSS = th.CustomCSS
	}
	return out, nil
}

func mergeTokens(base, over map[string]string) map[string]string {
	if len(base) == 0 && len(over) == 0 {
		return base
	}
	out := make(map[string]string, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}
