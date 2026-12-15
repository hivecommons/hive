package dashboard

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// An issue row carries its body's role credit list, in order, so the
// Activity Monitor can draw one badge per role (hivecommons/hive#23629).
func TestStageTrackerIssueCarriesCredits(t *testing.T) {
	issue := github.Issue{
		Repo:   "Danathar/sensi",
		Number: 790,
		Title:  "[spektacular] Split out task",
		Body:   "Task body.\n\n" + github.CreditMarker([]string{"spektacular", "decomposer:scanner", "consolidator:bundle"}),
		Labels: []string{"stage/010-actionable"},
	}
	_, it := filedForHelpTestBuild(scannerOnlyHiveConfig(""), &StatusPayload{}, issue)
	want := []string{"spektacular", "decomposer:scanner", "consolidator:bundle"}
	if !reflect.DeepEqual(it.Credits, want) {
		t.Fatalf("credits = %v, want %v", it.Credits, want)
	}
	raw, _ := json.Marshal(it)
	if !strings.Contains(string(raw), `"credits":["spektacular","decomposer:scanner","consolidator:bundle"]`) {
		t.Fatalf("payload lacks credits: %s", raw)
	}

	issue.Body = "No marker here."
	_, it = filedForHelpTestBuild(scannerOnlyHiveConfig(""), &StatusPayload{}, issue)
	if len(it.Credits) != 0 {
		t.Fatalf("uncredited issue carries credits %v", it.Credits)
	}
}
