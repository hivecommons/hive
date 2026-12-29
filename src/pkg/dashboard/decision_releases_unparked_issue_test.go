package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The unparked-decision suite: hivecommons/forager#137 and
// hivecommons/crux#209 asked "several PRs merged, is it finished?" with no
// parking label on them. Let hive decide posted its comment and released
// neither, and the next click said the decision had not taken effect.

// seedTrackerBuild plants the served body beside the rows the hive's own
// readers act on (stageTrackerCache.items), the way one build leaves them.
// Since the saved board, a seed that sets only the body leaves the acting
// lookups (stageTrackerItemFor and friends) with no rows at all.
func seedTrackerBuild(t *testing.T, srv *Server, body []byte) {
	t.Helper()
	var seeded struct {
		Items []StageTrackerItem `json:"items"`
	}
	if err := json.Unmarshal(body, &seeded); err != nil {
		t.Fatal(err)
	}
	srv.stageTrackerCacheMu.Lock()
	srv.stageTrackerCache.body, srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = body, seeded.Items, time.Now()
	srv.stageTrackerCacheMu.Unlock()
}

// seedIssueDecisionRow serves the tracker row of issue #7.
func seedIssueDecisionRow(t *testing.T, srv *Server, needsDecision bool) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"items": []map[string]any{{
		"repo": "testorg/testrepo", "kind": "issue", "number": 7, "stage": stagelabels.Actionable.Number(),
		"simple": map[string]any{"stage": "Ready", "needs_decision": needsDecision},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	seedTrackerBuild(t, srv, body)
}

func partiallyAddressedMock() *repoItemDecisionMock {
	return &repoItemDecisionMock{issueLabels: []string{"stage/010-actionable", "triage/accepted", github.PartiallyAddressedLabel}}
}

func priorIssueApproval() string {
	prior := delegatedecision.Decision{Verdict: delegatedecision.VerdictApprove, Rule: "default-approve", Text: "approve", Rationale: "default"}
	return delegatedecision.CommentBodyWith(prior, "h1", "writer", delegatedecision.CommentOptions{Kind: delegatedecision.KindIssue})
}

func decideIssue7(t *testing.T, srv *Server) delegatedDecisionJob {
	t.Helper()
	w := postDelegated(t, srv, 7, "writer", `{"type":"issue","reason":"needs-decision"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	job := decodeDelegatedJob(t, w)
	if job.Status != delegatedJobStatusDone || job.Decision == nil || job.Result == nil {
		t.Fatalf("job = %+v", job)
	}
	return job
}

// assertDirectionRecorded requires the decision comment, then the accepted
// reply the enumeration reads back as the issue's standing direction.
func assertDirectionRecorded(t *testing.T, mock *repoItemDecisionMock, job delegatedDecisionJob) {
	t.Helper()
	if job.Decision.Verdict != delegatedecision.VerdictApprove || job.Result.Action != rowActionApproved {
		t.Fatalf("decision=%+v result=%+v", job.Decision, job.Result)
	}
	if len(mock.comments) != 2 || !delegatedecision.IsDelegatedComment(mock.comments[0]) ||
		!strings.Contains(mock.comments[1], "<!-- hive:unpark-accepted -->") || !strings.Contains(mock.comments[1], "Decision: "+job.Decision.Text) {
		t.Fatalf("comments = %q", mock.comments)
	}
	if !strings.Contains(strings.Join(mock.added, ","), github.HumanAckLabel) {
		t.Fatalf("added = %v, want %s", mock.added, github.HumanAckLabel)
	}
}

func TestDelegatedApproveOnUnparkedIssueRecordsDirection(t *testing.T) {
	mock := partiallyAddressedMock()
	assertDirectionRecorded(t, mock, decideIssue7(t, newDelegatedServer(t, mock)))
}

func TestDelegatedRepeatOnUnparkedIssue(t *testing.T) {
	const pastDeadline, insideDeadline = "2026-10-28T14:23:00Z", "2026-10-28T12:10:00Z"

	t.Run("row asks again: decided anew", func(t *testing.T) {
		pinDelegatedClock(t, pastDeadline)
		mock := partiallyAddressedMock()
		mock.priorComments = []string{priorIssueApproval()}
		srv := newDelegatedServer(t, mock)
		seedIssueDecisionRow(t, srv, true)
		assertDirectionRecorded(t, mock, decideIssue7(t, srv))
	})
	t.Run("released: no stalled follow-up", func(t *testing.T) {
		pinDelegatedClock(t, pastDeadline)
		mock := partiallyAddressedMock()
		mock.priorComments = []string{priorIssueApproval()}
		srv := newDelegatedServer(t, mock)
		seedIssueDecisionRow(t, srv, false)
		job := decideIssue7(t, srv)
		if job.Result.Action != rowActionNoop || !strings.Contains(job.Result.Outcome, "no longer waits on a decision") || len(mock.comments) != 0 {
			t.Fatalf("result=%+v comments=%q", job.Result, mock.comments)
		}
	})
	t.Run("still asks because the decision left it to a person: nothing repeated", func(t *testing.T) {
		pinDelegatedClock(t, pastDeadline)
		mock := partiallyAddressedMock()
		mock.issueTitle = "Change hive.yaml defaults"
		srv := newDelegatedServer(t, mock)
		seedIssueDecisionRow(t, srv, true)
		first := decideIssue7(t, srv)
		if !first.Decision.KeepsPark || len(mock.comments) == 0 {
			t.Fatalf("decision = %+v, want one kept for a person", first.Decision)
		}
		mock.priorComments = []string{mock.comments[0]}
		mock.comments = nil
		srv = newDelegatedServer(t, mock)
		seedIssueDecisionRow(t, srv, true)
		decideIssue7(t, srv)
		if slices.ContainsFunc(mock.comments, func(c string) bool { return c == mock.priorComments[0] }) {
			t.Fatalf("posted the same decision again: %q", mock.comments)
		}
	})
	t.Run("inside the deadline: nothing repeated", func(t *testing.T) {
		pinDelegatedClock(t, insideDeadline)
		mock := partiallyAddressedMock()
		mock.priorComments = []string{priorIssueApproval()}
		srv := newDelegatedServer(t, mock)
		seedIssueDecisionRow(t, srv, true)
		if job := decideIssue7(t, srv); job.Result.Action != rowActionNoop || len(mock.comments) != 0 {
			t.Fatalf("result=%+v comments=%q", job.Result, mock.comments)
		}
	})
}

// hivecommons/hive#26271: decided and un-parked, then parked again after
// five worker turns moved nothing. A repeat click answers the new park, even
// when the timeline does not show the label going back on (the mock's is
// empty): needs-human comes off and the decision is recorded again.
func TestDelegatedRepeatOnReparkedIssueActs(t *testing.T) {
	pinDelegatedClock(t, "2026-10-28T14:23:00Z")
	mock := &repoItemDecisionMock{issueLabels: []string{"needs-human", github.HumanAckLabel, stagelabels.Excluded.Label()}}
	mock.priorComments = []string{priorIssueApproval(), "<!-- hive:unpark-reply:9879 id=0 -->\n<!-- hive:unpark-accepted -->\nUn-parked by @writer. Decision: approve"}
	job := decideIssue7(t, newDelegatedServer(t, mock))
	if job.Result.Action != rowActionApproved || len(mock.comments) != 2 || !github.IsAcceptedDecisionReply(mock.comments[1]) {
		t.Fatalf("result=%+v comments=%q, want a fresh decision and its reply", job.Result, mock.comments)
	}
	if !strings.Contains(strings.Join(mock.removed, ","), "needs-human") {
		t.Fatalf("removed = %v, want needs-human lifted", mock.removed)
	}
}

// A pasted marker is not the hive's reply: only its own accounts' count.
func TestDelegatedParkedAgainTrustsOnlyTheHivesReply(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	in := delegatedecision.Input{Kind: delegatedecision.KindIssue, Labels: []string{"needs-human"}}
	comments := func() ([]*gh.IssueComment, error) {
		return []*gh.IssueComment{{User: &gh.User{Login: gh.Ptr("mallory")}, Body: gh.Ptr("<!-- hive:unpark-accepted -->"), CreatedAt: &gh.Timestamp{Time: time.Now()}}}, nil
	}
	for trusted, want := range map[bool]bool{true: true, false: false} {
		accepted := func(c *gh.IssueComment) bool { return trusted && github.IsAcceptedDecisionReply(c.GetBody()) }
		if got := delegatedParkedAgain(in, delegatedPriorState{At: at, Found: true}, comments, accepted); got != want {
			t.Errorf("trusted=%v: parked again = %v", trusted, got)
		}
	}
}

// The dashboard's own Approve on the same row records the same direction.
func TestApproveOnUnparkedIssueThatNeedsDecisionRecordsDirection(t *testing.T) {
	mock := partiallyAddressedMock()
	srv := newRepoItemDecisionServer(t, mock)
	srv.status = &StatusPayload{}
	seedIssueDecisionRow(t, srv, true)
	w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"approve"}`)
	if w.Code != http.StatusOK || len(mock.comments) != 1 || !strings.Contains(mock.comments[0], "Decision: "+unparkedIssueApproval) {
		t.Fatalf("code=%d body=%s comments=%q", w.Code, w.Body.String(), mock.comments)
	}
}

// A standing direction releases an issue withheld for both reasons, for the
// listing and the claim; one a later pull request answered withholds again.
func TestStandingDirectionReleasesChurnedPartiallyAddressedIssue(t *testing.T) {
	row := func(number int) map[string]any {
		r := directedTrackerRow(number, "go with the recommendation")
		r["is_tracker"] = false
		r["labels"] = []any{"stage/010-actionable", "approved-direction", github.PartiallyAddressedLabel}
		return r
	}
	s, store := ownerDirectionLaneServer(t, row(137), row(209), row(300))
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 137), ownerDirectionAt, false)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 209), ownerDirectionAt, true)
	s.deps.IssueChurn = func(repo string, number int) (github.IssueChurn, bool) {
		pr := github.IssuePRRecord{Repo: repo, Issue: number, PRNumber: 701, PRRepo: repo, State: github.PRStateMerged, PROpenedAt: ownerDirectionAt.Add(-time.Hour)}
		return github.IssueChurn{Repo: repo, Issue: number, Merged: []github.IssuePRRecord{pr, pr, pr}}, repo == ownerDirectionRepo
	}

	items, withheld := ownerDirectionLane(t, s)
	if _, ok := items[137]; !ok {
		t.Fatalf("#137 has a standing direction and must be offered; withheld=%+v", withheld[137])
	}
	for _, number := range []int{209, 300} {
		if got := withheld[number].Reason; got != withheldReasonPartiallyAddressed {
			t.Fatalf("#%d reason = %q, want %q without a standing direction", number, got, withheldReasonPartiallyAddressed)
		}
	}
	claim := func(number int) int {
		return roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
			map[string]any{"role": "scanner", "repo": ownerDirectionRepo, "number": number}).Code
	}
	if code := claim(209); code != http.StatusConflict {
		t.Fatalf("claim of the withheld #209 = %d, want 409", code)
	}
	if code := claim(137); code != http.StatusOK {
		t.Fatalf("claim of the released #137 = %d, want 200", code)
	}
}

// A recorded decision outranks the older enumeration the row's labels and
// ownership came from; a newer question does not.
func TestStageTrackerRecordedDecisionStopsTheAsk(t *testing.T) {
	const number = 7
	at := time.Now().Add(-10 * time.Minute)
	cases := []struct {
		name    string
		setup   func(*Server, *stagelabels.Store, string)
		labels  []string
		wantAsk bool
	}{
		{name: "no decision recorded", wantAsk: true, setup: func(_ *Server, st *stagelabels.Store, key string) {
			st.Observe(key, stagelabels.Actionable, "actionable")
		}},
		{name: "decided", setup: func(_ *Server, st *stagelabels.Store, key string) {
			st.Observe(key, stagelabels.Actionable, "actionable")
			st.NoteDirection(key, at, false)
		}},
		{name: "decided, already-done label older than it", labels: []string{ownershipLabelAlreadyDone}, setup: func(_ *Server, st *stagelabels.Store, key string) {
			st.Observe(key, stagelabels.Actionable, "actionable")
			st.NoteDirection(key, at, false)
		}},
		{name: "decision spent by newer work", wantAsk: true, setup: func(_ *Server, st *stagelabels.Store, key string) {
			st.Observe(key, stagelabels.Actionable, "actionable")
			st.NoteDirection(key, at, true)
		}},
		{name: "parked again", wantAsk: true, setup: func(_ *Server, st *stagelabels.Store, key string) {
			st.NoteDirection(key, at, false)
			st.Observe(key, stagelabels.IssueNeedsDecision, "parked on a person: stage/045-needs-decision")
		}},
		{name: "churned again", wantAsk: true, setup: func(s *Server, st *stagelabels.Store, key string) {
			st.Observe(key, stagelabels.Actionable, "actionable")
			st.NoteDirection(key, at, false)
			s.deps.IssueChurn = func(repo string, n int) (github.IssueChurn, bool) {
				pr := github.IssuePRRecord{PRNumber: 9, State: github.PRStateMerged, PROpenedAt: at.Add(time.Minute)}
				return github.IssueChurn{Repo: repo, Issue: n, Merged: []github.IssuePRRecord{pr, pr, pr}}, true
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newFullServer(t)
			upstreamOfTheOneRule(s)
			store := stagelabels.NewStore("", nil)
			s.stageStore = store
			tc.setup(s, store, stagelabels.Key("testorg/testrepo", number))
			status := &StatusPayload{Repos: []FrontendRepo{{
				Name: "testrepo", Full: "testorg/testrepo",
				ActionableIssues: []any{github.Issue{Repo: "testorg/testrepo", Number: number, Title: "work", State: "open",
					Labels: append([]string{stagelabels.Actionable.Label(), "triage/accepted"}, tc.labels...)}},
				Ownership: map[string]Ownership{ownershipKey(ownershipKindIssue, number): parkedOwnership(config.DefaultNeedsDecisionLabel)},
			}}}
			resp := s.buildStageTracker(status, store, time.Now())
			for _, it := range resp.Items {
				if it.Number != number {
					continue
				}
				if it.Simple == nil || it.Simple.NeedsDecision != tc.wantAsk || (it.DecisionNeeded != nil) != tc.wantAsk || it.NeedsHuman != tc.wantAsk {
					t.Fatalf("simple=%+v decision=%+v needs_human=%v, want ask=%v", it.Simple, it.DecisionNeeded, it.NeedsHuman, tc.wantAsk)
				}
				return
			}
			t.Fatalf("no row for #%d: %+v", number, resp.Items)
		})
	}
}

// Let hive decide answers the question the row asks: an issue the hive
// verified as done is closed, whatever options its body offers. Every
// label whose row asks the close question (decisionForVerifyClose) is
// answered the same way, not only the two the first cut listed.
func TestDelegatedDecisionClosesVerifiedDoneIssue(t *testing.T) {
	for _, label := range verifiedDoneLabels {
		t.Run(label, func(t *testing.T) {
			mock := &repoItemDecisionMock{issueLabels: []string{"roadmap", label}}
			srv := newDelegatedServer(t, mock)
			seedVerifiedDoneRow(t, srv, label)
			job := decideIssue7(t, srv)
			if job.Decision.Rule != delegatedecision.RuleVerifiedDone || job.Result.Action != rowActionClosed {
				t.Fatalf("decision=%+v result=%+v", job.Decision, job.Result)
			}
			if len(mock.edits) != 1 || mock.edits[0]["state"] != "closed" || mock.edits[0]["state_reason"] != issueStateReasonCompleted {
				t.Fatalf("edits = %+v, want one close as completed", mock.edits)
			}
		})
	}
}

// seedVerifiedDoneRow serves issue #7's row asking to close a verified-done
// issue that still carries label.
func seedVerifiedDoneRow(t *testing.T, srv *Server, label string) {
	body, err := json.Marshal(map[string]any{"items": []map[string]any{{
		"repo": "testorg/testrepo", "kind": "issue", "number": 7, "labels": []string{label},
		"decision_needed": map[string]any{"question": "Close it?", "blocker_reason": "label:" + label},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	seedTrackerBuild(t, srv, body)
}

func TestApproveClosesVerifiedDoneIssue(t *testing.T) {
	for _, label := range verifiedDoneLabels {
		t.Run(label, func(t *testing.T) {
			mock := &repoItemDecisionMock{issueLabels: []string{label}}
			srv := newRepoItemDecisionServer(t, mock)
			srv.status = &StatusPayload{}
			seedVerifiedDoneRow(t, srv, label)
			w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"approve"}`)
			if w.Code != http.StatusOK || len(mock.edits) != 1 || mock.edits[0]["state"] != "closed" {
				t.Fatalf("code=%d body=%s edits=%+v", w.Code, w.Body.String(), mock.edits)
			}
		})
	}
}

// The same two presses on the row the board really builds: the early-stage rule
// also sees these issues, and must keep the question it finds there.
func TestVerifiedDoneAskSurvivesTheEarlyStageRule(t *testing.T) {
	shapes := map[string]func(*StageTrackerItem){
		"parked at 045": func(it *StageTrackerItem) {
			it.Stage, it.Reason = stagelabels.IssueNeedsDecision.Number(), "parked on a person: stage/045-needs-decision"
		},
		"no stage": func(it *StageTrackerItem) { it.Stage, it.Bucket = 0, "other" },
		"needs a person": func(it *StageTrackerItem) {
			it.NeedsHuman, it.WaitingOnYou, it.WaitKind = true, true, waitKindOther
		},
	}
	for _, label := range verifiedDoneLabels {
		for name, shape := range shapes {
			seed := func(srv *Server) {
				it := nextStepIssue(func(it *StageTrackerItem) { it.Labels = []string{label}; shape(it) })
				it.DecisionNeeded = decisionForVerifyClose(it, false)
				resp := consistencyApply(it)
				row := resp.Items[0]
				if !row.Simple.NeedsDecision || !strings.Contains(row.Simple.wholeWhy(), "Close it, or remove "+label) {
					t.Fatalf("%s, %s: simple = %+v, want the close question", label, name, row.Simple)
				}
				body, err := json.Marshal(resp)
				if err != nil {
					t.Fatal(err)
				}
				srv.stageTrackerCacheMu.Lock()
				srv.stageTrackerCache.body, srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = body, resp.Items, time.Now()
				srv.stageTrackerCacheMu.Unlock()
			}
			t.Run(label+", "+name, func(t *testing.T) {
				mock := &repoItemDecisionMock{issueLabels: []string{label}}
				srv := newRepoItemDecisionServer(t, mock)
				srv.status = &StatusPayload{}
				seed(srv)
				if w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"approve"}`); w.Code != http.StatusOK || len(mock.edits) != 1 || mock.edits[0]["state"] != "closed" {
					t.Fatalf("approve: code=%d body=%s edits=%+v", w.Code, w.Body.String(), mock.edits)
				}
				mock = &repoItemDecisionMock{issueLabels: []string{label}}
				srv = newDelegatedServer(t, mock)
				seed(srv)
				if job := decideIssue7(t, srv); job.Decision.Rule != delegatedecision.RuleVerifiedDone || len(mock.edits) != 1 || mock.edits[0]["state_reason"] != issueStateReasonCompleted {
					t.Fatalf("let hive decide: %+v edits=%+v", job.Decision, mock.edits)
				}
			})
		}
	}
}

// The reroute reads the issue's labels from GitHub: a stale row that still
// shows a verified-done label the issue no longer carries does not turn
// Approve into a close — the issue may no longer be done, so Approve
// records a direction instead.
func TestApproveOnStaleVerifiedDoneRowRecordsDirection(t *testing.T) {
	mock := &repoItemDecisionMock{}
	srv := newRepoItemDecisionServer(t, mock)
	srv.status = &StatusPayload{}
	body, _ := json.Marshal(map[string]any{"items": []map[string]any{{
		"repo": "testorg/testrepo", "kind": "issue", "number": 7, "labels": []string{"roadmap", ownershipLabelAlreadyDone},
		"simple":          map[string]any{"stage": "Ready", "needs_decision": true},
		"decision_needed": map[string]any{"question": "Close it?", "blocker_reason": "label:" + ownershipLabelAlreadyDone},
	}}})
	seedTrackerBuild(t, srv, body)
	w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"approve"}`)
	if w.Code != http.StatusOK || len(mock.edits) != 0 {
		t.Fatalf("code=%d body=%s edits=%+v, want no close", w.Code, w.Body.String(), mock.edits)
	}
	if len(mock.comments) != 1 || !strings.Contains(mock.comments[0], "Decision: "+unparkedIssueApproval) {
		t.Fatalf("comments = %q, want the recorded direction", mock.comments)
	}
}

// What the owner sees: for every way an issue row asks, the row reads
// differently once the click is recorded.
func TestDecidedRowReadsDifferently(t *testing.T) {
	const number = 7
	at := time.Now().Add(-time.Minute)
	delegated := func(outcome string, verdict delegatedecision.Verdict, rule string) OperatorAction {
		return OperatorAction{Action: operatorActionLetHiveDecide, Actor: "writer", At: at, Outcome: outcome, Verdict: string(verdict), Rule: rule}
	}
	parked := parkedOwnership(config.DefaultNeedsDecisionLabel)
	verified := yourTurn(OwnershipReasonVerifiedDone, "Verified done")
	approved := delegated(operatorActionOutcomeApplied, delegatedecision.VerdictApprove, "default-approve")
	cases := []struct {
		name      string
		labels    []string
		ownership Ownership
		churn     bool
		action    OperatorAction
		released  bool
		gone      bool
		wantFact  string
	}{
		{name: "churn", ownership: notYourTurn(), churn: true, action: approved, released: true, wantFact: simpleFactReleased},
		{name: "partially addressed", labels: []string{github.PartiallyAddressedLabel}, ownership: parked, action: approved, released: true, wantFact: simpleFactReleased},
		{name: "direction given", labels: []string{github.HumanAckLabel}, ownership: parked, action: approved, released: true, wantFact: simpleFactReleased},
		{name: "already done", labels: []string{ownershipLabelAlreadyDone}, ownership: verified, gone: true,
			action: delegated(operatorActionOutcomeApplied, delegatedecision.VerdictClose, delegatedecision.RuleVerifiedDone)},
		{name: "options, none recommended", ownership: parked, wantFact: simpleFactOwnerChooses,
			action: delegated(operatorActionOutcomeApplied, delegatedecision.VerdictRefused, delegatedecision.RuleCompetingOptions)},
		{name: "left to the owner", ownership: parked, wantFact: simpleFactOwnerDecides,
			action: delegated(operatorActionOutcomeApplied, delegatedecision.VerdictRecommendOnly, delegatedecision.RuleHumanOnly)},
		{name: "could not apply", ownership: parked, wantFact: simpleFactNotApplied,
			action: delegated(operatorActionOutcomeFailed, "", "")},
		{name: "still deciding", ownership: parked, wantFact: simpleFactDeciding,
			action: delegated(operatorActionOutcomePending, "", "")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newFullServer(t)
			upstreamOfTheOneRule(s)
			s.operatorActionStore = newOperatorActionStore(filepath.Join(t.TempDir(), "actions.json"))
			store := stagelabels.NewStore("", nil)
			s.stageStore = store
			key := stagelabels.Key("testorg/testrepo", number)
			store.Observe(key, stagelabels.Actionable, "actionable")
			if tc.churn {
				s.deps.IssueChurn = func(repo string, n int) (github.IssueChurn, bool) {
					pr := github.IssuePRRecord{PRNumber: 9, State: github.PRStateMerged, PROpenedAt: at.Add(-time.Hour)}
					return github.IssueChurn{Repo: repo, Issue: n, Merged: []github.IssuePRRecord{pr, pr, pr}}, true
				}
				s.storeCardStash(&cardStash{withheld: map[string]AdmissionWithheldItem{
					cardStashKey("testorg/testrepo", number): {Repo: "testorg/testrepo", Number: number, Reason: contributorAdmissionReasonIssueChurn, Detail: "3 merged"},
				}})
			}
			status := &StatusPayload{Repos: []FrontendRepo{{
				Name: "testrepo", Full: "testorg/testrepo",
				ActionableIssues: []any{github.Issue{Repo: "testorg/testrepo", Number: number, Title: "work", State: "open",
					Labels: append([]string{stagelabels.Actionable.Label(), "triage/accepted"}, tc.labels...)}},
				Ownership: map[string]Ownership{ownershipKey(ownershipKindIssue, number): tc.ownership},
			}}}
			read := func() *StageTrackerSimple {
				for _, it := range s.buildStageTracker(status, store, time.Now()).Items {
					if it.Number == number {
						return it.Simple
					}
				}
				return nil
			}

			before := read()
			if before == nil || !before.NeedsDecision || before.Fact != "" {
				t.Fatalf("before = %+v, want a plain Needs decision row", before)
			}
			if tc.released {
				store.NoteDirection(key, at, false)
			}
			if err := s.operatorActions().Record("testorg/testrepo", number, tc.action); err != nil {
				t.Fatal(err)
			}
			after := read()
			if tc.gone {
				if after != nil {
					t.Fatalf("after = %+v, want the closed row gone", after)
				}
				return
			}
			if after == nil || after.Fact != tc.wantFact || after.NeedsDecision == tc.released {
				t.Fatalf("after = %+v, want fact %q and needs_decision %v", after, tc.wantFact, !tc.released)
			}
		})
	}

	// The sixth word: the direction stands, but the ONE admission ladder
	// still withholds the row for a reason it does not answer — here a live
	// contributor claim. On a real board stageTrackerApplyWithheld stamps
	// that refusal on the built row; the table's server wires no ladder
	// refusal, so the stamp is replicated and the row resolved again.
	t.Run("decided, still held", func(t *testing.T) {
		s := newFullServer(t)
		upstreamOfTheOneRule(s)
		s.operatorActionStore = newOperatorActionStore(filepath.Join(t.TempDir(), "actions.json"))
		store := stagelabels.NewStore("", nil)
		s.stageStore = store
		key := stagelabels.Key("testorg/testrepo", number)
		store.Observe(key, stagelabels.Actionable, "actionable")
		store.NoteDirection(key, at, false)
		if err := s.operatorActions().Record("testorg/testrepo", number, approved); err != nil {
			t.Fatal(err)
		}
		status := &StatusPayload{Repos: []FrontendRepo{{
			Name: "testrepo", Full: "testorg/testrepo",
			ActionableIssues: []any{github.Issue{Repo: "testorg/testrepo", Number: number, Title: "work", State: "open",
				Labels: []string{stagelabels.Actionable.Label(), "triage/accepted", github.PartiallyAddressedLabel}}},
			Ownership: map[string]Ownership{ownershipKey(ownershipKindIssue, number): parked},
		}}}
		for _, it := range s.buildStageTracker(status, store, time.Now()).Items {
			if it.Number != number {
				continue
			}
			if it.Simple == nil || it.Simple.NeedsDecision || it.Simple.Fact != simpleFactReleased {
				t.Fatalf("simple = %+v, want the released row first", it.Simple)
			}
			it.Withheld = &StageTrackerWithheld{Reason: contributorAdmissionReasonIssueClaim, Short: "claimed by @bob", Detail: "Claimed by @bob."}
			simple, _ := stageTrackerResolveRow(it)
			want := "decided, still held: claimed by @bob"
			if simple.Fact != want || simple.NeedsDecision {
				t.Fatalf("simple = %+v, want fact %q and no ask", simple, want)
			}
			return
		}
		t.Fatalf("no row for #%d", number)
	})
}

// hivecommons/hive#26608: on 2026-12-23 Let hive decide on forager#137, a
// Needs decision row withheld for issue_churn and partially_addressed with
// no parking label on the issue, posted "Approved to proceed" and nothing
// else: no approved-direction, no recorded direction, and the row kept
// asking. The approval is now recorded as the owner's standing direction.

func TestDelegatedApprovalOnUnparkedIssueRecordsTheDirection(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"bug"}}
	srv := newDelegatedServer(t, mock)

	w := postDelegated(t, srv, 7, "writer", `{"type":"issue","reason":"requires_human"}`, nil)
	if w.Code != 200 {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	job := decodeDelegatedJob(t, w)
	if job.Decision == nil || job.Decision.Verdict != delegatedecision.VerdictApprove {
		t.Fatalf("job = %+v", job)
	}
	mock.mu.Lock()
	added, removed, comments := strings.Join(mock.added, ","), append([]string(nil), mock.removed...), append([]string(nil), mock.comments...)
	mock.mu.Unlock()
	if !strings.Contains(added, github.HumanAckLabel) {
		t.Fatalf("added = %q, want %s so the enumeration reads the direction", added, github.HumanAckLabel)
	}
	if len(removed) != 0 {
		t.Fatalf("nothing may come off an issue that was not parked, removed %v", removed)
	}
	recorded := false
	for _, c := range comments {
		if strings.Contains(c, "Direction recorded from @writer") && strings.Contains(c, "Decision: ") {
			recorded = true
		}
	}
	if !recorded {
		t.Fatalf("want the recorded-direction reply the standing-direction rule reads, got %v", comments)
	}
	if strings.Contains(strings.Join(job.Notes, "\n"), "comment only") {
		t.Fatalf("notes still say comment only: %v", job.Notes)
	}
}

// A partially-addressed issue the owner gave a standing direction on is
// offered on the scanner lane; without a direction, or once a later pull
// request answered it, the label withholds it as before.
func TestScannerLaneDirectionReleasesPartiallyAddressed(t *testing.T) {
	row := func(number int, direction string) map[string]any {
		r := directedTrackerRow(number, direction)
		r["is_tracker"] = false
		labels := r["labels"].([]any)
		r["labels"] = append(labels, github.PartiallyAddressedLabel)
		return r
	}
	s, store := ownerDirectionLaneServer(t, row(137, "finish what is left"), row(138, ""), row(139, "finish what is left"))
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 137), ownerDirectionAt, false)
	store.NoteDirection(stagelabels.Key(ownerDirectionRepo, 139), ownerDirectionAt, true)

	items, withheld := ownerDirectionLane(t, s)
	if _, ok := items[137]; !ok {
		t.Fatalf("#137: a standing direction releases the partially-addressed hold; withheld=%+v", withheld[137])
	}
	for _, n := range []int{138, 139} {
		if _, ok := items[n]; ok || withheld[n].Reason != withheldReasonPartiallyAddressed {
			t.Fatalf("#%d: want withheld %q, got offered=%v reason=%q", n, withheldReasonPartiallyAddressed, ok, withheld[n].Reason)
		}
	}
}
