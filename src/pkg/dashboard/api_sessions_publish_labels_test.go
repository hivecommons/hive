package dashboard

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// Publish labels (hivecommons/hive#23564): the RFC and every child get the
// requested labels the repository already has, like `spektacular publish`;
// labels the hive owns, and never-claim labels, are refused before any
// GitHub call.

func TestSessionPublishAppliesExistingRepoLabelsToEveryIssue(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.repoLabels = []string{"V6", "kind/feature"}
	id := e.create(t, callerRW, "spec")
	body := publishBody("one", "two")
	body["labels"] = []string{" v6 ", "V6", "release/next"}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish with labels = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 3 {
		t.Fatalf("creates = %d, want the RFC and two children", len(gh.creates))
	}
	for _, c := range gh.creates {
		if !reflect.DeepEqual(c.Labels, []string{"V6"}) {
			t.Errorf("%q filed with labels %v, want [V6] (the repository's spelling, no missing label)", c.Title, c.Labels)
		}
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	if got, _ := out["labels"].([]any); len(got) != 1 || got[0] != "V6" {
		t.Errorf("publish.labels = %v, want [V6]", out["labels"])
	}
	if got, _ := out["labels_missing"].([]any); len(got) != 1 || got[0] != "release/next" {
		t.Errorf("publish.labels_missing = %v, want [release/next]", out["labels_missing"])
	}
	audited := false
	for _, a := range e.auditActions() {
		if a.Action == auditSessionPublish && strings.Contains(a.Detail, "labels=V6") {
			audited = true
		}
	}
	if !audited {
		t.Error("session_publish audit does not name the applied labels")
	}
}

func TestSessionPublishPlanAppliesLabelsToTheRFC(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.repoLabels = []string{"V6"}
	id := e.create(t, callerRW, "spec")
	body := publishPlanBody(`<!-- spek:publish name=labels artifact_id=spk_labels target=github -->`, map[string]any{"id": "t1", "title": "Add schema", "body": "Define types."})
	body["labels"] = []string{"v6", "release/next"}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("plan publish with labels = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 1 || !reflect.DeepEqual(gh.creates[0].Labels, []string{"V6"}) {
		t.Fatalf("creates = %+v, want the RFC alone filed with [V6]", gh.creates)
	}
	out, _ := decodeSessionJSON(t, rec)["publish"].(map[string]any)
	if got, _ := out["labels_missing"].([]any); len(got) != 1 || got[0] != "release/next" {
		t.Errorf("publish.labels_missing = %v, want [release/next]", out["labels_missing"])
	}
}

func TestSessionPublishPlanRefusesNeverClaimLabel(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	body := publishPlanBody("", map[string]any{"id": "t1", "title": "Add schema", "body": "Define types."})
	body["labels"] = []string{"epic"}
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("plan publish with never-claim label = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("refused plan publish wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishWithoutLabelsReadsNoRepoLabels(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	if rec := e.publishReq(t, callerRW, id, publishBody("one"), nil); rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if gh.labelLists != 0 {
		t.Errorf("listed the repository's labels %d times for a publish without labels", gh.labelLists)
	}
	for _, c := range gh.creates {
		if len(c.Labels) != 0 {
			t.Errorf("%q filed with labels %v, want none", c.Title, c.Labels)
		}
	}
}

func TestSessionPublishRefusesLabelsTheHiveOwns(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.repoLabels = []string{"v6"}
	id := e.create(t, callerRW, "spec")
	for _, label := range []string{
		"lgtm", "hive/claimed-by-scanner", "stage/010-actionable", "merge-method/merge", "Hold",
		"approved-direction", "origin/elsewhere", "agent/scanner", "author/human", "Epic",
	} {
		body := publishBody("one")
		body["labels"] = []string{"v6", label}
		rec := e.publishReq(t, callerRW, id, body, nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), label) {
			t.Errorf("publish with label %q = %d %s, want 400 naming it", label, rec.Code, rec.Body.String())
		}
	}
	if gh.writes() != 0 || gh.labelLists != 0 {
		t.Fatalf("a refused label reached GitHub: %d writes, %d label lists", gh.writes(), gh.labelLists)
	}
}

func TestSessionPublishRefusesConfiguredNeverClaimLabel(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	e.s.deps.Config.Governor.Claims.NeverClaimLabels = []string{"tracker"}
	gh.repoLabels = []string{"tracker", "epic"}
	id := e.create(t, callerRW, "spec")
	body := publishBody("one")
	body["labels"] = []string{"Tracker"}
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "never_claim_labels") {
		t.Fatalf("publish with a configured never-claim label = %d %s, want 400", rec.Code, rec.Body.String())
	}
	body["labels"] = []string{"epic"}
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusCreated {
		t.Fatalf("publish with epic, not a never-claim label on this hive = %d %s, want 201", rec.Code, rec.Body.String())
	}
}

// A hold label the hive's own config adds (here the sentinel alert label) is
// refused like the built-in ones: the published issues would be filed parked.
func TestSessionPublishRefusesConfiguredHoldLabel(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	e.s.deps.Config.Sentinel.Label = "security-park"
	gh.repoLabels = []string{"security-park"}
	id := e.create(t, callerRW, "spec")
	body := publishBody("one")
	body["labels"] = []string{"Security-Park"}
	if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Security-Park") {
		t.Fatalf("publish with a configured hold label = %d %s, want 400 naming it", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 || gh.labelLists != 0 {
		t.Fatalf("a refused label reached GitHub: %d writes, %d label lists", gh.writes(), gh.labelLists)
	}
}

func TestSessionPublishRefusesMalformedLabels(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")
	for name, labels := range map[string][]string{
		"empty":     {"v6", " "},
		"multiline": {"v6\nlgtm"},
		"too long":  {strings.Repeat("x", 51)},
		"too many":  {"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"},
	} {
		body := publishBody("one")
		body["labels"] = labels
		if rec := e.publishReq(t, callerRW, id, body, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("publish with %s labels = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
	if gh.writes() != 0 {
		t.Fatalf("malformed labels wrote to GitHub: %+v", gh.creates)
	}
}

func TestSessionPublishLabelListFailureFilesNothing(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	gh.labelsErr = errors.New("labels unavailable")
	id := e.create(t, callerRW, "spec")
	body := publishBody("one")
	body["labels"] = []string{"v6"}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "labels unavailable") {
		t.Fatalf("publish with an unreadable label list = %d %s, want 502", rec.Code, rec.Body.String())
	}
	if gh.writes() != 0 {
		t.Fatalf("filed issues without knowing the repository's labels: %+v", gh.creates)
	}
}

func TestSessionPublishRequestCarriesLabels(t *testing.T) {
	e, gh, rt := newPublishRequestEnv(t, publishOn())
	gh.repoLabels = []string{"v6"}
	rt.files["labelled"] = []byte(`{"rfc":{"title":"RFC: labelled","body":"The spec."},"children":[{"title":"Only","body":"Do it."}],"labels":["v6"]}`)
	id := e.create(t, callerRW, "spec")
	rec := e.publishRequestReq(t, callerRW, id, `{"name":"labelled"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish-request with labels = %d %s, want 201", rec.Code, rec.Body.String())
	}
	for _, c := range gh.creates {
		if !reflect.DeepEqual(c.Labels, []string{"v6"}) {
			t.Errorf("%q filed with labels %v, want [v6]", c.Title, c.Labels)
		}
	}
	rt.files["reserved"] = []byte(`{"rfc":{"title":"RFC: reserved","body":"The spec."},"children":[],"labels":["lgtm"]}`)
	pushes := rt.pushCount()
	if rec := e.publishRequestReq(t, callerRW, id, `{"name":"reserved"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("publish-request with lgtm = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if rt.pushCount() != pushes {
		t.Fatal("a refused label still pushed the session's branch")
	}
}
