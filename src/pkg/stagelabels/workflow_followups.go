package stagelabels

import (
	"fmt"
	"strings"
	"time"
)

// WorkflowRecord tracks model state separately from the stage label: two
// model states may share a stage number and terminal states have no stage at
// all. Follow-ups use this state visit as their durable key.
type WorkflowRecord struct {
	Workflow            string                `json:"workflow,omitempty"`
	WorkflowHash        string                `json:"workflow_hash,omitempty"`
	WorkflowState       string                `json:"workflow_state,omitempty"`
	WorkflowVisit       uint64                `json:"workflow_visit,omitempty"`
	FollowUps           []WorkflowFollowUp    `json:"workflow_follow_ups,omitempty"`
	LabelChanges        []WorkflowLabelChange `json:"workflow_label_changes,omitempty"`
	FollowUpStateChange bool                  `json:"follow_up_state_change,omitempty"`
}

// WorkflowFollowUp is written before one workflow action starts. Its key
// identifies one declaration on one persisted state visit, so a restart and
// a duplicate event both skip it while leaving and re-entering starts anew.
// Held marks an action the write-back gate kept below the repository's
// ACMM level: journalled and logged, never run (#28727). Failed marks an
// action whose forge write returned an error: the entry keeps the error and
// a later pass retries it, so a transient failure neither drops the action
// nor reads as one that ran. Pending marks an action journalled but not yet
// completed: set at journal time and cleared only when the action ran, was
// held or failed, so a crash between the journal flush and the forge write
// leaves the entry distinguishable from one that ran and a later pass
// retries it instead of silently dropping it (#28727).
type WorkflowFollowUp struct {
	Key     string            `json:"key"`
	Event   string            `json:"event,omitempty"`
	Action  string            `json:"action"`
	Params  map[string]string `json:"params,omitempty"`
	At      time.Time         `json:"at,omitzero"`
	DryRun  bool              `json:"dry_run,omitempty"`
	Held    bool              `json:"held,omitempty"`
	Failed  bool              `json:"failed,omitempty"`
	Pending bool              `json:"pending,omitempty"`
	Error   string            `json:"error,omitempty"`
}

// WorkflowLabelChange identifies a label mutation that one follow-up just
// caused. The next derivation that observes it is not another action source.
type WorkflowLabelChange struct {
	Label   string `json:"label"`
	Present bool   `json:"present"`
}

// stagelessRemnant is what forgetStageLocked keeps of a record whose stage
// was derived None: the marks that outlive the stage (the blocked sweep's
// lift, the direction clock) and the workflow journal. A stageless model
// state — every state with no lifecycle number, including the terminal ones
// a shipped workflow's follow-ups act on — strips the stage record on every
// pass, and the journal keyed to that state visit must survive it, or the
// audit trail is erased by the next pass and a racing observer can re-admit
// the same keys (#28727).
func stagelessRemnant(r Record, now time.Time) Record {
	return Record{
		UnblockedAt:         r.UnblockedAt,
		BlockerClosedAt:     r.BlockerClosedAt,
		DirectionAt:         r.DirectionAt,
		DirectionAnsweredAt: r.DirectionAnsweredAt,
		WorkflowRecord:      r.WorkflowRecord,
		LastSeen:            now,
	}
}

// ObserveWorkflowState advances the durable model-state visit independently
// from stage labels. The previous record comes from before a terminal Stage
// None observation may have removed it, and a store record for the same
// declaration that is not behind that snapshot wins: the sweeps' reconcilers
// and the out-of-cycle stage-facts reconciler share the store but not per-Ref
// locks, so a stale observer must use another observer's advance as its base
// or it would rewind the visit, re-admit keys and match the wrong transition
// (#28727). The returned base is the record the caller must use to select and
// attribute this transition's effects.
func (s *Store) ObserveWorkflowState(key, workflow, hash, state string, previous Record, now time.Time) (visit uint64, changed bool, base Record) {
	if s == nil || state == "" {
		return 0, false, previous
	}
	s.mu.Lock()
	rec := s.items[key]
	if rec.Workflow == workflow && rec.WorkflowHash == hash && rec.WorkflowVisit >= previous.WorkflowVisit {
		previous = rec
	}
	base = previous
	sameWorkflow := previous.Workflow != "" && previous.Workflow == workflow && previous.WorkflowHash == hash
	changed = sameWorkflow && previous.WorkflowState != "" && previous.WorkflowState != state
	visit = previous.WorkflowVisit
	if !sameWorkflow || previous.WorkflowState != state {
		visit++
		rec.Workflow = workflow
		rec.WorkflowHash = hash
		rec.WorkflowState = state
		rec.WorkflowVisit = visit
		rec.FollowUps = nil
		rec.LabelChanges = nil
		rec.FollowUpStateChange = false
	} else if rec.WorkflowState == "" {
		// The stage pass derived Stage None and stripped or dropped the
		// record after this visit was booked: restore the journal from the
		// pre-pass snapshot instead of writing the stripped record back
		// over it, or the audit trail would not survive the next pass for
		// exactly the stageless states the shipped workflows act on, and a
		// transition out of them could never fire a follow-up (#28727).
		rec.WorkflowRecord = previous.WorkflowRecord
	}
	if now.After(rec.LastSeen) {
		rec.LastSeen = now
	}
	s.items[key] = rec
	s.dirty = true
	s.mu.Unlock()
	return visit, changed, base
}

// BeginWorkflowFollowUps journals the complete state-entry batch in one flush,
// before the caller is allowed to start its first forge write.
func (s *Store) BeginWorkflowFollowUps(key string, actions []WorkflowFollowUp) ([]bool, error) {
	if s == nil {
		return nil, fmt.Errorf("workflow follow-up: no stage store")
	}
	s.mu.Lock()
	rec, ok := s.items[key]
	if !ok || rec.WorkflowState == "" {
		s.mu.Unlock()
		return nil, fmt.Errorf("workflow follow-up: no state visit for %s", key)
	}
	started := make([]bool, len(actions))
	for i := range actions {
		duplicate := false
		for _, done := range rec.FollowUps {
			if done.Key == actions[i].Key {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		actions[i].Params = cloneStrings(actions[i].Params)
		// Admitted and not yet completed: the mark is cleared only by the
		// completion notes, so an interrupted batch (a crash between this
		// flush and the forge write) never reads as one that ran (#28727).
		actions[i].Pending = true
		rec.FollowUps = append(rec.FollowUps, actions[i])
		started[i] = true
	}
	s.items[key] = rec
	s.dirty = true
	s.mu.Unlock()
	if err := s.Save(); err != nil {
		// No forge write has started, but the admitted entries still live in
		// memory. Mark them failed so a later pass can retry them instead of
		// treating the unflushed batch as one that already ran (#28727).
		s.mu.Lock()
		rec, ok := s.items[key]
		if ok {
			for i := range actions {
				if !started[i] {
					continue
				}
				for j := range rec.FollowUps {
					if rec.FollowUps[j].Key == actions[i].Key {
						rec.FollowUps[j].Failed = true
						rec.FollowUps[j].Pending = false
						rec.FollowUps[j].Error = err.Error()
					}
				}
			}
			s.items[key] = rec
			s.dirty = true
		}
		s.mu.Unlock()
		return nil, err
	}
	return started, nil
}

// NoteWorkflowFollowUpChange records a successful, state-visible forge
// mutation so the next state it produces cannot become an action source.
// The action literals are workflowmodel's Effect constants spelled out to
// keep this package below the workflowmodel dependency; keep them in sync
// with the compiler's safe list (workflowmodel/compile.go, bookkeeping).
func (s *Store) NoteWorkflowFollowUpChange(key, action string, params map[string]string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	rec, ok := s.items[key]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("workflow follow-up: no state visit for %s", key)
	}
	switch action {
	case "add-label":
		rec.LabelChanges = appendLabelChange(rec.LabelChanges, params["label"], true)
	case "remove-label":
		rec.LabelChanges = appendLabelChange(rec.LabelChanges, params["label"], false)
	case "assign":
		rec.FollowUpStateChange = true
	default:
		s.mu.Unlock()
		return nil
	}
	s.items[key] = rec
	s.dirty = true
	s.mu.Unlock()
	return s.Save()
}

// NoteWorkflowFollowUpHeld marks one journalled action as held by the
// write-back gate, so the durable record tells an action that never ran
// from one that did (#28727). Holding completes the entry: the pending
// mark set at journal time is cleared, and so is the failure mark an
// earlier retry left — a retry the gate now holds is held, not still
// failed.
func (s *Store) NoteWorkflowFollowUpHeld(key, actionKey string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	rec, ok := s.items[key]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("workflow follow-up: no state visit for %s", key)
	}
	for i := range rec.FollowUps {
		if rec.FollowUps[i].Key == actionKey {
			rec.FollowUps[i].Held = true
			rec.FollowUps[i].Pending = false
			rec.FollowUps[i].Failed = false
			rec.FollowUps[i].Error = ""
		}
	}
	s.items[key] = rec
	s.dirty = true
	s.mu.Unlock()
	return s.Save()
}

// NoteWorkflowFollowUpFailed marks one journalled action as failed: its
// forge write returned an error, so the entry keeps the message and stays
// distinguishable from one that ran, and a later pass retries it (#28727).
// Failing completes the attempt: the pending mark set at journal time is
// cleared, because Failed is itself the retryable mark.
func (s *Store) NoteWorkflowFollowUpFailed(key, actionKey string, runErr error) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	rec, ok := s.items[key]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("workflow follow-up: no state visit for %s", key)
	}
	for i := range rec.FollowUps {
		if rec.FollowUps[i].Key == actionKey {
			rec.FollowUps[i].Failed = true
			rec.FollowUps[i].Pending = false
			rec.FollowUps[i].Error = ""
			if runErr != nil {
				rec.FollowUps[i].Error = runErr.Error()
			}
		}
	}
	s.items[key] = rec
	s.dirty = true
	s.mu.Unlock()
	return s.Save()
}

// NoteWorkflowFollowUpRan completes one journalled action: it clears the
// entry's failed mark (its retry succeeded) and its pending mark (set at
// journal time), so the action is neither retried twice nor left reading
// as one that never completed (#28727).
func (s *Store) NoteWorkflowFollowUpRan(key, actionKey string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	rec, ok := s.items[key]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("workflow follow-up: no state visit for %s", key)
	}
	for i := range rec.FollowUps {
		if rec.FollowUps[i].Key == actionKey {
			rec.FollowUps[i].Failed = false
			rec.FollowUps[i].Pending = false
			rec.FollowUps[i].Error = ""
		}
	}
	s.items[key] = rec
	s.dirty = true
	s.mu.Unlock()
	return s.Save()
}

func appendLabelChange(changes []WorkflowLabelChange, label string, present bool) []WorkflowLabelChange {
	for i := range changes {
		if strings.EqualFold(changes[i].Label, label) {
			changes[i].Present = present
			return changes
		}
	}
	return append(changes, WorkflowLabelChange{Label: label, Present: present})
}

func cloneStrings(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
