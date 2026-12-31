package automerge

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// The line for a merge train (hivecommons/hive#28920). On a base the hive lands
// with trains, a ready pull request used to get Tide's labels, or an owner's
// approval, and merged alone within the minute, so no two were ever ready
// together. It now stands in line first: it wears the hold label
// (automerge_train_pull_request_hold.go), which keeps another merger off it,
// while the lanes look for a partner.
//
// It does not stand there for ever. partner_wait bounds it, one clock per
// commit: it starts when the hive reads the commit ready and stands still
// while a train is open, because the pull request waits for that train and not
// for a partner. When it runs out the hold label comes off and the pull
// request goes on alone, by the path it would have taken without trains.

// trainPRPartnerReason is the lane's reason for a ready pull request with no
// partner yet.
const trainPRPartnerReason = prstage.AutoMergeReasonTrainPRPrefix + ":waits-for-partner"

// trainLineMax bounds the line's memory; past it the places are forgotten and
// taken again on the next pass.
const trainLineMax = 4096

// trainLinePlace is one pull request's place in the line, at one commit.
type trainLinePlace struct {
	head string
	// readyAt is when the hive first read the commit ready; zero before that
	// and while a train is open.
	readyAt time.Time
	// checkedAt is when its checks were last read for readyAt.
	checkedAt time.Time
}

// trainLineKey is the line's key for a pull request.
func trainLineKey(owner, repo string, number int) string {
	return trainPREjectionKey(owner, repo, number)
}

// trainLinePlaceOf is number's place at head; ok is false when it has none.
func (c *Engine) trainLinePlaceOf(owner, repo string, number int, head string) (trainLinePlace, bool) {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	p, ok := st.line[trainLineKey(owner, repo, number)]
	return p, ok && head != "" && strings.EqualFold(p.head, head)
}

// trainLineTake gives number a place at head, keeping the clock of the place it
// has there. ready says the hive has just read the commit ready.
func (c *Engine) trainLineTake(owner, repo string, number int, head string, ready bool) {
	p, _ := c.trainLinePlaceOf(owner, repo, number, head)
	p.head = head
	if ready && p.readyAt.IsZero() {
		p.readyAt = c.clock()
	}
	c.trainLineSet(owner, repo, number, p)
}

func (c *Engine) trainLineSet(owner, repo string, number int, p trainLinePlace) {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.line == nil || len(st.line) >= trainLineMax {
		st.line = map[string]trainLinePlace{}
	}
	st.line[trainLineKey(owner, repo, number)] = p
}

// trainLineOver reports that number waited partner_wait for a partner at head
// and goes alone now. It only reads the clock.
func (c *Engine) trainLineOver(owner, repo string, number int, head string) bool {
	wait := c.trainPRPolicy().PartnerWait
	p, ok := c.trainLinePlaceOf(owner, repo, number, head)
	return wait > 0 && ok && !p.readyAt.IsZero() && c.clock().Sub(p.readyAt) >= wait
}

// trainMayRide reports whether pr may stand in line at all: a person must not
// merge it, and it is not a fork, whose code a train does not run.
func (c *Engine) trainMayRide(pr *gh.PullRequest) bool {
	return pr.GetState() == "open" && !pr.GetDraft() && !c.isForkPR(pr) && selfSatisfyExcludedLabel(labelNames(pr.Labels)) == ""
}

// trainLineStands reports whether pr stands in line on a base trains land: it
// has a place at its commit, or it wears both of Tide's labels, whoever put
// them there.
func (c *Engine) trainLineStands(owner, repo string, pr *gh.PullRequest) bool {
	if c.trainPRPolicy().PartnerWait <= 0 || !c.trainMayRide(pr) {
		return false
	}
	if _, ok := c.trainLinePlaceOf(owner, repo, pr.GetNumber(), pr.GetHead().GetSHA()); ok {
		return true
	}
	labels := labelNames(pr.Labels)
	return hasLabel(labels, selfSatisfyLGTMLabel) && hasLabel(labels, selfSatisfyApprovedLabel)
}

// trainLineHolds reports whether pr, which stands in line or is ready, is still
// held for a train: not when its wait is over, and not when it may land beside
// the train that is open. It moves the clock: off while a train is open, on
// once the commit's checks read green.
func (c *Engine) trainLineHolds(ctx context.Context, owner, repo string, pr *gh.PullRequest, open *trainPRSession) bool {
	policy := c.trainPRPolicy()
	if policy.PartnerWait <= 0 {
		return true
	}
	number, head := pr.GetNumber(), pr.GetHead().GetSHA()
	p, _ := c.trainLinePlaceOf(owner, repo, number, head)
	p.head = head
	if open != nil {
		p.readyAt, p.checkedAt = time.Time{}, time.Time{}
		c.trainLineSet(owner, repo, number, p)
		return !c.trainPRLandsBeside(ctx, nil, owner, repo, open, pr)
	}
	if now := c.clock(); p.readyAt.IsZero() && (p.checkedAt.IsZero() || now.Sub(p.checkedAt) >= policy.checkEvery()) {
		p.checkedAt = now
		st, _, err := c.commitCIForPRSkipping(ctx, owner, repo, pr.GetBase().GetRef(), head, number, time.Time{}, nil, nil)
		if err == nil && st.Green {
			p.readyAt = now
		}
	}
	c.trainLineSet(owner, repo, number, p)
	return !c.trainLineOver(owner, repo, number, head)
}

// trainLineWaits is the lane's reason to hold a ready front that has no
// partner, "" when it goes alone.
func (c *Engine) trainLineWaits(owner, repo string, pr *gh.PullRequest) string {
	if c.trainPRPolicy().PartnerWait <= 0 || !c.trainMayRide(pr) {
		return ""
	}
	number, head := pr.GetNumber(), pr.GetHead().GetSHA()
	c.trainLineTake(owner, repo, number, head, true)
	if c.trainLineOver(owner, repo, number, head) {
		return ""
	}
	return trainPRPartnerReason
}

// trainLineAdmit puts pr in line instead of handing it to another merger: it
// takes its place and wears the hold label. ready says the hive has read the
// commit ready. False means the pull request keeps the ordinary path: trains do
// not land its base, a person merges it, the hive may not label it, it lands
// beside the open train, or its wait is over.
func (c *Engine) trainLineAdmit(ctx context.Context, owner, repo string, pr *gh.PullRequest, ready bool) bool {
	base := pr.GetBase().GetRef()
	if c.trainPRPolicy().PartnerWait <= 0 || !c.trainPRLandsBase(owner, repo, base) || !c.trainMayRide(pr) {
		return false
	}
	writer, ok := c.transport.(trainHoldLabelWriter)
	full, number, head := owner+"/"+repo, pr.GetNumber(), pr.GetHead().GetSHA()
	if !ok || head == "" || c.trainLineOver(owner, repo, number, head) || !c.trainHoldLabelable(ctx, full, pr) {
		return false
	}
	if open := c.trainPRSessionFor(trainPRSessionKey(owner, repo, base)); open != nil && c.trainPRLandsBeside(ctx, nil, owner, repo, open, pr) {
		return false
	}
	if !trainHoldWorn(pr) {
		if err := writer.AddLabelsFresh(ctx, full, number, hgithub.TrainTideHoldLabel); err != nil { // writeback:gated - trainHoldLabelable asked the gate for this pull request above
			c.warn("merge train: the pull request could not be put in line and takes the ordinary path", "repo", full, "pr", number, "error", err)
			return false
		}
		c.noteTrainHoldLabelled(owner, repo, true)
	}
	c.trainLineTake(owner, repo, number, head, ready)
	c.info("merge train: pull request put in line", "repo", full, "pr", number, "head", head, "goes_alone_after", c.trainPRPolicy().PartnerWait)
	return true
}

// AdmitApprovedToTrain puts an approved pull request in line for a merge train
// before its approval is written to the forge, so the approval's labels do not
// hand it to another merger (hgithub.Client.SetTrainAdmission). False means the
// approval takes the ordinary path.
func (c *Engine) AdmitApprovedToTrain(ctx context.Context, displayRepo string, number int) bool {
	if !c.ready() || c.observeOnly || c.trainPRPolicy().PartnerWait <= 0 {
		return false
	}
	owner, repo := c.transport.SplitRepo(displayRepo)
	if !c.trainPRPolicy().repoAllowed(owner + "/" + repo) {
		return false
	}
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:train_admission"), owner, repo, number)
	if err != nil {
		c.warn("merge train: an approved pull request could not be read, so it takes the ordinary path", "repo", owner+"/"+repo, "pr", number, "error", err)
		return false
	}
	return c.trainLineAdmit(ctx, owner, repo, pr, false)
}
