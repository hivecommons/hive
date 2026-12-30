package dashboard

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// contribute_activity_fix_attempt_result_test.go: hivecommons/hive#28095.
// The Live activity row of an ended fix attempt says how long it took,
// whether it pushed and, when it did not, why. A failed fix task has a row too.

// fixAttemptRows returns the feed's fix-attempt rows. It also fails the test on
// a "completed" or "failed" row, which would count toward streaks.
func fixAttemptRows(t *testing.T, hub *ContributeWSHub) []ActivityEntry {
	t.Helper()
	var rows []ActivityEntry
	for _, e := range hub.RecentActivity() {
		switch e.Action {
		case "completed", "failed":
			t.Errorf("a fix attempt was booked as a primary run: %+v", e)
		case activityFixAttemptFinished, activityFixAttemptFailed:
			rows = append(rows, e)
		}
	}
	return rows
}

func TestFixAttemptActivityCarriesResult(t *testing.T) {
	const fetchFirst = "GitHub rejected the push (fetch first)"
	for _, tc := range []struct {
		name       string
		push       string // the push check's answer; "" is no answer
		msg        WSMessage
		failed     bool
		wantAction string
		wantPush   string
		wantReason string
	}{
		{name: "pushed", push: fixPushPushed, msg: WSMessage{VerdictReason: "fixed the check"},
			wantAction: activityFixAttemptFinished, wantPush: "pushed"},
		{name: "not pushed, with the worker's reason", push: fixPushNone, msg: WSMessage{VerdictReason: fetchFirst},
			wantAction: activityFixAttemptFinished, wantPush: "not_pushed", wantReason: fetchFirst},
		{name: "not pushed, no reason", push: fixPushNone,
			wantAction: activityFixAttemptFinished, wantPush: "not_pushed"},
		{name: "unknown is not pushed nothing",
			wantAction: activityFixAttemptFinished, wantPush: "unknown"},
		{name: "push refused", msg: WSMessage{VerdictReason: "GitHub refused push: Permission to org/r.git denied to bob."},
			wantAction: activityFixAttemptFinished, wantPush: "refused", wantReason: "GitHub refused push: Permission to [project] denied to bob."},
		{name: "a reason is scrubbed and keeps its own repository's references", push: fixPushNone,
			msg:        WSMessage{VerdictReason: "org/r#9 covers this, mail me@example.com, token=abc123"},
			wantAction: activityFixAttemptFinished, wantPush: "not_pushed", wantReason: "#9 covers this, mail [email], token=[redacted]"},
		{name: "failed", push: fixPushNone, failed: true, msg: WSMessage{Reason: "the build broke", FailureKind: TaskFailureKindTask},
			wantAction: activityFixAttemptFailed, wantPush: "not_pushed", wantReason: "the build broke"},
		{name: "failed, push unknown", failed: true, msg: WSMessage{Reason: "the session ended"},
			wantAction: activityFixAttemptFailed, wantPush: "unknown", wantReason: "the session ended"},
		{name: "failed after a push", push: fixPushPushed, failed: true, msg: WSMessage{Reason: "the session ended"},
			wantAction: activityFixAttemptFailed, wantPush: "pushed", wantReason: "the session ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub, c, fix, _, _ := spawnedFixForDecline(t)
			hub.taskRunLogFile = filepath.Join(t.TempDir(), taskRunLogFileName)
			t.Cleanup(hub.fixPushChecks.Wait)
			hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) { return tc.push, tc.push != "" }
			c.mu.Lock()
			c.fixTasksAt[fix.TaskID] = time.Now().Add(-455 * time.Second)
			c.mu.Unlock()

			msg := tc.msg
			msg.TaskID = fix.TaskID
			settle := hub.completeFixTaskFrame
			if tc.failed {
				settle = hub.failFixTask
			}
			if !settle(c, msg) {
				t.Fatal("setup: the fix task was not settled")
			}
			hub.fixPushChecks.Wait()

			rows := fixAttemptRows(t, hub)
			if len(rows) != 1 {
				t.Fatalf("fix attempt rows = %d, want 1: %+v", len(rows), rows)
			}
			e := rows[0]
			if e.Action != tc.wantAction || e.FixPush != tc.wantPush || e.Reason != tc.wantReason {
				t.Errorf("row = action %q, fix_push %q, reason %q; want %q, %q, %q",
					e.Action, e.FixPush, e.Reason, tc.wantAction, tc.wantPush, tc.wantReason)
			}
			if e.DurationS < 455 || e.DurationS > 515 {
				t.Errorf("duration_s = %d, want about 455", e.DurationS)
			}
			if want := "fix-pr org/r#7 (task " + fix.TaskID + ")"; e.Task != want {
				t.Errorf("task = %q, want %q", e.Task, want)
			}

			// The row and the run history agree about the task.
			runs, _, err := readEffectiveModelRunsWithRework(hub.taskRunLogFile, 0)
			if err != nil || len(runs) != 1 {
				t.Fatalf("rework records = %+v, err = %v; want one", runs, err)
			}
			recorded := runs[0].FixPush
			if recorded == "" {
				recorded = "unknown"
			}
			if recorded != e.FixPush || int(runs[0].DurationS) != e.DurationS {
				t.Errorf("run history says %q in %ds, the row says %q in %ds",
					recorded, int(runs[0].DurationS), e.FixPush, e.DurationS)
			}
		})
	}
}

// Settling the task does not wait for GitHub (#25017): the row is booked when
// the background check answers.
func TestFixAttemptActivityWaitsForPushCheckInBackground(t *testing.T) {
	hub, c, fix, _, _ := spawnedFixForDecline(t)
	hub.taskRunLogFile = filepath.Join(t.TempDir(), taskRunLogFileName)
	answer := make(chan struct{})
	hub.fixPushCheckHook = func(string, []WSFixPR, time.Time) (string, bool) {
		<-answer
		return fixPushPushed, true
	}
	settled := hub.completeFixTaskFrame(c, WSMessage{TaskID: fix.TaskID})
	early := fixAttemptRows(t, hub)
	close(answer)
	hub.fixPushChecks.Wait()
	if !settled {
		t.Fatal("setup: the fix task was not settled")
	}
	if len(early) != 0 {
		t.Errorf("a row was booked before the push result was known: %+v", early)
	}
	if rows := fixAttemptRows(t, hub); len(rows) != 1 || rows[0].FixPush != fixPushPushed {
		t.Errorf("rows after the push check = %+v, want one pushed row", rows)
	}
}

// A bare "#N" stands for the task's repository only when it has just one.
func TestActivityTaskRepoOfFixAttempt(t *testing.T) {
	for task, want := range map[string]string{
		"fix-pr org/r#7 (task fix-1)":               "org/r",
		"fix-pr org/r#7, Org/R#8 (task fix-1)":      "Org/R",
		"fix-pr org/r#7, org/other#8 (task fix-1)":  "",
		"fix-pr something odd":                      "",
		"issue acme/widgets#1: fix the widget":      "acme/widgets",
		"fix-pr org/r#7 and more text (task fix-1)": "",
	} {
		if got := activityTaskRepo(task); got != want {
			t.Errorf("activityTaskRepo(%q) = %q, want %q", task, got, want)
		}
	}
}

func TestCCNarrateFixAttemptResult(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	body := renderContributePage(t)
	entry := func(e ActivityEntry) ActivityEntry {
		if e.Action == "" {
			e.Action = activityFixAttemptFinished
		}
		e.Timestamp, e.Username = "now", "knuckle"
		e.Task = "fix-pr acme/widgets#7, acme/gadgets#8 (task fix-1)"
		return e
	}
	long := "GitHub rejected the push <b>x</b> " + strings.Repeat("y", 150)
	entries := []ActivityEntry{
		entry(ActivityEntry{FixPush: "pushed", DurationS: 2820}),
		entry(ActivityEntry{FixPush: "not_pushed", DurationS: 455, Reason: "GitHub rejected the push (fetch first)"}),
		entry(ActivityEntry{FixPush: "refused", Reason: long}),
		entry(ActivityEntry{FixPush: "unknown"}),
		entry(ActivityEntry{}), // an older hub's entry
		entry(ActivityEntry{Action: activityFixAttemptFailed, FixPush: "not_pushed", DurationS: 600, Reason: "the build broke"}),
	}
	in, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	script := "var ccOpenReasons = {};\n" + extractJSFunc(t, body, "function esc(s){") + "\n"
	for _, fn := range []string{
		"ccIssueURL", "ccIssueLinkHTML", "ccTaskRefLink", "ccEffortWithSource", "ccModelWithSource",
		"ccAdvisorLabel", "ccPrewalkLabel", "ccFormatLoadout", "ccPRLine", "ccPersonName", "ccCompletedLook",
		"ccFixPushLook", "ccFmtDuration", "ccDurationLine", "ccActivityKey", "ccLongReason", "ccFixAttemptRefs", "ccNarrate",
	} {
		script += jsFunc(t, body, fn) + "\n"
	}
	script += "console.log(JSON.stringify(" + string(in) + ".map(ccNarrate)));\n"
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("ccNarrate render: %v\n%s", err, out)
	}
	var rows []struct{ Ic, Body string }
	if err := json.Unmarshal(out, &rows); err != nil || len(rows) != len(entries) {
		t.Fatalf("decode ccNarrate output: %v, %d rows\n%s", err, len(rows), out)
	}
	for i, tc := range []struct {
		name, icon string
		has, not   []string
	}{
		{"pushed", "⬆️", []string{" finished fix attempt ", `<span class="cc-log-pushed">pushed</span>`, `<span class="cc-log-dur">took 47m</span>`}, []string{"✅"}},
		{"not pushed", "➖", []string{`<span class="cc-log-none">not pushed</span> <span class="ref">(GitHub rejected the push (fetch first))</span>`, "took 8m"}, []string{"cc-log-pushed", "cc-log-err"}},
		{"refused", "⛔", []string{`<span class="cc-log-refused">push refused</span>`, `<details class="cc-log-why"`, "show all"}, []string{"<b>x</b>", "cc-log-dur"}},
		{"unknown", "❔", []string{">push unknown</span>"}, []string{"not pushed", "cc-log-dur"}},
		{"older hub", "⚡", []string{" finished fix attempt "}, []string{"push unknown", "not pushed", "cc-log-dur"}},
		{"failed", "❌", []string{" failed fix attempt ", "not pushed", `<span class="ref cc-log-err">(the build broke)</span>`, "took 10m"}, []string{"finished"}},
	} {
		row := rows[i]
		if row.Ic != tc.icon {
			t.Errorf("%s: icon = %q, want %q", tc.name, row.Ic, tc.icon)
		}
		for _, pr := range []string{"https://github.com/acme/widgets/pull/7", "https://github.com/acme/gadgets/pull/8"} {
			if !strings.Contains(row.Body, `href="`+pr+`"`) {
				t.Errorf("%s: the row lost its link to %s:\n%s", tc.name, pr, row.Body)
			}
		}
		for _, want := range tc.has {
			if !strings.Contains(row.Body, want) {
				t.Errorf("%s: the row has no %q:\n%s", tc.name, want, row.Body)
			}
		}
		for _, bad := range tc.not {
			if strings.Contains(row.Body, bad) {
				t.Errorf("%s: the row has %q:\n%s", tc.name, bad, row.Body)
			}
		}
	}
}
