package dashboard

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// contribute_activity_fix_attempt_links_test.go: hivecommons/hive#25795.
// A "finished fix attempt" Live Activity row names the pull requests the fix
// worked on ("fix-pr owner/repo#N (task <id>)", built by
// fixAttemptActivity). Each owner/repo#N must be a link to that pull
// request, like the issue on a "completed" row. A task in any other shape
// stays plain, escaped text.

// narrateFixAttempts runs the page's real ccNarrate on one "finished fix
// attempt" entry per task and returns each row's HTML body.
func narrateFixAttempts(t *testing.T, tasks []string) []string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := renderContributePage(t)
	// Optional so that, before the fix, the test fails on its assertions and
	// not on a missing function.
	fixRefs, _ := jsFuncOptional(body, "ccFixAttemptRefs")
	in, err := json.Marshal(tasks)
	if err != nil {
		t.Fatal(err)
	}
	script := extractJSFunc(t, body, "function esc(s){") + "\n" +
		jsFunc(t, body, "ccIssueURL") + "\n" +
		jsFunc(t, body, "ccIssueLinkHTML") + "\n" +
		jsFunc(t, body, "ccTaskRefLink") + "\n" +
		jsFunc(t, body, "ccEffortWithSource") + "\n" +
		jsFunc(t, body, "ccModelWithSource") + "\n" +
		jsFunc(t, body, "ccAdvisorLabel") + "\n" +
		jsFunc(t, body, "ccPrewalkLabel") + "\n" +
		jsFunc(t, body, "ccFormatLoadout") + "\n" +
		jsFunc(t, body, "ccPRLine") + "\n" +
		jsFunc(t, body, "ccPersonName") + "\n" +
		jsFunc(t, body, "ccCompletedLook") + "\n" +
		jsFunc(t, body, "ccFixPushLook") + "\n" +
		jsFunc(t, body, "ccFmtDuration") + "\n" +
		jsFunc(t, body, "ccDurationLine") + "\n" +
		fixRefs + "\n" +
		jsFunc(t, body, "ccNarrate") + "\n" +
		"const tasks = " + string(in) + ";\n" +
		"console.log(JSON.stringify(tasks.map(function(task){ return ccNarrate({action: 'finished fix attempt', username: 'kellyaa', task: task, cli: 'claude', model: 'claude-opus-5-5', timestamp: 'now'}).body; })));\n"
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("ccNarrate render: %v\n%s", err, out)
	}
	var rows []string
	if err := json.Unmarshal(out, &rows); err != nil {
		t.Fatalf("decode ccNarrate output: %v\n%s", err, out)
	}
	if len(rows) != len(tasks) {
		t.Fatalf("got %d rows for %d tasks", len(rows), len(tasks))
	}
	return rows
}

func prLinkHTML(ref, url string) string {
	return `<a class="cc-issue-link ref" href="` + url + `" target="_blank" rel="noopener noreferrer" title="Open on GitHub" data-stop-prop="1">` + ref + `<svg class="cc-issue-link-ic"`
}

// One PR: the reference is a link to the pull request; the kind and the task
// id stay as plain text around it; the loadout still follows.
func TestCCNarrateFixAttemptLinksOnePR(t *testing.T) {
	row := narrateFixAttempts(t, []string{"fix-pr hivecommons/forager#145 (task fix-9b4e53d0-3)"})[0]
	link := prLinkHTML("hivecommons/forager#145", "https://github.com/hivecommons/forager/pull/145")
	if !strings.Contains(row, link) {
		t.Errorf("finished fix attempt row has no link to https://github.com/hivecommons/forager/pull/145:\n%s", row)
	}
	want := ` finished fix attempt <span class="ref">fix-pr</span> ` + link
	if !strings.Contains(row, want) {
		t.Errorf("finished fix attempt row does not read %q:\n%s", want, row)
	}
	if !strings.Contains(row, `</svg></a> <span class="ref">(task fix-9b4e53d0-3)</span>`) {
		t.Errorf("the task id does not follow the link as plain text:\n%s", row)
	}
	if !strings.Contains(row, `via claude CLI with <span class="cc-loadout-model">claude-opus-5-5</span>`) {
		t.Errorf("the loadout is missing:\n%s", row)
	}
}

// Several PRs in one dispatch: each is its own link, comma separated.
func TestCCNarrateFixAttemptLinksEveryPR(t *testing.T) {
	row := narrateFixAttempts(t, []string{"fix-pr acme/widgets#7, acme/gadgets#8 (task fix-1)"})[0]
	first := prLinkHTML("acme/widgets#7", "https://github.com/acme/widgets/pull/7")
	second := prLinkHTML("acme/gadgets#8", "https://github.com/acme/gadgets/pull/8")
	if !strings.Contains(row, first) || !strings.Contains(row, second) {
		t.Errorf("finished fix attempt row does not link both PRs:\n%s", row)
	}
	if !strings.Contains(row, `</svg></a>, <a class="cc-issue-link ref" href="https://github.com/acme/gadgets/pull/8"`) {
		t.Errorf("the PR links are not separated by \", \":\n%s", row)
	}
}

// A task in another shape is never turned into a link, and is escaped.
func TestCCNarrateFixAttemptUnknownShapeStaysText(t *testing.T) {
	rows := narrateFixAttempts(t, []string{"fix-pr something odd", "fix-pr <img src=x>/y#1 (task t)"})
	if !strings.Contains(rows[0], ` finished fix attempt <span class="ref">fix-pr something odd</span>`) {
		t.Errorf("an unrecognised task is not shown as plain text:\n%s", rows[0])
	}
	for _, row := range rows {
		if strings.Contains(row, "<a ") || strings.Contains(row, "<img") {
			t.Errorf("an unrecognised task produced a link or raw HTML:\n%s", row)
		}
	}
}
