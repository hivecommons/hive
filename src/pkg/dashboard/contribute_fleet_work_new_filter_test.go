package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// The Fleet work card's New work filter keeps only fresh work on an issue: an
// issue task or a hive agent fixing an item, and never a repair, a review, an
// eval run or a finished row.
func TestFleetWorkNewFilter(t *testing.T) {
	body := opsPageBody(t)
	active := strings.Index(body, `data-filter="active"`)
	fresh := strings.Index(body, `data-filter="new"`)
	rework := strings.Index(body, `data-filter="rework"`)
	if active < 0 || fresh < active || rework < fresh || !strings.Contains(body, `>New work <span class="ops-chip-count"></span></button>`) {
		t.Fatalf("New work chip is not between Active and Reworking PRs: active=%d new=%d rework=%d", active, fresh, rework)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	script := `
var currentFilter = 'new';
` + jsFunc(t, body, "workMatchesFilter") + "\n" +
		jsFunc(t, body, "workInFilter") + "\n" +
		jsFunc(t, body, "workIsNew") + "\n" +
		jsFunc(t, body, "workIsRework") + `
const rows = [
  {task_id: 'issue', who: 'contributor', status: 'in-progress', kind: 'issue', work_kind: 'new'},
  {task_id: 'acting', who: 'contributor', role: 'scanner', status: 'in-progress', kind: 'issue', work_kind: 'new'},
  {task_id: 'older-hub', status: 'in-progress', kind: 'issue'},
  {task_id: 'resumed', who: 'contributor', status: 'in-progress', work_kind: 'new'},
  {task_id: 'hive-fixing', who: 'hive', status: 'in-progress', activity: 'fixing'},
  {task_id: 'issue-in-repair', who: 'contributor', status: 'in-progress', kind: 'issue', work_kind: 'rework'},
  {task_id: 'fix-pr', who: 'contributor', status: 'in-progress', kind: 'fix-pr'},
  {task_id: 'review-task', who: 'contributor', status: 'in-progress', kind: 'clanker-review', work_kind: 'new'},
  {task_id: 'eval-task', who: 'contributor', status: 'in-progress', kind: 'eval', work_kind: 'new'},
  {task_id: 'hive-repair-stage', who: 'hive', status: 'in-progress', activity: 'fixing', work_kind: 'rework'},
  {task_id: 'hive-rework', who: 'hive', status: 'in-progress', activity: 'rework'},
  {task_id: 'hive-ci', who: 'hive', status: 'in-progress', activity: 'ci_repair'},
  {task_id: 'hive-reviewing', who: 'hive', status: 'in-progress', activity: 'reviewing'},
  {task_id: 'done', who: 'contributor', status: 'done', kind: 'issue', work_kind: 'new'}
];
console.log(rows.filter(workMatchesFilter).map(r => r.task_id).join(','));
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the page filter in node: %v\n%s", err, out)
	}
	const want = "issue,acting,older-hub,resumed,hive-fixing"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Fatalf("New work shows rows %q, want %q", got, want)
	}
}
