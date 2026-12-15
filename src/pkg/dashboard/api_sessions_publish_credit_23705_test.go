package dashboard

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

// Every feature issue a publish generates, the single issue, the multi-task
// parent and each child, credits Spektacular exactly once and keeps its
// spek:publish provenance marker (hivecommons/hive#23705).
func TestSessionPublishFeatureCreditsSpektacular(t *testing.T) {
	const spec = "The spec.\n\n<!-- spek:publish name=widget artifact_id=hive/spec/widget target=github -->"
	for name, plan := range map[string][]map[string]any{
		"one task": {{"id": "t1", "title": "Add the widget", "body": "Do it."}},
		"two tasks": {
			{"id": "t1", "title": "Setup", "body": "Setup."},
			{"id": "t2", "title": "Wire", "body": "Wire.", "depends_on": []string{"t1"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, gh := newPublishTestEnv(t, publishOn())
			id := e.create(t, callerRW, "spec")
			body := map[string]any{"kind": "feature", "rfc": map[string]string{"title": "Add the widget", "body": spec}, "plan": plan}
			rec := e.publishReq(t, callerRW, id, body, nil)
			if rec.Code != http.StatusCreated {
				t.Fatalf("feature publish = %d %s, want 201", rec.Code, rec.Body.String())
			}
			want := 1
			if len(plan) > 1 {
				want = 1 + len(plan)
			}
			if len(gh.creates) != want {
				t.Fatalf("creates = %d, want %d", len(gh.creates), want)
			}
			for i, c := range gh.creates {
				if got := github.ParseCreditMarker(c.Body); !reflect.DeepEqual(got, []string{github.CreditSpektacular}) {
					t.Errorf("create %d (%s) credits = %v, want [spektacular]", i, c.Title, got)
				}
				m, ok := spekmarker.Parse(c.Body)
				if !ok || m.ArtifactID != "hive/spec/widget" {
					t.Errorf("create %d (%s) lost its spek:publish marker: %+v (ok=%v)", i, c.Title, m, ok)
				}
			}
		})
	}
}
