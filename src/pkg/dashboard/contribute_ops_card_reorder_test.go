package dashboard

import (
	"regexp"
	"strings"
	"testing"
)

func TestOpsCardReorderStaticWiring(t *testing.T) {
	// The full card inventory, including the eval card, renders only while
	// hub.contribute_eval_enabled is on (#28741); the reorder wiring is
	// invariant to the setting, so pin it on the page that carries every card.
	body := renderContributePageEval(t, true)

	wantIDs := []string{"clankers", "pipeline", "mine", "assignments", "wall", "models", "eval-h2h", "contributor-outcomes", "work", "runs", "decisions", "queue", "rework", "opp", "triage"}
	seen := map[string]int{}
	for _, match := range regexp.MustCompile(`<div[^>\n]+data-ops-card="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		seen[match[1]]++
	}
	for _, id := range wantIDs {
		if seen[id] != 1 {
			t.Errorf("data-ops-card %q appears %d times, want exactly once", id, seen[id])
		}
	}
	if len(seen) != len(wantIDs) {
		t.Fatalf("unexpected data-ops-card ids: got %v, want %v", seen, wantIDs)
	}

	if got := strings.Count(body, `class="ops-grip"`); got != len(wantIDs) {
		t.Fatalf("grip count = %d, want %d", got, len(wantIDs))
	}
	for _, want := range []string{
		`class="ops-grip"`,
		`touch-action:none`,
		`aria-live="polite"`,
		`id="ops-layout-reset"`,
		`hive.ops.layout`,
		`left:['clankers','pipeline']`,
		`main:['mine','assignments','wall','models','work','runs','decisions','queue','rework','opp','triage']`,
		`wide:[]`,
		`OPS_LAYOUT_ALLOWED_REGION={triage:'main'}`,
		`function opsLayoutNormalize`,
		`opsLayoutRegionAllowed(id,r)`,
		`localStorage.setItem(OPS_LAYOUT_KEY`,
		`localStorage.removeItem(OPS_LAYOUT_KEY`,
		`setPointerCapture`,
		`pointerdown`,
		`pointermove`,
		`pointerup`,
		`pointercancel`,
		`ops-card-ghost`,
		`ops-drop-indicator`,
		`ArrowUp`,
		`ArrowDown`,
		`ArrowLeft`,
		`ArrowRight`,
		`Escape`,
		`initOpsCardLayout();}catch`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing Operations card reorder wiring %q", want)
		}
	}
}
