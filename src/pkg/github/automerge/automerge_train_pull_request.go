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

	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/writeback"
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

// How long a landed train waits for GitHub to mark its members merged, and how
// often it asks. The first live train took one to three seconds.
const (
	trainPRMemberMarkWait = 20 * time.Second
	trainPRMemberMarkPoll = time.Second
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
	// MemberWait bounds the wait for a member whose own checks are running
	// again; past it the member leaves and the train is rebuilt.
	MemberWait time.Duration
	// PartnerWait bounds how long a ready pull request stands in line for a
	// train that has no second one to carry; past it it goes alone. Zero
	// puts nobody in line.
	PartnerWait time.Duration
	// OnlyWhenFaster serves a base with trains only while a train is
	// forecast to land the ready pull requests at least MinSaving sooner
	// than merging them singly, one every SingleMergeTime
	// (automerge_train_choice.go).
	OnlyWhenFaster bool
	// SingleMergeTime is how long one merge takes when nothing has to be
	// tested again; the one-at-a-time forecast multiplies it by the ready
	// pull requests.
	SingleMergeTime time.Duration
	// MinSaving is how much sooner a train must be than merging one at a
	// time before one opens.
	MinSaving time.Duration
}

// DefaultTrainPullRequestMemberWait is the wait for a member's own
// re-running checks when the policy names none.
const DefaultTrainPullRequestMemberWait = 10 * time.Minute

func (p TrainPullRequestPolicy) memberWait() time.Duration {
	if p.MemberWait <= 0 {
		return DefaultTrainPullRequestMemberWait
	}
	return p.MemberWait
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
	// Builds counts the train pull requests built for this train (the
	// first plus every bisection rebuild).
	Builds   int
	BuiltAt  time.Time
	LastRead time.Time
	// Rest is the other half of the red batch this session is a bisection
	// of, and FailedCheck the check that failed on that batch. When this
	// half lands green and Rest is one pull request, that one is the
	// culprit (trainPRFinish). Kept in memory: a restart costs one more
	// build, never a wrong verdict.
	Rest        []trainPRMemberRef
	FailedCheck string
	// WaitingFor is the member whose own checks are running again and
	// WaitingSince when the train first saw that. In memory: a restart
	// starts the wait again.
	WaitingFor   int
	WaitingSince time.Time
}

// trainPREjection is a pull request a train found to fail on the combined
// tree, at the head it failed with.
type trainPREjection struct {
	Head  string
	Check string
	Train int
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
	// ejected maps owner/repo#number to the head a train sent back for a
	// check that failed on the combined tree. No lane seats that head in a
	// train again; a new head is judged afresh
	// (hivecommons/hive#27720).
	ejected map[string]trainPREjection
	// holdLabelled marks the repositories this process put a hold label
	// in, until the labels are taken off after their lanes stopped
	// (releaseTrainHoldLabels).
	holdLabelled map[string]bool
	// line maps owner/repo#number to its place in the line for a train
	// (automerge_train_line.go).
	line map[string]trainLinePlace
	// ciWall, ready, labelMerger and choice are what the choice between a
	// train and one at a time is made from, per owner/repo#base (labelMerger
	// per repository), and what it last was (automerge_train_choice.go).
	ciWall      map[string][]ciWallSample
	ready       map[string]map[string]trainReadySet
	labelMerger map[string]bool
	choice      map[string]string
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
// request off owner/repo#base, "" when the base is served. The last one is that
// a train would be slower now; an open train is not dropped for that.
func (c *Engine) trainPRNotServedWhy(owner, repo, base string) string {
	if why := c.trainPRNotCoveredWhy(owner, repo, base); why != "" || c.trainPRSessionFor(trainPRSessionKey(owner, repo, base)) != nil {
		return why
	}
	if train, sentence := c.trainChoice(owner, repo, base); !train {
		return sentence
	}
	return ""
}

// trainPRNotCoveredWhy is trainPRNotServedWhy without the question whether a
// train is faster.
func (c *Engine) trainPRNotCoveredWhy(owner, repo, base string) string {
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
		m := g.members[n]
		if exclude[n] || m.Fork {
			// The train branch is a branch of the repository, so its
			// workflows run with the repository's secrets; a fork's code is
			// not given that (as in mergeTrainStackGate's refs).
			continue
		}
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
		V       int                `json:"v"`
		Base    string             `json:"base"`
		BaseSHA string             `json:"base_sha"`
		HeadSHA string             `json:"head_sha"`
		Members []trainPRMemberRef `json:"members"`
		Builds  int                `json:"builds"`
	}{V: 1, Base: s.Base, BaseSHA: s.BaseSHA, HeadSHA: s.HeadSHA, Members: s.Members, Builds: s.Builds})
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
		V       int                `json:"v"`
		Base    string             `json:"base"`
		BaseSHA string             `json:"base_sha"`
		HeadSHA string             `json:"head_sha"`
		Members []trainPRMemberRef `json:"members"`
		Builds  int                `json:"builds"`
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
	return trainPRSession{
		Base: record.Base, BaseSHA: record.BaseSHA, HeadSHA: record.HeadSHA,
		Members: record.Members, Builds: record.Builds,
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
		decision = "#" + strconv.Itoa(number) + " goes on to the ordinary merge"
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
		if s := c.trainPRSessionFor(trainPRSessionKey(owner, repo, base)); s != nil && c.trainPRServesBase(owner, repo, base) && !c.trainPRLandsBeside(ctx, nil, owner, repo, s, pr) {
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
		// pull request reached the merge point: a direct merge would void
		// the proof it is running, unless it is one the proof survives.
		g, _ := plan.group(pr.GetNumber())
		reason, err := c.trainPRReconcile(ctx, plan, g, s)
		if open := c.trainPRSessionFor(key); err == nil && open != nil && c.trainPRLandsBeside(ctx, plan, plan.owner, plan.repo, open, pr) {
			return "", nil
		}
		return reason, err
	}
	g, ok := plan.group(pr.GetNumber())
	if !ok {
		// A pull request in no train must not merge under an open train
		// pull request either. With none open it is ready and alone: it
		// waits partner_wait for a second one, then merges as before.
		return c.trainLineWaits(plan.owner, plan.repo, pr), nil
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
		// A train of one, or nothing ready behind the front: it waits
		// partner_wait for a second one (hivecommons/hive#28920), then the
		// ordinary drain is cheaper than a pull request.
		return c.trainLineWaits(plan.owner, plan.repo, pr), nil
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
			c.info("train pull request: member left the batch before the build", "repo", plan.displayRepo, "pr", m.PR, "reason", reason)
			c.trainPRUnseatMember(plan, m, reason)
			continue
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
			continue
		}
		if hgithub.IsWorkflowPermissionRefusal(err) {
			// The App may not push the workflow change this member brings.
			// That is this member's limit, not the base's.
			c.info("train pull request: GitHub refuses the member's workflow change from the App and it leaves the batch", "repo", plan.displayRepo, "pr", m.PR)
			c.trainPRUnseatMember(plan, m, "workflow-permission")
			continue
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
		if pr.GetMerged() {
			return false, trainPRMemberMerged, nil
		}
		return false, "closed", nil
	}
	if pr.GetDraft() {
		return false, "draft", nil
	}
	if c.isForkPR(pr) {
		return false, trainPRMemberFork, nil
	}
	if c.isHeld(labelNames(pr.Labels)) || c.mergeHoldLabel(labelNames(pr.Labels)) != "" {
		return false, "held", nil
	}
	if pr.GetHead().GetSHA() != m.Head {
		return false, "head-moved", nil
	}
	if ej, ok := c.trainPREjected(plan.owner, plan.repo, m.PR); ok && ej.Head == m.Head {
		return false, trainPRMemberEjectedPrefix + ej.Check, nil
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
		// ReasonAwaitsCheck, not CommitCIReasonIsPending: the latter does not
		// know "required-check-pending:<name>", the reason a re-running
		// required check gives.
		if cistatus.ReasonAwaitsCheck(st.Reason) {
			return false, trainPRMemberChecksRunningPrefix + st.Reason, nil
		}
		return false, "checks-" + st.Reason, nil
	}
	// Two lanes ask CI awareness only after the point a waiting member is
	// evaluated to, so the batch asks it for every member.
	if reason, err := c.ciAwarenessMergeGate(ctx, plan.owner, plan.repo, pr, m.Head); err != nil {
		return false, "", err
	} else if reason != "" {
		return false, reason, nil
	}
	// The train pull request carries the member's diff onto the base, so a
	// workflow edit still needs its owner's approval here, one withdrawn
	// since the lane read it included.
	if reason, err := c.workflowFenceGate(ctx, plan.displayRepo, plan.owner, plan.repo, pr, m.Head); err != nil {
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
		// Merged outside trainPRMergeGreen, possibly by a person before its
		// checks were green: that proves nothing about the other half of a
		// red batch, so nobody is blamed by elimination.
		s.Rest = nil
		c.trainPRFinish(ctx, plan, s, pr.GetMergeCommitSHA())
		return trainPRMergedReason(s.Number), nil
	}
	if pr.GetState() != "open" {
		// Closed by a person or by an earlier bisection: nothing to land,
		// nothing to keep, and nothing to say on a pull request that is
		// already closed.
		c.trainPRVoid(ctx, plan, s, "")
		return "", nil
	}
	if pr.GetHead().GetSHA() != s.HeadSHA {
		c.warn("train pull request: head moved; voiding and rebuilding", "repo", plan.displayRepo, "pr", s.Number)
		c.trainPRVoid(ctx, plan, s, "its own branch was changed after the hive built it, so its checks no longer prove what it would merge")
		return c.trainPRRebuild(ctx, plan, g, s.Builds+1)
	}
	// The branch's own tip: GitHub keeps a pull request's base.sha at the tip
	// of its last push, so it never shows that the base moved since.
	tip, err := t.ReadBranchSHA(ctx, full, s.Base)
	if err != nil {
		return "", err
	}
	if tip != s.BaseSHA && !c.trainPRBaseMoveHarmless(ctx, plan, s, pr) {
		c.info("train pull request: the base moved under the proof; voiding and rebuilding from the new tip", "repo", plan.displayRepo, "pr", s.Number)
		c.trainPRVoid(ctx, plan, s, fmt.Sprintf("something else was merged into `%s` after this merge train was built, so its checks no longer prove the tree `%s` would have", s.Base, s.Base))
		return c.trainPRRebuild(ctx, plan, g, s.Builds+1)
	}
	// A member that lost eligibility (a hold, a push, a closed pull
	// request, a change request, its own checks) leaves the batch; the
	// proof is only valid for the heads it was built on.
	// A member whose own checks are only running again, on the head the
	// train carries, has lost nothing: a label the hive or a person puts on
	// it re-runs its label-triggered checks for about a minute, and the
	// train used to be thrown away for that (hivecommons/hive#27720). The
	// train waits and merges nothing until they are green again. The wait
	// is short (member_wait): while a train is open every other merge on
	// the base waits behind it, so a member that stays busy leaves and the
	// train is rebuilt without it, with no cooldown.
	waiting := 0
	for _, m := range s.Members {
		eligible, reason, err := c.trainPRMemberEligible(ctx, plan, m)
		if err != nil {
			return "", err
		}
		if eligible {
			continue
		}
		if trainPRMemberWaits(reason) {
			if waiting == 0 {
				waiting = m.PR
			}
			continue
		}
		c.info("train pull request: member lost eligibility; rebuilding without it", "repo", plan.displayRepo, "pr", m.PR, "reason", reason, "train_pr", s.Number)
		c.trainPRVoid(ctx, plan, s, trainPRMemberLeftWords(m.PR, reason))
		return c.trainPRRebuild(ctx, plan, g, s.Builds+1)
	}
	if waiting != 0 {
		if s.WaitingFor != waiting || s.WaitingSince.IsZero() {
			s.WaitingFor, s.WaitingSince = waiting, c.clock()
			c.trainPRSetSession(key, s)
			c.info("train pull request: a member's own checks are running again; the train waits for them", "repo", plan.displayRepo, "pr", waiting, "train_pr", s.Number, "at_most", c.trainPRPolicy().memberWait())
		}
		if waited := c.clock().Sub(s.WaitingSince); waited > c.trainPRPolicy().memberWait() {
			c.info("train pull request: a member's own checks are still running; rebuilding without it", "repo", plan.displayRepo, "pr", waiting, "train_pr", s.Number, "waited", waited.Round(time.Second))
			c.trainPRVoid(ctx, plan, s, fmt.Sprintf("the checks of #%d itself were still running after %s. The merge train is built again without it, and #%d takes a later one", waiting, c.trainPRPolicy().memberWait(), waiting))
			return c.trainPRRebuild(ctx, plan, g, s.Builds+1, waiting)
		}
		return trainPROpenReason(s.Number, 1, len(s.Members)), nil
	}
	if s.WaitingFor != 0 {
		s.WaitingFor, s.WaitingSince = 0, time.Time{}
		c.trainPRSetSession(key, s)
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
	// verdict bisection narrows. Prow's tide stays pending on every train
	// pull request, so it is not waited for (hivecommons/hive#28351).
	failing := trainPRFirstFailing(st.NotGreen)
	red := failing != trainPRNoFailingCheck && st.OnlyMetaChecksInFlight() && !hgithub.CommitCIReasonIsPending(st.Reason) && st.Reason != "ci-unverified"
	if !red {
		if c.clock().Sub(s.BuiltAt) > c.trainPRPolicy().proofTTL() {
			c.warn("train pull request: checks did not finish in time; the base merges one front at a time for now", "repo", plan.displayRepo, "pr", s.Number, "reason", st.Reason, "waited", c.clock().Sub(s.BuiltAt).Round(time.Minute))
			c.trainPRVoid(ctx, plan, s, fmt.Sprintf("its checks did not finish within %s", c.trainPRPolicy().proofTTL()))
			c.trainPRSetCooldown(key, c.clock().Add(trainPRCooldownProof))
			return "", nil
		}
		return trainPROpenReason(s.Number, 1, len(s.Members)), nil
	}

	// A check failed on the combined tree: bisect. A single member
	// failing alone is the culprit and leaves the train; its
	// required-check-failing verdict keeps it out of the next plan, and
	// the same-pass exclusion keeps it out of the rebuild below.
	if len(s.Members) == 1 {
		culprit := s.Members[0]
		c.info("train pull request: the member failed on the combined tree and leaves the train", "repo", plan.displayRepo, "pr", culprit.PR, "check", failing)
		c.trainPRSendBack(ctx, plan, culprit, failing, s.Number, "it was tested alone on top of the base")
		c.trainPRVoid(ctx, plan, s, fmt.Sprintf("check `%s` failed with #%d alone on top of `%s`. #%d leaves the merge train and goes back to its author with that check named; the others form the next train", failing, culprit.PR, s.Base, culprit.PR))
		return c.trainPRRebuild(ctx, plan, g, s.Builds+1, culprit.PR)
	}
	half := trainPRBisect(s.Members)
	rest := trainPRRest(s.Members, half)
	c.info("train pull request: a check failed on the combined tree; bisecting", "repo", plan.displayRepo, "pr", s.Number, "members", trainPRMemberNumbers(s.Members), "next", trainPRMemberNumbers(half), "check", failing)
	c.trainPRVoid(ctx, plan, s, fmt.Sprintf("check `%s` failed on the combined tree of %s. To find the pull request that causes it, the hive now tests %s without %s", failing, trainPRMemberNumbers(s.Members), trainPRMemberNumbers(half), trainPRMemberNumbers(rest)))
	reason, err := c.trainPRRebuildWith(ctx, plan, g, half, s.Builds+1)
	if err == nil {
		// The half that is now under test remembers what it was split from:
		// if it lands green, the fault is in the rest (trainPRFinish). The
		// rest is every member of the red batch the new train does not
		// carry, read from what was built: a member of the half that left
		// during the build (trainPRBuild shrinks the batch) is as suspect
		// as the other half, and must not let that half be blamed alone.
		if next := c.trainPRSessionFor(key); next != nil && next.Number != s.Number {
			next.Rest, next.FailedCheck = trainPRRest(s.Members, next.Members), failing
			c.trainPRSetSession(key, next)
		}
	}
	return reason, err
}

// trainPRNoFailingCheck is trainPRFirstFailing's answer when no test failed.
const trainPRNoFailingCheck = ""

// trainPRFirstFailing names one failing check (sorted, so the reason is
// stable), trainPRNoFailingCheck when the state named none. A merge gate such as Prow's
// tide is not a test and is never the answer.
func trainPRFirstFailing(notGreen map[string]bool) string {
	names := make([]string, 0, len(notGreen))
	for name := range notGreen {
		if !hgithub.IsMetaCheck(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return trainPRNoFailingCheck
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

// trainPRFinish verifies the members merged and records the audits.
func (c *Engine) trainPRFinish(ctx context.Context, plan *mergeTrainPlan, s *trainPRSession, mergeSHA string) {
	t := c.trainPRTransport()
	full := plan.owner + "/" + plan.repo
	c.recordTrainPRMembers(ctx, t, plan, s, mergeSHA)
	if err := t.DeleteTrainBranch(ctx, full, s.Branch); err != nil {
		c.debug("train pull request: could not delete the merged train branch", "repo", plan.displayRepo, "branch", s.Branch, "error", err)
	}
	c.trainPRClearSession(trainPRSessionKey(plan.owner, plan.repo, s.Base))
	c.info("train pull request: merged", "repo", plan.displayRepo, "base", s.Base, "pr", s.Number, "members", trainPRMemberNumbers(s.Members), "merge_sha", mergeSHA)
	// This train was one half of a batch that failed a check. It passed and
	// is on the base now, so the tree that failed is the base plus the other
	// half: when that half is one pull request, it is the culprit, found
	// without another build.
	if len(s.Rest) == 1 && s.FailedCheck != "" {
		c.info("train pull request: the other half of the red batch is one pull request; it is the culprit", "repo", plan.displayRepo, "pr", s.Rest[0].PR, "check", s.FailedCheck, "landed", trainPRMemberNumbers(s.Members))
		c.trainPRSendBack(ctx, plan, s.Rest[0], s.FailedCheck, s.Number, fmt.Sprintf("%s passed without it and merged", trainPRMemberNumbers(s.Members)))
	}
}

// recordTrainPRMembers records the merge of every member once GitHub reads it
// as merged. GitHub marks members a second or more after the train lands, so
// the ones it has not marked yet are asked again until trainPRMemberMarkWait
// is over; they used to go unrecorded (hivecommons/hive#28301).
func (c *Engine) recordTrainPRMembers(ctx context.Context, t trainPRTransport, plan *mergeTrainPlan, s *trainPRSession, mergeSHA string) {
	full := plan.owner + "/" + plan.repo
	wait, poll := c.trainPRMarkWait, c.trainPRMarkPoll
	if wait <= 0 {
		wait = trainPRMemberMarkWait
	}
	if poll <= 0 {
		poll = trainPRMemberMarkPoll
	}
	deadline := time.Now().Add(wait)
	left := s.Members
	for {
		var unmarked []trainPRMemberRef
		var lastErr error
		for _, m := range left {
			pr, err := t.ReadTrainPullRequest(ctx, full, m.PR)
			if err == nil && pr.GetMerged() {
				c.transport.RecordPRMergedAudit(full, m.PR, "merge", mergeSHA, hgithub.PRAuditPathSweep)
				continue
			}
			unmarked = append(unmarked, m)
			if err != nil {
				lastErr = err
			}
		}
		if left = unmarked; len(left) == 0 {
			return
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			c.warn("train pull request: GitHub has not marked members merged; their head commits are on the base, and the closed pull request scan records them once it does", "repo", plan.displayRepo, "members", trainPRMemberNumbers(left), "merge_sha", mergeSHA, "waited", wait, "error", lastErr)
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(poll):
		}
	}
}

// trainPRVoid closes the train pull request and deletes its branch. The
// closed pull request is left closed (GitHub keeps the record); the
// branch is throwaway.
//
// why is the plain reason, left as one comment before the close so nobody
// has to read the hive's log to learn why a train ended
// (hivecommons/hive#27720: a train closed a minute after it opened, with no
// word). "" leaves none: the pull request was already closed by someone.
func (c *Engine) trainPRVoid(ctx context.Context, plan *mergeTrainPlan, s *trainPRSession, why string) {
	t := c.trainPRTransport()
	full := plan.owner + "/" + plan.repo
	if why = strings.TrimSpace(why); why != "" {
		// The train pull request is the hive's own, so the write-back gate
		// refuses this only where the repository's write-backs are off. The
		// comment carries trainPRCloseMarker and is written once: the pull
		// request is closed and its session cleared right below.
		body := trainPRCloseComment(why)
		commenter, ok := c.transport.(trainPRCommenter)
		if d := c.writebackAllowed(plan.displayRepo, writeback.Item{Number: s.Number, IsPR: true, HiveAuthored: true}, writeback.KindHoldGateNotice, body); !ok || !d.Allowed {
			c.debug("train pull request: closing comment not written", "repo", plan.displayRepo, "pr", s.Number, "writeback", d.Reason)
		} else if err := commenter.CreateIssueComment(ctx, full, s.Number, body); err != nil { // writeback:gated - writebackAllowed ran on the line above
			c.warn("train pull request: could not leave the closing comment", "repo", plan.displayRepo, "pr", s.Number, "error", err)
		}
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
	if g != nil && c.trainPRNotServedWhy(plan.owner, plan.repo, g.Base) != "" {
		// The numbers changed while the train was open: its members go on
		// one at a time.
		return "", nil
	}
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
// half).
func (c *Engine) trainPRRebuildWith(ctx context.Context, plan *mergeTrainPlan, g *mergeTrainGroup, members []trainPRMemberRef, builds int) (string, error) {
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

// ---- why a train ended, and who it sends back ----

const (
	// trainPRMemberMerged is the eligibility reason of a member that merged
	// outside its train.
	trainPRMemberMerged = "merged"
	// trainPRMemberFork is the reason of a pull request from a fork, which
	// merges the ordinary way.
	trainPRMemberFork = "fork"
	// trainPRMemberChecksRunningPrefix starts the reason of a member whose
	// own required checks are running again on the head the train carries.
	trainPRMemberChecksRunningPrefix = "checks-running-"
	// trainPRMemberEjectedPrefix starts the reason of a member a train
	// already sent back at this head; the failing check follows.
	trainPRMemberEjectedPrefix = "ejected-required-check-failing:"
	// trainPRCloseMarker and trainPRSentBackMarker mark the hive's two
	// train comments, so tools can find them.
	trainPRCloseMarker    = "<!-- hive-train-closed -->"
	trainPRSentBackMarker = "<!-- hive-train-sent-back -->"
)

// trainPRCommenter is the comment surface of the transport.
type trainPRCommenter interface {
	CreateIssueComment(ctx context.Context, repo string, number int, body string) error
}

// trainPRMemberWaits reports whether a member's ineligibility is only a
// wait: its own checks, or a workflow on its head, are running. Nothing
// about the head the train carries has changed.
func trainPRMemberWaits(reason string) bool {
	return strings.HasPrefix(reason, trainPRMemberChecksRunningPrefix) || strings.HasPrefix(reason, prstage.CIAwarenessReasonInFlight)
}

// trainPRMemberLeftWords says in plain words why a member can no longer
// ride the train.
func trainPRMemberLeftWords(number int, reason string) string {
	ref := "#" + strconv.Itoa(number)
	switch {
	case reason == trainPRMemberMerged:
		return ref + " was merged by itself, outside this merge train, which moved the base under it"
	case reason == "closed":
		return ref + " was closed"
	case reason == "draft":
		return ref + " was turned back into a draft"
	case reason == trainPRMemberFork:
		return ref + " comes from a fork, whose code a merge train does not run; it merges the ordinary way"
	case reason == "held":
		return ref + " was put on hold"
	case reason == "head-moved":
		return ref + " got a new commit, and this merge train was built from its earlier one"
	case reason == "conflicting":
		return ref + " no longer merges cleanly"
	case reason == "changes-requested":
		return "a reviewer asked for changes on " + ref
	case strings.HasPrefix(reason, trainPRMemberEjectedPrefix):
		return ref + " already failed check `" + strings.TrimPrefix(reason, trainPRMemberEjectedPrefix) + "` in a merge train at this commit"
	case strings.HasPrefix(reason, "checks-"):
		return "a required check of " + ref + " is no longer green (" + strings.TrimPrefix(reason, "checks-") + ")"
	default:
		return ref + " can no longer be merged by the hive (" + reason + ")"
	}
}

// trainPRCloseComment is the one comment the hive leaves on a train pull
// request it closes without merging.
func trainPRCloseComment(why string) string {
	return "Closing this merge train without merging it: " + strings.TrimSuffix(why, ".") + ".\n\n" +
		"The pull requests it carried are untouched. The ones that can still merge take their place in the next merge train.\n\n" + trainPRCloseMarker
}

// trainPRRest is the members of a red batch that the bisection's next
// build leaves out.
func trainPRRest(members, half []trainPRMemberRef) []trainPRMemberRef {
	in := map[int]bool{}
	for _, m := range half {
		in[m.PR] = true
	}
	var rest []trainPRMemberRef
	for _, m := range members {
		if !in[m.PR] {
			rest = append(rest, m)
		}
	}
	return rest
}

func trainPREjectionKey(owner, repo string, number int) string {
	return strings.ToLower(owner+"/"+repo) + "#" + strconv.Itoa(number)
}

// trainPREjected returns the head a train sent number back at.
func (c *Engine) trainPREjected(owner, repo string, number int) (trainPREjection, bool) {
	st := &c.memory().trainPR
	st.mu.Lock()
	defer st.mu.Unlock()
	ej, ok := st.ejected[trainPREjectionKey(owner, repo, number)]
	return ej, ok
}

// trainPRSentBackReason is the reason a head a train sent back does not merge:
// the check that failed on the combined tree, in the words of a red required
// check, so the pull request goes back to "PR in progress" and a worker gets
// it like any other red one (hivecommons/hive#28351). Its own checks are green,
// so without this the next pass read it as ready to merge. "" for every other
// head: a new commit is judged afresh.
func (c *Engine) trainPRSentBackReason(owner, repo string, number int, head string) string {
	if ej, ok := c.trainPREjected(owner, repo, number); ok && ej.Head != "" && strings.EqualFold(ej.Head, head) {
		return requiredCheckFailingPrefix + ej.Check
	}
	return ""
}

// trainPRSendBack tells m's author that it fails check on the combined tree
// and keeps that commit out of every lane's trains (trainPRMemberEligible).
// The lane that found it also keeps its required-check-failing verdict,
// which sends the pull request to the fix lane with the check named. how
// says how the hive knows.
//
// Nothing is kept out silently: the word goes on the pull request itself
// when the write-back gate allows it there, otherwise on the train pull
// request, which is the hive's own and names the pull request. When neither
// can be written the commit is not kept out, and the next train finds it
// again.
func (c *Engine) trainPRSendBack(ctx context.Context, plan *mergeTrainPlan, m trainPRMemberRef, check string, train int, how string) {
	full := plan.owner + "/" + plan.repo
	body := fmt.Sprintf("This pull request left the merge train: check `%s` failed when it was merged together with the current base in merge train #%d (%s).\n\n"+
		"Its own checks can be green and this still be true: the failure shows on the combined tree, with what is on the base now. "+
		"Update this branch from the base and fix what `%s` reports there; a new commit puts it back in line for a merge train.\n\n%s",
		check, train, how, check, trainPRSentBackMarker)
	// A forge with no comment surface has nothing to tell with; there the
	// verdict alone stands, as it always did.
	commenter, canComment := c.transport.(trainPRCommenter)
	told := !canComment
	if canComment {
		// The gate's view of the pull request, read fresh: a culprit found
		// by elimination was never read by this pass.
		item := writeback.Item{Number: m.PR, IsPR: true}
		pr := plan.trainPRMembers[m.PR]
		if pr == nil {
			if t := c.trainPRTransport(); t != nil {
				pr, _ = t.ReadTrainPullRequest(ctx, full, m.PR)
			}
		}
		if pr != nil {
			item.Author, item.Labels, item.CreatedAt = hgithub.SafeGetLogin(pr.GetUser()), labelNames(pr.Labels), pr.GetCreatedAt().Time
			item.HiveAuthored = hasLabel(item.Labels, selfSatisfyAuthorHive)
		}
		if d := c.writebackAllowed(plan.displayRepo, item, writeback.KindHoldGateNotice, body); !d.Allowed {
			c.info("train pull request: the write-back gate keeps the hive off the pull request that left the train; the train pull request carries the word instead", "repo", plan.displayRepo, "pr", m.PR, "writeback", d.Reason)
		} else if err := commenter.CreateIssueComment(ctx, full, m.PR, body); err != nil { // writeback:gated - writebackAllowed ran on the line above
			c.warn("train pull request: could not tell the pull request why it left the train", "repo", plan.displayRepo, "pr", m.PR, "error", err)
		} else {
			told = true
		}
		if !told {
			note := fmt.Sprintf("#%d left the merge train: check `%s` failed when it was merged together with the base in this merge train (%s). Its author needs to update that branch from the base and fix what `%s` reports there; a new commit puts it back in line.\n\n%s",
				m.PR, check, how, check, trainPRSentBackMarker)
			if d := c.writebackAllowed(plan.displayRepo, writeback.Item{Number: train, IsPR: true, HiveAuthored: true}, writeback.KindHoldGateNotice, note); !d.Allowed {
				c.warn("train pull request: nowhere to say which pull request failed", "repo", plan.displayRepo, "pr", m.PR, "train_pr", train, "writeback", d.Reason)
			} else if err := commenter.CreateIssueComment(ctx, full, train, note); err != nil { // writeback:gated - writebackAllowed ran on the line above
				c.warn("train pull request: could not say which pull request failed", "repo", plan.displayRepo, "pr", m.PR, "train_pr", train, "error", err)
			} else {
				told = true
			}
		}
	}
	if !told {
		c.warn("train pull request: the pull request that failed is not kept out of trains, because nobody could be told why", "repo", plan.displayRepo, "pr", m.PR, "check", check)
		return
	}
	st := &c.memory().trainPR
	st.mu.Lock()
	if st.ejected == nil {
		st.ejected = map[string]trainPREjection{}
	}
	st.ejected[trainPREjectionKey(plan.owner, plan.repo, m.PR)] = trainPREjection{Head: m.Head, Check: check, Train: train}
	st.mu.Unlock()
	c.noteMergeTrainOutcome(plan.lane, plan.owner, plan.repo, m.PR, m.Head, "required-check-failing:"+check)
}
