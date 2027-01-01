package dashboard

import (
	"fmt"
	"strconv"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
)

// Reviewer capacity under Auto (hivecommons/hive#28692, plan step 3): with
// governor.flow_balance.bounds.reviewers on, the Flow panel's Auto moves the
// reviewer autoscaler's maximum one reviewer at a time — one more while
// review is the limit and every reviewer the lane may run is running with
// changes still waiting, one of those back when none wait. The rule is
// autobalance.AdviseFlowReviewers; what it writes is
// review.reviewers.autoscale.flow_added, the reviewers Auto added above the
// maximum the owner set, so the owner's own value is never overwritten and
// changing it by hand clears what Auto added. Each move is recorded in the
// change log as the flow controller, audited as flow_auto_reviewers and
// undone like any other entry.

// flowReviewersAudit is the audit action of one move of reviewer capacity.
// It is not one of flowCadenceActions: the producers' cool-down is theirs.
const flowReviewersAudit = "flow_auto_reviewers"

// flowReviewersWhat is what the hourly record names for a move of reviewer
// capacity.
const flowReviewersWhat = "reviewers"

// flowLastReviewersChange is when reviewer capacity last moved, by Auto or by
// an undo of one of its moves, within the wait; zero when it did not. The
// change log is the record: every such move is in it.
func (s *Server) flowLastReviewersChange(now time.Time, wait time.Duration) time.Time {
	if wait <= 0 {
		wait = autobalance.FlowCooldown
	}
	var last time.Time
	for _, e := range s.flow.changes.Since(now.Add(-wait)) {
		for _, c := range e.Changes {
			if c.Mode != autobalance.FlowReviewersMode {
				continue
			}
			if e.At.After(last) {
				last = e.At
			}
			if e.Undone && e.UndoneAt.After(last) {
				last = e.UndoneAt
			}
		}
	}
	return last
}

// flowAutoReviewers moves reviewer capacity one step when the rule says so.
// It runs on every board build while Auto acts and the bound is on, so it is
// quiet by its own guards: it decides under the config lock, after the last
// move it reads from the change log, so two board builds never both move.
func (s *Server) flowAutoReviewers(r autobalance.FlowReadings, t autobalance.FlowTargets, now time.Time) {
	if s.deps == nil || s.deps.Config == nil || s.deps.ReviewerAutoscaleStatus == nil {
		return
	}
	st := s.deps.ReviewerAutoscaleStatus()
	if !st.Enabled || st.Agent == "" {
		return
	}
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()

	a := &s.deps.Config.Review.Reviewers.Autoscale
	c := autobalance.AdviseFlowReviewers(r, t, autobalance.FlowReviewers{
		Lane: st.Agent, Max: a.EffectiveMax(), Cap: s.deps.Config.MaxAgentReplicasCap(), Added: max(a.FlowAdded, 0),
		Running: st.Current, Waiting: st.Backlog, LastChange: s.flowLastReviewersChange(now, r.Cooldown),
	})
	if c == nil {
		return
	}
	from, _ := strconv.Atoi(c.From)
	to, _ := strconv.Atoi(c.To)
	prev := a.FlowAdded
	a.FlowAdded = max(prev+to-from, 0)
	if _, err := s.saveConfigStrict(); err != nil {
		a.FlowAdded = prev
		if s.logger != nil {
			s.logger.Error("flow auto could not persist reviewer capacity", "error", err)
		}
		return
	}
	at := now.UTC()
	s.flowHistory().NoteChange(autobalance.FlowChange{What: flowReviewersWhat, From: c.From, To: c.To, By: autobalance.FlowChangeByHive}, at)
	s.flow.changes.Record(autobalance.FlowChangeEntry{
		ID: fmt.Sprintf("reviewers.%d", at.Unix()), At: at, Who: flowAutoWho, Why: c.Reason, Changes: []autobalance.Change{*c},
	})
	s.AuditLog(flowAutoWho, flowReviewersAudit, auditDetail("agent", c.Agent, "from", c.From, "to", c.To), "")
	s.refreshAndPersist()
}

// flowUndoReviewersRefused checks one reviewer-capacity change of an entry before
// an undo: "" when the lane's maximum is still what the change left, else
// why the undo is refused.
func flowUndoReviewersRefused(a config.ReviewerAutoscaleConfig, c autobalance.Change) string {
	if now := strconv.Itoa(a.EffectiveMax()); now != c.To {
		return fmt.Sprintf("the most reviewers is %s now, not %s, so somebody changed it since", now, c.To)
	}
	from, _ := strconv.Atoi(c.From)
	to, _ := strconv.Atoi(c.To)
	if a.FlowAdded < to-from {
		return fmt.Sprintf("the most reviewers is %s now, set by hand, so somebody changed it since", c.To)
	}
	return ""
}

// flowUndoReviewers puts back what one reviewer-capacity change moved.
func flowUndoReviewers(a *config.ReviewerAutoscaleConfig, c autobalance.Change) {
	from, _ := strconv.Atoi(c.From)
	to, _ := strconv.Atoi(c.To)
	a.FlowAdded = max(a.FlowAdded-(to-from), 0)
}
