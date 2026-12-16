package knowledge

import (
	"strings"
	"testing"
)

func TestResolutionNeedsApprovalAndMatchesNormalizedFailure(t *testing.T) {
	s := NewResolutionStore(t.TempDir())
	rec, err := s.Record("Step 2 failed after 19s: ECONNREFUSED 10.0.0.5:8080 (run 7f3a9c1d2b4e5f60)", "Restart the ACE integration server.", "ann", "ace-e2e", "generate-flows")
	if err != nil {
		t.Fatal(err)
	}
	later := "attempt 2. step 3 failed after 41s: econnrefused 10.9.9.9:9090 (run aaaaaaaaaaaaaaaa)"
	if got := s.Match(later); len(got) != 0 {
		t.Fatalf("pending record matched: %+v", got)
	}
	if _, err := s.Approve(rec.ID, ""); err == nil {
		t.Fatal("approval without an approver must fail")
	}
	if _, err := s.Approve(rec.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	got := s.Match(later)
	if len(got) != 1 || got[0].Approver != "bob" {
		t.Fatalf("approved record did not match a second occurrence: %+v", got)
	}
	if len(s.Match("an unrelated failure of a different kind entirely")) != 0 {
		t.Fatal("unrelated text matched")
	}
	if sec := RenderResolutions(got, 1000); !strings.Contains(sec, "Restart the ACE integration server.") {
		t.Fatalf("section = %q", sec)
	}
	if RenderResolutions(got, 10) != "" {
		t.Fatal("a fix over the byte budget must be dropped whole")
	}
}

func TestResolutionRerecordReturnsToPending(t *testing.T) {
	s := NewResolutionStore(t.TempDir())
	rec, _ := s.Record("disk quota exceeded on /data", "Clear old runs.", "ann", "", "")
	_, _ = s.Approve(rec.ID, "bob")
	if _, err := s.Record("Disk quota exceeded on /data", "Grow the PVC.", "ann", "", ""); err != nil {
		t.Fatal(err)
	}
	if len(s.Match("disk quota exceeded on /data")) != 0 {
		t.Fatal("an edited fix must need a fresh approval")
	}
}
