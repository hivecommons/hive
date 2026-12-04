package hub

import (
	"path/filepath"
	"testing"
	"time"
)

func TestHostedPodLabelTemplateHasHiveID(t *testing.T) {
	id := "hosted-demo"
	tests := []struct {
		name string
		body string
		want bool
	}{
		{"labeled template", `{"spec":{"template":{"metadata":{"labels":{"app":"hive","hive-id":"hosted-demo"}}}}}`, true},
		{"template predates label", `{"spec":{"template":{"metadata":{"labels":{"app":"hive"}}}}}`, false},
		{"template has another hive", `{"spec":{"template":{"metadata":{"labels":{"hive-id":"hosted-other"}}}}}`, false},
		{"no labels", `{"spec":{"template":{"metadata":{}}}}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := hostedPodLabelTemplateHasHiveID([]byte(tc.body), id)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("has hive-id = %v, want %v", got, tc.want)
			}
		})
	}
	if _, err := hostedPodLabelTemplateHasHiveID([]byte(`{`), id); err == nil {
		t.Fatal("invalid deployment JSON accepted")
	}
}

func TestCountLabeledPodsOutput(t *testing.T) {
	out := "pod/hive-a labeled\npod/hive-b not labeled\npod/hive-c labeled\n"
	if got := countLabeledPodsOutput(out); got != 2 {
		t.Fatalf("labeled pods = %d, want 2", got)
	}
	if got := countLabeledPodsOutput(""); got != 0 {
		t.Fatalf("empty output = %d, want 0", got)
	}
}

func TestHostedPodLabelBackfillNotesRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.json")
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	notes := map[string]hostedPodLabelBackfillNote{
		"hosted-demo": {ClusterID: "c", Namespace: "hive-hosted-demo", PodsLabeled: 1, Note: hostedPodLabelBackfillNoteText, At: at},
	}
	if err := saveHostedPodLabelBackfillNotes(path, notes); err != nil {
		t.Fatal(err)
	}
	got := loadHostedPodLabelBackfillNotes(path)
	note, ok := got["hosted-demo"]
	if !ok || note.PodsLabeled != 1 || note.Namespace != "hive-hosted-demo" || !note.At.Equal(at) {
		t.Fatalf("round-tripped notes = %+v", got)
	}
}
