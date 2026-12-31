package github

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/stageenginetest"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Reproduces hivecommons/hive#12968, the live case behind #13041: a
// hive-authored PR parked at stage/085-needs-decision on a swarm
// requires_human verdict for e653b6d, and a maintainer's `/hive decision`
// with a three-point code change.
const (
	liveDecisionPR   = 12968
	liveDecisionHead = "e653b6d0ffee0ffee0ffee0ffee0ffee0ffee0ff"
	liveDecisionText = "keep the change but (1) gate it behind the flag, (2) drop the retry loop, (3) add the regression test"
)

func parkedPR(number int, author string, labels []string, comments ...unparkWireComment) unparkWireIssue {
	var wire []wireLabel
	for _, l := range labels {
		wire = append(wire, wireLabel{Name: l})
	}
	return unparkWireIssue{
		Number:      number,
		Title:       "fix: tunnel drain",
		Body:        "Fixes #1",
		User:        wireUser{Login: author},
		Labels:      wire,
		Comments:    comments,
		PullRequest: &unparkWirePRLink{URL: "https://example.test/pulls/1"},
		HeadSHA:     liveDecisionHead,
	}
}

func hiveParkedPR(comments ...unparkWireComment) unparkWireIssue {
	return parkedPR(liveDecisionPR, "hive[bot]", []string{PRNeedsDecisionStageLabel, "author/hive"}, comments...)
}

func trustedMergerSet(logins ...string) func(string) bool {
	set := map[string]bool{}
	for _, l := range logins {
		set[strings.ToLower(l)] = true
	}
	return func(login string) bool { return set[strings.ToLower(strings.TrimSpace(login))] }
}

func newUnparkPRClient(t *testing.T, issues []unparkWireIssue, permissions map[string]string) (*Client, *unparkServer) {
	t.Helper()
	server, rec := newUnparkServer(t, "org", "repo", issues, permissions)
	c := newTestClient(t, server, "org", []string{"repo"})
	c.SetAppBotLogin("hive[bot]")
	c.SetStageFactSink(&stageenginetest.Recorder{})
	// Every head was first seen eight days ago, before any comment in the
	// sweep's window, so a label-admitted PR decision binds to it.
	c.SetHeadFirstSeen(headFirstSeenAt(time.Now().Add(-8 * 24 * time.Hour)))
	return c, rec
}

// headFirstSeenAt is a SetHeadFirstSeen record that first saw every head at
// at; a zero at is a record with no sighting.
func headFirstSeenAt(at time.Time) func(string, int, string, time.Time) time.Time {
	return func(string, int, string, time.Time) time.Time { return at }
}

// prDecisionFacts returns the PRDecided facts the client submitted.
func prDecisionFacts(t *testing.T, c *Client) []stageengine.PRDecisionFact {
	t.Helper()
	rec, ok := c.StageFacts().(*stageenginetest.Recorder)
	if !ok {
		t.Fatalf("stage sink is %T, want the test recorder", c.StageFacts())
	}
	var out []stageengine.PRDecisionFact
	for _, f := range rec.All() {
		if f.Method == "PRDecided" && f.Decision != nil {
			out = append(out, *f.Decision)
		}
	}
	return out
}

func TestSweepIssueUnparkCommandsDecisionOnHivePRRoutesFixKick(t *testing.T) {
	issues := []unparkWireIssue{hiveParkedPR(humanComment(4242, "clubanderson", "/hive decision "+liveDecisionText))}
	c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	store := review.NewHumanChangeRequests("")
	var audited []PullRequestDecisionEvent

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("clubanderson"),
		PRAudit:             func(e PullRequestDecisionEvent) { audited = append(audited, e) },
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if result.Seen != 1 || len(result.PRDecisions) != 1 || result.Replies != 0 {
		t.Fatalf("result = %+v, want one PR decision", result)
	}
	ev := result.PRDecisions[0]
	if ev.Number != liveDecisionPR || ev.Actor != "clubanderson" || ev.HeadSHA != liveDecisionHead || ev.Decision != liveDecisionText {
		t.Fatalf("event = %+v", ev)
	}
	if len(audited) != 1 || audited[0] != ev {
		t.Fatalf("audit = %+v", audited)
	}
	req, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead)
	if !ok || req.Body != liveDecisionText || req.Source != review.HumanChangeRequestSourceDecision || req.SourceID != 4242 || req.Actor != "clubanderson" || req.URL != "https://example.test/c/4242" {
		t.Fatalf("recorded request = %+v, %v", req, ok)
	}
	// The record keeps when the comment was posted, which an author-reply
	// hold that started in between compares against.
	if req.CommentedAt.IsZero() || req.CommentedAt.After(req.RecordedAt) {
		t.Fatalf("recorded request lost the comment's time: commented_at=%v recorded_at=%v", req.CommentedAt, req.RecordedAt)
	}
	if len(rec.posted[liveDecisionPR]) != 1 {
		t.Fatalf("posted = %v, want one reply", rec.posted[liveDecisionPR])
	}
	reply := rec.posted[liveDecisionPR][0]
	for _, want := range []string{unparkReplyMarkerPrefix + "4242 -->", "Decision recorded by @clubanderson", "head `e653b6d`", "changes requested", "pushes a new head"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}
	// The answered park label comes off with the decision, as it does for the
	// dashboard's; every other stage write is the engine's.
	if removed := rec.removed[liveDecisionPR]; len(rec.added[liveDecisionPR]) != 0 || len(removed) != 1 || removed[0] != PRNeedsDecisionStageLabel {
		t.Fatalf("labels = added %v removed %v, want only the 085 label off", rec.added[liveDecisionPR], removed)
	}
	// The stage moves in the same breath as the reply, through the engine.
	facts := prDecisionFacts(t, c)
	if len(facts) != 1 || facts[0] != (stageengine.PRDecisionFact{Head: liveDecisionHead, By: "clubanderson", Instruction: true, SelfAuthored: true}) {
		t.Fatalf("stage facts = %+v, want one PRDecided with the instruction", facts)
	}

	// The planner kicks the fix lane from the record, with the text verbatim.
	pr := review.PullRequest{Repo: "org/repo", Number: liveDecisionPR, Author: "hive[bot]", HeadSHA: liveDecisionHead, Labels: []string{PRNeedsDecisionStageLabel, "author/hive"}}
	pr.HumanChangeRequest = review.HumanChangeRequestFor(store, pr.Repo, pr.Number, pr.HeadSHA)
	plan := review.PlanDispatch([]review.PullRequest{pr}, review.Artifact{}, review.DispatchState{}, review.DispatchOptions{
		RequireApproval: true, FanOut: true, ProjectOrg: "org",
		Agents: []review.AgentCapability{{Name: review.DefaultFixerAgent, Enabled: true, UsesKick: true, Role: "reviewer"}},
	})
	if len(plan.FixKicks) != 1 || !strings.Contains(plan.FixKicks[0].Message, "> "+liveDecisionText) {
		t.Fatalf("fix kicks = %+v, want one kick quoting the decision", plan.FixKicks)
	}

	// Second sweep: the reply marker makes the comment answered; nothing repeats.
	issues[0].Comments = append(issues[0].Comments, unparkWireComment{ID: 9001, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
	c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	result2, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if len(result2.PRDecisions) != 0 || len(rec2.posted[liveDecisionPR]) != 0 || store.Len() != 1 || len(prDecisionFacts(t, c2)) != 0 {
		t.Fatalf("second sweep repeated: %+v posted=%v store=%d", result2, rec2.posted[liveDecisionPR], store.Len())
	}
}

// hivecommons/hive#14679, the live case on #14628: `/hive decision approve`
// followed by a rationale remains an approval. The whole text is recorded,
// but no fix kick is scheduled.
func TestSweepIssueUnparkCommandsDecisionApproveModes(t *testing.T) {
	const instructions = "/hive decision approve\n\nBefore merging:\n\n1. Change `Closes #14605` to `Refs #14605`.\n2. Keep #14605 open.\n3. Merge on green."
	cases := []struct {
		name         string
		body         string
		wantMode     string
		wantKind     string
		wantFixKick  bool
		wantReply    []string
		wantInstruct bool
	}{
		{
			name: "approve with rationale → approve", body: instructions,
			wantMode: "approve", wantKind: review.HumanChangeRequestKindApprove,
			wantReply: []string{"Approval recorded by @clubanderson", "merge path", prDecisionHeadMarkerLine(liveDecisionHead, prDecisionApprove)},
		},
		{
			name: "bare approve → approve", body: "/hive decision approve",
			wantMode: "approve", wantKind: review.HumanChangeRequestKindApprove,
			wantReply: []string{"Approval recorded by @clubanderson", "merge path", prDecisionHeadMarkerLine(liveDecisionHead, prDecisionApprove)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issues := []unparkWireIssue{hiveParkedPR(humanComment(4242, "clubanderson", tc.body))}
			c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != tc.wantMode {
				t.Fatalf("decisions = %+v, want one in mode %s", result.PRDecisions, tc.wantMode)
			}
			req, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead)
			if !ok || req.Kind != tc.wantKind || req.Actor != "clubanderson" {
				t.Fatalf("recorded = %+v, %v", req, ok)
			}
			parsed, _ := parseUnparkCommand(tc.body)
			if req.Body != parsed.DecisionText() {
				t.Fatalf("recorded text = %q, want %q", req.Body, parsed.DecisionText())
			}
			if tc.wantInstruct {
				for _, want := range []string{"1. Change `Closes #14605` to `Refs #14605`.", "2. Keep #14605 open.", "3. Merge on green."} {
					if !strings.Contains(req.Body, want) || !strings.Contains(result.PRDecisions[0].Decision, want) {
						t.Fatalf("instruction %q lost: body=%q", want, req.Body)
					}
				}
			}
			if len(rec.posted[liveDecisionPR]) != 1 {
				t.Fatalf("posted = %v", rec.posted[liveDecisionPR])
			}
			for _, want := range tc.wantReply {
				if !strings.Contains(rec.posted[liveDecisionPR][0], want) {
					t.Fatalf("reply missing %q:\n%s", want, rec.posted[liveDecisionPR][0])
				}
			}
			facts := prDecisionFacts(t, c)
			if len(facts) != 1 || facts[0].Instruction != tc.wantInstruct || facts[0].Head != liveDecisionHead || !facts[0].SelfAuthored {
				t.Fatalf("stage facts = %+v", facts)
			}
			pr := review.PullRequest{Repo: "org/repo", Number: liveDecisionPR, Author: "hive[bot]", HeadSHA: liveDecisionHead, Labels: []string{PRNeedsDecisionStageLabel, "author/hive"}}
			pr.HumanChangeRequest = review.HumanChangeRequestFor(store, pr.Repo, pr.Number, pr.HeadSHA)
			plan := review.PlanDispatch([]review.PullRequest{pr}, review.Artifact{}, review.DispatchState{}, review.DispatchOptions{
				RequireApproval: true, FanOut: true, ProjectOrg: "org",
				Agents: []review.AgentCapability{{Name: review.DefaultFixerAgent, Enabled: true, UsesKick: true, Role: "reviewer"}},
			})
			if got := len(plan.FixKicks) == 1; got != tc.wantFixKick {
				t.Fatalf("fix kicks = %+v, want kick=%v", plan.FixKicks, tc.wantFixKick)
			}
			if tc.wantFixKick && !strings.Contains(plan.FixKicks[0].Message, "3. Merge on green.") {
				t.Fatalf("fix kick does not quote the instructions:\n%s", plan.FixKicks[0].Message)
			}
		})
	}
}

// hivecommons/hive#14679: the decision on #14628 was acknowledged by one pod
// and the stage never moved before the next pod came up. An answered
// decision (reply marker present) whose record is missing for the live
// head is rebuilt from the thread — no second reply, the same stage fact —
// and one answered for an older head is left alone.
func TestSweepIssueUnparkCommandsReconcilesAnsweredDecisionAfterRestart(t *testing.T) {
	const body = "/hive decision approve\n\n1. Change `Closes #14605` to `Refs #14605`.\n2. Keep #14605 open."
	replyFor := func(head string) unparkWireComment {
		return unparkWireComment{ID: 9001, Body: unparkReplyMarkerPrefix + "4242 -->\n" + renderPRDecisionRecordedReply("clubanderson", head), User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()}
	}
	t.Run("answered for the live head → re-recorded, no reply", func(t *testing.T) {
		issues := []unparkWireIssue{hiveParkedPR(humanComment(4242, "clubanderson", body), replyFor(liveDecisionHead))}
		c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
		store := review.NewHumanChangeRequests("")
		result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if len(rec.posted[liveDecisionPR]) != 0 || len(result.PRDecisions) != 0 {
			t.Fatalf("reconciliation replied again: posted=%v decisions=%+v", rec.posted[liveDecisionPR], result.PRDecisions)
		}
		req, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead)
		if !ok || req.SourceID != 4242 || req.Kind != review.HumanChangeRequestKindChanges || !strings.Contains(req.Body, "2. Keep #14605 open.") {
			t.Fatalf("re-recorded = %+v, %v", req, ok)
		}
		facts := prDecisionFacts(t, c)
		if len(facts) != 1 || !facts[0].Instruction || facts[0].Head != liveDecisionHead {
			t.Fatalf("stage facts = %+v", facts)
		}
		// Idempotent: the record now stands, so the next sweep is a no-op.
		c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
		if _, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")}); err != nil {
			t.Fatal(err)
		}
		if len(rec2.posted[liveDecisionPR]) != 0 || len(prDecisionFacts(t, c2)) != 0 || store.Len() != 1 {
			t.Fatalf("second reconciliation acted: posted=%v store=%d", rec2.posted[liveDecisionPR], store.Len())
		}
	})
	t.Run("record kept only the first line → repaired with the whole text", func(t *testing.T) {
		issues := []unparkWireIssue{hiveParkedPR(humanComment(4242, "clubanderson", body), replyFor(liveDecisionHead))}
		c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
		store := review.NewHumanChangeRequests("")
		if err := store.Record(review.HumanChangeRequest{Repo: "org/repo", Number: liveDecisionPR, HeadSHA: liveDecisionHead, Source: review.HumanChangeRequestSourceDecision, SourceID: 4242, Actor: "clubanderson", Body: "approve"}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")}); err != nil {
			t.Fatal(err)
		}
		req, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead)
		if !ok || store.Len() != 1 || !strings.Contains(req.Body, "1. Change `Closes #14605` to `Refs #14605`.") || len(rec.posted[liveDecisionPR]) != 0 {
			t.Fatalf("repaired = %+v (len %d), posted=%v", req, store.Len(), rec.posted[liveDecisionPR])
		}
	})
	t.Run("pre-marker reply matched by short head", func(t *testing.T) {
		old := replyFor(liveDecisionHead)
		old.Body = unparkReplyMarkerPrefix + "4242 -->\nDecision recorded by @clubanderson for head `" + liveDecisionHead[:7] + "`. The hive is treating it as a *changes requested* review."
		issues := []unparkWireIssue{hiveParkedPR(humanComment(4242, "clubanderson", body), old)}
		c, _ := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
		store := review.NewHumanChangeRequests("")
		if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")}); err != nil {
			t.Fatal(err)
		}
		if _, ok := store.For("org/repo", liveDecisionPR, liveDecisionHead); !ok || len(prDecisionFacts(t, c)) != 1 {
			t.Fatalf("pre-marker reply not reconciled: store=%d", store.Len())
		}
	})
	t.Run("answered for an older head → ignored", func(t *testing.T) {
		issues := []unparkWireIssue{hiveParkedPR(humanComment(4242, "clubanderson", body), replyFor("0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0"))}
		c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
		store := review.NewHumanChangeRequests("")
		if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")}); err != nil {
			t.Fatal(err)
		}
		if store.Len() != 0 || len(rec.posted[liveDecisionPR]) != 0 || len(prDecisionFacts(t, c)) != 0 {
			t.Fatalf("stale decision acted on: store=%d posted=%v", store.Len(), rec.posted[liveDecisionPR])
		}
	})
}

// The restart reconcile must rebuild a direction recorded on a clanker's PR
// the hive did not adopt, not only one on the hive's own or an adopted PR:
// the live path answers those with the marker-carrying contributor reply
// (renderPRDecisionToContributorHiveReply), so a reconcile that still
// required self-authorship or an adoption would leave the command answered,
// the park labels lifted, and the maintainer's instruction lost — the record
// that routes the fix to the contributor's hive never rebuilt
// (hivecommons/hive#28343's review). The re-record keeps the ToContributor
// semantics: the stage fact carries neither self-authorship nor an adoption.
func TestSweepIssueUnparkCommandsReconcilesAnsweredDecisionOnClankerPR(t *testing.T) {
	const number = 15159
	const body = "/hive decision make CI green"
	replyFor := func(author string) unparkWireComment {
		return unparkWireComment{ID: 9001, Body: unparkReplyMarkerPrefix + "4343 -->\n" + renderPRDecisionToContributorHiveReply("maintainer", liveDecisionHead, author, "make CI green"), User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()}
	}
	for _, tc := range []struct {
		name     string
		author   string
		labels   []string
		verified func(login string) bool
		want     bool
	}{
		{"stamped author/clanker", "clankerdev", []string{PRNeedsDecisionStageLabel, "author/clanker"}, nil, true},
		{"a registry login that proved it owns the account", "relayer", []string{PRNeedsDecisionStageLabel}, func(login string) bool { return login == "relayer" }, true},
		{"a person's pull request", "someperson", []string{PRNeedsDecisionStageLabel}, func(login string) bool { return login == "relayer" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := stagelabels.Key("org/repo", number)
			stagelabels.Shared().Forget(key)
			t.Cleanup(func() { stagelabels.Shared().Forget(key) })
			issues := []unparkWireIssue{parkedPR(number, tc.author, tc.labels, humanComment(4343, "maintainer", body), replyFor(tc.author))}
			c, rec := newUnparkPRClient(t, issues, map[string]string{"maintainer": "admin"})
			if tc.verified != nil {
				c.SetRelayVerifiedFunc(tc.verified)
			}
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maintainer")})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(rec.posted[number]) != 0 || len(result.PRDecisions) != 0 {
				t.Fatalf("reconciliation replied again: posted=%v decisions=%+v", rec.posted[number], result.PRDecisions)
			}
			req, ok := store.For("org/repo", number, liveDecisionHead)
			if ok != tc.want {
				t.Fatalf("re-recorded = %+v, %v, want %v", req, ok, tc.want)
			}
			facts := prDecisionFacts(t, c)
			if (len(facts) == 1) != tc.want {
				t.Fatalf("stage facts = %+v, want one: %v", facts, tc.want)
			}
			if !tc.want {
				return
			}
			if req.SourceID != 4343 || req.Kind != review.HumanChangeRequestKindChanges || req.Body != "make CI green" {
				t.Fatalf("re-recorded = %+v", req)
			}
			if facts[0] != (stageengine.PRDecisionFact{Head: liveDecisionHead, By: "maintainer", Instruction: true}) {
				t.Fatalf("stage facts = %+v, want the contributor's routing: no self-authorship, no adoption", facts)
			}
			// Idempotent: the record now stands, so the next sweep is a no-op.
			c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"maintainer": "admin"})
			if tc.verified != nil {
				c2.SetRelayVerifiedFunc(tc.verified)
			}
			if _, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maintainer")}); err != nil {
				t.Fatal(err)
			}
			if len(rec2.posted[number]) != 0 || len(prDecisionFacts(t, c2)) != 0 || store.Len() != 1 {
				t.Fatalf("second reconciliation acted: posted=%v store=%d", rec2.posted[number], store.Len())
			}
		})
	}
}

func TestParsePRDecisionHeadMarker(t *testing.T) {
	head := liveDecisionHead
	cases := []struct {
		reply    string
		wantMode prDecisionMode
		wantOK   bool
	}{
		{renderPRDecisionRecordedReply("ann", head), prDecisionChangesRequested, true},
		{renderPRDecisionApprovedReply("ann", head), prDecisionApprove, true},
		{renderPRDecisionRecordedReply("ann", "0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0ld0"), "", false},
		{"Decision recorded by @ann for head `" + head[:7] + "`.", prDecisionChangesRequested, true},
		{"Decision recorded by @ann for head `0ld0ld0`.", "", false},
		{renderPRHelpReply(true, head), "", false},
	}
	for _, tc := range cases {
		mode, ok := parsePRDecisionHeadMarker(tc.reply, head)
		if ok != tc.wantOK || mode != tc.wantMode {
			t.Errorf("parsePRDecisionHeadMarker(%q) = %s, %v; want %s, %v", tc.reply, mode, ok, tc.wantMode, tc.wantOK)
		}
	}
}

func TestSweepIssueUnparkCommandsDecisionOnHumanPRExplainsReviews(t *testing.T) {
	issues := []unparkWireIssue{parkedPR(31, "alice", []string{PRNeedsDecisionStageLabel}, humanComment(50, "maintainer", "/hive decision ship it with the flag"))}
	c, rec := newUnparkPRClient(t, issues, map[string]string{"maintainer": "write"})
	store := review.NewHumanChangeRequests("")

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maintainer")})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.PRDecisions) != 0 || result.Replies != 1 || store.Len() != 0 {
		t.Fatalf("result = %+v store=%d, want one explanatory reply and no record", result, store.Len())
	}
	reply := strings.Join(rec.posted[31], "\n")
	for _, want := range []string{"did not open this PR", "**Approve** head `e653b6d`", "**changes requested** review", maintainerCommandsDocURL} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}
	if len(rec.added[31]) != 0 || len(rec.removed[31]) != 0 {
		t.Fatalf("labels touched on a PR: added %v removed %v", rec.added[31], rec.removed[31])
	}
}

// A bare `/hive decision approve` on a PR the hive did not open is the
// owner's answer to the swarm's question, as the dashboard's approval is:
// recorded for the head with no fix routed to the author. On the owner's
// own PR GitHub refuses the Approve review it stands in for
// (Danathar/zfs-aurora-complex#254, an owner-authored workflow PR).
func TestSweepIssueUnparkCommandsDecisionApproveOnHumanPRRecordsTheAnswer(t *testing.T) {
	for _, body := range []string{"/hive decision approve", "/hive decision approve\n\nThe guard is what I wanted."} {
		t.Run(body, func(t *testing.T) {
			issues := []unparkWireIssue{parkedPR(254, "danathar", []string{PRNeedsDecisionStageLabel}, humanComment(60, "danathar", body))}
			c, rec := newUnparkPRClient(t, issues, map[string]string{"danathar": "admin"})
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("danathar")})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != string(prDecisionApprove) || result.Replies != 0 {
				t.Fatalf("result = %+v, want one recorded approval", result)
			}
			req, ok := review.DecisionAnswerFor(store, "org/repo", 254, liveDecisionHead)
			if !ok || !req.IsApproval() || req.Actor != "danathar" || req.SourceID != 60 {
				t.Fatalf("recorded = %+v, %v; want danathar's approval from comment 60", req, ok)
			}
			if review.HumanChangeRequestFor(store, "org/repo", 254, liveDecisionHead) != nil {
				t.Fatal("an approval must not read as a change request for the fixer")
			}
			reply := strings.Join(rec.posted[254], "\n")
			if !strings.Contains(reply, "Approval recorded by @danathar") || strings.Contains(reply, "did not open this PR") {
				t.Fatalf("reply = %q, want the approval acknowledgement", reply)
			}
			facts := prDecisionFacts(t, c)
			if len(facts) != 1 || facts[0].Instruction || facts[0].SelfAuthored || facts[0].Head != liveDecisionHead {
				t.Fatalf("stage facts = %+v, want one approval on a PR the hive did not open", facts)
			}
		})
	}
}

func TestSweepIssueUnparkCommandsPRIgnoresUntrustedAndUnparked(t *testing.T) {
	tests := []struct {
		name        string
		issue       unparkWireIssue
		permissions map[string]string
		trusted     func(string) bool
		wantSeen    int
		wantReplies int
	}{
		{
			name:        "commenter without repo write is ignored",
			issue:       hiveParkedPR(humanComment(1, "mallory", "/hive decision rm -rf")),
			permissions: map[string]string{"mallory": "read"},
			trusted:     trustedMergerSet("mallory"),
			wantSeen:    1,
		},
		{
			name:        "commenter with write but outside the merger trust set is ignored",
			issue:       hiveParkedPR(humanComment(1, "dave", "/hive decision do it")),
			permissions: map[string]string{"dave": "write"},
			trusted:     trustedMergerSet("clubanderson"),
			wantSeen:    1,
		},
		{
			name:        "no merger trust configured means no PR decision",
			issue:       hiveParkedPR(humanComment(1, "clubanderson", "/hive decision do it")),
			permissions: map[string]string{"clubanderson": "admin"},
			wantSeen:    1,
		},
		{
			name:        "bot commenter is ignored",
			issue:       hiveParkedPR(humanComment(1, "hive[bot]", "/hive decision do it")),
			permissions: map[string]string{"hive[bot]": "admin"},
			trusted:     trustedMergerSet("hive[bot]"),
			wantSeen:    1,
		},
		{
			// hivecommons/hive#26482: prose from someone who may answer the
			// open question gets one reply naming the command form
			// (replyPRPlainDecisionComment); it is still never acted on.
			name:        "prose on a PR parked for a decision gets the command form",
			issue:       hiveParkedPR(humanComment(1, "clubanderson", "yes, go ahead")),
			permissions: map[string]string{"clubanderson": "admin"},
			trusted:     trustedMergerSet("clubanderson"),
			wantSeen:    1,
			wantReplies: 1,
		},
		{
			name:        "PR outside 070 and 085 is not read",
			issue:       parkedPR(5, "hive[bot]", []string{"stage/060-reviewed"}, humanComment(1, "clubanderson", "/hive decision do it")),
			permissions: map[string]string{"clubanderson": "admin"},
			trusted:     trustedMergerSet("clubanderson"),
		},
		{
			name: "edited command is not a new instruction",
			issue: hiveParkedPR(unparkWireComment{ID: 1, Body: "/hive decision do it", User: wireUser{Login: "clubanderson"},
				CreatedAt: unparkNow(), UpdatedAt: unparkSoon(), HTMLURL: "https://example.test/c/1"}),
			permissions: map[string]string{"clubanderson": "admin"},
			trusted:     trustedMergerSet("clubanderson"),
			wantSeen:    1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, rec := newUnparkPRClient(t, []unparkWireIssue{tt.issue}, tt.permissions)
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: tt.trusted})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if result.Seen != tt.wantSeen || len(result.PRDecisions) != 0 || result.Replies != tt.wantReplies || store.Len() != 0 {
				t.Fatalf("result = %+v store=%d", result, store.Len())
			}
			if n := tt.issue.Number; len(rec.posted[n]) != tt.wantReplies {
				t.Fatalf("posted = %v, want %d", rec.posted[n], tt.wantReplies)
			}
		})
	}
}

func TestSweepIssueUnparkCommandsPRApproveAndHelpPointAtReviews(t *testing.T) {
	tests := []struct {
		name    string
		issue   unparkWireIssue
		want    []string
		notWant string
	}{
		{
			name:    "approve on a PR explains the release it records",
			issue:   hiveParkedPR(humanComment(1, "clubanderson", "/hive approve")),
			want:    []string{"`/hive approve` reply posted after the swarm's `requires_human` verdict releases that hold on head `e653b6d`", "GitHub **Approve** review", "does not bypass CI, soak, `hold`-class labels", PRNeedsDecisionStageLabel, "No `needs-human` label blocks this PR."},
			notWant: "is for parked issues",
		},
		{
			name:  "help on a hive PR lists both levers",
			issue: hiveParkedPR(humanComment(1, "clubanderson", "/hive help")),
			want:  []string{PRNeedsDecisionStageLabel, "**Approve** head `e653b6d`", "reply `/hive approve` after the swarm's `requires_human` verdict", "`/hive note <what to change>`", "the hive pushes the fix"},
		},
		{
			name:    "help on a human PR does not promise a push",
			issue:   parkedPR(8, "alice", []string{PRNeedsDecisionStageLabel}, humanComment(1, "clubanderson", "/hive help")),
			want:    []string{"does not push to a PR it did not open"},
			notWant: "/hive decision <what to change>",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, rec := newUnparkPRClient(t, []unparkWireIssue{tt.issue}, map[string]string{"clubanderson": "admin"})
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if result.Replies != 1 || len(result.PRDecisions) != 0 || store.Len() != 0 {
				t.Fatalf("result = %+v store=%d", result, store.Len())
			}
			reply := strings.Join(rec.posted[tt.issue.Number], "\n")
			for _, want := range tt.want {
				if !strings.Contains(reply, want) {
					t.Fatalf("reply missing %q:\n%s", want, reply)
				}
			}
			if tt.notWant != "" && strings.Contains(reply, tt.notWant) {
				t.Fatalf("reply should not contain %q:\n%s", tt.notWant, reply)
			}
		})
	}
}

// hivecommons/hive#13309, seen on Danathar/akmods#158: the supersession
// sweep put needs-human on a hive-authored PR, the adjudicator ruled
// DE-ESCALATE and handed off (reviewer-handoff), and no /hive command could
// lift the hive's own label. A trusted merger's `/hive approve` now lifts a
// needs-human Hive added and applies the hand-off transition; a person's
// needs-human, or one the timeline cannot attribute, stays untouched.
func TestSweepIssueUnparkCommandsPRApproveReleasesHiveNeedsHuman(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	tests := []struct {
		name        string
		author      string
		labels      []string
		timeline    []unparkWireTimelineEvent
		wantAdded   []string
		wantRemoved []string
		want        []string
	}{
		{
			name:        "hive-added needs-human lifts with the hand-off transition",
			author:      "hive[bot]",
			labels:      []string{PRNeedsDecisionStageLabel, "author/hive", "needs-human", "reviewer-handoff"},
			timeline:    []unparkWireTimelineEvent{labeledAt(1, "hive[bot]", "needs-human", base)},
			wantAdded:   []string{"reviewer-passed"},
			wantRemoved: []string{"reviewer-handoff", "needs-human"},
			want:        []string{"`needs-human` cleared: Hive added it", "`reviewer-passed` applied", "`reviewer-handoff` and `needs-human` removed", "No `needs-human` label still blocks this PR", "green CI and soak"},
		},
		{
			name:        "reviewer-passed already present is not re-added",
			author:      "hive[bot]",
			labels:      []string{PRNeedsDecisionStageLabel, "author/hive", "needs-human", "reviewer-passed"},
			timeline:    []unparkWireTimelineEvent{labeledAt(1, "hive[bot]", "needs-human", base)},
			wantRemoved: []string{"needs-human"},
			want:        []string{"`needs-human` cleared", "`needs-human` removed"},
		},
		{
			name:        "a person's needs-human lifts and the reply names them (docs#419)",
			author:      "hive[bot]",
			labels:      []string{PRNeedsDecisionStageLabel, "author/hive", "needs-human", "reviewer-handoff"},
			timeline:    []unparkWireTimelineEvent{labeledAt(1, "hive[bot]", "needs-human", base), labeledAt(2, "owner", "needs-human", base.Add(time.Minute))},
			wantAdded:   []string{"reviewer-passed"},
			wantRemoved: []string{"reviewer-handoff", "needs-human"},
			want:        []string{"`needs-human` cleared (added by @owner)", "human input it waited for", "`reviewer-passed` applied", "No `needs-human` label still blocks this PR"},
		},
		{
			name:        "an unattributed needs-human lifts",
			author:      "hive[bot]",
			labels:      []string{PRNeedsDecisionStageLabel, "author/hive", "needs-human"},
			wantAdded:   []string{"reviewer-passed"},
			wantRemoved: []string{"needs-human"},
			want:        []string{"`needs-human` cleared: Hive added it", "No `needs-human` label still blocks this PR"},
		},
		{
			name:     "a PR the hive did not open keeps needs-human",
			author:   "alice",
			labels:   []string{PRNeedsDecisionStageLabel, "needs-human"},
			timeline: []unparkWireTimelineEvent{labeledAt(1, "hive[bot]", "needs-human", base)},
			want:     []string{"`needs-human` still blocks this PR: `/hive approve` lifts it only on a PR the hive opened"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issue := parkedPR(158, tt.author, tt.labels, humanComment(1, "clubanderson", "/hive approve"))
			c, rec := newUnparkPRClient(t, []unparkWireIssue{issue}, map[string]string{"clubanderson": "admin"})
			rec.timelines = map[int][]unparkWireTimelineEvent{158: tt.timeline}
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if result.Replies != 1 || len(result.PRDecisions) != 0 || store.Len() != 0 {
				t.Fatalf("result = %+v store=%d", result, store.Len())
			}
			if strings.Join(rec.added[158], ",") != strings.Join(tt.wantAdded, ",") {
				t.Fatalf("added = %v, want %v", rec.added[158], tt.wantAdded)
			}
			if strings.Join(rec.removed[158], ",") != strings.Join(tt.wantRemoved, ",") {
				t.Fatalf("removed = %v, want %v", rec.removed[158], tt.wantRemoved)
			}
			reply := strings.Join(rec.posted[158], "\n")
			for _, want := range append(tt.want, "releases that hold on head `e653b6d`") {
				if !strings.Contains(reply, want) {
					t.Fatalf("reply missing %q:\n%s", want, reply)
				}
			}
		})
	}
}

// An untrusted commenter's `/hive approve` never touches a PR's labels, even
// a needs-human Hive added.
func TestSweepIssueUnparkCommandsPRApproveUntrustedLeavesNeedsHuman(t *testing.T) {
	issue := parkedPR(158, "hive[bot]", []string{PRNeedsDecisionStageLabel, "author/hive", "needs-human"}, humanComment(1, "stranger", "/hive approve"))
	c, rec := newUnparkPRClient(t, []unparkWireIssue{issue}, map[string]string{"stranger": "write"})
	rec.timelines = map[int][]unparkWireTimelineEvent{158: {labeledAt(1, "hive[bot]", "needs-human", time.Now().Add(-time.Hour))}}
	if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: review.NewHumanChangeRequests(""), TrustedMerger: trustedMergerSet("clubanderson")}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(rec.added[158]) != 0 || len(rec.removed[158]) != 0 || len(rec.posted[158]) != 0 {
		t.Fatalf("untrusted approve acted: added %v removed %v posted %v", rec.added[158], rec.removed[158], rec.posted[158])
	}
}

func TestSweepIssueUnparkCommandsDecisionOnHivePRWithoutStoreIsSkippedLoudly(t *testing.T) {
	issues := []unparkWireIssue{hiveParkedPR(humanComment(4242, "clubanderson", "/hive decision "+liveDecisionText))}
	c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{TrustedMerger: trustedMergerSet("clubanderson")})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	// No store: the sweep must not claim the fix is coming.
	if result.Skipped != 1 || len(result.PRDecisions) != 0 || len(rec.posted[liveDecisionPR]) != 0 {
		t.Fatalf("result = %+v posted=%v", result, rec.posted[liveDecisionPR])
	}
}

// hivecommons/hive#14822 regression: a `/hive decision …` the hive itself
// posted as the owner's delegate (the delegated-decision marker) is never
// read as a maintainer's change request, even when it lands under a human
// trusted merger's login (the dashboard posts through the operator's
// token). Reading it as one made the delegate's decision block the PR it
// meant to advance (`contributor-lane:changes-requested` every sweep).
func TestSweepIssueUnparkCommandsIgnoresHiveSelfDecision(t *testing.T) {
	body := delegatedecision.CommentBody(delegatedecision.Decision{
		Verdict: delegatedecision.VerdictAdoptSupersede, Rule: "contributor-offline",
		Text: "supersede now: adopt #12968 in supersede mode", Rationale: "offline",
	}, "hive-a", "clubanderson")
	if !strings.HasPrefix(body, "/hive decision ") {
		t.Fatalf("fixture must look like a maintainer decision: %q", body)
	}
	issues := []unparkWireIssue{hiveParkedPR(humanComment(4300, "clubanderson", body))}
	c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	store := review.NewHumanChangeRequests("")
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("clubanderson"),
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.PRDecisions) != 0 || store.Len() != 0 || len(rec.posted[liveDecisionPR]) != 0 || len(prDecisionFacts(t, c)) != 0 {
		t.Fatalf("hive's own decision was read as a change request: %+v store=%d posted=%v", result, store.Len(), rec.posted[liveDecisionPR])
	}

	// The reconcile path (reply present, store empty after a restart) must
	// not rebuild a change request from it either.
	reply := unparkReplyMarkerPrefix + "4300 -->\n" + renderPRDecisionRecordedReply("clubanderson", liveDecisionHead)
	issues[0].Comments = append(issues[0].Comments, unparkWireComment{ID: 9300, Body: reply, User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()})
	c2, _ := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	store2 := review.NewHumanChangeRequests("")
	if _, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store2, TrustedMerger: trustedMergerSet("clubanderson")}); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if store2.Len() != 0 {
		t.Fatalf("reconcile rebuilt a change request from the hive's own decision: %+v", store2)
	}
	// A real maintainer decision on the same thread is still honoured.
	issues[0].Comments = append(issues[0].Comments, humanComment(4301, "clubanderson", "/hive decision "+liveDecisionText))
	c3, _ := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	store3 := review.NewHumanChangeRequests("")
	result3, err := c3.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store3, TrustedMerger: trustedMergerSet("clubanderson")})
	if err != nil {
		t.Fatalf("third sweep: %v", err)
	}
	if len(result3.PRDecisions) != 1 || result3.PRDecisions[0].Decision != liveDecisionText {
		t.Fatalf("real maintainer decision not recorded: %+v", result3)
	}
}

func TestDecisionApprovalReleasesFixingWithoutNewHead(t *testing.T) {
	issue := parkedPR(liveDecisionPR, "hive[bot]", []string{"stage/070-fixing", "author/hive"}, humanComment(4243, "clubanderson", "/hive decision approve — the body change is applied"))
	c, _ := newUnparkPRClient(t, []unparkWireIssue{issue}, map[string]string{"clubanderson": "admin"})
	store := review.NewHumanChangeRequests("")
	if err := store.Record(review.HumanChangeRequest{Repo: "org/repo", Number: liveDecisionPR, HeadSHA: liveDecisionHead, Source: review.HumanChangeRequestSourceDecision, SourceID: 4242, Actor: "clubanderson", Body: "change the PR body"}); err != nil {
		t.Fatal(err)
	}
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")})
	if err != nil || len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != "approve" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if review.HumanChangeRequestFor(store, "org/repo", liveDecisionPR, liveDecisionHead) != nil {
		t.Fatal("standing change request still schedules a fix")
	}
	facts := prDecisionFacts(t, c)
	if len(facts) != 1 || facts[0].Instruction || facts[0].Head != liveDecisionHead {
		t.Fatalf("stage facts=%+v", facts)
	}
}

// hivecommons/hive#22855: a maintainer's free-text `/hive decision` on a
// hive-authored PR is recorded as changes requested for the head and moves
// it to fixing; the same maintainer's `/hive decision approve` on that same
// head a minute later is their latest answer. It must be read (the earlier,
// answered decision is no one-per-head lock), recorded as the head's newest
// decision, and leave no fix kick for the head.
func TestSweepIssueUnparkCommandsLaterApproveReplacesFreeTextDecisionOnSameHead(t *testing.T) {
	const freeText = "/hive decision Accept as is: keep the caller while it stays preview-only."
	first := humanComment(4242, "clubanderson", freeText)
	issues := []unparkWireIssue{hiveParkedPR(first)}
	c, rec := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})
	store := review.NewHumanChangeRequests("")
	opts := IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("clubanderson")}
	if _, err := c.SweepIssueUnparkCommands(context.Background(), opts); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if req := review.HumanChangeRequestFor(store, "org/repo", liveDecisionPR, liveDecisionHead); req == nil || req.SourceID != 4242 {
		t.Fatalf("free-text decision not recorded as changes requested: %+v", req)
	}
	if len(rec.posted[liveDecisionPR]) != 1 {
		t.Fatalf("posted = %v, want one reply", rec.posted[liveDecisionPR])
	}
	reply := unparkWireComment{ID: 9001, Body: rec.posted[liveDecisionPR][0], User: wireUser{Login: "hive[bot]"}, CreatedAt: unparkNow(), UpdatedAt: unparkNow()}

	// The decision moved the PR to fixing; the same maintainer approves the
	// same head.
	fixing := parkedPR(liveDecisionPR, "hive[bot]", []string{"stage/070-fixing", "author/hive"}, first, reply,
		humanComment(4243, "clubanderson", "/hive decision approve\n\nCorrection: approval of this head as it stands. No new commit is needed."))
	c2, rec2 := newUnparkPRClient(t, []unparkWireIssue{fixing}, map[string]string{"clubanderson": "admin"})
	result, err := c2.SweepIssueUnparkCommands(context.Background(), opts)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != string(prDecisionApprove) || result.PRDecisions[0].HeadSHA != liveDecisionHead {
		t.Fatalf("decisions = %+v, want the approval recorded for the same head", result.PRDecisions)
	}
	if len(rec2.posted[liveDecisionPR]) != 1 || !strings.Contains(rec2.posted[liveDecisionPR][0], prDecisionHeadMarkerLine(liveDecisionHead, prDecisionApprove)) {
		t.Fatalf("posted = %v, want one approval reply for the head", rec2.posted[liveDecisionPR])
	}
	if review.HumanChangeRequestFor(store, "org/repo", liveDecisionPR, liveDecisionHead) != nil {
		t.Fatal("the earlier free-text decision still stands as a change request for the head")
	}
	if a := review.HumanApprovalFor(store, "org/repo", liveDecisionPR, liveDecisionHead); a == nil || a.SourceID != 4243 || a.Actor != "clubanderson" {
		t.Fatalf("approval not the head's newest decision: %+v", a)
	}
	facts := prDecisionFacts(t, c2)
	if len(facts) != 1 || facts[0].Instruction || facts[0].Head != liveDecisionHead {
		t.Fatalf("stage facts = %+v, want one approval fact for the head", facts)
	}
	pr := review.PullRequest{Repo: "org/repo", Number: liveDecisionPR, Author: "hive[bot]", HeadSHA: liveDecisionHead, Labels: []string{"stage/070-fixing", "author/hive"}}
	pr.HumanChangeRequest = review.HumanChangeRequestFor(store, pr.Repo, pr.Number, pr.HeadSHA)
	plan := review.PlanDispatch([]review.PullRequest{pr}, review.Artifact{}, review.DispatchState{}, review.DispatchOptions{
		RequireApproval: true, FanOut: true, ProjectOrg: "org",
		Agents: []review.AgentCapability{{Name: review.DefaultFixerAgent, Enabled: true, UsesKick: true, Role: "reviewer"}},
	})
	if len(plan.FixKicks) != 0 {
		t.Fatalf("fix kicks = %+v, want none after the approval", plan.FixKicks)
	}
}

func TestDecisionApprovalFirstWord(t *testing.T) {
	for _, tc := range []struct {
		text    string
		approve bool
	}{
		{"approve because the metadata fix is applied", true},
		{"APPROVED: rationale on the next line\nCI is green", true},
		{"lgtm the decision is satisfied", true},
		{"yes", true},
		{"yes.", true},
		{"approve, the body change is applied", true},
		{"lgtm; ship it", true},
		{"yes, but rename the flag to --foo first", false},
		{"do not approve this", false},
		{"approve-later", false},
		{"change the body, then approve", false},
	} {
		cmd, ok := parseUnparkCommand("/hive decision " + tc.text)
		if !ok || cmd.Approval() != tc.approve {
			t.Errorf("%q: %+v", tc.text, cmd)
		}
	}
}

// ParseTypedDecisionApproval is the typed approval the merge gates read: the
// un-park sweep's own parse and approval rule, `approve` spelled out, with
// or without a rationale, and the decision text the sweep records for it.
func TestParseTypedDecisionApproval(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
		ok   bool
	}{
		{name: "bare", body: "/hive decision approve", want: "approve", ok: true},
		{name: "reason on later lines", body: "/hive decision approve\n\nShip it.", want: "approve\n\nShip it.", ok: true},
		{name: "reason on the same line", body: "/hive decision approve The hive's review of 27c88f5b found it correct", want: "approve The hive's review of 27c88f5b found it correct", ok: true},
		{name: "reason on both", body: "/hive decision approve since CI is green\n\nMore detail.", want: "approve since CI is green\n\nMore detail.", ok: true},
		{name: "case and spacing", body: "  /HIVE   Decision   APPROVE   because  ", want: "APPROVE because", ok: true},
		{name: "trailing punctuation", body: "/hive decision approve: the pin is right", want: "approve: the pin is right", ok: true},
		{name: "blank lines first", body: "\r\n\n/hive decision approve\r\n", want: "approve", ok: true},
		{name: "approved", body: "/hive decision approved"},
		{name: "lgtm", body: "/hive decision lgtm"},
		{name: "bare yes", body: "/hive decision yes"},
		{name: "glued word", body: "/hive decision approvefoo"},
		{name: "hyphenated word", body: "/hive decision approve-later"},
		{name: "another decision", body: "/hive decision reject the workflow change"},
		{name: "an instruction", body: "/hive decision change the body, then approve"},
		{name: "no decision text", body: "/hive decision"},
		{name: "plain hive approve", body: "/hive approve"},
		{name: "quoted", body: "> /hive decision approve"},
		{name: "fenced", body: "```\n/hive decision approve\n```"},
		{name: "not on the first line", body: "Looks fine.\n/hive decision approve"},
		{name: "delegate's decision", body: "/hive decision approve the pin bump\n\nRationale: low risk.\n" + delegatedecision.Marker("h1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseTypedDecisionApproval(tc.body)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("ParseTypedDecisionApproval(%q) = (%q, %v), want (%q, %v)", tc.body, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// A changes_requested recorded from the hive's own `/hive decision` comment
// (before the self-decision guard existed) is dismissed on the next sweep;
// a reviewer's real decision and an approval are left standing
// (hivecommons/hive#14822).
func TestReconcileSelfDecisionChangeRequestsDismissesHiveOwnDecisions(t *testing.T) {
	c, _ := newUnparkPRClient(t, nil, nil)
	store := review.NewHumanChangeRequests("")
	self := review.HumanChangeRequest{Repo: "org/repo", Number: 14822, HeadSHA: liveDecisionHead, Source: review.HumanChangeRequestSourceDecision, SourceID: 1,
		Actor: "clubanderson", Body: delegatedecision.MarkerPrefix + " rule=contributor-offline -->\n/hive decision supersede now", Kind: review.HumanChangeRequestKindChanges}
	byBot := review.HumanChangeRequest{Repo: "org/repo", Number: 2, HeadSHA: "aaaa", Source: review.HumanChangeRequestSourceDecision, SourceID: 2, Actor: "hive[bot]", Body: "/hive decision rework", Kind: review.HumanChangeRequestKindChanges}
	human := review.HumanChangeRequest{Repo: "org/repo", Number: 3, HeadSHA: "bbbb", Source: review.HumanChangeRequestSourceDecision, SourceID: 3, Actor: "clubanderson", Body: "/hive decision split the PR", Kind: review.HumanChangeRequestKindChanges}
	reviewReq := review.HumanChangeRequest{Repo: "org/repo", Number: 4, HeadSHA: "cccc", Source: review.HumanChangeRequestSourceReview, SourceID: 4, Actor: "hive[bot]", Body: delegatedecision.MarkerPrefix + " -->", Kind: review.HumanChangeRequestKindChanges}
	approve := review.HumanChangeRequest{Repo: "org/repo", Number: 5, HeadSHA: "dddd", Source: review.HumanChangeRequestSourceDecision, SourceID: 5, Actor: "hive[bot]", Body: "/hive approve", Kind: review.HumanChangeRequestKindApprove}
	for _, r := range []review.HumanChangeRequest{self, byBot, human, reviewReq, approve} {
		if err := store.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	removed := c.ReconcileSelfDecisionChangeRequests(store)
	if len(removed) != 2 {
		t.Fatalf("removed %d, want 2: %+v", len(removed), removed)
	}
	if _, ok := store.For("org/repo", 14822, liveDecisionHead); ok {
		t.Fatal("self-inflicted decision still recorded")
	}
	if _, ok := store.For("org/repo", 2, "aaaa"); ok {
		t.Fatal("hive-login decision still recorded")
	}
	for _, keep := range []review.HumanChangeRequest{human, reviewReq, approve} {
		if _, ok := store.For(keep.Repo, keep.Number, keep.HeadSHA); !ok {
			t.Fatalf("%s#%d dismissed, want kept", keep.Repo, keep.Number)
		}
	}
	// Idempotent: the second pass finds nothing.
	if again := c.ReconcileSelfDecisionChangeRequests(store); len(again) != 0 {
		t.Fatalf("second pass removed %+v", again)
	}
	if got := c.ReconcileSelfDecisionChangeRequests(reviewOnlyStore{inner: store}); got != nil {
		t.Fatalf("store without Dismiss: %+v", got)
	}
}

// reviewOnlyStore hides Dismiss.
type reviewOnlyStore struct{ inner *review.HumanChangeRequests }

func (s reviewOnlyStore) Record(r review.HumanChangeRequest) error { return s.inner.Record(r) }
func (s reviewOnlyStore) For(repo string, n int, head string) (review.HumanChangeRequest, bool) {
	return s.inner.For(repo, n, head)
}
func (s reviewOnlyStore) NewestByPerson(repo string, n int) (review.HumanChangeRequest, bool) {
	return s.inner.NewestByPerson(repo, n)
}
func (s reviewOnlyStore) Forget(repo string, n int, source string, sourceID int64) error {
	return s.inner.Forget(repo, n, source, sourceID)
}

// projectbluefin/utah-packages#1309, comment path: `/hive decision <text>`
// on a clanker's PR the hive adopted in place is recorded and routed like
// one on the hive's own PR (the hive pushes that branch), with the
// adopted-fixer reply and the adoption kept in the stage fact. The review
// planner then kicks the hive's fixer with the text only while the PR
// wears 074: at 072 the fix gate reads a person-login author's branch and
// withholds the push, which is why the decision must not hand it back. A
// clanker PR the hive did not adopt goes back to its author's own hive, as
// "Send back with a note" on the dashboard does (hivecommons/hive#28341).
func TestSweepIssueUnparkCommandsDecisionOnAdoptedPRRoutesHiveFixer(t *testing.T) {
	const number = 1309
	adoptInPlace(t, number, liveDecisionHead)
	issues := []unparkWireIssue{adoptedClankerPR(number, humanComment(4343, "maintainer", "/hive decision make CI green"))}
	c, rec := newUnparkPRClient(t, issues, map[string]string{"maintainer": "admin"})
	store := review.NewHumanChangeRequests("")

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maintainer")})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.PRDecisions) != 1 || result.PRDecisions[0].Decision != "make CI green" {
		t.Fatalf("result = %+v, want one PR decision", result)
	}
	req, ok := store.For("org/repo", number, liveDecisionHead)
	if !ok || req.Body != "make CI green" || req.SourceID != 4343 || req.IsApproval() {
		t.Fatalf("recorded request = %+v, %v", req, ok)
	}
	reply := strings.Join(rec.posted[number], "\n")
	for _, want := range []string{unparkReplyMarkerPrefix + "4343 -->", "Direction recorded by @maintainer", "hive's own fixer", "> make CI green"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply missing %q:\n%s", want, reply)
		}
	}
	if strings.Contains(reply, "@clankerdev") || strings.Contains(reply, "did not open this PR") {
		t.Fatalf("reply names the contributor or refuses:\n%s", reply)
	}
	facts := prDecisionFacts(t, c)
	if len(facts) != 1 || facts[0] != (stageengine.PRDecisionFact{Head: liveDecisionHead, By: "maintainer", Instruction: true, AdoptedInPlace: true}) {
		t.Fatalf("stage facts = %+v, want one in-place-adopted PRDecided", facts)
	}

	plan := func(stage string) review.DispatchPlan {
		pr := review.PullRequest{Repo: "org/repo", Number: number, Author: "clankerdev", HeadSHA: liveDecisionHead, Labels: []string{stage, "author/clanker"}}
		pr.HumanChangeRequest = review.HumanChangeRequestFor(store, pr.Repo, pr.Number, pr.HeadSHA)
		return review.PlanDispatch([]review.PullRequest{pr}, review.Artifact{}, review.DispatchState{}, review.DispatchOptions{
			RequireApproval: true, FanOut: true, ProjectOrg: "org",
			Agents: []review.AgentCapability{{Name: review.DefaultFixerAgent, Enabled: true, UsesKick: true, Role: "reviewer"}},
		})
	}
	if p := plan(stagelabels.AdoptedByHive.Label()); len(p.FixKicks) != 1 || !strings.Contains(p.FixKicks[0].Message, "> make CI green") {
		t.Fatalf("at 074: fix kicks = %+v, want one kick quoting the decision", p.FixKicks)
	}
	if p := plan(stagelabels.ReturnedToContributor.Label()); len(p.FixKicks) != 0 {
		t.Fatalf("at 072: fix kicks = %+v, want the push withheld", p.FixKicks)
	}

	// The same comment on a clanker PR the hive did not adopt: recorded, and
	// returned to the contributor instead of the hive's fixer.
	stagelabels.Shared().Forget(stagelabels.Key("org/repo", number))
	c2, rec2 := newUnparkPRClient(t, issues, map[string]string{"maintainer": "admin"})
	store2 := review.NewHumanChangeRequests("")
	result2, err := c2.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store2, TrustedMerger: trustedMergerSet("maintainer")})
	if err != nil {
		t.Fatalf("un-adopted sweep: %v", err)
	}
	facts2, reply2 := prDecisionFacts(t, c2), strings.Join(rec2.posted[number], "\n")
	if len(result2.PRDecisions) != 1 || result2.PRDecisions[0].ToContributor != "clankerdev" || store2.Len() != 1 || len(facts2) != 1 || facts2[0].AdoptedInPlace || !facts2[0].Instruction ||
		!strings.Contains(reply2, "clankerdev's hive") || strings.Contains(reply2, "hive's own fixer") {
		t.Fatalf("un-adopted clanker PR: result = %+v posted = %v", result2, rec2.posted[number])
	}
}

// The help reply on a contributor's PR the hive adopted in place and owns
// says the hive's fixer takes `/hive decision`, instead of "the hive does
// not push to a PR it did not open". Once the hive no longer owns the
// branch (here: the record is gone), the reply is today's again.
func TestSweepIssueUnparkCommandsHelpOnAdoptedPR(t *testing.T) {
	const number = 1309
	adoptInPlace(t, number, liveDecisionHead)
	issues := []unparkWireIssue{adoptedClankerPR(number, humanComment(4444, "maintainer", "/hive help"))}
	sweep := func() string {
		t.Helper()
		c, rec := newUnparkPRClient(t, issues, map[string]string{"maintainer": "admin"})
		if _, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: review.NewHumanChangeRequests(""), TrustedMerger: trustedMergerSet("maintainer")}); err != nil {
			t.Fatalf("sweep: %v", err)
		}
		return strings.Join(rec.posted[number], "\n")
	}
	reply := sweep()
	if !strings.Contains(reply, "The hive adopted this PR in place and pushes its branch") || !strings.Contains(reply, "hive's own fixer pushes the change") {
		t.Fatalf("adopted help reply:\n%s", reply)
	}
	for _, bad := range []string{"does not push to a PR it did not open", "@clankerdev", "\u2014", "\u2013"} {
		if strings.Contains(reply, bad) {
			t.Fatalf("adopted help reply carries %q:\n%s", bad, reply)
		}
	}
	if got := renderPRHelpReplyFor(false, false, liveDecisionHead); got != renderPRHelpReply(false, liveDecisionHead) || !strings.Contains(got, "does not push to a PR it did not open") {
		t.Fatalf("un-adopted help reply changed:\n%s", got)
	}

	stagelabels.Shared().Forget(stagelabels.Key("org/repo", number))
	if reply := sweep(); !strings.Contains(reply, "does not push to a PR it did not open") || strings.Contains(reply, "adopted this PR") {
		t.Fatalf("un-owned help reply:\n%s", reply)
	}
}

// `needs-human` on a PR the hive adopted in place comes off with the
// direction, so the hive's fixer gets it like on any PR the hive owns
// (hivecommons/hive#26560).
func TestSweepIssueUnparkCommandsDecisionOnAdoptedPRWithNeedsHumanRoutesHiveFixer(t *testing.T) {
	const number = 1309
	adoptInPlace(t, number, liveDecisionHead)
	pr := adoptedClankerPR(number, humanComment(4545, "maintainer", "/hive decision make CI green"))
	pr.Labels = append(pr.Labels, wireLabel{Name: issueNeedsHumanLabel})
	c, rec := newUnparkPRClient(t, []unparkWireIssue{pr}, map[string]string{"maintainer": "admin"})
	store := review.NewHumanChangeRequests("")
	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maintainer")})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reply := strings.Join(rec.posted[number], "\n")
	if len(result.PRDecisions) != 1 || store.Len() != 1 || len(prDecisionFacts(t, c)) != 1 || !strings.Contains(reply, "hive's own fixer") {
		t.Fatalf("needs-human adopted PR: result = %+v reply = %q", result, reply)
	}
	if !slices.Contains(rec.removed[number], issueNeedsHumanLabel) {
		t.Fatalf("needs-human stayed on: removed %v", rec.removed[number])
	}
}

// The decision hint added for issues (#19155) must not reach the PR sweep: on
// a PR a newer one-letter reply such as `B` would become the newest candidate
// and hide an older valid `/hive decision` (review on #19168).
func TestSweepIssueUnparkCommandsPRBareLetterDoesNotHideDecision(t *testing.T) {
	issues := []unparkWireIssue{hiveParkedPR(
		humanComment(4242, "clubanderson", "/hive decision "+liveDecisionText),
		humanComment(4243, "clubanderson", "B"),
	)}
	c, _ := newUnparkPRClient(t, issues, map[string]string{"clubanderson": "admin"})

	result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: review.NewHumanChangeRequests(""),
		TrustedMerger:       trustedMergerSet("clubanderson"),
	})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(result.PRDecisions) != 1 || result.PRDecisions[0].Decision != liveDecisionText {
		t.Fatalf("result = %+v, want the older /hive decision recorded despite the newer bare letter", result)
	}
}

// Prose assent (`approved`, `lgtm`, ...) only earns a hint on the issue
// sweep. On a PR a newer comment that merely says "approved" in prose must
// not become the newest candidate and hide an older valid
// `/hive decision approve`: the live case was a maintainer's approval of a
// contributor PR parked at 085 on a `requires_human` verdict with a security
// finding and no question, followed one second later by the same
// maintainer's sentinel note whose first line said "approved". The sweep
// recorded nothing and said nothing.
func TestSweepIssueUnparkCommandsPRProseAssentDoesNotHideDecision(t *testing.T) {
	const number = 2077
	approval := humanComment(5150, "maint1", "/hive decision approve\n\nmaint1: yes, the new job may hold `actions: write`.\n\n- It runs only on push to main.")
	later := time.Now().UTC().Add(time.Second).Format(time.RFC3339)
	tests := []struct {
		name  string
		prose unparkWireComment
	}{
		{
			name:  "same maintainer's sentinel note",
			prose: humanComment(5151, "maint1", "Sentinel reviewed (maint1): the escalation is the new job's `actions: write`, which maint1 approved in the decision above. Clearing the label."),
		},
		{
			name:  "contributor without write",
			prose: humanComment(5151, "contrib1", "Thanks, maint1 has already approved this head, so I am leaving the optional hardening for later."),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stagelabels.Shared().Forget(stagelabels.Key("org/repo", number))
			prose := tt.prose
			prose.CreatedAt, prose.UpdatedAt = later, later
			issues := []unparkWireIssue{parkedPR(number, "contrib1", []string{PRNeedsDecisionStageLabel, "author/clanker"}, approval, prose)}
			c, rec := newUnparkPRClient(t, issues, map[string]string{"maint1": "admin", "contrib1": "read"})
			store := review.NewHumanChangeRequests("")
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
				HumanChangeRequests: store,
				TrustedMerger:       trustedMergerSet("maint1"),
				// The verdict is requires_human with a finding but no
				// question; the PR is read because it is at 085.
				PRDecisionAsked: func(string, int) (string, time.Time, bool) { return "", time.Time{}, false },
			})
			if err != nil {
				t.Fatalf("sweep: %v", err)
			}
			if len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != string(prDecisionApprove) || result.PRDecisions[0].HeadSHA != liveDecisionHead {
				t.Fatalf("result = %+v, want the older /hive decision approve recorded despite the newer prose", result)
			}
			req, ok := review.DecisionAnswerFor(store, "org/repo", number, liveDecisionHead)
			if !ok || !req.IsApproval() || req.Actor != "maint1" || req.SourceID != 5150 {
				t.Fatalf("recorded = %+v, %v; want maint1's approval from comment 5150", req, ok)
			}
			posted := rec.posted[number]
			if len(posted) != 1 || !strings.Contains(posted[0], "Approval recorded by \x40maint1") || !strings.Contains(posted[0], unparkReplyMarkerPrefix+"5150 -->") {
				t.Fatalf("posted = %v, want one approval acknowledgement answering comment 5150", posted)
			}
		})
	}
}

// A PR admitted by its 085 label reads the whole command window, so a
// `/hive decision` there may predate the head it would be recorded for: a
// maintainer approves head A, the contributor pushes head B, and the old
// command must not approve B, which nobody saw. It binds only to a head the
// hive had already seen when the command was posted (SetHeadFirstSeen),
// never by the head commit's date, which the pusher writes
// (GIT_COMMITTER_DATE). An older command gets one reply asking for it again.
// The real record (automerge.SightHead) fills a missing sighting with the
// sweep's clock, so in production such a head gets that same reply; only a
// hook that returns no sighting (a fake record here) or no record wired at
// all leaves nothing recorded and nothing posted.
func TestSweepIssueUnparkCommandsPRDecisionBindsOnlyToAHeadSeenBefore(t *testing.T) {
	const number = 2078
	posted := time.Now().UTC().Add(-2 * time.Hour)
	approval := humanComment(6100, "maint1", "/hive decision approve\n\nmaint1: the new job may hold `actions: write`.")
	approval.CreatedAt = posted.Format(time.RFC3339)
	approval.UpdatedAt = approval.CreatedAt
	sweep := func(t *testing.T, seen func(string, int, string, time.Time) time.Time, passes int) (*unparkServer, *review.HumanChangeRequests, []*IssueUnparkSweepResult) {
		t.Helper()
		stagelabels.Shared().Forget(stagelabels.Key("org/repo", number))
		issues := []unparkWireIssue{parkedPR(number, "contrib1", []string{PRNeedsDecisionStageLabel, "author/clanker"}, approval)}
		c, rec := newUnparkPRClient(t, issues, map[string]string{"maint1": "admin"})
		rec.postAuthor = "hive[bot]"
		c.SetHeadFirstSeen(seen)
		store := review.NewHumanChangeRequests("")
		var results []*IssueUnparkSweepResult
		for i := 0; i < passes; i++ {
			result, err := c.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maint1")})
			if err != nil {
				t.Fatalf("sweep %d: %v", i+1, err)
			}
			results = append(results, result)
		}
		return rec, store, results
	}
	staleReply := func(t *testing.T, rec *unparkServer) {
		t.Helper()
		got := rec.posted[number]
		if len(got) != 1 || !strings.Contains(got[0], unparkReplyMarkerPrefix+"6100 -->") || !strings.Contains(got[0], "posted before the hive first saw this PR's head `e653b6d`") || !strings.Contains(got[0], "post it again") {
			t.Fatalf("posted = %v, want one reply asking for the decision again on head e653b6d", got)
		}
		if strings.Contains(got[0], "Approval recorded by") || strings.Contains(got[0], prDecisionHeadMarker) {
			t.Fatalf("the reply reads as a recorded decision, which the restart path would re-record:\n%s", got[0])
		}
	}

	t.Run("head first seen after the command", func(t *testing.T) {
		rec, store, results := sweep(t, headFirstSeenAt(posted.Add(time.Hour)), 2)
		for i, result := range results {
			if len(result.PRDecisions) != 0 {
				t.Fatalf("pass %d recorded %+v, want nothing for a head first seen after the command", i+1, result.PRDecisions)
			}
		}
		if store.Len() != 0 {
			t.Fatalf("store holds %d records, want none", store.Len())
		}
		staleReply(t, rec)
	})

	// The reviewer's case: the pushed head carries a committer date older
	// than the approval, but the hive first saw it after the approval. The
	// sweep never reads the commit date, so the backdated head inherits
	// nothing.
	t.Run("backdated head first seen after the command", func(t *testing.T) {
		var offered time.Time
		seen := func(repo string, n int, sha string, candidate time.Time) time.Time {
			if repo != "org/repo" || n != number || sha != liveDecisionHead {
				t.Errorf("sighting asked for %s#%d at %s", repo, n, sha)
			}
			offered = candidate
			return posted.Add(time.Minute)
		}
		rec, store, results := sweep(t, seen, 1)
		if len(results[0].PRDecisions) != 0 || store.Len() != 0 {
			t.Fatalf("result = %+v store=%d, want nothing recorded", results[0], store.Len())
		}
		if offered.Before(posted) {
			t.Fatalf("candidate sighting %s predates the command at %s; it must be the sweep's own clock", offered, posted)
		}
		staleReply(t, rec)
	})

	t.Run("head first seen before the command", func(t *testing.T) {
		rec, store, results := sweep(t, headFirstSeenAt(posted.Add(-time.Hour)), 1)
		if len(results[0].PRDecisions) != 1 || results[0].PRDecisions[0].Mode != string(prDecisionApprove) {
			t.Fatalf("result = %+v, want the approval recorded", results[0])
		}
		if req, ok := review.DecisionAnswerFor(store, "org/repo", number, liveDecisionHead); !ok || !req.IsApproval() || req.SourceID != 6100 {
			t.Fatalf("recorded = %+v, %v; want maint1's approval from comment 6100", req, ok)
		}
		if got := rec.posted[number]; len(got) != 1 || !strings.Contains(got[0], "Approval recorded by \x40maint1") {
			t.Fatalf("posted = %v, want the approval acknowledgement", got)
		}
	})

	for name, seen := range map[string]func(string, int, string, time.Time) time.Time{
		"hook returns no sighting (fake record)": headFirstSeenAt(time.Time{}),
		"no record wired":                        nil,
	} {
		t.Run(name, func(t *testing.T) {
			rec, store, results := sweep(t, seen, 2)
			for i, result := range results {
				if len(result.PRDecisions) != 0 || result.Replies != 0 {
					t.Fatalf("pass %d = %+v, want nothing recorded or posted", i+1, result)
				}
			}
			if store.Len() != 0 || len(rec.posted[number]) != 0 {
				t.Fatalf("store=%d posted=%v, want silence until the head is seen", store.Len(), rec.posted[number])
			}
		})
	}
}

// headSightingRecord is a SetHeadFirstSeen record like the hive's own: a
// sighting on record wins, and a head with none takes the candidate.
type headSightingRecord struct {
	at map[string]time.Time
}

func (r *headSightingRecord) fn(_ string, _ int, sha string, candidate time.Time) time.Time {
	if at, ok := r.at[sha]; ok {
		return at
	}
	if candidate.IsZero() {
		return time.Time{}
	}
	r.at[sha] = candidate
	return candidate
}

const otherDecisionHead = "fedcba9876543210fedcba9876543210fedcba98"

// Neither the first sighting nor the question can tell a head that left
// and came back, or a base that changed under it. A head that left and came
// back always involves a force-push after it was first seen (it left by one,
// or came back by one), and GitHub stamps force-pushes and base changes on
// the PR's timeline, so the sweep reads it before recording:
//
//   - head A seen, force-pushed to B, the decision posted about B, then a
//     force-push back to A: the event names A, so the command must be newer
//     than that event;
//   - head A = B plus more seen, force-pushed to B, the decision posted
//     about B, then an ordinary fast-forward push back to A, which no event
//     records: A is treated as unsighted after the force-push, so the
//     command does not bind until it is newer than a fresh sighting;
//   - a base change at or after the command widens the diff without moving
//     the head, so the command does not bind.
func TestSweepIssueUnparkCommandsPRDecisionBranchMovedAfterTheCommand(t *testing.T) {
	const number = 2079
	posted := time.Now().UTC().Add(-2 * time.Hour)
	approval := humanComment(6200, "maint1", "/hive decision approve\n\nmaint1: the new job may hold `actions: write`.")
	approval.CreatedAt = posted.Format(time.RFC3339)
	approval.UpdatedAt = approval.CreatedAt
	forcePushed := func(at time.Time, commit string) unparkWireTimelineEvent {
		return unparkWireTimelineEvent{ID: 1, Event: "head_ref_force_pushed", Actor: wireUser{Login: "contrib1"}, CreatedAt: at.Format(time.RFC3339), CommitID: commit}
	}
	baseChanged := func(at time.Time) unparkWireTimelineEvent {
		return unparkWireTimelineEvent{ID: 2, Event: "base_ref_changed", Actor: wireUser{Login: "contrib1"}, CreatedAt: at.Format(time.RFC3339)}
	}
	type fixture struct {
		labels         []string
		asked          *askedVerdicts
		timeline       []unparkWireTimelineEvent
		timelineStatus int
		sightings      map[string]time.Time
	}
	sweep := func(t *testing.T, f fixture, passes int) (*unparkServer, *review.HumanChangeRequests, []*IssueUnparkSweepResult) {
		t.Helper()
		stagelabels.Shared().Forget(stagelabels.Key("org/repo", number))
		labels := f.labels
		if labels == nil {
			labels = []string{PRNeedsDecisionStageLabel, "author/clanker"}
		}
		issues := []unparkWireIssue{parkedPR(number, "contrib1", labels, approval)}
		c, rec := newUnparkPRClient(t, issues, map[string]string{"maint1": "admin"})
		rec.postAuthor = "hive[bot]"
		rec.timelines = map[int][]unparkWireTimelineEvent{number: f.timeline}
		rec.timelineStatus = f.timelineStatus
		sightings := &headSightingRecord{at: map[string]time.Time{liveDecisionHead: posted.Add(-3 * time.Hour)}}
		for k, v := range f.sightings {
			sightings.at[k] = v
		}
		c.SetHeadFirstSeen(sightings.fn)
		store := review.NewHumanChangeRequests("")
		opts := IssueUnparkSweepOptions{HumanChangeRequests: store, TrustedMerger: trustedMergerSet("maint1")}
		if f.asked != nil {
			opts.PRDecisionAsked = f.asked.fn
		}
		var results []*IssueUnparkSweepResult
		for i := 0; i < passes; i++ {
			result, err := c.SweepIssueUnparkCommands(context.Background(), opts)
			if err != nil {
				t.Fatalf("sweep %d: %v", i+1, err)
			}
			results = append(results, result)
		}
		return rec, store, results
	}
	recorded := func(t *testing.T, rec *unparkServer, store *review.HumanChangeRequests, result *IssueUnparkSweepResult) {
		t.Helper()
		if len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != string(prDecisionApprove) {
			t.Fatalf("result = %+v, want the approval recorded", result)
		}
		if req, ok := review.DecisionAnswerFor(store, "org/repo", number, liveDecisionHead); !ok || !req.IsApproval() || req.SourceID != 6200 {
			t.Fatalf("recorded = %+v, %v; want maint1's approval from comment 6200", req, ok)
		}
		if got := rec.posted[number]; len(got) != 1 || !strings.Contains(got[0], "Approval recorded by \x40maint1") {
			t.Fatalf("posted = %v, want the approval acknowledgement", got)
		}
	}
	notRecorded := func(t *testing.T, rec *unparkServer, store *review.HumanChangeRequests, results []*IssueUnparkSweepResult, want string) {
		t.Helper()
		for i, result := range results {
			if len(result.PRDecisions) != 0 {
				t.Fatalf("pass %d recorded %+v, want nothing", i+1, result.PRDecisions)
			}
		}
		if store.Len() != 0 {
			t.Fatalf("store holds %d records, want none", store.Len())
		}
		got := rec.posted[number]
		if len(got) != 1 || !strings.Contains(got[0], unparkReplyMarkerPrefix+"6200 -->") || !strings.Contains(got[0], want) || !strings.Contains(got[0], "head `e653b6d`") || !strings.Contains(got[0], "post it again") {
			t.Fatalf("posted = %v, want one reply over %d passes saying %q and asking for the decision again on head e653b6d", got, len(results), want)
		}
		if strings.Contains(got[0], "Approval recorded by") || strings.Contains(got[0], prDecisionHeadMarker) {
			t.Fatalf("the reply reads as a recorded decision, which the restart path would re-record:\n%s", got[0])
		}
	}
	const forcePushedReply = "may not be the head you decided on"

	t.Run("force-pushed back to a head seen before the command", func(t *testing.T) {
		rec, store, results := sweep(t, fixture{timeline: []unparkWireTimelineEvent{forcePushed(posted.Add(30*time.Minute), liveDecisionHead)}}, 2)
		notRecorded(t, rec, store, results, forcePushedReply)
	})

	t.Run("force-pushed in the same second as the command", func(t *testing.T) {
		rec, store, results := sweep(t, fixture{timeline: []unparkWireTimelineEvent{forcePushed(posted, liveDecisionHead)}}, 1)
		notRecorded(t, rec, store, results, forcePushedReply)
	})

	// The reviewer's bypass: A (B plus more) seen, force-pushed to B, the
	// decision posted about B, then a plain fast-forward push back to A.
	// The latest force-push names B and predates the command.
	t.Run("fast-forwarded back to a head seen before a force-push", func(t *testing.T) {
		rec, store, results := sweep(t, fixture{timeline: []unparkWireTimelineEvent{forcePushed(posted.Add(-30*time.Minute), otherDecisionHead)}}, 2)
		notRecorded(t, rec, store, results, forcePushedReply)
	})

	t.Run("reposted after the fresh sighting past a force-push", func(t *testing.T) {
		pushed := posted.Add(-30 * time.Minute)
		key := liveDecisionHead + "\x40" + pushed.Format(time.RFC3339)
		rec, store, results := sweep(t, fixture{
			timeline:  []unparkWireTimelineEvent{forcePushed(pushed, otherDecisionHead)},
			sightings: map[string]time.Time{key: posted.Add(-10 * time.Minute)},
		}, 1)
		recorded(t, rec, store, results[0])
	})

	t.Run("force-pushed to the head before the command", func(t *testing.T) {
		rec, store, results := sweep(t, fixture{timeline: []unparkWireTimelineEvent{forcePushed(posted.Add(-30*time.Minute), liveDecisionHead)}}, 1)
		recorded(t, rec, store, results[0])
	})

	t.Run("force-pushed elsewhere well before the head was seen", func(t *testing.T) {
		rec, store, results := sweep(t, fixture{timeline: []unparkWireTimelineEvent{forcePushed(posted.Add(-4*time.Hour), otherDecisionHead)}}, 1)
		recorded(t, rec, store, results[0])
	})

	t.Run("no force-push on the timeline", func(t *testing.T) {
		later := labeledAt(3, "maint1", "kind/bug", posted.Add(time.Hour))
		rec, store, results := sweep(t, fixture{timeline: []unparkWireTimelineEvent{later}}, 1)
		recorded(t, rec, store, results[0])
	})

	t.Run("base changed after the command", func(t *testing.T) {
		rec, store, results := sweep(t, fixture{timeline: []unparkWireTimelineEvent{baseChanged(posted.Add(20 * time.Minute))}}, 2)
		notRecorded(t, rec, store, results, "base branch changed after this decision was posted")
	})

	t.Run("base changed before the command", func(t *testing.T) {
		rec, store, results := sweep(t, fixture{timeline: []unparkWireTimelineEvent{baseChanged(posted.Add(-20 * time.Minute))}}, 1)
		recorded(t, rec, store, results[0])
	})

	// The asked path: the question was asked on A, B pushed, the decision
	// posted while B was live, then a force-push back to A before the sweep.
	t.Run("asked path force-pushed back to the asked head", func(t *testing.T) {
		asked := newAskedVerdicts(map[int]string{number: liveDecisionHead})
		asked.at[number] = posted.Add(-time.Hour)
		rec, store, results := sweep(t, fixture{
			labels:   []string{"author/clanker"},
			asked:    asked,
			timeline: []unparkWireTimelineEvent{forcePushed(posted.Add(30*time.Minute), liveDecisionHead)},
		}, 2)
		notRecorded(t, rec, store, results, forcePushedReply)
	})

	// The question's time is when the verdict was first recorded, which can
	// be after the asked head was force-pushed away: A first seen, A
	// force-pushed to B more than the clock margin before the verdict was
	// recorded, the decision posted while B is live, then a fast-forward
	// back to A. The force-push is read against A's first sighting, the
	// earlier of the two.
	t.Run("asked path fast-forwarded back after a force-push before the question", func(t *testing.T) {
		asked := newAskedVerdicts(map[int]string{number: liveDecisionHead})
		asked.at[number] = posted.Add(-time.Hour)
		rec, store, results := sweep(t, fixture{
			labels:   []string{"author/clanker"},
			asked:    asked,
			timeline: []unparkWireTimelineEvent{forcePushed(posted.Add(-70*time.Minute), otherDecisionHead)},
		}, 2)
		notRecorded(t, rec, store, results, forcePushedReply)
	})

	t.Run("asked path with no force-push", func(t *testing.T) {
		asked := newAskedVerdicts(map[int]string{number: liveDecisionHead})
		asked.at[number] = posted.Add(-time.Hour)
		rec, store, results := sweep(t, fixture{labels: []string{"author/clanker"}, asked: asked}, 1)
		recorded(t, rec, store, results[0])
	})

	t.Run("timeline unreadable", func(t *testing.T) {
		rec, store, results := sweep(t, fixture{timelineStatus: http.StatusInternalServerError}, 2)
		for i, result := range results {
			if len(result.PRDecisions) != 0 || result.Replies != 0 || result.Skipped == 0 {
				t.Fatalf("pass %d = %+v, want nothing recorded or posted and the PR skipped", i+1, result)
			}
		}
		if rec.timelineReads == 0 {
			t.Fatal("the timeline was never read")
		}
		if store.Len() != 0 || len(rec.posted[number]) != 0 {
			t.Fatalf("store=%d posted=%v, want silence until the timeline can be read", store.Len(), rec.posted[number])
		}
	})
}

// hivecommons/hive#23273: a decision worded as "keep it as it is" is
// recorded as changes requested; the reply names the approve form so an
// owner who meant merge it as it is can say so.
func TestPRDecisionRecordedReplyNamesApproveForMergeAsIs(t *testing.T) {
	reply := renderPRDecisionRecordedReply("ann", "0123456789abcdef0123456789abcdef01234567")
	if !strings.Contains(reply, "If you meant merge it as it is, reply `/hive decision approve <reason>`") {
		t.Fatalf("reply does not name the approve form: %q", reply)
	}
}
