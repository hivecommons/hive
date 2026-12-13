package spekmarker

import (
	"strings"
	"testing"
)

func TestPlanRoundTripAndCoexistenceWithUmbrellaMarker(t *testing.T) {
	tasks := []PlanTask{
		{
			ID:         "t1",
			Title:      "Add schema",
			Body:       "Define schema.\n\n```go\ntype X struct{}\n```\n\nNote: a --> b and <!-- decoy -->.",
			Acceptance: []string{"schema compiles", "tests pass"},
		},
		{
			ID:        "t2",
			Title:     "Wire handler",
			Body:      "Use schema from t1.",
			DependsOn: []string{"t1"},
		},
	}
	block, err := FormatPlan(tasks)
	if err != nil {
		t.Fatalf("FormatPlan = %v", err)
	}
	if strings.Contains(block[len(planPrefix):len(block)-len(planSuffix)], "-->") {
		t.Fatalf("formatted block contains premature closing delimiter: %s", block)
	}

	const umbrella = `<!-- spek:publish name=widget-plan artifact_id=spk_01HX target=github -->`
	rfcBody := "Overview\n\n" + umbrella + "\n\n" + block + "\n\n---\nRequested by @rita"

	if !IsUmbrella(rfcBody) {
		t.Fatalf("IsUmbrella = false on RFC body with plan")
	}
	m, ok := Parse(rfcBody)
	if !ok || m.ArtifactID != "spk_01HX" || m.Name != "widget-plan" {
		t.Fatalf("Parse = %+v, %v", m, ok)
	}

	got, found, err := ParsePlan(rfcBody)
	if !found || err != nil {
		t.Fatalf("ParsePlan = found:%v err:%v", found, err)
	}
	if !PlansEqual(got, tasks) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", got, tasks)
	}
}

func TestParsePlanHandlesAbsentAndMalformed(t *testing.T) {
	if _, found, err := ParsePlan("No plan here.\n<!-- spek:planning -->"); found || err != nil {
		t.Fatalf("absent/prefix collision = found:%v err:%v", found, err)
	}
	for name, body := range map[string]string{
		"unterminated":   "<!-- spek:plan\n{\"version\":1}",
		"bad json":       "<!-- spek:plan\n{not json}\n-->",
		"unknown field":  "<!-- spek:plan\n{\"version\":1,\"extra\":1,\"tasks\":[{\"id\":\"t1\",\"title\":\"T\",\"body\":\"B\"}]}\n-->",
		"wrong version":  "<!-- spek:plan\n{\"version\":99,\"tasks\":[{\"id\":\"t1\",\"title\":\"T\",\"body\":\"B\"}]}\n-->",
		"empty tasks":    "<!-- spek:plan\n{\"version\":1,\"tasks\":[]}\n-->",
		"trailing token": "<!-- spek:plan\n{\"version\":1,\"tasks\":[{\"id\":\"t1\",\"title\":\"T\",\"body\":\"B\"}]} {}\n-->",
	} {
		t.Run(name, func(t *testing.T) {
			if _, found, err := ParsePlan(body); !found || err == nil {
				t.Errorf("%s: ParsePlan = found:%v err:%v, want found=true and non-nil err", name, found, err)
			}
		})
	}
	if _, err := FormatPlan(nil); err == nil {
		t.Error("FormatPlan(nil) = nil, want error")
	}
}

func TestPlansEqualTreatsNilAndEmptySlicesIdentically(t *testing.T) {
	a := []PlanTask{{ID: "t1", Title: "T", Body: "B", DependsOn: nil, Acceptance: []string{}}}
	b := []PlanTask{{ID: "t1", Title: "T", Body: "B", DependsOn: []string{}, Acceptance: nil}}
	if !PlansEqual(a, b) {
		t.Error("PlansEqual should treat nil and empty slices as equal")
	}
	c := []PlanTask{{ID: "t1", Title: "T", Body: "B", DependsOn: []string{"t0"}}}
	if PlansEqual(a, c) {
		t.Error("PlansEqual should detect depends_on difference")
	}
}

func TestOrderPlanTasksDependencyOrder(t *testing.T) {
	plan := []PlanTask{
		{ID: "t4", Title: "Join", DependsOn: []string{"t2", "t3"}},
		{ID: "t2", Title: "Left", DependsOn: []string{"t1"}},
		{ID: "t1", Title: "Setup"},
		{ID: "t3", Title: "Right", DependsOn: []string{"t1"}},
	}
	ordered := OrderPlanTasks(plan)
	got := make([]string, len(ordered))
	for i, task := range ordered {
		got[i] = task.ID
	}
	want := []string{"t1", "t2", "t3", "t4"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
	if plan[0].ID != "t4" {
		t.Fatalf("OrderPlanTasks must not reorder the caller's slice: %v", plan)
	}
	// A cycle falls back to the original order rather than looping.
	cyclic := []PlanTask{{ID: "a", DependsOn: []string{"b"}}, {ID: "b", DependsOn: []string{"a"}}}
	if len(OrderPlanTasks(cyclic)) != 2 {
		t.Fatalf("cycle order = %v", OrderPlanTasks(cyclic))
	}
}
