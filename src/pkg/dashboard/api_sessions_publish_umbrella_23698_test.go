package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// A structured plan is released (RFC) or keyed (feature) by its rfc.body's
// GitHub umbrella spek:publish marker, so a hand-over whose body has none, a
// child marker only, or a marker for another target is refused before the
// branch is pushed or anything is filed (hivecommons/hive#23698).
func TestSessionPublishRequestPlanNeedsAGitHubUmbrellaMarker(t *testing.T) {
	plan := []map[string]any{
		{"id": "a", "title": "Add exporter", "body": "Implement export."},
		{"id": "b", "title": "Wire exporter", "body": "Wire it.", "depends_on": []string{"a"}},
	}
	for name, rfcBody := range map[string]string{
		"missing":    "Export the report.",
		"child only": "Export the report.\n\n<!-- spek:publish name=export artifact_id=hive/spec/export target=github task=a -->",
		"jira":       "Export the report.\n\n<!-- spek:publish name=export artifact_id=hive/spec/export target=jira -->",
	} {
		for _, kind := range []string{"rfc", "feature"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				e, gh, rt := newPublishRequestEnv(t, publishOn())
				id := e.create(t, callerRW, "spec")
				file, err := json.Marshal(map[string]any{"kind": kind, "rfc": map[string]string{"title": "RFC: Export", "body": rfcBody}, "plan": plan})
				if err != nil {
					t.Fatal(err)
				}
				rt.files["export"] = file
				rec := e.publishRequestReq(t, callerRW, id, `{"name":"export"}`)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("plan with %s marker = %d %s, want 400", name, rec.Code, rec.Body.String())
				}
				if rt.pushCount() != 0 || gh.writes() != 0 {
					t.Fatalf("refused publish pushed %d time(s) and made %d GitHub write(s)", rt.pushCount(), gh.writes())
				}
			})
		}
	}

	e, gh, rt := newPublishRequestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	file, err := json.Marshal(map[string]any{
		"rfc":  map[string]string{"title": "RFC: Export", "body": "Export the report.\n\n<!-- spek:publish name=export artifact_id=hive/spec/export target=github -->"},
		"plan": plan,
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.files["export"] = file
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"export"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("plan with a GitHub umbrella marker = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || rt.pushCount() != 1 {
		t.Fatalf("creates=%d pushes=%d, want the RFC alone and one push", len(gh.creates), rt.pushCount())
	}
	// The filed RFC carries what the release sweep (releasableSpekRFC) needs.
	body := gh.creates[0].Body
	if m, ok := spekmarker.Parse(body); !ok || !m.IsUmbrella() || m.Target != spekmarker.TargetGitHub || m.ArtifactID != "hive/spec/export" {
		t.Errorf("filed RFC marker = %+v (ok=%v), want the GitHub umbrella", m, ok)
	}
	if got, found, err := spekmarker.ParsePlan(body); !found || err != nil || len(got) != 2 {
		t.Errorf("filed RFC plan = %+v found:%v err:%v, want both tasks", got, found, err)
	}
}

// The direct publish route refuses the same request with no write.
func TestSessionPublishPlanWithoutUmbrellaMarkerIsRefused(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	rec := e.publishReq(t, callerRW, id, publishPlanBody("", map[string]any{"id": "a", "title": "Add exporter", "body": "Implement export."}), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("plan without a marker = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("refused publish wrote to GitHub: %d", gh.writes())
	}
}
