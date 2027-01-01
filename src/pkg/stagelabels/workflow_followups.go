package stagelabels

import (
	"fmt"
	"slices"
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
	FollowUps           []WorkflowFollowUp    `json:"follow_ups,omitempty"`
	LabelChanges        []WorkflowLabelChange `json:"workflow_label_changes,omitempty"`
	FollowUpStateChange bool                  `json:"follow_up_state_change,omitempty"`
}

// WorkflowFollowUp is written before one workflow action starts. Its key
// identifies one declaration on one persisted state visit, so a restart and
// a duplicate event both skip it while leaving and re-entering starts anew.
// Held marks an action the write-back gate kept below the repository's
// ACMM level: journalled and logged, never run (#28727).
type WorkflowFollowUp struct {
	Key    string            `json:"key"`
	Event  string            `json:"event,omitempty"`
	Action string            `json:"action"`
	Params map[string]string `json:"params,omitempty"`
	At     time.Time         `json:"at,omitzero"`
	DryRun bool              `json:"dry_run,omitempty"`
	Held   bool              `json:"held,omitempty"`
}

// WorkflowLabelChange identifies a label mutation that one follow-up just
// caused. The next derivation that observes it is not another action source.
type WorkflowLabelChange struct {
	Label   string `json:"label"`
	Present bool   `json:"present"`
}

// ObserveWorkflowState advances the durable model-state visit independently
// from stage labels. The previous record comes from before a terminal Stage
// None observation may have removed it.
func (s *Store) ObserveWorkflowState(key, workflow, hash, state string, previous Record, now time.Time) (visit uint64, changed bool) {
	if s == nil || state == "" {
		return 0, false
	}
	s.mu.Lock()
	rec := s.items[key]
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
	}
	if now.After(rec.LastSeen) {
		rec.LastSeen = now
	}
	s.items[key] = rec
	s.dirty = true
	s.mu.Unlock()
	return visit, changed
}

// WorkflowActionCause reports whether labels the action journal expected
// explain the state the next derivation saw. An empty journal means no
// follow-up ran on the previous visit, so nothing the hive did explains the
// new labels: the change is not action-caused.
func (s *Store) WorkflowActionCause(key string, labels []string) bool {
	if s == nil {
		return false
	}
	rec, ok := s.Get(key)
	if !ok {
		return false
	}
	if rec.FollowUpStateChange {
		return true
	}
	if len(rec.LabelChanges) == 0 {
		return false
	}
	return allWorkflowLabelChanges(rec.LabelChanges, labels)
}

func allWorkflowLabelChanges(changes []WorkflowLabelChange, labels []string) bool {
	for _, change := range changes {
		present := slices.ContainsFunc(labels, func(label string) bool {
			return strings.EqualFold(label, change.Label)
		})
		if present != change.Present {
			return false
		}
	}
	return true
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
		rec.FollowUps = append(rec.FollowUps, actions[i])
		started[i] = true
	}
	s.items[key] = rec
	s.dirty = true
	s.mu.Unlock()
	if err := s.Save(); err != nil {
		return nil, err
	}
	return started, nil
}

// NoteWorkflowFollowUpChange records a successful, state-visible forge
// mutation so the next state it produces cannot become an action source.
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
// from one that did (#28727).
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
