package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/authorkind"
	itemblocker "github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/sentinel"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestRecordOperatorPullRequestApprovalPostsCommandsOnly(t *testing.T) {
	c, rec := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR()}, map[string]string{"maintainer": "write"})

	event, err := c.RecordOperatorPullRequestApproval(context.Background(), "org/repo", liveDecisionPR, "maintainer")
	if err != nil {
		t.Fatalf("approval: %v", err)
	}
	if event.Actor != "maintainer" || event.Number != liveDecisionPR || event.HeadSHA != liveDecisionHead {
		t.Fatalf("event = %+v", event)
	}
	posted := rec.posted[liveDecisionPR]
	if len(posted) != len(PRApprovalCommands) {
		t.Fatalf("expected %d command comments, got %v", len(PRApprovalCommands), posted)
	}
	for i, command := range PRApprovalCommands {
		if !strings.HasPrefix(posted[i], command+"\n") {
			t.Fatalf("comment %d must open with the %s command on its own line, got %q", i, command, posted[i])
		}
		if !strings.Contains(posted[i], "@maintainer") || !strings.Contains(posted[i], "Hive dashboard") {
			t.Fatalf("comment %d must name the operator, got %q", i, posted[i])
		}
	}
	if len(rec.added[liveDecisionPR])+len(rec.removed[liveDecisionPR]) != 0 {
		t.Fatalf("approval must not touch labels: added=%v removed=%v", rec.added[liveDecisionPR], rec.removed[liveDecisionPR])
	}
}

func TestRecordOperatorPullRequestApprovalRefusesClosedAndMissing(t *testing.T) {
	closed := hiveParkedPR()
	closed.State = "closed"
	c, rec := newUnparkPRClient(t, []unparkWireIssue{closed}, nil)

	if _, err := c.RecordOperatorPullRequestApproval(context.Background(), "org/repo", liveDecisionPR, "maintainer"); !errors.Is(err, ErrPullRequestClosed) {
		t.Fatalf("closed PR: err = %v, want ErrPullRequestClosed", err)
	}
	if _, err := c.RecordOperatorPullRequestApproval(context.Background(), "org/repo", 4040, "maintainer"); !errors.Is(err, ErrPullRequestNotFound) {
		t.Fatalf("missing PR: err = %v, want ErrPullRequestNotFound", err)
	}
	if _, err := c.RecordOperatorPullRequestApproval(context.Background(), "org/repo", liveDecisionPR, ""); err == nil {
		t.Fatal("empty actor must be refused")
	}
	if len(rec.posted[liveDecisionPR]) != 0 {
		t.Fatalf("refusals must post nothing, got %v", rec.posted[liveDecisionPR])
	}
}

func TestRecordOperatorPullRequestDecisionRecordsChangeRequestAndReplies(t *testing.T) {
	c, rec := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR()}, nil)
	store := review.NewHumanChangeRequests("")

	event, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", liveDecisionPR, "maintainer", liveDecisionText, store)
	if err != nil {
		t.Fatalf("decision: %v", err)
	}
	if event.Decision != liveDecisionText || event.HeadSHA != liveDecisionHead || event.Actor != "maintainer" {
		t.Fatalf("event = %+v", event)
	}
	got, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead)
	if !ok || got.Body != liveDecisionText || got.Source != review.HumanChangeRequestSourceDecision || got.Actor != "maintainer" {
		t.Fatalf("stored request = %+v ok=%v", got, ok)
	}
	posted := strings.Join(rec.posted[liveDecisionPR], "\n")
	if !strings.Contains(posted, "Decision recorded by @maintainer") || !strings.Contains(posted, "hive dashboard") {
		t.Fatalf("expected the recorded-decision reply, got %q", posted)
	}
	if !strings.Contains(posted, unparkReplyMarkerPrefix+"0 -->") {
		t.Fatalf("reply must carry the shared unpark marker with a non-command id, got %q", posted)
	}
	if event.Mode != string(prDecisionChangesRequested) || got.IsApproval() {
		t.Fatalf("event mode = %q, kind = %q; want changes_requested", event.Mode, got.Kind)
	}
	if facts := prDecisionFacts(t, c); len(facts) != 1 || !facts[0].Instruction || facts[0].Head != liveDecisionHead {
		t.Fatalf("stage facts = %+v, want one PRDecided with the instruction", facts)
	}

	// A bare "approve" from the dashboard is an approval, not a fix request.
	c2, rec2 := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR()}, nil)
	event2, err := c2.RecordOperatorPullRequestDecision(context.Background(), "org/repo", liveDecisionPR, "maintainer", "approve", store)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if event2.Mode != string(prDecisionApprove) || review.HumanChangeRequestFor(store, "org/repo", liveDecisionPR, liveDecisionHead) != nil || review.HumanApprovalFor(store, "org/repo", liveDecisionPR, liveDecisionHead) == nil {
		t.Fatalf("approve event = %+v, store = %+v", event2, store)
	}
	if posted := strings.Join(rec2.posted[liveDecisionPR], "\n"); !strings.Contains(posted, "Approval recorded by @maintainer") {
		t.Fatalf("expected the approval reply, got %q", posted)
	}
	if facts := prDecisionFacts(t, c2); len(facts) != 1 || facts[0].Instruction {
		t.Fatalf("stage facts = %+v, want one PRDecided without an instruction", facts)
	}
}

// A direction the "Let hive decide" delegate records is marked Delegated, so
// a later approval of the same head can supersede it; a person's own
// direction from the dashboard is not.
func TestRecordOperatorPullRequestDecisionMarksDelegatedDirection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		delegated bool
	}{
		{name: "the person's own direction", delegated: false},
		{name: "the delegate's direction", delegated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR()}, nil)
			store := review.NewHumanChangeRequests("")
			if _, err := c.RecordOperatorPullRequestDecisionWith(context.Background(), "org/repo", liveDecisionPR, "maintainer", liveDecisionText, store, PullRequestDecisionOptions{Delegated: tc.delegated}); err != nil {
				t.Fatalf("decision: %v", err)
			}
			got, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead)
			if !ok || got.Delegated != tc.delegated || got.Actor != "maintainer" || got.Source != review.HumanChangeRequestSourceDecision || got.IsApproval() {
				t.Fatalf("stored request = %+v ok=%v, want delegated=%v", got, ok, tc.delegated)
			}
		})
	}
}

func TestRecordOperatorPullRequestDecisionRefusesBodyOnlyClankerEvidence(t *testing.T) {
	for _, marker := range []struct{ name, body string }{
		{"origin", "<!-- hive:origin hive=contributors-hive -->"},
		{"attribution", "-- hive: backend=codex"},
		{"identity", "🐝 **Hive Agent**"},
	} {
		for _, humanLabel := range []bool{false, true} {
			t.Run(marker.name+"/human-label="+strconv.FormatBool(humanLabel), func(t *testing.T) {
				labels := []string{PRNeedsDecisionStageLabel, issueNeedsHumanLabel}
				if humanLabel {
					labels = append(labels, "author/human")
				}
				pr := parkedPR(77, "someone", labels)
				pr.Body += "\n\n" + marker.body
				c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, nil)
				store := review.NewHumanChangeRequests("")

				if _, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", 77, "maintainer", "drop the workflow change", store); !errors.Is(err, ErrPullRequestNotHiveAuthored) {
					t.Fatalf("body marker alone: err = %v, want ErrPullRequestNotHiveAuthored", err)
				}
				if store.Len() != 0 {
					t.Fatal("refused direction must not be stored")
				}
				if len(rec.posted[77])+len(rec.added[77])+len(rec.removed[77]) != 0 {
					t.Fatalf("refused direction must not write to GitHub: comments=%v added=%v removed=%v", rec.posted[77], rec.added[77], rec.removed[77])
				}
				if facts := prDecisionFacts(t, c); len(facts) != 0 {
					t.Fatalf("refused direction must not submit a stage decision: %+v", facts)
				}
			})
		}
	}
}

func TestRecordOperatorPullRequestDecisionConfiguredAuthorLabels(t *testing.T) {
	custom := authorkind.Names{Human: "author/person", Clanker: "author/relay", Hive: "author/local"}
	for _, tc := range []struct {
		name         string
		names        authorkind.Names
		label        string
		selfAuthored bool
		refused      bool
	}{
		{name: "default clanker", label: "author/clanker"},
		{name: "default hive", label: "author/hive", selfAuthored: true},
		{name: "configured clanker", names: custom, label: custom.Clanker},
		{name: "configured hive", names: custom, label: custom.Hive, selfAuthored: true},
		{name: "partial config defaults clanker", names: authorkind.Names{Hive: custom.Hive}, label: "author/clanker"},
		{name: "partial config defaults hive", names: authorkind.Names{Clanker: custom.Clanker}, label: "author/hive", selfAuthored: true},
		{name: "old clanker name", names: custom, label: "author/clanker", refused: true},
		{name: "old hive name", names: custom, label: "author/hive", refused: true},
		{name: "configured human", names: custom, label: custom.Human, refused: true},
		{name: "unclassified", names: custom, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := parkedPR(78, "contributor", []string{PRNeedsDecisionStageLabel, tc.label})
			pr.Body += "\n\n-- hive: backend=codex"
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, nil)
			// Install before changing names, as a live config reload would.
			names := authorkind.Names{}
			c.SetAuthorKindLabels(func() authorkind.Names { return names })
			names = tc.names
			store := review.NewHumanChangeRequests("")
			event, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", 78, "maintainer", liveDecisionText, store)
			if tc.refused {
				if !errors.Is(err, ErrPullRequestNotHiveAuthored) {
					t.Fatalf("direction: err = %v, want ErrPullRequestNotHiveAuthored", err)
				}
				if store.Len() != 0 || len(rec.posted[78])+len(rec.added[78])+len(rec.removed[78]) != 0 || len(prDecisionFacts(t, c)) != 0 {
					t.Fatal("refused direction must not write a decision, comment, label or stage fact")
				}
				return
			}
			if err != nil {
				t.Fatalf("direction: %v", err)
			}
			wantContributor := "contributor"
			if tc.selfAuthored {
				wantContributor = ""
			}
			if event.ToContributor != wantContributor || event.HeadSHA != liveDecisionHead {
				t.Fatalf("event = %+v, want ToContributor %q", event, wantContributor)
			}
			if got, ok := store.For("org/repo", 78, liveDecisionHead); !ok || got.Body != liveDecisionText {
				t.Fatalf("stored request = %+v, ok=%v", got, ok)
			}
			if facts := prDecisionFacts(t, c); len(facts) != 1 || facts[0].SelfAuthored != tc.selfAuthored || !facts[0].Instruction {
				t.Fatalf("stage facts = %+v, want SelfAuthored=%v instruction", facts, tc.selfAuthored)
			}
			if len(rec.posted[78]) != 1 {
				t.Fatalf("expected one decision reply, got %v", rec.posted[78])
			}
		})
	}
}

func TestRecordOperatorPullRequestDecisionRefusesForeignEmptyAndUnstored(t *testing.T) {
	foreign := parkedPR(77, "someone", []string{PRNeedsDecisionStageLabel})
	c, rec := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR(), foreign}, nil)
	store := review.NewHumanChangeRequests("")

	if _, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", 77, "maintainer", "do it", store); !errors.Is(err, ErrPullRequestNotHiveAuthored) {
		t.Fatalf("foreign PR: err = %v, want ErrPullRequestNotHiveAuthored", err)
	}
	if _, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", liveDecisionPR, "maintainer", "  ", store); err == nil {
		t.Fatal("empty direction must be refused")
	}
	if _, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", liveDecisionPR, "maintainer", "do it", nil); err == nil {
		t.Fatal("nil store must be refused")
	}
	if _, ok := store.For("org/repo", 77, liveDecisionHead); ok {
		t.Fatal("a refused decision must not be stored")
	}
	if len(rec.posted[77])+len(rec.posted[liveDecisionPR]) != 0 {
		t.Fatalf("refusals must post nothing, got %v / %v", rec.posted[77], rec.posted[liveDecisionPR])
	}
}

// TestRecordOperatorPullRequestApprovalWithReleasesThePark: a person's
// Approve from the dashboard is the human review the row was parked for
// (hivecommons/hive#14821, #14822, crux#30 stayed at stage/085 after the
// owner approved because only the two command comments were written). With
// options it records the head-scoped approval the lanes and the stage engine
// honour, lifts `needs-human`, clears the sentinel label, acknowledges the
// bundle's sentinel findings and submits the approve decision to the stage
// engine — while the bare call stays comments-only for the delegated path.
func TestRecordOperatorPullRequestApprovalWithReleasesThePark(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 50, 0, 0, time.UTC)
	flagged := parkedPR(liveDecisionPR, "thatguywob", []string{PRNeedsDecisionStageLabel, issueNeedsHumanLabel, "sentinel-alert", "role/trusted"})
	c, rec := newUnparkPRClient(t, []unparkWireIssue{flagged}, map[string]string{"clubanderson": "admin"})
	root := withEvidenceRoot(t)
	c.SetReviewEvidence(func(string) ReviewEvidenceSettings { return ReviewEvidenceSettings{Enabled: true} })
	pr := &gh.PullRequest{Number: gh.Ptr(liveDecisionPR), User: &gh.User{Login: gh.Ptr("thatguywob"), Type: gh.Ptr("User")},
		Base: &gh.PullRequestBranch{SHA: gh.Ptr("base000")}, Head: &gh.PullRequestBranch{SHA: gh.Ptr(liveDecisionHead)}}
	c.recordReviewEvidenceSentinel("org/repo", pr, []sentinel.Finding{{Rule: sentinel.RuleSensitivePath, Summary: "workflow timeout 10→45", Paths: []string{".github/workflows/v2-ci.yml"}}}, false, now.Add(-time.Hour))
	store := review.NewHumanChangeRequests("")

	event, err := c.RecordOperatorPullRequestApprovalWith(context.Background(), "org/repo", liveDecisionPR, "clubanderson", PullRequestApprovalOptions{
		HumanChangeRequests: store, LiftNeedsHuman: true, SentinelLabel: "sentinel-alert", Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("approval: %v", err)
	}
	if !event.Recorded || !event.NeedsHumanLifted || !event.SentinelLabelCleared || !event.SentinelAcknowledged || event.HeadSHA != liveDecisionHead {
		t.Fatalf("event = %+v", event)
	}
	if event.SentinelLabelOpen || event.ProwManaged {
		t.Fatalf("a cleared alert on a non-Prow repo: event = %+v", event)
	}
	if posted := rec.posted[liveDecisionPR]; len(posted) != len(PRApprovalCommands) {
		t.Fatalf("the command comments are still posted, got %v", posted)
	}
	req, ok := review.DecisionAnswerFor(store, "org/repo", liveDecisionPR, liveDecisionHead)
	if !ok || !req.IsApproval() || req.Actor != "clubanderson" || req.Directive() != review.DecisionDirectiveApprove || req.SourceID != operatorDecisionMarkerID {
		t.Fatalf("recorded approval = %+v, ok=%v", req, ok)
	}
	if got := review.HumanApprovalFor(store, "org/repo", liveDecisionPR, liveDecisionHead); got == nil {
		t.Fatal("a bare approval must stand against the head for the lanes")
	}
	removed := strings.Join(rec.removed[liveDecisionPR], ",")
	if !strings.Contains(removed, issueNeedsHumanLabel) || !strings.Contains(removed, "sentinel-alert") {
		t.Fatalf("needs-human and the sentinel label must be lifted, removed=%v", rec.removed[liveDecisionPR])
	}
	if len(rec.added[liveDecisionPR]) != 0 {
		t.Fatalf("approval adds no labels, added=%v", rec.added[liveDecisionPR])
	}
	b, err := LoadReviewEvidence(ReviewEvidencePath(root, "org/repo", liveDecisionPR, liveDecisionHead))
	if err != nil {
		t.Fatalf("bundle: %v", err)
	}
	if b.SentinelAcknowledgedBy() != "clubanderson" || len(b.Sentinel) != 1 {
		t.Fatalf("bundle must carry the acknowledgment and keep the finding: actions=%+v sentinel=%+v", b.HumanActions, b.Sentinel)
	}
	facts := prDecisionFacts(t, c)
	if len(facts) != 1 || facts[0].Head != liveDecisionHead || facts[0].Instruction || facts[0].By != "clubanderson" || facts[0].SelfAuthored {
		t.Fatalf("stage engine must see one approve decision on the head, got %+v", facts)
	}

	// The same approval twice is idempotent: the record is replaced, no
	// label is removed twice, the acknowledgment is not duplicated.
	again, err := c.RecordOperatorPullRequestApprovalWith(context.Background(), "org/repo", liveDecisionPR, "clubanderson", PullRequestApprovalOptions{
		HumanChangeRequests: store, LiftNeedsHuman: true, SentinelLabel: "sentinel-alert", Now: func() time.Time { return now.Add(time.Minute) },
	})
	if err != nil {
		t.Fatalf("second approval: %v", err)
	}
	if !again.Recorded || !again.SentinelAcknowledged || again.NeedsHumanLifted || again.SentinelLabelCleared {
		t.Fatalf("second event = %+v", again)
	}
	if b, _ = LoadReviewEvidence(ReviewEvidencePath(root, "org/repo", liveDecisionPR, liveDecisionHead)); len(b.HumanActions) != 1 {
		t.Fatalf("acknowledgment duplicated: %+v", b.HumanActions)
	}
}

// TestProwManagedLabels pins the Prow markers an approval reports so the
// dashboard does not claim the relayed `/approve` counted for Prow.
func TestProwManagedLabels(t *testing.T) {
	for _, tc := range []struct {
		labels []string
		want   bool
	}{
		{[]string{"size/M", "role/trusted"}, true},
		{[]string{"approved", "lgtm"}, true},
		{[]string{"do-not-merge/hold"}, true},
		{[]string{"needs-ok-to-test"}, true},
		{[]string{"lgtm", "role/trusted", PRNeedsDecisionStageLabel}, false},
		{nil, false},
	} {
		if got := ProwManagedLabels(tc.labels); got != tc.want {
			t.Errorf("ProwManagedLabels(%v) = %v, want %v", tc.labels, got, tc.want)
		}
	}
}

// TestRecordOperatorPullRequestApprovalWithoutOptionsStaysCommentsOnly pins
// the delegated "Let hive decide" path: it recommends, it does not clear a
// sentinel alert or record a human decision.
func TestRecordOperatorPullRequestApprovalWithoutOptionsStaysCommentsOnly(t *testing.T) {
	flagged := parkedPR(liveDecisionPR, "thatguywob", []string{PRNeedsDecisionStageLabel, issueNeedsHumanLabel, "sentinel-alert"})
	c, rec := newUnparkPRClient(t, []unparkWireIssue{flagged}, nil)

	event, err := c.RecordOperatorPullRequestApproval(context.Background(), "org/repo", liveDecisionPR, "maintainer")
	if err != nil {
		t.Fatalf("approval: %v", err)
	}
	if event.Recorded || event.NeedsHumanLifted || event.SentinelLabelCleared || event.SentinelAcknowledged || event.Stage != "" {
		t.Fatalf("bare approval must release nothing: %+v", event)
	}
	if len(rec.removed[liveDecisionPR]) != 0 || len(prDecisionFacts(t, c)) != 0 {
		t.Fatalf("bare approval touched labels or the stage engine: removed=%v", rec.removed[liveDecisionPR])
	}
}

// On a Prow repo where the hive bot is not an approver, the relayed
// commands only draw "changing LGTM is restricted to collaborators" and
// "[APPROVALNOTIFIER] This PR is NOT APPROVED" (dibs#510). Once Prow has
// answered the hive's own commands that way, a later Approve records the
// decision without posting them again and says so on the event; a Prow
// reply to someone else's comment, the same reply from a bot that is not
// Prow, or no reply at all, changes nothing.
func TestRecordOperatorPullRequestApprovalSkipsCommandsProwRejected(t *testing.T) {
	at := time.Date(2026, 10, 29, 0, 32, 0, 0, time.UTC).Format(time.RFC3339)
	ownLGTM := unparkWireComment{ID: 501, Body: renderPRApprovalCommandComment("/lgtm", "clubanderson", liveDecisionHead), User: wireUser{Login: "hive[bot]"}, CreatedAt: at, UpdatedAt: at}
	ownApprove := unparkWireComment{ID: 502, Body: renderPRApprovalCommandComment("/approve", "clubanderson", liveDecisionHead), User: wireUser{Login: "hive[bot]"}, CreatedAt: at, UpdatedAt: at}
	prowReply := func(id int64, text string) unparkWireComment {
		return unparkWireComment{ID: 600 + id, Body: text + "\n\n<details>\n\nIn response to [this](https://github.com/org/repo/pull/1#issuecomment-" + strconv.FormatInt(id, 10) + "):\n\n>/lgtm\n</details>", User: wireUser{Login: "kubestellar-prow[bot]"}, CreatedAt: at, UpdatedAt: at}
	}
	for _, tc := range []struct {
		name     string
		comments []unparkWireComment
		skipped  string
	}{
		{"lgtm restricted", []unparkWireComment{ownLGTM, prowReply(501, "@hive[bot]: changing LGTM is restricted to collaborators")}, PRApprovalCommandsSkippedProw},
		{"approve not approved", []unparkWireComment{ownApprove, prowReply(502, "[APPROVALNOTIFIER] This PR is **NOT APPROVED**")}, PRApprovalCommandsSkippedProw},
		{"prow answered someone else", []unparkWireComment{ownLGTM, prowReply(77, "@eve: changing LGTM is restricted to collaborators")}, ""},
		{"human quoting the phrase", []unparkWireComment{ownLGTM, {ID: 700, Body: "NOT APPROVED, see #issuecomment-501)", User: wireUser{Login: "eve"}, CreatedAt: at, UpdatedAt: at}}, ""},
		{"third-party bot quoting the phrase", []unparkWireComment{ownLGTM, {ID: 701, Body: "@hive[bot]: changing LGTM is restricted to collaborators\n\nIn response to [this](https://github.com/org/repo/pull/1#issuecomment-501):", User: wireUser{Login: "other-app[bot]"}, CreatedAt: at, UpdatedAt: at}}, ""},
		{"no prior commands", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR(tc.comments...)}, map[string]string{"clubanderson": "admin"})
			store := review.NewHumanChangeRequests("")
			event, err := c.RecordOperatorPullRequestApprovalWith(context.Background(), "org/repo", liveDecisionPR, "clubanderson", PullRequestApprovalOptions{HumanChangeRequests: store})
			if err != nil {
				t.Fatalf("approval: %v", err)
			}
			if event.CommandsSkipped != tc.skipped || !event.Recorded {
				t.Fatalf("event = %+v, want CommandsSkipped %q and the approval recorded", event, tc.skipped)
			}
			wantPosted := len(PRApprovalCommands)
			if tc.skipped != "" {
				wantPosted = 0
			}
			if got := rec.posted[liveDecisionPR]; len(got) != wantPosted {
				t.Fatalf("posted %d command comments, want %d: %v", len(got), wantPosted, got)
			}
			if review.HumanApprovalFor(store, "org/repo", liveDecisionPR, liveDecisionHead) == nil {
				t.Fatal("the approval must be recorded against the head whether or not the commands were posted")
			}
		})
	}
}

// On a Prow-managed PR the hive account opened, a `/lgtm` from that account
// is a self-LGTM Prow always rebukes; only `/approve` is relayed
// (hivecommons/hive#17863). A person's PR and a non-Prow repo keep both.
func TestRecordOperatorPullRequestApprovalSkipsSelfLGTMOnProwPR(t *testing.T) {
	for _, tc := range []struct {
		name        string
		pr          unparkWireIssue
		wantLGTM    bool
		wantSkipped bool
	}{
		{"hive-authored prow-managed", parkedPR(liveDecisionPR, "hive[bot]", []string{PRNeedsDecisionStageLabel, "author/hive", "size/M"}), false, true},
		{"hive-authored not prow-managed", hiveParkedPR(), true, false},
		{"person-authored prow-managed", parkedPR(liveDecisionPR, "contributor", []string{PRNeedsDecisionStageLabel, "author/human", "size/M"}), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newUnparkPRClient(t, []unparkWireIssue{tc.pr}, map[string]string{"maintainer": "write"})
			event, err := c.RecordOperatorPullRequestApproval(context.Background(), "org/repo", liveDecisionPR, "maintainer")
			if err != nil {
				t.Fatalf("approval: %v", err)
			}
			if event.LGTMSkipped != tc.wantSkipped {
				t.Fatalf("event = %+v, want LGTMSkipped=%v", event, tc.wantSkipped)
			}
			posted := rec.posted[liveDecisionPR]
			var gotLGTM, gotApprove bool
			for _, body := range posted {
				gotLGTM = gotLGTM || strings.HasPrefix(body, "/lgtm\n")
				gotApprove = gotApprove || strings.HasPrefix(body, "/approve\n")
			}
			if gotLGTM != tc.wantLGTM || !gotApprove {
				t.Fatalf("posted %v, want lgtm=%v and /approve", posted, tc.wantLGTM)
			}
		})
	}
}

// On a Prow repo where rejection has not been observed yet, Prow answers the
// relayed commands after they are posted. The approval event reports that
// reply instead of leaving the board at "approved" (hivecommons/hive#17475).
func TestRecordOperatorPullRequestApprovalReportsProwRejectionAfterPost(t *testing.T) {
	oldWindow, oldInterval := prowReplyWindow, prowReplyInterval
	prowReplyWindow, prowReplyInterval = time.Second, 10*time.Millisecond
	t.Cleanup(func() { prowReplyWindow, prowReplyInterval = oldWindow, oldInterval })
	at := time.Date(2026, 10, 29, 0, 32, 0, 0, time.UTC).Format(time.RFC3339)
	own := unparkWireComment{ID: 9001, Body: renderPRApprovalCommandComment("/lgtm", "clubanderson", liveDecisionHead), User: wireUser{Login: "hive[bot]"}, CreatedAt: at, UpdatedAt: at}
	reply := unparkWireComment{ID: 9100, Body: "@hive[bot]: changing LGTM is restricted to collaborators\n\nIn response to [this](https://github.com/org/repo/pull/1#issuecomment-9001):", User: wireUser{Login: "kubestellar-prow[bot]"}, CreatedAt: at, UpdatedAt: at}
	for _, tc := range []struct {
		name   string
		labels []string
		after  []unparkWireComment
		want   bool
	}{
		{"prow rejects", []string{"size/XS"}, []unparkWireComment{own, reply}, true},
		{"prow silent", []string{"size/XS"}, []unparkWireComment{own}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := hiveParkedPR()
			pr.Labels = append(pr.Labels, wireLabel{Name: tc.labels[0]})
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"clubanderson": "admin"})
			rec.replyAfterPost = map[int][]unparkWireComment{liveDecisionPR: tc.after}
			event, err := c.RecordOperatorPullRequestApprovalWith(context.Background(), "org/repo", liveDecisionPR, "clubanderson", PullRequestApprovalOptions{HumanChangeRequests: review.NewHumanChangeRequests("")})
			if err != nil {
				t.Fatalf("approval: %v", err)
			}
			// Hive-authored and Prow-managed: only `/approve` is relayed (#17863).
			if event.ProwRejected != tc.want || event.CommandsSkipped != "" || !event.LGTMSkipped || len(rec.posted[liveDecisionPR]) != len(PRApprovalCommands)-1 {
				t.Fatalf("event = %+v, want ProwRejected %v with /approve posted", event, tc.want)
			}
		})
	}
}

// TestRecordOperatorPullRequestDecisionCarriesDirectionToContributorHive:
// a direction on a contributor's clanker PR (author/clanker) is accepted
// and carried to that contributor's hive — recorded against the head as a
// change request, the stage fact says the PR is not the hive's own, and the
// reply addresses the contributor's hive, not "the author agent"
// (hivecommons/hive#15159 answered 409 and left the row at 085). A bare
// "approve" is still not a direction a foreign hive can act on.
func TestRecordOperatorPullRequestDecisionCarriesDirectionToContributorHive(t *testing.T) {
	clanker := parkedPR(78, "thatguywob", []string{PRNeedsDecisionStageLabel, "author/clanker", "role/trusted", "sentinel-alert"})
	c, rec := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR(), clanker}, nil)
	store := review.NewHumanChangeRequests("")

	event, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", 78, "clubanderson", "drop the workflow change", store)
	if err != nil {
		t.Fatalf("direction on a clanker PR: %v", err)
	}
	if event.ToContributor != "thatguywob" || event.Mode != string(prDecisionChangesRequested) || event.HeadSHA != liveDecisionHead {
		t.Fatalf("event = %+v, want the contributor named", event)
	}
	got, ok := store.For("org/repo", 78, liveDecisionHead)
	if !ok || got.Actor != "clubanderson" || got.Body != "drop the workflow change" || got.IsApproval() {
		t.Fatalf("stored request = %+v ok=%v", got, ok)
	}
	facts := prDecisionFacts(t, c)
	if len(facts) != 1 || !facts[0].Instruction || facts[0].SelfAuthored || facts[0].Head != liveDecisionHead || facts[0].By != "clubanderson" {
		t.Fatalf("stage facts = %+v, want one non-self PRDecided with the instruction", facts)
	}
	posted := strings.Join(rec.posted[78], "\n")
	if !strings.Contains(posted, "Direction recorded by @clubanderson") || !strings.Contains(posted, "@thatguywob's hive") || !strings.Contains(posted, "> drop the workflow change") {
		t.Fatalf("reply must address the contributor's hive with the direction, got %q", posted)
	}
	if strings.Contains(posted, "author agent") || strings.Contains(posted, "did not open this PR") {
		t.Fatalf("reply must not speak of the hive's own fixer or refuse, got %q", posted)
	}

	if _, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", 78, "clubanderson", "approve", store); !errors.Is(err, ErrPullRequestNotHiveAuthored) {
		t.Fatalf("bare approve on a clanker PR: err = %v, want ErrPullRequestNotHiveAuthored", err)
	}
	// The hive's own PR keeps the hive-fixer reply.
	if _, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", liveDecisionPR, "clubanderson", "do it", store); err != nil {
		t.Fatalf("own PR: %v", err)
	}
	if own := strings.Join(rec.posted[liveDecisionPR], "\n"); !strings.Contains(own, "Decision recorded by @clubanderson") || strings.Contains(own, "'s hive") {
		t.Fatalf("own-PR reply = %q", own)
	}
}

// adoptedClankerPR is projectbluefin/utah-packages#1309's shape: a
// contributor clanker's PR from a fork that allows maintainer edits, parked
// at 085 after the hive adopted it in place. It carries merge-method/merge,
// without which the person's-PR push guard refuses the hive's fixer.
func adoptedClankerPR(number int, comments ...unparkWireComment) unparkWireIssue {
	pr := parkedPR(number, "clankerdev", []string{PRNeedsDecisionStageLabel, "author/clanker", "contributor-lane:adopted-by-hive", stagelabels.MergeCommitLabel}, comments...)
	pr.HeadRepo, pr.MaintainerCanModify = "clankerdev/repo", true
	return pr
}

// adoptInPlace records a live in-place adoption of org/repo#number at head
// in the shared stage store, forgotten when the test ends.
func adoptInPlace(t *testing.T, number int, head string) (*stagelabels.Store, string) {
	t.Helper()
	store := stagelabels.Shared()
	key := stagelabels.Key("org/repo", number)
	store.Forget(key)
	t.Cleanup(func() { store.Forget(key) })
	store.Observe(key, stagelabels.NeedsDecision, "reviewer-verdict:requires_human")
	store.MarkAdoptedInPlace(key, head, "contributor-offline", time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC))
	return store, key
}

// TestRecordOperatorPullRequestDecisionAdoptedInPlaceStaysWithHiveFixer:
// projectbluefin/utah-packages#1309. The delegate decided "hive's fixer:
// make CI green" on a clanker's PR the hive had adopted in place, and the
// relay then told the contributor their hive was nudged and wrote 072
// returned-to-contributor. While the hive owns and can push the branch, the
// direction is its own fixer's: no contributor named, the stage fact keeps
// the adoption (074), and the reply says the hive's fixer pushes. A fork
// the hive declined to re-home, one that no longer allows maintainer edits,
// a head the contributor pushed since, a supersession and an un-adopted
// clanker PR all keep the contributor's routing; the hive's own PR is
// unchanged.
func TestRecordOperatorPullRequestDecisionAdoptedInPlaceStaysWithHiveFixer(t *testing.T) {
	const number = 1309
	direct := func(t *testing.T, pr unparkWireIssue) (PullRequestDecisionEvent, string, *review.HumanChangeRequests, *Client) {
		t.Helper()
		c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, nil)
		store := review.NewHumanChangeRequests("")
		event, err := c.RecordOperatorPullRequestDecision(context.Background(), "org/repo", pr.Number, "maintainer", "make CI green", store)
		if err != nil {
			t.Fatalf("direction: %v", err)
		}
		return event, strings.Join(rec.posted[pr.Number], "\n"), store, c
	}

	t.Run("adopted in place", func(t *testing.T) {
		adoptInPlace(t, number, liveDecisionHead)
		event, posted, store, c := direct(t, adoptedClankerPR(number))
		if event.ToContributor != "" || !event.AdoptedInPlace || event.Mode != string(prDecisionChangesRequested) {
			t.Fatalf("event = %+v, want no contributor and the adoption flagged", event)
		}
		if got, ok := store.For("org/repo", number, liveDecisionHead); !ok || got.Body != "make CI green" || got.Source != review.HumanChangeRequestSourceDecision {
			t.Fatalf("stored request = %+v ok=%v", got, ok)
		}
		facts := prDecisionFacts(t, c)
		if len(facts) != 1 || !facts[0].Instruction || !facts[0].AdoptedInPlace || facts[0].SelfAuthored {
			t.Fatalf("stage facts = %+v, want one in-place-adopted PRDecided", facts)
		}
		for _, want := range []string{"Direction recorded by @maintainer", "hive's own fixer", "adopted this PR in place", "> make CI green", prDecisionHeadMarker + liveDecisionHead} {
			if !strings.Contains(posted, want) {
				t.Fatalf("reply missing %q:\n%s", want, posted)
			}
		}
		for _, bad := range []string{"@clankerdev", "nudged", "returned to the contributor", "—", "–"} {
			if strings.Contains(posted, bad) {
				t.Fatalf("reply carries %q:\n%s", bad, posted)
			}
		}
	})

	t.Run("hive pushed a later head", func(t *testing.T) {
		store, key := adoptInPlace(t, number, "0ld0ld0ffee0ffee0ffee0ffee0ffee0ffee0ff")
		store.MarkHivePushedHead(key, liveDecisionHead)
		event, _, _, c := direct(t, adoptedClankerPR(number))
		if facts := prDecisionFacts(t, c); event.ToContributor != "" || len(facts) != 1 || !facts[0].AdoptedInPlace {
			t.Fatalf("a head the hive pushed is still its own: event = %+v facts = %+v", event, facts)
		}
	})

	contributorRouted := func(t *testing.T, pr unparkWireIssue) {
		t.Helper()
		event, posted, _, c := direct(t, pr)
		if event.ToContributor != "clankerdev" || event.AdoptedInPlace {
			t.Fatalf("event = %+v, want the contributor named", event)
		}
		if facts := prDecisionFacts(t, c); len(facts) != 1 || facts[0].AdoptedInPlace || facts[0].SelfAuthored || !facts[0].Instruction {
			t.Fatalf("stage facts = %+v, want the contributor's hand-off", facts)
		}
		if !strings.Contains(posted, "@clankerdev's hive") || strings.Contains(posted, "hive's own fixer") {
			t.Fatalf("reply must address the contributor's hive, got %q", posted)
		}
	}
	t.Run("fork rehome refused", func(t *testing.T) {
		store, key := adoptInPlace(t, number, liveDecisionHead)
		store.MarkForkRehomeRefused(key, liveDecisionHead)
		contributorRouted(t, adoptedClankerPR(number))
	})
	t.Run("fork without maintainer edits", func(t *testing.T) {
		adoptInPlace(t, number, liveDecisionHead)
		pr := adoptedClankerPR(number)
		pr.MaintainerCanModify = false
		contributorRouted(t, pr)
	})
	t.Run("fork whose diff changes a workflow, nothing recorded yet", func(t *testing.T) {
		// projectbluefin/testsuite#1037's shape: maintainer edits allowed,
		// but the App cannot push a fork that changes .github/workflows/.
		adoptInPlace(t, number, liveDecisionHead)
		pr := adoptedClankerPR(number)
		pr.Files = []string{"src/main.go", ".github/workflows/e2e.yml"}
		contributorRouted(t, pr)
	})
	t.Run("fork whose diff changes no workflow", func(t *testing.T) {
		adoptInPlace(t, number, liveDecisionHead)
		pr := adoptedClankerPR(number)
		pr.Files = []string{"src/main.go", "docs/readme.md"}
		event, _, _, _ := direct(t, pr)
		if !event.AdoptedInPlace {
			t.Fatalf("event = %+v, want the hive's fixer for a fork that changes no workflow", event)
		}
	})
	t.Run("contributor pushed since", func(t *testing.T) {
		adoptInPlace(t, number, "0ld0ld0ffee0ffee0ffee0ffee0ffee0ffee0ff")
		contributorRouted(t, adoptedClankerPR(number))
	})
	t.Run("supersession", func(t *testing.T) {
		store, key := adoptInPlace(t, number, liveDecisionHead)
		store.MarkAdopted(key, liveDecisionHead, 1400, time.Date(2026, 11, 26, 1, 0, 0, 0, time.UTC))
		contributorRouted(t, adoptedClankerPR(number))
	})
	t.Run("not adopted", func(t *testing.T) {
		stagelabels.Shared().Forget(stagelabels.Key("org/repo", number))
		contributorRouted(t, adoptedClankerPR(number))
	})
	t.Run("re-adopted at the head it yielded", func(t *testing.T) {
		// The 072 flow can adopt the same head again after a yield: the
		// sweep pins 074 on it, so the direction must follow.
		store, key := adoptInPlace(t, number, liveDecisionHead)
		store.MarkYielded(key, liveDecisionHead)
		store.MarkAdoptedInPlace(key, liveDecisionHead, "contributor-offline", time.Date(2026, 11, 26, 1, 5, 0, 0, time.UTC))
		event, _, _, c := direct(t, adoptedClankerPR(number))
		if facts := prDecisionFacts(t, c); event.ToContributor != "" || !event.AdoptedInPlace || len(facts) != 1 || !facts[0].AdoptedInPlace {
			t.Fatalf("re-adopted head: event = %+v facts = %+v", event, facts)
		}
	})
	t.Run("idle adoption stall stays the fixer's", func(t *testing.T) {
		store, key := adoptInPlace(t, number, liveDecisionHead)
		store.MarkAdoptionEscalated(key, liveDecisionHead, stagelabels.LaneReasonAdoptionStalledPrefix+"check-failing:build")
		if event, _, _, _ := direct(t, adoptedClankerPR(number)); !event.AdoptedInPlace {
			t.Fatalf("a decision releases an idle stall: event = %+v", event)
		}
	})
	for _, reason := range []string{
		stagelabels.LaneReasonAdoptionFixerReverts,
		stagelabels.LaneReasonAdoptionChildClosedTwice,
		stagelabels.LaneReasonAdoptionCopyFailed,
		stagelabels.LaneReasonAdoptionStalledPrefix + "contributor-lane:workflow-path",
		stagelabels.LaneReasonAdoptionStalledPrefix + "supersede-failed:contributor-offline",
		stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.LaneReasonHiveSignoffAttribution,
		stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.LaneReasonRebaseFailedTwice,
	} {
		t.Run("escalation a decision keeps: "+reason, func(t *testing.T) {
			store, key := adoptInPlace(t, number, liveDecisionHead)
			store.MarkAdoptionEscalated(key, liveDecisionHead, reason)
			contributorRouted(t, adoptedClankerPR(number))
		})
	}
	t.Run("fixer reported a capability blocker", func(t *testing.T) {
		adoptInPlace(t, number, liveDecisionHead)
		l := itemblocker.NewLedger("")
		prev := itemblocker.SetShared(l)
		t.Cleanup(func() { itemblocker.SetShared(prev) })
		l.Record("org/repo", number, itemblocker.Blocker{Kind: itemblocker.CapabilityWorkflowsPermission}, "push of e2e.yml rejected")
		contributorRouted(t, adoptedClankerPR(number))
	})
	t.Run("hive-authored unchanged", func(t *testing.T) {
		adoptInPlace(t, liveDecisionPR, liveDecisionHead)
		event, posted, _, c := direct(t, hiveParkedPR())
		if event.ToContributor != "" || !strings.Contains(posted, "Decision recorded by @maintainer") || strings.Contains(posted, "adopted this PR") {
			t.Fatalf("own PR: event = %+v reply = %q", event, posted)
		}
		if facts := prDecisionFacts(t, c); len(facts) != 1 || !facts[0].SelfAuthored || facts[0].AdoptedInPlace {
			t.Fatalf("own PR stage facts = %+v", facts)
		}
	})
}

// The delegate asks the relay before it posts: the read answers exactly
// what RecordOperatorPullRequestDecision would route by.
func TestPullRequestDirectionReachesHiveFixer(t *testing.T) {
	const number = 1309
	person := parkedPR(77, "someone", []string{PRNeedsDecisionStageLabel, "author/human"})
	person.HeadRepo, person.MaintainerCanModify = "org/repo", true
	c, _ := newUnparkPRClient(t, []unparkWireIssue{adoptedClankerPR(number), person}, nil)
	adoptInPlace(t, number, liveDecisionHead)
	if !c.PullRequestDirectionReachesHiveFixer(context.Background(), "org/repo", number) {
		t.Fatal("owned adopted clanker PR: want the hive's fixer")
	}
	adoptInPlace(t, 77, liveDecisionHead)
	if c.PullRequestDirectionReachesHiveFixer(context.Background(), "org/repo", 77) {
		t.Fatal("a person's PR adopted in place: the relay refuses it, so no fixer")
	}
	stagelabels.Shared().Forget(stagelabels.Key("org/repo", number))
	if c.PullRequestDirectionReachesHiveFixer(context.Background(), "org/repo", number) {
		t.Fatal("no adoption record: no fixer")
	}
	if c.PullRequestDirectionReachesHiveFixer(context.Background(), "org/repo", 4040) {
		t.Fatal("missing PR: no fixer")
	}
}

// A direction the hive records with nobody asking names the hive as the one
// that decided and mentions nobody: its actor is the hive's ID, not a login.
// The reply still carries the head marker every recorded direction carries.
func TestRecordOperatorPullRequestDecisionUnattended(t *testing.T) {
	c, rec := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR()}, nil)
	store := review.NewHumanChangeRequests("")
	const hiveID = "h1"
	event, err := c.RecordOperatorPullRequestDecisionWith(context.Background(), "org/repo", liveDecisionPR, hiveID, liveDecisionText, store,
		PullRequestDecisionOptions{Delegated: true, Unattended: true})
	if err != nil {
		t.Fatalf("decision: %v", err)
	}
	if got, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead); !ok || got.Actor != hiveID || !got.Delegated || got.IsApproval() {
		t.Fatalf("stored request = %+v ok=%v, want the hive's delegated change request", got, ok)
	}
	posted := strings.Join(rec.posted[liveDecisionPR], "\n")
	if !strings.Contains(posted, "Direction recorded by the hive for") || !strings.Contains(posted, "Nobody was asked") {
		t.Fatalf("reply = %q, want the hive named as the one that decided", posted)
	}
	if strings.Contains(posted, "@"+hiveID) || strings.Contains(posted, "recorded by @") || strings.Contains(posted, "from the hive dashboard") {
		t.Fatalf("reply mentions somebody or names the dashboard: %q", posted)
	}
	if mode, ok := parsePRDecisionHeadMarker(posted, liveDecisionHead); !ok || mode != prDecisionChangesRequested || event.Mode != string(prDecisionChangesRequested) {
		t.Fatalf("head marker = %q, %v; event mode = %q, want changes_requested on the live head", mode, ok, event.Mode)
	}
}

// An approval is always a person's: a text that reads as one is never
// recorded on the path nobody asked for, and nothing is posted.
func TestRecordOperatorPullRequestDecisionUnattendedNeverApproves(t *testing.T) {
	c, rec := newUnparkPRClient(t, []unparkWireIssue{hiveParkedPR()}, nil)
	store := review.NewHumanChangeRequests("")
	for _, text := range []string{"approve", "lgtm, merge it", "yes"} {
		if _, err := c.RecordOperatorPullRequestDecisionWith(context.Background(), "org/repo", liveDecisionPR, "h1", text, store,
			PullRequestDecisionOptions{Delegated: true, Unattended: true}); !errors.Is(err, ErrUnattendedApproval) {
			t.Fatalf("%q: err = %v, want ErrUnattendedApproval", text, err)
		}
	}
	if review.HumanApprovalFor(store, "org/repo", liveDecisionPR, liveDecisionHead) != nil || len(rec.posted[liveDecisionPR]) != 0 {
		t.Fatalf("an approval was recorded or a reply posted: %v", rec.posted[liveDecisionPR])
	}
}

// The reply for a contributor's pull request names the contributor without a
// mention: the nudge tells them, not this reply.
func TestRenderPRDecisionUnattendedReply(t *testing.T) {
	for name, reply := range map[string]string{
		"the hive's own":   renderPRDecisionUnattendedReply(liveDecisionHead, "", "make CI green", true, false),
		"a contributor's":  renderPRDecisionUnattendedReply(liveDecisionHead, "@sam", "make CI green", false, false),
		"adopted in place": renderPRDecisionUnattendedReply(liveDecisionHead, "sam", "make CI green", false, true),
	} {
		if strings.Contains(reply, "@") {
			t.Errorf("%s: reply mentions somebody: %q", name, reply)
		}
		if !strings.Contains(reply, "> make CI green") || !strings.Contains(reply, prDecisionHeadMarker) {
			t.Errorf("%s: reply lacks the instruction or the head marker: %q", name, reply)
		}
	}
}

// hivecommons/hive#27854: Prow refuses the hive's /lgtm on an outside
// contributor's pull request, so a person's approval ends with both labels on
// it, or says that it did not. The labels keep Prow's own rules
// (pr_approval_owners.go): only an OWNERS approver of every changed path who
// is not the author carries them.
func TestAPersonsApprovalEndsWithProwsLabels(t *testing.T) {
	oldWindow, oldInterval := prowReplyWindow, prowReplyInterval
	prowReplyWindow, prowReplyInterval = 30*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { prowReplyWindow, prowReplyInterval = oldWindow, oldInterval })
	for _, tc := range []struct {
		name           string
		labels         []string
		permission     string
		files          []string
		filePrev       map[string]string
		contents       map[string]string
		headContents   map[string]string
		contentsStatus int
		symlinks       map[string]bool
		truncated      bool
		opts           PullRequestApprovalOptions
		actor          string
		added          []string
		labelled       bool
		refusal        string
		failure        string
	}{
		{
			name:       "an OWNERS approver on a Prow repository",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go", "docs/b.md"},
			contents:   map[string]string{"OWNERS": "approvers:\n  - ann\n  - bob\n"},
			opts:       PullRequestApprovalOptions{ApprovalLabels: true},
			added:      []string{"lgtm", "approved"},
		},
		{
			name:       "one label is there already",
			labels:     []string{"size/XS", "lgtm"},
			permission: "write",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{ApprovalLabels: true},
			added:      []string{"approved"},
		},
		{
			name:       "an approver the OWNERS file does not name",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [bob]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "not an OWNERS approver for src/a.go",
		},
		{
			name:       "a subtree's OWNERS file adds the approvers of its paths",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [bob]", "src/OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{ApprovalLabels: true},
			added:      []string{"lgtm", "approved"},
		},
		{
			name:       "a subtree's OWNERS file does not cover other paths",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"docs/a.md"},
			contents:   map[string]string{"OWNERS": "approvers: [bob]", "src/OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "not an OWNERS approver for docs/a.md",
		},
		{
			name:       "a rename's old path is a changed path too",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/new.go"},
			filePrev:   map[string]string{"src/new.go": "other/old.go"},
			contents:   map[string]string{"OWNERS": "approvers: [bob]", "src/OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "not an OWNERS approver for other/old.go",
		},
		{
			name:       "a subtree that takes no parent owners keeps the root's approvers out",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]", "src/OWNERS": "options:\n  no_parent_owners: true\napprovers: [bob]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "ann is not an OWNERS approver for src/a.go",
		},
		{
			name:       "the refusal names the paths, three at most",
			labels:     []string{"size/XS", "dco"},
			permission: "write",
			files:      []string{"a.go", "b.go", "c.go", "d.go", "e.go"},
			contents:   map[string]string{"OWNERS": "approvers: [bob]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "ann is not an OWNERS approver for a.go, b.go, c.go and 2 more",
		},
		{
			name:         "a pull request that adds its approver to OWNERS does not make them one",
			labels:       []string{"size/XS", "dco"},
			permission:   "write",
			files:        []string{"OWNERS"},
			contents:     map[string]string{"OWNERS": "approvers: [bob]"},
			headContents: map[string]string{"OWNERS": "approvers: [bob, ann]"},
			opts:         PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:      "ann is not an OWNERS approver for OWNERS",
		},
		{
			name:       "a symlinked OWNERS file, which Prow does not read",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [bob]", "src/OWNERS": "approvers: [ann]"},
			symlinks:   map[string]bool{"src/OWNERS": true},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "ann is not an OWNERS approver for src/a.go",
		},
		{
			name:       "filters beside top-level approvers, which Prow ignores",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [bob]\nfilters:\n  '.*':\n    approvers: [ann]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "ann is not an OWNERS approver for src/a.go",
		},
		{
			name:       "a listing of the repository cut short",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			truncated:  true,
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			failure:    "too many files to find its OWNERS files",
		},
		{
			name:       "an alias names them",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [team-a]", "OWNERS_ALIASES": "aliases:\n  team-a:\n    - ann\n"},
			opts:       PullRequestApprovalOptions{ApprovalLabels: true},
			added:      []string{"lgtm", "approved"},
		},
		{
			name:       "a repository without an OWNERS file names nobody",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "not an OWNERS approver for src/a.go",
		},
		{
			name:       "the pull request's own author",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [sam]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			actor:      "sam",
			refusal:    "the pull request's author cannot approve it",
		},
		{
			name:           "an OWNERS rule that cannot be read fails the approval",
			labels:         []string{"size/XS", "dco"},
			permission:     "admin",
			files:          []string{"src/a.go"},
			contentsStatus: http.StatusInternalServerError,
			contents:       map[string]string{"OWNERS": "approvers: [ann]"},
			opts:           PullRequestApprovalOptions{CheckProwApprover: true},
			failure:        "reading OWNERS of org/repo",
		},
		{
			name:       "an approver without write access",
			labels:     []string{"size/XS"},
			permission: "read",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "ann has no write access to org/repo",
		},
		{
			// The review of #27980: labels a delegated decision or another
			// person's approval left on the pull request must not be
			// reported as this approver's without the checks.
			name:       "both labels already on, an approver Prow would not take",
			labels:     []string{"size/XS", "lgtm", "approved"},
			permission: "write",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [bob]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
			refusal:    "not an OWNERS approver for src/a.go",
		},
		{
			name:       "both labels already on, an approver Prow would take",
			labels:     []string{"size/XS", "lgtm", "approved"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{ApprovalLabels: true},
			labelled:   true,
		},
		{
			// Option B as ruled on #27979: the approver is checked and the
			// answer says plainly what the approval is worth, but no label
			// is written until the owner confirms the mechanism.
			name:       "the check without the owner confirming the label write",
			labels:     []string{"size/XS", "dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{CheckProwApprover: true},
		},
		{
			name:       "a merge train lands it",
			labels:     []string{"size/XS", TrainTideHoldLabel},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{ApprovalLabels: true},
		},
		{
			name:       "not a Prow repository",
			labels:     []string{"dco"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{ApprovalLabels: true},
		},
		{
			name:       "the hive's delegate approved",
			labels:     []string{"size/XS"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{ApprovalLabels: true, Delegated: true},
		},
		{
			name:       "nobody asked for the check",
			labels:     []string{"size/XS"},
			permission: "admin",
			files:      []string{"src/a.go"},
			contents:   map[string]string{"OWNERS": "approvers: [ann]"},
			opts:       PullRequestApprovalOptions{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actor := tc.actor
			if actor == "" {
				actor = "ann"
			}
			pr := parkedPR(liveDecisionPR, "sam", tc.labels)
			pr.Files, pr.FilePrev = tc.files, tc.filePrev
			c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{actor: tc.permission})
			rec.contents, rec.headContents, rec.contentsStatus = tc.contents, tc.headContents, tc.contentsStatus
			rec.symlinks, rec.treeTruncated = tc.symlinks, tc.truncated
			tc.opts.HumanChangeRequests = review.NewHumanChangeRequests("")
			event, err := c.RecordOperatorPullRequestApprovalWith(context.Background(), "org/repo", liveDecisionPR, actor, tc.opts)
			if err != nil || !event.Recorded {
				t.Fatalf("approval: %+v, %v", event, err)
			}
			if got := rec.added[liveDecisionPR]; !slices.Equal(got, tc.added) {
				t.Fatalf("added %v (event %+v), want %v", got, event, tc.added)
			}
			if want := len(tc.added) > 0 || tc.labelled; event.ApprovalLabels != want {
				t.Fatalf("approval labels = %v (event %+v), want %v", event.ApprovalLabels, event, want)
			}
			if !strings.Contains(event.ApprovalLabelsRefused, tc.refusal) || (tc.refusal == "") != (event.ApprovalLabelsRefused == "") {
				t.Fatalf("refusal = %q, want %q", event.ApprovalLabelsRefused, tc.refusal)
			}
			if (tc.failure == "") != (event.ReportingError == "") || !strings.Contains(event.ReportingError, tc.failure) {
				t.Fatalf("reporting error = %q, want %q", event.ReportingError, tc.failure)
			}
		})
	}
}

// A head that moves under the label write takes the labels the write just
// added back off: they say a person approved a head nobody did.
func TestApprovalLabelsComeOffAHeadThatMovedUnderTheWrite(t *testing.T) {
	oldWindow, oldInterval := prowReplyWindow, prowReplyInterval
	prowReplyWindow, prowReplyInterval = 30*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { prowReplyWindow, prowReplyInterval = oldWindow, oldInterval })
	pr := parkedPR(liveDecisionPR, "sam", []string{"size/XS", "dco"})
	pr.Files = []string{"src/a.go"}
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"ann": "admin"})
	rec.contents = map[string]string{"OWNERS": "approvers: [ann]"}
	rec.headAfterLabels = "n3w3w3n3w3w3n3w3w3n3w3w3n3w3w3n3w3w3n3w"
	event, err := c.RecordOperatorPullRequestApprovalWith(context.Background(), "org/repo", liveDecisionPR, "ann", PullRequestApprovalOptions{
		HumanChangeRequests: review.NewHumanChangeRequests(""),
		ApprovalLabels:      true,
	})
	if err != nil || !event.Recorded {
		t.Fatalf("approval: %+v, %v", event, err)
	}
	if event.ApprovalLabels || !strings.Contains(event.ReportingError, "has a new commit since the approval") {
		t.Fatalf("event = %+v, want the write to fail on the moved head", event)
	}
	if got, want := rec.added[liveDecisionPR], []string{"lgtm", "approved"}; !slices.Equal(got, want) {
		t.Fatalf("added %v, want %v", got, want)
	}
	if got, want := rec.removed[liveDecisionPR], []string{"lgtm", "approved"}; !slices.Equal(got, want) {
		t.Fatalf("removed %v, want the labels the write added taken back off, in order", got)
	}
}

// A pull request over many directories costs one read per OWNERS file that
// covers it, not one per directory: the approval has seconds to finish.
func TestApprovalReadsOnlyTheOwnersFilesThatExist(t *testing.T) {
	pr := parkedPR(liveDecisionPR, "sam", []string{"size/XS"})
	contents := map[string]string{"OWNERS": "approvers: [ann]", "elsewhere/OWNERS": "approvers: [bob]"}
	for i := range 60 {
		pr.Files = append(pr.Files, fmt.Sprintf("a/b/c%d/d/x.go", i))
	}
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, nil)
	rec.contents = contents
	refused, err := c.ownersApproverOfChangedPaths(context.Background(), "org", "repo", liveDecisionPR, "ann", "main")
	if err != nil || refused != "" || rec.blobReads != 1 {
		t.Fatalf("refused %q, %v, after %d file reads, want 1", refused, err, rec.blobReads)
	}
}
