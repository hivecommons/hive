package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// fakeForkGuardRefresher is the stale-red fake plus the fork-guard refresh.
type fakeForkGuardRefresher struct {
	fakeStaleRedRefresher
	guardCalls []github.PullRequest
	guardOut   github.StaleRedRefreshOutcome
}

func (f *fakeForkGuardRefresher) RefreshForkGuardPR(_ context.Context, pr github.PullRequest, _ github.StaleRedBaseState) (github.StaleRedRefreshOutcome, error) {
	f.guardCalls = append(f.guardCalls, pr)
	return f.guardOut, nil
}

// forkGuardPR is projectbluefin/utah-packages#1611 in miniature: a fork PR
// whose only red check is one that a maintainer has to run for its head.
func forkGuardPR(number int, head string) github.PullRequest {
	pr := staleRedPR(number, head)
	pr.FailingChecks = []string{"Canary"}
	pr.CIFailureExcerpt = "Canary: a fork pull request cannot publish the canary image, and no maintainer-run Canary has passed on " + head
	return pr
}

// A fork PR that waits on a maintainer-run check is offered to the fork-guard
// refresh, once per head and base tip, even when the base never ran that check.
func TestRefreshStaleRedBehindPRs_OffersForkGuardHead(t *testing.T) {
	resetStaleRedRefresh(t)
	f := &fakeForkGuardRefresher{guardOut: github.StaleRedRefreshOutcome{Updated: true, Settled: true, BehindBy: 2}}
	f.bases = map[string]github.StaleRedBaseState{"acme/widgets@main": {SHA: "base1", Completed: map[string]bool{}, Red: map[string]bool{}}}
	var audited []string
	audit := func(_ string, _ int, detail string) { audited = append(audited, detail) }
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	actionable := actionableWith(forkGuardPR(1611, "head1"))

	got := refreshStaleRedBehindPRs(context.Background(), escalationTestConfig(), f, actionable, audit, discardLogger(), now)
	if len(f.guardCalls) != 1 {
		t.Fatalf("fork-guard refresh calls = %d, want 1", len(f.guardCalls))
	}
	if f.guardCalls[0].Repo != "acme/widgets" || !got["acme/widgets#1611"] {
		t.Errorf("called for %q, returned keys %v; want acme/widgets and acme/widgets#1611", f.guardCalls[0].Repo, got)
	}
	if len(f.calls) != 0 {
		t.Errorf("stale-red refresh calls = %d, want 0", len(f.calls))
	}
	if len(audited) != 1 || !strings.Contains(audited[0], "reason=merge queue rejected an earlier head") {
		t.Errorf("audit lines = %v, want one that names the queue rejection", audited)
	}

	refreshStaleRedBehindPRs(context.Background(), escalationTestConfig(), f, actionable, audit, discardLogger(), now.Add(staleRedRefreshInterval))
	if len(f.guardCalls) != 1 {
		t.Errorf("fork-guard refresh calls = %d after a second pass on the same head and base tip, want 1", len(f.guardCalls))
	}
}

// Whatever owns the branch elsewhere still owns it on a fork-guard head.
func TestRefreshStaleRedBehindPRs_ForkGuardHeadOwnedElsewhere(t *testing.T) {
	for name, edit := range map[string]func(*github.PullRequest){
		"held":                   func(p *github.PullRequest) { p.Labels = append(p.Labels, "hold") },
		"draft":                  func(p *github.PullRequest) { p.Draft = true },
		"CI still running":       func(p *github.PullRequest) { p.CIChecksRunning = true },
		"fork not editable":      func(p *github.PullRequest) { p.MaintainerCanModify = false },
		"returned to its author": func(p *github.PullRequest) { p.Labels = append(p.Labels, stagelabels.ReturnedToContributor.Label()) },
		"adopted by the hive":    func(p *github.PullRequest) { p.Labels = append(p.Labels, stagelabels.AdoptedByHive.Label()) },
	} {
		t.Run(name, func(t *testing.T) {
			resetStaleRedRefresh(t)
			f := &fakeForkGuardRefresher{}
			f.bases = map[string]github.StaleRedBaseState{"acme/widgets@main": {SHA: "base1"}}
			pr := forkGuardPR(1611, "head1")
			edit(&pr)
			refreshStaleRedBehindPRs(context.Background(), escalationTestConfig(), f, actionableWith(pr), nil, discardLogger(), time.Now())
			if len(f.guardCalls) != 0 {
				t.Fatalf("fork-guard refresh calls = %d, want 0", len(f.guardCalls))
			}
		})
	}
}
