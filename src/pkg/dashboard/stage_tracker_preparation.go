package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Preparation is lifecycle evidence, not a green check, review, or train seat.
type StageTrackerPreparation struct {
	Role        string    `json:"role"`
	Behind      int       `json:"behind,omitempty"`
	Since       time.Time `json:"since"`
	HeadSHA     string    `json:"head_sha"`
	State       string    `json:"state"`
	Detail      string    `json:"detail"`
	Number      int       `json:"number"`
	CurrentHead string    `json:"current_head,omitempty"`
	Pipeline    string    `json:"pipeline,omitempty"`
	// Position is, on a waiting ticket, its 1-based place among the tickets
	// waiting for a refresh slot on the base, in the store's order (first in,
	// first out). Zero on the owner's ticket.
	Position int `json:"position,omitempty"`
	// Refreshing is true on the front whose current head is the hive's own
	// update onto the base: its checks run once more, and then it merges.
	Refreshing bool `json:"refreshing,omitempty"`
}

// The roles of a base-preparation ticket (StageTrackerPreparation.Role) and
// the state of one that matches the open pull request's current head.
const (
	preparationRoleOwner    = "owner"
	preparationRoleWaiting  = "waiting"
	preparationStateCurrent = "current"
)

type StageTrackerPreparationQueue struct {
	Repo       string                    `json:"repo"`
	BaseRef    string                    `json:"base_ref"`
	ObservedAt time.Time                 `json:"observed_at"`
	State      string                    `json:"state"`
	Message    string                    `json:"message,omitempty"`
	Owner      *StageTrackerPreparation  `json:"owner,omitempty"`
	Waiting    []StageTrackerPreparation `json:"waiting,omitempty"`
	// Train is the merge train the page draws for the base: the tickets whose
	// pull request waits to merge, front first (stageTrackerLineMembers). A
	// ticket whose checks still run, or are red, is not in it.
	Train []int `json:"train"`
	// history is the train's length over time as the engine sampled it; the
	// merge train mode of the base carries it (stage_tracker_merge_train_history.go).
	history []automerge.TrainLengthSample
	// refreshing are the open pull requests of the base that hold a refresh
	// slot, and slots the limit; the mode's Waiting carries them.
	refreshing []int
	slots      int
}

func (s *Server) stageTrackerPreparation(items []StageTrackerItem, now time.Time, state ...func(string, int) string) []StageTrackerPreparationQueue {
	if s.deps == nil || s.deps.Config == nil {
		return nil
	}
	type destination struct{ repo, base string }
	var destinations []destination
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || !s.deps.Config.AutoMerge.RequireCurrentBaseFor(it.Repo) {
			continue
		}
		d := destination{strings.ToLower(strings.TrimSpace(it.Repo)), it.BaseRef}
		if !slices.Contains(destinations, d) {
			destinations = append(destinations, d)
		}
	}
	var queues []StageTrackerPreparationQueue
	for _, d := range destinations {
		q := StageTrackerPreparationQueue{Repo: d.repo, BaseRef: d.base, ObservedAt: now, State: "unavailable"}
		if d.base == "" {
			q.Message = "Merge train unknown: base ref unavailable in the current snapshot"
			queues = append(queues, q)
			continue
		}
		if s.deps.BasePreparation == nil {
			q.Message = "Merge train unknown: reader unavailable"
			queues = append(queues, q)
			continue
		}
		snapshot, err := s.deps.BasePreparation(d.repo, d.base)
		if err != nil {
			q.Message = "Merge train unknown: durable state could not be read"
			queues = append(queues, q)
			continue
		}
		if !snapshot.Enabled {
			continue
		}
		if !snapshot.Present {
			q.Message = "Merge train unknown: no durable snapshot recorded yet"
			queues = append(queues, q)
			continue
		}
		q.State, q.ObservedAt = "observed", snapshot.ObservedAt
		q.history = snapshot.History
		q.slots = snapshot.Slots
		for _, n := range snapshot.Refreshing {
			if slices.ContainsFunc(items, func(it StageTrackerItem) bool {
				return it.Kind == "pr" && it.Number == n && it.BaseRef == d.base && strings.EqualFold(it.Repo, d.repo) && it.Stage < stageTrackerMergedStage
			}) {
				q.refreshing = append(q.refreshing, n)
			}
		}
		front := 0
		project := func(m automerge.BasePreparationMember, role string, behind int) *StageTrackerPreparation {
			p := &StageTrackerPreparation{Role: role, Behind: behind, Number: m.Number, HeadSHA: m.HeadSHA, Since: m.Since, State: "unverified", Detail: "PR absent from current open snapshot"}
			if len(state) > 0 && state[0] != nil && stageTrackerLinkedPRFinished(state[0](d.repo, m.Number)) {
				p.State, p.Detail = "inactive", "PR closed or merged; stale ticket awaiting scheduler reconciliation"
				return p
			}
			if !m.ExpiresAt.IsZero() && !now.Before(m.ExpiresAt) {
				p.State, p.Detail = "inactive", "Ticket expired; awaiting scheduler reconciliation"
			}
			for i := range items {
				it := &items[i]
				if it.Kind != "pr" || !strings.EqualFold(it.Repo, d.repo) || it.Number != m.Number {
					continue
				}
				p.CurrentHead = it.Head
				refreshed := role == preparationRoleOwner && m.RefreshedHead != "" && it.Head == m.RefreshedHead
				switch {
				case it.BaseRef != d.base:
					p.State, p.Detail = "inactive", "PR retargeted"
				case it.OnHold || slices.Contains(it.Modifiers, modHold) || slices.Contains(it.Modifiers, "draft") || it.Bucket == "draft" || it.Superseded != nil:
					p.State, p.Detail = "inactive", "PR held, draft, or superseded"
				case m.Since.IsZero() || m.ExpiresAt.IsZero() || m.Since.After(now):
					p.Detail = "Ticket age unknown"
				case !now.Before(m.ExpiresAt):
					p.State, p.Detail = "inactive", "Ticket expired; awaiting scheduler reconciliation"
				case it.Head == "" || m.HeadSHA == "":
					p.Detail = "Current head unknown"
				case it.Head != m.HeadSHA && !refreshed:
					p.Detail = "Head changed; current ticket not yet confirmed"
					if role == "owner" {
						front = m.Number // ownership survives refresh; head-specific proofs do not
					}
				default:
					p.State, p.Detail = "current", "Ticket matches the current open PR snapshot"
					p.Pipeline = it.Caption
					if refreshed {
						p.HeadSHA, p.Refreshing = it.Head, true
						p.Detail = "Brought up to date with " + d.base + "; its checks run once more before it merges"
					}
					if role == "owner" {
						front = m.Number
					}
				}
				if p.State == "current" || (role == "owner" && p.State == "unverified") {
					it.Preparation = p
				}
				return p
			}
			return p
		}
		if snapshot.Owner != nil {
			q.Owner = project(*snapshot.Owner, preparationRoleOwner, 0)
		}
		for i, m := range snapshot.Waiting {
			p := project(m, preparationRoleWaiting, front)
			p.Position = i + 1
			q.Waiting = append(q.Waiting, *p)
		}
		if q.Owner == nil && len(q.Waiting) == 0 {
			q.Message = "No recorded merge-train tickets"
		}
		queues = append(queues, q)
	}
	return queues
}

// stageTrackerSupersedesIndex maps each superseding PR's store key to the
// closed original it replaced (hivecommons/hive#15135). The original's
// record carries SupersededBy; the tracker never renders that record as a
// row (addPR drops it, and a closed PR has no open item), so the live
// PR's chip is the one trace the tracker keeps. When several originals
// name the same superseder the lowest-numbered one is kept.
func stageTrackerSupersedesIndex(store *stagelabels.Store, baseURL string) map[string]StageTrackerSupersedes {
	out := map[string]StageTrackerSupersedes{}
	if store == nil {
		return out
	}
	for _, key := range store.Keys() {
		rec, ok := store.Get(key)
		if !ok || !rec.Superseded() {
			continue
		}
		repo, numText, found := strings.Cut(key, "#")
		number, err := strconv.Atoi(numText)
		if !found || err != nil || number <= 0 || repo == "" {
			continue
		}
		by := stagelabels.Key(repo, rec.SupersededBy)
		if prev, dup := out[by]; dup && prev.Number <= number {
			continue
		}
		sup := StageTrackerSupersedes{Number: number, URL: overviewItemURL("", repo, number, "pr", baseURL), Open: rec.SupersededOpen}
		if !rec.SupersededAt.IsZero() {
			t := rec.SupersededAt
			sup.ClosedAt = &t
		}
		out[by] = sup
	}
	return out
}

// stageTrackerLinkedPRFinished reports whether a PR state the caches
// resolved (stageTrackerPRStateResolver) means the PR is no longer open
// work: closed unmerged or merged. Unknown ("") is not finished.
func stageTrackerLinkedPRFinished(state string) bool {
	return state == blockedOnPRStateClosed || state == blockedOnPRStateMerged
}
