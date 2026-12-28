package automerge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// Train pull request (hivecommons/hive#26268), engine side.
//
// On a base with no usable native merge queue, a merge train's ready
// members land as ONE pull request instead of one front at a time: the
// hive builds a branch that merges the members' exact heads onto the
// current base tip in train order (GitHub's own "Merge a branch"
// endpoint, so no local mirror of the repositories it watches is
// needed), opens one pull request from it, lets the base's own required
// checks and review rules judge that combined branch, and merges it with
// a merge commit — GitHub then marks every member's pull request merged,
// because each member's exact head commit became an ancestor of the
// base. No member branch gets a new head: the current-base refresh a
// behind member would otherwise pay is the merge the train branch
// already made, and it is tested on exactly the tree the base will have.
//
// The batch is the train's first k ready members (batch_size, default 5,
// capped at 8). A train of one gains nothing and merges the ordinary
// way. A failed check on the train pull request is bisected — the batch
// is halved, rebuilt and retested, until one member fails alone and
// leaves the train as `required-check-failing:<check>` — bounded by
// max_builds, past which the base goes back to the one-front-at-a-time
// drain. An outside merge that moves the base voids the proof; the train
// pull request is closed and rebuilt from the new tip. A train pull
// request that cannot finish its checks within proof_ttl gives the base
// back the same way.
//
// Off by default and opt-in per repository and base
// (auto_merge.train_pull_request). The native merge queue always wins
// where it is enabled for the base, and a base GitHub refuses direct
// merges on as merge-queue-only is not served either. The members keep
// their train seats and their lane verdicts; while a train pull request
// is open they park at stage 100 with `train-pr:open#<n>` instead of
// `merge-train:queued-behind`, and the front is held at the merge point
// by the same reason, so no lane merges anything on the base while the
// proof is in flight (any landing would void it).
//
// Per-member policy the base's own checks cannot judge on a combined
// branch — DCO, changelog fragments, sign-off, holds, an open change
// request — is verified by the hive on every member's exact head both
// before the train pull request is built and again before it is merged,
// because GitHub then evaluates only the train pull request.

// Mirrors of the config defaults (config.TrainPullRequestAutoMergeConfig
// owns the YAML shape; the engine does not import the config package).
const (
	// DefaultTrainPullRequestBatchSize mirrors
	// config.DefaultTrainPullRequestBatchSize.
	DefaultTrainPullRequestBatchSize = 5
	// MaxTrainPullRequestBatchSize mirrors
	// config.MaxTrainPullRequestBatchSize.
	MaxTrainPullRequestBatchSize = 8
	// DefaultTrainPullRequestMaxBuilds mirrors
	// config.DefaultTrainPullRequestMaxBuilds.
	DefaultTrainPullRequestMaxBuilds = 8
	// DefaultTrainPullRequestProofTTL mirrors
	// config.DefaultTrainPullRequestProofTTL.
	DefaultTrainPullRequestProofTTL = 90 * time.Minute
	// DefaultTrainPullRequestCheckEvery mirrors
	// config.DefaultTrainPullRequestCheckEvery.
	DefaultTrainPullRequestCheckEvery = 3 * time.Minute
)

// Cooldowns: how long a base stops using the train pull request after a
// build failure or a disbanded bisection (short) and after a proof that
// never finished (long, the same shape as the throwaway-stack fallback).
const (
	trainPRCooldownBuild = time.Hour
	trainPRCooldownProof = 6 * time.Hour
)

// trainPRTransport is the GitHub surface the train pull request needs.
// The Client implements it; tests wrap c.transport with a fake.
type trainPRTransport interface {
	CreateTrainBranch(ctx context.Context, repo, branch, sha string) error
	DeleteTrainBranch(ctx context.Context, repo, branch string) error
	ReadBranchSHA(ctx context.Context, repo, branch string) (string, error)
	MergeIntoTrainBranch(ctx context.Context, repo, branch, head, message string) (string, error)
	OpenTrainPullRequest(ctx context.Context, repo, branch, base, title, body string) (int, error)
	ReadTrainPullRequest(ctx context.Context, repo string, number int) (*gh.PullRequest, error)
	MergeTrainPullRequest(ctx context.Context, repo string, number int, head string) (string, error)
	CloseTrainPullRequest(ctx context.Context, repo string, number int) error
	ListOpenTrainPullRequests(ctx context.Context, repo, base string) ([]*gh.PullRequest, error)
	ReadAllowMergeCommit(ctx context.Context, repo string) (bool, error)
}

// TrainPullRequestPolicy is the live auto_merge.train_pull_request.*
// policy (hivecommons/hive#26268). The zero value is OFF: no lane builds,
// adopts, reconciles or merges a train pull request, so a hive that never
// sets it keeps the one-front-at-a-time drain.
type TrainPullRequestPolicy struct {
	// Enabled turns the train pull request on.
	Enabled bool
	// Repos is the lower-cased owner/repo allow-list; empty means every
	// watched repository once Enabled.
	Repos map[string]bool
	// Bases is an optional exact owner/repo#base allow-list, preserving
	// branch case.
	Bases map[string]bool
	// BatchSize is k, the members one train pull request carries.
	BatchSize int
	// MaxBuilds bounds the builds (bisection included) per train.
	MaxBuilds int
	// ProofTTL bounds how long a train pull request may wait for checks.
	ProofTTL time.Duration
	// CheckEvery bounds how often an open train pull request is re-read.
	CheckEvery time.Duration
}

func (p TrainPullRequestPolicy) repoAllowed(repo string) bool {
	if !p.Enabled {
		return false
	}
	if len(p.Repos) == 0 {
		return true
	}
	return p.Repos[strings.ToLower(strings.TrimSpace(repo))]
}

func (p TrainPullRequestPolicy) baseAllowed(repo, base string) bool {
	return p.repoAllowed(repo) && (p.Bases == nil || p.Bases[strings.ToLower(strings.TrimSpace(repo))+"#"+base])
}

func (p TrainPullRequestPolicy) batchSize() int {
	if p.BatchSize <= 0 {
		return DefaultTrainPullRequestBatchSize
	}
	return min(p.BatchSize, MaxTrainPullRequestBatchSize)
}

func (p TrainPullRequestPolicy) maxBuilds() int {
	if p.MaxBuilds <= 0 {
		return DefaultTrainPullRequestMaxBuilds
	}
	return p.MaxBuilds
}

func (p TrainPullRequestPolicy) proofTTL() time.Duration {
	if p.ProofTTL <= 0 {
		return DefaultTrainPullRequestProofTTL
	}
	return p.ProofTTL
}

func (p TrainPullRequestPolicy) checkEvery() time.Duration {
	if p.CheckEvery <= 0 {
		return DefaultTrainPullRequestCheckEvery
	}
	return p.CheckEvery
}

// trainPRSession is one open train pull request: the members it carries
// at the heads it pinned, the base tip it was built on, and its
// bisection budget. It lives in memory; a restarted hive adopts the open
// pull request back from GitHub through its marker comment.
type trainPRSession struct {
	Number  int
	Branch  string
	Base    string
	BaseSHA string
	HeadSHA string
	Members []trainPRMemberRef
	// BisectFrom names the red batch this session's members were halved
	// out of, and BisectCheck the check that failed on that batch. When
	// this session merges green, the batch members it does not carry are
	// the culprits — found without another build
	// (hivecommons/hive#27720).
	BisectFrom  []trainPRMemberRef
	BisectCheck string
	// Builds counts the train pull requests built for this train (the
	// first plus every bisection rebuild).
	Builds   int
	BuiltAt  time.Time
	LastRead time.Time
}

// trainPRMemberRef pins one member: its PR number and exact head.
type trainPRMemberRef struct {
	PR   int    `json:"pr"`
	Head string `json:"head"`
}

// trainPRState is the in-memory train-pull-request bookkeeping. It lives in
// the sweep memory every engine over one client shares: the one-shot sweeps
// build a new engine per pass, and a cooldown or a proof clock kept on the
// engine was forgotten with it (hivecommons/hive#26719).
type trainPRState struct {
	mu sync.Mutex
	// sessions maps owner/repo#base to its open train pull request.
	sessions map[string]*trainPRSession
	// cooldowns maps owner/repo#base to when it may try again.
	cooldowns map[string]time.Time
	// adoptionAsked marks the bases whose open train pull requests this
	// process already listed.
	adoptionAsked map[string]bool
}

func (c *Engine) trainPRPolicy() TrainPullRequestPolicy {
	if c == nil || c.trainPullRequestPolicy == nil {
		return TrainPullRequestPolicy{}
	}
	return c.trainPullRequestPolicy()
}

// trainPRTransport returns the transport when it can build and land a
// train pull request.
func (c *Engine) trainPRTransport() trainPRTransport {
	if c == nil || c.transport == nil {
		return nil
	}
	t, ok := c.transport.(trainPRTransport)
	if !ok {
		return nil
	}
	return t
}

func trainPRSessionKey(owner, repo, base string) string {
	return strings.ToLower(owner+"/"+repo) + "#" + base
}

// trainPRSessionFor returns a copy of the base's open session: engines on
// other goroutines share the stored one, so a change goes back through
// trainPRSetSession or trainPRTouchSession.
func (c *Engine) trainPRSessionFor(key string) *trainPRSession {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.sessions[key]
	if s == nil {
		return nil
	}
	out := *s
	return &out
}

func (c *Engine) trainPRSetSession(key string, s *trainPRSession) {
	stored := *s
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sessions == nil {
		st.sessions = map[string]*trainPRSession{}
	}
	st.sessions[key] = &stored
	// Under the lock, so two lanes on one base cannot leave the client's
	// record and the session apart.
	c.publishOpenTrain(key, &stored)
}

// trainPRTouchSession records when the session's pull request was read.
func (c *Engine) trainPRTouchSession(key string, number int, at time.Time) {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	if s := st.sessions[key]; s != nil && s.Number == number {
		s.LastRead = at
	}
}

func (c *Engine) trainPRClearSession(key string) {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	delete(st.sessions, key)
	c.publishOpenTrain(key, nil)
}

func (c *Engine) trainPRCooldownUntil(key string) time.Time {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.cooldowns[key]
}

func (c *Engine) trainPRSetCooldown(key string, until time.Time) {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cooldowns == nil {
		st.cooldowns = map[string]time.Time{}
	}
	st.cooldowns[key] = until
}

// trainPRServesBase reports whether the train pull request may run on
// owner/repo#base: the policy allows it, the transport can build and
// land one, the native-queue hand-off does not own the base, GitHub has
// not refused direct merges on it as merge-queue-only, and the base is
// not in a cooldown.
func (c *Engine) trainPRServesBase(owner, repo, base string) bool {
	return c.trainPRNotServedWhy(owner, repo, base) == ""
}

// trainPRNotServedWhy names the first condition that keeps the train pull
// request off owner/repo#base, "" when the base is served.
func (c *Engine) trainPRNotServedWhy(owner, repo, base string) string {
	if c == nil || c.observeOnly {
		return "observe-only"
	}
	full := owner + "/" + repo
	if !c.trainPRPolicy().baseAllowed(full, base) {
		return "not in auto_merge.train_pull_request"
	}
	// A serialized repository merges through its lane, which returns before
	// the train pull request's routing: a head let past the current-base
	// gate for one would be merged untested on the tip. The strategy is asked
	// under both spellings of the repository, as the lanes use either.
	if qualified, _ := c.serializedLane(full); qualified {
		return "the serialized lane merges the repository"
	}
	if bare, _ := c.serializedLane(repo); bare {
		return "the serialized lane merges the repository"
	}
	// Where the native queue is enabled the queue owns the base: its
	// merge groups already test stacked entries with no new heads.
	if c.nativeQueuePolicy().baseAllowed(full, base) {
		return "the native merge queue serves the base"
	}
	// A base GitHub refuses direct merges on as merge-queue-only needs a
	// queue the hive cannot use; a train pull request would be refused
	// the same way.
	if c.mergeQueueBaseKnown(owner, repo, base) {
		return "GitHub accepts only merge-queue merges on the base"
	}
	if until := c.trainPRCooldownUntil(trainPRSessionKey(owner, repo, base)); until.After(c.clock()) {
		return "cooling down until " + until.UTC().Format(time.RFC3339)
	}
	return ""
}

// ---- pure planning ----

// trainPREligible is the train's maximal ready prefix: the seated
// members from the front, in order, that are not conflicting and not
// mid-refresh, stopping at the first member that is not. A strict prefix
// keeps the train's order: a member behind an ineligible one waits for
// the next batch rather than landing ahead of it.
func trainPREligible(g *mergeTrainGroup) []int {
	if g == nil {
		return nil
	}
	var out []int
	for _, n := range g.Order {
		m, ok := g.members[n]
		if !ok || !mergeTrainSeated(m) || m.Refreshing || mergeTrainDirty(m.MergeableState) {
			break
		}
		out = append(out, n)
	}
	return out
}

// trainPRBatch picks the first k of the eligible prefix as the train
// pull request's members, skipping the PRs in exclude (a bisection
// culprit in the same pass; the next pass's plan drops it through its
// required-check-failing verdict).
func (c *Engine) trainPRBatch(g *mergeTrainGroup, k int, exclude map[int]bool) []trainPRMemberRef {
	var out []trainPRMemberRef
	for _, n := range trainPREligible(g) {
		if exclude[n] {
			continue
		}
		m := g.members[n]
		out = append(out, trainPRMemberRef{PR: n, Head: m.HeadSHA})
		if len(out) >= k {
			break
		}
	}
	return out
}

// trainPRBisect halves a failed batch: the next train pull request
// carries the front half, so a culprit is narrowed in about log2(k)
// builds and the members ahead of it merge as soon as their half is
// green.
func trainPRBisect(members []trainPRMemberRef) []trainPRMemberRef {
	if len(members) < 2 {
		return members
	}
	half := (len(members) + 1) / 2
	return members[:half:half]
}

// ---- reasons ----

// trainPRMemberChecksRunning is trainPRMemberEligible's reason for a
// member whose own checks are running again on the same commit: an open
// train pull request waits for them instead of treating the member as
// having lost eligibility (hivecommons/hive#27720: a label event re-ran
// three label-triggered checks on a member for a minute, the train read
// them as not green and closed itself).
const trainPRMemberChecksRunning = "checks-running"

// trainPRComment posts one plain comment on a pull request of the plan's
// repository. The train pull request is the hive's own, so no writeback
// gate applies; a failure is logged at debug and never fatal — the close
// or the merge the comment accompanies must not fail on it.
func (c *Engine) trainPRComment(ctx context.Context, plan *mergeTrainPlan, number int, body string) {
	if c == nil || plan == nil || strings.TrimSpace(body) == "" {
		return
	}
	commenter, ok := c.transport.(issueCommenter)
	if !ok {
		c.debug("train pull request: transport has no comment primitive", "repo", plan.displayRepo, "pr", number)
		return
	}
	if err := commenter.CreateIssueComment(ctx, plan.owner+"/"+plan.repo, number, body); err != nil {
		c.debug("train pull request: could not post the comment", "repo", plan.displayRepo, "pr", number, "error", err)
	}
}

// trainPRLabelWriter is the label primitive the train pull request uses
// to put the Tide hold on itself and its members
// (hgithub.TrainPRTideHoldLabel); the production transport,
// *hgithub.Client, provides it.
type trainPRLabelWriter interface {
	AddLabels(ctx context.Context, repo string, number int, labels []string) error
}

// trainPRWearTideHold puts the Tide hold label on the open train pull
// request and on every member it carries, before anything can approve
// them into Tide's hands: while the hive lands the base with merge
// trains, no merge outside the train may move it, and the labels an
// approval writes would have Tide merge a member within the minute
// (hivecommons/hive#27720). Idempotent: GitHub ignores a label the pull
// request already carries. Failures are logged, never fatal — the label
// is also written by the approval paths and re-applied on every rebuild.
func (c *Engine) trainPRWearTideHold(ctx context.Context, plan *mergeTrainPlan, s *trainPRSession) {
	if c == nil || plan == nil || s == nil || c.observeOnly {
		return
	}
	lw, ok := c.transport.(trainPRLabelWriter)
	if !ok {
		c.debug("train pull request: transport has no label primitive; the tide hold stays off", "repo", plan.displayRepo)
		return
	}
	full := plan.owner + "/" + plan.repo
	targets := []int{s.Number}
	for _, m := range s.Members {
		targets = append(targets, m.PR)
	}
	for _, n := range targets {
		if err := lw.AddLabels(ctx, full, n, []string{hgithub.TrainPRTideHoldLabel}); err != nil {
			c.debug("train pull request: could not apply the tide hold label", "repo", plan.displayRepo, "pr", n, "error", err)
		}
	}
	c.info("train pull request: tide hold label on", "repo", plan.displayRepo, "base", s.Base, "pr", s.Number, "members", trainPRMemberNumbers(s.Members), "label", hgithub.TrainPRTideHoldLabel)
}

// trainPRPolicyServes reports whether the train pull request policy
// covers owner/repo#base. Unlike trainPRServesBase it ignores the
// transient conditions (a cooldown, the serialized lane, the transport):
// while the policy is on, nothing the hive writes may hand the base's
// pull requests to Tide, or an approval voids the next train the setting
// will build (hivecommons/hive#27720).
func (c *Engine) trainPRPolicyServes(owner, repo, base string) bool {
	if c == nil || c.observeOnly {
		return false
	}
	return c.trainPRPolicy().baseAllowed(owner+"/"+repo, base)
}

// trainPRSessionCarries reports whether the base's open train pull
// request carries number.
func (c *Engine) trainPRSessionCarries(owner, repo, base string, number int) bool {
	s := c.trainPRSessionFor(trainPRSessionKey(owner, repo, base))
	if s == nil {
		return false
	}
	for _, m := range s.Members {
		if m.PR == number {
			return true
		}
	}
	return false
}

// trainPROpenReason is the park reason while a train pull request is
// open: `train-pr:open#<n>:<pos>/<size>`.
func trainPROpenReason(number, position, size int) string {
	return fmt.Sprintf("%s:open#%d:%d/%d", prstage.AutoMergeReasonTrainPRPrefix, number, position, size)
}

// trainPRBaseHoldReason is the reason every pull request on a base waits
// while that base's train pull request is open, `train-pr:open#<n>`, and ""
// when none is. It is the base-wide form of trainPRHoldReason, for a pass
// whose write would make another merger move the base: the Prow
// self-satisfaction pass, whose labels Tide merges on within the minute
// (hivecommons/hive#27654).
func (c *Engine) trainPRBaseHoldReason(owner, repo, base string) string {
	if c == nil || strings.TrimSpace(base) == "" {
		return ""
	}
	s := c.trainPRSessionFor(trainPRSessionKey(owner, repo, strings.TrimSpace(base)))
	if s == nil {
		return ""
	}
	return fmt.Sprintf("%s:open#%d", prstage.AutoMergeReasonTrainPRPrefix, s.Number)
}

// trainPRMergedReason is the one-pass reason after the train pull
// request merged its members.
func trainPRMergedReason(number int) string {
	return fmt.Sprintf("%s:merged#%d", prstage.AutoMergeReasonTrainPRPrefix, number)
}

func trainPRMemberNumbers(members []trainPRMemberRef) string {
	parts := make([]string, len(members))
	for i, m := range members {
		parts[i] = "#" + strconv.Itoa(m.PR)
	}
	return strings.Join(parts, ", ")
}

// ---- marker ----

// trainPRMarker is the machine-readable session record at the bottom of
// a train pull request's body. GitHub is the ledger: a restarted hive
// adopts the open pull request back from it.
func trainPRMarker(s *trainPRSession) string {
	payload, err := json.Marshal(struct {
		V           int                `json:"v"`
		Base        string             `json:"base"`
		BaseSHA     string             `json:"base_sha"`
		HeadSHA     string             `json:"head_sha"`
		Members     []trainPRMemberRef `json:"members"`
		BisectFrom  []trainPRMemberRef `json:"bisect_from,omitempty"`
		BisectCheck string             `json:"bisect_check,omitempty"`
		Builds      int                `json:"builds"`
	}{V: 1, Base: s.Base, BaseSHA: s.BaseSHA, HeadSHA: s.HeadSHA, Members: s.Members, BisectFrom: s.BisectFrom, BisectCheck: s.BisectCheck, Builds: s.Builds})
	if err != nil {
		return ""
	}
	return "<!-- hive-train " + string(payload) + " -->"
}

// parseTrainPRMarker reads the session record back out of a train pull
// request's body.
func parseTrainPRMarker(body string) (s trainPRSession, ok bool) {
	i := strings.Index(body, "<!-- hive-train ")
	if i < 0 {
		return trainPRSession{}, false
	}
	payload := body[i+len("<!-- hive-train "):]
	j := strings.Index(payload, " -->")
	if j < 0 {
		return trainPRSession{}, false
	}
	payload = payload[:j]
	var record struct {
		V           int                `json:"v"`
		Base        string             `json:"base"`
		BaseSHA     string             `json:"base_sha"`
		HeadSHA     string             `json:"head_sha"`
		Members     []trainPRMemberRef `json:"members"`
		BisectFrom  []trainPRMemberRef `json:"bisect_from"`
		BisectCheck string             `json:"bisect_check"`
		Builds      int                `json:"builds"`
	}
	if err := json.Unmarshal([]byte(payload), &record); err != nil || record.V != 1 || record.Base == "" ||
		len(record.BaseSHA) != 40 || len(record.HeadSHA) != 40 || len(record.Members) == 0 {
		return trainPRSession{}, false
	}
	seen := map[int]bool{}
	for _, m := range record.Members {
		if m.PR < 1 || len(m.Head) != 40 || seen[m.PR] {
			return trainPRSession{}, false
		}
		seen[m.PR] = true
	}
	for _, m := range record.BisectFrom {
		if m.PR < 1 || len(m.Head) != 40 {
			return trainPRSession{}, false
		}
	}
	return trainPRSession{
		Base: record.Base, BaseSHA: record.BaseSHA, HeadSHA: record.HeadSHA,
		Members: record.Members, BisectFrom: record.BisectFrom, BisectCheck: record.BisectCheck,
		Builds: record.Builds,
	}, true
}

// ---- the merge-point hook ----

// mergeTrainPlanContext carries the lane's train plan and the number
// under evaluation to the merge point, so the train pull request's
// routing there can read the train the PR rides
// (mergeTrainEvalContext installs it).
type mergeTrainPlanContext struct {
	plan   *mergeTrainPlan
	number int
}

// mergeTrainPlanKey is the context key the plan rides under.
type mergeTrainPlanKey struct{}

// trainPRPlanFromContext reads the lane's train plan; nil when the lane
// carries none (a merge path outside the authoring lanes' sweeps).
func trainPRPlanFromContext(ctx context.Context) *mergeTrainPlan {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(mergeTrainPlanKey{}).(mergeTrainPlanContext)
	return v.plan
}

// tryTrainPullRequest is the lanes' train-pull-request routing, called at
// the merge point after every lane gate passed and after the native
// queue's routing: on a served base it hands the train's landing to one
// pull request instead of merging the front directly. It returns "" only
// when the ordinary direct merge may go on: the base is not served, the
// PR does not front a train, or the train has no batch of two or more
// ready members. Otherwise it returns the park reason every member of
// the base's trains carries while a train pull request is open, or the
// one-pass reason after it merged. A head that reached the merge point only
// through trainPRBypassCurrentBase never gets "": it is behind a base that
// requires current heads, so with no train pull request to test it on the
// tip it waits a pass for its ordinary refresh (hivecommons/hive#26719).
func (c *Engine) tryTrainPullRequest(ctx context.Context, pr *gh.PullRequest) (string, error) {
	reason, err := c.routeTrainPullRequest(ctx, pr)
	plan := trainPRPlanFromContext(ctx)
	if plan == nil || pr == nil {
		return reason, err
	}
	number := pr.GetNumber()
	if reason == "" && err == nil && plan.trainPRBypassed[number] {
		reason = trainPRNotBuiltReason
	}
	decision := reason
	switch {
	case err != nil:
		decision = "failed: " + err.Error()
	case reason == "":
		decision = "not built: #" + strconv.Itoa(number) + " goes on to the ordinary merge"
	}
	plan.noteTrainPRDecision(pr.GetBase().GetRef(), decision)
	return reason, err
}

// routeTrainPullRequest is tryTrainPullRequest's routing.
func (c *Engine) routeTrainPullRequest(ctx context.Context, pr *gh.PullRequest) (string, error) {
	if c == nil || pr == nil || c.observeOnly {
		return "", nil
	}
	plan := trainPRPlanFromContext(ctx)
	base := pr.GetBase().GetRef()
	if plan == nil {
		// A merge path that carries no plan (a refresh slot owner's turn)
		// builds nothing, but it must not land on a base an open train pull
		// request is being tested on.
		owner, repo := prBaseRepo(pr)
		if s := c.trainPRSessionFor(trainPRSessionKey(owner, repo, base)); s != nil && c.trainPRServesBase(owner, repo, base) {
			return trainPROpenReason(s.Number, 0, len(s.Members)), nil
		}
		return "", nil
	}
	if !c.trainPRServesBase(plan.owner, plan.repo, base) {
		return "", nil
	}
	key := trainPRSessionKey(plan.owner, plan.repo, base)
	if s := c.trainPRSessionFor(key); s != nil {
		// An open train pull request owns the base's landing, whatever
		// pull request reached the merge point: any direct merge would
		// void the proof it is running.
		g, _ := plan.group(pr.GetNumber())
		return c.trainPRReconcile(ctx, plan, g, s)
	}
	g, ok := plan.group(pr.GetNumber())
	if !ok {
		// A pull request in no train must not merge under an open train
		// pull request either; with none open it merges as before.
		return "", nil
	}
	if pr.GetNumber() != g.Front() {
		// A sibling never builds: it parks behind the front (or behind an
		// open session, handled above), whose own evaluation builds.
		return "", nil
	}
	// A restarted hive adopts the train pull request it left open before
	// building a second one for the same base.
	if s := c.trainPRAdopt(ctx, plan.owner, plan.repo, base); s != nil {
		return c.trainPRReconcile(ctx, plan, g, s)
	}
	batch := c.trainPRBatch(g, c.trainPRPolicy().batchSize(), nil)
	if len(batch) < 2 {
		// A train of one, or nothing ready behind the front: the
		// ordinary drain is cheaper than a pull request.
		return "", nil
	}
	s, err := c.trainPRBuild(ctx, plan, g, batch, 1, false)
	if err != nil {
		c.warn("train pull request: build failed; the base merges one front at a time this hour", "repo", plan.displayRepo, "base", base, "front", pr.GetNumber(), "error", err)
		c.trainPRSetCooldown(key, c.clock().Add(trainPRCooldownBuild))
		return "", nil
	}
	if s == nil {
		// The batch shrank below two while building (a member conflicted
		// or lost eligibility): the front merges the ordinary way and the
		// train re-plans.
		return "", nil
	}
	return trainPROpenReason(s.Number, g.Position(pr.GetNumber()), len(s.Members)), nil
}

// trainPRMaybeReconcile advances an open session from a sibling's
// evaluation, bounded by check_every, so a front parked away from the
// merge point (a hold, a red check of its own) does not stall the train
// pull request behind it. Errors are debug-level here: the front's own
// pass reports them.
func (c *Engine) trainPRMaybeReconcile(ctx context.Context, plan *mergeTrainPlan, g *mergeTrainGroup) {
	if c == nil || c.observeOnly || plan == nil || g == nil {
		return
	}
	if !c.trainPRServesBase(plan.owner, plan.repo, g.Base) {
		return
	}
	s := c.trainPRSessionFor(trainPRSessionKey(plan.owner, plan.repo, g.Base))
	if s == nil || c.clock().Sub(s.LastRead) < c.trainPRPolicy().checkEvery() {
		return
	}
	if _, err := c.trainPRReconcile(ctx, plan, g, s); err != nil {
		c.debug("train pull request: reconciliation from a sibling's pass failed", "repo", plan.displayRepo, "base", g.Base, "pr", s.Number, "error", err)
	}
}

// trainPRAdopt reads back an open train pull request a previous process
// left on the base, through its marker comment.
func (c *Engine) trainPRAdopt(ctx context.Context, owner, repo, base string) *trainPRSession {
	t := c.trainPRTransport()
	if t == nil {
		return nil
	}
	prs, err := t.ListOpenTrainPullRequests(ctx, owner+"/"+repo, base)
	if err != nil {
		c.debug("train pull request: adoption listing failed", "repo", owner+"/"+repo, "base", base, "error", err)
		return nil
	}
	c.noteTrainPRAdoptionAsked(trainPRSessionKey(owner, repo, base))
	// Newest first: the marker of the latest attempt is the session.
	sort.Slice(prs, func(i, j int) bool { return prs[i].GetNumber() > prs[j].GetNumber() })
	for _, pr := range prs {
		s, ok := parseTrainPRMarker(pr.GetBody())
		if !ok || s.Base != base {
			continue
		}
		s.Number = pr.GetNumber()
		s.Branch = pr.GetHead().GetRef()
		s.BuiltAt = c.clock()
		c.trainPRSetSession(trainPRSessionKey(owner, repo, base), &s)
		c.info("train pull request: adopted the open train pull request", "repo", owner+"/"+repo, "base", base, "pr", s.Number, "members", len(s.Members))
		return &s
	}
	return nil
}

// ---- build ----

// trainPRBuild builds the branch (base tip + the members' exact heads,
// in order), opens the train pull request and records the session. A
// member that fails its fresh verification or conflicts with the combined
// tree shrinks the batch. A batch below two returns (nil, nil) and the
// caller falls back to the ordinary drain — except on a bisection rebuild
// (allowSingle), where testing one member alone is how the culprit is
// found. builds is the train's build count so far (1 for a first build,
// one more per bisection rebuild).
func (c *Engine) trainPRBuild(ctx context.Context, plan *mergeTrainPlan, g *mergeTrainGroup, batch []trainPRMemberRef, builds int, allowSingle bool) (*trainPRSession, error) {
	t := c.trainPRTransport()
	if t == nil {
		return nil, errors.New("train pull request: no transport")
	}
	full := plan.owner + "/" + plan.repo
	key := trainPRSessionKey(plan.owner, plan.repo, g.Base)
	minMembers := 2
	if allowSingle {
		minMembers = 1
	}

	// Per-member policy, verified fresh on the exact head: open, not a
	// draft, no hold label, no open change request, its own required
	// checks green. GitHub will judge only the train pull request, so the
	// hive judges every member here.
	keep := make([]trainPRMemberRef, 0, len(batch))
	for _, m := range batch {
		eligible, reason, err := c.trainPRMemberEligible(ctx, plan, m)
		if err != nil {
			return nil, err
		}
		if !eligible {
			if reason == trainPRMemberChecksRunning {
				// A wait, not a loss: the member keeps its seat and its
				// verdict, and the batch stops at it so the train's order
				// holds — the next pass re-plans once the re-run finishes
				// (hivecommons/hive#27720).
				c.info("train pull request: member's own checks are running again on the same commit; the batch waits for the next pass", "repo", plan.displayRepo, "pr", m.PR)
				break
			}
			c.info("train pull request: member left the batch before the build", "repo", plan.displayRepo, "pr", m.PR, "reason", reason)
			c.trainPRUnseatMember(plan, m, reason)
			break
		}
		keep = append(keep, m)
	}
	if len(keep) < minMembers {
		return nil, nil
	}

	// The train pull request lands with a merge commit; a repository that
	// forbids them cannot use it (GitHub would not mark the members
	// merged).
	allowMerge, err := t.ReadAllowMergeCommit(ctx, full)
	if err != nil {
		return nil, err
	}
	if !allowMerge {
		c.warn("train pull request: the repository does not allow merge commits, so a train pull request cannot land; not serving it", "repo", plan.displayRepo)
		c.trainPRSetCooldown(key, c.clock().Add(trainPRCooldownBuild))
		return nil, nil
	}

	baseSHA, err := t.ReadBranchSHA(ctx, full, g.Base)
	if err != nil {
		return nil, err
	}
	branch := hgithub.TrainPRBranchName(g.Base, g.Front())
	// A branch left over from a lost session would fail the create; the
	// branch is throwaway and only the hive writes it.
	if err := t.DeleteTrainBranch(ctx, full, branch); err != nil {
		return nil, err
	}
	if err := t.CreateTrainBranch(ctx, full, branch, baseSHA); err != nil {
		return nil, err
	}
	merged := make([]trainPRMemberRef, 0, len(keep))
	for _, m := range keep {
		message := "hive train: merge #" + strconv.Itoa(m.PR) + " into " + g.Base + " (hivecommons/hive#26268)"
		_, err := t.MergeIntoTrainBranch(ctx, full, branch, m.Head, message)
		if errors.Is(err, hgithub.ErrTrainBranchConflict) {
			c.info("train pull request: member conflicts with the combined tree and leaves the batch", "repo", plan.displayRepo, "pr", m.PR)
			c.trainPRUnseatMember(plan, m, "conflicts-with-train")
			break
		}
		if err != nil {
			return nil, err
		}
		merged = append(merged, m)
	}
	if len(merged) < minMembers {
		if err := t.DeleteTrainBranch(ctx, full, branch); err != nil {
			c.warn("train pull request: could not delete the shrunken train branch", "repo", plan.displayRepo, "branch", branch, "error", err)
		}
		return nil, nil
	}
	headSHA, err := t.ReadBranchSHA(ctx, full, branch)
	if err != nil {
		return nil, err
	}

	s := &trainPRSession{
		Branch: branch, Base: g.Base, BaseSHA: baseSHA, HeadSHA: headSHA,
		Members: merged, Builds: builds, BuiltAt: c.clock(), LastRead: c.clock(),
	}
	members := make([]*gh.PullRequest, 0, len(merged))
	for _, m := range merged {
		members = append(members, plan.trainPRMembers[m.PR])
	}
	title := trainPRTitle(g.Base, members)
	body := trainPRBody(plan.displayRepo, s, members)

	// The pull request itself is journaled: an ambiguous open is adopted
	// back by number rather than duplicated.
	claim := effects.Claim{
		Repo: full, Kind: effects.KindPullRequestCreate, Target: "train-pr/" + branch, Actor: "automerge",
		Inputs: map[string]string{"branch": branch, "base": g.Base, "base_sha": baseSHA, "members": trainPRMemberKey(merged)},
	}
	out, err := effects.ExecuteReconciling(ctx, c.mutation, claim, func(ctx context.Context) (effects.ExternalState, error) {
		prs, err := t.ListOpenTrainPullRequests(ctx, full, g.Base)
		if err != nil {
			return effects.ExternalState{}, err
		}
		for _, pr := range prs {
			if pr.GetHead().GetRef() == branch {
				return effects.ExternalState{Applied: true, Provenance: strconv.Itoa(pr.GetNumber())}, nil
			}
		}
		return effects.ExternalState{Applied: false}, nil
	}, effects.DefaultUnresolvedTTL, func(ctx context.Context) (effects.Result, error) {
		number, err := t.OpenTrainPullRequest(ctx, full, branch, g.Base, title, body)
		if err != nil {
			return effects.Result{}, hgithub.MergeAPIErrorNotApplied(err)
		}
		s.Number = number
		return effects.Result{Provenance: strconv.Itoa(number)}, nil
	})
	if err != nil {
		if delErr := t.DeleteTrainBranch(ctx, full, branch); delErr != nil {
			c.warn("train pull request: could not delete the train branch after a failed open", "repo", plan.displayRepo, "branch", branch, "error", delErr)
		}
		return nil, err
	}
	if s.Number <= 0 {
		if number, err := strconv.Atoi(out.Provenance); err == nil {
			s.Number = number
		}
	}
	if s.Number <= 0 {
		return nil, errors.New("train pull request: opened without a number")
	}
	c.trainPRSetSession(key, s)
	// The Tide hold goes on before anything can approve the members into
	// Tide's hands (hivecommons/hive#27720).
	c.trainPRWearTideHold(ctx, plan, s)
	c.info("train pull request: opened", "repo", plan.displayRepo, "base", g.Base, "pr", s.Number, "members", trainPRMemberNumbers(s.Members), "branch", branch, "base_sha", baseSHA)
	return s, nil
}

// trainPRMemberKey is the batch's identity for the journal claim.
func trainPRMemberKey(members []trainPRMemberRef) string {
	parts := make([]string, len(members))
	for i, m := range members {
		parts[i] = strconv.Itoa(m.PR) + "@" + m.Head
	}
	return strings.Join(parts, ",")
}

// trainPRBody is the train pull request's body: what it is, the members
// with their pinned heads, and the marker a restarted hive adopts the
// session from.
func trainPRBody(displayRepo string, s *trainPRSession, members []*gh.PullRequest) string {
	var b strings.Builder
	b.WriteString("One pull request for the merge train on `")
	b.WriteString(s.Base)
	b.WriteString("` (")
	b.WriteString(displayRepo)
	b.WriteString("): the members' exact heads merged onto the base tip in train order, tested once here, and merged with a merge commit so GitHub marks every member merged. No member branch gets a new head.\n\n")
	for i, m := range s.Members {
		b.WriteString("## #")
		b.WriteString(strconv.Itoa(m.PR))
		b.WriteString("\n\nHead `")
		b.WriteString(m.Head)
		b.WriteString("`.\n\n")
		if i < len(members) {
			if issues := trainPRLinkedIssues(members[i], displayRepo); issues != "" {
				b.WriteString(issues)
				b.WriteString("\n\n")
			}
		}
	}
	b.WriteString(trainPRMarker(s))
	b.WriteString("\n")
	return b.String()
}

// trainPRMemberEligible verifies one member's per-head policy fresh:
// open, not a draft, no hold label, no open change request, its head
// unchanged, not conflicting and its own required checks green. reason
// names the first failure.
func (c *Engine) trainPRMemberEligible(ctx context.Context, plan *mergeTrainPlan, m trainPRMemberRef) (bool, string, error) {
	t := c.trainPRTransport()
	if t == nil {
		return false, "no-transport", errors.New("train pull request: no transport")
	}
	pr, err := t.ReadTrainPullRequest(ctx, plan.owner+"/"+plan.repo, m.PR)
	if err != nil {
		return false, "", err
	}
	plan.noteTrainPRMember(pr)
	if pr.GetState() != "open" {
		return false, "closed", nil
	}
	if pr.GetDraft() {
		return false, "draft", nil
	}
	if c.isHeld(labelNames(pr.Labels)) {
		return false, "held", nil
	}
	if pr.GetHead().GetSHA() != m.Head {
		return false, "head-moved", nil
	}
	if mergeTrainDirty(pr.GetMergeableState()) {
		return false, "conflicting", nil
	}
	if err := c.gateChangesRequested(ctx, plan.owner, plan.repo, m.PR, hgithub.ChangesRequestedGateActionMerge); err != nil {
		if reason, ok := changesRequestedSkipReason(err); ok && reason != autoMergeReasonChangesRequestedUnreadable {
			return false, "changes-requested", nil
		}
		// A failed read is not an eligibility verdict: it fails the build
		// so the next pass retries.
		return false, "", err
	}
	st, _, err := c.commitCIForPRSkipping(ctx, plan.owner, plan.repo, pr.GetBase().GetRef(), m.Head, m.PR, time.Time{}, nil, nil)
	if err != nil {
		return false, "", err
	}
	if !st.Green {
		// Checks that are running again on the same commit — a label
		// written to the pull request re-runs its label-triggered
		// required checks for a minute or so — are a wait, not a
		// verdict: an open train waits for them, bounded by the proof
		// timeout (hivecommons/hive#27720). The classification is the
		// one the train pull request's own checks get above: only a
		// completed failure is a verdict.
		red := st.Evidence > 0 && st.InFlight == 0 && !hgithub.CommitCIReasonIsPending(st.Reason) && st.Reason != "ci-unverified"
		if !red {
			return false, trainPRMemberChecksRunning, nil
		}
		return false, "checks-failing:" + trainPRFirstFailing(st.NotGreen), nil
	}
	// Two lanes ask CI awareness only after the point a waiting member is
	// evaluated to, so the batch asks it for every member.
	if reason, err := c.ciAwarenessMergeGate(ctx, plan.owner, plan.repo, pr, m.Head); err != nil {
		return false, "", err
	} else if reason != "" {
		return false, reason, nil
	}
	if plan.lane == stageLaneSelf {
		// The self-authored lane asks the approval desk after the
		// current-base gate, so a member that waited there was never put
		// to it.
		if allow, reason := c.consultApprovalDesk(ctx, hgithub.ApprovalDeskRequest{
			Kind: hgithub.ApprovalDeskKindSelfMerge, Repo: plan.displayRepo, Number: m.PR,
			Author: hgithub.SafeGetLogin(pr.GetUser()), Title: pr.GetTitle(), Labels: labelNames(pr.Labels),
			ChecksGreen: true, HeadSHA: m.Head,
		}); !allow {
			return false, reason, nil
		}
	}
	return true, "", nil
}

// ---- reconcile ----

// trainPRReconcile advances one open session: it reads the train pull
// request, lands it when its checks are green, bisects a red one, voids
// one whose base or members moved, and gives the base back to the
// ordinary drain when the proof stalls. It returns the reason the
// calling PR parks with (or the one-pass merged reason), "" when the
// ordinary direct merge may go on, and an error for a failed read the
// lane reports. g may be nil when the calling PR rides no train this
// pass; a rebuild then needs a group and simply gives the base back to
// the drain until the next pass re-plans one.
func (c *Engine) trainPRReconcile(ctx context.Context, plan *mergeTrainPlan, g *mergeTrainGroup, s *trainPRSession) (string, error) {
	t := c.trainPRTransport()
	if t == nil {
		return "", errors.New("train pull request: no transport")
	}
	full := plan.owner + "/" + plan.repo
	key := trainPRSessionKey(plan.owner, plan.repo, s.Base)

	pr, err := t.ReadTrainPullRequest(ctx, full, s.Number)
	if err != nil {
		return "", err
	}
	s.LastRead = c.clock()
	c.trainPRTouchSession(key, s.Number, s.LastRead)

	if pr.GetMerged() {
		c.trainPRFinish(ctx, plan, s, pr.GetMergeCommitSHA())
		return trainPRMergedReason(s.Number), nil
	}
	if pr.GetState() != "open" {
		// Closed by a person or by an earlier bisection: nothing to land,
		// nothing to keep. The hive did not close it, so no comment.
		c.trainPRVoid(ctx, plan, s, "")
		return "", nil
	}
	if pr.GetHead().GetSHA() != s.HeadSHA {
		c.warn("train pull request: head moved; voiding and rebuilding", "repo", plan.displayRepo, "pr", s.Number)
		c.trainPRVoid(ctx, plan, s, "the train branch's head moved, so the combined tree it was testing is no longer the one that would merge; rebuilding from the base tip")
		return c.trainPRRebuild(ctx, plan, g, s.Builds+1)
	}
	// The branch's own tip: GitHub keeps a pull request's base.sha at the tip
	// of its last push, so it never shows that the base moved since.
	tip, err := t.ReadBranchSHA(ctx, full, s.Base)
	if err != nil {
		return "", err
	}
	if tip != s.BaseSHA && !c.trainPRBaseMovedByChangelog(ctx, plan, s) {
		c.info("train pull request: the base moved under the proof; voiding and rebuilding from the new tip", "repo", plan.displayRepo, "pr", s.Number)
		c.trainPRVoid(ctx, plan, s, "the base moved under the proof (a merge outside the train), so the combined tree was tested on a base that no longer exists; rebuilding from the new tip")
		return c.trainPRRebuild(ctx, plan, g, s.Builds+1)
	}
	// A member that lost eligibility (a hold, a push, a closed pull
	// request, a change request, its own checks) leaves the batch; the
	// proof is only valid for the heads it was built on. A member whose
	// own checks are only running again on the same commit is a wait, not
	// a loss: the train waits for them, bounded by the proof timeout
	// (hivecommons/hive#27720).
	for _, m := range s.Members {
		eligible, reason, err := c.trainPRMemberEligible(ctx, plan, m)
		if err != nil {
			return "", err
		}
		if !eligible {
			if reason == trainPRMemberChecksRunning {
				if c.clock().Sub(s.BuiltAt) > c.trainPRPolicy().proofTTL() {
					c.warn("train pull request: a member's re-run checks did not finish in time; the base merges one front at a time for now", "repo", plan.displayRepo, "pr", m.PR, "train_pr", s.Number, "waited", c.clock().Sub(s.BuiltAt).Round(time.Minute))
					c.trainPRVoid(ctx, plan, s, "member #"+strconv.Itoa(m.PR)+" had its own checks re-running on the same commit and they did not finish within the proof timeout; the base merges one front at a time for now")
					c.trainPRSetCooldown(key, c.clock().Add(trainPRCooldownProof))
					return "", nil
				}
				c.debug("train pull request: a member's checks are running again on the same commit; waiting", "repo", plan.displayRepo, "pr", m.PR, "train_pr", s.Number)
				return trainPROpenReason(s.Number, 1, len(s.Members)), nil
			}
			c.info("train pull request: member lost eligibility; rebuilding without it", "repo", plan.displayRepo, "pr", m.PR, "reason", reason, "train_pr", s.Number)
			c.trainPRVoid(ctx, plan, s, "member #"+strconv.Itoa(m.PR)+" left the batch ("+reason+"); the proof holds only for the heads it was built on, so the train rebuilds without it")
			return c.trainPRRebuild(ctx, plan, g, s.Builds+1)
		}
	}

	st, _, err := c.commitCIForPRSkipping(ctx, plan.owner, plan.repo, s.Base, s.HeadSHA, s.Number, time.Time{}, nil, nil)
	if err != nil {
		return "", err
	}
	if st.Green {
		return c.trainPRMergeGreen(ctx, plan, s)
	}
	// A head with nothing running yet (checks not started, "ci-unverified")
	// or still in flight is a wait, not a verdict: the proof timeout below
	// bounds it. A completed failure with no evidence otherwise is the
	// verdict bisection narrows.
	red := st.Evidence > 0 && st.InFlight == 0 && !hgithub.CommitCIReasonIsPending(st.Reason) && st.Reason != "ci-unverified"
	if !red {
		if c.clock().Sub(s.BuiltAt) > c.trainPRPolicy().proofTTL() {
			c.warn("train pull request: checks did not finish in time; the base merges one front at a time for now", "repo", plan.displayRepo, "pr", s.Number, "reason", st.Reason, "waited", c.clock().Sub(s.BuiltAt).Round(time.Minute))
			c.trainPRVoid(ctx, plan, s, "its checks did not finish within the proof timeout; the base merges one front at a time for now")
			c.trainPRSetCooldown(key, c.clock().Add(trainPRCooldownProof))
			return "", nil
		}
		return trainPROpenReason(s.Number, 1, len(s.Members)), nil
	}

	// A check failed on the combined tree: bisect. A single member
	// failing alone is the culprit and leaves the train; its
	// required-check-failing verdict keeps it out of the next plan, and
	// the same-pass exclusion keeps it out of the rebuild below.
	failing := trainPRFirstFailing(st.NotGreen)
	if len(s.Members) == 1 {
		culprit := s.Members[0]
		c.info("train pull request: the member failed on the combined tree and leaves the train", "repo", plan.displayRepo, "pr", culprit.PR, "check", failing)
		c.noteMergeTrainOutcome(plan.lane, plan.owner, plan.repo, culprit.PR, culprit.Head, "required-check-failing:"+failing)
		c.trainPRTellCulprit(ctx, plan, culprit, fmt.Sprintf(
			"The required check `%s` failed on train pull request #%d, which carried this pull request's head alone, so it leaves the merge train. No train will seat this commit again; push a fix to rejoin.",
			failing, s.Number))
		c.trainPRVoid(ctx, plan, s, fmt.Sprintf("the required check `%s` failed on it, so member #%d leaves the train", failing, culprit.PR))
		return c.trainPRRebuild(ctx, plan, g, s.Builds+1, culprit.PR)
	}
	half := trainPRBisect(s.Members)
	c.info("train pull request: a check failed on the combined tree; bisecting", "repo", plan.displayRepo, "pr", s.Number, "members", trainPRMemberNumbers(s.Members), "next", trainPRMemberNumbers(half), "check", failing)
	c.trainPRVoid(ctx, plan, s, fmt.Sprintf("the required check `%s` failed on the combined tree, so the batch is bisected — the next train pull request carries the front half", failing))
	return c.trainPRRebuildWith(ctx, plan, g, half, s.Members, failing, s.Builds+1)
}

// trainPRTellCulprit leaves one plain comment on a culprit's pull request
// naming the check that failed, so its author is told what to fix —
// before, a pull request found to fail was only kept out, and it was not
// told which check (hivecommons/hive#27720).
func (c *Engine) trainPRTellCulprit(ctx context.Context, plan *mergeTrainPlan, culprit trainPRMemberRef, body string) {
	c.trainPRComment(ctx, plan, culprit.PR, body)
}

// trainPRBisectComplement returns the single member of the red batch the
// merged session was halved out of that the session does not carry: when
// the front half of a red batch passes and merges, the other pull request
// is the culprit, found without another build (hivecommons/hive#27720).
// ok is false when the session was not a bisection half, or the complement
// is not exactly one pull request (a wider batch keeps bisecting).
func trainPRBisectComplement(s *trainPRSession) (trainPRMemberRef, bool) {
	if s == nil || len(s.BisectFrom) == 0 || s.BisectCheck == "" {
		return trainPRMemberRef{}, false
	}
	carried := map[int]bool{}
	for _, m := range s.Members {
		carried[m.PR] = true
	}
	var rest []trainPRMemberRef
	for _, m := range s.BisectFrom {
		if !carried[m.PR] {
			rest = append(rest, m)
		}
	}
	if len(rest) != 1 {
		return trainPRMemberRef{}, false
	}
	return rest[0], true
}

// trainPRFirstFailing names one failing check (sorted, so the reason is
// stable), "unknown" when the state named none.
func trainPRFirstFailing(notGreen map[string]bool) string {
	if len(notGreen) == 0 {
		return "unknown"
	}
	names := make([]string, 0, len(notGreen))
	for name := range notGreen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names[0]
}

// trainPRMergeGreen lands a green train pull request with a merge
// commit, verifies every member reads merged, records the audits and
// clears the session.
func (c *Engine) trainPRMergeGreen(ctx context.Context, plan *mergeTrainPlan, s *trainPRSession) (string, error) {
	t := c.trainPRTransport()
	if t == nil {
		return "", errors.New("train pull request: no transport")
	}
	full := plan.owner + "/" + plan.repo
	claim := effects.Claim{
		Repo: full, Kind: effects.KindPullRequestMerge, Target: "train-pr/" + strconv.Itoa(s.Number), Actor: "automerge",
		Inputs: map[string]string{"operation": "train_pr_merge", "number": strconv.Itoa(s.Number), "head": s.HeadSHA, "members": trainPRMemberKey(s.Members)},
	}
	hgithub.BeginMergeAttemptOnHead(full, s.Number, hgithub.PRAuditPathSweep, s.HeadSHA)
	out, err := effects.ExecuteReconciling(ctx, c.mutation, claim, func(ctx context.Context) (effects.ExternalState, error) {
		pr, err := t.ReadTrainPullRequest(ctx, full, s.Number)
		if err != nil {
			return effects.ExternalState{}, err
		}
		return effects.ExternalState{Applied: pr.GetMerged(), Provenance: pr.GetMergeCommitSHA()}, nil
	}, effects.DefaultUnresolvedTTL, func(ctx context.Context) (effects.Result, error) {
		sha, err := t.MergeTrainPullRequest(ctx, full, s.Number, s.HeadSHA)
		if err != nil {
			return effects.Result{}, hgithub.MergeAPIErrorNotApplied(err)
		}
		return effects.Result{Provenance: sha}, nil
	})
	if err != nil {
		hgithub.EndMergeAttempt(full, s.Number, false, err)
		if reason := trainPRMergeRefusal(err); reason != "" {
			return reason, nil
		}
		return "", err
	}
	hgithub.EndMergeAttempt(full, s.Number, true, nil)
	c.trainPRFinish(ctx, plan, s, out.Provenance)
	return trainPRMergedReason(s.Number), nil
}

// trainPRMergeRefusal classifies a merge refusal that is a person's to
// cure: branch protection wants an approving review on the train pull
// request itself.
func trainPRMergeRefusal(err error) string {
	var ghErr *gh.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil || ghErr.Response.StatusCode != http.StatusMethodNotAllowed {
		return ""
	}
	message := strings.ToLower(ghErr.Message + " " + ghErr.Error())
	if strings.Contains(message, "approving review") || strings.Contains(message, "review is required") {
		return prstage.AutoMergeReasonMergeRefusedReview
	}
	return ""
}

// trainPRFinish verifies the members merged and records the audits. A
// bisected half that merged green names the rest of its red batch as the
// culprit: when the front half of a red batch of two passes and merges,
// the other pull request is the culprit, found without another build —
// it is told the failing check in a comment, and its required-check-
// failing verdict keeps every lane from seating that commit in a train
// again (hivecommons/hive#27720).
func (c *Engine) trainPRFinish(ctx context.Context, plan *mergeTrainPlan, s *trainPRSession, mergeSHA string) {
	t := c.trainPRTransport()
	full := plan.owner + "/" + plan.repo
	for _, m := range s.Members {
		if pr, err := t.ReadTrainPullRequest(ctx, full, m.PR); err != nil {
			c.warn("train pull request: could not verify a member merged", "repo", plan.displayRepo, "pr", m.PR, "error", err)
		} else if !pr.GetMerged() {
			c.warn("train pull request: GitHub has not marked the member merged; its head commit is on the base, check the pull request by hand", "repo", plan.displayRepo, "pr", m.PR, "merge_sha", mergeSHA)
		} else {
			c.transport.RecordPRMergedAudit(full, m.PR, "merge", mergeSHA, hgithub.PRAuditPathSweep)
		}
	}
	if culprit, ok := trainPRBisectComplement(s); ok {
		c.info("train pull request: the bisected half merged green, so the other member of the red batch is the culprit", "repo", plan.displayRepo, "pr", culprit.PR, "check", s.BisectCheck, "train_pr", s.Number)
		c.noteMergeTrainOutcome(plan.lane, plan.owner, plan.repo, culprit.PR, culprit.Head, "required-check-failing:"+s.BisectCheck)
		c.trainPRTellCulprit(ctx, plan, culprit, fmt.Sprintf(
			"The merge train found this pull request's check failing: train pull request #%d carried the red batch, the required check `%s` failed on it, and the half without this pull request passed and merged. This head leaves the merge train — no train will seat this commit again; push a fix to rejoin.",
			s.Number, s.BisectCheck))
	}
	if err := t.DeleteTrainBranch(ctx, full, s.Branch); err != nil {
		c.debug("train pull request: could not delete the merged train branch", "repo", plan.displayRepo, "branch", s.Branch, "error", err)
	}
	c.trainPRClearSession(trainPRSessionKey(plan.owner, plan.repo, s.Base))
	c.info("train pull request: merged", "repo", plan.displayRepo, "base", s.Base, "pr", s.Number, "members", trainPRMemberNumbers(s.Members), "merge_sha", mergeSHA)
}

// trainPRVoid closes the train pull request and deletes its branch, and
// leaves one plain comment saying why: a train pull request the hive
// closed without a word told nobody — not the members' authors, not the
// operator reading the pull request — why the train ended
// (hivecommons/hive#27720). why is "" when the hive did not close the
// pull request itself (a person or a bot already had). The closed pull
// request is left closed (GitHub keeps the record); the branch is
// throwaway.
func (c *Engine) trainPRVoid(ctx context.Context, plan *mergeTrainPlan, s *trainPRSession, why string) {
	t := c.trainPRTransport()
	full := plan.owner + "/" + plan.repo
	if why != "" {
		c.trainPRComment(ctx, plan, s.Number, "Closing this train pull request: "+why+".")
	}
	if err := t.CloseTrainPullRequest(ctx, full, s.Number); err != nil {
		c.debug("train pull request: could not close the voided train pull request", "repo", plan.displayRepo, "pr", s.Number, "error", err)
	}
	if err := t.DeleteTrainBranch(ctx, full, s.Branch); err != nil {
		c.debug("train pull request: could not delete the voided train branch", "repo", plan.displayRepo, "branch", s.Branch, "error", err)
	}
	c.trainPRClearSession(trainPRSessionKey(plan.owner, plan.repo, s.Base))
}

// trainPRRebuild builds the next train pull request for the train the
// voided session served, from the group's current eligible members. It
// returns the park reason, or "" when the train no longer has a batch of
// two (the ordinary drain takes over). excludePR optionally names a
// bisection culprit the same pass's plan still seats.
func (c *Engine) trainPRRebuild(ctx context.Context, plan *mergeTrainPlan, g *mergeTrainGroup, builds int, excludePR ...int) (string, error) {
	if g == nil {
		// The calling PR rides no train this pass: the next pass re-plans
		// one and its front rebuilds.
		return "", nil
	}
	if builds > c.trainPRPolicy().maxBuilds() {
		c.warn("train pull request: build budget spent; the base merges one front at a time for now", "repo", plan.displayRepo, "base", g.Base, "builds", builds)
		c.trainPRSetCooldown(trainPRSessionKey(plan.owner, plan.repo, g.Base), c.clock().Add(trainPRCooldownBuild))
		return "", nil
	}
	exclude := map[int]bool{}
	for _, n := range excludePR {
		exclude[n] = true
	}
	batch := c.trainPRBatch(g, c.trainPRPolicy().batchSize(), exclude)
	if len(batch) < 2 {
		return "", nil
	}
	s, err := c.trainPRBuild(ctx, plan, g, batch, builds, false)
	if err != nil {
		return "", err
	}
	if s == nil {
		return "", nil
	}
	return trainPROpenReason(s.Number, 1, len(s.Members)), nil
}

// trainPRRebuildWith rebuilds with an explicit member list (a bisection
// half). red is the batch that failed (of which members is the front
// half) and check the check that failed on it: the rebuilt session
// remembers both, so a half that passes and merges names the rest of red
// as the culprit without another build (hivecommons/hive#27720).
func (c *Engine) trainPRRebuildWith(ctx context.Context, plan *mergeTrainPlan, g *mergeTrainGroup, members, red []trainPRMemberRef, check string, builds int) (string, error) {
	if g == nil {
		return "", nil
	}
	if builds > c.trainPRPolicy().maxBuilds() {
		c.warn("train pull request: build budget spent; the base merges one front at a time for now", "repo", plan.displayRepo, "base", g.Base, "builds", builds)
		c.trainPRSetCooldown(trainPRSessionKey(plan.owner, plan.repo, g.Base), c.clock().Add(trainPRCooldownBuild))
		return "", nil
	}
	s, err := c.trainPRBuild(ctx, plan, g, members, builds, true)
	if err != nil {
		return "", err
	}
	if s == nil {
		return "", nil
	}
	if len(red) > 0 && check != "" {
		s.BisectFrom, s.BisectCheck = append([]trainPRMemberRef(nil), red...), check
		c.trainPRSetSession(trainPRSessionKey(plan.owner, plan.repo, g.Base), s)
	}
	return trainPROpenReason(s.Number, 1, len(s.Members)), nil
}

// ---- the sibling park reason ----

// trainPRSiblingReason is the park reason for a member of the base's
// open train pull request: `train-pr:open#<n>:<pos>/<size>` instead of
// the ordinary queued-behind, so the row names the pull request that
// lands it. "" keeps the ordinary reason.
func (c *Engine) trainPRSiblingReason(plan *mergeTrainPlan, number int) string {
	if c == nil || plan == nil {
		return ""
	}
	g, ok := plan.group(number)
	if !ok {
		return ""
	}
	s := c.trainPRSessionFor(trainPRSessionKey(plan.owner, plan.repo, g.Base))
	if s == nil {
		return ""
	}
	for i, m := range s.Members {
		if m.PR == number {
			return trainPROpenReason(s.Number, i+1, len(s.Members))
		}
	}
	return ""
}

// ---- the current-base bypass ----

// trainPRBypassCurrentBase reports whether a behind head on this base
// needs no refresh: the base is served by a train pull request and the
// head rides a batch of two or more ready members. The train branch
// merges the head onto the current base tip itself and the combined tree
// is what gets tested, so a refresh would spend a CI run and a new head
// to prove the same thing. A head outside the batch (a train of one, a
// member behind an ineligible one) still refreshes as today.
func (c *Engine) trainPRBypassCurrentBase(ctx context.Context, owner, repo, base string, number int) bool {
	if c == nil || c.observeOnly || !c.trainPRServesBase(owner, repo, base) {
		return false
	}
	plan := trainPRPlanFromContext(ctx)
	if plan == nil {
		return false
	}
	g, ok := plan.group(number)
	if !ok {
		return false
	}
	batch := c.trainPRBatch(g, c.trainPRPolicy().batchSize(), nil)
	if len(batch) < 2 {
		return false
	}
	for _, m := range batch {
		if m.PR == number {
			if plan.trainPRBypassed == nil {
				plan.trainPRBypassed = map[int]bool{}
			}
			plan.trainPRBypassed[number] = true
			return true
		}
	}
	return false
}
