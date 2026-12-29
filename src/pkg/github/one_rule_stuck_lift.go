package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The stuck record is lifted by news from outside the hive
// (hivecommons/hive#27747): a push to the pull request or a person's comment
// made after the item got stuck puts it back in the lanes. Only labels the
// hive's own account applied come off; a label a person applied is their
// hold, and so is an item a person has since steered with a `/hive` command.

// AuditStuckLifted is the audit action of each item the sweep puts back.
const AuditStuckLifted = "one_rule_stuck_lifted"

// stuckHeadsFile keeps the head each stuck pull request had when the sweep
// last saw it, so a push of commits older than the stuck record still counts.
const stuckHeadsFile = "one-rule-stuck-heads.json"

// SweepStuckLifts lifts the stuck record from every open item that has had a
// push or a person's comment since it got stuck, and returns those items as
// "owner/repo#number". It acts only in enforce mode, the one mode that writes
// the record. dataDir "" means the default. An item that cannot be read is
// left as it is and reported in the error.
func (c *Client) SweepStuckLifts(ctx context.Context, dataDir string) ([]string, error) {
	if c == nil || c.client == nil || c.OneRuleMode() != config.OneRuleModeEnforce {
		return nil, nil
	}
	if strings.TrimSpace(dataDir) == "" {
		dataDir = defaultHiveHoldMigrationDataDir
	}
	path := filepath.Join(dataDir, stuckHeadsFile)
	heads := map[string]string{}
	if data, err := os.ReadFile(path); err == nil {
		// An unreadable ledger is rebuilt: the commit date still answers.
		if json.Unmarshal(data, &heads) != nil {
			heads = map[string]string{}
		}
	}
	next := map[string]string{}
	var lifted []string
	var errs []error
	for _, repo := range c.getRepos() {
		owner, name := c.splitRepo(repo)
		items, err := c.openRepoItemsWithLabel(ctx, owner, name, askpolicy.LabelStuck)
		if err != nil {
			errs = append(errs, err)
			prefix := strings.ToLower(owner+"/"+name) + "#"
			for key, sha := range heads {
				if strings.HasPrefix(key, prefix) {
					next[key] = sha
				}
			}
			continue
		}
		for _, item := range items {
			ref := item.Repo + "#" + strconv.Itoa(item.Number)
			key := strings.ToLower(ref)
			done, head, err := c.liftStuckItem(ctx, owner, name, item, heads[key])
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", ref, err))
				// Keep the head the cause was read against, so it is found
				// again on the next pass.
				head = heads[key]
			}
			if done {
				lifted = append(lifted, ref)
			} else if head != "" {
				next[key] = head
			}
		}
	}
	if len(next) > 0 || len(heads) > 0 {
		data, err := json.Marshal(next)
		if err == nil {
			err = os.WriteFile(path, data, 0o600)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return lifted, errors.Join(errs...)
}

// liftStuckItem puts one stuck item back in the lanes when something happened
// to it from outside. seen is the head recorded for it on an earlier pass;
// head is the one it has now ("" for an issue).
func (c *Client) liftStuckItem(ctx context.Context, owner, repo string, item HiveHoldMigrationItem, seen string) (lifted bool, head string, err error) {
	for _, label := range item.Labels {
		// These keep a pull request out of the merge lanes for reasons news
		// about the item does not settle.
		if strings.EqualFold(label, prstage.SupersessionPendingLabel) ||
			(c.sentinelAlertLabel() != "" && strings.EqualFold(label, c.sentinelAlertLabel())) {
			return false, seen, nil
		}
	}
	events, err := c.listIssueLabelEvents(ctx, owner, repo, item.Number)
	if err != nil {
		return false, seen, err
	}
	stuck, ok := lastLabeledEvent(events, askpolicy.LabelStuck)
	if !ok || !c.isHiveAccount(stuck.Actor) {
		return false, seen, nil
	}
	var parks, stageParks []string
	for _, label := range item.Labels {
		if !askpolicy.IsParkLabel(label) && (!c.isParkingLabel(label) || strings.EqualFold(label, issueBlockedLabel)) {
			continue
		}
		if applied, ok := lastLabeledEvent(events, label); !ok || !c.isHiveAccount(applied.Actor) {
			return false, seen, nil
		}
		if stagelabels.IsStageLabel(label) {
			stageParks = append(stageParks, label)
		} else {
			parks = append(parks, label)
		}
	}

	comments, err := c.listIssueCommentsSince(ctx, owner, repo, item.Number, stuck.At)
	if err != nil {
		return false, seen, err
	}
	cause := ""
	for _, cm := range comments {
		if cm == nil || !cm.GetCreatedAt().Time.After(stuck.At) || c.isHiveAccount(cm.GetUser()) {
			continue
		}
		if personSteered(cm.GetBody()) {
			return false, seen, nil
		}
		if c.isHumanAuthor(cm.GetUser()) && personCommentIsReply(cm.GetBody()) && !HasAttributionTrailer(cm.GetBody()) {
			cause = "comment by " + cm.GetUser().GetLogin()
		}
	}
	if item.Type == "pr" {
		var pushed bool
		head, pushed, err = c.pushedSinceStuck(ctx, owner, repo, item.Number, seen, stuck.At)
		if err != nil {
			return false, seen, err
		}
		if pushed {
			cause = "push of " + shortSHA(head)
		}
	}
	if cause == "" {
		return false, head, nil
	}

	full := owner + "/" + repo
	// Keyed to this stuck episode: the same label comes off again the next
	// time the item gets stuck.
	observed := stuck.At.UTC().Format(time.RFC3339)
	for _, label := range parks {
		if err := c.removeLabelObserved(ctx, full, item.Number, label, observed); err != nil { // writeback:gated lifts only the hive's own park
			return false, head, err
		}
	}
	if len(stageParks) > 0 {
		ref := c.IssueStageRef(full, item.Number)
		if item.Type == "pr" {
			ref = c.PRStageRef(full, item.Number)
		}
		// The stage engine is the one writer of its labels.
		_, still, err := c.submitUnparkAndVerify(ctx, ref, "hive", stageParks)
		if err != nil {
			return false, head, err
		}
		if len(still) > 0 {
			return false, head, nil
		}
	}
	if err := c.removeLabelObserved(ctx, full, item.Number, askpolicy.LabelStuck, observed); err != nil { // writeback:gated the gate's own stuck record
		return false, head, err
	}
	c.forgetStuck(full, item.Number)
	notifyItemRefresh(full, item.Number, item.Type == "pr")
	if h := c.oneRuleHooks(); h.Audit != nil {
		h.Audit(AuditRecord{Action: AuditStuckLifted, Detail: "cause=" + strconv.Quote(cause), Repo: full, Target: item.Number})
	}
	return true, head, nil
}

// pushedSinceStuck reports the pull request's head and whether somebody
// outside the hive put it there after the item got stuck. The hive's own
// head commits (a branch update, a worker's fix) do not count.
func (c *Client) pushedSinceStuck(ctx context.Context, owner, repo string, number int, seen string, stuckAt time.Time) (head string, pushed bool, err error) {
	pr, _, err := c.client.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		return "", false, err
	}
	head = pr.GetHead().GetSHA()
	if head == "" || head == seen {
		return head, false, nil
	}
	commit, _, err := c.client.Repositories.GetCommit(ctx, owner, repo, head, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return "", false, err
	}
	if seen == "" && !commit.GetCommit().GetCommitter().GetDate().Time.After(stuckAt) {
		return head, false, nil
	}
	return head, !c.isHiveAccount(commit.GetAuthor()), nil
}
