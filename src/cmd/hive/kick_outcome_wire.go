package main

import (
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/kickoutcome"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

// Per-kick outcome record, host wiring (hivecommons/hive#18916).
//
// pkg/kickoutcome keeps the record; this file feeds it the signals the hive
// already has: the fan-out kick observer (a kick was delivered), the runtime's
// turn-end classification, the relay's pull-request, push and comment events,
// and the callers that know who or what is kicking (the governor here; the
// dashboard in pkg/dashboard). Nothing here reads agent text into a prompt.

// kickOutcomesFile is the durable record under the hive's data root.
const kickOutcomesFile = "kick-outcomes.json"

var (
	kickOutcomesOnce  sync.Once
	kickOutcomesStore *kickoutcome.Store
)

// kickOutcomesFor is the process's kick outcome store, opened on first use. A
// corrupt or unreadable file starts the store empty with a warning: a lost
// record must not stop kicks.
func kickOutcomesFor(cfg *config.Config, logger *slog.Logger) *kickoutcome.Store {
	kickOutcomesOnce.Do(func() {
		path := ""
		if cfg != nil {
			path = filepath.Join(wfstore.Root(cfg.Data.WorkflowsDir), kickOutcomesFile)
		}
		s, err := kickoutcome.Open(path, logger)
		if err != nil && logger != nil {
			logger.Warn("kick outcomes unreadable; starting empty", "path", path, "error", err)
		}
		kickOutcomesStore = s
	})
	return kickOutcomesStore
}

// kickOutcomeTurnEnded files how an agent's kicked turn ended. The agent
// manager's refusal flag, when set and not a startup deferral, also marks the
// kick as declined by the agent's own model.
func kickOutcomeTurnEnded(s *kickoutcome.Store, status func(agent string) (*crux.Process, error), agent string, o crux.KickOutcome) {
	if s == nil {
		return
	}
	s.TurnEnded(agent, o.Kind, o.Reason, o.KickAt, o.At)
	if status == nil {
		return
	}
	if p, err := status(agent); err == nil && p != nil && p.KickRefused &&
		!strings.Contains(p.KickRefusalReason, workflowStartupDeferral) && p.LastKick != nil && p.LastKick.Equal(o.KickAt) {
		s.Declined(agent, p.KickRefusalReason, o.At)
	}
}

// kickOutcomeDelivered files a delivered kick from a fan-out kick event.
func kickOutcomeDelivered(s *kickoutcome.Store, ev crux.KickEvent) {
	if ev.Event == crux.KickEventDelivered {
		s.Delivered(ev.Agent, ev.At)
	}
}

// kickOutcomeAgentAction files a successful relay write on the agent's kick.
// A write that changed nothing (AgentAction.NoOp) is not an action.
func kickOutcomeAgentAction(s *kickoutcome.Store, a github.AgentAction) {
	if a.NoOp {
		return
	}
	switch a.Kind {
	case github.AgentActionPush:
		s.Pushed(a.Agent, a.Branch, a.SHA, a.At)
	case github.AgentActionComment:
		s.Commented(a.Agent, a.At)
	case github.AgentActionReview:
		s.Reviewed(a.Agent, a.At)
	default:
		if kind, ok := kickOutcomeWriteKinds[a.Kind]; ok {
			s.Wrote(a.Agent, kind, a.Repo, a.Number, a.At)
		}
	}
}

// kickOutcomeWriteKinds maps the relay's other write kinds to the outcome
// each one stands for (hivecommons/hive#23125).
var kickOutcomeWriteKinds = map[string]string{
	github.AgentActionIssueCreate:   kickoutcome.KindFiledIssue,
	github.AgentActionClose:         kickoutcome.KindClosed,
	github.AgentActionClaim:         kickoutcome.KindClaimed,
	github.AgentActionRequestReview: kickoutcome.KindRequestedReview,
	github.AgentActionEditPR:        kickoutcome.KindEditedPR,
	github.AgentActionLabel:         kickoutcome.KindLabelled,
}

// kickOutcomeSender wraps the governor's kick delivery: it says the kick is
// the governor's (or a workflow hand-off's, when workflowKick says so) and
// files a refusal the hive's delivery checks raise. A busy bounce is a
// deferral, not a refusal, and is left to the next pass. kickID is the id
// minted for this kick attempt (hivecommons/hive#28931) and passes through
// untouched.
func kickOutcomeSender(s *kickoutcome.Store, send func(agent, message, kickID string) error, workflowKick func(agent, message string) bool) func(agent, message, kickID string) error {
	return func(agent, message, kickID string) error {
		kind := kickoutcome.TriggerGovernor
		if workflowKick != nil && workflowKick(agent, message) {
			kind = kickoutcome.TriggerWorkflowDispatch
		}
		s.Intend(agent, kickoutcome.Trigger{Kind: kind, Actor: "governor"})
		err := send(agent, message, kickID)
		if err != nil && !isKickBusy(err) {
			if code := dashboard.ClassifyKickRefusal(err.Error()); code != "" {
				s.Refused(agent, kickoutcome.Trigger{Kind: kind, Actor: "governor"}, code, err.Error(), time.Now())
			}
		}
		return err
	}
}

// kickOutcomeBackoffWithheld files a governor kick withheld during provider
// backoff as a refusal (provider_backoff, kick-refusals.md). The reason is
// built from the hive's own error class and retry time only: the provider
// error line is agent output, so it is never quoted here.
func kickOutcomeBackoffWithheld(s *kickoutcome.Store, agent, class string, retryIn time.Duration, at time.Time) {
	if s == nil {
		return
	}
	reason := "agent " + agent + " blocked: inference (" + class + "); next provider probe in " + retryIn.Round(time.Second).String()
	s.Refused(agent, kickoutcome.Trigger{Kind: kickoutcome.TriggerGovernor, Actor: "governor"}, "provider_backoff", reason, at)
}

// isKickBusy reports a busy bounce (agent mid-turn).
func isKickBusy(err error) bool { return errors.Is(err, crux.ErrAgentBusy) }

// kickOutcomeSource adapts the store to the dashboard's KickOutcomeSource, so
// the dashboard takes no import of pkg/kickoutcome. beadStores, when set,
// gives each kick the agent's bead activity (kickOutcomeBeads).
type kickOutcomeSource struct {
	s          *kickoutcome.Store
	beadStores func() map[string]*beads.Store
}

func (a kickOutcomeSource) Intend(agent, kind, actor string) {
	a.s.Intend(agent, kickoutcome.Trigger{Kind: kind, Actor: actor})
}

func (a kickOutcomeSource) Refused(agent, kind, actor, code, reason string, at time.Time) {
	a.s.Refused(agent, kickoutcome.Trigger{Kind: kind, Actor: actor}, code, reason, at)
}

func (a kickOutcomeSource) Latest() any {
	now := a.s.Now()
	out := map[string]kickoutcome.View{}
	for _, agent := range a.s.Agents() {
		if rs := a.records(agent, 1, now); len(rs) > 0 {
			out[agent] = kickoutcome.ViewOf(rs[0], now, true)
		}
	}
	return out
}

func (a kickOutcomeSource) Recent(agent string, n int) (any, any) {
	now := a.s.Now()
	kicks := []kickoutcome.Detail{}
	for i, r := range a.records(agent, n, now) {
		kicks = append(kicks, kickoutcome.DetailOf(r, now, i == 0))
	}
	if len(kicks) == 0 {
		return nil, kicks
	}
	return kicks[0].View, kicks
}

// records is the agent's last n kicks, newest first, with bead activity.
func (a kickOutcomeSource) records(agent string, n int, now time.Time) []kickoutcome.Record {
	rs := a.s.Records(agent, n)
	if a.beadStores != nil {
		kickOutcomeBeads(rs, a.beadStores()[agent], agent, now)
	}
	return rs
}

// canaryLeakBeadTitlePrefix starts the title of the advisory bead the hive
// files under a leaking agent's actor when a canary token leaks.
const canaryLeakBeadTitlePrefix = "Canary token leaked via "

// Metadata keys the hive stamps on the beads it files under an agent's actor
// while that agent's kick runs: the ioscan classifier advisory, the sandbox
// push broker's rejection advisory, and the prior-art filing refusal. The
// writers use these constants, so kickOutcomeBeads skips the same beads.
const (
	ioscanClassifierBeadKey       = "ioscan_classifier"
	sandboxBrokerRejectionBeadKey = "sandbox_broker_rejection"
	sandboxTimeoutBeadKey         = "sandbox_timeout"
	priorArtRefusalBeadKey        = "prior_art"
)

// hiveFiledBead reports a bead the hive itself filed under the agent's actor.
// A bead stamped filed_by=hive (beads.MarkHiveFiled) is the hive's whatever
// writer filed it; the clauses after it match beads written before the stamp.
func hiveFiledBead(b *beads.Bead) bool {
	return b.IsHiveFiled() || strings.HasPrefix(b.ExternalRef, beads.TopicRefPrefix) || b.Meta("rule") == ioscan.CanaryLeakRule ||
		strings.HasPrefix(b.Title, canaryLeakBeadTitlePrefix) ||
		b.Meta(ioscanClassifierBeadKey) != "" || b.Meta(sandboxBrokerRejectionBeadKey) != "" ||
		b.Meta(sandboxTimeoutBeadKey) != "" ||
		b.Meta(priorArtRefusalBeadKey) != ""
}

// kickOutcomeBeads fills each record (newest first, as Store.Records returns
// them) with the beads the agent created or closed in that kick's window
// (hivecommons/hive#20368). The window runs from the kick's start to its turn
// end, capped at RunningCeiling for a kick that never ended, at now, and at
// the start of the next kick.
//
// Only creation and closure count, never a plain update: the hive itself
// stamps metadata on agents' beads (sweeps, digests, synthesis), and those
// stamps move UpdatedAt without any agent work. The hive's own creations and
// closes under the agent's actor are skipped too: topic-claim beads (the hive
// opens and closes them as pull requests move), canary-leak advisories, the
// ioscan classifier, sandbox broker rejection and prior-art refusal beads,
// any bead stamped filed_by=hive, and the heal sweeps' and other hive closes
// (closed_by=hive; the creation of such a bead still counts).
func kickOutcomeBeads(rs []kickoutcome.Record, store *beads.Store, agent string, now time.Time) {
	if store == nil || len(rs) == 0 {
		return
	}
	ends := make([]time.Time, len(rs))
	for i, r := range rs {
		end := r.StartedAt.Add(kickoutcome.RunningCeiling)
		if r.EndedAt != nil && r.EndedAt.Before(end) {
			end = *r.EndedAt
		}
		if now.Before(end) {
			end = now
		}
		if i > 0 && rs[i-1].StartedAt.Before(end) {
			end = rs[i-1].StartedAt
		}
		ends[i] = end
	}
	in := func(i int, t time.Time) bool {
		return !t.IsZero() && !t.Before(rs[i].StartedAt) && t.Before(ends[i])
	}
	note := func(i int, t time.Time, closed bool) {
		if rs[i].Beads == nil {
			rs[i].Beads = &kickoutcome.BeadActivity{}
		}
		if closed {
			rs[i].Beads.Closed++
		} else {
			rs[i].Beads.Created++
		}
		if t.After(rs[i].Beads.At) {
			rs[i].Beads.At = t
		}
	}
	store.ReadEach(beads.ListFilter{Actor: &agent}, func(b *beads.Bead) {
		if hiveFiledBead(b) {
			return
		}
		for i := range rs {
			if in(i, b.CreatedAt.Time) {
				note(i, b.CreatedAt.Time, false)
			}
			if b.ClosedAt != nil && !advisory.IsHiveAutoClosed(b) && !b.IsHiveClosed() && in(i, b.ClosedAt.Time) {
				note(i, b.ClosedAt.Time, true)
			}
		}
	})
}
