package github

import (
	"context"
	"fmt"
	"sort"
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
	// Outside is true when Number is not in the train, but merging it now
	// would change what the train's checks prove.
	Outside bool
}

func (e *TrainHoldError) Error() string {
	if e.Outside {
		return fmt.Sprintf("train-pr:open#%d: merging #%d now would void the open train pull request; it waits until the train has landed or closed", e.Train, e.Number)
	}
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
	c.noteTrainPRLocked(key, number)
	c.noteEngineTrainPRLocked(key, number)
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

// A train pull request carries other pull requests to the base. Its members are
// the merges; it is not one, so the merged ledger and the merge counts leave it
// out (hivecommons/hive#28301).

// trainPRBodyMark opens the marker the engine writes into a train pull
// request's body.
const trainPRBodyMark = "<!-- hive-train {"

// noteTrainPullRequest remembers number when its head branch or body says it is
// a train pull request, and reports whether it is. A head branch in the
// reserved namespace is the engine's own marking — only it writes those
// branches — so it seeds the engine-vouched record too, but only for a pull
// request the hive itself authored in the repository: the head ref is read
// from any pull request the webhook refreshes, and one a person or a fork
// opened on a borrowed name must not quiet its own CI-failure kick
// (hivecommons/hive#28351). The body marker alone seeds the broad record
// only, because anyone can paste it into a pull request body.
func (c *Client) noteTrainPullRequest(repo string, number int, headRef, body string, hiveAuthored, fromFork bool) bool {
	if c == nil || number <= 0 {
		return false
	}
	key := c.stackRepoKey(repo)
	if strings.HasPrefix(headRef, TrainPRBranchPrefix) {
		c.stacked.mu.Lock()
		defer c.stacked.mu.Unlock()
		c.noteTrainPRLocked(key, number)
		if hiveAuthored && !fromFork {
			c.noteEngineTrainPRLocked(key, number)
		}
		return true
	}
	if strings.Contains(body, trainPRBodyMark) {
		c.stacked.mu.Lock()
		defer c.stacked.mu.Unlock()
		c.noteTrainPRLocked(key, number)
		return true
	}
	return c.IsTrainPullRequest(repo, number)
}

// noteTrainPRLocked is noteTrainPullRequest for a caller that knows. It holds
// stacked.mu.
func (c *Client) noteTrainPRLocked(key string, number int) {
	if c.stacked.trainPRs == nil {
		c.stacked.trainPRs = map[string]map[int]bool{}
	}
	if c.stacked.trainPRs[key] == nil {
		c.stacked.trainPRs[key] = map[int]bool{}
	}
	c.stacked.trainPRs[key][number] = true
}

// noteEngineTrainPRLocked remembers number as a train pull request the
// engine itself vouches for. It holds stacked.mu.
func (c *Client) noteEngineTrainPRLocked(key string, number int) {
	if c.stacked.engineTrainPRs == nil {
		c.stacked.engineTrainPRs = map[string]map[int]bool{}
	}
	if c.stacked.engineTrainPRs[key] == nil {
		c.stacked.engineTrainPRs[key] = map[int]bool{}
	}
	c.stacked.engineTrainPRs[key][number] = true
}

// IsTrainPullRequest reports whether repo#number is a train pull request this
// process has seen, open or finished.
func (c *Client) IsTrainPullRequest(repo string, number int) bool {
	if c == nil {
		return false
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	return c.stacked.trainPRs[key][number]
}

// IsEngineTrainPullRequest reports whether repo#number is a train pull
// request the engine itself recorded (SetOpenTrain) or saw on a head branch
// in the reserved hive-train-pr/ namespace — not one whose body alone
// carries the train marker, which anyone can paste. The webhook's
// CI-failure suppression keys on this rather than on IsTrainPullRequest, so
// a lane cannot quiet its own kick by writing the marker into its pull
// request body (hivecommons/hive#28351).
func (c *Client) IsEngineTrainPullRequest(repo string, number int) bool {
	if c == nil {
		return false
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	return c.stacked.engineTrainPRs[key][number]
}

// noteTrainMergers remembers the train pull requests in a closed listing and
// adds who merged each one, by its merge commit. GitHub gives every member the
// train's merge commit and names no merger for it, so without this a merge the
// hive made reads as nobody's.
func (c *Client) noteTrainMergers(ctx context.Context, owner, repo string, prs []*gh.PullRequest, mergers map[string]string) {
	for _, pr := range prs {
		sha := pr.GetMergeCommitSHA()
		if !c.noteTrainPullRequest(owner+"/"+repo, pr.GetNumber(), pr.GetHead().GetRef(), pr.GetBody(),
			c.IsHiveAuthorLogin(safeGetLogin(pr.GetUser())), pullRequestIsFromFork(pr)) || pr.GetMergedAt().IsZero() || sha == "" || mergers[sha] != "" {
			continue
		}
		mergers[sha] = c.prTerminalMergedBy(ctx, owner, repo, pr)
	}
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

// parkMergeRequestForTrain keeps a merge request that an open train pull
// request holds (a member's, or one that would void the train) queued without
// spending an attempt. The train's own
// time limit bounds the wait.
func (c *Client) parkMergeRequestForTrain(path string, req MergeRequest, attempts int, hold *TrainHoldError, nowFn func() time.Time) {
	now := nowFn()
	c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts - 1, Error: hold.Error(), At: now.UTC().Format(time.RFC3339)})
	c.putMergeRequestState(req.Repo, req.Number, mergeRequestPRState{
		SHA: req.ExpectSHA, Attempts: attempts - 1, NextPollAt: now.Add(mergeCIPendingDelay(0)), Reason: hold.Error(), At: now,
	})
	c.info("merge-request watcher: request waits for the open train pull request", "repo", req.Repo, "number", req.Number, "train", hold.Train, "agent", req.Agent)
}

// trainServing is the merge engine's own last word on the train pull request
// of one base: whether it serves the base, why not, and the batch size it
// uses. The engine writes it on every lane pass, so the dashboard shows what
// the engine does and not what the saved setting says
// (hivecommons/hive#27656).
type trainServing struct {
	served bool
	why    string
	batch  int
	at     time.Time
	choice string
}

// TrainLive is how the merge train of one base is merging right now.
type TrainLive struct {
	Repo, Base string
	// Reported is false until the merge engine has passed over the base.
	Reported bool
	// Served is the engine's answer to "may a train pull request run here";
	// NotServedWhy is its reason when it may not.
	Served       bool
	NotServedWhy string
	// Choice says in one sentence whether the base merges in trains or one
	// at a time now, why, and where the number comes from; "" when merge
	// trains are off for the base or the engine's report is stale.
	Choice     string
	BatchSize  int
	ReportedAt time.Time
	// Stale is true when the engine's last report is older than
	// TrainServingTTL; Served is then false.
	Stale bool
	// Train is the open train pull request, 0 when none is under test, and
	// Members the pull requests it carries, lowest number first.
	Train   int
	Members []int
}

// SetTrainServing records the merge engine's answer for repo's base.
func (c *Client) SetTrainServing(repo, base string, served bool, why string, batch int) {
	if c == nil || strings.TrimSpace(base) == "" {
		return
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if c.stacked.serving == nil {
		c.stacked.serving = map[string]map[string]trainServing{}
	}
	if c.stacked.serving[key] == nil {
		c.stacked.serving[key] = map[string]trainServing{}
	}
	c.stacked.serving[key][base] = trainServing{served: served, why: strings.TrimSpace(why), batch: batch, at: time.Now()}
}

// SetTrainChoice records the merge engine's sentence on why repo's base merges
// in trains or one at a time now, "" when the setting does not cover the base.
func (c *Client) SetTrainChoice(repo, base, sentence string) {
	if c == nil {
		return
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	if sv, ok := c.stacked.serving[key][base]; ok {
		sv.choice = strings.TrimSpace(sentence)
		c.stacked.serving[key][base] = sv
	}
}

// TrainLive reports how the merge train of repo's base is merging right now.
func (c *Client) TrainLive(repo, base string) TrainLive {
	live := TrainLive{Repo: repo, Base: base}
	if c == nil {
		return live
	}
	key := c.stackRepoKey(repo)
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	return c.trainLiveLocked(key, base, live)
}

// TrainLiveAll lists every base the merge engine has reported on or that has
// an open train pull request, ordered by repository and base.
func (c *Client) TrainLiveAll() []TrainLive {
	if c == nil {
		return nil
	}
	c.stacked.mu.Lock()
	defer c.stacked.mu.Unlock()
	seen := map[string]bool{}
	var out []TrainLive
	add := func(key, base string) {
		if id := key + "#" + base; !seen[id] {
			seen[id] = true
			out = append(out, c.trainLiveLocked(key, base, TrainLive{Repo: key, Base: base}))
		}
	}
	for key, bases := range c.stacked.serving {
		for base := range bases {
			add(key, base)
		}
	}
	for key, bases := range c.stacked.trains {
		for base := range bases {
			add(key, base)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Base < out[j].Base
	})
	return out
}

// trainLiveLocked fills live for the repository key and base. The caller
// holds stacked.mu.
func (c *Client) trainLiveLocked(key, base string, live TrainLive) TrainLive {
	if sv, ok := c.stacked.serving[key][base]; ok {
		live.Reported, live.Served, live.NotServedWhy, live.BatchSize, live.ReportedAt = true, sv.served, sv.why, sv.batch, sv.at
		live.Choice = sv.choice
		// The engine reports on every lane pass. A report older than
		// TrainServingTTL means the lanes stopped (the repository's
		// auto-merge went off, the hive is paused, a pass hangs): nothing
		// lands by train then, whatever the last report said, so it is not
		// read as serving (hivecommons/hive#27720).
		if age := trainServingNow().Sub(sv.at); age > TrainServingTTL {
			live.Stale, live.Choice = true, ""
			if live.Served {
				live.Served, live.NotServedWhy = false, fmt.Sprintf("the merge engine has not passed over this base for %s", age.Round(time.Minute))
			}
		}
	}
	if t, ok := c.stacked.trains[key][base]; ok {
		live.Train = t.number
		for n := range t.heads {
			live.Members = append(live.Members, n)
		}
		sort.Ints(live.Members)
	}
	return live
}

// TrainTideHoldLabel is the label a pull request wears while a merge train
// will land it (hivecommons/hive#27720). Prow Tide's query for the
// repository lists it under missingLabels, so Tide does not merge a pull
// request that wears it, whatever other labels it has. It is deliberately
// not a `do-not-merge/*` label: the hive reads every label of that family as
// a person's hold and would park the pull request it is trying to land.
const TrainTideHoldLabel = "lands-with-merge-train"

// TrainServingTTL is how long the merge engine's last word on a base is
// believed. The engine reports on every lane pass, a few minutes apart at
// most; past this the lanes are taken to have stopped.
const TrainServingTTL = 15 * time.Minute

// trainServingNow is the clock the serving reports are aged against; tests
// replace it.
var trainServingNow = time.Now

// TrainLandsBase reports whether the merge engine lands repo's base with
// train pull requests right now: its last report is recent, and it serves
// the base or has a train pull request open there. With no recent report
// (a restart before the first lane pass, lanes that stopped) nothing lands
// by train and the answer is no.
func (c *Client) TrainLandsBase(repo, base string) bool {
	if strings.TrimSpace(base) == "" {
		return false
	}
	live := c.TrainLive(repo, base)
	return live.Reported && !live.Stale && (live.Served || live.Train > 0)
}

// SetTrainAdmission installs the merge engine's answer to "put this approved
// pull request in line for a merge train" (automerge.Engine.AdmitApprovedToTrain).
// True means it stands in line and wears TrainTideHoldLabel; nil or false keeps
// the ordinary path. Call it before the relays start, like
// SetMergeRequestPolicyGate.
func (c *Client) SetTrainAdmission(admit func(ctx context.Context, repo string, number int) bool) {
	if c != nil {
		c.trainAdmission = admit
	}
}

// AdmitToTrain puts an approved pull request in line for a merge train where
// the hive lands its base with trains, and reports whether it did. An approval
// asks before it writes a label or a command another merger acts on
// (hivecommons/hive#28920).
func (c *Client) AdmitToTrain(ctx context.Context, repo string, number int) bool {
	return c != nil && c.trainAdmission != nil && c.trainAdmission(ctx, repo, number)
}
