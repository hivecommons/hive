package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A PR at 100 whose stage record says it sits in GitHub's merge queue (the
// hive queued it, or a person did and the lane read the entry) is Will merge
// on its own with its own reason code and words, outside Needs a person.
// Any other 100 keeps the merge-lane wording.
func TestDecidePRCardNativeQueued(t *testing.T) {
	for _, reason := range []string{
		"native-merge-queued: already queued (position 1, AWAITING_CHECKS)",
		"native-merge-queued: queued (position 2, AWAITING_CHECKS)",
		"native-merge-queued",
	} {
		stash := cardStageStash(1, cardStageFacts{Stage: stagelabels.MergeQueue, Reason: reason, EnteredAt: cardTestNow.Add(-time.Minute)})
		got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: cardPR(1, "alice", "stage/100-merge-queue")}, cardTestInputs(stash))
		if got.Key != cardBandWillMerge || got.ReasonCode != "stage:100:native_queue" || got.Reason != cardNativeQueuedReason || got.Group == cardGroupYourTurn {
			t.Errorf("%q: %+v, want will-merge stage:100:native_queue", reason, got)
		}
	}
	for _, reason := range []string{"", "head-changed-since-eval", "native-merge-queue-read"} {
		stash := cardStageStash(1, cardStageFacts{Stage: stagelabels.MergeQueue, Reason: reason})
		got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: cardPR(1, "alice", "stage/100-merge-queue")}, cardTestInputs(stash))
		if got.Key != cardBandWillMerge || got.ReasonCode != "stage:100:merge" {
			t.Errorf("%q: %+v, want will-merge stage:100:merge", reason, got)
		}
	}
	// The queue reason never renames 080 or 095.
	stash := cardStageStash(1, cardStageFacts{Stage: stagelabels.PreMergeSoak, Reason: "native-merge-queued"})
	if got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: cardPR(1, "alice", "stage/095-pre-merge-soak")}, cardTestInputs(stash)); got.ReasonCode != "stage:095:merge" {
		t.Errorf("095: %+v, want stage:095:merge", got)
	}
}

// The tracker says what the card says for a PR at 100 in GitHub's merge
// queue: GitHub's merge queue merges it, not tide or a merge window, and not
// the hive. Any other 100 keeps the merge-lane caption and the hive actor.
func TestStageTrackerNativeQueuedCaptionAndActor(t *testing.T) {
	now := cardTestNow
	for _, reason := range []string{
		"native-merge-queued: already queued (position 1, AWAITING_CHECKS)",
		"native-merge-queued: queued (position 2, AWAITING_CHECKS)",
	} {
		caption, actor := stageTrackerCaption(stagelabels.MergeQueue, reason, "alice", "pr", false, stagelabels.Record{}, false, 0, "sha7")
		if caption != stageTrackerNativeQueuedCaption || actor != stageTrackerNativeQueuedActor {
			t.Errorf("%q: caption %q actor %q", reason, caption, actor)
		}
		it := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 7, Head: "sha7", Stage: stagelabels.MergeQueue.Number(), Author: "alice", AuthorKind: authorKindClanker, Reason: reason}
		if a := stageTrackerStageActor(it, nil, now); a.Kind != StageActorBot || a.Why != stageTrackerNativeQueuedWhy {
			t.Errorf("%q: actor %+v, want GitHub's merge queue", reason, a)
		}
	}
	caption, actor := stageTrackerCaption(stagelabels.MergeQueue, "head-changed-since-eval", "alice", "pr", false, stagelabels.Record{}, false, 0, "sha7")
	if actor != "tide" || caption == stageTrackerNativeQueuedCaption {
		t.Errorf("other 100: caption %q actor %q, want the merge-lane caption", caption, actor)
	}
	it := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 7, Head: "sha7", Stage: stagelabels.MergeQueue.Number(), Author: "alice", AuthorKind: authorKindClanker, Reason: "head-changed-since-eval"}
	if a := stageTrackerStageActor(it, nil, now); a.Kind != StageActorHive {
		t.Errorf("other 100: actor %+v, want the hive", a)
	}
}
