package prstage

import (
	"strings"
	"testing"
)

// projectbluefin/website#1125: a contributor's fork PR the hive adopted in
// place, with maintainer edits allowed and no workflow diff, but opened by a
// person and without merge-method/merge. The push guard refuses every fixer
// push to it, so Refusal must say so.
func TestAdoptedPushFactsRefusalPersonPRGuard(t *testing.T) {
	const want = "merge-method/merge"
	guarded := AdoptedPushFacts{Fork: true, MaintainerCanModify: true, PersonPRGuard: true}
	if got := guarded.Refusal(); !strings.Contains(got, want) {
		t.Errorf("Refusal() = %q, want it to name %q", got, want)
	}
	if got := (AdoptedPushFacts{Fork: true, MaintainerCanModify: true}).Refusal(); got != "" {
		t.Errorf("without the guard: Refusal() = %q, want none", got)
	}
	// An earlier reason keeps its own wording.
	if got := (AdoptedPushFacts{Fork: true, PersonPRGuard: true}).Refusal(); !strings.Contains(got, "does not allow edits by maintainers") {
		t.Errorf("fork without maintainer edits: Refusal() = %q, want the maintainer-edits reason", got)
	}
}
