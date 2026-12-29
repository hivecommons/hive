package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// parkedStaleRedPR is hivecommons/hive#27865 in miniature: the base fixed
// pytest, and the hive's needs-human keeps native-queue-policy red
// (hivecommons/hive#28170).
func parkedStaleRedPR() github.PullRequest {
	pr := staleRedPR(7, "head1")
	pr.FailingChecks = []string{github.NativeQueuePolicyCheck, "pytest"}
	pr.CIFailureAnnotations = heldByNeedsHumanAnnotation
	return pr
}

// refreshParked runs one pass over pr against a base where pytest is green and
// native-queue-policy is red, as on a merge commit, and returns the refreshed
// pull requests and the audit lines.
func refreshParked(t *testing.T, pr github.PullRequest) (calls []github.PullRequest, audited []string) {
	t.Helper()
	resetStaleRedRefresh(t)
	base := greenOnBase("base1", "pytest", github.NativeQueuePolicyCheck)
	base["acme/widgets@main"].Red[github.NativeQueuePolicyCheck] = true
	f := &fakeStaleRedRefresher{bases: base, out: github.StaleRedRefreshOutcome{Updated: true, Settled: true, BehindBy: 3}}
	refreshStaleRedBehindPRs(context.Background(), escalationTestConfig(), f, actionableWith(pr),
		func(_ string, _ int, detail string) { audited = append(audited, detail) }, discardLogger(), time.Now())
	return f.calls, audited
}

func TestRefreshStaleRedBehindPRs_IgnoresARedOnlyNeedsHumanCauses(t *testing.T) {
	pr := parkedStaleRedPR()
	pr.BaseRedChecks = []string{github.NativeQueuePolicyCheck} // red on the base tip as well
	calls, audited := refreshParked(t, pr)
	if len(calls) != 1 || calls[0].HeadSHA != "head1" {
		t.Fatalf("refreshed %+v, want the pull request at its evaluated head", calls)
	}
	if len(audited) != 1 || !strings.Contains(audited[0], "checks=pytest,") || !strings.Contains(audited[0], "red only for needs-human and was left out") {
		t.Fatalf("audit = %v, want pytest as the check and the ignored one named", audited)
	}
	if !slices.Equal(pr.FailingChecks, []string{github.NativeQueuePolicyCheck, "pytest"}) {
		t.Fatalf("the listed pull request was changed: %v", pr.FailingChecks)
	}
}

// Every other reason for a red native-queue-policy counts as before, and a pull
// request with nothing else red needs no base merge.
func TestRefreshStaleRedBehindPRs_PolicyRedForAnotherReasonStillBlocks(t *testing.T) {
	for name, edit := range map[string]func(*github.PullRequest){
		"red for a provider": func(p *github.PullRequest) {
			p.CIFailureAnnotations = "native-queue-policy: changelog-fragment-guard: failure on head1 (per-PR provider verdict, not a shared CI incident)"
		},
		"held by another label too": func(p *github.PullRequest) {
			p.CIFailureAnnotations = strings.Replace(heldByNeedsHumanAnnotation, "label needs-human;", "label needs-human, release-in-progress;", 1)
		},
		"no message was read": func(p *github.PullRequest) { p.CIFailureAnnotations = "" },
		"the label is off":    func(p *github.PullRequest) { p.Labels = nil },
		"nothing else is red": func(p *github.PullRequest) { p.FailingChecks = []string{github.NativeQueuePolicyCheck} },
	} {
		t.Run(name, func(t *testing.T) {
			pr := parkedStaleRedPR()
			edit(&pr)
			if calls, _ := refreshParked(t, pr); len(calls) != 0 {
				t.Fatalf("refreshed %+v, want no push", calls)
			}
		})
	}
}

// Leaving the check out opens no branch the pass may not push to.
func TestRefreshStaleRedBehindPRs_NeedsHumanOpensNoOtherBranch(t *testing.T) {
	for name, edit := range map[string]func(*github.PullRequest){
		"a fork that allows no maintainer edits": func(p *github.PullRequest) { p.MaintainerCanModify = false },
		"a dependency bot's branch":              func(p *github.PullRequest) { p.HeadRef, p.Author = "renovate/pytest-9.x", "renovate[bot]" },
		"a branch the adoption recovery owns": func(p *github.PullRequest) {
			p.Labels = append(p.Labels, stagelabels.AdoptedByHive.Label())
		},
		"a draft":        func(p *github.PullRequest) { p.Draft = true },
		"a hold":         func(p *github.PullRequest) { p.Labels = append(p.Labels, "hold") },
		"do-not-merge":   func(p *github.PullRequest) { p.Labels = append(p.Labels, "do-not-merge/hold") },
		"checks running": func(p *github.PullRequest) { p.CIChecksRunning = true },
		"only an advisory check is red beside it": func(p *github.PullRequest) {
			*p = withRequiredChecks(*p, requiredRun(github.NativeQueuePolicyCheck, "failure"), requiredRun("lint", "success"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			pr := parkedStaleRedPR()
			edit(&pr)
			if calls, _ := refreshParked(t, pr); len(calls) != 0 {
				t.Fatalf("refreshed %+v, want no push", calls)
			}
		})
	}
}
