package dashboard

import (
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// A multi-task feature's root carries the separate bundle directive, where
// the scheduler reads a family's grouping; a one-task feature is not a
// family and carries none (hivecommons/hive#23697).
func TestSessionPublishFeatureRootIsSeparate(t *testing.T) {
	const spec = "The spec.\n\n<!-- spek:publish name=widget artifact_id=hive/spec/widget target=github -->"
	for name, tc := range map[string]struct {
		plan []map[string]any
		want string
	}{
		"two tasks": {
			plan: []map[string]any{
				{"id": "t1", "title": "Setup", "body": "Setup."},
				{"id": "t2", "title": "Wire", "body": "Wire.", "depends_on": []string{"t1"}},
			},
			want: github.BundleDirectiveSeparate,
		},
		"one task": {
			plan: []map[string]any{{"id": "t1", "title": "Setup", "body": "Setup."}},
			want: "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, gh := newPublishTestEnv(t, publishOn())
			id := e.create(t, callerRW, "spec")
			body := map[string]any{"kind": "feature", "rfc": map[string]string{"title": "Add the widget", "body": spec}, "plan": tc.plan}
			rec := e.publishReq(t, callerRW, id, body, nil)
			if rec.Code != http.StatusCreated {
				t.Fatalf("feature publish = %d %s, want 201", rec.Code, rec.Body.String())
			}
			if got := github.ParseBundleDirective(gh.creates[0].Body); got != tc.want {
				t.Errorf("feature root bundle directive = %q, want %q; body:\n%s", got, tc.want, gh.creates[0].Body)
			}
		})
	}
}
