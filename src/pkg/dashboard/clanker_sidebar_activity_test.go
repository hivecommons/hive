package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestClankerAgentRowCarriesContributor: the left menu names the relay behind
// a Clanker row (its c-<hex> id) and says whether the connection was admitted
// through the grant gate. Without the id the operator cannot tie the row to a
// contributor; without Admitted an ordinary relay role claim would read as a
// granted agent.
func TestClankerAgentRowCarriesContributor(t *testing.T) {
	raw, err := json.Marshal(FrontendClankerAgent{
		Login:         "alice",
		Role:          "reviewer",
		Since:         "2026-12-18T00:00:00Z",
		ContributorID: "c-aaaa1111",
		Admitted:      true,
	})
	if err != nil {
		t.Fatalf("marshal clanker agent: %v", err)
	}
	for _, key := range []string{`"login":"alice"`, `"role":"reviewer"`, `"contributorId":"c-aaaa1111"`, `"admitted":true`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("clanker agent JSON is missing %s: %s", key, raw)
		}
	}
	// An unadmitted relay role holder is a real row, not a granted agent.
	raw, err = json.Marshal(FrontendClankerAgent{Login: "bob", Role: "scanner", Admitted: false})
	if err != nil {
		t.Fatalf("marshal clanker agent: %v", err)
	}
	if !strings.Contains(string(raw), `"admitted":false`) {
		t.Errorf("the admitted flag must be explicit, never omitted: %s", raw)
	}
}

// TestContributorsOnlineRowJS executes the left menu's contributor hover row
// against the shipped page: face, login and the two counts, with a missing
// count omitted rather than shown as zero. The relay id is a title-only
// debugging key, never visible text in the row.
func TestContributorsOnlineRowJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "ghAvatarURL"),
		jsFunc(t, html, "avatarImg"),
		jsConstLine(t, html, "CONTRIBUTORS_ONLINE_AVATAR_PX"),
		jsFunc(t, html, "contributorsOnlineRow"),
	}, "\n") + `
const assert = require('assert');
const pool = {
  online_logins: ['alice', 'bob'],
  id_by_login: { alice: 'c-aaaa1111' },
  working_by_login: { alice: 3 },
  completed_by_login: { alice: 42 },
};
const alice = contributorsOnlineRow('alice', pool);
assert.ok(alice.includes('<img'), 'the row carries a face: ' + alice);
assert.ok(alice.includes('avatars.githubusercontent.com/alice?s=32'), alice);
assert.ok(alice.includes('@alice'), alice);
assert.ok(!alice.includes('c-aaaa1111'), 'the relay id is title-only, never visible text: ' + alice);
assert.ok(alice.includes('3 working'), alice);
assert.ok(alice.includes('42 completed'), alice);

// A contributor with no reported numbers shows the login and nothing else:
// "unknown" must not read as "0 working, 0 completed".
const bob = contributorsOnlineRow('bob', pool);
assert.ok(bob.includes('@bob'), bob);
assert.ok(!bob.includes('working'), 'an unreported count must be omitted: ' + bob);
assert.ok(!bob.includes('completed'), 'an unreported count must be omitted: ' + bob);
assert.ok(!bob.includes('c-'), 'a contributor with no relay id must not invent one: ' + bob);

// A hostile login reaches only escaped text and an encoded URL path.
const evil = contributorsOnlineRow('a"b', { online_logins: ['a"b'] });
assert.strictEqual((evil.match(/<img/g) || []).length, 1, evil);
assert.ok(evil.includes('a%22b'), evil);
assert.ok(!evil.includes('<img onerror'), evil);
`
	runStageTrackerRowActionsScript(t, script)
}

// TestClankerSidebarWiring pins the left menu sites: the Clanker row draws a
// face from the login and carries the relay id, and the contributor hover uses
// the pool's counts. A revert here would silently drop the operator's ask.
func TestClankerSidebarWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		// All agents: face from the shared helper, id in the row and hover.
		"avatarImg(ghAvatarURL(login, OC_NAV_AVATAR_PX * 2), OC_NAV_AVATAR_PX,",
		"' data-clanker-contributor=\"' + esc(cid) + '\"'",
		"(cid ? ' (' + cid + ')' : '')",
		"an ordinary relay role claim, not a granted agent",
		"const OC_NAV_AVATAR_PX = 18;",
		// Contributor hover: counts beside the login.
		"contributorsOnlineRow(login, pool)",
		"const CONTRIBUTORS_ONLINE_AVATAR_PX = 16;",
		"pickInt('working_by_login')",
		"pickInt('completed_by_login')",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing left-menu activity wiring %q", want)
		}
	}
}
