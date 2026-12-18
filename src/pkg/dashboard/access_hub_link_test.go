package dashboard

import (
	"encoding/json"
	"net/http"
	"os/exec"
	"strings"
	"testing"
)

// The authorized-users read (the Access view and settings_read section
// authorized_users) says where access is changed only on a hub-linked hive.
func TestAuthorizedUsersSaysWhereAccessIsManaged(t *testing.T) {
	const hiveID = "org/hive one"
	// The form the hub's accessRequestReviewLink builds.
	const wantLink = "https://hub.example.com/dashboard?manage_access=org%2Fhive+one"
	for _, tc := range []struct {
		name     string
		enabled  bool
		wantNote string
		wantLink string
	}{
		{"hub-linked", true, accessManagedNote, wantLink},
		{"standalone", false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, deps := apiServer(t)
			deps.Config.Hub.Enabled = tc.enabled
			deps.Config.Hub.URL = "https://hub.example.com/"
			deps.Config.HiveID = hiveID

			rec := doGet(s, "/api/config/authorized-users")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Note string `json:"managed_note"`
				Link string `json:"manage_access_url"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Note != tc.wantNote || resp.Link != tc.wantLink {
				t.Fatalf("note = %q, link = %q; want %q, %q", resp.Note, resp.Link, tc.wantNote, tc.wantLink)
			}
		})
	}
}

// Executes renderAccessHubNote() from index.html: an owner gets the sentence
// and the link, anyone else the sentence only, a standalone hive neither.
func TestRenderAccessHubNoteBehaviour(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`id="access-hub-note"`,
		`renderAccessHubNote(document.getElementById('access-hub-note'), d, window._hiveRole);`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("Access view missing %q", want)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: renderAccessHubNote was not executed")
	}
	script := `
const assert = require('node:assert/strict');
const esc = s => String(s);
` + jsFunc(t, html, "renderAccessHubNote") + `
const d = { managed_note: 'changed on the hub', manage_access_url: 'https://hub.example.com/dashboard?manage_access=h1' };
const el = { hidden: true, innerHTML: '' };
renderAccessHubNote(el, d, 'owner');
assert.equal(el.hidden, false);
assert.ok(el.innerHTML.includes('changed on the hub'));
assert.ok(el.innerHTML.includes('href="' + d.manage_access_url + '"'));
assert.ok(el.innerHTML.includes('Manage access on the hub'));
for (const role of ['merger', 'read-write', 'read', undefined]) {
  renderAccessHubNote(el, d, role);
  assert.equal(el.hidden, false);
  assert.equal(el.innerHTML, 'changed on the hub');
}
renderAccessHubNote(el, {}, 'owner');
assert.equal(el.hidden, true);
assert.equal(el.innerHTML, '');
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("renderAccessHubNote check failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
