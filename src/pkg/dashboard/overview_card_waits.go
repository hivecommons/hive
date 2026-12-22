package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// The Agents are working it row counts PRs that wait on very different
// things: a fresh dependency-bot wave the hive has not staged yet, a
// person's PR waiting for a hive review, a PR whose required check has not
// reported, the hive's own fixer. A large count alone cannot tell a reviewer
// shortage from a burst (hivecommons/hive#22710), so the row carries
// sub-rows read from each row's card_reason_code (and, for a review row, its
// merge verdict and required-check facts), each with the oldest wait, and
// the review sub-row carries the reviewer autoscaler's capacity. It is
// display only, like the rest of the card: no band, count or tile changes.

// Sub-row keys of the working row, in display order.
const (
	cardWaitNotStaged = "not-staged"
	cardWaitReview    = "hive-review"
	cardWaitChecks    = "checks"
	cardWaitFixing    = "fixing"
	cardWaitClaimed   = "claimed"
)

var cardWaitOrder = []string{cardWaitNotStaged, cardWaitReview, cardWaitChecks, cardWaitFixing, cardWaitClaimed}

var cardWaitDefs = map[string]struct{ label, rule string }{
	cardWaitNotStaged: {"Not staged yet", "New or open with no stage; the hive has not staged it yet. A fresh wave of dependency-bot PRs lands here."},
	cardWaitReview:    {"Waiting for a hive review", "At 050 or 060 for the hive's review, with no required check missing, pending or failing. A long oldest wait with the reviewers at their max is the sign to raise the max."},
	cardWaitChecks:    {"Waiting on checks", "At 050 or 060, but a required check has not reported, is pending or is failing; CI moves it, not an agent."},
	cardWaitFixing:    {"The hive is fixing it", "The hive's fixer, adoption, takeover or adjudicator is on it."},
	cardWaitClaimed:   {"An agent holds it", "An agent or a person holds a claim on it."},
}

// OverviewCardWaitRow is one sub-row of the Agents are working it row.
// OldestSince is when its longest-waiting item entered what it waits on (the
// stage record's entry, else the PR's creation with no stage, else its last
// update), and OldestWaitSeconds how long before the card's time that was;
// both are empty when no item's entry time is known (an issue row).
type OverviewCardWaitRow struct {
	Key               string `json:"key"`
	Label             string `json:"label"`
	Rule              string `json:"rule"`
	Count             int    `json:"count"`
	OldestSince       string `json:"oldest_since,omitempty"`
	OldestWaitSeconds int64  `json:"oldest_wait_seconds,omitempty"`
	// Reviewers is set on the review sub-row while reviewer autoscale is on.
	Reviewers *OverviewCardReviewerCapacity `json:"reviewers,omitempty"`
}

// OverviewCardReviewerCapacity is the reviewer autoscaler's snapshot
// (fleet_status.reviewerAutoscale) as the review sub-row shows it. AtMax
// with a long oldest wait is the signal to raise the max; a big count with
// a short oldest wait is not.
type OverviewCardReviewerCapacity struct {
	Current    int    `json:"current"`
	Max        int    `json:"max"`
	Target     int    `json:"target"`
	AtMax      bool   `json:"at_max"`
	Backlog    int    `json:"backlog"`
	OldestWait string `json:"oldest_wait,omitempty"`
}

type cardWaitTally struct {
	count  int
	oldest time.Time
}

func (t *cardTally) addWait(key string, since time.Time) {
	w := t.waits[key]
	if w == nil {
		w = &cardWaitTally{}
		t.waits[key] = w
	}
	w.count++
	if !since.IsZero() && (w.oldest.IsZero() || since.Before(w.oldest)) {
		w.oldest = since
	}
}

// cardWorkingWait is the sub-row of a PR in the working band, from its card
// reason code; a review row whose required checks hold it is Waiting on
// checks.
func cardWorkingWait(row cardPRRow, band OverviewCardBand) string {
	code := band.ReasonCode
	switch {
	case code == "flags:no_stage:new" || code == "flags:no_stage:open":
		return cardWaitNotStaged
	case strings.HasPrefix(code, "stage:") && strings.HasSuffix(code, ":review"):
		if cardWaitsOnChecks(row.pr, row.verdict) {
			return cardWaitChecks
		}
		return cardWaitReview
	case code == "flags:no_stage:hive_blocked", code == "wait:adjudicator", code == "wait:answered:"+cardAuthorHive,
		code == "wait:"+OwnershipReasonForkRehomeTakeover,
		strings.HasPrefix(code, "stage:") && (strings.HasSuffix(code, ":fixing") || strings.HasSuffix(code, ":dispatch_unread") ||
			strings.HasSuffix(code, ":adopted") || strings.HasSuffix(code, ":takeover")):
		return cardWaitFixing
	}
	return cardWaitClaimed
}

// cardWaitsOnChecks reports a PR whose required checks have not reported,
// are pending or are failing: from the row's required-check facts, or from
// its merge verdict's reason.
func cardWaitsOnChecks(pr github.PullRequest, v *github.MergeVerdict) bool {
	if p := pr.Protection; p != nil && p.RequiredChecksKnown && (len(p.MissingRequiredChecks) > 0 || len(p.FailingRequiredChecks) > 0) {
		return true
	}
	if v == nil {
		return false
	}
	if v.BlockedOnPendingCI() {
		return true
	}
	reason := strings.TrimSpace(v.Reason)
	return strings.HasPrefix(reason, "required-check-") || github.CommitCIReasonIsPending(reason)
}

// cardPRWaitSince is when a working PR entered what it waits on: its stage
// record's entry, else its creation when it has no stage, else its last
// update.
func cardPRWaitSince(row cardPRRow, in cardInputs) time.Time {
	if f, ok := in.stageFacts(row.repoFull, row.pr.Number); ok && !f.EnteredAt.IsZero() {
		return f.EnteredAt
	}
	if cardPRStageNumber(row.pr.Labels) == 0 {
		return row.pr.CreatedAt
	}
	return row.pr.UpdatedAt
}

// attachWorkingWaits puts the sub-rows on the Hive has it tile's working
// row. Every sub-row is listed, zero ones included, so the order is stable.
func (c *OverviewCard) attachWorkingWaits(t *cardTally, in cardInputs) {
	if c == nil {
		return
	}
	for i := range c.Tiles {
		for j := range c.Tiles[i].Breakdown {
			row := &c.Tiles[i].Breakdown[j]
			if row.Key != cardBandWorking {
				continue
			}
			row.Waits = make([]OverviewCardWaitRow, 0, len(cardWaitOrder))
			for _, key := range cardWaitOrder {
				def := cardWaitDefs[key]
				w := OverviewCardWaitRow{Key: key, Label: def.label, Rule: def.rule}
				if tally := t.waits[key]; tally != nil {
					w.Count = tally.count
					if !tally.oldest.IsZero() {
						w.OldestSince = tally.oldest.UTC().Format(time.RFC3339)
						if !in.now.IsZero() && in.now.After(tally.oldest) {
							w.OldestWaitSeconds = int64(in.now.Sub(tally.oldest) / time.Second)
						}
					}
				}
				if key == cardWaitReview && in.reviewers != nil {
					r := in.reviewers
					w.Reviewers = &OverviewCardReviewerCapacity{Current: r.Current, Max: r.Max, Target: r.Target,
						AtMax: r.Max > 0 && r.Current >= r.Max, Backlog: r.Backlog, OldestWait: r.OldestWait}
				}
				row.Waits = append(row.Waits, w)
			}
		}
	}
}
