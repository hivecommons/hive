package automerge

// hivecommons/hive#27654: while a train pull request is open on a base the
// self-satisfy pass labels nothing on that base — the train's members and
// siblings, the train pull request itself — because Tide merging any of
// them moves the base and throws the train's running proof away. Once the
// train has merged or was closed the pass goes on as before, and a base
// with no open train pull request behaves as it does today.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// selfSatisfyTrainEngine is a pass over acme/widget with the train pull
// request setting on, so the open-train hold is in scope.
func selfSatisfyTrainEngine(t *testing.T, specs []selfSatisfyPRSpec) (*Engine, *selfSatisfyTransport) {
	t.Helper()
	engine, transport, _, _ := newSelfSatisfyEngine(t, specs, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	engine.trainPullRequestPolicy = func() TrainPullRequestPolicy { return TrainPullRequestPolicy{Enabled: true} }
	return engine, transport
}

func TestSelfSatisfyPassHoldsTheBaseOfAnOpenTrainPR(t *testing.T) {
	engine, transport := selfSatisfyTrainEngine(t, []selfSatisfyPRSpec{
		{Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean"},
		{Number: 8, Labels: []string{"role/trusted", "stage/100-merge-queue"}, Mergeable: "clean"},
		// The train pull request itself: on the base, App-authored, at the
		// merge-queue stage the members park at.
		{Number: 500, Labels: []string{"author/hive", "stage/100-merge-queue"}, Mergeable: "clean"},
	})
	transport.trainPRs = []*gh.PullRequest{{Number: gh.Ptr(500)}}
	var logs bytes.Buffer
	engine.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	for i := 0; i < 2; i++ {
		result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
		if err != nil {
			t.Fatalf("pass %d error = %v", i, err)
		}
		if result.Applied != 0 || result.Skipped != 3 {
			t.Fatalf("pass %d result = applied %d skipped %d, want nothing applied and all three skipped", i, result.Applied, result.Skipped)
		}
	}
	transport.mu.Lock()
	calls := len(transport.calls)
	bases := append([]string(nil), transport.listedTrainBases...)
	transport.mu.Unlock()
	if calls != 0 {
		t.Fatalf("label writes = %d, want none while the train pull request is open", calls)
	}
	// The hold is logged once per head, not once per pass.
	if got := strings.Count(logs.String(), "reason=train-pr:open#500"); got != 3 {
		t.Fatalf("train-hold skip lines = %d, want one per pull request head:\n%s", got, logs.String())
	}
	// The base is asked once per pass, not once per pull request.
	if len(bases) != 2 || bases[0] != "acme/widget#v5" || bases[1] != "acme/widget#v5" {
		t.Fatalf("train listings = %v, want acme/widget#v5 once per pass", bases)
	}
}

func TestSelfSatisfyPassResumesWhenTheTrainPRCloses(t *testing.T) {
	engine, transport := selfSatisfyTrainEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
	}})
	transport.trainPRs = []*gh.PullRequest{{Number: gh.Ptr(500)}}
	if _, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	calls := len(transport.calls)
	transport.mu.Unlock()
	if calls != 0 {
		t.Fatalf("label writes = %d, want none while the train pull request is open", calls)
	}
	// The train landed: the listing no longer returns it, and the pass goes
	// on as before.
	transport.mu.Lock()
	transport.trainPRs = nil
	transport.mu.Unlock()
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if result.Applied != 1 || len(transport.calls) != 1 || transport.calls[0].Number != 7 {
		t.Fatalf("result = applied %d calls = %+v, want acme/widget#7 labelled once the train closed", result.Applied, transport.calls)
	}
}

func TestSelfSatisfyPassHoldsTheBaseWhenTheTrainListingFails(t *testing.T) {
	engine, transport := selfSatisfyTrainEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
	}})
	transport.failListTrain = errors.New("boom")
	var logs bytes.Buffer
	engine.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if result.Applied != 0 || len(transport.calls) != 0 {
		t.Fatalf("result = applied %d calls = %+v, want nothing labelled on a base that cannot be proven clear", result.Applied, transport.calls)
	}
	if !strings.Contains(logs.String(), "reason=train-pr:unknown") {
		t.Fatalf("the skip does not name the unreadable train state:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "could not list the train pull requests") {
		t.Fatalf("the failed listing is not warned:\n%s", logs.String())
	}
}

// The ask is gated on the train pull request setting: a hive that never
// enabled it pays no listing, and a base it does not cover is never held.
func TestSelfSatisfyPassAsksAboutTrainsOnlyWhereTheSettingAllows(t *testing.T) {
	engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
	}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
	transport.trainPRs = []*gh.PullRequest{{Number: gh.Ptr(500)}}
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil {
		t.Fatalf("pass error = %v", err)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if result.Applied != 1 || len(transport.calls) != 1 {
		t.Fatalf("result = applied %d calls = %+v, want the ordinary pass with the setting off", result.Applied, transport.calls)
	}
	if len(transport.listedTrainBases) != 0 {
		t.Fatalf("train listings = %v, want none with the setting off", transport.listedTrainBases)
	}
}
