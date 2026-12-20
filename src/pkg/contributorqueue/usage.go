package contributorqueue

import (
	"context"
	"time"

	"github.com/hivecommons/hive/pkg/contributorusage"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// HighPriorityLabels are the issue labels the usage takeover rule reads as
// High (or higher) priority: the hive's default urgent and high ranking
// labels (governor.labels.priority) and the plain priority/high.
var HighPriorityLabels = []string{"priority/critical-urgent", "priority/important-soon", "priority/high"}

// TaskList is list_tasks' answer: the tasks the agent may claim and the
// agent's own usage, so a caller sees when its quota resets beside the work.
type TaskList struct {
	Usage contributorusage.Summary `json:"usage"`
	Tasks []Task                   `json:"tasks"`
}

// ListTasksWithUsage is ListTasks with the agent's usage attached.
func (s *Service) ListTasksWithUsage(ctx context.Context, agent Agent, repo string, limit int) (TaskList, error) {
	tasks, err := s.ListTasks(ctx, agent, repo, limit)
	if err != nil {
		return TaskList{}, err
	}
	if tasks == nil {
		tasks = []Task{}
	}
	return TaskList{Usage: s.UsageStatus(agent), Tasks: tasks}, nil
}

// ReportUsage records the agent's own report_usage call: state is ok,
// limited, frozen or unknown, and resetsAt (zero when not known) is when a
// frozen or limited quota comes back. The report speaks for agent.ID, the
// identity the enrollment layer authenticated, never for an identity named
// in the request. A ccleft reading the hive measures for the same identity
// outranks it (contributorusage.Ledger).
func (s *Service) ReportUsage(agent Agent, state string, resetsAt time.Time) (contributorusage.Summary, error) {
	if !ValidAgentID(agent.ID) {
		return contributorusage.Summary{}, ErrBadAgentID
	}
	st, err := contributorusage.ParseState(state)
	if err != nil {
		return contributorusage.Summary{}, err
	}
	now := s.opts.Now().UTC()
	status, err := s.opts.Usage.RecordSelf(agent.ID, contributorusage.Report{State: st, ResetsAt: resetsAt, ReportedAt: now})
	if err != nil {
		return contributorusage.Summary{}, err
	}
	detail := string(st)
	if !resetsAt.IsZero() {
		detail += " until " + resetsAt.UTC().Format(time.RFC3339)
	}
	s.mu.Lock()
	s.record(agent.ID, Ref{}, "report-usage", detail)
	s.mu.Unlock()
	return status.Summary(), nil
}

// UsageStatus is usage_status: the agent's effective usage now.
func (s *Service) UsageStatus(agent Agent) contributorusage.Summary {
	return s.opts.Usage.Status(agent.ID, s.opts.Now().UTC()).Summary()
}

// usageTask is what the takeover rule needs to know about the issue.
func usageTask(is Issue) contributorusage.Task {
	t := contributorusage.Task{DueAt: is.DueAt}
	for _, l := range HighPriorityLabels {
		if hasLabel(is.Labels, l) {
			t.HighPriority = true
			break
		}
	}
	return t
}

// usageTakeover reports whether the live contributor claim on is ends early
// because its holder's usage makes the task takeover-eligible, and returns
// that claim (from its ledger marker) with the reason. Only an issue at
// stage/020-claimed held through the relay's own ledger comment qualifies: a
// person's or the hive's own claim is never this package's to end, and an
// unknown, ok or limited holder keeps its claim until the TTL.
func (s *Service) usageTakeover(is Issue, now time.Time) (Claim, string, bool) {
	if Stage(is.Labels) != StageClaimed {
		return Claim{}, "", false
	}
	who, ledgerID, ok := holder(is, s.opts.TTL, s.opts.LedgerAuthor, now)
	if !ok || ledgerID == 0 {
		return Claim{}, "", false
	}
	status := s.opts.Usage.Status(who, now)
	if status.State != contributorusage.StateFrozen {
		return Claim{}, "", false
	}
	// holder reported the marker live, and it clamps the expiry only
	// downwards, so the marker's own expiry is still ahead of now.
	_, expiry, _ := ParseMarker(ledgerComment(is, ledgerID))
	held := issueclaim.Claim{Identity: who, ExpiresAt: expiry}
	eff, why := contributorusage.EffectiveClaim(held, status, usageTask(is), now)
	if eff.Live(now) {
		return Claim{}, "", false
	}
	return Claim{Ref: is.Ref, Agent: who, ExpiresAt: expiry, LedgerID: ledgerID}, why, true
}
