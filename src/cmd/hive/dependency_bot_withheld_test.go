package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// depBotGatedClient is the hive's client over a fake GitHub that serves
// one PR with labels, behind a write-back gate at level.
func depBotGatedClient(t *testing.T, author, labels string, level int) *github.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"number":611,"user":{"login":"` + author + `"},"labels":` + labels + `,"pull_request":{}}`))
	}))
	t.Cleanup(srv.Close)
	client := github.NewClientForTest(srv.URL, "org", []string{"repo"}, slog.Default())
	yes := true
	client.SetWritebackGate(writeback.New(writeback.Config{Unsolicited: writeback.UnsolicitedConfig{Backfill: &yes}},
		writeback.Deps{LevelFor: func(string) int { return level }}, ""))
	return client
}

// The live case: a Renovate PR red on a required check past the red-CI
// hand-off grace, with no opt-in label at L6. The write-back gate withholds
// the hand-off (comment and needs-human label), so on origin/v6 the PR was
// never labelled and nothing put it on a person's turn. The refusal is now
// noted in the withheld ledger for this head, for the dashboard to read;
// still nothing is written.
func TestDependencyBotWithheldHandoffIsNoted(t *testing.T) {
	ledger := useWithheldLedger(t)
	client := depBotGatedClient(t, "renovate[bot]", `[]`, 6)
	pr := github.PullRequest{Repo: "org/repo", Number: 611, Author: "renovate[bot]", HeadRef: "renovate/thing", HeadSHA: "sha-611"}
	allowed, keep := depBotHandoffAllowed(context.Background(), client, "org/repo", pr, "handoff comment", discardLogger())
	if allowed || !keep {
		t.Fatalf("allowed=%v keep=%v, want the hand-off withheld and kept", allowed, keep)
	}
	w, ok := ledger.ForStep("org/repo", 611, writeback.WithheldStepHandoff, "sha-611", nil)
	if !ok {
		t.Fatal("the withheld hand-off left no record")
	}
	if w.Kind != writeback.KindNeedsDecisionComment || w.Reason != writeback.ReasonNeedsLabel || w.Head != "sha-611" ||
		len(w.OptInLabels) != 1 || w.OptInLabels[0] != writeback.DefaultOptInLabel {
		t.Fatalf("withheld = %+v", w)
	}
}

// Guard: with the opt-in label the gate allows the hand-off and any earlier
// note goes; behaviour is unchanged.
func TestDependencyBotOptedInHandoffIsAllowed(t *testing.T) {
	ledger := useWithheldLedger(t)
	ledger.Note(writeback.Withheld{Repo: "org/repo", Number: 611, Step: writeback.WithheldStepHandoff, Head: "sha-611", Reason: writeback.ReasonNeedsLabel, OptInLifts: true})
	if _, ok := ledger.ForStep("org/repo", 611, writeback.WithheldStepHandoff, "sha-611", nil); !ok {
		t.Fatal("setup: the earlier note was not recorded")
	}
	client := depBotGatedClient(t, "renovate[bot]", `[{"name":"hive-review"}]`, 6)
	pr := github.PullRequest{Repo: "org/repo", Number: 611, Author: "renovate[bot]", HeadSHA: "sha-611", Labels: []string{"hive-review"}}
	allowed, keep := depBotHandoffAllowed(context.Background(), client, "org/repo", pr, "handoff comment", discardLogger())
	if !allowed || keep {
		t.Fatalf("allowed=%v keep=%v, want the opted-in hand-off allowed", allowed, keep)
	}
	if _, ok := ledger.ForStep("org/repo", 611, writeback.WithheldStepHandoff, "", nil); ok {
		t.Fatal("an allowed hand-off kept the withheld note")
	}
}

// A refusal the opt-in label would not lift (a level below the kind's
// minimum) names no step, so it is not noted.
func TestDependencyBotHandoffBelowLevelIsNotNoted(t *testing.T) {
	ledger := useWithheldLedger(t)
	client := depBotGatedClient(t, "renovate[bot]", `[]`, 1)
	pr := github.PullRequest{Repo: "org/repo", Number: 611, Author: "renovate[bot]", HeadSHA: "sha-611"}
	if allowed, _ := depBotHandoffAllowed(context.Background(), client, "org/repo", pr, "handoff comment", discardLogger()); allowed {
		t.Fatal("the hand-off was allowed at L1")
	}
	if w, ok := ledger.For("org/repo", 611, "", nil); ok {
		t.Fatalf("a below-level refusal was noted: %+v", w)
	}
}

// The sweep keeps the ledger to the PRs it found withheld this pass: a PR
// handed off (no gate here) or green again leaves it.
func TestDependencyBotSweepRetainsOnlyThisPassesWithheldHandoffs(t *testing.T) {
	ledger := useWithheldLedger(t)
	h := newDepBotHarness(t)
	for _, n := range []int{42, 43} {
		ledger.Note(writeback.Withheld{Repo: "acme/widgets", Number: n, Step: writeback.WithheldStepHandoff, Reason: writeback.ReasonNeedsLabel, OptInLifts: true, At: time.Now().UTC()})
		if _, ok := ledger.For("acme/widgets", n, "", nil); !ok {
			t.Fatalf("setup: #%d was not noted", n)
		}
	}
	red := depBotPR("dependabot[bot]", "sha-1", redCI)
	green := depBotPR("dependabot[bot]", "sha-2", func(p *github.PullRequest) { p.Number = 43 })
	h.passAt(depBotT0, red, green)
	h.passAt(depBotT0.Add(depBotRedCIGrace), red, green)
	if len(h.writer.comments) != 1 {
		t.Fatalf("comments = %v, want the red PR handed off once", h.writer.comments)
	}
	for _, n := range []int{42, 43} {
		if w, ok := ledger.For("acme/widgets", n, "", nil); ok {
			t.Errorf("#%d kept a withheld note after a pass that did not withhold it: %+v", n, w)
		}
	}
}
