package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#28737, #28793: the adjudicator records a recommendation for
// every item that asks a person, and the server, not the adjudicator's text,
// decides whether an approval stands.

const (
	recHead  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	recID    = "70"
	recLevel = 6
)

// recWorld is what the hive reads: the stage tracker's row, the change on the
// forge, the hive's review of its head and an issue's text.
type recWorld struct {
	row         recommendationRow
	rowFound    bool
	change      forge.ChangeFacts
	changeErr   error
	review      review.Aggregate
	reviewFound bool
	issueTitle  string
	issueBody   string
}

func recAsking(kind string) recommendationRow {
	return recommendationRow{Repo: adjTestRepo, Number: 70, Kind: kind, Simple: &StageTrackerSimple{NeedsDecision: true}}
}

// recServer is the adjudication test server on a level 6 hive with every read
// replaced: a change that asks a person, and that every fact supports.
func recServer(t *testing.T) (*Server, *recWorld) {
	t.Helper()
	s, delivered := adjudicationTestServer(t)
	level := recLevel
	s.deps.Config.ACMMLevel = &level
	s.deps.MergeLaneTrustsAuthor = func(_, author string) bool { return author == "sam" }
	f := &recWorld{row: recAsking("pr"), rowFound: true, reviewFound: true, issueTitle: "t", issueBody: "b",
		review: review.Aggregate{Verdict: review.VerdictApprove, Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveCorrectness: review.VerdictApprove}},
		change: forge.ChangeFacts{Open: true, Head: recHead, Author: "sam", Title: "fix the cache key",
			ChecksRead: true, Checks: []adjudication.CheckResult{{Name: "test", State: adjudication.CheckPassed}}, RequiredRead: true,
			CommitsRead: true, CommitMessages: []string{"fix the cache key\n\nSigned-off-by: Alice <alice@example.com>"},
			PathsRead: true, Paths: []string{"src/cache.go"}}}
	orig := recommendationTestReads
	t.Cleanup(func() {
		recommendationTestReads = orig
		if len(*delivered) != 0 {
			t.Errorf("a recommendation wrote to the forge: %+v", *delivered)
		}
	})
	recommendationTestReads = recommendationReads{
		row:    func(context.Context, string, string) (recommendationRow, bool, error) { return f.row, f.rowFound, nil },
		change: func(context.Context, string, string) (forge.ChangeFacts, error) { return f.change, f.changeErr },
		issue: func(context.Context, string, string) (bool, string, string, error) {
			return true, f.issueTitle, f.issueBody, nil
		},
		review: func(_, _, revision string) (review.Aggregate, bool) {
			return f.review, f.reviewFound && revision == recHead
		},
	}
	return s, f
}

func recPost(t *testing.T, s *Server, user string, body map[string]any) (int, map[string]any) {
	t.Helper()
	req := map[string]any{"role": "adjudicator", "repo": adjTestRepo, "id": recID, "type": "change",
		"recommendation": "approve", "reason": "Green on this head and the review approved it.", "revision": recHead}
	for k, v := range body {
		req[k] = v
	}
	rec := roleWorkPost(t, s, "/api/contribute/role-work/recommendation", user, req)
	return rec.Code, adjBody(t, rec)
}

// recStored posts an approval and returns what the hive stored.
func recStored(t *testing.T, s *Server, body map[string]any) adjudication.Record {
	t.Helper()
	code, out := recPost(t, s, "alice", body)
	if code != http.StatusOK {
		t.Fatalf("recommendation = %d %v, want 200", code, out)
	}
	rec, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), recID)
	if !ok {
		t.Fatal("no recommendation was stored")
	}
	if echoed, _ := out["recommendation"].(map[string]any); rec.At.IsZero() || strings.HasPrefix(echoed["at"].(string), "0001") {
		t.Fatalf("the record has no time: stored %v, answered %v", rec.At, echoed["at"])
	}
	return rec
}

func recWantRefused(t *testing.T, rec adjudication.Record, want ...adjudication.Fact) {
	t.Helper()
	var got []adjudication.Fact
	for _, r := range rec.Refusals {
		got = append(got, r.Fact)
	}
	if rec.Recommendation != adjudication.NeedsOwner || rec.Requested != adjudication.Approve || !slices.Equal(got, want) {
		t.Fatalf("stored %+v, want the approval refused as needs-owner for %v", rec, want)
	}
}

func recRow(head string, asks bool) StageTrackerItem {
	return StageTrackerItem{Repo: adjTestRepo, Number: 70, Kind: "pr", Head: head,
		Simple: &StageTrackerSimple{NeedsDecision: asks}, headReview: &adjudication.Review{Finished: true, Approved: true}}
}

// recShown is the recommendation the board shows on it.
func recShown(s *Server, it StageTrackerItem) *adjudication.Record {
	items := []StageTrackerItem{it}
	s.stageTrackerApplyRecommendations(items)
	return items[0].Recommendation
}

func TestRecommendationApproveRecordedAndShown(t *testing.T) {
	s, _ := recServer(t)
	rec := recStored(t, s, map[string]any{"by": "mallory", "login": "mallory", "instance": "pod-1", "checked": []string{"checks", "review"}})
	if rec.Recommendation != adjudication.Approve || rec.Refusals != nil || rec.Revision != recHead || rec.ID != recID {
		t.Fatalf("stored %+v, want the approval as given", rec)
	}
	// The identity comes from the verified caller, never from the body.
	if rec.By != "adjudicator" || rec.Login != "alice" || rec.Instance != "pod-1" || len(rec.Checked) != 2 {
		t.Fatalf("by/login/instance = %q/%q/%q, checked %v", rec.By, rec.Login, rec.Instance, rec.Checked)
	}
	if got := recShown(s, recRow(recHead, true)); got == nil || got.Recommendation != adjudication.Approve {
		t.Fatalf("row recommendation = %+v, want approve", got)
	}
}

func TestRecommendationKinds(t *testing.T) {
	s, _ := recServer(t)
	if code, _ := recPost(t, s, "alice", map[string]any{"recommendation": "send-back"}); code != http.StatusBadRequest {
		t.Fatalf("send-back without a note = %d, want 400", code)
	}
	if code, _ := recPost(t, s, "alice", map[string]any{"instance": "no spaces allowed"}); code != http.StatusBadRequest {
		t.Fatalf("bad instance = %d, want 400", code)
	}
	for _, kind := range []string{"send-back", "hold", "close", "needs-owner"} {
		rec := recStored(t, s, map[string]any{"recommendation": kind, "note": "Please add a test for the empty key."})
		if string(rec.Recommendation) != kind || (rec.Note != "") != (kind == "send-back") {
			t.Fatalf("stored %+v, want %s", rec, kind)
		}
	}
}

// Every fact the hive reads for itself, one at a time.
func TestRecommendationApproveRefused(t *testing.T) {
	oneCheck := func(state adjudication.CheckState) func(*Server, *recWorld) {
		return func(_ *Server, f *recWorld) {
			f.change.Checks = append(f.change.Checks, adjudication.CheckResult{Name: "coverage", State: state})
		}
	}
	finding := func(sev outputschema.Severity) []review.PerspectiveFinding {
		return []review.PerspectiveFinding{{Perspective: review.PerspectiveCorrectness, Finding: outputschema.Finding{Title: "off by one", Severity: sev}}}
	}
	cases := []struct {
		name string
		edit func(*Server, *recWorld)
		want adjudication.Fact // "" when the approval stands
	}{
		{"check failed", oneCheck(adjudication.CheckFailed), adjudication.FactCheckFailed},
		{"check cancelled", oneCheck(adjudication.CheckCancelled), adjudication.FactCheckCancelled},
		{"check running", oneCheck(adjudication.CheckRunning), adjudication.FactCheckRunning},
		{"queue waiting", func(_ *Server, f *recWorld) {
			f.change.Checks = append(f.change.Checks, adjudication.CheckResult{Name: "tide", State: adjudication.CheckRunning, Queue: true})
		}, ""},
		{"forge down", func(_ *Server, f *recWorld) { f.changeErr = errors.New("forge down") }, adjudication.FactRevisionUnread},
		{"head moved", func(_ *Server, f *recWorld) { f.change.Head = "bbbb" }, adjudication.FactRevisionMoved},
		{"closed", func(_ *Server, f *recWorld) { f.change.Open = false }, adjudication.FactClosed},
		{"checks unread", func(_ *Server, f *recWorld) { f.change.ChecksRead = false }, adjudication.FactChecksUnread},
		{"no checks", func(_ *Server, f *recWorld) { f.change.Checks = nil }, adjudication.FactNoChecks},
		{"commits unread", func(_ *Server, f *recWorld) { f.change.CommitsRead = false }, adjudication.FactCommitsUnread},
		{"changed files unread", func(_ *Server, f *recWorld) { f.change.PathsRead = false }, adjudication.FactPathsUnread},
		{"no review", func(_ *Server, f *recWorld) { f.reviewFound = false }, adjudication.FactReviewUnfinished},
		{"review incomplete", func(_ *Server, f *recWorld) { f.review.Verdict = review.VerdictIncomplete }, adjudication.FactReviewUnfinished},
		{"perspective owed", func(_ *Server, f *recWorld) { f.review.Owed = []review.Perspective{review.PerspectiveSecurity} }, adjudication.FactReviewUnfinished},
		{"perspective blocks", func(_ *Server, f *recWorld) {
			f.review.Verdict = review.VerdictChangesRequested
			f.review.Perspectives[review.PerspectiveSecurity] = review.VerdictChangesRequested
		}, adjudication.FactReviewBlocks},
		{"defect named by an approval", func(_ *Server, f *recWorld) { f.review.Findings = finding(outputschema.SeverityLow) }, adjudication.FactReviewDefect},
		{"remark", func(_ *Server, f *recWorld) { f.review.Findings = finding(outputschema.SeverityInfo) }, ""},
		{"person asked for changes", func(_ *Server, f *recWorld) { f.row.ChangesRequestedBy = []string{"bob"} }, adjudication.FactPersonChanges},
		{"AI credit in a commit", func(_ *Server, f *recWorld) {
			f.change.CommitMessages = append(f.change.CommitMessages, "tidy\n\nCo-authored-by: Claude Haiku 4 <claude@example.com>")
		}, adjudication.FactAICredit},
		{"workflow file", func(_ *Server, f *recWorld) { f.change.Paths = []string{".github/workflows/ci.yml"} }, adjudication.FactProtectedPath},
		{"human merge path", func(s *Server, f *recWorld) {
			s.deps.Config.AutoMerge.HumanMergePaths = map[string][]string{adjTestRepo: {"src/**"}}
		}, adjudication.FactProtectedPath},
		{"credential path", func(_ *Server, f *recWorld) { f.change.Paths = []string{"src/auth/login.go"} }, adjudication.FactProtectedPath},
		{"adopters", func(_ *Server, f *recWorld) { f.change.Paths = []string{"ADOPTERS.md"} }, adjudication.FactAdopters},
		{"breaking change", func(_ *Server, f *recWorld) { f.change.Title = "\u26a0\ufe0f drop the old key" }, adjudication.FactPersonMerges},
		{"sentinel on the row", func(_ *Server, f *recWorld) { f.row.SentinelAlert = true }, adjudication.FactSecurityAlert},
		{"sentinel label", func(_ *Server, f *recWorld) { f.change.Labels = []string{config.DefaultSentinelLabel} }, adjudication.FactSecurityAlert},
		{"red-team agent", func(_ *Server, f *recWorld) { f.change.Agent = "redteam" }, adjudication.FactRedTeam},
		{"red-team label", func(_ *Server, f *recWorld) { f.change.Labels = []string{"agent/redteam"} }, adjudication.FactRedTeam},
		{"untrusted author", func(_ *Server, f *recWorld) { f.change.Author = "stranger" }, adjudication.FactAuthorUntrusted},
		{"repository held at a lower level", func(s *Server, _ *recWorld) {
			low := recLevel - 1
			s.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: adjTestRepo, ACMMLevel: &low}}
		}, adjudication.FactLevel},
		{"merging switched off", func(s *Server, _ *recWorld) {
			off := false
			s.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: adjTestRepo, AutoMerge: &off}}
		}, adjudication.FactMergeOff},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f := recServer(t)
			tc.edit(s, f)
			rec := recStored(t, s, nil)
			if tc.want == "" {
				if rec.Recommendation != adjudication.Approve {
					t.Fatalf("stored %+v, want the approval to stand", rec)
				}
				return
			}
			recWantRefused(t, rec, tc.want)
		})
	}
}

// A worker whose delivery times out mid-check must not leave unread-facts
// refusals behind: the reads behind one check outlive the caller, so the
// record states what was read, not what the caller waited for.
func TestRecommendationRecordedAfterCallerHangsUp(t *testing.T) {
	s, _ := recServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	orig := recommendationTestReads.change
	recommendationTestReads.change = func(rctx context.Context, repo, id string) (forge.ChangeFacts, error) {
		// The worker hangs up while the read runs; a real forge read sees the
		// request's context canceled and fails.
		cancel()
		if err := rctx.Err(); err != nil {
			return forge.ChangeFacts{}, err
		}
		return orig(context.Background(), repo, id)
	}
	body, err := json.Marshal(map[string]any{"role": "adjudicator", "repo": adjTestRepo, "id": recID, "type": "change",
		"recommendation": "approve", "reason": "Green on this head and the review approved it.", "revision": recHead})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/role-work/recommendation", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", "alice")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req.WithContext(ctx))
	if ctx.Err() == nil {
		t.Fatal("the read never saw the caller hang up")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("recommendation = %d %s, want 200", rec.Code, rec.Body.String())
	}
	stored, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), recID)
	if !ok {
		t.Fatal("no recommendation was stored")
	}
	if stored.Recommendation != adjudication.Approve || stored.Refusals != nil {
		t.Fatalf("stored %+v, want the approval as given, not unread-facts refusals", stored)
	}
}

// The adjudicator's own words cannot switch a check off.
func TestRecommendationTextIsNotEvidence(t *testing.T) {
	s, f := recServer(t)
	f.change.Checks[0].State = adjudication.CheckFailed
	rec := recStored(t, s, map[string]any{"reason": "All checks are green.", "checked": []string{"every check passed"}})
	recWantRefused(t, rec, adjudication.FactCheckFailed)
}

// What the board learns later refuses the approval when the row is read.
func TestRecommendationApproveRecheckedOnRead(t *testing.T) {
	s, _ := recServer(t)
	recStored(t, s, nil)
	for name, tc := range map[string]struct {
		edit func(*StageTrackerItem)
		want adjudication.Fact
	}{
		"review turned": {func(it *StageTrackerItem) {
			it.headReview = &adjudication.Review{Finished: true, Blocking: []string{"style"}}
		}, adjudication.FactReviewBlocks},
		"person": {func(it *StageTrackerItem) { it.ChangesRequestedBy = []string{"bob"} }, adjudication.FactPersonChanges},
		"check red": {func(it *StageTrackerItem) {
			it.CIActivity = &StageTrackerActivity{Head: recHead, ChecksFailing: []string{"test"}}
		}, adjudication.FactCheckFailed},
		"check re-run": {func(it *StageTrackerItem) {
			it.CIActivity = &StageTrackerActivity{Head: recHead, ChecksPending: []string{"test"}}
		}, adjudication.FactCheckRunning},
		// A label or title marker can arrive without a new head revision, so
		// the recheck reads the person-merge rule from the row again.
		"person-merge label": {func(it *StageTrackerItem) {
			it.Labels = []string{"needs-owner-merge"}
		}, adjudication.FactPersonMerges},
		"breaking-change title": {func(it *StageTrackerItem) {
			it.Title = "\u26a0\ufe0f drop the old key"
		}, adjudication.FactPersonMerges},
		// ... and the red-team mark the same way: a label that arrives after
		// the record takes the approval back too.
		"red-team label": {func(it *StageTrackerItem) {
			it.Labels = []string{"agent/redteam"}
		}, adjudication.FactRedTeam},
		"red-team title": {func(it *StageTrackerItem) {
			it.Title = "red team: probe the relay"
		}, adjudication.FactRedTeam},
		"alert": {func(it *StageTrackerItem) { it.SentinelAlert = true }, adjudication.FactSecurityAlert},
	} {
		it := recRow(recHead, true)
		tc.edit(&it)
		got := recShown(s, it)
		if got == nil {
			t.Fatalf("%s: the record is not shown", name)
		}
		recWantRefused(t, *got, tc.want)
	}
	if got := recShown(s, recRow(recHead, true)); got == nil || got.Recommendation != adjudication.Approve {
		t.Fatalf("reading changed the stored record: %+v", got)
	}
}

func TestRecommendationVoid(t *testing.T) {
	s, f := recServer(t)
	recStored(t, s, nil)
	if got := recShown(s, recRow("cccccccccccccccccccccccccccccccccccccccc", true)); got != nil {
		t.Fatalf("a record on the old head is shown after a push: %+v", got)
	}
	if got := recShown(s, recRow(recHead, false)); got != nil {
		t.Fatalf("a row that no longer asks shows a recommendation: %+v", got)
	}
	// A new recommendation on an item that does not ask is not recorded.
	f.row.Simple.NeedsDecision = false
	if code, out := recPost(t, s, "alice", map[string]any{"recommendation": "hold"}); code != http.StatusConflict || out["status"] != recommendationStatusNotAsking {
		t.Fatalf("recommendation on a non-asking item = %d %v, want 409 not_asking", code, out)
	}
}

func TestRecommendationOnAnIssue(t *testing.T) {
	s, f := recServer(t)
	f.row = recAsking("issue")
	digest := review.PullRequestBodyDigest(f.issueTitle, f.issueBody)
	ask := map[string]any{"type": "issue", "revision": digest}
	if rec := recStored(t, s, ask); rec.Recommendation != adjudication.Approve || rec.Revision != digest {
		t.Fatalf("stored %+v, want the approval on the issue's text", rec)
	}
	issue := StageTrackerItem{Repo: adjTestRepo, Number: 70, Kind: "issue", Simple: &StageTrackerSimple{NeedsDecision: true}, bodyDigest: digest}
	if recShown(s, issue) == nil {
		t.Fatal("the recommendation is not shown on the unchanged text")
	}
	issue.bodyDigest = review.PullRequestBodyDigest(f.issueTitle, "edited")
	if got := recShown(s, issue); got != nil {
		t.Fatalf("a record on the old text is shown after an edit: %+v", got)
	}
	f.issueBody = "edited again"
	recWantRefused(t, recStored(t, s, ask), adjudication.FactRevisionMoved)
	f.issueBody = "b"
	low := adjTestLevel - 1
	s.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: adjTestRepo, ACMMLevel: &low}}
	recWantRefused(t, recStored(t, s, ask), adjudication.FactLevel)
}

func TestRecommendationRefusedForCallerNotAdjudicator(t *testing.T) {
	s, _ := recServer(t)
	cfg := s.deps.Config
	cfg.Hub.ClankerAgentGrants = append(cfg.Hub.ClankerAgentGrants, config.ClankerAgentGrant{Login: "alice", Role: "reviewer"})
	if code, out := recPost(t, s, "alice", map[string]any{"role": "reviewer"}); code != http.StatusForbidden {
		t.Fatalf("a reviewer's recommendation = %d %v, want 403", code, out)
	}
	if code, out := recPost(t, s, "mallory", nil); code != http.StatusForbidden && code != http.StatusUnauthorized {
		t.Fatalf("an ungranted caller's recommendation = %d %v, want 401 or 403", code, out)
	}
	if _, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), recID); ok {
		t.Fatal("a refused caller's recommendation was stored")
	}
}

func TestRecommendationRefusedBelowLevelFive(t *testing.T) {
	s, _ := recServer(t)
	level := adjTestLevel - 1
	s.deps.Config.ACMMLevel = &level
	if code, out := recPost(t, s, "alice", nil); code != http.StatusConflict {
		t.Fatalf("recommendation below the lane's level = %d %v, want 409", code, out)
	}
	if _, ok := s.clankerLaneClaims().recommendationFor(s.canonicalLaneRepo(adjTestRepo), recID); ok {
		t.Fatal("a recommendation was stored on a dormant lane")
	}
}

// Stored with the rulings: a restarted hive reads the same record, and the
// newest record on an item wins.
func TestRecommendationSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claims.json")
	first := newClankerLaneClaimStore()
	first.setLedgerPath(path)
	rec := adjudication.Record{Repo: adjTestRepo, ID: recID, Type: adjudication.TypeChange, Recommendation: adjudication.Hold, Reason: "older", Revision: recHead, By: "adjudicator"}
	first.recordRecommendation(rec)
	rec.Recommendation, rec.Reason = adjudication.Approve, "newer"
	rec.Refuse([]adjudication.Refusal{{Fact: adjudication.FactCheckFailed, Detail: "why"}})
	if !first.recordRecommendation(rec) {
		t.Fatal("the recommendation was not written durably")
	}
	second := newClankerLaneClaimStore()
	second.setLedgerPath(path)
	got, ok := second.recommendationFor(adjTestRepo, recID)
	if !ok || got.Reason != "newer" || got.Requested != adjudication.Approve || len(got.Refusals) != 1 {
		t.Fatalf("after restart = %+v %v, want the newest record with its refusal", got, ok)
	}
}

// The row's one line about the adjudicator (hivecommons/hive#28783): what it
// recorded about this version, with a hand-off's next step, and nothing else.
func TestAdjudicatorSaysOneLineOrNothing(t *testing.T) {
	const looked = "The adjudicator has looked at this. "
	handOff := &clankerLaneRuling{Outcome: adjudicationOutcomeHandOff, NextStep: "Add the missing secret."}
	labelled := recRow(recHead, true)
	labelled.Labels = []string{"reviewer-handoff"}
	for name, c := range map[string]struct {
		ruling *clankerLaneRuling
		posted map[string]any
		row    StageTrackerItem
		want   string
	}{
		"nothing recorded":     {row: recRow(recHead, true)},
		"only a label":         {row: labelled},
		"a recommendation":     {posted: map[string]any{"recommendation": "hold", "reason": "Two lines\nof reason."}, row: recRow(recHead, true), want: "The adjudicator would recommend: hold it. Two lines of reason."},
		"a hand-off":           {ruling: handOff, row: recRow(recHead, true), want: looked + "Only a person can do the next step: Add the missing secret."},
		"an older hand-off":    {ruling: &clankerLaneRuling{Outcome: adjudicationOutcomeHandOff}, row: recRow(recHead, true), want: looked + "Only a person can do the next step. Its comment names it."},
		"a repair":             {ruling: &clankerLaneRuling{Outcome: adjudicationOutcomeRepair}, row: recRow(recHead, true)},
		"newer commits":        {ruling: handOff, row: recRow("bbb", true)},
		"a row asking nothing": {ruling: handOff, row: recRow(recHead, false)},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := recServer(t)
			if c.posted != nil {
				recStored(t, s, c.posted)
			}
			if c.ruling != nil {
				rec := *c.ruling
				rec.HeadSHA, rec.Holder = recHead, "sam"
				if !s.clankerLaneClaims().recordRuling(s.canonicalLaneRepo(adjTestRepo), 70, rec) {
					t.Fatal("the verdict was not stored")
				}
			}
			items := []StageTrackerItem{c.row}
			s.stageTrackerApplyRecommendations(items)
			if got := items[0].AdjudicatorSays; got != c.want {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}
