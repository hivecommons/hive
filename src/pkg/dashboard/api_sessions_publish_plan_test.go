package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

const (
	testUmbrellaMarker = `<!-- spek:publish name=widgets artifact_id=hive/spec/widgets target=github -->`
	testChildMarker    = `<!-- spek:publish name=widgets artifact_id=hive/spec/widgets target=github task=t1 -->`
)

func testPlan() []map[string]any {
	return []map[string]any{
		{
			"id": "t1", "title": "Add parser", "body": "## What\n\nParse the plan.",
			"acceptance": []string{"a plan round-trips"},
		},
		{
			"id": "t2", "title": "Use parser", "body": "## What\n\nFile children later.",
			"depends_on": []string{"t1"}, "acceptance": []string{"children are blocked"},
		},
	}
}

func planPublishBody() map[string]any {
	return map[string]any{
		"rfc": map[string]string{
			"title": "RFC: better widgets",
			"body":  "The spec.\n\n" + testUmbrellaMarker,
		},
		"plan": testPlan(),
	}
}

func decodePublish(t *testing.T, recBody string) map[string]any {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal([]byte(recBody), &envelope); err != nil {
		t.Fatalf("decode publish response: %v", err)
	}
	pub, _ := envelope["publish"].(map[string]any)
	return pub
}

// TestSessionPublishPlanFilesOnlyTheRFC pins #23567: a hand-over carrying a
// structured plan files the RFC alone, the RFC body carries a parseable
// plan section and stays a spek umbrella, and the response reports it.
func TestSessionPublishPlanFilesOnlyTheRFC(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rec := e.publishReq(t, callerRW, id, planPublishBody(), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish with a plan = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 {
		t.Fatalf("creates = %d, want only the RFC", len(gh.creates))
	}
	if len(gh.links) != 0 {
		t.Fatalf("links = %v, want none at publish time", gh.links)
	}
	if !spekmarker.IsUmbrella(gh.creates[0].Body) {
		t.Errorf("rfc body lost its spek umbrella marker:\n%s", gh.creates[0].Body)
	}
	lines := strings.Split(strings.TrimRight(gh.creates[0].Body, "\n"), "\n")
	if lines[len(lines)-1] != testUmbrellaMarker {
		t.Errorf("rfc body must end with the umbrella marker as its last line, got %q", lines[len(lines)-1])
	}
	tasks, ok, err := spekmarker.ParsePlan(gh.creates[0].Body)
	if err != nil || !ok {
		t.Fatalf("rfc body plan: ok %v, err %v\n%s", ok, err, gh.creates[0].Body)
	}
	if len(tasks) != 2 || tasks[0].ID != "t1" || tasks[1].ID != "t2" ||
		len(tasks[1].DependsOn) != 1 || tasks[1].DependsOn[0] != "t1" ||
		len(tasks[0].Acceptance) != 1 || tasks[0].Acceptance[0] != "a plan round-trips" {
		t.Errorf("round-tripped plan = %+v", tasks)
	}
	pub := decodePublish(t, rec.Body.String())
	if pub["planned"] != true {
		t.Errorf("publish.planned = %v, want true", pub["planned"])
	}
	if children, _ := pub["children"].([]any); len(children) != 0 {
		t.Errorf("publish.children = %v, want none", pub["children"])
	}
	found := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && strings.Contains(a.Detail, "outcome="+sessionPublishOutcomePublished) &&
			strings.Contains(a.Detail, "rfc=101") && strings.Contains(a.Detail, "children=") {
			found = true
		}
	}
	if !found {
		t.Errorf("no session_publish audit entry for the RFC-only publish: %+v", e.auditActions())
	}
}

// TestSessionPublishPlanRefusedWithLegacyChildren pins the migration rule:
// a request carries either plan or children, never both.
func TestSessionPublishPlanRefusedWithLegacyChildren(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := planPublishBody()
	body["children"] = []map[string]string{{"title": "child", "body": "Do it."}}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not both") {
		t.Fatalf("publish with plan and children = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("a refused plan publish wrote to GitHub: %+v", gh.creates)
	}
}

// TestSessionPublishPlanNeedsAnUmbrellaMarker: an RFC-only publish is
// refused unless its RFC carries a spek:publish marker without task=, which
// is what keeps the RFC out of agent work.
func TestSessionPublishPlanNeedsAnUmbrellaMarker(t *testing.T) {
	for name, body := range map[string]string{
		"no marker":      "The spec.",
		"child marker":   "The spec.\n\n" + testChildMarker,
		"malformed":      "The spec.\n\n<!-- spek:publish name=widgets target=github -->",
		"malformed plus": "The spec.\n\n<!-- spek:publish name=x --><!-- spek:publish name=widgets artifact_id=hive/spec/widgets target=github -->",
	} {
		t.Run(name, func(t *testing.T) {
			e, gh := newPublishTestEnv(t, publishOn())
			id := e.create(t, callerRW, "spec")
			req := planPublishBody()
			req["rfc"] = map[string]string{"title": "RFC: better widgets", "body": body}
			rec := e.publishReq(t, callerRW, id, req, nil)
			if name == "malformed plus" {
				// The first marker is malformed, so Parse finds the valid
				// umbrella after it and the publish succeeds.
				if rec.Code != http.StatusCreated {
					t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
				}
				return
			}
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("publish = %d %s, want 400", rec.Code, rec.Body.String())
			}
			if gh.writes() != 0 {
				t.Fatalf("a refused plan publish wrote to GitHub: %+v", gh.creates)
			}
		})
	}
}

// TestSessionPublishInvalidPlansRefusedBeforeAnyWrite covers every
// structural rule from #23567: duplicate ids, a dangling dependency, a
// cycle, and too many tasks.
func TestSessionPublishInvalidPlansRefusedBeforeAnyWrite(t *testing.T) {
	task := func(id string, deps ...string) map[string]any {
		return map[string]any{"id": id, "title": "Task " + id, "body": "Do " + id + ".", "acceptance": []string{"done"}, "depends_on": deps}
	}
	many := make([]map[string]any, 0, crux.UserSessionPublishMaxPlanTasks+1)
	for i := 0; i <= crux.UserSessionPublishMaxPlanTasks; i++ {
		many = append(many, task(string(rune('a'+i%26))+string(rune('a'+i/26))))
	}
	cases := map[string][]map[string]any{
		"duplicate id":          {task("t1"), task("t1")},
		"dangling":              {task("t1", "nope")},
		"self cycle":            {task("t1", "t1")},
		"two-task cycle":        {task("t1", "t2"), task("t2", "t1")},
		"three-task cycle":      {task("t1", "t2"), task("t2", "t3"), task("t3", "t1")},
		"too many tasks":        many,
		"empty id":              {task("")},
		"duplicate dep":         {task("t1"), task("t2", "t1", "t1")},
		"unsafe id":             {task("t1 <!--")},
		"equals in id":          {task("a=b")},
		"empty title":           {{"id": "t1", "title": " ", "body": "b", "acceptance": []string{"done"}}},
		"missing title":         {{"id": "t1", "body": "b", "acceptance": []string{"done"}}},
		"empty body allowed":    {{"id": "t1", "title": "t", "body": "", "acceptance": []string{"done"}}},
		"no acceptance allowed": {{"id": "t1", "title": "t", "body": "b"}},
	}
	for name, plan := range cases {
		t.Run(name, func(t *testing.T) {
			e, gh := newPublishTestEnv(t, publishOn())
			id := e.create(t, callerRW, "spec")
			body := planPublishBody()
			body["plan"] = plan
			rec := e.publishReq(t, callerRW, id, body, nil)
			want := http.StatusBadRequest
			switch name {
			case "empty body allowed", "no acceptance allowed":
				want = http.StatusCreated
			}
			if rec.Code != want {
				t.Fatalf("publish = %d %s, want %d", rec.Code, rec.Body.String(), want)
			}
			if want == http.StatusBadRequest && gh.writes() != 0 {
				t.Fatalf("an invalid plan wrote to GitHub: %+v", gh.creates)
			}
		})
	}
}

// TestSessionPublishPlanTooLargeForTheRFC: the plan must fit in the RFC
// body, so an oversized plan is refused before any write.
func TestSessionPublishPlanTooLargeForTheRFC(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := planPublishBody()
	body["plan"] = []map[string]any{{
		"id": "t1", "title": "big", "body": strings.Repeat("a", sessionPublishMaxBodyBytes),
		"acceptance": []string{"done"},
	}}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "plan is larger") {
		t.Fatalf("oversized plan = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("an oversized plan wrote to GitHub: %+v", gh.creates)
	}
}

func TestValidateUserSessionPublishPlanSharedWithTheSession(t *testing.T) {
	valid := []crux.UserSessionPublishPlanTask{
		{ID: "t1", Title: "one", Body: "b", Acceptance: []string{"done"}},
		{ID: "t2", Title: "two", Body: "b", DependsOn: []string{"t1"}, Acceptance: []string{"done"}},
	}
	if err := crux.ValidateUserSessionPublishPlan(valid); err != nil {
		t.Fatalf("valid plan refused: %v", err)
	}
	invalid := [][]crux.UserSessionPublishPlanTask{
		{{ID: "t1", Title: "one", Body: "b", Acceptance: []string{"d"}}, {ID: "t1", Title: "two", Body: "b", Acceptance: []string{"d"}}},
		{{ID: "t1", Title: "one", Body: "b", Acceptance: []string{"d"}, DependsOn: []string{"nope"}}},
		{{ID: "t1", Title: "one", Body: "b", Acceptance: []string{"d"}, DependsOn: []string{"t1"}}},
		{{ID: "", Title: "one", Body: "b", Acceptance: []string{"d"}}},
	}
	for _, plan := range invalid {
		if err := crux.ValidateUserSessionPublishPlan(plan); err == nil {
			t.Errorf("invalid plan accepted: %+v", plan)
		}
	}
}

// TestSessionPublishPlanRepublishIsIdempotent pins RFC decision 4: the same
// artifact and plan re-published files nothing new and returns the existing
// RFC; a changed plan is refused rather than silently rewriting children
// that may already have been filed and worked.
func TestSessionPublishPlanRepublishIsIdempotent(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	if rec := e.publishReq(t, callerRW, id, planPublishBody(), nil); rec.Code != http.StatusCreated {
		t.Fatalf("first publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 {
		t.Fatalf("first publish created %d issues, want 1", len(gh.creates))
	}
	rec := e.publishReq(t, callerRW, id, planPublishBody(), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 {
		t.Fatalf("an unchanged re-publish created %d issues, want no new issue", len(gh.creates)-1)
	}
	pub := decodePublish(t, rec.Body.String())
	rfc, _ := pub["rfc"].(map[string]any)
	if rfc["existed"] != true || rfc["number"] != float64(101) {
		t.Errorf("re-publish rfc = %v, want the existing RFC #101", pub["rfc"])
	}

	changed := planPublishBody()
	changedPlan := testPlan()
	changedPlan[1]["title"] = "Use the parser differently"
	changed["plan"] = changedPlan
	rec = e.publishReq(t, callerRW, id, changed, nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "different plan") {
		t.Fatalf("changed plan re-publish = %d %s, want 502 naming the conflict", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 {
		t.Fatalf("a changed-plan re-publish created %d issues, want none", len(gh.creates)-1)
	}
}
