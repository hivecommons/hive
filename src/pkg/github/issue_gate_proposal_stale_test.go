package github

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// The stale gate-proposal sweep (#24267) rides the same fake park as the
// park re-check tests: one open issue parked at parkT0 by the App bot,
// whose title decides whether it is a gate proposal.

// gpNow is the pinned clock: ten days after the park.
var gpNow = parkT0.Add(10 * 24 * time.Hour)

// gpSweep runs one pass over f with the pinned clock and the audit sink
// wired, returning the client, the captured audit records and the result.
func gpSweep(t *testing.T, f *parkFake, staleAfter time.Duration) (*Client, *[]AuditRecord, *GateProposalSweepResult) {
	t.Helper()
	c := parkClient(t, newParkFake(t, f))
	recs := captureAudit(c)
	res, err := c.SweepStaleGateProposals(context.Background(), GateProposalSweepConfig{
		Repos:      []string{"org/repo"},
		StaleAfter: staleAfter,
		Now:        func() time.Time { return gpNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	return c, recs, res
}

func gpProposal(number int, title string) *parkFake {
	f := prParkedIssue(number, "Maintainer decision needed: whether to accept the gate.")
	f.issue["title"] = title
	return f
}

// A gate proposal parked ten days with no rationale and no implementing PR
// gets the one note, and the write is audited.
func TestGateProposalStaleSweepPostsNote(t *testing.T) {
	f := gpProposal(500, "[architect] Gate proposal: lint-shaped defects")
	_, recs, res := gpSweep(t, f, 7*24*time.Hour)
	if res.Posted != 1 || len(f.posted) != 1 || f.labelOps != 0 {
		t.Fatalf("result %+v posted=%d labelOps=%d", res, len(f.posted), f.labelOps)
	}
	note := f.posted[0]
	if !strings.HasPrefix(note, gateProposalStaleMarker) {
		t.Fatalf("note lacks marker:\n%s", note)
	}
	for _, want := range []string{
		"parked for a maintainer (`stage/045-needs-decision`) for 10 days",
		"no owner-only rationale and no implementing pull request",
		"implement-or-decide",
		"`/hive decision <instructions>`",
		"`Risk: owner-only`",
		"does not un-park",
	} {
		if !strings.Contains(note, want) {
			t.Fatalf("note missing %q:\n%s", want, note)
		}
	}
	rec := assertTypedWrite(t, *recs, AuditActionGateProposalStaleNoted, "org/repo", 500, 1)
	if !strings.Contains(rec.Detail, "outcome=created") || !strings.Contains(rec.Detail, "parked_since=") {
		t.Fatalf("audit detail %q must carry outcome and parked_since", rec.Detail)
	}
}

// The note is one comment: an unchanged pass posts nothing new.
func TestGateProposalStaleSweepIdempotent(t *testing.T) {
	f := gpProposal(500, "[architect] Gate proposal: lint-shaped defects")
	c, _, _ := gpSweep(t, f, 7*24*time.Hour)
	res, err := c.SweepStaleGateProposals(context.Background(), GateProposalSweepConfig{
		Repos:      []string{"org/repo"},
		StaleAfter: 7 * 24 * time.Hour,
		Now:        func() time.Time { return gpNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Posted != 0 || res.Updated != 0 || len(f.edited) != 0 || len(f.posted) != 1 {
		t.Fatalf("unchanged pass wrote: %+v posted=%q edited=%q", res, f.posted, f.edited)
	}
}

// An existing note whose day count went stale is edited in place, and the
// edit is audited with outcome=updated.
func TestGateProposalStaleSweepEditsNote(t *testing.T) {
	f := gpProposal(500, "[architect] Gate proposal: lint-shaped defects")
	f.comments = append(f.comments, map[string]any{
		"id": int64(99), "body": gateProposalStaleMarker + "\nstale day count", "user": map[string]any{"login": "hive[bot]"},
	})
	_, recs, res := gpSweep(t, f, 7*24*time.Hour)
	if res.Updated != 1 || res.Posted != 0 || len(f.edited) != 1 {
		t.Fatalf("result %+v edited=%q", res, f.edited)
	}
	if !strings.Contains(f.edited[0], "for 10 days") {
		t.Fatalf("edited note missing the current age:\n%s", f.edited[0])
	}
	rec := assertTypedWrite(t, *recs, AuditActionGateProposalStaleNoted, "org/repo", 500, 1)
	if !strings.Contains(rec.Detail, "outcome=updated") {
		t.Fatalf("audit detail %q must say outcome=updated", rec.Detail)
	}
}

// Everything that is not a stale, unrationaled, unimplemented gate proposal
// is skipped: the sweep must not widen into a general park nudge.
func TestGateProposalStaleSweepSkips(t *testing.T) {
	cases := map[string]func(*parkFake){
		"not a gate proposal title": func(f *parkFake) {
			f.issue["title"] = "Adopt a linter"
		},
		"owner-only rationale in body": func(f *parkFake) {
			f.issue["body"] = "Risk: owner-only (rotating the org credential)"
		},
		"owner-only rationale in comment": func(f *parkFake) {
			f.comments = append(f.comments, map[string]any{
				"id": int64(98), "body": "Risk: owner-only: the DS record only the registrar can set.", "user": map[string]any{"login": "maintainer"},
			})
		},
		"implementing pull request": func(f *parkFake) {
			f.timeline = append(f.timeline, prCrossRef("org/repo", 509, true, "open", time.Time{}, time.Time{}, "Refs #500\n\nAdds the gate."))
		},
		"younger than stale_after": nil,
	}
	for name, adjust := range cases {
		t.Run(name, func(t *testing.T) {
			f := gpProposal(500, "[sec-check] Gate proposal: import direction")
			if adjust != nil {
				adjust(f)
			}
			staleAfter := 7 * 24 * time.Hour
			if name == "younger than stale_after" {
				staleAfter = 20 * 24 * time.Hour
			}
			_, recs, res := gpSweep(t, f, staleAfter)
			if res.Posted != 0 || res.Updated != 0 || res.Held != 0 || len(f.posted)+len(f.edited) != 0 {
				t.Fatalf("result %+v posted=%q edited=%q", res, f.posted, f.edited)
			}
			assertTypedWrite(t, *recs, AuditActionGateProposalStaleNoted, "org/repo", 500, 0)
		})
	}
}

// A PR that only mentions the proposal in passing is not an implementer:
// the relation words are what count, as in the park re-check.
func TestGateProposalStaleSweepPassingMentionIsNotImplementer(t *testing.T) {
	f := gpProposal(500, "[telemetry] Gate proposal: wire parity")
	f.timeline = append(f.timeline, prCrossRef("org/repo", 509, true, "open", time.Time{}, time.Time{}, "Unrelated cleanup; see the discussion in #500 for background."))
	_, _, res := gpSweep(t, f, 7*24*time.Hour)
	if res.Posted != 1 || len(f.posted) != 1 {
		t.Fatalf("result %+v posted=%q", res, f.posted)
	}
}

// A stale_after of zero or less does nothing at all: the sweep is opt-in
// and must not even list the parked issues.
func TestGateProposalStaleSweepDisabled(t *testing.T) {
	f := gpProposal(500, "[architect] Gate proposal: lint-shaped defects")
	c := parkClient(t, newParkFake(t, f))
	res, err := c.SweepStaleGateProposals(context.Background(), GateProposalSweepConfig{
		Repos: []string{"org/repo"},
	})
	if err != nil || res == nil || res.Posted != 0 || res.Updated != 0 || res.Skipped != 0 {
		t.Fatalf("result=%+v err=%v", res, err)
	}
	if len(f.posted)+len(f.edited) != 0 {
		t.Fatalf("disabled sweep wrote: posted=%q edited=%q", f.posted, f.edited)
	}
}

// When the write-back gate refuses the note, nothing reaches GitHub, the
// refusal is counted for the dashboard drill-down, and no audit entry is
// written for a write that did not land.
func TestGateProposalStaleSweepHeldByGate(t *testing.T) {
	f := gpProposal(500, "[architect] Gate proposal: lint-shaped defects")
	c := parkClient(t, newParkFake(t, f))
	recs := captureAudit(c)
	gate := writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return 1 }}, "")
	c.SetWritebackGate(gate)
	res, err := c.SweepStaleGateProposals(context.Background(), GateProposalSweepConfig{
		Repos:      []string{"org/repo"},
		StaleAfter: 7 * 24 * time.Hour,
		Now:        func() time.Time { return gpNow },
	})
	if err != nil || res.Posted != 0 || res.Updated != 0 || res.Held != 1 || len(f.posted)+len(f.edited) != 0 {
		t.Fatalf("result=%+v err=%v posted=%q edited=%q", res, err, f.posted, f.edited)
	}
	if suppressed := gate.Recent(); len(suppressed) != 1 || suppressed[0].Kind != writeback.KindNeedsDecisionComment || suppressed[0].Number != 500 {
		t.Fatalf("suppressed=%+v", suppressed)
	}
	assertTypedWrite(t, *recs, AuditActionGateProposalStaleNoted, "org/repo", 500, 0)
}
