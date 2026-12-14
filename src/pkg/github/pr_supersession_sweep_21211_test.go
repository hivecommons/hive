package github

import (
	"context"
	"testing"
)

// hivecommons/hive#21211: projectbluefin/common#1790 — an empty consumer
// validation PR on branch `consumer-validation/actions-812` whose body names
// `projectbluefin/actions#812` — was told it duplicates common#1001, the PR
// that closed the unrelated common#812, and listed under "Yours to close".
const supersession21211Org, supersession21211Repo = "projectbluefin", "common"

func runSupersession21211Sweep(t *testing.T, open supersessionPRFixture, hold bool) (*SupersessionSweepResult, *supersessionObservations, []SupersessionSweepEvent) {
	t.Helper()
	server, obs := supersessionSweepServer(t, supersession21211Org, supersession21211Repo,
		[]supersessionPRFixture{
			open,
			{Number: 1001, Title: "fix: update after hibernation resume", Body: "Fixes #812", Author: "hive-app[bot]", Merged: true, Files: []string{"Justfile", "system_files/uupd.service"}},
		},
		[]supersessionIssueFixture{{Number: 812, State: "closed", GraphQLCloserPR: 1001}},
	)
	defer server.Close()
	c := newTestClient(t, server, supersession21211Org, []string{supersession21211Repo})
	c.SetAppBotLogin("hive-app[bot]")
	if hold {
		c.SetHoldLabels([]string{"sentinel-alert"})
	}
	var events []SupersessionSweepEvent
	res, err := c.SweepSupersededOpenPRs(context.Background(), SupersessionSweepOptions{
		ACMMLevelForRepo:    func(string) int { return acmmLevelAutonomous },
		CloseContributorPRs: true,
		Audit:               func(e SupersessionSweepEvent) { events = append(events, e) },
	})
	if err != nil {
		t.Fatalf("SweepSupersededOpenPRs: %v", err)
	}
	return res, obs, events
}

func assertNotSuperseded(t *testing.T, res *SupersessionSweepResult, obs *supersessionObservations, events []SupersessionSweepEvent) {
	t.Helper()
	for _, e := range events {
		if e.Number == 1790 {
			t.Fatalf("PR #1790 audited as %q (closer #%d), want no supersession detection", e.Action, e.CloserPR)
		}
	}
	if len(res.Commented) != 0 || len(res.Closed) != 0 || len(obs.comments[1790]) != 0 || len(obs.labels[1790]) != 0 || len(obs.closed) != 0 {
		t.Fatalf("PR #1790 treated as superseded: result=%+v comments=%v labels=%v closed=%v", res, obs.comments[1790], obs.labels[1790], obs.closed)
	}
}

func TestSweepSupersededOpenPRs_BranchNumberNamedInOtherRepoIsNotAClaim(t *testing.T) {
	res, obs, events := runSupersession21211Sweep(t, supersessionPRFixture{
		Number:  1790,
		Title:   "ci: consumer validation for actions",
		Body:    "Consumer validation PR for `projectbluefin/actions#812`. This PR is not meant to be merged.",
		Author:  "castrojo",
		HeadRef: "consumer-validation/actions-812",
		Files:   []string{"Justfile"},
	}, false)
	assertNotSuperseded(t, res, obs, events)
}

func TestSweepSupersededOpenPRs_EmptyContributorPRDoesNotOverlap(t *testing.T) {
	open := supersessionPRFixture{Number: 1790, Title: "ci: retry", Body: "test", Author: "castrojo", HeadRef: "fix/812", Labels: []string{"size/XS"}}

	t.Run("empty PR is not superseded", func(t *testing.T) {
		res, obs, events := runSupersession21211Sweep(t, open, false)
		assertNotSuperseded(t, res, obs, events)
	})
	t.Run("held empty PR is not audited as superseded", func(t *testing.T) {
		held := open
		held.Labels = []string{"size/XS", "sentinel-alert"}
		res, obs, events := runSupersession21211Sweep(t, held, true)
		assertNotSuperseded(t, res, obs, events)
	})
	t.Run("control: the same PR with an overlapping file is detected", func(t *testing.T) {
		withFile := open
		withFile.Files = []string{"Justfile"}
		_, _, events := runSupersession21211Sweep(t, withFile, false)
		if len(events) == 0 || events[0].Number != 1790 || events[0].Action != SupersessionActionDetectedContributor || events[0].CloserPR != 1001 {
			t.Fatalf("events = %+v, want #1790 detected as superseded by #1001", events)
		}
	})
}
