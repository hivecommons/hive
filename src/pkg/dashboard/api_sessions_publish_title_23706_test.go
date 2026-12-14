package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"
)

// Changing "Publish as" in the dialog files the title the chosen kind needs:
// an RFC reads as an RFC even when the hand-over was written as a feature,
// and a feature drops `RFC:` even behind an existing `[spektacular]` tag.
// Titles already right for their kind are filed as before
// (hivecommons/hive#23706).
func TestSessionPublishRequestTitleFollowsTheChosenKind(t *testing.T) {
	const body = "The spec.\n\n<!-- spek:publish name=export artifact_id=hive/spec/export target=github -->"
	plan := []map[string]any{
		{"id": "a", "title": "Add exporter", "body": "Implement export."},
		{"id": "b", "title": "Wire exporter", "body": "Wire it.", "depends_on": []string{"a"}},
	}
	for _, tc := range []struct {
		name, fileKind, fileTitle, dialogKind, want string
	}{
		{"feature hand-over published as RFC", "feature", "Add export", "rfc", "[spektacular] RFC: Add export"},
		{"tagged RFC published as feature", "rfc", "[spektacular] RFC: Add export", "feature", "[spektacular] Add export"},
		{"RFC kept", "rfc", "RFC: Add export", "", "[spektacular] RFC: Add export"},
		{"bracket RFC kept", "rfc", "[RFC] Add export", "", "[spektacular] [RFC] Add export"},
		{"feature kept", "feature", "Add export", "", "[spektacular] Add export"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, gh, rt := newPublishRequestEnv(t, publishOn())
			id := e.create(t, callerRW, "spec")
			file, err := json.Marshal(map[string]any{"kind": tc.fileKind, "rfc": map[string]string{"title": tc.fileTitle, "body": body}, "plan": plan})
			if err != nil {
				t.Fatal(err)
			}
			rt.files["export"] = file
			req := `{"name":"export"}`
			if tc.dialogKind != "" {
				req = `{"name":"export","kind":"` + tc.dialogKind + `"}`
			}
			rec := e.publishRequestReq(t, callerRW, id, req)
			if rec.Code != http.StatusCreated {
				t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
			}
			if len(gh.creates) == 0 || gh.creates[0].Title != tc.want {
				t.Fatalf("filed title = %+v, want %q", gh.creates, tc.want)
			}
		})
	}
}
