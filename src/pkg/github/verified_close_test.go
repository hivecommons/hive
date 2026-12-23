package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestParseVerificationMarkers(t *testing.T) {
	body := "Scanner verification: done.\n" + VerificationMarker(VerificationVerdictComplete, 19172, 19179) +
		"\n<!-- hive:verification verdict=partial prs=#5,acme/other#6,junk -->\n<!-- hive:verification verdict=maybe prs=1 -->"
	got := parseVerificationMarkers(body)
	if len(got) != 2 {
		t.Fatalf("markers = %+v, want the complete and partial ones (unknown verdict ignored)", got)
	}
	if got[0].Verdict != VerificationVerdictComplete || len(got[0].PRs) != 2 || got[0].PRs[0] != (ChildRef{Number: 19172}) {
		t.Errorf("complete marker = %+v", got[0])
	}
	if got[1].Verdict != VerificationVerdictPartial || len(got[1].PRs) != 2 || got[1].PRs[1] != (ChildRef{Repo: "acme/other", Number: 6}) {
		t.Errorf("partial marker = %+v (a non-number PR token is dropped)", got[1])
	}
	if VerificationMarker(VerificationVerdictPartial) != "<!-- hive:verification verdict=partial -->" {
		t.Errorf("marker without PRs = %q", VerificationMarker(VerificationVerdictPartial))
	}
}

func TestDecideVerifyCloseGuards(t *testing.T) {
	merged := []verifyClosePR{{Ref: ChildRef{Number: 21}, Cited: true, Merged: true}}
	ok := verifyCloseFacts{LatestVerdict: VerificationVerdictComplete, PRs: merged}
	if a, why := decideVerifyClose(ok); a != verifyCloseClose {
		t.Fatalf("complete, cited PR merged: action=%d (%s), want close", a, why)
	}
	cases := []struct {
		name string
		mut  func(*verifyCloseFacts)
		want verifyCloseAction
	}{
		{"held", func(f *verifyCloseFacts) { f.Held = true }, verifyCloseSkip},
		{"tracking", func(f *verifyCloseFacts) { f.Tracking = "label" }, verifyCloseSkip},
		{"umbrella", func(f *verifyCloseFacts) { f.Umbrella = true }, verifyCloseSkip},
		{"open children", func(f *verifyCloseFacts) { f.OpenChildren = true }, verifyCloseSkip},
		{"reopened by a person", func(f *verifyCloseFacts) { f.ReopenedBy = "alice" }, verifyCloseSkip},
		{"lane label removed by a person", func(f *verifyCloseFacts) { f.LaneRemovedBy = "alice" }, verifyCloseSkip},
		{"no marker", func(f *verifyCloseFacts) { f.NoVerdict = true }, verifyCloseSkip},
		{"partial", func(f *verifyCloseFacts) { f.LatestVerdict = VerificationVerdictPartial }, verifyClosePartial},
		{"one note carries both verdicts", func(f *verifyCloseFacts) { f.VerdictsDisagree = true }, verifyClosePark},
		{"cited PR not merged", func(f *verifyCloseFacts) {
			f.PRs = []verifyClosePR{{Ref: ChildRef{Number: 21}, Cited: true, Open: true}}
		}, verifyClosePark},
		{"open linked PR", func(f *verifyCloseFacts) {
			f.PRs = append(append([]verifyClosePR(nil), merged...), verifyClosePR{Ref: ChildRef{Number: 22}, Open: true})
		}, verifyClosePark},
		{"no cited PR", func(f *verifyCloseFacts) { f.PRs = nil }, verifyClosePark},
		{"too many PRs", func(f *verifyCloseFacts) { f.TooManyPRs = true }, verifyClosePark},
		{"reporter confirms", func(f *verifyCloseFacts) { f.ReporterGate = "human-filed bug" }, verifyClosePark},
		{"fix awaits a release or a reporter retest", func(f *verifyCloseFacts) { f.AwaitsReporter = "has not been released" }, verifyClosePark},
	}
	for _, tc := range cases {
		f := ok
		f.PRs = append([]verifyClosePR(nil), ok.PRs...)
		tc.mut(&f)
		if a, why := decideVerifyClose(f); a != tc.want {
			t.Errorf("%s: action=%d (%s), want %d", tc.name, a, why, tc.want)
		}
	}
	linkedClosed := ok
	linkedClosed.PRs = append(append([]verifyClosePR(nil), merged...), verifyClosePR{Ref: ChildRef{Number: 23}})
	if a, _ := decideVerifyClose(linkedClosed); a != verifyCloseClose {
		t.Error("a linked PR closed unmerged does not block the close")
	}
}

func TestVerifyCloseCandidate(t *testing.T) {
	base := IssueStageInput{Repo: "acme/widgets", Number: 7, Labels: []string{PartiallyAddressedLabel}}
	if !verifyCloseCandidate(base) {
		t.Fatal("a partially-addressed issue is a candidate")
	}
	for name, in := range map[string]IssueStageInput{
		"plain issue":   {Labels: []string{"bug"}},
		"held":          {Labels: []string{PartiallyAddressedLabel}, Held: true},
		"hold label":    {Labels: []string{PartiallyAddressedLabel, "hold"}},
		"tracker":       {Labels: []string{PartiallyAddressedLabel}, TrackerSignal: true},
		"open children": {Labels: []string{PartiallyAddressedLabel}, Children: &IssueChildren{Total: 2, Completed: 1}},
	} {
		if verifyCloseCandidate(in) {
			t.Errorf("%s: must not be read", name)
		}
	}
	if !verifyCloseCandidate(IssueStageInput{Labels: []string{VerifyCloseLabel}}) {
		t.Error("an issue already in the lane is re-read so it can close once the guards hold")
	}
}

type verifyCloseCase struct {
	labels   []string
	body     string
	timeline []map[string]any
	// pullRequests maps PR number to merged_at ("" = open / unmerged).
	pullRequests map[int]string
	// closedPRs are PR numbers that are closed (merged or not).
	closedPRs []int
}

// runVerifyCloseSweeps sweeps issue #7 at stageNow() and again one settle
// interval later. It returns whether it closed after each sweep, the
// comments posted and the labels added.
func runVerifyCloseSweeps(t *testing.T, tc verifyCloseCase) (afterFirst, afterSecond bool, comments, added []string, timelineGets int) {
	t.Helper()
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetAppBotLogin("hive[bot]")
	c.SetIssueStageLabels(func() IssueStagePolicy { return IssueStagePolicy{Enabled: true} })
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	fake.mu.Lock()
	fake.bodies[7] = tc.body
	fake.pullRequests = tc.pullRequests
	for _, n := range tc.closedPRs {
		fake.closed[n] = "completed"
	}
	fake.timelines = map[int][]map[string]any{7: tc.timeline}
	fake.mu.Unlock()

	build := func() *ActionableResult {
		result := &ActionableResult{}
		result.Issues = IssueResultFromItems([]Issue{{Repo: "acme/widgets", Number: 7, Title: "Slice 5: knowledge advise route", Body: tc.body,
			Labels: append([]string{stagelabels.Actionable.Label()}, tc.labels...)}})
		return result
	}
	syncSeeded(t, fake, c, build(), store, stageNow())
	fake.mu.Lock()
	_, afterFirst = fake.closed[7]
	fake.mu.Unlock()
	syncSeeded(t, fake, c, build(), store, stageNow().Add(verifyCloseSettleInterval+time.Minute))
	fake.mu.Lock()
	defer fake.mu.Unlock()
	_, afterSecond = fake.closed[7]
	return afterFirst, afterSecond, append([]string(nil), fake.commentBodies[7]...), append([]string(nil), fake.added[7]...), fake.timelineGets
}

func scannerNote(marker string) map[string]any {
	return timelineEvent("commented", "hive[bot]", "Bot", "Scanner verification: #21 implements it.\n"+marker, "2026-11-19T04:54:00Z")
}

func TestVerifiedClose_CompleteClosesAfterSettleWithEvidence(t *testing.T) {
	first, second, comments, _, _ := runVerifyCloseSweeps(t, verifyCloseCase{
		labels:       []string{PartiallyAddressedLabel},
		timeline:     []map[string]any{scannerNote(VerificationMarker(VerificationVerdictComplete, 21))},
		pullRequests: map[int]string{21: "2026-11-19T06:00:00Z"},
		closedPRs:    []int{21},
	})
	if first {
		t.Fatal("the first read must only record the evidence, not close")
	}
	if !second {
		t.Fatal("the same complete verdict on a second read must close the issue")
	}
	var evidence string
	for _, c := range comments {
		if strings.Contains(c, verifyCloseEvidenceMarker) {
			evidence = c
		}
	}
	if evidence == "" || !strings.Contains(evidence, "PR #21: merged") || !strings.Contains(evidence, parentAutoCloseMarker) {
		t.Fatalf("evidence comment = %q", comments)
	}
}

func TestVerifiedClose_GuardUnmetParksForAPerson(t *testing.T) {
	for name, tc := range map[string]verifyCloseCase{
		"cited PR still open": {
			timeline:     []map[string]any{scannerNote(VerificationMarker(VerificationVerdictComplete, 21))},
			pullRequests: map[int]string{21: ""},
		},
		"open linked PR": {
			timeline: []map[string]any{
				scannerNote(VerificationMarker(VerificationVerdictComplete, 21)),
				{"event": "cross-referenced", "created_at": "2026-11-19T05:00:00Z", "source": map[string]any{"type": "issue", "issue": map[string]any{
					"number": 22, "pull_request": map[string]any{"url": "https://api.example/pulls"},
					"repository": map[string]any{"full_name": "acme/widgets"},
				}}},
			},
			pullRequests: map[int]string{21: "2026-11-19T06:00:00Z", 22: ""},
			closedPRs:    []int{21},
		},
		"one note carries both verdicts": {
			timeline: []map[string]any{
				scannerNote(VerificationMarker(VerificationVerdictPartial, 21) + "\n" + VerificationMarker(VerificationVerdictComplete, 21)),
			},
			pullRequests: map[int]string{21: "2026-11-19T06:00:00Z"},
			closedPRs:    []int{21},
		},
	} {
		tc.labels = []string{PartiallyAddressedLabel}
		_, second, _, added, _ := runVerifyCloseSweeps(t, tc)
		if second {
			t.Errorf("%s: an unmet guard must not close", name)
		}
		if !slices.Contains(added, VerifyCloseLabel) {
			t.Errorf("%s: labels added = %v, want %s (the verify-close lane)", name, added, VerifyCloseLabel)
		}
	}
}

func TestVerifyCloseAwaitsReporter(t *testing.T) {
	for _, body := range []string{
		"Nothing more can be changed in the printer app; the rest depends on a Control Center release and a retest with the real printer.",
		"The fix is finished on the Control Center side, but it has not been released yet.",
		"The reporter should retest the M1212nf under \"Add Printer\" once the new images are out.",
		"Done here; the change is unreleased.",
		"This needs a retest on real hardware.",
	} {
		if verifyCloseAwaitsReporter(body) == "" {
			t.Errorf("%q: a fix still waiting on a release or a retest must be detected", body)
		}
	}
	for _, body := range []string{
		"Scanner verification: #21 implements it.\n" + VerificationMarker(VerificationVerdictComplete, 21),
		"Every acceptance criterion is met by #21; the tests cover the new route.",
		"The release shipped and the reporter confirmed the printer works.",
	} {
		if got := verifyCloseAwaitsReporter(body); got != "" {
			t.Errorf("%q: matched %q, want nothing", body, got)
		}
	}
}

// A user-filed kind/bug issue whose verdict is "nothing left in this repo;
// the reporter should retest after the release" must not be closed by the
// parent auto-close / verify-close sweep (hivecommons/hive#22568).
func TestVerifiedClose_UserBugAwaitingReleaseAndRetestIsNotClosed(t *testing.T) {
	note := timelineEvent("commented", "hive[bot]", "Bot",
		"Nothing more can be changed in the printer app. #21 is merged; the rest depends on a Control Center release "+
			"and a retest with the real printer. The reporter should retest once the new release is out.\n"+
			VerificationMarker(VerificationVerdictComplete, 21), "2026-12-06T01:25:00Z")
	_, second, comments, added, _ := runVerifyCloseSweeps(t, verifyCloseCase{
		labels:       []string{PartiallyAddressedLabel, "kind/bug", "triage/accepted"},
		body:         "My HP LaserJet M1212nf is not detected under Add Printer.",
		timeline:     []map[string]any{note},
		pullRequests: map[int]string{21: "2026-12-05T20:00:00Z"},
		closedPRs:    []int{21},
	})
	if second {
		t.Fatal("a verdict that says the fix awaits a release and a reporter retest must not close the issue")
	}
	for _, c := range comments {
		if strings.Contains(c, verifyCloseEvidenceMarker) {
			t.Fatalf("no close evidence comment may be posted: %q", c)
		}
	}
	if !slices.Contains(added, VerifyCloseLabel) {
		t.Fatalf("labels added = %v, want %s so a person confirms the close", added, VerifyCloseLabel)
	}

	// A later verdict that no longer waits on anything closes as before.
	later := timelineEvent("commented", "hive[bot]", "Bot",
		"The release shipped and the reporter confirmed the printer works.\n"+VerificationMarker(VerificationVerdictComplete, 21), "2026-12-08T01:25:00Z")
	_, second, _, _, _ = runVerifyCloseSweeps(t, verifyCloseCase{
		labels:       []string{PartiallyAddressedLabel},
		timeline:     []map[string]any{note, later},
		pullRequests: map[int]string{21: "2026-12-05T20:00:00Z"},
		closedPRs:    []int{21},
	})
	if !second {
		t.Fatal("a later verdict that no longer waits on a release or retest must close as before")
	}
}

func TestVerifiedClose_PartialLabelsVerifiedOpen(t *testing.T) {
	_, second, _, added, _ := runVerifyCloseSweeps(t, verifyCloseCase{
		labels:   []string{PartiallyAddressedLabel},
		timeline: []map[string]any{scannerNote(VerificationMarker(VerificationVerdictPartial, 21))},
	})
	if second || !slices.Contains(added, VerifiedOpenLabel) || slices.Contains(added, VerifyCloseLabel) {
		t.Fatalf("partial verdict: closed=%v added=%v, want hive/verified-open only", second, added)
	}
}

func TestVerifiedClose_NeverTouched(t *testing.T) {
	complete := []map[string]any{scannerNote(VerificationMarker(VerificationVerdictComplete, 21))}
	prs := map[int]string{21: "2026-11-19T06:00:00Z"}
	for name, tc := range map[string]verifyCloseCase{
		"hold":     {labels: []string{PartiallyAddressedLabel, "hold"}, timeline: complete},
		"tracking": {labels: []string{PartiallyAddressedLabel, "hive/tracking"}, timeline: complete},
		"umbrella": {labels: []string{PartiallyAddressedLabel, "epic"}, timeline: complete},
		"reopened by a person": {labels: []string{PartiallyAddressedLabel}, timeline: append(append([]map[string]any(nil), complete...),
			timelineEvent("reopened", "alice", "User", "", "2026-11-19T07:00:00Z"))},
		"lane label removed by a person": {labels: []string{PartiallyAddressedLabel}, timeline: append(append([]map[string]any(nil), complete...),
			map[string]any{"event": "unlabeled", "created_at": "2026-11-19T07:00:00Z", "label": map[string]any{"name": VerifyCloseLabel}, "actor": map[string]any{"login": "alice", "type": "User"}})},
		"marker from someone else": {labels: []string{PartiallyAddressedLabel}, timeline: []map[string]any{
			timelineEvent("commented", "mallory", "User", VerificationMarker(VerificationVerdictComplete, 21), "2026-11-19T04:54:00Z")}},
		"no marker, free text only": {labels: []string{PartiallyAddressedLabel}, timeline: []map[string]any{
			timelineEvent("commented", "hive[bot]", "Bot", "Scanner verification: this can be closed.", "2026-11-19T04:54:00Z")}},
	} {
		tc.pullRequests = prs
		tc.closedPRs = []int{21}
		_, second, _, added, _ := runVerifyCloseSweeps(t, tc)
		if second || slices.Contains(added, VerifyCloseLabel) {
			t.Errorf("%s: closed=%v added=%v, want nothing", name, second, added)
		}
	}
}

func TestVerifiedClose_PlainIssueCostsNoReads(t *testing.T) {
	_, second, _, _, gets := runVerifyCloseSweeps(t, verifyCloseCase{
		labels:   []string{"bug"},
		timeline: []map[string]any{scannerNote(VerificationMarker(VerificationVerdictComplete, 21))},
	})
	if second || gets != 0 {
		t.Fatalf("an issue no merged PR partly addressed is never read: closed=%v timeline reads=%d", second, gets)
	}
}

func TestVerifyCloseLabelParksInDecisionBucket(t *testing.T) {
	if got := hardSuppressIssueLabel([]string{VerifyCloseLabel}); got != VerifyCloseLabel {
		t.Fatalf("hardSuppressIssueLabel = %q, want %s: the lane keeps agents off the issue", got, VerifyCloseLabel)
	}
	if got := parkedOnPersonLabel(IssueStageInput{Labels: []string{VerifyCloseLabel}}); got != VerifyCloseLabel {
		t.Fatalf("parkedOnPersonLabel = %q, want the lane label (045)", got)
	}
}

func TestVerifiedClose_LaterCompleteSupersedesEarlierPartial(t *testing.T) {
	first, second, _, added, _ := runVerifyCloseSweeps(t, verifyCloseCase{
		labels: []string{PartiallyAddressedLabel, VerifiedOpenLabel},
		timeline: []map[string]any{
			scannerNote(VerificationMarker(VerificationVerdictPartial, 21)),
			timelineEvent("commented", "hive[bot]", "Bot", "Remainder shipped.\n"+VerificationMarker(VerificationVerdictComplete, 21, 22), "2026-11-20T04:54:00Z"),
		},
		pullRequests: map[int]string{21: "2026-11-19T06:00:00Z", 22: "2026-11-20T03:00:00Z"},
		closedPRs:    []int{21, 22},
	})
	if first || !second || slices.Contains(added, VerifyCloseLabel) {
		t.Fatalf("later complete after partial: closedFirst=%v closedSecond=%v added=%v, want close on the second read", first, second, added)
	}
}

func TestVerifiedClose_LaterCompleteWithOpenPRStillParks(t *testing.T) {
	_, second, _, added, _ := runVerifyCloseSweeps(t, verifyCloseCase{
		labels: []string{PartiallyAddressedLabel, VerifiedOpenLabel},
		timeline: []map[string]any{
			scannerNote(VerificationMarker(VerificationVerdictPartial, 21)),
			timelineEvent("commented", "hive[bot]", "Bot", VerificationMarker(VerificationVerdictComplete, 21, 22), "2026-11-20T04:54:00Z"),
		},
		pullRequests: map[int]string{21: "2026-11-19T06:00:00Z", 22: ""},
		closedPRs:    []int{21},
	})
	if second || !slices.Contains(added, VerifyCloseLabel) {
		t.Fatalf("closed=%v added=%v, want park", second, added)
	}
}

func TestVerifiedClose_LaterPartialLiftsOwnPark(t *testing.T) {
	timeline := []map[string]any{
		scannerNote(VerificationMarker(VerificationVerdictComplete, 21)),
		timelineEvent("commented", "hive[bot]", "Bot", VerificationMarker(VerificationVerdictPartial, 21), "2026-11-20T04:54:00Z"),
	}
	run := func(parkNote bool) (removed, added []string) {
		resetTrackerReadsForTest(t)
		fake := newIssueStageServer(t)
		c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
		c.SetAppBotLogin("hive[bot]")
		c.SetIssueStageLabels(func() IssueStagePolicy { return IssueStagePolicy{Enabled: true} })
		store := stagelabels.NewStore("", stageNow)
		store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
		fake.mu.Lock()
		fake.timelines = map[int][]map[string]any{7: timeline}
		if parkNote {
			fake.commentBodies[7] = []string{verifyCloseParkMarker + "\nparked"}
		}
		fake.mu.Unlock()
		build := func() *ActionableResult {
			result := &ActionableResult{}
			result.Issues = IssueResultFromItems([]Issue{{Repo: "acme/widgets", Number: 7, Title: "Slice 5", Labels: []string{stagelabels.Actionable.Label(), PartiallyAddressedLabel, VerifyCloseLabel}}})
			return result
		}
		syncSeeded(t, fake, c, build(), store, stageNow())
		syncSeeded(t, fake, c, build(), store, stageNow().Add(verifyCloseSettleInterval+time.Minute))
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return append([]string(nil), fake.removed[7]...), append([]string(nil), fake.added[7]...)
	}
	removed, added := run(true)
	if !slices.Contains(added, VerifiedOpenLabel) || !slices.Contains(removed, VerifyCloseLabel) {
		t.Fatalf("own park: added=%v removed=%v, want verified-open added and the lane label lifted", added, removed)
	}
	removed, _ = run(false)
	if slices.Contains(removed, VerifyCloseLabel) {
		t.Fatalf("a lane label without hive's own note is not lifted: removed=%v", removed)
	}
}

// A verify-close read refused for want of time or GitHub API budget is a
// deferral, not an unreadable issue: below the GitHub API critical floor the
// transport refuses every candidate's read the same way, and that refusal
// warned once per issue — 18 self-reports in ten minutes on bluefin
// (hivecommons/hive#26290). Anything else really is unreadable.
func TestVerifyCloseReadDeferred(t *testing.T) {
	resp := func(code int) *http.Response {
		return &http.Response{StatusCode: code, Request: &http.Request{Method: http.MethodGet, URL: &url.URL{Path: "/x"}}}
	}
	// The exact shape bluefin reported: go-github's *url.Error wrapping the
	// transport's critical-reserve refusal.
	reserve := &url.Error{Op: "Get", URL: "https://api.github.com/repos/projectbluefin/utah-packages/issues/1208",
		Err: &apiBudgetReserveError{msg: "github pacing: request refused below the GitHub API critical reserve (caller hive:issue_stage_labels, 249 core calls left, critical 250, reset in 6m57s)"}}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"critical reserve refusal", reserve, true},
		{"transport shed", &url.Error{Op: "Get", URL: "https://api.github.com/x", Err: pacingShedError(PacingLow, time.Minute, 30*time.Second)}, true},
		{"go-github rate limit", &gh.RateLimitError{Response: resp(http.StatusForbidden)}, true},
		{"go-github abuse limit", &gh.AbuseRateLimitError{Response: resp(http.StatusForbidden)}, true},
		{"sweep deadline", fmt.Errorf("Get %q: %w", "https://api.github.com/x", context.DeadlineExceeded), true},
		{"not found", &gh.ErrorResponse{Response: resp(http.StatusNotFound)}, false},
		{"permission denied", &gh.ErrorResponse{Response: resp(http.StatusForbidden)}, false},
		{"server error", &gh.ErrorResponse{Response: resp(http.StatusBadGateway)}, false},
		{"anything else", errors.New("boom"), false},
	} {
		if got := verifyCloseReadDeferred(tc.err); got != tc.want {
			t.Errorf("%s: verifyCloseReadDeferred = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// verifyCloseLogRecord is one captured log line: its level and message.
type verifyCloseLogRecord struct {
	level slog.Level
	msg   string
}

// verifyCloseLogSink is a slog.Handler that keeps every record.
type verifyCloseLogSink struct {
	mu   sync.Mutex
	recs []verifyCloseLogRecord
}

func (s *verifyCloseLogSink) Enabled(context.Context, slog.Level) bool { return true }
func (s *verifyCloseLogSink) Handle(_ context.Context, r slog.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs = append(s.recs, verifyCloseLogRecord{level: r.Level, msg: r.Message})
	return nil
}
func (s *verifyCloseLogSink) WithAttrs([]slog.Attr) slog.Handler { return s }
func (s *verifyCloseLogSink) WithGroup(string) slog.Handler      { return s }

func (s *verifyCloseLogSink) snapshot() []verifyCloseLogRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]verifyCloseLogRecord(nil), s.recs...)
}

// Below the GitHub API critical floor the transport refuses the verify-close
// read in place of a response. The sweep must stand down for the cycle — no
// close, no relabel — and report it as a Debug deferral, not the Warn that
// self-reported 18 times in ten minutes on bluefin (hivecommons/hive#26290).
func TestVerifiedClose_APICriticalReserveDeferralIsDebugNotWarn(t *testing.T) {
	resetTrackerReadsForTest(t)
	// A caution window an earlier test left on the shared pacer would pace
	// the calls the reserve does not refuse.
	ResetRateLimitPacingForTest()
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	sink := &verifyCloseLogSink{}
	logger := slog.New(sink)
	c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, logger)
	c.SetAppBotLogin("hive[bot]")
	c.SetIssueStageLabels(func() IssueStagePolicy { return IssueStagePolicy{Enabled: true} })
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	fake.mu.Lock()
	fake.timelines = map[int][]map[string]any{7: {scannerNote(VerificationMarker(VerificationVerdictComplete, 21))}}
	fake.pullRequests = map[int]string{21: "2026-11-19T06:00:00Z"}
	fake.closed[21] = "completed"
	fake.mu.Unlock()
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{{Repo: "acme/widgets", Number: 7, Title: "Slice 5: knowledge advise route",
		Labels: []string{stagelabels.Actionable.Label(), PartiallyAddressedLabel}}})
	fake.seed(result)

	// Arm the critical reserve exactly as bluefin hit it: 249 core calls
	// left against a critical floor of 250, reset in seven minutes.
	now := time.Now()
	resetRESTAccountingForTest(t, now)
	armAPIBudgetFloorsForTest(t, 800, 250)
	RecordRESTRequest("hive:eval_cycle", http.MethodGet, "/repos/o/r/issues", http.StatusOK, coreRateLimitHeader(249, 7200, now.Add(7*time.Minute)))
	// Keep the cold-start caution window out of the sweep: it would pace the
	// calls the reserve does not refuse.
	sharedSlowStartState.mu.Lock()
	prevColdStart := sharedSlowStartState.coldStartChecked
	sharedSlowStartState.coldStartChecked = true
	sharedSlowStartState.mu.Unlock()
	t.Cleanup(func() {
		sharedSlowStartState.mu.Lock()
		sharedSlowStartState.coldStartChecked = prevColdStart
		sharedSlowStartState.mu.Unlock()
	})

	SyncIssueStageLabels(context.Background(), c, result, store, stageNow(), logger)

	fake.mu.Lock()
	_, closedIssue := fake.closed[7]
	added := append([]string(nil), fake.added[7]...)
	fake.mu.Unlock()
	if closedIssue {
		t.Fatal("a read refused below the critical reserve must not close the issue")
	}
	if len(added) > 0 {
		t.Fatalf("a read refused below the critical reserve must not relabel the issue: %v", added)
	}
	var deferred bool
	for _, rec := range sink.snapshot() {
		if rec.level >= slog.LevelWarn && strings.Contains(rec.msg, "verify-close") {
			t.Errorf("a pacing deferral must not warn: [%s] %s", rec.level, rec.msg)
		}
		if rec.level == slog.LevelDebug && strings.Contains(rec.msg, "verify-close issue read deferred") {
			deferred = true
		}
	}
	if !deferred {
		t.Fatal("the refused read must be reported as a Debug deferral")
	}
}
