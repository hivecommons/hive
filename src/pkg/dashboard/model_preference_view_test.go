package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
)

// The admin MCP and the Settings page read the same answer: who waits, what
// is kept for whom, and which model got each item.
func TestModelPreferenceActivityIsReadable(t *testing.T) {
	s, hub := modelPreferenceHive(t, true)
	owner := dashboardAdminMCPProvider{server: s, role: config.RoleOwner, ownerVerified: true}
	read := func() map[string]any {
		t.Helper()
		data, err := owner.Read(context.Background(), adminmcp.ToolSettingsRead, map[string]any{"section": "model_preference"})
		if err != nil {
			t.Fatalf("settings_read section model_preference: %v", err)
		}
		return data.(map[string]any)
	}
	first := func(data map[string]any, key string) map[string]any {
		t.Helper()
		rows, _ := data[key].([]any)
		if len(rows) == 0 {
			t.Fatalf("%s is empty in %v", key, data)
		}
		return rows[0].(map[string]any)
	}

	unlisted := modelPreferenceRelay(hub, "alice", "conn-alice", unlistedModelForTest)
	preferred := modelPreferenceRelay(hub, "bob", "conn-bob", preferredModelForTest)
	hub.selectTask(preferred)
	rotationSetIssues(s, 1)
	hub.selectTask(unlisted)

	data := read()
	if groups, _ := data["groups"].([]any); len(groups) != 1 || groups[0] != "claude-opus-5*" {
		t.Errorf("groups = %v, want the one saved group", data["groups"])
	}
	if w := first(data, "waiting"); w["login"] != "alice" || w["model"] != unlistedModelForTest || w["group"] != float64(0) {
		t.Errorf("first waiting worker = %v, want alice's unlisted model in group 0", w)
	}
	if k := first(data, "kept"); k["login"] != "bob" || k["group"] != float64(1) || k["reason"] != preferenceReason {
		t.Errorf("kept item = %v, want it kept for bob in group 1 for %s", k, preferenceReason)
	}

	wantHandedIssue(t, "the preferred model", hub.selectTask(preferred), 1)
	if r := first(read(), "recent"); r["login"] != "bob" || r["model"] != preferredModelForTest || r["group"] != float64(1) ||
		r["repo"] != oneWorkerRepo || r["number"] != float64(1) {
		t.Errorf("last hand-out = %v, want #1 to bob's %s in group 1", r, preferredModelForTest)
	}
	if rec := roleWorkGet(t, s, "/api/config/model-preference", "alice"); rec.Code != http.StatusForbidden {
		t.Errorf("a contributor's read = %d, want 403", rec.Code)
	}
}

// The reviewer lane's workers are recorded with no model and rank 0 (that is
// what keeps the review round-robin working while a preference is set), and
// reviews are not affected by the preference: the view must read them as
// outside the groups, not as its most preferred group.
func TestModelPreferenceActivityPutsWaitingReviewersOutsideTheGroups(t *testing.T) {
	s := reviewerRotationServer(t, []string{reviewerRotationRepo},
		reviewerRotationHead("repo1", 1001, "alice"), reviewerRotationHead("repo1", 1002, "alice"))
	s.deps.Config.Hub.ContributeModelPreference = []string{"claude-opus-5*"}
	read := func() modelPreferenceView {
		t.Helper()
		rec := doOwnerGet(s, "/api/config/model-preference")
		if rec.Code != http.StatusOK {
			t.Fatalf("owner read = %d: %s", rec.Code, rec.Body.String())
		}
		var view modelPreferenceView
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return view
	}
	reviewerRotationAsk(t, s, reviewerRotationSecond, "w1")
	for _, instance := range []string{"w1", "w2"} {
		reviewerRotationAsk(t, s, admissionReviewer, instance)
	}

	view := read()
	if len(view.Waiting) == 0 {
		t.Fatalf("waiting is empty in %+v", view)
	}
	for _, w := range view.Waiting {
		if w.Group != 0 || w.Model != "" {
			t.Errorf("waiting reviewer %s = model %q group %d, want no model outside the groups", w.Login, w.Model, w.Group)
		}
	}

	// A head kept for a waiting reviewer's turn reads the same way.
	if code, body := reviewerRotationClaim(t, s, admissionReviewer, "w1", reviewerRotationRepo, 1001); code != http.StatusOK || body["status"] != "claimed" {
		t.Fatalf("rev's first claim = %d %v, want claimed", code, body)
	}
	if code, body := reviewerRotationClaim(t, s, admissionReviewer, "w2", reviewerRotationRepo, 1002); code != http.StatusConflict || body["status"] != laneClaimStatusWithheld {
		t.Fatalf("rev's second claim = %d %v, want withheld for the other reviewer's turn", code, body)
	}
	if view = read(); len(view.Kept) != 1 {
		t.Fatalf("kept = %+v, want the one reserved head", view.Kept)
	} else if kept := view.Kept[0]; kept.Login != reviewerRotationSecond || kept.Group != 0 {
		t.Errorf("kept head = %+v, want it kept for %s outside the groups", kept, reviewerRotationSecond)
	}
}

func TestModelPreferenceActivityIsOnTheSettingsPage(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{`data-action="loadModelPreferenceActivity"`, `id="hub-model-preference-activity"`, "fetch('/api/config/model-preference')"} {
		if !strings.Contains(html, want) {
			t.Fatalf("static/index.html does not contain %q", want)
		}
	}
	runNodeScript(t, `
const assert = require('node:assert/strict');
const esc = s => s.replace(/&/g, '&amp;').replace(/</g, '&lt;');
`+jsFunc(t, html, "modelPreferenceActivityHTML")+`
const out = modelPreferenceActivityHTML({
  waiting: [{ role: 'scanner', login: 'alice', model: '<b>', group: 0 }],
  kept: [],
  recent: [{ at: 'T', repo: 'o/r', number: 7, login: 'bob', model: 'claude-opus-5-5', group: 1 }],
});
assert.ok(out.includes('<td>&lt;b></td><td>not listed</td>'), out);
assert.ok(out.includes('<strong>Kept for a waiting worker</strong>: nothing'), out);
assert.ok(out.includes('<td>T</td><td>o/r#7</td><td>bob</td><td>claude-opus-5-5</td><td>group 1</td>'), out);
`)
}
