package automerge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Every lane's merge goes through executeMergeEffect, which reads the labels
// from GitHub once more (hivecommons/hive#28402).
func TestExecuteMergeEffectRefusesEveryHold(t *testing.T) {
	for _, label := range []string{"hold", "do-not-merge", "do-not-merge/hold", "do-not-merge/needs-docs", "ready-for-review"} {
		t.Run(label, func(t *testing.T) {
			api := newSelfSweepGuardAPI(t, selfSweepFixture{labels: []string{"size/S", label}})
			defer api.Close()
			c := newAutoMergeSweepClient(api.URL)
			ctx, unlock, err := c.acquireDestinationMerge(context.Background(), "acme", "widget", 7)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			ran := false
			_, err = c.executeMergeEffect(ctx, effects.Claim{Repo: "acme/widget", Kind: effects.KindPullRequestMerge, Target: "7"}, "acme", "widget", 7, "",
				func(context.Context) (effects.Result, error) {
					ran = true
					return effects.Result{Provenance: "merge7"}, nil
				})
			var held *hgithub.MergeHoldError
			if ran || !errors.As(err, &held) || held.Label != label {
				t.Fatalf("ran = %v, err = %v; want the hold named and no merge", ran, err)
			}
		})
	}
}

// A merge train lands its members with one merge, so a held member may not ride.
func TestTrainPRHeldMemberDoesNotRide(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, _ := trainPRPlanFixture(10, 11)
	trainPRSeedMembers(fake, 10, 11)
	for _, label := range []string{"hold", "do-not-merge/hold", "do-not-merge/needs-docs"} {
		fake.prs[11].Labels = []*gh.Label{{Name: gh.Ptr(label)}}
		if ok, reason, err := c.trainPRMemberEligible(t.Context(), plan, trainPRMemberRef{PR: 11, Head: trainPRSHA(11)}); err != nil || ok || reason != "held" {
			t.Errorf("%s: eligible=%v reason=%q err=%v, want held", label, ok, reason, err)
		}
	}
}

// Prow sets do-not-merge/hold for whoever wrote `/hold`: that person held it,
// and what they wrote is why.
func TestAProwHoldNamesWhoAskedForIt(t *testing.T) {
	at := time.Date(2026, 12, 30, 1, 26, 12, 0, time.UTC)
	comment := func(login, body string, when time.Time) *gh.IssueComment {
		return &gh.IssueComment{User: &gh.User{Login: gh.Ptr(login)}, Body: gh.Ptr(body), CreatedAt: &gh.Timestamp{Time: when}}
	}
	for _, tc := range []struct {
		name, by, reason string
		comments         []*gh.IssueComment
	}{
		{"with the reason below", "clubanderson", "Holding this: ask ann first.", []*gh.IssueComment{comment("ClubAnderson", "/hold\n\nHolding this: ask @ann first.", at.Add(-3*time.Second))}},
		{"with the reason beside it", "bob", "until Monday", []*gh.IssueComment{comment("bob", "Looks good.\n/hold until Monday", at.Add(-time.Second))}},
		{"no reason", "bob", "", []*gh.IssueComment{comment("bob", "/hold", at)}},
		{"only a cancel, an older hold and a word that is no command", "", "", []*gh.IssueComment{
			comment("bob", "/hold", at.Add(-time.Hour)), comment("bob", "/hold cancel", at.Add(-time.Second)), comment("bob", "/holding", at.Add(-time.Second))}},
	} {
		if by, reason := holdCommandBefore(tc.comments, at); by != tc.by || reason != tc.reason {
			t.Errorf("%s: by %q, reason %q; want %q, %q", tc.name, by, reason, tc.by, tc.reason)
		}
	}
	if _, reason := holdCommandBefore([]*gh.IssueComment{comment("bob", "/hold "+strings.Repeat("x", 900), at)}, at); len([]rune(reason)) != holdReasonMax {
		t.Errorf("reason has %d characters, want it cut to %d", len([]rune(reason)), holdReasonMax)
	}
	if l := provenanceHoldLabel([]string{"dco", "do-not-merge/hold"}); l != "do-not-merge/hold" {
		t.Errorf("label = %q", l)
	}
	if h := (&stagelabels.HoldProvenance{By: "bob", Label: "do-not-merge/hold"}); h.LabelOrHold() != "do-not-merge/hold" {
		t.Errorf("label = %q", h.LabelOrHold())
	}
}
