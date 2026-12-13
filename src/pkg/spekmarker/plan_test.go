package spekmarker

import (
	"strings"
	"testing"
)

func TestPlanRoundTrips(t *testing.T) {
	tasks := []PlanTask{
		{ID: "t1", Title: "Add parser", Body: "## What\n\nParse the plan.", Acceptance: []string{"round trip works"}},
		{ID: "t2", Title: "Use parser", Body: "## What\n\nUse ```go\ncode\n``` and <!-- hive:x -->.", DependsOn: []string{"t1"}},
	}
	section, ok := FormatPlan(tasks)
	if !ok {
		t.Fatal("FormatPlan refused a valid plan")
	}
	if strings.Contains(section, "```go") || strings.Contains(section, "<!-- hive:x -->") {
		t.Fatalf("plan section lets task text break out of its fence or plant a marker:\n%s", section)
	}
	body := "The RFC body.\n\n" + section + "\n\n---\nrequested-by note"
	got, present, err := ParsePlan(body)
	if err != nil || !present {
		t.Fatalf("ParsePlan = present %v, err %v; want the plan", present, err)
	}
	if !PlansEqual(got, tasks) {
		t.Fatalf("ParsePlan(FormatPlan) = %+v; want %+v", got, tasks)
	}
	if !HasPlan(body) {
		t.Fatal("HasPlan did not see the formatted plan")
	}
}

func TestParsePlanAbsentAndMalformed(t *testing.T) {
	if tasks, ok, err := ParsePlan("no plan here"); ok || err != nil || tasks != nil {
		t.Fatalf("ParsePlan without a section = %+v, %v, %v", tasks, ok, err)
	}
	for _, body := range []string{
		planStartMarker + "\n```json\n{\"version\":1,\"tasks\":[]}\n```\n" + planEndMarker,
		planStartMarker + "\n```json\n{\"version\":2,\"tasks\":[{\"id\":\"t1\"}]}\n```\n" + planEndMarker,
		planStartMarker + "\n```json\nnot json\n```\n" + planEndMarker,
		planStartMarker + "\n```json\n{\"version\":1,\"tasks\":[{\"id\":\"t1\"}],\"extra\":1}\n```\n" + planEndMarker,
		planStartMarker + "\n```json\n{\"version\":1,\"tasks\":[{\"id\":\"t1\"},{\"id\":\"t1\"}]}\n```\n" + planEndMarker,
		planStartMarker + "\n```json\n{\"version\":1,\"tasks\":[{\"id\":\"t1\"}]}\n```\n" + planEndMarker + "\ntrailing prose",
		planStartMarker + "\n```json\n{\"version\":1,\"tasks\":[{\"id\":\"t1\"}]}\ntrailing garbage",
		planStartMarker + "\n```json\n{\"version\":1,\"tasks\":[{\"id\":\"t1\"}]}\n",
	} {
		if _, ok, err := ParsePlan(body); !ok || err == nil {
			t.Errorf("ParsePlan(%q) = ok %v, err %v; want a malformed-section error", body, ok, err)
		}
	}
}

// TestPlanKeepsItsFenceWhenTaskTextContainsJsonFence: a task body may
// quote a ```json block; the escaped backticks must not be mistaken for the
// plan section's own fence.
func TestPlanKeepsItsFenceWhenTaskTextContainsJsonFence(t *testing.T) {
	tasks := []PlanTask{{ID: "t1", Title: "fence", Body: "example:\n```json\n{\"a\":1}\n```\ndone."}}
	section, ok := FormatPlan(tasks)
	if !ok {
		t.Fatal("FormatPlan refused a plan with a quoted fence")
	}
	if strings.Contains(section, "\n```json\n") {
		t.Fatalf("task text was not escaped:\n%s", section)
	}
	got, present, err := ParsePlan(section)
	if err != nil || !present || !PlansEqual(got, tasks) {
		t.Fatalf("ParsePlan = %+v, %v, %v; want the original plan", got, present, err)
	}
}

func TestPlansEqualTreatsNilAndEmptyAlike(t *testing.T) {
	a := []PlanTask{{ID: "t1", DependsOn: nil, Acceptance: []string{}}}
	b := []PlanTask{{ID: "t1", DependsOn: []string{}, Acceptance: nil}}
	if !PlansEqual(a, b) {
		t.Fatal("nil and empty plan slices must compare equal")
	}
	b[0].ID = "t2"
	if PlansEqual(a, b) {
		t.Fatal("different task ids must not compare equal")
	}
}
