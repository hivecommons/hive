package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A commit message that closes an issue the PR body says stays open
// (hivecommons/hive#26452) is the author's to reword, like the other
// closing-link reasons: 070 for a hive PR, 072 for a relay contributor's and
// 071 for a person's.
func TestClassifyStageCommitClosingContradictionReason(t *testing.T) {
	const reason = "closing-contradiction-commit:#195"
	for _, tc := range []struct {
		lane string
		kind authorkind.Kind
		want stagelabels.Stage
	}{
		{lane: stageLaneSelf, kind: authorkind.Hive, want: stagelabels.Fixing},
		{lane: stageLaneContributor, kind: authorkind.Clanker, want: stagelabels.ReturnedToContributor},
		{lane: stageLaneTrusted, kind: authorkind.Human, want: stagelabels.NeedsAuthor},
		{lane: "queued", kind: authorkind.Human, want: stagelabels.NeedsAuthor},
	} {
		v := ClassifyStage(stageObservation{Lane: tc.lane, AuthorKind: tc.kind, Reason: reason, HeadSHA: "abc1234"})
		if v.Stage != tc.want || v.Human || v.Rank != stageRankOwned {
			t.Fatalf("ClassifyStage(%q) is not the author's fixing stage: a refusal the stage engine does not know leaves the pull request with no one to act", reason)
		}
	}
}
