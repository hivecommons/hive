package dashboard

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// A priority item (hub.priority_items) draws no pill on the Activity Monitor
// row or the phone card. The hover of the row's lit chevron lists its
// priority_reasons in plain words, so a star set by another owner or a
// high-priority label still says why it is handed out first
// (hivecommons/hive#26443).
func TestStageTrackerPriorityText(t *testing.T) {
	html := indexHTML(t)
	fn := jsFunc(t, html, "stageTrackerPriorityText")

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the priority text was NOT executed by this run")
	}
	const lead = "Priority item, handed out first: "
	cases := []struct {
		name string
		item string
		want string
	}{
		{"starred pull request", `{ kind: 'pr', number: 9, priority_reasons: ['starred'] }`, lead + "starred by a user whose stars count"},
		{"starred issue with a high-priority label", `{ kind: 'issue', number: 7, priority_reasons: ['starred', 'high_priority'] }`, lead + "starred by a user whose stars count; carries a high-priority label"},
		{"end-user issue with a high-priority label", `{ kind: 'issue', number: 8, end_user_issue: true, priority_reasons: ['end_user', 'high_priority'] }`, lead + "filed by an end-user customer; carries a high-priority label"},
		{"end_user reason on a pull request", `{ kind: 'pr', number: 4, priority_reasons: ['end_user'] }`, lead + "filed by an end-user customer"},
		{"unknown reason is shown as it is", `{ kind: 'pr', number: 3, priority_reasons: ['other'] }`, lead + "other"},
		{"end-user issue whose only reason is end_user", `{ kind: 'issue', number: 8, end_user_issue: true, priority_reasons: ['end_user'] }`, lead + "filed by an end-user customer"},
		{"empty reasons", `{ kind: 'issue', number: 5, priority_reasons: [] }`, ""},
		{"no reasons field", `{ kind: 'issue', number: 6 }`, ""},
		{"reasons not a list", `{ kind: 'issue', number: 2, priority_reasons: 'starred' }`, ""},
		{"no item", `null`, ""},
	}
	items := make([]string, 0, len(cases))
	for _, c := range cases {
		items = append(items, c.item)
	}
	script := fn + "\n" +
		"console.log(JSON.stringify([" + strings.Join(items, ", ") + "].map(c => stageTrackerPriorityText(c))));\n"
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node printed something that is not a JSON list: %v\n%s", err, out)
	}
	if len(got) != len(cases) {
		t.Fatalf("node returned %d texts, want %d", len(got), len(cases))
	}
	for i, c := range cases {
		if got[i] != c.want {
			t.Fatalf("%s: the text is [%s], want [%s]", c.name, got[i], c.want)
		}
	}

	if strings.Contains(html, "ham-badge-priority") {
		t.Fatal("the priority pill is gone from the row, the phone card and the stylesheet")
	}
}
