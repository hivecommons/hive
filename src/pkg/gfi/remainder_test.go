package gfi

import (
	"context"
	"strings"
	"testing"
)

// hivecommons/hive#22571: an issue whose workable remainder is empty - every
// item it tracks delivered by an open or merged pull request - is never
// advertised, whatever its labels say. On projectbluefin/media-writer#335 a
// fully covered release tracker flapped between stage/040 and stage/010, and the
// window at 010 was enough for the sweep to label it `good first issue` and
// post the welcome comment for work that did not exist.
func TestScoreSkipsRemainderCovered(t *testing.T) {
	c := good()
	c.RemainderCovered = true
	d := Score(c, Policy{}, now)
	if d.Eligible {
		t.Fatalf("eligible: %+v", d)
	}
	if d.Skip != SkipRemainderCovered {
		t.Fatalf("skip = %q, want %q", d.Skip, SkipRemainderCovered)
	}
	// The skip must withdraw an advertisement that already landed, like
	// a linked PR does, not merely pass the issue over.
	if !Withdrawable(d.Skip) {
		t.Fatalf("%q must be withdrawable", d.Skip)
	}
}

func TestSweepDoesNotAdvertiseRemainderCovered(t *testing.T) {
	forge := newFakeForge()
	s := NewSweeper()
	c := good()
	c.RemainderCovered = true
	res := s.Sweep(context.Background(), forge, []Candidate{c}, quietOpts())
	if len(res.Selected) != 0 || res.Skipped[SkipRemainderCovered] != 1 {
		t.Fatalf("result %+v", res)
	}
	if got := forge.added[c.Key()]; len(got) != 0 {
		t.Fatalf("labels added %v", got)
	}
	if forge.commentCount(c.Repo, c.Number) != 0 {
		t.Fatalf("welcome comment posted: %v", forge.comments[c.Key()])
	}
	for _, body := range forge.comments[c.Key()] {
		if strings.Contains(body, Marker) {
			t.Fatalf("hive:gfi comment posted: %q", body)
		}
	}
}

// An advertisement that landed during a flap window comes off once the
// enumeration reports the remainder covered, with the correction comment.
func TestSweepWithdrawsAdvertisementFromRemainderCovered(t *testing.T) {
	forge := newFakeForge()
	s := NewSweeper()
	c := good()
	c.Labels = append(c.Labels, Label, HelpWantedLabel)
	c.RemainderCovered = true
	res := s.Sweep(context.Background(), forge, []Candidate{c}, quietOpts())
	if len(res.Withdrawn) != 1 || res.Withdrawn[0] != c.Key() {
		t.Fatalf("result %+v", res)
	}
	if got := forge.removed[c.Key()]; strings.Join(got, ",") != Label+","+HelpWantedLabel {
		t.Fatalf("labels removed %v", got)
	}
	if forge.commentCount(c.Repo, c.Number) != 1 || !strings.Contains(forge.comments[c.Key()][0], SupersededMarker) {
		t.Fatalf("correction comment %v", forge.comments[c.Key()])
	}
	if !strings.Contains(forge.comments[c.Key()][0], "no work left") {
		t.Fatalf("correction comment does not say why: %q", forge.comments[c.Key()][0])
	}
}
