package skin

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// The launch collection (RFC #22969 items S-47 and S-48): seventeen authored
// skin documents embedded in the binary beside the theme presets, including
// the four radical default skins (broadcast, phosphor, editorial, command)
// and the customer-first basic view. They are
// full documents, not theme wrappers — each carries its own palette,
// typography, feel, per-device layouts and chart choices — so they load
// through the same Validate every imported skin passes and register under
// the reserved hive/ owner like the wrapped presets.
//
// spec.charts and per-layout widgets follow the look-layer document format
// (skin API chart kinds, slots, ranges and widget keys). A hive whose skin
// package does not compile them yet ignores those blocks; they activate
// when the look layer lands, with no change to these files.

//go:embed launch/*.yaml
var embeddedLaunch embed.FS

// WallboardID is the skin the TV form factor falls back to: the wallboard
// look tuned for a shared screen (ten-foot type, high contrast, ticker).
const WallboardID = BuiltinOwner + "/wallboard"

var (
	launchOnce  sync.Once
	launchSkins []Skin
	launchByID  map[string]Skin
	launchErr   error
)

// Launchskins returns every authored launch skin, sorted by id. A document
// that cannot be loaded is reported, not skipped, so the catalogue test
// fails loudly — the same contract Builtins keeps for the presets.
func Launchskins() ([]Skin, error) {
	launchOnce.Do(func() { launchSkins, launchByID, launchErr = launchskinsFrom(embeddedLaunch) })
	out := make([]Skin, len(launchSkins))
	copy(out, launchSkins)
	return out, launchErr
}

// launchskinsFrom loads and validates the collection from one directory of
// YAML documents. It is a seam over the embedded tree so the tests can
// exercise every refusal with a fake filesystem, the same way gencss's
// tests drive its builtins seam.
func launchskinsFrom(fsys fs.FS) ([]Skin, map[string]Skin, error) {
	entries, err := fs.ReadDir(fsys, "launch")
	if err != nil {
		return nil, nil, fmt.Errorf("read embedded launch skins: %w", err)
	}
	var skins []Skin
	byID := map[string]Skin{}
	seen := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		file := path.Join("launch", name)
		b, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", file, err)
		}
		var s Skin
		if err := yaml.Unmarshal(b, &s); err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", file, err)
		}
		if s.Metadata.ID == "" {
			return nil, nil, fmt.Errorf("%s: launch skin has no metadata.id", file)
		}
		if prev := seen[s.Metadata.ID]; prev != "" {
			return nil, nil, fmt.Errorf("duplicate launch skin id %q in %s and %s", s.Metadata.ID, prev, file)
		}
		seen[s.Metadata.ID] = file
		if owner, _, _ := strings.Cut(s.Metadata.ID, "/"); owner != BuiltinOwner {
			return nil, nil, fmt.Errorf("%s: launch skin id %q does not use the reserved %s owner", file, s.Metadata.ID, BuiltinOwner)
		}
		if s.Metadata.Version != BuiltinVersion {
			return nil, nil, fmt.Errorf("%s: launch skin %s version %q is not the built-in %s", file, s.Metadata.ID, s.Metadata.Version, BuiltinVersion)
		}
		if err := Validate(&s); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", file, err)
		}
		d, err := Digest(&s)
		if err != nil {
			return nil, nil, fmt.Errorf("digest launch skin %s: %w", s.Metadata.ID, err)
		}
		s.Digest = d
		skins = append(skins, s)
		byID[s.Metadata.ID] = s
	}
	if len(skins) == 0 {
		return nil, nil, fmt.Errorf("no embedded launch skins found")
	}
	slices.SortFunc(skins, func(a, b Skin) int { return strings.Compare(a.Metadata.ID, b.Metadata.ID) })
	return skins, byID, nil
}

// launchBuiltin resolves a launch skin by its hive/<slug> id or bare slug.
func launchBuiltin(slug string) (Skin, bool) {
	launchOnce.Do(func() { launchSkins, launchByID, launchErr = launchskinsFrom(embeddedLaunch) })
	if launchErr != nil {
		return Skin{}, false
	}
	if s, ok := launchByID[BuiltinOwner+"/"+slug]; ok {
		return s, true
	}
	// A bare slug means the same thing it does for a theme alias.
	for _, s := range launchSkins {
		if strings.TrimPrefix(s.Metadata.ID, BuiltinOwner+"/") == slug {
			return s, true
		}
	}
	return Skin{}, false
}
