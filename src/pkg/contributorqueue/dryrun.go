package contributorqueue

import (
	"context"
	"sync"
)

// PlannedWrite is one GitHub write a rehearsal would have made.
type PlannedWrite struct {
	// Op is "comment", "edit_comment", "add_labels" or "remove_label".
	Op     string   `json:"op"`
	Issue  string   `json:"issue"`
	Labels []string `json:"labels,omitempty"`
	Body   string   `json:"body,omitempty"`
}

// Rehearsal records the writes a DryRun service would have made.
type Rehearsal struct {
	mu     sync.Mutex
	writes []PlannedWrite
}

// Writes returns the writes recorded so far, in order.
func (r *Rehearsal) Writes() []PlannedWrite {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]PlannedWrite{}, r.writes...)
}

func (r *Rehearsal) add(w PlannedWrite) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writes = append(r.writes, w)
}

// DryRun returns a service that answers the next tool call as s would, over
// the same GitHub reads, but records its writes instead of making them. It
// starts from a copy of s's claims and never changes s. It takes no hive-lite
// lease, so on a spoke repository it rehearses the stage side only. The usage
// ledger is shared, so do not call ReportUsage on it. Use one per call: its
// reads do not see the writes it recorded.
func (s *Service) DryRun() (*Service, *Rehearsal) {
	rec := &Rehearsal{}
	s.mu.Lock()
	defer s.mu.Unlock()
	opts := s.opts
	opts.HiveLite = nil
	dry := New(dryRunStore{Store: s.store, rec: rec}, opts)
	for ref, c := range s.claims {
		cp := *c
		cp.lease, cp.spoke = nil, nil
		dry.claims[ref] = &cp
	}
	return dry, rec
}

// dryRunStore passes reads through and records writes.
type dryRunStore struct {
	Store
	rec *Rehearsal
}

func (d dryRunStore) AddIssueLabels(_ context.Context, ref Ref, labels ...string) error {
	d.rec.add(PlannedWrite{Op: "add_labels", Issue: ref.String(), Labels: append([]string(nil), labels...)})
	return nil
}

func (d dryRunStore) RemoveIssueLabel(_ context.Context, ref Ref, label string) error {
	d.rec.add(PlannedWrite{Op: "remove_label", Issue: ref.String(), Labels: []string{label}})
	return nil
}

func (d dryRunStore) CreateComment(_ context.Context, ref Ref, body string) (int64, error) {
	d.rec.add(PlannedWrite{Op: "comment", Issue: ref.String(), Body: body})
	return 0, nil
}

func (d dryRunStore) UpdateComment(_ context.Context, ref Ref, _ int64, body string) error {
	d.rec.add(PlannedWrite{Op: "edit_comment", Issue: ref.String(), Body: body})
	return nil
}
