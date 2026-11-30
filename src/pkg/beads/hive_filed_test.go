package beads

import "testing"

func TestHiveFiledStampAndClose(t *testing.T) {
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agent, err := s.Create("agent finding", TypeAdvisory, PriorityMedium, "sup", "")
	if err != nil {
		t.Fatal(err)
	}
	hive, err := s.Create("hive finding", TypeAdvisory, PriorityMedium, "sup", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkHiveFiled(hive.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseHiveFiled(agent.ID, "fault cleared"); err != nil {
		t.Fatal(err)
	}

	a, _ := s.Get(agent.ID)
	h, _ := s.Get(hive.ID)
	if a.IsHiveFiled() || !h.IsHiveFiled() {
		t.Fatalf("IsHiveFiled: agent=%v hive=%v, want false true", a.IsHiveFiled(), h.IsHiveFiled())
	}
	if !a.IsHiveClosed() || h.IsHiveClosed() {
		t.Fatalf("IsHiveClosed: agent=%v hive=%v, want true false", a.IsHiveClosed(), h.IsHiveClosed())
	}
	if a.Status != StatusClosed || a.ClosedAt == nil || a.Meta("close_reason") != "fault cleared" {
		t.Fatalf("hive close: status=%s closedAt=%v reason=%q", a.Status, a.ClosedAt, a.Meta("close_reason"))
	}
	var nilBead *Bead
	if nilBead.IsHiveFiled() || nilBead.IsHiveClosed() {
		t.Fatal("nil bead reported hive provenance")
	}
}
