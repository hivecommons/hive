package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// hivecommons/hive#22710: the Agents are working it row lumped a fresh
// dependency-bot wave, people's PRs waiting for a hive review and PRs whose
// required check never reported into one count with no age, so a maintainer
// could not tell a reviewer shortage from a burst. The row now carries
// sub-rows by what each item waits on, each with its oldest wait, and the
// review sub-row carries the reviewer autoscaler's capacity.

func cardTest22710Waits(t *testing.T, in cardInputs, prs ...FrontendPR) map[string]OverviewCardWaitRow {
	t.Helper()
	open := make([]any, 0, len(prs))
	for _, pr := range prs {
		open = append(open, pr)
	}
	res := overviewCardClassify(&StatusPayload{Repos: []FrontendRepo{{Full: cardTestRepo, Name: "demo", OpenPrs: open}}}, in)
	for _, pr := range prs {
		if got, ok := res.band(ownershipKindPR, cardTestRepo, pr.Number); !ok || got.Key != cardBandWorking {
			t.Fatalf("#%d: band %+v, want %q (the split must not move a row out of the band)", pr.Number, got, cardBandWorking)
		}
	}
	tile := res.card.tile(cardGroupActionable)
	for _, row := range tile.Breakdown {
		if row.Key != cardBandWorking {
			if row.Waits != nil {
				t.Errorf("row %q carries waits; only the working row does", row.Key)
			}
			continue
		}
		if row.PRs != len(prs) {
			t.Fatalf("working row counts %d PRs, want %d", row.PRs, len(prs))
		}
		out := map[string]OverviewCardWaitRow{}
		sum := 0
		for i, w := range row.Waits {
			if w.Key != cardWaitOrder[i] {
				t.Fatalf("sub-row %d is %q, want %q", i, w.Key, cardWaitOrder[i])
			}
			if w.Label == "" || w.Rule == "" {
				t.Errorf("sub-row %q has no label or rule", w.Key)
			}
			out[w.Key] = w
			sum += w.Count
		}
		if sum != row.Count {
			t.Fatalf("sub-rows sum to %d, the row counts %d", sum, row.Count)
		}
		return out
	}
	t.Fatal("no working row on the Hive has it tile")
	return nil
}

func TestOverviewCardWorkingSplitByWait22710(t *testing.T) {
	// A dependency-bot PR opened five minutes ago with no stage yet.
	bot := cardPR(1361, "renovate[bot]")
	bot.CreatedAt = cardTestNow.Add(-5 * time.Minute)
	// A person's PR the hive's review has had for 71 minutes, and another
	// for 20.
	review := cardPR(1409, "alice", "stage/050-review-pending")
	review2 := cardPR(1410, "bob", "stage/050-review-pending")
	// A 060 PR whose merge verdict names a required check that never
	// reported: CI holds it, not an agent.
	checks := cardPR(1836, "carol", "stage/060-reviewed")
	checksVerdict := &github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: "required-check-missing: build_main / Check all testing builds successful"}
	// A fork PR at 050 whose required Canary has not reported.
	fork := cardPR(1420, "dave", "stage/050-review-pending")
	fork.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, MissingRequiredChecks: []string{"Canary"}}
	// The hive's own PR its fixer is on.
	fixing := cardPR(1500, "hive-app[bot]", "stage/070-fixing")
	fixing.AppAuthored = true

	stash := newCardStash(cardTestNow)
	stash.stages[cardStashKey(cardTestRepo, review.Number)] = cardStageFacts{EnteredAt: cardTestNow.Add(-71 * time.Minute)}
	stash.stages[cardStashKey(cardTestRepo, review2.Number)] = cardStageFacts{EnteredAt: cardTestNow.Add(-20 * time.Minute)}
	stash.stages[cardStashKey(cardTestRepo, checks.Number)] = cardStageFacts{EnteredAt: cardTestNow.Add(-3 * time.Hour)}
	stash.stages[cardStashKey(cardTestRepo, fork.Number)] = cardStageFacts{EnteredAt: cardTestNow.Add(-40 * time.Minute)}
	in := cardTestInputs(stash)
	in.reviewers = &autoscale.Status{Enabled: true, Min: 1, Max: 3, Current: 3, Target: 3, Backlog: 32, OldestWait: "1h11m29s"}

	waits := cardTest22710Waits(t, in,
		FrontendPR{PullRequest: bot},
		FrontendPR{PullRequest: review},
		FrontendPR{PullRequest: review2},
		FrontendPR{PullRequest: checks, MergeVerdict: checksVerdict},
		FrontendPR{PullRequest: fork},
		FrontendPR{PullRequest: fixing},
	)

	for key, want := range map[string]struct {
		count  int
		oldest time.Duration
	}{
		cardWaitNotStaged: {1, 5 * time.Minute},
		cardWaitReview:    {2, 71 * time.Minute},
		cardWaitChecks:    {2, 3 * time.Hour},
		cardWaitFixing:    {1, 2 * time.Hour}, // no stage record: its last update
		cardWaitClaimed:   {0, 0},
	} {
		got := waits[key]
		if got.Count != want.count || got.OldestWaitSeconds != int64(want.oldest/time.Second) {
			t.Errorf("%s: count %d oldest %ds, want %d and %ds", key, got.Count, got.OldestWaitSeconds, want.count, int64(want.oldest/time.Second))
		}
		if want.oldest > 0 && got.OldestSince != cardTestNow.Add(-want.oldest).Format(time.RFC3339) {
			t.Errorf("%s: oldest since %q", key, got.OldestSince)
		}
	}

	r := waits[cardWaitReview].Reviewers
	if r == nil || r.Current != 3 || r.Max != 3 || !r.AtMax || r.Backlog != 32 || r.OldestWait != "1h11m29s" {
		t.Fatalf("review sub-row reviewers = %+v, want 3/3 at max, backlog 32, oldest 1h11m29s", r)
	}
	for key, w := range waits {
		if key != cardWaitReview && w.Reviewers != nil {
			t.Errorf("%s carries reviewer capacity; only the review sub-row does", key)
		}
	}
}

// A fork-rehome takeover row sits on The hive is fixing it sub-row, not the
// generic claims one: the hive's supersede carries it, exactly what that
// sub-row's rule names (hivecommons/hive#25460's wait:fork_rehome_takeover
// placement, which cardWorkingWait used to drop into cardWaitClaimed).
func TestOverviewCardForkTakeoverWaitIsTheHives22710(t *testing.T) {
	row := cardPRRow{pr: cardPR(1501, "dave")}
	band := OverviewCardBand{Key: cardBandWorking, ReasonCode: "wait:" + OwnershipReasonForkRehomeTakeover}
	if got := cardWorkingWait(row, band); got != cardWaitFixing {
		t.Fatalf("fork-rehome takeover wait = %q, want %q (the hive's supersede carries it)", got, cardWaitFixing)
	}
}

// Below the max the capacity says so, and with autoscale off there is none.
func TestOverviewCardWorkingReviewCapacity22710(t *testing.T) {
	review := cardPR(7, "alice", "stage/050-review-pending")
	in := cardTestInputs(nil)
	in.reviewers = &autoscale.Status{Enabled: true, Max: 4, Current: 2, Target: 2, Backlog: 3}
	if r := cardTest22710Waits(t, in, FrontendPR{PullRequest: review})[cardWaitReview].Reviewers; r == nil || r.AtMax || r.Current != 2 || r.Max != 4 {
		t.Fatalf("reviewers = %+v, want 2/4 not at max", r)
	}
	if r := cardTest22710Waits(t, cardTestInputs(nil), FrontendPR{PullRequest: review})[cardWaitReview].Reviewers; r != nil {
		t.Fatalf("reviewers = %+v with autoscale off, want none", r)
	}
}

// An issue an agent claimed counts on the claimed sub-row, with no age.
func TestOverviewCardWorkingIssueClaimed22710(t *testing.T) {
	issue := cardIssue(30, "stage/020-claimed")
	res := overviewCardClassify(&StatusPayload{Repos: []FrontendRepo{{Full: cardTestRepo, Name: "demo", ActionableIssues: []any{issue}}}}, cardTestInputs(nil))
	if got, ok := res.band(ownershipKindIssue, cardTestRepo, issue.Number); !ok || got.Key != cardBandWorking {
		t.Fatalf("band %+v, want %q", got, cardBandWorking)
	}
	for _, row := range res.card.tile(cardGroupActionable).Breakdown {
		if row.Key != cardBandWorking {
			continue
		}
		for _, w := range row.Waits {
			want := 0
			if w.Key == cardWaitClaimed {
				want = 1
			}
			if w.Count != want || w.OldestSince != "" || w.OldestWaitSeconds != 0 {
				t.Errorf("%s: %+v, want count %d and no age", w.Key, w, want)
			}
		}
		return
	}
	t.Fatal("no working row")
}
