package github

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/stageenginetest"
)

// TestSweepSupersededOpenPRs_FreeTextApproveRecordedByUnparkSweepKeepsOpen is
// hivecommons/hive#22986: a trusted merger's `/hive decision approve <reason>`
// on a contributor PR the supersession sweep parked is recorded and
// acknowledged ("Approval recorded by @..."), but the park never lifted.
//
// hivecommons/hive#22165 (fixed by #22174) added the
// supersessionApprovedForHead read, and
// TestSweepSupersededOpenPRs_ApprovedDecisionKeepsOpen proved that read
// correct — but that test writes the approval straight into the store with
// review.NewHumanChangeRequests.Record, bypassing the comment handler. The
// real write path (tryUnparkPullRequest, exercised here through
// SweepIssueUnparkCommands) always keys a record as owner+"/"+repoName
// (hivecommons/hive, say), while the sweep's own prRepo is the bare name
// from project.repos ("hive"): looking that bare key up in a store keyed by
// the full name never finds the record. This test records the approval
// through the real path and runs the supersession sweep against the same
// store with the sweep's repo list configured the way project.repos holds
// it — bare, relative to one org — so a regression in either key's format
// shows up as a renewed escalation instead of a kept-open PR.
func TestSweepSupersededOpenPRs_FreeTextApproveRecordedByUnparkSweepKeepsOpen(t *testing.T) {
	const (
		number = 300
		head   = "da66708c0000000000000000000000000000000"
	)
	store := review.NewHumanChangeRequests("")

	// Record the approval the way the maintainer's comment really does:
	// through SweepIssueUnparkCommands, free text and all, on a PR the hive
	// did not open and did not adopt.
	issues := []unparkWireIssue{{
		Number: number,
		Title:  "fix: tunnel drain",
		Body:   "Fixes #238",
		User:   wireUser{Login: "karibhou"},
		Labels: []wireLabel{{Name: PRNeedsDecisionStageLabel}},
		Comments: []unparkWireComment{humanComment(60, "danathar",
			"/hive decision approve keep open and merge on review: the supersession flag is a false positive.")},
		PullRequest: &unparkWirePRLink{URL: "https://example.test/pulls/300"},
		HeadSHA:     head,
	}}
	ucServer, _ := newUnparkServer(t, autoCloseOrg, autoCloseRepo, issues, map[string]string{"danathar": "maintain"})
	uc := newTestClient(t, ucServer, autoCloseOrg, []string{autoCloseRepo})
	uc.SetAppBotLogin("hive[bot]")
	uc.SetStageFactSink(&stageenginetest.Recorder{})
	uc.SetHeadFirstSeen(headFirstSeenAt(time.Now().Add(-8 * 24 * time.Hour)))

	result, err := uc.SweepIssueUnparkCommands(context.Background(), IssueUnparkSweepOptions{
		HumanChangeRequests: store,
		TrustedMerger:       trustedMergerSet("danathar"),
	})
	if err != nil {
		t.Fatalf("unpark sweep: %v", err)
	}
	if len(result.PRDecisions) != 1 || result.PRDecisions[0].Mode != string(prDecisionApprove) {
		t.Fatalf("unpark sweep result = %+v, want one recorded approval", result)
	}
	fullRepo := autoCloseOrg + "/" + autoCloseRepo
	if req, ok := store.For(fullRepo, number, head); !ok || !req.IsApproval() {
		t.Fatalf("store after unpark sweep: For(%q) = %+v, %v; want danathar's approval", fullRepo, req, ok)
	}

	// Now run the supersession sweep against the same store, with its repo
	// list configured bare (project.repos holds the name without the org,
	// per ProjectConfig.Repos) exactly as the sweep sees it in production.
	closer := supersessionCloser{Repo: fullRepo, Number: 239, URL: fmt.Sprintf("https://github.com/%s/pull/239", fullRepo)}
	notice := SupersessionSweepEvent{Repo: autoCloseRepo, Number: number, Author: "karibhou", IssueRepo: autoCloseRepo, Issue: 238, CloserPR: 239}
	escalation := renderSupersessionComment(notice, closer, supersessionDecisionNotice(autoCloseOrg, closer, ""))

	server, obs := supersessionSweepServer(t, autoCloseOrg, autoCloseRepo,
		[]supersessionPRFixture{
			{
				Number:      number,
				Body:        "Fixes #238",
				Author:      "karibhou",
				Files:       []string{"pkg/a.go"},
				HeadSHA:     head,
				Labels:      []string{"size/S", issueNeedsHumanLabel},
				LabelEvents: []supersessionLabelEventFixture{{Event: "labeled", Label: issueNeedsHumanLabel, Actor: "hive-app[bot]"}},
				Comments:    []supersessionCommentFixture{{ID: 900, Body: escalation, Author: "hive-app[bot]", Bot: true, CreatedAt: time.Now().Add(-time.Hour)}},
			},
			{Number: 239, Title: "landed", Body: "Fixes #238", Author: autoCloseBot, Merged: true, Files: []string{"pkg/a.go", "pkg/b.go"}},
		},
		[]supersessionIssueFixture{{Number: 238, State: "closed", GraphQLCloserPR: 239}},
	)
	defer server.Close()
	sc := newTestClient(t, server, autoCloseOrg, []string{autoCloseRepo})
	sc.SetAppBotLogin("hive-app[bot]")

	var events []SupersessionSweepEvent
	res, err := sc.SweepSupersededOpenPRs(context.Background(), SupersessionSweepOptions{
		HumanChangeRequests: store,
		ACMMLevelForRepo:    func(string) int { return acmmLevelAutonomous },
		Audit:               func(e SupersessionSweepEvent) { events = append(events, e) },
	})
	if err != nil {
		t.Fatalf("SweepSupersededOpenPRs: %v", err)
	}
	if len(events) < 2 || events[0].Action != SupersessionActionDetectedContributor || events[1].Action != SupersessionActionKeptOpen {
		t.Fatalf("events = %+v, want detected-contributor then kept-open", events)
	}
	if removed := obs.removedLabels[number]; len(removed) != 1 || removed[0] != issueNeedsHumanLabel {
		t.Fatalf("approval should release the stale needs-human park: removed=%v result=%+v", removed, res)
	}
}
