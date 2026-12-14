package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/fleetreport/slogfeed"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/reviewfeedback"
)

type fakeFeedbackSource struct {
	byKey    map[string]github.PRFeedback
	err      error
	comments []string
}

func (f *fakeFeedbackSource) FetchPRFeedback(_ context.Context, repo string, number int) (github.PRFeedback, error) {
	if f.err != nil {
		return github.PRFeedback{}, f.err
	}
	return f.byKey[reviewfeedback.Key(repo, number)], nil
}

func (f *fakeFeedbackSource) CreateIssueComment(_ context.Context, _ string, _ int, body string) error {
	f.comments = append(f.comments, body)
	return nil
}

func (f *fakeFeedbackSource) IssueCommentPosted(_ context.Context, _ string, _ int, body string) (bool, error) {
	return slices.Contains(f.comments, body), nil
}

type recordingKicker struct {
	kicks map[string][]string
	err   error
}

func (k *recordingKicker) Kick(agent, message string) error {
	if k.err != nil {
		return k.err
	}
	if k.kicks == nil {
		k.kicks = map[string][]string{}
	}
	k.kicks[agent] = append(k.kicks[agent], message)
	return nil
}

var wireTestLimits = reviewfeedback.Limits{Debounce: 3 * time.Minute, Window: 24 * time.Hour, WindowCap: 2, MaxItems: 30}

const feedbackTestKey = "cncf/techdocs#424"

func feedbackSweepFor(t *testing.T, src *fakeFeedbackSource, kicker fixKicker, route func(string) reviewFeedbackRoute, now time.Time) reviewFeedbackSweep {
	t.Helper()
	store, _ := reviewfeedback.Open(t.TempDir())
	return reviewFeedbackSweep{
		Source: src, Store: store, Kicker: kicker, Route: route, Now: now, Logger: discardLogger(), Limits: wireTestLimits,
		Owners: map[string]string{feedbackTestKey: "quality"},
	}
}

func openDraftFeedback() github.PRFeedback {
	return github.PRFeedback{State: "open", Draft: true, HeadRef: "quality/x", Source: "graphql", Items: []github.FeedbackItem{
		{ID: "inline:11", ThreadID: "T1", Kind: github.PRCommentInline, Author: "nate", Body: "score is too high", Path: "a.md", CreatedAt: time.Now().Add(-time.Hour)},
		{ID: "inline:12", ThreadID: "T2", Kind: github.PRCommentInline, Author: "nate", Body: "misleading phrase", Path: "a.md", CreatedAt: time.Now().Add(-time.Hour)},
	}}
}

func routeTo(agent string) func(string) reviewFeedbackRoute {
	return func(string) reviewFeedbackRoute { return reviewFeedbackRoute{Agent: agent} }
}

// A draft PR in a remote repo (not one the hive manages) with unanswered
// inline feedback kicks the authoring agent once, and the same comments never
// kick it again, even much later.
func TestReviewFeedbackSweep_DraftRemotePRKicksOnceAndNeverAgain(t *testing.T) {
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: openDraftFeedback()}}
	kicker := &recordingKicker{}
	now := time.Now()
	s := feedbackSweepFor(t, src, kicker, routeTo("quality"), now)

	res := s.run(context.Background(), parseReviewFeedbackKey)
	if res.Kicked != 1 || len(kicker.kicks["quality"]) != 1 {
		t.Fatalf("res = %+v kicks = %v, want one kick to quality", res, kicker.kicks)
	}
	brief := kicker.kicks["quality"][0]
	for _, want := range []string{"cncf/techdocs#424", "inline:11", "inline:12", "thread T1", "whether or not the PR is a draft"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief missing %q", want)
		}
	}
	s.Now = now.Add(24 * time.Hour)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 0 || len(kicker.kicks["quality"]) != 1 {
		t.Fatalf("handled comments re-kicked: %+v", res)
	}
}

// Nine existing comments go out as one coalesced kick, and a comment posted
// afterwards (while the agent may still be working) is held for the debounce
// and then triggers a second kick carrying only it.
func TestReviewFeedbackSweep_NineCommentsOneKick_ThenFollowUpKick(t *testing.T) {
	now := time.Now()
	fb := openDraftFeedback()
	fb.Items = nil
	for i := 0; i < 9; i++ {
		fb.Items = append(fb.Items, github.FeedbackItem{ID: "inline:" + string(rune('a'+i)), Kind: github.PRCommentInline, Author: "nate", Body: "c", CreatedAt: now.Add(-time.Hour)})
	}
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: fb}}
	kicker := &recordingKicker{}
	s := feedbackSweepFor(t, src, kicker, routeTo("quality"), now)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 1 || len(kicker.kicks["quality"]) != 1 {
		t.Fatalf("res = %+v, want one kick", res)
	}
	for _, id := range []string{"inline:a", "inline:i"} {
		if !strings.Contains(kicker.kicks["quality"][0], id) {
			t.Fatalf("brief missing %s", id)
		}
	}

	later := fb
	later.Items = append(append([]github.FeedbackItem{}, fb.Items...), github.FeedbackItem{ID: "inline:new", Kind: github.PRCommentInline, Author: "nate", Body: "one more", CreatedAt: now.Add(time.Minute)})
	src.byKey[feedbackTestKey] = later
	s.Now = now.Add(time.Minute + 30*time.Second)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Debounced != 1 || res.Kicked != 0 {
		t.Fatalf("res = %+v, want the new comment held for the debounce", res)
	}
	s.Now = now.Add(5 * time.Minute)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 1 || len(kicker.kicks["quality"]) != 2 {
		t.Fatalf("res = %+v, want a second kick within minutes", res)
	}
	second := kicker.kicks["quality"][1]
	if !strings.Contains(second, "inline:new") || strings.Contains(second, "inline:a") {
		t.Fatalf("follow-up brief must carry only the new comment")
	}
}

// Hitting the rolling cap is a visible needs-human note, not silence, and a
// person's next comment resumes kicks.
func TestReviewFeedbackSweep_CapIsVisibleAndResetsOnNewFeedback(t *testing.T) {
	now := time.Now()
	mk := func(id string, at time.Time) github.PRFeedback {
		fb := openDraftFeedback()
		fb.Items = []github.FeedbackItem{{ID: id, Kind: github.PRCommentInline, Author: "nate", Body: "x", CreatedAt: at}}
		return fb
	}
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{}}
	kicker := &recordingKicker{}
	s := feedbackSweepFor(t, src, kicker, routeTo("quality"), now)
	for i := 0; i < wireTestLimits.WindowCap; i++ {
		src.byKey[feedbackTestKey] = mk("inline:"+string(rune('a'+i)), now.Add(-time.Hour))
		s.Now = now.Add(time.Duration(i) * time.Minute)
		s.run(context.Background(), parseReviewFeedbackKey)
	}
	src.byKey[feedbackTestKey] = mk("inline:capped", now.Add(-time.Hour))
	s.Now = now.Add(10 * time.Minute)
	res := s.run(context.Background(), parseReviewFeedbackKey)
	if res.CapReached != 1 || res.NeedsHuman != 1 || len(src.comments) != 1 || !strings.Contains(src.comments[0], "resets") {
		t.Fatalf("res = %+v comments = %q, want a visible cap note", res, src.comments)
	}
	src.byKey[feedbackTestKey] = mk("inline:fresh", now.Add(12*time.Minute))
	s.Now = now.Add(20 * time.Minute)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 1 {
		t.Fatalf("res = %+v, want kicks to resume after new human feedback", res)
	}
}

func TestReviewFeedbackSweep_PausedAgentStaysPaused_ClosedPRSkipped(t *testing.T) {
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: openDraftFeedback()}}
	kicker := &recordingKicker{}
	s := feedbackSweepFor(t, src, kicker, func(string) reviewFeedbackRoute { return reviewFeedbackRoute{Paused: true} }, time.Now())
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Checked != 0 || len(kicker.kicks) != 0 {
		t.Fatalf("paused agent was reached: %+v", res)
	}
	closed := openDraftFeedback()
	closed.State = "merged"
	src.byKey[feedbackTestKey] = closed
	s.Route = routeTo("quality")
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 0 {
		t.Fatalf("merged PR kicked: %+v", res)
	}
}

func TestReviewFeedbackSweep_UndeliverableKickIsRetried_FetchErrorSkips(t *testing.T) {
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: openDraftFeedback()}}
	kicker := &recordingKicker{err: errors.New("agent busy")}
	s := feedbackSweepFor(t, src, kicker, routeTo("quality"), time.Now())
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 0 {
		t.Fatalf("res = %+v", res)
	}
	kicker.err = nil
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 1 {
		t.Fatalf("refused kick must be retried, res = %+v", res)
	}
	src.err = errors.New("rate limited")
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Errors != 1 {
		t.Fatalf("res = %+v, want a counted fetch error", res)
	}
}

// No agent can take it: a person is told once, with a needs-human note.
func TestReviewFeedbackSweep_NoAgentPostsNeedsHumanOnce(t *testing.T) {
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: openDraftFeedback()}}
	kicker := &recordingKicker{}
	s := feedbackSweepFor(t, src, kicker, func(string) reviewFeedbackRoute {
		return reviewFeedbackRoute{Reason: "no fallback agent is configured"}
	}, time.Now())
	s.run(context.Background(), parseReviewFeedbackKey)
	s.run(context.Background(), parseReviewFeedbackKey)
	if len(src.comments) != 1 || !strings.Contains(src.comments[0], github.FeedbackNeedsHumanMarker) || strings.Contains(src.comments[0], "@") {
		t.Fatalf("comments = %q, want exactly one marked note without mentions", src.comments)
	}
	if len(kicker.kicks) != 0 {
		t.Fatal("nothing should have been kicked")
	}
}

func TestParseReviewFeedbackKey(t *testing.T) {
	if r, n, ok := parseReviewFeedbackKey("cncf/techdocs#424"); !ok || r != "cncf/techdocs" || n != 424 {
		t.Fatalf("got %q %d %v", r, n, ok)
	}
	for _, bad := range []string{"techdocs#424", "a/b#", "a/b#x", "#3", "a/b"} {
		if _, _, ok := parseReviewFeedbackKey(bad); ok {
			t.Errorf("%q must not parse", bad)
		}
	}
}

// A reply the proxy refused (#19096) is handed to a person once with the
// drafted text, even when no new feedback is waiting, and a second pass inside
// the window posts nothing more.
func TestReviewFeedbackSweep_RefusedReplyPostsDraftsOnce(t *testing.T) {
	fb := openDraftFeedback()
	fb.Items = nil
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: fb}}
	now := time.Now()
	s := feedbackSweepFor(t, src, &recordingKicker{}, routeTo("quality"), now)
	if err := s.Store.RecordBlockedReply(feedbackTestKey, reviewfeedback.ReplyDraft{InReplyTo: "4616203214", Body: "Verified the scorecard; fixed in abc123.", Agent: "quality", At: now}); err != nil {
		t.Fatal(err)
	}
	res := s.run(context.Background(), parseReviewFeedbackKey)
	if res.NeedsHuman != 1 || len(src.comments) != 1 {
		t.Fatalf("needs_human=%d comments=%d, want one note", res.NeedsHuman, len(src.comments))
	}
	for _, want := range []string{github.FeedbackNeedsHumanMarker, "could not post its replies", "4616203214", "fixed in abc123"} {
		if !strings.Contains(src.comments[0], want) {
			t.Errorf("note missing %q:\n%s", want, src.comments[0])
		}
	}
	s.Now = now.Add(10 * time.Minute)
	if res := s.run(context.Background(), parseReviewFeedbackKey); res.NeedsHuman != 0 || len(src.comments) != 1 {
		t.Fatalf("second pass must not post again: needs_human=%d comments=%d", res.NeedsHuman, len(src.comments))
	}
}

func TestReviewThreadOwners_AuditOwnershipCachedAndCaseInsensitive(t *testing.T) {
	loads := 0
	now := time.Now()
	o := &reviewThreadOwners{
		org: func() string { return "cncf" },
		load: func(org string, _ time.Time) map[string]string {
			loads++
			return map[string]string{"cncf/techdocs#424": "quality"}
		},
		now: func() time.Time { return now },
	}
	cases := []struct {
		name      string
		repo      string
		number    int
		wantAgent string
		wantOK    bool
	}{
		{"hive-authored PR", "cncf/techdocs", 424, "quality", true},
		{"case-insensitive repo", "CNCF/TechDocs", 424, "quality", true},
		{"other PR", "cncf/techdocs", 425, "", false},
		{"other repo", "cncf/toc", 424, "", false},
	}
	for _, tc := range cases {
		agent, ok := o.owner(tc.repo, tc.number)
		if agent != tc.wantAgent || ok != tc.wantOK {
			t.Errorf("%s: owner=%q ok=%v, want %q %v", tc.name, agent, ok, tc.wantAgent, tc.wantOK)
		}
	}
	if loads != 1 {
		t.Fatalf("audit read %d times inside the TTL, want 1", loads)
	}
	now = now.Add(reviewThreadOwnersTTL)
	o.owner("cncf/techdocs", 424)
	if loads != 2 {
		t.Fatalf("audit must be re-read after the TTL, loads=%d", loads)
	}
}

func TestNewReviewThreadGuard_LoginsAndRefusedReplyKept(t *testing.T) {
	t.Setenv(reviewfeedback.DirEnvVar, t.TempDir())
	reviewFeedbackStoreMu.Lock()
	prev := reviewFeedbackStore
	reviewFeedbackStore = nil
	reviewFeedbackStoreMu.Unlock()
	t.Cleanup(func() {
		reviewFeedbackStoreMu.Lock()
		reviewFeedbackStore = prev
		reviewFeedbackStoreMu.Unlock()
	})
	g := newReviewThreadGuard(func() string { return "cncf" }, func() string { return " hive-app[bot] " }, discardLogger())
	if got := g.HiveLogins(); len(got) != 1 || got[0] != "hive-app[bot]" {
		t.Fatalf("logins = %v", got)
	}
	if got := newReviewThreadGuard(func() string { return "" }, func() string { return "" }, discardLogger()).HiveLogins(); got != nil {
		t.Fatalf("no App login must yield no logins, got %v", got)
	}
	now := time.Now()
	g.OnRefused(proxy.ReviewWriteRefusal{Agent: "quality", Repo: "cncf/techdocs", Number: 424, InReplyTo: "1", Body: "drafted", At: now})
	if due := openReviewFeedbackStore(discardLogger()).BlockedDraftsDue(feedbackTestKey, now, time.Hour); len(due) != 1 || due[0].Body != "drafted" {
		t.Fatalf("refused reply not kept: %+v", due)
	}
}

// The person's-PR base gate (#20634) counts a PR as the hive's only when the
// relay's audit record says it opened it.
func TestRelayOpenedFromOwners_OnlyRecordedPRs(t *testing.T) {
	now := time.Now()
	lookup := relayOpenedFromOwners(&reviewThreadOwners{
		org: func() string { return "o" },
		load: func(string, time.Time) map[string]string {
			return map[string]string{"o/r#7": "scanner"}
		},
		now: func() time.Time { return now },
	})
	if !lookup("o/r", 7) {
		t.Fatal("relay-opened PR o/r#7 not recognised")
	}
	if lookup("o/r", 8) || lookup("o/other", 7) {
		t.Fatal("a PR the relay did not open counted as the hive's")
	}
	if newRelayOpenedPRLookup(func() string { return "o" }) == nil {
		t.Fatal("newRelayOpenedPRLookup returned nil")
	}
}

// A PR one agent opened and another agent's relay request was later answered
// with (reused, or redirected as a duplicate) must be routed to the agent that
// opened it: the proxy's review-thread gate lets only that agent reply. Routed
// to the reusing agent, every drafted reply was refused and handed to a person
// (Danathar/zfs-kinoite-complex#678, 2026-12-01: opened by scanner, reused by
// sec-check, sec-check kicked, four replies refused "was opened by agent
// scanner, not by sec-check").
func TestReviewFeedbackOwners_RouteToTheAgentTheGateLetsReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	now := time.Now().UTC()
	opened := now.Add(-2 * time.Hour).Format(time.RFC3339)
	reused := now.Add(-time.Hour).Format(time.RFC3339)
	lines := `{"ts":"` + opened + `","user":"system","action":"agent_pr_created","detail":"repo=o/r, number=678, author=hive[bot], reused=false, duplicate_tree=false, duplicate_reason=","agent":"scanner"}
{"ts":"` + reused + `","user":"system","action":"agent_pr_created","detail":"repo=o/r, number=678, author=hive[bot], reused=true, duplicate_tree=false, duplicate_reason=overlapping-files","agent":"sec-check"}
{"ts":"` + opened + `","user":"system","action":"agent_pr_created","detail":"repo=r, number=5, author=hive[bot], reused=false","agent":"architect"}
{"ts":"` + reused + `","user":"system","action":"agent_pr_created","detail":"repo=o/r, number=2, author=andy, reused=true","agent":"quality"}
`
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	since := now.Add(-auditPRAttributionWindow)
	gate := &reviewThreadOwners{
		org:  func() string { return "o" },
		load: func(org string, since time.Time) map[string]string { return auditPRAgentsOpened(org, since, path) },
		now:  func() time.Time { return now },
	}

	owners := reviewFeedbackOwners("o", since, path, gate.owner)

	if gateAgent, _ := gate.owner("o/r", 678); owners["o/r#678"] != "scanner" || owners["o/r#678"] != gateAgent {
		t.Errorf("o/r#678 routed to %q; the review-thread gate lets only %q reply", owners["o/r#678"], gateAgent)
	}
	if owners["o/r#5"] != "architect" {
		t.Errorf("a PR opened and never reused keeps its opener, got %q", owners["o/r#5"])
	}
	// A PR the gate credits to no agent (only a reuse row: a person's PR) is
	// still read by the sweep, as before.
	if owners["o/r#2"] != "quality" {
		t.Errorf("a reused PR the gate credits to no agent must keep its audit owner, got %q", owners["o/r#2"])
	}
	if len(owners) != 3 {
		t.Errorf("the sweep's PR set must not change, got %v", owners)
	}
}

// The sweep's own wiring (newReviewFeedbackSweep, what sweepReviewFeedback
// runs) kicks the agent that opened a reused PR, not the agent whose request
// reused it.
func TestNewReviewFeedbackSweep_KicksTheOpenerOfAReusedPR(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	now := time.Now().UTC()
	opened := now.Add(-2 * time.Hour).Format(time.RFC3339)
	reused := now.Add(-time.Hour).Format(time.RFC3339)
	lines := `{"ts":"` + opened + `","user":"system","action":"agent_pr_created","detail":"repo=o/r, number=678, author=hive[bot], reused=false","agent":"scanner"}
{"ts":"` + reused + `","user":"system","action":"agent_pr_created","detail":"repo=o/r, number=678, author=hive[bot], reused=true, duplicate_reason=overlapping-files","agent":"sec-check"}
`
	if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Project.Org = "o"
	store, _ := reviewfeedback.Open(t.TempDir())
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{"o/r#678": openDraftFeedback()}}
	kicker := &recordingKicker{}

	s := newReviewFeedbackSweep(cfg, src, nil, store, nil, now, discardLogger(), reviewFeedbackAudit{path: path})
	s.Kicker = kicker
	s.Route = func(owner string) reviewFeedbackRoute { return reviewFeedbackRoute{Agent: owner} }
	s.Limits = wireTestLimits
	s.Cursor = 0

	if res := s.run(context.Background(), parseReviewFeedbackKey); res.Kicked != 1 {
		t.Fatalf("res = %+v, want one kick", res)
	}
	if len(kicker.kicks["scanner"]) != 1 || len(kicker.kicks["sec-check"]) != 0 {
		t.Fatalf("kicks = %v, want the one kick to scanner, the agent the review-thread gate lets reply", kicker.kicks)
	}
}

// A plain-words request for a workflow command is answered once with the
// exact command and never kicked to the drafter; a request the dispatch pass
// runs needs no reply.
func TestReviewFeedbackSweep_CommandRequestAnsweredNotKicked(t *testing.T) {
	fb := github.PRFeedback{State: "open", Draft: true, HeadRef: "quality/x", Source: "graphql", CommandRequests: []github.WorkflowCommandRequest{
		{Item: github.FeedbackItem{ID: "conversation:5", Author: "reader"}, Verdict: github.WorkflowRequestMatch,
			Commands: []github.WorkflowCommand{{Text: "/verify", Kind: github.WorkflowCommandDispatch}}},
		{Item: github.FeedbackItem{ID: "conversation:6", Author: "writer"}, Verdict: github.WorkflowRequestMatch, Dispatched: true,
			Commands: []github.WorkflowCommand{{Text: "/verify", Kind: github.WorkflowCommandDispatch}}},
	}}
	src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{feedbackTestKey: fb}}
	kicker := &recordingKicker{}
	s := feedbackSweepFor(t, src, kicker, routeTo("quality"), time.Now())
	res := s.run(context.Background(), parseReviewFeedbackKey)
	if len(src.comments) != 1 || !strings.Contains(src.comments[0], "`/verify`") || !strings.Contains(src.comments[0], "conversation:5") {
		t.Fatalf("comments = %q; want one reply naming /verify for the reader's request", src.comments)
	}
	if res.Kicked != 0 || len(kicker.kicks) != 0 {
		t.Fatalf("res = %+v kicks = %v; a command request must not reach the drafter", res, kicker.kicks)
	}
}

type busyTestKicker struct {
	attempts map[string]int
	kicks    map[string][]string
	err      map[string]error
}

func (k *busyTestKicker) Kick(agent, message string) error {
	if k.attempts == nil {
		k.attempts = map[string]int{}
	}
	k.attempts[agent]++
	if err := k.err[agent]; err != nil {
		return err
	}
	if k.kicks == nil {
		k.kicks = map[string][]string{}
	}
	k.kicks[agent] = append(k.kicks[agent], message)
	return nil
}

// Active-turn deferrals (crux.ErrAgentBusy) and shared-pool contention must log
// at INFO without feeding slogfeed's agent_pane_timeout self-report, while
// genuine kick failures remain at WARN. Once an agent reports backpressure in a
// pass, other PRs for that same agent in the same pass are deferred without
// hammering SendKick repeatedly (#23575).
func TestReviewFeedbackSweep_BusyKickLogsBelowWarnAndDefersSamePassAgent(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		wantLevel   string
		wantReports int
		wantClass   string
		wantAttempt int
	}{
		{
			name:        "agent turn in progress",
			err:         fmt.Errorf("%w: agent ci-maintainer CLI did not reach input prompt", crux.ErrAgentBusy),
			wantLevel:   "INFO",
			wantReports: 0,
			wantAttempt: 1,
		},
		{
			name:        "shared session pool busy",
			err:         errors.New("auto-start stopped agent for kick: acquire shared CLI session slot: shared session pool is busy: context deadline exceeded"),
			wantLevel:   "INFO",
			wantReports: 0,
			wantAttempt: 1,
		},
		{
			name:        "genuine prompt timeout",
			err:         errors.New("agent ci-maintainer CLI did not reach input prompt"),
			wantLevel:   "WARN",
			wantReports: 2,
			wantClass:   fleetreport.ClassAgentPaneTimeout,
			wantAttempt: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			src := &fakeFeedbackSource{byKey: map[string]github.PRFeedback{
				"marinatedconcrete/config#1435": openDraftFeedback(),
				"marinatedconcrete/config#1436": openDraftFeedback(),
				"marinatedconcrete/config#1437": openDraftFeedback(),
			}}
			kicker := &busyTestKicker{err: map[string]error{"ci-maintainer": tc.err}}
			var logs bytes.Buffer
			var classes []string
			logger := slog.New(slogfeed.NewWithObserver(slog.NewJSONHandler(&logs, nil),
				func(class, _, _, _ string) { classes = append(classes, class) }))
			store, _ := reviewfeedback.Open(t.TempDir())
			s := reviewFeedbackSweep{
				Source: src,
				Store:  store,
				Kicker: kicker,
				Route:  func(owner string) reviewFeedbackRoute { return reviewFeedbackRoute{Agent: owner} },
				Now:    now,
				Logger: logger,
				Limits: wireTestLimits,
				Owners: map[string]string{
					"marinatedconcrete/config#1435": "ci-maintainer",
					"marinatedconcrete/config#1436": "ci-maintainer",
					"marinatedconcrete/config#1437": "scanner",
				},
			}

			res := s.run(context.Background(), parseReviewFeedbackKey)
			if res.Kicked != 1 || len(kicker.kicks["scanner"]) != 1 {
				t.Fatalf("res = %+v kicks = %v, want scanner kicked once", res, kicker.kicks)
			}
			if got := kicker.attempts["ci-maintainer"]; got != tc.wantAttempt {
				t.Fatalf("ci-maintainer attempts = %d, want %d", got, tc.wantAttempt)
			}
			if len(classes) != tc.wantReports {
				t.Fatalf("slogfeed reports = %v, want %d", classes, tc.wantReports)
			}
			if tc.wantClass != "" && classes[0] != tc.wantClass {
				t.Fatalf("slogfeed class = %q, want %q", classes[0], tc.wantClass)
			}
			if !strings.Contains(logs.String(), `"level":"`+tc.wantLevel+`"`) || !strings.Contains(logs.String(), "review feedback: kick undeliverable, retrying next pass") {
				t.Fatalf("missing log at %s: %s", tc.wantLevel, logs.String())
			}

			// Clearing the condition lets both deferred PRs be kicked on the next pass.
			delete(kicker.err, "ci-maintainer")
			s.Now = now.Add(time.Minute)
			res = s.run(context.Background(), parseReviewFeedbackKey)
			if res.Kicked != 2 || len(kicker.kicks["ci-maintainer"]) != 2 {
				t.Fatalf("deferred PRs not retried on next pass: res = %+v kicks = %v", res, kicker.kicks)
			}
		})
	}
}

// A reply the proxy refused because it contained a credential-shaped string
// is handed to the sweep as a placeholder, and a draft refused for another
// reason is scrubbed before it is stored: the on-disk feedback store and the
// needs-human note must never carry a credential the proxy itself blocked
// (GHSA-5jfc-9x64-jv63).
func TestNewReviewThreadGuard_RefusedReplyDraftRedacted(t *testing.T) {
	t.Setenv(reviewfeedback.DirEnvVar, t.TempDir())
	reviewFeedbackStoreMu.Lock()
	prev := reviewFeedbackStore
	reviewFeedbackStore = nil
	reviewFeedbackStoreMu.Unlock()
	t.Cleanup(func() {
		reviewFeedbackStoreMu.Lock()
		reviewFeedbackStore = prev
		reviewFeedbackStoreMu.Unlock()
	})
	// Assembled at runtime so the literal never resembles a real credential
	// to repository scanners.
	token := "token gh" + "p_abcdefghijklmnopqrstuvwxyz"
	g := newReviewThreadGuard(func() string { return "cncf" }, func() string { return "hive-app[bot]" }, discardLogger())
	now := time.Now()
	g.OnRefused(proxy.ReviewWriteRefusal{Agent: "quality", Repo: "cncf/techdocs", Number: 424, InReplyTo: "1",
		Body: "the token is " + token, Reason: "credential shape in write body: github-token", At: now})
	g.OnRefused(proxy.ReviewWriteRefusal{Agent: "quality", Repo: "cncf/techdocs", Number: 424, InReplyTo: "2",
		Body: "use " + token + " to retry", Reason: "review-thread write refused: cncf/techdocs#424 was opened by agent scanner, not by quality", At: now})
	due := openReviewFeedbackStore(discardLogger()).BlockedDraftsDue(feedbackTestKey, now, time.Hour)
	if len(due) != 2 {
		t.Fatalf("refused replies not kept: %+v", due)
	}
	for _, d := range due {
		if strings.Contains(d.Body, "p_abcdefghijklmnopqrstuvwxyz") {
			t.Fatalf("credential-bearing draft stored: %+v", d)
		}
	}
	if due[0].Body != reviewfeedback.WithheldReplyBody {
		t.Fatalf("credential-guard refusal must keep the placeholder, got %q", due[0].Body)
	}
	if !strings.Contains(due[1].Body, "use ") || !strings.Contains(due[1].Body, "retry") {
		t.Fatalf("scrubbed draft lost its text: %q", due[1].Body)
	}
}
