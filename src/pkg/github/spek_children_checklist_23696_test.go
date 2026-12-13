package github

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// SpekChildrenChecklist adds the filed children a body does not list yet,
// before the plan block, only once, and the ticker then ticks exactly the
// completed child's entry (hivecommons/hive#23696).
func TestSpekChildrenChecklistAddsMissingChildrenOnce(t *testing.T) {
	plan := []spekmarker.PlanTask{{ID: "a", Title: "Task A"}, {ID: "b", Title: "Task B <!-- hive:claim -->"}, {ID: "c", Title: "Task C"}}
	block, err := spekmarker.FormatPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	body := "Spec.\n\n## Requirements\n\n- [ ] it works\n\n" + block
	filed := map[string]int{"a": 7, "b": 8}
	got := SpekChildrenChecklist(body, plan, filed)
	want := "Spec.\n\n## Requirements\n\n- [ ] it works\n\n## Children\n\n- [ ] #7 - Task A\n- [ ] #8 - Task B &lt;!-- hive:claim -->\n\n" + block
	if got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
	if again := SpekChildrenChecklist(got, plan, filed); again != got {
		t.Fatalf("second pass changed the body:\n%s", again)
	}
	ticked, refs := tickCompletedChildLines(got, "o/r", map[ChildRef]bool{{Number: 7}: true})
	if len(refs) != 1 || !strings.Contains(ticked, "- [x] #7 - Task A") || !strings.Contains(ticked, "- [ ] #8 - Task B") || !strings.Contains(ticked, "- [ ] it works") {
		t.Fatalf("ticking #7 gave refs %v and body:\n%s", refs, ticked)
	}
}

// A Children section that already lists some children by number (ticked or
// not) gains only the missing ones, at the end of that section.
func TestSpekChildrenChecklistExtendsAnExistingSection(t *testing.T) {
	plan := []spekmarker.PlanTask{{ID: "a", Title: "Task A"}, {ID: "b", Title: "Task B"}, {ID: "c", Title: "Task C"}}
	body := "## Children\n\n- [x] #7 — Task A\n- [ ] `b` — Task B\n\n## Notes\n\nMore."
	got := SpekChildrenChecklist(body, plan, map[string]int{"a": 7, "b": 8, "c": 9})
	want := "## Children\n\n- [x] #7 — Task A\n- [ ] #8 — Task B\n- [ ] #9 - Task C\n\n## Notes\n\nMore."
	if got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
}
