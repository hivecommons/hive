package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// The FIX-BEFORE-NEW block tells the agent not to sync its base only for a
// PR whose base is queue-gated (hivecommons/hive#22647). The check matches
// only this test's own repo, so tests that share the process-wide check
// are unaffected.
func TestFormatRedPRFixData_QueueGatedBaseNote(t *testing.T) {
	restore := github.SetQueueGatedBaseCheck(func(repo, base string) bool {
		return repo == "queue-org/gated" && base == "main"
	})
	defer restore()
	fixture := `{"ci_failing":[
  {"number":101,"repo":"queue-org/gated","title":"gated PR","agent":"scanner","base_ref":"main","failing_checks":["unit"]},
  {"number":102,"repo":"queue-org/gated","title":"release PR","agent":"scanner","base_ref":"v6","failing_checks":["unit"]},
  {"number":103,"repo":"queue-org/plain","title":"ungated PR","agent":"scanner","base_ref":"main","failing_checks":["unit"]},
  {"number":104,"repo":"queue-org/gated","title":"conflicted PR","agent":"scanner","base_ref":"main","conflict":true,"mergeable_state":"dirty"}
]}`
	got := formatRedPRFixData([]byte(fixture), "scanner")
	note := "    merge queue: " + github.QueueGatedBaseSyncNote("main") + "\n"
	rows := map[int]string{}
	for _, row := range strings.Split(got, "\n  #")[1:] {
		var n int
		for _, c := range row {
			if c < '0' || c > '9' {
				break
			}
			n = n*10 + int(c-'0')
		}
		rows[n] = row
	}
	if !strings.Contains("\n  #"+rows[101], note) {
		t.Errorf("gated-base row #101 must carry the merge-queue note:\n%s", got)
	}
	for _, n := range []int{102, 103, 104} {
		if strings.Contains(rows[n], "merge queue re-tests") {
			t.Errorf("row #%d must not carry the merge-queue note:\n%s", n, got)
		}
	}
	if strings.Count(got, "merge queue re-tests") != 1 {
		t.Errorf("want the note exactly once:\n%s", got)
	}
}

// With no queue-gate check installed (or one that answers false for every
// base) the block carries no merge-queue text at all.
func TestFormatRedPRFixData_UngatedBaseHasNoQueueNote(t *testing.T) {
	restore := github.SetQueueGatedBaseCheck(func(string, string) bool { return false })
	defer restore()
	fixture := `{"ci_failing":[{"number":201,"repo":"queue-org/plain","title":"PR","agent":"scanner","base_ref":"main","failing_checks":["unit"]}]}`
	got := formatRedPRFixData([]byte(fixture), "scanner")
	if !strings.Contains(got, "#201 queue-org/plain") {
		t.Fatalf("row missing:\n%s", got)
	}
	if strings.Contains(got, "merge queue") {
		t.Errorf("an ungated base must not carry the merge-queue note:\n%s", got)
	}
}
