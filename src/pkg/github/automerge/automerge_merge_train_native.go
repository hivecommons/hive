package automerge

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Hybrid merge queue, native leg (hivecommons/hive#26268).
//
// On a base with GitHub's merge queue the hive's train used to hand GitHub
// one member at a time: the front was enqueued, every sibling stayed parked
// at `merge-train:queued-behind` until the front had merged, and GitHub's
// queue — which tests the base plus every entry ahead of a PR in one merge
// group, with no new head on any branch — never held more than one of the
// train's PRs. The train's wall time stayed N x C.
//
// The hive now keeps what is its own (which PRs form a train, who is seated
// and in what order) and hands GitHub the testing and landing: a seated
// sibling on an opted-in queue base goes to the lane's normal path, which
// enqueues it, once every member ahead of it in the train is already in the
// queue on the hive's own entry at its current head. So the train enters
// GitHub's queue in the hive's order, one member after the other, and GitHub
// builds the merge groups speculatively. The hive never asks GitHub to jump
// the queue: that rebuilds every merge group in flight
// (EnqueueNativePullRequest sends no `jump`).
//
// Everything else stays as it was: a base without a queue, a static token, a
// repository or base not in auto_merge.native_merge_queue, a conflicting
// sibling, or a member ahead that is not queued (still being evaluated, a
// refused or rejected enqueue, a moved head) keeps the sibling parked behind
// the front exactly as before.

// mergeTrainNativeQueued reports whether a lane verdict says the hive's own
// entry holds the PR in GitHub's merge queue. A person's or another App's
// entry (nativeQueueReasonAlreadyQueued) is never kept as a verdict
// (noteMergeTrainOutcome), and a failed read, refused enqueue or rejection
// carries a different reason, so none of those admit the member behind.
func mergeTrainNativeQueued(reason string) bool {
	if strings.HasPrefix(reason, nativeQueueReasonAlreadyQueued) {
		return false
	}
	return reason == nativeQueueReason || strings.HasPrefix(reason, nativeQueueReasonOwnQueued)
}

// mergeTrainNativeAdmits reports whether a seated sibling may leave its
// place behind the front for the lane's normal path, which enqueues it in
// GitHub's merge queue: its base has a native queue the hive may use
// (nativeQueueEnabled: policy, allow-lists, App transport, probe), it is not
// conflicting, and every member ahead of it in the train's order is in the
// queue on the hive's entry at the head the train seated. The front is not a
// sibling and never asks; a PR outside every train is not either.
func (c *Engine) mergeTrainNativeAdmits(ctx context.Context, plan *mergeTrainPlan, pr *gh.PullRequest) bool {
	if c == nil || plan == nil || pr == nil || c.observeOnly {
		return false
	}
	number := pr.GetNumber()
	g, ok := plan.group(number)
	if !ok || g.Front() == number {
		return false
	}
	m, ok := g.members[number]
	if !ok || mergeTrainDirty(m.MergeableState) || mergeTrainDirty(pr.GetMergeableState()) {
		return false
	}
	if !c.nativeQueueEnabled(ctx, plan.owner+"/"+plan.repo, pr) {
		return false
	}
	for _, ahead := range g.Order {
		if ahead == number {
			return true
		}
		am, ok := g.members[ahead]
		if !ok {
			return false
		}
		v, ok := c.mergeTrainVerdictFor(plan.lane, plan.owner, plan.repo, ahead, am.HeadSHA)
		if !ok || !mergeTrainNativeQueued(v.reason) {
			return false
		}
	}
	return false
}

// mergeTrainParksSibling is the lanes' sibling gate: true parks the PR
// behind the train's front (the reason is mergeTrainSkip's), false hands it
// to the lane's normal path — it is not a sibling, it is one the native
// queue admits in the train's order (mergeTrainNativeAdmits), or it is one
// an open train pull request does not hold: a sibling whose merge lands
// beside it (trainPRLandsBeside). A base with an open train pull request
// also gets its session advanced here (trainPRMaybeReconcile), so a front
// parked away from the merge point does not stall it
// (hivecommons/hive#26268).
func (c *Engine) mergeTrainParksSibling(ctx context.Context, plan *mergeTrainPlan, pr *gh.PullRequest) bool {
	if pr == nil || !plan.isSibling(pr.GetNumber()) {
		return false
	}
	if c.mergeTrainNativeAdmits(ctx, plan, pr) {
		c.debug("merge train: sibling admitted to the native merge queue in train order", "repo", plan.displayRepo, "pr", pr.GetNumber(), "lane", plan.lane)
		return false
	}
	if g, ok := plan.group(pr.GetNumber()); ok {
		c.trainPRMaybeReconcile(ctx, plan, g)
		// The lands-beside question used to be asked only at the merge
		// point, which only the lane's front reaches. On a served base the
		// ready members form one group whatever they touch, and the open
		// train's own members ride it with their landable park reason — so
		// the front was often one of them, or one sharing a file with the
		// train, and every ready pull request behind it that shared nothing
		// with the train waited for the whole train for nothing
		// (hivecommons/hive#28944). Asked here, the sibling is handed to
		// the lane's normal path, which re-runs every gate on it, and the
		// merge point asks the question again before anything merges, so
		// this routing alone merges nothing.
		if s := c.trainPRSessionFor(trainPRSessionKey(plan.owner, plan.repo, g.Base)); s != nil &&
			c.trainPRServesBase(plan.owner, plan.repo, g.Base) &&
			c.trainPRLandsBeside(ctx, plan, plan.owner, plan.repo, s, pr) {
			return false
		}
	}
	return true
}
