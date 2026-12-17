package gfi

import (
	"context"
	"strings"
	"testing"
)

// hivecommons/hive#24891: an issue whose filer has posted a ready branch is
// never advertised, and an advertisement that landed is withdrawn.
func TestScoreSkipsReadyBranch(t *testing.T) {
	c := good()
	c.Body += "\n\n" + ReadyBranchMarker("quality/cover-gap")
	d := Score(c, Policy{}, now)
	if d.Eligible || d.Skip != SkipReadyBranch {
		t.Fatalf("decision %+v, want skip %q", d, SkipReadyBranch)
	}
	if !Withdrawable(d.Skip) {
		t.Fatalf("%q must be withdrawable", d.Skip)
	}
}

func TestReadyBranchIgnoresDocumentedMarker(t *testing.T) {
	if got := ReadyBranch("use `" + ReadyBranchMarker("x/y") + "` to mark it"); got != "" {
		t.Fatalf("code-span marker read as %q", got)
	}
	if got := ReadyBranch("text\n" + ReadyBranchMarker("x/y")); got != "x/y" {
		t.Fatalf("marker read as %q", got)
	}
}

func TestSweepWithdrawsAdvertisementFromReadyBranch(t *testing.T) {
	forge := newFakeForge()
	s := NewSweeper()
	c := good()
	c.Body += "\n\n" + ReadyBranchMarker("quality/cover-gap")
	c.Labels = append(c.Labels, Label, HelpWantedLabel)
	res := s.Sweep(context.Background(), forge, []Candidate{c}, quietOpts())
	if len(res.Withdrawn) != 1 || res.Withdrawn[0] != c.Key() {
		t.Fatalf("result %+v", res)
	}
	if !strings.Contains(forge.comments[c.Key()][0], "open the pull request itself") {
		t.Fatalf("correction comment %q", forge.comments[c.Key()])
	}
}

func TestSweepDoesNotAdvertiseReadyBranch(t *testing.T) {
	forge := newFakeForge()
	c := good()
	c.Body += "\n\n" + ReadyBranchMarker("quality/cover-gap")
	res := NewSweeper().Sweep(context.Background(), forge, []Candidate{c}, quietOpts())
	if len(res.Selected) != 0 || res.Skipped[SkipReadyBranch] != 1 || len(forge.added[c.Key()]) != 0 || forge.commentCount(c.Repo, c.Number) != 0 {
		t.Fatalf("result %+v, added %v", res, forge.added[c.Key()])
	}
}
