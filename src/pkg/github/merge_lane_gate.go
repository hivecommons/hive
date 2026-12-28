package github

import (
	"context"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// Serialized lane outcomes (hivecommons/hive#10884). They mirror the
// mergelane package's outcomes; LaneOutcomeRefused is a refusal before the
// lane runs (for example a branch with GitHub's native merge queue).
const (
	LaneOutcomeFront    = "front"
	LaneOutcomeDeferred = "deferred"
	LaneOutcomeWaiting  = "waiting"
	LaneOutcomeUpdated  = "updated"
	LaneOutcomeLeft     = "left"
	LaneOutcomeMerged   = "merged"
	LaneOutcomeRefused  = "refused"
)

// LaneMergeRequest asks the serialized lane to merge one pull request into a
// hive-serialized repository. Every merge path applies all of its own gates
// first; the lane only adds.
type LaneMergeRequest struct {
	// Repo is "owner/repo".
	Repo string
	// Branch is the target branch; empty means the lane reads it from the PR.
	Branch string
	Number int
	// Path names the asking merge path (PRAuditPathSweep, PRAuditPathQueue,
	// PRAuditPathRelay).
	Path string
	// Method is the merge method; empty means squash (merge for forward-merge
	// PRs), as the sweep merges today.
	Method string
	// Authorize re-checks the path's own authorization for head at the final
	// re-check. nil fails closed.
	Authorize func(ctx context.Context, head string) error
	// FrontOnly reports that the path rejected the PR before the lane gate
	// (#11023). The lane re-evaluates it only when it is the current front,
	// never merges it, and lets it leave with the lane's own reason; any
	// other PR is not recorded.
	FrontOnly bool
	// ReleaseGoneFronts asks the lane to read every current front of Repo
	// (Number and Branch unset) and release one that can no longer merge into
	// its branch: closed, merged outside the lane, a draft or retargeted. The
	// sweeps list open PRs only, so no path calls in for such a front again.
	// The lane never merges, enqueues or writes to GitHub here.
	ReleaseGoneFronts bool
	// ReadFront asks the lane which pull request holds the front of Repo and
	// Branch (Number unset); the answer is LaneMergeResult.FrontPR. The lane
	// changes nothing and does not call GitHub.
	ReadFront bool
}

// LaneMergeResult is what the lane did. Reason is set for every no-merge.
type LaneMergeResult struct {
	Outcome string
	Reason  string
	SHA     string
	// Method is the merge method the lane used (set when merged).
	Method string
	// MergeError preserves the merge API failure while the lane holds the front.
	// Callers may use it to surface permission failures requiring human action.
	MergeError error
	// FrontPR answers a ReadFront request: the pull request at the front of
	// the lane, 0 when the lane is empty.
	FrontPR int
}

// Merged reports whether the lane merged the pull request.
func (r LaneMergeResult) Merged() bool { return r.Outcome == LaneOutcomeMerged }

// SerializedLaneGate is the lane gate the three merge paths consult for a
// hive-serialized repository (hivecommons/hive#10889).
type SerializedLaneGate func(ctx context.Context, req LaneMergeRequest) (LaneMergeResult, error)

// ReasonLaneUnavailable is the refusal when a repository is hive-serialized
// but no lane gate could be built: Hive makes no merge rather than merging
// directly.
const ReasonLaneUnavailable = "serialized merge lane unavailable: no merge"

// SetSerializedLane installs the per-repo merge strategy resolver and the
// serialized lane gate. strategy is read on every merge decision from
// configuration alone (no GitHub call); a nil strategy means every repo is
// direct and merges exactly as before.
func (c *Client) SetSerializedLane(strategy func(repo string) string, gate SerializedLaneGate) {
	if c == nil {
		return
	}
	c.mergePolicyMu.Lock()
	defer c.mergePolicyMu.Unlock()
	c.laneStrategy = strategy
	c.laneGate = gate
}

// SerializedLane returns the installed strategy resolver and lane gate. The
// automerge sweeps read it through their transport.
func (c *Client) SerializedLane() (strategy func(repo string) string, gate SerializedLaneGate) {
	if c == nil {
		return nil, nil
	}
	c.mergePolicyMu.RLock()
	defer c.mergePolicyMu.RUnlock()
	return c.laneStrategy, c.laneGate
}

// SerializedStrategy reports whether strategy puts repo on the serialized
// lane. It is the single branch point every merge path takes; it reads
// configuration only, so deciding direct needs no GitHub call.
func SerializedStrategy(strategy func(repo string) string, repo string) bool {
	return strategy != nil && strategy(repo) == config.MergeStrategyHiveSerialized
}

// RunSerializedLane sends req through gate, failing closed when no gate is
// installed. Callers reach it only after deciding the repository is
// hive-serialized.
func RunSerializedLane(ctx context.Context, gate SerializedLaneGate, req LaneMergeRequest) (LaneMergeResult, error) {
	if gate == nil {
		return LaneMergeResult{Outcome: LaneOutcomeRefused, Reason: ReasonLaneUnavailable}, nil
	}
	res, err := gate(ctx, req)
	if err != nil && strings.TrimSpace(res.Reason) == "" {
		res.Reason = err.Error()
	}
	return res, err
}
