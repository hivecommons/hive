package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
)

// reviewerRecommendCloseLabel mirrors scheduler.ReviewerRecommendCloseLabel
// (that package imports this one).
const reviewerRecommendCloseLabel = "reviewer-recommend-close"

// handOffSettle is how long a hand-off record is left alone while the park it
// records is not on the item.
const handOffSettle = 10 * time.Minute

// adjudicatorVerdictLabels are the labels a ruling leaves behind. With
// `needs-human` still on, each means the pull request stays where it is.
var adjudicatorVerdictLabels = []string{escalation.ReviewerPassedLabel, prReviewerHandoffLabel, reviewerRecommendCloseLabel}

// SweepAdjudicationHandOffs ends every hand-off to the adjudicator that is
// over (hivecommons/hive#27747) and returns the pull requests that became
// stuck by it, as "owner/repo#number". A ruling that lifted `needs-human`
// drops the hand-off record. A ruling that left it, or no ruling within
// askpolicy.DefaultAdjudicatorWait, writes the stuck record in its place and
// tells the owner. It acts only in enforce mode, the one mode that writes the
// record.
func (c *Client) SweepAdjudicationHandOffs(ctx context.Context) ([]string, error) {
	if c == nil || c.client == nil || c.OneRuleMode() != config.OneRuleModeEnforce {
		return nil, nil
	}
	var stuck []string
	var errs []error
	for _, repo := range c.getRepos() {
		owner, name := c.splitRepo(repo)
		items, err := c.openRepoItemsWithLabel(ctx, owner, name, askpolicy.LabelAdjudicating)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, item := range items {
			ref := item.Repo + "#" + strconv.Itoa(item.Number)
			became, err := c.settleHandOff(ctx, owner, name, item)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", ref, err))
			}
			if became {
				stuck = append(stuck, ref)
			}
		}
	}
	return stuck, errors.Join(errs...)
}

// settleHandOff ends one hand-off if it is over and reports whether the item
// is now stuck. A record a person applied is left to them.
func (c *Client) settleHandOff(ctx context.Context, owner, repo string, item HiveHoldMigrationItem) (bool, error) {
	events, err := c.listIssueLabelEvents(ctx, owner, repo, item.Number)
	if err != nil {
		return false, err
	}
	record, ok := lastLabeledEvent(events, askpolicy.LabelAdjudicating)
	if !ok || !c.isHiveAccount(record.Actor) {
		return false, nil
	}
	full := owner + "/" + repo
	stuck := c.hasNeedsHumanLabel(item.Labels)
	// The producer writes `needs-human` just after the record: a sweep that
	// lands between the two must not drop it.
	if !stuck && time.Since(record.At) < handOffSettle {
		return false, nil
	}
	if stuck {
		obstacle := ""
		switch {
		case slices.ContainsFunc(item.Labels, func(label string) bool {
			return slices.ContainsFunc(adjudicatorVerdictLabels, func(verdict string) bool { return strings.EqualFold(label, verdict) })
		}):
			obstacle = "the adjudicator left it for a person"
		case time.Since(record.At) >= askpolicy.DefaultAdjudicatorWait:
			obstacle = fmt.Sprintf("the adjudicator recorded no ruling in %d hours", int(askpolicy.DefaultAdjudicatorWait/time.Hour))
		default:
			return false, nil
		}
		c.markStuck(ctx, full, item.Number, "adjudication-hand-off", askpolicy.Outcome{
			State: askpolicy.StateStuck,
			Stuck: &askpolicy.Stuck{Obstacle: obstacle, Tried: []string{"handed it to the adjudicator"}},
		})
		if !c.wearsLabel(ctx, full, item.Number, askpolicy.LabelStuck) {
			// markStuck tells the owner once per process; only the write is
			// tried again. The hand-off record stays until it lands.
			if err := c.AddLabels(ctx, full, item.Number, []string{askpolicy.LabelStuck}); err != nil { // writeback:gated the gate's own stuck record
				return false, err
			}
		}
	}
	// Keyed to this hand-off: the same label comes off again after the next one.
	observed := record.At.UTC().Format(time.RFC3339)
	if err := c.removeLabelObserved(ctx, full, item.Number, askpolicy.LabelAdjudicating, observed); err != nil { // writeback:gated the gate's own hand-off record
		return false, err
	}
	notifyItemRefresh(full, item.Number, item.Type == "pr")
	return stuck, nil
}
