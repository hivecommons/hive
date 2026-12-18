package kickoutcome

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBeadActivityRanksBelowRelayActionsAndRefusals(t *testing.T) {
	end := t0.Add(40 * time.Minute)
	at := t0.Add(30 * time.Minute)
	r := Record{StartedAt: t0, EndedAt: &end, TurnKind: "ended", Beads: &BeadActivity{Closed: 31, At: at}}
	o := Derive(r, end, true)
	if o.Kind != KindRecordedBeads || !o.At.Equal(at) {
		t.Fatalf("a turn that closed beads: %+v", o)
	}
	if got := Summary(r, o); got != "recorded beads: closed 31, created 0" {
		t.Fatalf("summary: %q", got)
	}
	r.Beads = &BeadActivity{Created: 1, At: at}
	if o := Derive(r, end, true); o.Kind != KindRecordedBeads {
		t.Fatalf("a turn that created a bead: %+v", o)
	}
	r.Beads = &BeadActivity{}
	if o := Derive(r, end, true); o.Kind != KindEndedNoVisibleAction {
		t.Fatalf("an empty activity count is no action: %+v", o)
	}
	r.Beads = &BeadActivity{Closed: 2, At: at}
	r.TurnKind = "stand-down"
	if o := Derive(r, end, true); o.Kind != KindRecordedBeads {
		t.Fatalf("beads the agent closed outrank its stand-down line: %+v", o)
	}
	c := end.Add(time.Minute)
	r.CommentAt = &c
	if o := Derive(r, end, true); o.Kind != KindCommented {
		t.Fatalf("a comment outranks beads: %+v", o)
	}
	r.CommentAt = nil
	r.RefusalCode = "paused"
	if o := Derive(r, end, true); o.Kind != KindRefused {
		t.Fatalf("beads never override a refusal: %+v", o)
	}
}

func TestBeadActivityDetailAndPersistence(t *testing.T) {
	end := t0.Add(time.Minute)
	r := Record{ID: "k", Agent: "a", StartedAt: t0, EndedAt: &end, Beads: &BeadActivity{Created: 2, Closed: 1, At: end}}
	d := DetailOf(r, end, true)
	if d.Kind != KindRecordedBeads || d.Beads == nil || d.Beads.Created != 2 || d.Beads.Closed != 1 {
		t.Fatalf("detail: %+v", d)
	}
	r.Beads.Created = 9
	if d.Beads.Created != 2 {
		t.Fatal("the detail shares the record's activity")
	}
	if d := DetailOf(Record{StartedAt: t0, EndedAt: &end}, end, true); d.Beads != nil {
		t.Fatalf("a kick with no bead activity carries counts: %+v", d)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "created") {
		t.Fatalf("bead activity was persisted with the record: %s", b)
	}
}
