package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

// A multi-task feature's parent lists each filed child as `- [ ] #N - Title`
// so the checklist ticker can tick it, whether or not the spec had a
// Children section, keeping the plan block and the spec's own boxes, and
// never listing a child twice (hivecommons/hive#23696).
func TestSessionPublishFeatureListsChildrenOnTheParent(t *testing.T) {
	const marker = "<!-- spek:publish name=widget artifact_id=hive/spec/widget target=github -->"
	plan := []map[string]any{
		{"id": "t1", "title": "Setup", "body": "Setup."},
		{"id": "t2", "title": "Wire", "body": "Wire.", "depends_on": []string{"t1"}},
	}
	for name, spec := range map[string]string{
		"no Children section":   "The spec.\n\n## Acceptance Criteria\n\n- [ ] the widget renders\n\n" + marker,
		"task-id Children list": "The spec.\n\n## Children\n\n- [ ] `t1` - Setup\n- [ ] `t2` - Wire\n\n## Acceptance Criteria\n\n- [ ] the widget renders\n\n" + marker,
	} {
		t.Run(name, func(t *testing.T) {
			e, gh := newPublishTestEnv(t, publishOn())
			id := e.create(t, callerRW, "spec")
			rec := e.publishReq(t, callerRW, id, map[string]any{"kind": "feature", "rfc": map[string]string{"title": "Add the widget", "body": spec}, "plan": plan}, nil)
			if rec.Code != http.StatusCreated {
				t.Fatalf("feature publish = %d %s, want 201", rec.Code, rec.Body.String())
			}
			// The parent is #101, Setup #102, Wire #103.
			if len(gh.edits) != 1 || gh.edits[0].number != 101 {
				t.Fatalf("edits = %+v, want one edit of the parent #101", gh.edits)
			}
			body := gh.edits[0].body
			for _, line := range []string{"- [ ] #102 - Setup", "- [ ] #103 - Wire"} {
				if n := strings.Count(body, line); n != 1 {
					t.Errorf("parent lists %q %d times, want once:\n%s", line, n, body)
				}
			}
			if strings.Contains(body, "`t1`") || strings.Contains(body, "`t2`") {
				t.Errorf("parent still names a filed task by id:\n%s", body)
			}
			if !strings.Contains(body, "- [ ] the widget renders") {
				t.Errorf("parent lost the spec's own acceptance box:\n%s", body)
			}
			if got, found, err := spekmarker.ParsePlan(body); !found || err != nil || len(got) != 2 {
				t.Errorf("parent plan block = %+v found:%v err:%v, want both tasks", got, found, err)
			}
			if !spekmarker.IsUmbrella(body) {
				t.Errorf("parent lost its umbrella marker:\n%s", body)
			}
			parsed, _, _ := spekmarker.ParsePlan(body)
			if again := github.SpekChildrenChecklist(body, parsed, map[string]int{"t1": 102, "t2": 103}); again != body {
				t.Errorf("a second pass changed the parent:\n%s", again)
			}
		})
	}
}
