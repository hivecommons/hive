package dashboard

import (
	"net/http"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/spekmarker"
)

// A task id is written as task=<id> in each child's spek:publish marker, so a
// publish refuses an id the marker cannot carry before any write, for both
// kinds, and every filed child carries its own exact id
// (hivecommons/hive#23701).
func TestSessionPublishRefusesTaskIDsTheMarkerCannotCarry(t *testing.T) {
	const umbrella = "The spec.\n\n<!-- spek:publish name=widget artifact_id=spk_ids target=github -->"
	for _, kind := range []string{"rfc", "feature"} {
		for _, bad := range []string{"docs--linux", "café"} {
			t.Run(kind+"/"+bad, func(t *testing.T) {
				e, gh := newPublishTestEnv(t, publishOn())
				id := e.create(t, callerRW, "spec")
				body := map[string]any{
					"kind": kind,
					"rfc":  map[string]string{"title": "Add the widget", "body": umbrella},
					"plan": []map[string]any{
						{"id": "setup", "title": "Setup", "body": "Setup."},
						{"id": bad, "title": "Docs", "body": "Docs.", "depends_on": []string{"setup"}},
					},
				}
				rec := e.publishReq(t, callerRW, id, body, nil)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("task id %q = %d %s, want 400", bad, rec.Code, rec.Body.String())
				}
				if gh.writes() != 0 {
					t.Fatalf("refused publish wrote to GitHub: creates=%+v", gh.creates)
				}
			})
		}
	}

	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := map[string]any{
		"kind": "feature",
		"rfc":  map[string]string{"title": "Add the widget", "body": umbrella},
		"plan": []map[string]any{
			{"id": "setup", "title": "Setup", "body": "Setup."},
			{"id": "docs-linux", "title": "Docs", "body": "Docs.", "depends_on": []string{"setup"}},
		},
	}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("feature with docs-linux = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 3 {
		t.Fatalf("creates = %d, want the feature issue and two children", len(gh.creates))
	}
	for i, want := range []string{"setup", "docs-linux"} {
		m, ok := spekmarker.Parse(gh.creates[i+1].Body)
		if !ok || m.Task != want {
			t.Errorf("child %d marker = %+v (ok=%v), want task=%s", i+1, m, ok, want)
		}
	}
}

// crux cannot import pkg/spekmarker, so it carries its own copy of the
// marker's value rule; the two must agree on every id
// (hivecommons/hive#23701).
func TestSessionPublishTaskIDRuleMatchesTheMarker(t *testing.T) {
	for _, id := range []string{
		"t1", "docs-linux", "docs--linux", "café", "a>b", "a<b", "a!b", `a"b`, "a'b", "a`b",
		"a b", "a\tb", "x=y", "-", "a-", "0f8fad5b-d9cb-469f-a165-70867728950e",
	} {
		m := spekmarker.Marker{Name: "n", ArtifactID: "a", Target: spekmarker.TargetGitHub, Task: id}
		out, formatted := spekmarker.Format(m)
		back, parsed := spekmarker.Parse(out)
		roundTrips := formatted && parsed && back.Task == id
		if got := crux.UserSessionPublishTaskIDSafe(id); got != roundTrips {
			t.Errorf("crux.UserSessionPublishTaskIDSafe(%q) = %v, but the marker round trip is %v", id, got, roundTrips)
		}
	}
}

// featureTaskMarker never substitutes another task id when it cannot write
// the one asked for (hivecommons/hive#23701).
func TestFeatureTaskMarkerNeverSubstitutesATaskID(t *testing.T) {
	child := featureChildMarker("<!-- spek:publish name=n artifact_id=a target=github -->")
	if child == "" {
		t.Fatal("featureChildMarker returned no marker for a valid umbrella")
	}
	if got := featureTaskMarker(child, "docs--linux"); got != "" {
		t.Errorf("featureTaskMarker(docs--linux) = %q, want \"\"", got)
	}
	if got := featureTaskMarker(child, "docs-linux"); got == "" {
		t.Error("featureTaskMarker(docs-linux) = \"\", want a marker")
	} else if m, ok := spekmarker.Parse(got); !ok || m.Task != "docs-linux" {
		t.Errorf("featureTaskMarker(docs-linux) = %q, want task=docs-linux", got)
	}
}
