package dashboard

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

func TestAutoMergeRepoRequiredChecksPatch(t *testing.T) {
	s := covApiServer(t)
	overrides := func() map[string][]string {
		t.Helper()
		rec := doOwnerGet(s, "/api/config/auto-merge")
		var body struct {
			Repo map[string][]string `json:"repo_required_checks"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("GET: %d %s", rec.Code, rec.Body.String())
		}
		return body.Repo
	}

	rec := patchMergeTrainSettings(s, "/api/config/auto-merge", `{"repo_required_checks":{"NerdsWhoFish/services":[" Validate wiki ","Validate wiki",""]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("set: %d %s", rec.Code, rec.Body.String())
	}
	if got := overrides(); !reflect.DeepEqual(got, map[string][]string{"NerdsWhoFish/services": {"Validate wiki"}}) {
		t.Fatalf("overrides = %v", got)
	}
	// The hot-applied policy resolves the override for the repo only.
	set, known := s.deps.Config.AutoMerge.RequiredCheckSetForRepo("nerdswhofish/services")
	if !known || !set["Validate wiki"] {
		t.Fatalf("effective set = %v known=%v", set, known)
	}

	for _, bad := range []string{
		`{"repo_required_checks":{"not-a-repo":["x"]}}`,
		`{"repo_required_checks":{"a/b":[]}}`,
		`{"repo_required_checks":{"a/b":[" "]}}`,
	} {
		if rec := patchMergeTrainSettings(s, "/api/config/auto-merge", bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: want 400, got %d", bad, rec.Code)
		}
	}
	if got := overrides(); len(got) != 1 {
		t.Fatalf("rejected patches must not mutate: %v", got)
	}

	// null removes the override (case-insensitive key match).
	if rec := patchMergeTrainSettings(s, "/api/config/auto-merge", `{"repo_required_checks":{"nerdswhofish/services":null}}`); rec.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
	}
	if got := overrides(); len(got) != 0 {
		t.Fatalf("override not cleared: %v", got)
	}
}
