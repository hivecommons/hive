package kickoutcome

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestRecordedBeadsPrecedence(t *testing.T) {
	end := t0.Add(time.Minute)
	activity := end.Add(-time.Second)
	base := Record{StartedAt: t0, EndedAt: &end, TurnKind: "stand-down", Beads: &BeadActivity{Created: 1, Closed: 2, Updated: 3, At: activity}}
	tests := []struct {
		name string
		edit func(*Record)
		want string
	}{
		{"beads outrank stand-down", func(*Record) {}, KindRecordedBeads},
		{"comment outranks beads", func(r *Record) { r.CommentAt = &end }, KindCommented},
		{"push outranks beads", func(r *Record) { r.PushAt = &end }, KindPushedCommit},
		{"PR outranks beads", func(r *Record) { r.PRAt = &end }, KindOpenedPR},
		{"refusal outranks beads", func(r *Record) { r.RefusalCode = "paused" }, KindRefused},
		{"zero counts are not activity", func(r *Record) { r.Beads = &BeadActivity{At: activity} }, KindStoodDown},
		{"no counts are not activity", func(r *Record) { r.Beads = nil }, KindStoodDown},
		{"activity on open kick", func(r *Record) { r.EndedAt = nil }, KindRecordedBeads},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := base
			tt.edit(&r)
			if got := Derive(r, end, true); got.Kind != tt.want {
				t.Fatalf("got %+v, want %s", got, tt.want)
			}
		})
	}
	for _, counts := range []BeadActivity{{Created: 1}, {Closed: 1}, {Updated: 1}} {
		r := Record{StartedAt: t0, Beads: &counts}
		if got := Derive(r, end, true); got.Kind != KindRecordedBeads || !got.At.Equal(t0) {
			t.Fatalf("single activity with no timestamp: %+v", got)
		}
		r.EndedAt = &end
		if got := Derive(r, end, true); !got.At.Equal(end) {
			t.Fatalf("missing activity timestamp should use end: %+v", got)
		}
	}
	if got := Derive(base, end, true); !got.At.Equal(activity) {
		t.Fatalf("activity timestamp: %+v", got)
	}
}

func TestRecordedBeadsViewAndTransientRecord(t *testing.T) {
	counts := &BeadActivity{Created: 1, Closed: 2, Updated: 3, At: t0}
	r := Record{StartedAt: t0, Beads: counts}
	d := DetailOf(r, t0, true)
	if d.Kind != KindRecordedBeads || d.Summary != "recorded beads (1 created, 2 closed, 3 updated)" || d.Beads == nil || *d.Beads != *counts {
		t.Fatalf("detail: %+v", d)
	}
	if v := ViewOf(r, t0, true); v.Kind != d.Kind || v.Summary != d.Summary || !v.At.Equal(d.At) {
		t.Fatalf("summary view: %+v", v)
	}
	raw, err := json.Marshal(r)
	if err != nil || strings.Contains(string(raw), "beads") {
		t.Fatalf("record must not persist enrichment: %s, %v", raw, err)
	}
	raw, err = json.Marshal(d)
	if err != nil || !strings.Contains(string(raw), `"beads":{"created":1,"closed":2,"updated":3`) {
		t.Fatalf("detail must expose counts: %s, %v", raw, err)
	}
}
