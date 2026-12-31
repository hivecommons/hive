package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/redmain"
)

// redMainTestServer serves acme/widget with "unit" required. state is the
// tip's latest "unit" run: "red", "green", "pending" (in progress) or
// "queued".
func redMainTestServer(t *testing.T, state *string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "widget", "default_branch": "main"})
	})
	mux.HandleFunc("/repos/acme/widget/branches/main/protection/required_status_checks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"strict": false, "contexts": []string{"unit"}})
	})
	mux.HandleFunc("/repos/acme/widget/rules/branches/main", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	})
	mux.HandleFunc("/repos/acme/widget/commits/main/check-runs", func(w http.ResponseWriter, r *http.Request) {
		unitRun := map[string]any{"id": 11, "name": "unit", "status": "completed", "conclusion": "success", "html_url": "https://github.test/acme/widget/runs/11", "head_sha": "abc1234", "started_at": "2026-10-22T07:50:00Z", "completed_at": "2026-10-22T08:00:00Z"}
		switch *state {
		case "red":
			unitRun["conclusion"] = "failure"
		case "pending", "queued":
			// A push to the red branch: the new tip's run has not concluded.
			status := "in_progress"
			if *state == "queued" {
				status = "queued"
			}
			unitRun = map[string]any{"id": 13, "name": "unit", "status": status, "html_url": "https://github.test/acme/widget/runs/13", "started_at": "2026-10-22T10:55:00Z"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "check_runs": []map[string]any{
			unitRun,
			// Red but not required: never trips the breaker.
			{"id": 12, "name": "flaky-optional", "status": "completed", "conclusion": "failure", "started_at": "2026-10-22T07:50:00Z", "completed_at": "2026-10-22T08:00:00Z"},
		}})
	})
	mux.HandleFunc("/repos/acme/widget/check-runs/11/annotations", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"path": "pkg/foo/foo_test.go", "annotation_level": "failure", "message": "TestFoo failed"},
			{"path": ".github", "annotation_level": "failure", "message": "Process completed with exit code 1."},
		})
	})
	mux.HandleFunc("/repos/acme/widget/commits/abc1234/pulls", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"number": 123, "state": "closed", "merged_at": "2026-10-22T07:40:00Z", "merge_commit_sha": "abc1234", "html_url": "https://github.test/acme/widget/pull/123"},
		})
	})
	mux.HandleFunc("/repos/acme/widget/issues", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("state") != "open" {
			t.Errorf("tracking issue lookup must list open issues, got state=%q", r.URL.Query().Get("state"))
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"number": 501, "title": "[shared-ci] lint failing across acme/widget"},
			{"number": 502, "title": "[shared-ci] unit failing across acme/widget"},
			{"number": 503, "title": "[shared-ci] unit failing across acme/other"},
		})
	})
	mux.HandleFunc("/repos/acme/widget/issues/601", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 601, "state": "open", "title": "[shared-ci] unit failing across acme/widget"})
	})
	mux.HandleFunc("/repos/acme/widget/issues/602", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 602, "state": "open", "title": "[shared-ci] lint failing across acme/widget"})
	})
	return httptest.NewServer(mux)
}

// Detection end to end: only a REQUIRED check red on the default branch
// counts, it trips only past the threshold, it carries the run URL, the
// failing files and the tracking issue, and it clears when main is green.
func TestSweepRedMainDetectsAndClears(t *testing.T) {
	state := "red"
	srv := redMainTestServer(t, &state)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	completed := time.Date(2026, 10, 22, 8, 0, 0, 0, time.UTC)

	res, err := c.SweepRedMain(context.Background(), completed.Add(time.Minute))
	if err != nil || res.Red != 1 || res.Skipped != 0 {
		t.Fatalf("SweepRedMain = %+v, %v", res, err)
	}
	if f := c.RedMainFact("widget", completed.Add(6*time.Hour-time.Second)); f != nil {
		t.Fatalf("tripped before the threshold: %+v", f)
	}
	// The Flow panel's reading has no threshold: the cause the first sweep
	// resolved is named at once, not six hours later
	// (hivecommons/hive#28743).
	if cause := c.RedMainCause("widget"); cause == nil || cause.Check != "unit" || cause.Suspect != 123 || !cause.Since.Equal(completed) {
		t.Fatalf("RedMainCause = %+v, want the fact the first sweep already resolved", cause)
	}
	f := c.RedMainFact("widget", completed.Add(6*time.Hour+time.Second))
	if f == nil {
		t.Fatal("not tripped after the threshold")
	}
	if f.Check != "unit" || f.Branch != "main" || f.TrackingIssue != 502 || f.RunURL != "https://github.test/acme/widget/runs/11" || !f.Since.Equal(completed) {
		t.Fatalf("fact = %+v", f)
	}
	if len(f.Paths) != 1 || f.Paths[0] != "pkg/foo/foo_test.go" {
		t.Fatalf("annotated paths = %v", f.Paths)
	}
	// The pull request that merged the commit the red settled at is the
	// likely cause the Flow panel names (hivecommons/hive#28743).
	if f.Suspect != 123 || f.SuspectURL != "https://github.test/acme/widget/pull/123" {
		t.Fatalf("suspect = #%d %q, want #123 from the commit's own pull request", f.Suspect, f.SuspectURL)
	}

	// Per-repo threshold override.
	c.SetRedMainThresholdFunc(func(string) time.Duration { return time.Hour })
	if c.RedMainFact("acme/widget", completed.Add(61*time.Minute)) == nil {
		t.Fatal("a 1h repo threshold must trip after 61m")
	}
	c.SetRedMainThresholdFunc(nil)

	state = "green"
	if _, err := c.SweepRedMain(context.Background(), completed.Add(7*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f := c.RedMainFact("widget", completed.Add(8*time.Hour)); f != nil {
		t.Fatalf("green main still tripped: %+v", f)
	}
	if f := c.RedMainCause("widget"); f != nil {
		t.Fatalf("green main still carries a cause: %+v", f)
	}
}

// A push to a red default branch must not restart the clock: while the new
// tip's run is queued or in progress the check is neither red nor green, so
// the entry keeps its original since and run, and only a completed green run
// clears it.
func TestSweepRedMainPendingTipKeepsClock(t *testing.T) {
	for _, pending := range []string{"pending", "queued"} {
		t.Run(pending, func(t *testing.T) {
			state := "red"
			srv := redMainTestServer(t, &state)
			defer srv.Close()
			c := newTestClient(t, srv, "acme", []string{"widget"})
			completed := time.Date(2026, 10, 22, 8, 0, 0, 0, time.UTC)

			if _, err := c.SweepRedMain(context.Background(), completed.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			state = pending
			for _, at := range []time.Duration{3 * time.Hour, 3*time.Hour + 10*time.Minute} {
				if _, err := c.SweepRedMain(context.Background(), completed.Add(at)); err != nil {
					t.Fatal(err)
				}
			}
			f := c.RedMainFact("widget", completed.Add(6*time.Hour+time.Second))
			if f == nil {
				t.Fatal("a pending tip dropped the red entry")
			}
			if !f.Since.Equal(completed) || f.RunURL != "https://github.test/acme/widget/runs/11" || f.TrackingIssue != 502 {
				t.Fatalf("pending tip changed the entry: %+v", f)
			}

			state = "green"
			if _, err := c.SweepRedMain(context.Background(), completed.Add(7*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if f := c.RedMainFact("widget", completed.Add(8*time.Hour)); f != nil {
				t.Fatalf("completed green run did not clear: %+v", f)
			}
		})
	}
}

// The refusal tells the agent to file the `[shared-ci]` issue and open the
// PR with `Fixes #<it>`; that PR must open before the next sweep sees the
// issue. A named issue that tracks another check does not count.
func TestRedMainPRRequestAcceptsFreshTrackingIssue(t *testing.T) {
	state := "red"
	srv := redMainTestServer(t, &state)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	now := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
	c.ObserveRedMain("widget", "main", map[string]redmain.RedRun{"unit": {URL: "run-url"}}, now.Add(-7*time.Hour))
	if f := c.RedMainFact("widget", now); f == nil || f.TrackingIssue != 0 {
		t.Fatalf("fact = %+v, want tripped with no tracking issue", f)
	}

	if r := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "widget", Title: "fix: lint", Body: "Fixes #602"}, now); r == "" {
		t.Error("an issue tracking another check must not let the PR open")
	}
	if r := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "widget", Title: "fix: unit", IssueN: []int{601}}, now); r != "" {
		t.Fatalf("a PR naming the freshly filed tracking issue must open: %s", r)
	}
	if f := c.RedMainFact("widget", now); f == nil || f.TrackingIssue != 601 {
		t.Fatalf("live-resolved tracking issue not recorded: %+v", f)
	}
}

func TestSharedCITrackingCheck(t *testing.T) {
	cases := []struct {
		title string
		want  string
		ok    bool
	}{
		{"[shared-ci] unit failing across acme/widget", "unit", true},
		{"[shared-ci] test (rest 1/5) failing across ACME/Widget", "test (rest 1/5)", true},
		{"[shared-ci] unit failing across acme/other", "", false},
		{"[shared-ci] unit failing", "unit", true},
		{"[shared-ci] fix the thing", "", false},
		{"unit failing across acme/widget", "", false},
	}
	for _, tc := range cases {
		got, ok := SharedCITrackingCheck(tc.title, "acme/widget")
		if got != tc.want || ok != tc.ok {
			t.Errorf("SharedCITrackingCheck(%q) = %q,%v want %q,%v", tc.title, got, ok, tc.want, tc.ok)
		}
	}
}

func redMainTestClient(now time.Time) *Client {
	c := &Client{org: "acme", repos: []string{"widget"}}
	c.ObserveRedMain("widget", "main", map[string]redmain.RedRun{"unit": {URL: "run-url", TrackingIssue: 42, Paths: []string{"pkg/foo/foo_test.go"}}}, now.Add(-7*time.Hour))
	return c
}

func TestDetectRedMainFixPRs(t *testing.T) {
	now := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
	c := redMainTestClient(now)
	fact := c.RedMainFact("widget", now)
	if fact == nil {
		t.Fatal("fact not tripped")
	}
	paths := map[int][]string{
		4: {"pkg/foo/foo.go"},
		5: {"docs/readme.md"},
	}
	prs := []PullRequest{
		{Repo: "acme/widget", Number: 1, Labels: []string{"fixes-main"}, CIStatus: "pending"},
		{Repo: "widget", Number: 2, LinkedIssues: []PRLinkedIssue{{Number: 42}}, CIStatus: "success", RequestedReviewers: []string{"alice"}},
		{Repo: "acme/widget", Number: 3, ReferencedIssues: []PRLinkedIssue{{Number: 42, Via: PRLinkViaRefs}}, CIStatus: "success"},
		{Repo: "acme/widget", Number: 4, CIStatus: "failure", Author: "bob", FailingChecks: []string{"unit"}},
		{Repo: "acme/widget", Number: 5, CIStatus: "success"},
		{Repo: "acme/other", Number: 6, Labels: []string{"fixes-main"}},
	}
	fixes := DetectRedMainFixPRs(fact, prs, func(_ string, n int, _ string) []string { return paths[n] })
	var got []int
	for _, f := range fixes {
		got = append(got, f.Number)
	}
	// #2 is confirmed (green while main is red) so it leads; #3 only Refs the
	// tracking issue; #5 is green but green alone is not detection; #6 is
	// another repo.
	if want := []int{2, 1, 4}; len(got) != len(want) || got[0] != 2 || got[1] != 1 || got[2] != 4 {
		t.Fatalf("fix PRs = %v, want %v", got, want)
	}
	if fixes[0].Via != redmain.ViaTrackingIssue || !fixes[0].Confirmed || fixes[0].WaitingOn != "@alice" {
		t.Fatalf("fix #2 = %+v", fixes[0])
	}
	if fixes[1].Via != redmain.ViaLabel || fixes[1].WaitingOn != "CI" {
		t.Fatalf("fix #1 = %+v", fixes[1])
	}
	if fixes[2].Via != redmain.ViaFileOverlap || fixes[2].WaitingOn != "@bob (CI red)" {
		t.Fatalf("fix #4 = %+v", fixes[2])
	}
}

// Pause and resume at the hive-open-pr choke point: a new PR is refused while
// main is red past the threshold (naming the check and the fix PR), a PR that
// fixes main still opens, and the pause lifts once main is green.
func TestRedMainPRRequestPauseAndResume(t *testing.T) {
	now := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
	c := redMainTestClient(now)
	actionable := &ActionableResult{PRs: PRResult{Items: []PullRequest{
		{Repo: "acme/widget", Number: 77, Labels: []string{"fixes-main"}, CIStatus: "success"},
		{Repo: "acme/widget", Number: 78},
	}}}
	c.StampRedMain(actionable, nil, now)
	if f := RedMainFactFor(actionable.RedMain, "widget"); f == nil || len(f.FixPRs) != 1 || f.FixPRs[0].Number != 77 {
		t.Fatalf("stamped red-main = %+v", actionable.RedMain)
	}

	reason := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "widget", Title: "feat: new thing", Body: "Fixes #9"}, now)
	for _, want := range []string{`"unit"`, "#77", "Fixes #42"} {
		if !strings.Contains(reason, want) {
			t.Errorf("refusal missing %q: %s", want, reason)
		}
	}
	if r := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "widget", IssueN: []int{42}}, now); r != "" {
		t.Errorf("a PR declaring the tracking issue must open: %s", r)
	}
	if r := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "acme/widget", Body: "Fixes #42"}, now); r != "" {
		t.Errorf("a PR closing the tracking issue must open: %s", r)
	}
	if r := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "other", Body: "x"}, now); r != "" {
		t.Errorf("another repo is not paused: %s", r)
	}
	// Below the threshold nothing is paused.
	if r := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "widget"}, now.Add(-2*time.Hour)); r != "" {
		t.Errorf("paused before the threshold: %s", r)
	}

	// Main goes green: pause and stamp lift with nothing to undo.
	c.ObserveRedMain("widget", "main", nil, now)
	if r := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "widget"}, now); r != "" {
		t.Errorf("pause did not lift on green: %s", r)
	}
	c.StampRedMain(actionable, nil, now)
	if actionable.RedMain != nil {
		t.Errorf("green main still stamped: %+v", actionable.RedMain)
	}
}

// Active stacking on the fix-main PR (hivecommons/hive#22889): under mode
// dependent or family, a new PR whose base is the head branch of the hive's
// own fix-main PR opens while main is red. Mode off, a person's fix PR or
// any other base keeps the pause.
func TestRedMainPRRequestStackedOnFix(t *testing.T) {
	now := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
	stacked := PRRequest{Repo: "widget", Head: "hive/new-thing", Base: "hive/fix-unit", Title: "feat: new thing", Body: "Fixes #9\n\nStacked on #77"}
	stamp := func(c *Client, appAuthored bool) {
		actionable := &ActionableResult{PRs: PRResult{Items: []PullRequest{
			{Repo: "acme/widget", Number: 77, Labels: []string{"fixes-main"}, HeadRef: "hive/fix-unit", AppAuthored: appAuthored},
		}}}
		c.StampRedMain(actionable, nil, now)
	}
	policy := func(mode string) func(string) config.StackedPRsPolicy {
		return func(repo string) config.StackedPRsPolicy {
			pol := config.StackedPRsConfig{}.PolicyFor(repo)
			pol.Mode = mode
			return pol
		}
	}

	c := redMainTestClient(now)
	stamp(c, true)
	if r := c.redMainPRRequestRefusal(context.Background(), stacked, now); r == "" {
		t.Fatal("mode off must keep refusing a PR stacked on the fix")
	}
	for _, mode := range []string{config.StackModeDependent, config.StackModeFamily} {
		c.SetStackedPRsPolicy(policy(mode))
		if r := c.redMainPRRequestRefusal(context.Background(), stacked, now); r != "" {
			t.Errorf("mode %s: a layer on the hive's fix-main PR must open: %s", mode, r)
		}
	}
	other := stacked
	other.Base = "main"
	if r := c.redMainPRRequestRefusal(context.Background(), other, now); r == "" {
		t.Error("a new PR on the red default branch must still be refused")
	}
	other.Base = ""
	if r := c.redMainPRRequestRefusal(context.Background(), other, now); r == "" {
		t.Error("a new PR with the default base must still be refused")
	}

	person := redMainTestClient(now)
	person.SetStackedPRsPolicy(policy(config.StackModeDependent))
	stamp(person, false)
	if r := person.redMainPRRequestRefusal(context.Background(), stacked, now); r == "" {
		t.Error("a PR stacked on a person's fix-main PR must still be refused")
	}
}

// A relay-recorded, non-App fix-main PR is a valid stacked base too
// (hivecommons/hive#22910); a person's PR without a record, a fork and mode
// off are still refused.
func TestRedMainPRRequestStackedOnRelayRecordedFix(t *testing.T) {
	now := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
	stacked := PRRequest{Repo: "widget", Head: "hive/new-thing", Base: "hive/fix-unit", Title: "feat: new thing", Body: "Fixes #9\n\nStacked on #77"}
	build := func(fork bool, mode string, recorded bool) *Client {
		c := redMainTestClient(now)
		if mode != "" {
			c.SetStackedPRsPolicy(func(repo string) config.StackedPRsPolicy {
				pol := config.StackedPRsConfig{}.PolicyFor(repo)
				pol.Mode = mode
				return pol
			})
		}
		if recorded {
			c.SetRelayOpenedPRLookup(func(repo string, number int) bool { return repo == "acme/widget" && number == 77 })
		}
		c.StampRedMain(&ActionableResult{PRs: PRResult{Items: []PullRequest{
			{Repo: "acme/widget", Number: 77, Labels: []string{"fixes-main"}, HeadRef: "hive/fix-unit", FromFork: fork},
		}}}, nil, now)
		return c
	}
	if r := build(false, config.StackModeDependent, true).redMainPRRequestRefusal(context.Background(), stacked, now); r != "" {
		t.Errorf("a layer on a relay-recorded fix must open: %s", r)
	}
	for name, c := range map[string]*Client{
		"no record":     build(false, config.StackModeDependent, false),
		"fork":          build(true, config.StackModeDependent, true),
		"mode off":      build(false, "", true),
		"mode off, set": build(false, config.StackModeOff, true),
	} {
		if r := c.redMainPRRequestRefusal(context.Background(), stacked, now); r == "" {
			t.Errorf("%s: must still be refused", name)
		}
	}
}

// A fix PR carried by an open stack PR is sidelined out of Items and Held,
// but it stays the fix for a red main: the stamp keeps it, records the
// stack that carries it, and the pause and the fix-main task then target
// the stack, not a second fix (hivecommons/hive#22656).
func TestStampRedMainKeepsCarriedFixPR(t *testing.T) {
	now := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
	c := redMainTestClient(now)
	actionable := &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{
		"widget": {PRs: []RepoWorkPR{
			{Repo: "acme/widget", Number: 76, Bucket: workBucketPRDraft, Reason: "Draft", Labels: []string{"fixes-main"}},
			{Repo: "acme/widget", Number: 77, Bucket: workBucketPRCarried, Reason: carriedReason(80), Labels: []string{"fixes-main"}, HeadSHA: "h77", URL: "https://github.test/acme/widget/pull/77"},
			{Repo: "acme/widget", Number: 78, Bucket: workBucketPRCarried, Reason: "Carried in ?", Labels: []string{"fixes-main"}},
			{Repo: "acme/other", Number: 79, Bucket: workBucketPRCarried, Reason: carriedReason(80), Labels: []string{"fixes-main"}},
		}},
	}}
	c.StampRedMain(actionable, nil, now)
	f := RedMainFactFor(actionable.RedMain, "widget")
	if f == nil || len(f.FixPRs) != 1 {
		t.Fatalf("stamped red-main = %+v, want only the carried fix #77", actionable.RedMain)
	}
	fix := f.FixPRs[0]
	if fix.Number != 77 || fix.CarriedBy != 80 || fix.Via != redmain.ViaLabel || fix.WaitingOn != "stack #80" {
		t.Fatalf("carried fix = %+v", fix)
	}
	if got := f.FixMainTask(); !strings.Contains(got, "the fix #77 is the bottom of stack #80") {
		t.Errorf("fix-main task must land the stack: %q", got)
	}

	reason := c.redMainPRRequestRefusal(context.Background(), PRRequest{Repo: "widget", Title: "feat: new thing"}, now)
	for _, want := range []string{"#77", "carried by stack #80", "help the stack land"} {
		if !strings.Contains(reason, want) {
			t.Errorf("refusal missing %q: %s", want, reason)
		}
	}
}

// Fix-main PRs rank ahead of everything else, including a T0 fix.
func TestReviewQueueFixesMainFirst(t *testing.T) {
	now := time.Date(2026, 10, 22, 15, 0, 0, 0, time.UTC)
	fact := &redmain.Fact{Repo: "acme/widget", Check: "unit", Since: now.Add(-8 * time.Hour), TrackingIssue: 42}
	prs := []PullRequest{
		{Repo: "widget", Number: 10, Title: "🐛 fix: crash", HeadSHA: "a", CIStatus: "success", CreatedAt: now.Add(-48 * time.Hour)},
		{Repo: "widget", Number: 11, Title: "🧪 test: more coverage", HeadSHA: "b", CIStatus: "success", CreatedAt: now.Add(-time.Hour), LinkedIssues: []PRLinkedIssue{{Number: 42}}},
		{Repo: "other", Number: 12, Title: "🧪 test: coverage", HeadSHA: "c", Labels: []string{"fixes-main"}, CreatedAt: now.Add(-time.Hour)},
	}
	q := BuildReviewQueue(prs, ReviewQueueOptions{Org: "acme", Now: now, RedMain: map[string]*redmain.Fact{"acme/widget": fact}})
	if len(q) != 3 || q[0].Number != 11 || !q[0].FixesMain || q[0].FixesMainVia != redmain.ViaTrackingIssue {
		t.Fatalf("queue = %+v, want #11 first as fixes-main", q)
	}
	if !strings.HasPrefix(q[0].Reasons[0], "fixes red main (unit red since") || !strings.Contains(q[0].Reasons[0], "confirmed") {
		t.Fatalf("reasons = %v", q[0].Reasons)
	}
	if q[1].Number != 10 || q[1].FixesMain || q[2].FixesMain {
		t.Fatalf("queue = %+v: the label on a PR in a green repo must not count", q)
	}

	// Main green again: ordinary order.
	q = BuildReviewQueue(prs, ReviewQueueOptions{Org: "acme", Now: now})
	if q[0].Number != 10 {
		t.Fatalf("green main queue = %+v, want the T0 fix first", q)
	}
	// ReviewQueueFromActionable reads the snapshot's stamp.
	a := &ActionableResult{PRs: PRResult{Items: prs}, RedMain: map[string]*redmain.Fact{"acme/widget": fact}}
	if q := ReviewQueueFromActionable(a, ReviewQueueOptions{Org: "acme", Now: now}); q[0].Number != 11 {
		t.Fatalf("snapshot queue = %+v, want #11 first", q)
	}
}

// The likely cause of a red base branch is the pull request that merged the
// commit the failing run settled at (hivecommons/hive#28743): an exact
// merge-commit match wins, otherwise the newest merged pull request that
// carries the commit; an open, unmerged or absent one is no cause, an empty
// SHA is no question, and the answer is cached per repository and commit.
func TestBaseRedSuspect(t *testing.T) {
	var pulls []map[string]any
	var asks int
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/commits/sha1/pulls", func(w http.ResponseWriter, r *http.Request) {
		asks++
		_ = json.NewEncoder(w).Encode(pulls)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	ctx := context.Background()

	if s := c.baseRedSuspect(ctx, "acme/widget", "acme", "widget", "  "); s != nil {
		t.Fatal("an empty SHA has no suspect")
	}
	for name, c2 := range map[string]struct {
		pulls []map[string]any
		want  int
	}{
		"exact match wins": {[]map[string]any{
			{"number": 130, "state": "closed", "merged_at": "2026-12-01T10:00:00Z", "merge_commit_sha": "other"},
			{"number": 120, "state": "closed", "merged_at": "2026-12-01T09:00:00Z", "merge_commit_sha": "sha1"},
		}, 120},
		"newest merged otherwise": {[]map[string]any{
			{"number": 118, "state": "closed", "merged_at": "2026-12-01T09:00:00Z", "merge_commit_sha": "m118"},
			{"number": 131, "state": "closed", "merged_at": "2026-12-01T11:00:00Z", "merge_commit_sha": "m131"},
		}, 131},
		"open does not count": {[]map[string]any{
			{"number": 140, "state": "open", "merge_commit_sha": "sha1"},
		}, 0},
		"closed unmerged does not count": {[]map[string]any{
			{"number": 141, "state": "closed", "merge_commit_sha": "sha1"},
		}, 0},
	} {
		pulls = c2.pulls
		c.redMainMu.Lock()
		c.redMain.suspects = nil
		c.redMainMu.Unlock()
		s := c.baseRedSuspect(ctx, "acme/widget", "acme", "widget", "sha1")
		if c2.want == 0 {
			if s != nil {
				t.Errorf("%s: suspect = %+v, want none", name, s)
			}
			continue
		}
		if s == nil || s.number != c2.want {
			t.Errorf("%s: suspect = %+v, want #%d", name, s, c2.want)
		}
	}
	// The answer is cached: a second ask of the same commit costs no call,
	// and a commit nothing merged stays no-suspect the same way.
	pulls = []map[string]any{{"number": 150, "state": "closed", "merged_at": "2026-12-01T09:00:00Z", "merge_commit_sha": "sha1", "html_url": "https://github.test/acme/widget/pull/150"}}
	c.redMainMu.Lock()
	c.redMain.suspects = nil
	c.redMainMu.Unlock()
	before := asks
	first := c.baseRedSuspect(ctx, "acme/widget", "acme", "widget", "sha1")
	if first == nil || first.number != 150 || first.url != "https://github.test/acme/widget/pull/150" {
		t.Fatalf("cached suspect = %+v, want #150 with its page", first)
	}
	if again := c.baseRedSuspect(ctx, "acme/widget", "acme", "widget", "sha1"); again != first || asks != before+1 {
		t.Fatalf("second ask made a call (asks %d -> %d) or answered differently: %+v", before, asks, again)
	}
}

// A failed suspect lookup is not cached (hivecommons/hive#28743): one
// transient 5xx or rate limit answers no suspect for that sweep only, so
// the next sweep asks again and the cause is named as soon as it is read.
func TestBaseRedSuspectRetriesFailedLookup(t *testing.T) {
	var asks int
	failing := true
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/commits/sha1/pulls", func(w http.ResponseWriter, r *http.Request) {
		asks++
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"number": 150, "state": "closed", "merged_at": "2026-12-01T09:00:00Z", "merge_commit_sha": "sha1", "html_url": "https://github.test/acme/widget/pull/150"},
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	ctx := context.Background()

	if s := c.baseRedSuspect(ctx, "acme/widget", "acme", "widget", "sha1"); s != nil {
		t.Fatal("a failed lookup answers no suspect")
	}
	if asks != 1 {
		t.Fatalf("asks = %d, want 1", asks)
	}
	failing = false
	s := c.baseRedSuspect(ctx, "acme/widget", "acme", "widget", "sha1")
	if s == nil || s.number != 150 || s.url != "https://github.test/acme/widget/pull/150" {
		t.Fatalf("suspect = %+v, want #150 with its page once the lookup succeeds", s)
	}
	if asks != 2 {
		t.Fatalf("asks = %d, want 2: a failed lookup must not be cached", asks)
	}
	if again := c.baseRedSuspect(ctx, "acme/widget", "acme", "widget", "sha1"); again != s || asks != 2 {
		t.Fatalf("successful answer not cached (asks %d): %+v", asks, again)
	}
}
