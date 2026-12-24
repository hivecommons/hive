package github

import (
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Open train pull requests, as the merge engine recorded them
// (hivecommons/hive#26761). While one is open its members land through it:
// a hive path that merges a member alone, or moves its head, throws the
// running checks away. The engine owns the record; the merge relay, the
// branch updates, the forge adapter and the fix-work lanes only ask.
//
// The record is in memory. After a restart it is empty until the engine
// reads the open train pull request back from GitHub on its first lane pass.

// openTrain is one open train pull request on a base.
type openTrain struct {
	number int
	// heads maps each member to the head the train carries.
	heads map[int]string
}

// TrainHoldError refuses a write that would void an open train pull request.
type TrainHoldError struct {
	// Train is the open train pull request, Number the refused one.
	Train, Number int
}

func (e *TrainHoldError) Error() string {
	return fmt.Sprintf("train-pr:open#%d: #%d belongs to an open train pull request, which lands it", e.Train, e.Number)
}

// SetOpenTrain records the open train pull request on repo's base and the
// head it carries for each member. A number below 1 clears the base.
func (c *Client) SetOpenTrain(repo, base string, number int, members map[int]string) {
	if c == nil {
		return
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if number < 1 {
		delete(c.stacked.trains[key], base)
		return
	}
	if c.stacked.trains == nil {
		c.stacked.trains = map[string]map[string]openTrain{}
	}
	if c.stacked.trains[key] == nil {
		c.stacked.trains[key] = map[string]openTrain{}
	}
	heads := make(map[int]string, len(members))
	for n, head := range members {
		heads[n] = strings.TrimSpace(head)
	}
	c.stacked.trains[key][base] = openTrain{number: number, heads: heads}
}

// TrainHold reports the open train pull request that repo#number is, or is a
// member of. The member's head is not asked: one that moved still voids the
// train when it merges, until the engine closes it.
func (c *Client) TrainHold(repo string, number int) (train int, held bool) {
	if c == nil || number <= 0 {
		return 0, false
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	for _, t := range c.stacked.trains[key] {
		if _, member := t.heads[number]; member || t.number == number {
			return t.number, true
		}
	}
	return 0, false
}

// trainHoldError is TrainHold as an error, nil when nothing holds.
func (c *Client) trainHoldError(repo string, number int) error {
	if train, held := c.TrainHold(repo, number); held {
		return &TrainHoldError{Train: train, Number: number}
	}
	return nil
}

// trainCarriedLocked is CarriedIn's answer for a member of an open train
// pull request at the head the train carries. The caller holds stacked.mu.
func (c *Client) trainCarriedLocked(key string, number int, headSHA string) (CarriedPR, bool) {
	for _, t := range c.stacked.trains[key] {
		head, member := t.heads[number]
		if !member {
			continue
		}
		if h := strings.TrimSpace(headSHA); h != "" && head != "" && !strings.EqualFold(h, head) {
			return CarriedPR{}, false
		}
		return CarriedPR{Stack: t.number, Signal: StackSignalHead, HeadSHA: head}, true
	}
	return CarriedPR{}, false
}

// withTrainMembers adds the members of open train pull requests to an
// enumeration's carried set, so no repair list offers them before head
// containment is next worked out. carried itself is left alone: it is the
// detector's cached answer.
func (c *Client) withTrainMembers(repo string, prs []*gh.PullRequest, carried map[int]CarriedPR) map[int]CarriedPR {
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if len(c.stacked.trains[key]) == 0 {
		return carried
	}
	out := make(map[int]CarriedPR, len(carried))
	for n, cp := range carried {
		out[n] = cp
	}
	for _, pr := range prs {
		if cp, ok := c.trainCarriedLocked(key, pr.GetNumber(), prHeadSHA(pr)); ok {
			out[pr.GetNumber()] = cp
		}
	}
	return out
}

// parkMergeRequestForTrain keeps a merge request for a member of an open
// train pull request queued without spending an attempt. The train's own
// time limit bounds the wait.
func (c *Client) parkMergeRequestForTrain(path string, req MergeRequest, attempts int, hold *TrainHoldError, nowFn func() time.Time) {
	now := nowFn()
	c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts - 1, Error: hold.Error(), At: now.UTC().Format(time.RFC3339)})
	c.putMergeRequestState(req.Repo, req.Number, mergeRequestPRState{
		SHA: req.ExpectSHA, Attempts: attempts - 1, NextPollAt: now.Add(mergeCIPendingDelay(0)), Reason: hold.Error(), At: now,
	})
	c.info("merge-request watcher: request waits for the open train pull request", "repo", req.Repo, "number", req.Number, "train", hold.Train, "agent", req.Agent)
}
