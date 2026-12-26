package mergelane

import (
	"context"
	"testing"

	ghub "github.com/hivecommons/hive/pkg/github"
)

// The merge train asks which pull request holds the lane, so it can put that
// one first. Asking changes nothing: no GitHub call, no place taken or lost.
func TestGateReadFrontReportsTheFrontAndChangesNothing(t *testing.T) {
	h := newGateHarness(t)
	h.acquire(872)
	h.acquire(877)
	req := ghub.LaneMergeRequest{Repo: testRepo, Branch: testBranch, Path: ghub.PRAuditPathSweep, ReadFront: true}
	res, err := h.lane.Merge(context.Background(), req)
	if err != nil || res.FrontPR != 872 {
		t.Fatalf("read front = #%d, error %v; want #872 and no error", res.FrontPR, err)
	}
	if rec := h.record(); h.frontPR() != 872 || len(rec.Waiting) != 1 || rec.Waiting[0].PR != 877 || len(h.f.calls) != 0 {
		t.Fatalf("reading the front changed the lane or called GitHub: record %+v, calls %v", rec, h.f.calls)
	}
	req.Branch = "release"
	if res, err := h.lane.Merge(context.Background(), req); err != nil || res.FrontPR != 0 {
		t.Fatalf("empty lane: read front = #%d, error %v; want #0 and no error", res.FrontPR, err)
	}
}
