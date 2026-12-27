package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#27395: the row offered Send back, and the hive answered 409
// because it did not open the pull request.
func TestSendBackIsOfferedOnlyWhereTheHiveTakesIt(t *testing.T) {
	registered := func(it *StageTrackerItem) {
		it.Author, it.AuthorKind, it.AuthorKindSource = "contributor", authorKindClanker, authorKindSrcRegistry
	}
	for _, tc := range []struct {
		name    string
		author  config.AuthorLabelsConfig
		edit    func(*StageTrackerItem)
		enabled bool
	}{
		{"a registered contributor's, no author label", config.AuthorLabelsConfig{}, registered, false},
		{"a person's", config.AuthorLabelsConfig{}, func(it *StageTrackerItem) { it.Author, it.AuthorKind = "someone", authorKindHuman }, false},
		{"labeled author/clanker", config.AuthorLabelsConfig{}, func(it *StageTrackerItem) { it.Labels = []string{"author/clanker"} }, true},
		{"labeled with the configured name", config.AuthorLabelsConfig{Clanker: "author/relay"}, func(it *StageTrackerItem) { it.Labels = []string{"author/relay"} }, true},
		{"the hive's own", config.AuthorLabelsConfig{}, func(it *StageTrackerItem) { it.hiveAuthored = true }, true},
		{"labeled author/hive", config.AuthorLabelsConfig{}, func(it *StageTrackerItem) { it.Labels = []string{"author/hive"} }, true},
		{"another bot account of the hive's", config.AuthorLabelsConfig{}, func(it *StageTrackerItem) { it.Author = "second-hive[bot]" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := stallFallbackServer(t, &stallFallbackGH{})
			simpleMode(s, true)
			s.deps.GHClient.SetAdditionalBotLogins([]string{"second-hive[bot]"})
			s.deps.Config.Governor.Labels.Author = tc.author
			it := findingPR()
			tc.edit(&it)
			if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeUnmoved}) {
				t.Fatal("setup: record refused")
			}
			items := []StageTrackerItem{it}
			s.stageTrackerApplyWorkerFindings(items, time.Now())
			if items[0].DecisionNeeded == nil {
				t.Fatal("setup: the row asks nothing")
			}
			found := false
			for _, o := range items[0].DecisionNeeded.Options {
				if o.Action != decisionActionDirection {
					continue
				}
				found = true
				if o.Enabled != tc.enabled {
					t.Fatalf("Send back enabled = %v, want %v", o.Enabled, tc.enabled)
				}
				if !tc.enabled && o.ReasonIfDisabled != decisionWhyNoDirectionCarrier {
					t.Fatalf("reason = %q, want %q", o.ReasonIfDisabled, decisionWhyNoDirectionCarrier)
				}
			}
			if !found {
				t.Fatal("no Send back option on the row")
			}
		})
	}
}
