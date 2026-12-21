package dashboard

import "testing"

// TestLaneWithheldReasonsAreCompleteAndReachEverySurface: a lane reason is
// described once, in laneWithheldReasons. Every field must be filled in, every
// contributor surface must answer from that entry, and the Overview card must
// place the reason.
func TestLaneWithheldReasonsAreCompleteAndReachEverySurface(t *testing.T) {
	for reason, spec := range laneWithheldReasons {
		if spec.label == "" || spec.tag == "" || spec.short == "" {
			t.Errorf("reason %q has an empty text field: %+v", reason, spec)
		}
		if !filteredMapKeys[spec.filtered] {
			t.Errorf("reason %q filtered = %q, not a task_unavailable.filtered key", reason, spec.filtered)
		}
		band, ok := cardLaneReasonBand(reason, "verdict:"+reason)
		if _, known := cardBandDefs[band.Key]; !ok || !known || band.Reason == "" {
			t.Errorf("reason %q has no Overview card band or sentence: %+v", reason, band)
		}
		if got := withheldReasonLabel(reason); got != spec.label {
			t.Errorf("reason %q label = %q, want %q", reason, got, spec.label)
		}
		if got := withheldReasonTags[reason]; got != spec.tag {
			t.Errorf("reason %q tag = %q, want %q", reason, got, spec.tag)
		}
		if got := withheldShortPhrase(AdmissionWithheldItem{Reason: reason}); got != spec.short {
			t.Errorf("reason %q short = %q, want %q", reason, got, spec.short)
		}
		if got := withheldFilteredKey(reason); got != spec.filtered {
			t.Errorf("reason %q filtered = %q, want %q", reason, got, spec.filtered)
		}
		if isConvergenceWithheldReason(reason) {
			t.Errorf("reason %q reached the convergence surface", reason)
		}
	}
}

// TestReadActionableIssueRow: the one reader both forEachActionableIssue and
// the role-work lane use names why a row is not a candidate.
func TestReadActionableIssueRow(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     any
		skip    string
		wantErr bool
	}{
		{"open", map[string]any{"number": float64(1)}, "", false},
		{"external id only", map[string]any{"source_type": "linear", "external_id": "ACME-1"}, "", false},
		{"closed", map[string]any{"number": float64(2), "state": "CLOSED"}, withheldReasonClosedRow, false},
		{"no identity", map[string]any{"title": "nothing"}, withheldReasonUnreadableRow, false},
		{"null", nil, withheldReasonUnreadableRow, false},
		{"not marshalable", make(chan int), withheldReasonUnreadableRow, true},
		{"not an object", "text", withheldReasonUnreadableRow, true},
	} {
		_, _, skip, err := readActionableIssueRow("acme/repo", tc.raw)
		if skip != tc.skip || (err != nil) != tc.wantErr {
			t.Errorf("%s: skip = %q err = %v, want skip %q, error %v", tc.name, skip, err, tc.skip, tc.wantErr)
		}
	}
}
