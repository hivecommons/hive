package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// hivecommons/hive#27633: the row said "hive signoff attribution" and nothing
// else. It must name the commit and what a person does about it.
func TestHiveSignoffDecisionNamesTheCommitAndTheFix(t *testing.T) {
	for _, reason := range []string{
		stagelabels.LaneReasonHiveSignoffAttribution,
		stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.LaneReasonHiveSignoffAttribution,
	} {
		it := StageTrackerItem{Repo: "acme/widgets", Number: 612, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "0123456789ab", Reason: reason,
			hiveSignedCommits: []string{"fedcba9876543210"}}
		d := decisionForPR(it, nil, "", false)
		if d == nil {
			t.Fatalf("%s: no decision", reason)
		}
		for _, want := range []string{"Commit " + shortHead("fedcba9876543210") + " is signed by the hive's bot", "merge commit (not squash)"} {
			if !strings.Contains(d.Question, want) {
				t.Errorf("%s: question lacks %q: %s", reason, want, d.Question)
			}
		}
	}
}

func TestHiveSignoffCaptionNamesTheCommitToTheAuthor(t *testing.T) {
	rec := stagelabels.Record{DCOHiveCommitsHead: "head1", DCOHiveCommits: []string{"aaaaaaaaaaaa", "bbbbbbbbbbbb"}}
	caption, actor := stageTrackerCaption(stagelabels.ReturnedToContributor, stagelabels.LaneReasonHiveSignoffAttribution, "j1mc", "pr", false, rec, true, 0, "head1")
	want := "Commits " + shortHead("aaaaaaaaaaaa") + " and " + shortHead("bbbbbbbbbbbb") + " are signed by the hive's bot, not by @j1mc"
	if !strings.Contains(caption, want) || !strings.Contains(caption, "Co-authored-by") || actor != "j1mc" {
		t.Fatalf("caption = %q, actor = %q, want %q", caption, actor, want)
	}
}

// hivecommons/hive#29175: the author is told which commit lacks the sign-off.
func TestMissingSignoffCaptionNamesTheCommit(t *testing.T) {
	rec := stagelabels.Record{DCOUnsignedHead: "head1", DCOUnsignedCommits: []string{"4baf60521135"}}
	caption, _ := stageTrackerCaption(stagelabels.ReturnedToContributor, stagelabels.LaneReasonDCOMissing, "j1mc", "pr", false, rec, true, 0, "head1")
	if want := "Commit " + shortHead("4baf60521135") + " is not signed off; @j1mc adds the Signed-off-by line"; !strings.Contains(caption, want) {
		t.Fatalf("caption = %q, want %q", caption, want)
	}
	if other, _ := stageTrackerCaption(stagelabels.ReturnedToContributor, stagelabels.LaneReasonDCOMissing, "j1mc", "pr", false, rec, true, 0, "head2"); strings.Contains(other, "4baf605") {
		t.Fatalf("caption for another head names the old head's commit: %q", other)
	}
}

func TestTaskPromptsCarryTheAdoptedCommitRule(t *testing.T) {
	ref := worksource.Ref{Repo: "acme/widgets", Number: 42}
	for name, prompt := range map[string]string{
		"github":  buildTaskPromptForContributorWithIssue(ref, "Fix widgets", "", "v6", nil, true, "", taskPromptRepoHints{}),
		"forgejo": buildForgejoTaskPrompt(ref, ref.Repo, "Fix widgets", "v6", "", "https://forge.example", "", ""),
	} {
		if !strings.Contains(prompt, stagelabels.AdoptedCommitRule) {
			t.Errorf("%s prompt lacks the adopted-commit rule", name)
		}
	}
}
