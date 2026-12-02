package policies

import (
	"io/fs"
	"path"
	"strings"
	"testing"
)

// Every shipped policy that tells the agent to "Park only for" a risk category
// must also tell it, before parking, to check the repository's own AGENTS.md /
// CLAUDE.md for an owner ruling that covers the case and follow that instead,
// and that a park recommending no action is not a decision. Without it agents
// parked governance questions a repository's "Owner's standing decisions"
// section had already answered, including ones whose recommended option was
// to do nothing (hivecommons/hive#21008).
//
// Each "Park only for" line must carry the check itself or be followed
// directly by it: a rule placed far from the park rule loses to it (#7667).
func TestParkingPoliciesHonourStandingOwnerRulings(t *testing.T) {
	t.Parallel()

	const (
		parkRule   = "Park only for"
		ruling     = "**Check the repository's standing owner rulings before parking.** Before you park, read the repository's own AGENTS.md / CLAUDE.md"
		follow     = "take the option it allows"
		record     = "`Decision taken by hive: per <file> \"<section>\" (<case>)`, and do not park"
		noAction   = "A park whose recommended option is to take no action (no write, no setting changed, nothing loosened) is not a decision either: take it, say so in one comment, and do not park."
		ownerList  = "Still park whatever the ruling leaves to the owner"
		nearMarker = "standing owner rulings"
	)

	entries, err := fs.ReadDir(DefaultPolicies, "defaults")
	if err != nil {
		t.Fatalf("read embedded defaults: %v", err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		data, err := DefaultPolicies.ReadFile(path.Join("defaults", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		text := string(data)
		if !strings.Contains(text, parkRule) {
			continue
		}
		checked++
		for _, want := range []string{ruling, follow, record, noAction, ownerList} {
			if !strings.Contains(text, want) {
				t.Errorf("%s parks for risk categories but lacks %q", e.Name(), want)
			}
		}
		lines := strings.Split(text, "\n")
		for i, line := range lines {
			if !strings.Contains(line, parkRule) || strings.Contains(line, nearMarker) {
				continue
			}
			next := ""
			for _, l := range lines[i+1:] {
				if strings.TrimSpace(l) != "" {
					next = l
					break
				}
			}
			if !strings.Contains(next, ruling) {
				t.Errorf("%s:%d: %q is not followed by the standing-owner-ruling check", e.Name(), i+1, parkRule)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no policy carries the park rule; the guard would pass vacuously")
	}
}
