package planning

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/beads"
)

// hivecommons/hive#21369: an approved plan step could close with no carrying
// PR, or land behind guards that only compared an output with itself, and
// nothing said so. These pin the [verify:<check>] annotation and the landing
// gap reported on closed steps of an approved plan.

func TestGetPlanTree_LandingGaps(t *testing.T) {
	store := newStore(t)
	epic, err := store.Create("epic", beads.TypeEpic, beads.PriorityHigh, "architect", "")
	if err != nil {
		t.Fatal(err)
	}
	plan := "1. [T1] landed [verify:TestParserCapturesStep3] [agent_suitable]\n" +
		"2. [T2] pr but no check [agent_suitable]\n" +
		"3. [T3] fell out [agent_suitable]\n" +
		"4. [T4] still open [agent_suitable]\n" +
		"5. [T5] dropped in review [agent_suitable]\n"
	if _, err := DecomposeFromOutput(store, epic, plan, Options{}); err != nil {
		t.Fatal(err)
	}
	kids := childrenOf(store, epic.ID)
	if len(kids) != 5 {
		t.Fatalf("got %d children, want 5", len(kids))
	}
	if kids[0].Title != "landed" || kids[0].Meta(MetaVerify) != "TestParserCapturesStep3" {
		t.Fatalf("T1: title=%q verify=%q, want annotation parsed off the title", kids[0].Title, kids[0].Meta(MetaVerify))
	}
	if err := RemoveChild(store, epic.ID, kids[4].ID); err != nil {
		t.Fatal(err)
	}
	for _, k := range kids[:2] {
		if err := store.SetMetadata(k.ID, MetaPRURL, "https://github.com/a/b/pull/1"); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range kids[:3] {
		if err := store.Close(k.ID); err != nil {
			t.Fatal(err)
		}
	}

	// A draft plan reports no gaps: nothing was approved yet.
	tree, err := GetPlanTree(store, epic.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range tree.Children {
		if c.LandingGap != "" {
			t.Errorf("draft %s: LandingGap=%q, want none", c.PlanRef, c.LandingGap)
		}
	}

	if err := ApprovePlan(store, epic.ID); err != nil {
		t.Fatal(err)
	}
	tree, err = GetPlanTree(store, epic.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"", LandingGapNoVerify, LandingGapNoPR, "", ""}
	for i, c := range tree.Children {
		if c.LandingGap != want[i] {
			t.Errorf("%s: LandingGap=%q, want %q", c.PlanRef, c.LandingGap, want[i])
		}
	}
	if tree.Children[0].Verify != "TestParserCapturesStep3" {
		t.Errorf("T1: Verify=%q, want the parsed check", tree.Children[0].Verify)
	}

	body := MirrorChecklist(tree, "")
	for _, want := range []string{
		"https://github.com/a/b/pull/1 · ⚠️ no behaviour check shows it landed",
		"fell out \u2014 ⚠️ closed with no carrying PR",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("mirror body missing %q:\n%s", want, body)
		}
	}
	for _, line := range strings.Split(body, "\n") {
		if (strings.Contains(line, "**T1**") || strings.Contains(line, "**T4**") || strings.Contains(line, "**T5**")) && strings.Contains(line, "⚠️") {
			t.Errorf("landed, open and removed steps must not be flagged: %q", line)
		}
	}
}

// A plan with no verify on any step, as every plan decomposed before the
// annotation existed, must not be flagged no_verify. A missing PR still is.
func TestGetPlanTree_NoVerifyNeedsSiblingCheck(t *testing.T) {
	store := newStore(t)
	epic, err := store.Create("epic", beads.TypeEpic, beads.PriorityHigh, "architect", "")
	if err != nil {
		t.Fatal(err)
	}
	plan := "1. [T1] pr and no check [agent_suitable]\n2. [T2] no pr [agent_suitable]\n"
	if _, err := DecomposeFromOutput(store, epic, plan, Options{AutoApprove: true}); err != nil {
		t.Fatal(err)
	}
	kids := childrenOf(store, epic.ID)
	if len(kids) != 2 {
		t.Fatalf("got %d children, want 2", len(kids))
	}
	if err := store.SetMetadata(kids[0].ID, MetaPRURL, "https://github.com/a/b/pull/1"); err != nil {
		t.Fatal(err)
	}
	for _, k := range kids {
		if err := store.Close(k.ID); err != nil {
			t.Fatal(err)
		}
	}
	tree, err := GetPlanTree(store, epic.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"", LandingGapNoPR}
	for i, c := range tree.Children {
		if c.LandingGap != want[i] {
			t.Errorf("%s: LandingGap=%q, want %q", c.PlanRef, c.LandingGap, want[i])
		}
	}
	if body := MirrorChecklist(tree, ""); strings.Contains(body, "no behaviour check") {
		t.Errorf("mirror body must not warn about behaviour checks:\n%s", body)
	}
}

func TestBuildPrompt_AsksForBehaviourCheck(t *testing.T) {
	p := BuildPrompt(&beads.Bead{ID: "e1", Title: "epic", Type: beads.TypeEpic})
	if !strings.Contains(p, "[verify:<check>]") {
		t.Errorf("prompt must ask for a [verify:<check>] behaviour check:\n%s", p)
	}
}
