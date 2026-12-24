package github

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A stage the issue reconciler just revised wins the cycle
// (hivecommons/hive#25097). A claim release removes the claim labels and then
// submits a ClaimReleased fact; the fact derives its stage from a snapshot the
// reconciler may have overtaken moments earlier, and its write put a stage
// back on an item the reconciler had just settled — a person who took
// stage/020-claimed off by hand watched stage/010-actionable come back within
// seconds, and a standing meta issue the reconciler had left stageless got a
// stage back.
//
// So the reconciler records the stage it wrote, per item, and the FactSink
// (every out-of-cycle writer: claim hooks, start marks, un-park, PR claim
// tracking) drops a submission for an item revised inside the window. The
// window is short compared with an enumeration cycle, so a fact that arrives
// after the revision has settled still applies; the next cycle re-derives from
// the item anyway, so a dropped fast fact costs at most one cycle of latency
// and never leaves a stale stage behind.
//
// The one exception is an un-park of an issue the reconciler has just parked at
// stage/045-needs-decision. That label is itself a park, so the next cycle
// derives 045 from it again and the decision would never take effect. Such an
// un-park goes through (allowUnpark, hivecommons/hive#26808).

const (
	// stageRevisionHoldWindow is how long a reconciler revision outranks an
	// out-of-cycle fact. It covers the burst of writes a claim release or a
	// webhook fans out (label removal, stage fact, PR cover) without holding
	// back a genuinely new fact for a whole cycle.
	stageRevisionHoldWindow = 2 * time.Minute
	// stageRevisionMax bounds the per-client revision ledger. Past it the map
	// is dropped wholesale, like the hive's other bounded caches: a dropped
	// entry only means the next fact for that item is not held.
	stageRevisionMax = 4096
)

// stageRevisionStamp is the stage the reconciler wrote for one item and when.
type stageRevisionStamp struct {
	stage stagelabels.Stage
	at    time.Time
}

// noteStageRevision records that the issue reconciler wrote stage for ref at
// at, so the FactSink does not overwrite it inside the hold window. A revision
// to stagelabels.None (a standing meta issue the reconciler left stageless) is
// recorded too: a fact adding any stage back is exactly the bounce #25097 saw.
func (c *Client) noteStageRevision(ref stageengine.Ref, stage stagelabels.Stage, at time.Time) {
	if c == nil || ref.Number <= 0 {
		return
	}
	key := ref.Key()
	c.stageRevisionMu.Lock()
	defer c.stageRevisionMu.Unlock()
	if c.stageRevisions == nil || len(c.stageRevisions) >= stageRevisionMax {
		c.stageRevisions = map[string]stageRevisionStamp{}
	}
	c.stageRevisions[key] = stageRevisionStamp{stage: stage, at: at}
}

// stageRevisionHeld reports whether ref was revised inside the hold window
// before at. The stage is returned for the audit line.
func (c *Client) stageRevisionHeld(ref stageengine.Ref, at time.Time) (stagelabels.Stage, bool) {
	if c == nil || ref.Number <= 0 {
		return stagelabels.None, false
	}
	c.stageRevisionMu.Lock()
	stamp, ok := c.stageRevisions[ref.Key()]
	c.stageRevisionMu.Unlock()
	if !ok || at.Sub(stamp.at) >= stageRevisionHoldWindow || at.Before(stamp.at) {
		return stagelabels.None, false
	}
	return stamp.stage, true
}

// resetStageRevisions clears the per-client revision ledger; tests call it so
// each case starts from "never revised".
func (c *Client) resetStageRevisions() {
	if c == nil {
		return
	}
	c.stageRevisionMu.Lock()
	defer c.stageRevisionMu.Unlock()
	c.stageRevisions = nil
}

// stageRevisionReportMax bounds the once-per-item audit line.
const stageRevisionReportMax = 4096

// stageRevisionReports is the once-per-item report ledger for a held fact, so
// a burst of facts on one revised item logs once.
var stageRevisionReports = struct {
	mu       sync.Mutex
	reported map[string]bool
}{}

// resetStageRevisionReports clears the once-per-item ledger; tests call it.
func resetStageRevisionReports() {
	stageRevisionReports.mu.Lock()
	defer stageRevisionReports.mu.Unlock()
	stageRevisionReports.reported = nil
}

func reportStageRevisionHeld(logger *slog.Logger, ref stageengine.Ref, stage stagelabels.Stage) {
	key := strings.ToLower(strings.TrimSpace(ref.Key()))
	stageRevisionReports.mu.Lock()
	if stageRevisionReports.reported == nil || len(stageRevisionReports.reported) >= stageRevisionReportMax {
		stageRevisionReports.reported = map[string]bool{}
	}
	first := !stageRevisionReports.reported[key]
	stageRevisionReports.reported[key] = true
	stageRevisionReports.mu.Unlock()
	if !first || logger == nil {
		return
	}
	logger.Info("stage facts: item was reconciled earlier in this cycle; dropping the out-of-cycle stage write",
		"ref", ref.String(), "reconciled_stage", stage.String())
}

// revisionGatedFactSink is the client's FactSink with the same-cycle revision
// rule applied: a submission for an item the issue reconciler just revised is
// dropped before it reaches the stage engine, so it can neither overwrite the
// stage label nor move the stage store. It returns nil, not an error: dropping
// the fact is not a failure, and the next cycle re-derives the item anyway.
type revisionGatedFactSink struct {
	c     *Client
	inner stageengine.FactSink
	// now is the clock the hold window is read against; nil means time.Now.
	// Tests that stamp a revision with a fixed time set it.
	now func() time.Time
}

// clock is the time the hold window is read against.
func (s revisionGatedFactSink) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s revisionGatedFactSink) allow(ref stageengine.Ref) bool {
	if s.c == nil || s.inner == nil {
		return false
	}
	if stage, held := s.c.stageRevisionHeld(ref, s.clock()); held {
		reportStageRevisionHeld(s.c.logger, ref, stage)
		return false
	}
	return true
}

// allowUnpark is allow for an un-park. When the stage the reconciler just wrote
// is the park itself (stage/045-needs-decision), the un-park goes through: no
// later cycle takes that label off (hivecommons/hive#26808). The engine
// re-reads the issue before it writes, so the un-park is not derived from the
// labels the reconciler overtook.
func (s revisionGatedFactSink) allowUnpark(ref stageengine.Ref) bool {
	if s.c != nil && s.inner != nil {
		if stage, held := s.c.stageRevisionHeld(ref, s.clock()); held && stage == stagelabels.IssueNeedsDecision {
			return true
		}
	}
	return s.allow(ref)
}

func (s revisionGatedFactSink) Claimed(ctx context.Context, ref stageengine.Ref, c stageengine.ClaimFact) error {
	if !s.allow(ref) {
		return nil
	}
	return s.inner.Claimed(ctx, ref, c)
}

func (s revisionGatedFactSink) ClaimReleased(ctx context.Context, ref stageengine.Ref, holder string) error {
	if !s.allow(ref) {
		return nil
	}
	return s.inner.ClaimReleased(ctx, ref, holder)
}

func (s revisionGatedFactSink) InProgress(ctx context.Context, ref stageengine.Ref, agent string, until time.Time) error {
	if !s.allow(ref) {
		return nil
	}
	return s.inner.InProgress(ctx, ref, agent, until)
}

func (s revisionGatedFactSink) CoveredBy(ctx context.Context, issue, pr stageengine.Ref) error {
	if !s.allow(issue) {
		return nil
	}
	return s.inner.CoveredBy(ctx, issue, pr)
}

func (s revisionGatedFactSink) AddressedBy(ctx context.Context, issue, pr stageengine.Ref) error {
	if !s.allow(issue) {
		return nil
	}
	return s.inner.AddressedBy(ctx, issue, pr)
}

func (s revisionGatedFactSink) Uncovered(ctx context.Context, issue, pr stageengine.Ref) error {
	if !s.allow(issue) {
		return nil
	}
	return s.inner.Uncovered(ctx, issue, pr)
}

func (s revisionGatedFactSink) Parked(ctx context.Context, ref stageengine.Ref, label string) error {
	if !s.allow(ref) {
		return nil
	}
	return s.inner.Parked(ctx, ref, label)
}

func (s revisionGatedFactSink) ReparkedOnNewDecision(ctx context.Context, ref stageengine.Ref, label string) error {
	if !s.allow(ref) {
		return nil
	}
	return s.inner.ReparkedOnNewDecision(ctx, ref, label)
}

func (s revisionGatedFactSink) Unparked(ctx context.Context, ref stageengine.Ref, by string) error {
	if !s.allowUnpark(ref) {
		return nil
	}
	return s.inner.Unparked(ctx, ref, by)
}

func (s revisionGatedFactSink) Closed(ctx context.Context, ref stageengine.Ref) error {
	if !s.allow(ref) {
		return nil
	}
	return s.inner.Closed(ctx, ref)
}

func (s revisionGatedFactSink) PRDecided(ctx context.Context, ref stageengine.Ref, d stageengine.PRDecisionFact) (stageengine.Transition, error) {
	if !s.allow(ref) {
		return stageengine.Transition{}, nil
	}
	return s.inner.PRDecided(ctx, ref, d)
}
