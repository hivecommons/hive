package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestSplitByAuthorKindDraftTakeover(t *testing.T) {
	obs := stageObservation{Reason: "draft", HeadSHA: "aaa", AuthorKind: authorkind.Clanker}
	if got := SplitByAuthorKind(ClassifyStage(obs), obs, &PRPassFacts{}); got.Stage != stagelabels.None {
		t.Fatalf("a draft without a takeover = %+v, want no stage", got)
	}
	got := SplitByAuthorKind(ClassifyStage(obs), obs, &PRPassFacts{DraftTakeover: true})
	if got.Stage != stagelabels.ReturnedToContributor || got.Reason != stagelabels.LaneReasonDraftIdle || got.Rank != stageRankOwned {
		t.Fatalf("a draft taken over = %+v, want 072 %s", got, stagelabels.LaneReasonDraftIdle)
	}
	obs.Reason = "awaiting-review"
	verdict := ClassifyStage(obs)
	if got := SplitByAuthorKind(verdict, obs, &PRPassFacts{DraftTakeover: true}); got != verdict {
		t.Fatalf("a pull request that is no draft moved: %+v, want %+v", got, verdict)
	}
}
