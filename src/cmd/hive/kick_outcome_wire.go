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

// kickOutcomeAgentAction files a relay push or comment.
func kickOutcomeAgentAction(s *kickoutcome.Store, a github.AgentAction) {
	switch a.Kind {
	case github.AgentActionPush:
		s.Pushed(a.Agent, a.Branch, a.SHA, a.At)
	case github.AgentActionComment:
		s.Commented(a.Agent, a.At)
	}
}

// kickOutcomeSender wraps the governor's kick delivery: it says the kick is
// the governor's (or a workflow hand-off's, when workflowKick says so) and
// files a refusal the hive's delivery checks raise. A busy bounce is a
// deferral, not a refusal, and is left to the next pass.
func kickOutcomeSender(s *kickoutcome.Store, send func(agent, message string) error, workflowKick func(agent, message string) bool) func(agent, message string) error {
	return func(agent, message string) error {
		kind := kickoutcome.TriggerGovernor
		if workflowKick != nil && workflowKick(agent, message) {
			kind = kickoutcome.TriggerWorkflowDispatch
		}
		s.Intend(agent, kickoutcome.Trigger{Kind: kind, Actor: "governor"})
		err := send(agent, message)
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
// the dashboard takes no import of pkg/kickoutcome.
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
	views := make(map[string]kickoutcome.View)
	for _, agent := range a.s.Agents() {
		records := a.records(agent, 1)
		if len(records) != 0 {
			views[agent] = kickoutcome.ViewOf(records[0], time.Now(), true)
		}
	}
	return views
}

// records enriches kick records from the periodically reloaded agent ledger.
// Actor is the bead's stored actor, not an audit trail of individual writers;
// timestamps are the last retained state, not a history of every edit.
// Topic-claim beads are skipped: the hive itself closes them when a claimed
// PR merges or closes and bumps them when the head branch changes, so their
// timestamps say nothing about the agent's turn. A kick that never ended is
// windowed only up to RunningCeiling after its start, the point past which
// Derive stops treating it as running. Canary-leak advisory beads are skipped
// too: handleCanaryLeak files them under the leaking agent's actor, but the
// hive wrote them. So are the other beads the hive files under an agent's
// actor (see isHiveFiledBead): ioscan classifier advisories, sandbox push
// broker rejections and prior-art filing refusals. A bead carrying the staleness sweep's stale_unverified mark
// was last written by that sweep (an agent re-report clears the mark), so its
// UpdatedAt is not counted as an agent update. Likewise an advisory bead the
// heal sweeps auto-closed (app-auth, repo-access, PR-linked on merge) was
// closed and last written by the hive, so neither its ClosedAt nor its
// UpdatedAt is counted; its CreatedAt still is. A bead closed before a
// kick's window began is not counted as updated in it: the hive's own
// metadata stamps on closed beads (retro_analyzed_at, the digest's
// resolved_at) bump UpdatedAt without any agent work. A reopened bead keeps
// its old ClosedAt, so that rule applies only while the bead is still closed.
func (a kickOutcomeSource) records(agent string, n int) []kickoutcome.Record {
	records := a.s.Records(agent, n)
	if a.beadStores == nil {
		return records
	}
	store := a.beadStores()[agent]
	if store == nil {
		return records
	}
	now := time.Now()
	store.ReadEach(beads.ListFilter{Actor: &agent}, func(b *beads.Bead) {
		if strings.HasPrefix(b.ExternalRef, beads.TopicRefPrefix) || isHiveFiledBead(b) {
			return
		}
		sweptStale := b.Meta(advisory.StaleUnverifiedMetadataKey) != ""
		hiveClosed := advisory.IsHiveAutoClosed(b)
		for i := range records {
			r := &records[i]
			end := now
			if r.EndedAt != nil {
				end = *r.EndedAt
			} else if ceiling := r.StartedAt.Add(kickoutcome.RunningCeiling); ceiling.Before(end) {
				end = ceiling
			}
			if i > 0 && records[i-1].StartedAt.Before(end) {
				end = records[i-1].StartedAt
			}
			inWindow := func(t time.Time) bool {
				return !t.IsZero() && !t.Before(r.StartedAt) && !t.After(end) &&
					(i == 0 || t.Before(records[i-1].StartedAt))
			}
			created := inWindow(b.CreatedAt.Time)
			closed := !hiveClosed && b.ClosedAt != nil && inWindow(b.ClosedAt.Time)
			// Store.Update keeps ClosedAt when a bead is reopened, so only a
			// bead still terminal counts as closed before the kick.
			closedBefore := b.ClosedAt != nil && b.ClosedAt.Time.Before(r.StartedAt) &&
				(b.Status == beads.StatusClosed || b.Status == beads.StatusDone)
			updated := !created && !closed && !sweptStale && !hiveClosed && !closedBefore && inWindow(b.UpdatedAt.Time)
			if !created && !closed && !updated {
				continue
			}
			if r.Beads == nil {
				r.Beads = &kickoutcome.BeadActivity{}
			}
			if created {
				r.Beads.Created++
				if b.CreatedAt.Time.After(r.Beads.At) {
					r.Beads.At = b.CreatedAt.Time
				}
			}
			if closed {
				r.Beads.Closed++
				if b.ClosedAt.Time.After(r.Beads.At) {
					r.Beads.At = b.ClosedAt.Time
				}
			}
			if updated {
				r.Beads.Updated++
				if b.UpdatedAt.Time.After(r.Beads.At) {
					r.Beads.At = b.UpdatedAt.Time
				}
			}
		}
	})
	return records
}

// isHiveFiledBead reports a bead the hive itself filed under an agent's
// actor: a refusal or alert raised during the agent's turn, not work the
// agent recorded. Each writer creates the bead and then stamps its metadata;
// the title checks cover the moment between the two where the title is
// fixed.
func isHiveFiledBead(b *beads.Bead) bool {
	switch b.Type {
	case beads.TypeAdvisory:
		return b.Meta("rule") == ioscan.CanaryLeakRule || strings.HasPrefix(b.Title, canaryLeakBeadTitlePrefix) ||
			b.Meta(ioscanClassifierMetadataKey) != "" || strings.HasPrefix(b.Title, ioscanClassifierBeadTitlePrefix) ||
			b.Meta(sandboxBrokerRejectionMetadataKey) != "" || b.Title == sandboxBrokerRejectedBeadTitle
	case beads.TypeDecision:
		return b.Meta(priorArtRefusalMetadataKey) != ""
	}
	return false
}

func (a kickOutcomeSource) Recent(agent string, n int) (any, any) {
	records := a.records(agent, n)
	kicks := make([]kickoutcome.Detail, 0, len(records))
	now := time.Now()
	for i, r := range records {
		kicks = append(kicks, kickoutcome.DetailOf(r, now, i == 0))
	}
	if len(kicks) == 0 {
		return nil, kicks
	}
	return kicks[0].View, kicks
}

// Markers of the beads the hive files under an agent's actor, shared by their
// writers and isHiveFiledBead.
const (
	ioscanClassifierMetadataKey       = "ioscan_classifier"
	ioscanClassifierBeadTitlePrefix   = "Semantic prompt injection classifier "
	sandboxBrokerRejectionMetadataKey = "sandbox_broker_rejection"
	sandboxBrokerRejectedBeadTitle    = "Sandbox push broker rejected changes"
	priorArtRefusalMetadataKey        = "prior_art"
)
