package dashboard

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// A priority item (hub.priority_items) wears one "priority" chip on the
// Activity Monitor row and on the phone card. The chip's hover and accessible
// name list the row's priority_reasons in plain words, so a star set by
// another owner or a high-priority label shows as "handed out first"
// (hivecommons/hive#26443). An end-user issue whose only reason is
// end_user keeps its "end user" chip and gets no second chip.
func TestStageTrackerPriorityChip(t *testing.T) {
	html := indexHTML(t)
	fn := jsFunc(t, html, "stageTrackerPriorityChipHtml")

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the priority chip was NOT executed by this run")
	}
	const lead = "Priority item, handed out first: "
	chip := func(label string) string {
		return `<span class="ham-badge ham-badge-priority" title="` + label + `" aria-label="` + label + `">priority</span>`
	}
	cases := []struct {
		name string
		item string
		want string
	}{
		{"starred pull request", `{ kind: 'pr', number: 9, priority_reasons: ['starred'] }`, chip(lead + "starred by a user whose stars count")},
		{"starred issue with a high-priority label", `{ kind: 'issue', number: 7, priority_reasons: ['starred', 'high_priority'] }`, chip(lead + "starred by a user whose stars count; carries a high-priority label")},
		{"end-user issue with a high-priority label", `{ kind: 'issue', number: 8, end_user_issue: true, priority_reasons: ['end_user', 'high_priority'] }`, chip(lead + "filed by an end-user customer; carries a high-priority label")},
		{"end_user reason on a row without the end-user chip", `{ kind: 'pr', number: 4, priority_reasons: ['end_user'] }`, chip(lead + "filed by an end-user customer")},
		{"issue a blocked item waits for", `{ kind: 'issue', number: 10, priority_reasons: ['unblocks'] }`, chip(lead + "a blocked item waits for it")},
		{"unknown reason is shown escaped", `{ kind: 'pr', number: 3, priority_reasons: ['<b>'] }`, chip(lead + "&lt;b&gt;")},
		{"end-user issue whose only reason is end_user", `{ kind: 'issue', number: 8, end_user_issue: true, priority_reasons: ['end_user'] }`, ""},
		{"empty reasons", `{ kind: 'issue', number: 5, priority_reasons: [] }`, ""},
		{"no reasons field", `{ kind: 'issue', number: 6 }`, ""},
		{"reasons not a list", `{ kind: 'issue', number: 2, priority_reasons: 'starred' }`, ""},
		{"no item", `null`, ""},
	}
	items := make([]string, 0, len(cases))
	for _, c := range cases {
		items = append(items, c.item)
	}
	script := jsFunc(t, html, "esc") + "\n" + fn + "\n" +
		"console.log(JSON.stringify([" + strings.Join(items, ", ") + "].map(c => stageTrackerPriorityChipHtml(c))));\n"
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
		t.Fatalf("node returned %d chips, want %d", len(got), len(cases))
	}
	for i, c := range cases {
		if got[i] != c.want {
			t.Fatalf("%s: the chip is [%s], want [%s]", c.name, got[i], c.want)
		}
	}

	chips := jsFunc(t, html, "stageTrackerChipsHtml")
	if !strings.Contains(chips, "stageTrackerPriorityChipHtml(item)") {
		t.Fatalf("the row's chip cluster must render the priority chip:\n%s", chips)
	}
	if !strings.Contains(chips, "person + endUser + priorityChip + withheldChip") {
		t.Fatalf("the priority chip must sit after the end-user chip and before the held-back chip:\n%s", chips)
	}
	phone := jsFunc(t, html, "stageTrackerPhoneRowHtml")
	if !strings.Contains(phone, "stageTrackerPriorityChipHtml(item)") {
		t.Fatalf("the phone card must render the priority chip:\n%s", phone)
	}
	if !strings.Contains(html, `.ham-badge.ham-badge-customer, .ham-badge.ham-badge-priority {`) {
		t.Fatal("the priority chip has no style rule")
	}
	if !strings.Contains(html, `.ham-phone-state .ham-badge-customer, .ham-phone-state .ham-badge-priority {`) {
		t.Fatal("the phone card's priority chip has no phone-scale rule")
	}
}
