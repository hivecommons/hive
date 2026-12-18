package dashboard

import (
	"strings"
	"testing"
)

// TestStageTrackerClankerFaceJS executes the tracker row's clanker face
// helper against the shipped page. The face is markup built in JS, invisible
// to the Go compiler, so this is the only automated check that a row's
// contributor avatar is sized, lazy, escaped and recoverable.
func TestStageTrackerClankerFaceJS(t *testing.T) {
	html := indexHTML(t)
	script := stageTrackerRowsPreludeJS(t, html) + "\n" + strings.Join([]string{
		jsFunc(t, html, "ghAvatarURL"),
		jsConstLine(t, html, "CLANKER_FACE_PX"),
		jsFunc(t, html, "clankerFace"),
	}, "\n") + `
const assert = require('assert');

const face = clankerFace('clanker', 'odttlnt', 'ham-author-ico ham-author-clanker', 'clanker · @odttlnt');
// The robot slot becomes the contributor's picture, at the slot's own size.
assert.ok(face.startsWith('<img'), face);
assert.ok(face.includes('src="https://avatars.githubusercontent.com/odttlnt?s=26"'), face);
assert.ok(face.includes('class="ham-author-ico ham-author-clanker ham-face"'), face);
assert.ok(face.includes("width=\"13\" height=\"13\""), 'a face must occupy a fixed slot so rows never reflow: ' + face);
assert.ok(face.includes('loading="lazy"'), 'off-screen rows must not fetch faces: ' + face);
assert.ok(face.includes('decoding="async"'), face);

// A failed load is recoverable, never a hole: the fallback carries the exact
// glyph the row would have drawn with no login.
assert.ok(face.includes('data-error-action="hamFaceFallback"'), face);
assert.ok(face.includes('data-face-kind="clanker"'), face);
assert.ok(face.includes('data-face-class="ham-author-ico ham-author-clanker"'), face);
assert.ok(face.includes('data-face-label="clanker · @odttlnt"'), face);

// "@login" is the row's display convention; the CDN path takes the bare login.
const at = clankerFace('clanker', '@odttlnt', 'ham-ico ham-actor-ico', '');
assert.ok(at.includes('avatars.githubusercontent.com/odttlnt?'), at);
assert.ok(!at.includes('%40'), '@ must not reach the URL path: ' + at);
assert.ok(at.includes('title="@odttlnt&#39;s clanker"'), 'a face with no label still names its person: ' + at);

// No login -> the existing glyph, not an avatar. A contributor id (c-<hex>)
// is a relay identity, not a GitHub account, and must never be turned into a
// URL: an unresolvable face would 404 on every row.
for (const none of ['', null, undefined]) {
  const glyph = clankerFace('clanker', none, 'ham-ico ham-actor-ico', 'Next move: clanker');
  assert.ok(!glyph.includes('<img'), 'no login must keep the glyph, got ' + glyph);
  assert.ok(glyph.includes('<svg'), glyph);
  assert.ok(glyph.includes(STAGE_TRACKER_ICONS.clanker), 'the robot glyph, unchanged: ' + glyph);
}

// Only a clanker has a contributor to show. A hive agent or a person keeps
// the glyph that already distinguishes them.
for (const kind of ['human', 'hive', 'bot', 'person']) {
  const glyph = clankerFace(kind, 'alice', 'ham-ico ham-actor-ico', 'Next move: ' + kind);
  assert.ok(!glyph.includes('<img'), kind + ' must keep its own glyph: ' + glyph);
}

// A display name is attacker-influenced; it reaches only escaped attributes.
const quoted = clankerFace('clanker', 'a"b', 'ham-ico ham-actor-ico', '<img onerror=1>');
assert.ok(quoted.includes('a%22b'), 'the login is encoded in the URL: ' + quoted);
// The label is escaped text, not markup: exactly ONE real <img> tag (ours).
// Checking for the substring "onerror=1" would not prove this - it survives
// inside the escaped text and would make the test lie in the safe direction.
assert.strictEqual((quoted.match(/<img/g) || []).length, 1, quoted);
assert.ok(quoted.includes('&lt;img onerror=1&gt;'), quoted);
`
	runStageTrackerRowActionsScript(t, script)
}

// TestStageTrackerClankerFaceSitesWiring pins the row sites that draw the
// face. A merge that reverts one to the bare glyph would silently lose the
// operator's "see who is acting" requirement, and nothing else notices.
func TestStageTrackerClankerFaceSitesWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		// THE PR / issue link's author slot.
		"clankerFace(ak, author, authorCls, who)",
		// The stage chevron's next mover.
		"clankerFace(actorKind, actorLogin, 'ham-ico ham-actor-ico', 'Next move: ' + actorKind)",
		// The next mover's login comes from the kind-checked helper.
		"stageTrackerActorFaceLogin(item, actorKind)",
		// The chevron's claim holder ("Held by: @...") .
		"clankerFace(holderKind, claimant.login, 'ham-ico ham-actor-ico'",
		// The lit "PR in progress" worker.
		"clankerFace(progressActor.kind, progressLogin, 'ham-ico ham-actor-ico', progressLabel)",
		// The fallback handler the face names on load failure.
		"hamFaceFallback: function ()",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing the clanker face at a row site: %q", want)
		}
	}
}

// TestStageTrackerClankerFaceKeepsPersonCard: a clanker's face replaces the
// robot glyph, and the per-person card (#22383) must still ride it. An <img>
// cannot hold an SVG <title>, so the card goes into its title attribute.
func TestStageTrackerClankerFaceKeepsPersonCard(t *testing.T) {
	html := indexHTML(t)
	script := stageTrackerRowsPreludeJS(t, html) + "\n" + strings.Join([]string{
		jsFunc(t, html, "ghAvatarURL"),
		jsConstLine(t, html, "CLANKER_FACE_PX"),
		jsFunc(t, html, "clankerFace"),
		jsFunc(t, html, "stageTrackerPersonKey"),
		jsFunc(t, html, "stageTrackerPersonCountsText"),
		jsFunc(t, html, "stageTrackerPersonCardText"),
		jsFunc(t, html, "stageTrackerPerson"),
		jsFunc(t, html, "stageTrackerWithPersonCard"),
	}, "\n") + `
const assert = require('assert');
const data = { people: { odttlnt: { login: 'odttlnt', clanker: true,
  week: { issues_filed: 0, prs_opened: 1, prs_merged: 0, claims: 0 },
  all_time: { issues_filed: 0, prs_opened: 2, prs_merged: 1, claims: 0 } } } };

const face = clankerFace('clanker', 'odttlnt', 'ham-author-ico ham-author-clanker', 'clanker · @odttlnt');
const out = stageTrackerWithPersonCard(face, 'odttlnt', data);
assert.ok(out.startsWith('<img'), out);
assert.ok(out.includes('This week: 0 issues filed · 1 PR opened · 0 merged · 0 claims'), 'the person card must ride the face: ' + out);
assert.strictEqual((out.match(/ title="/g) || []).length, 1, 'exactly one hover on the face: ' + out);
// The glyph fallback still carries the plain label.
assert.ok(out.includes('data-face-label="clanker · @odttlnt"'), out);
// No entry for the person: the face is unchanged.
assert.strictEqual(stageTrackerWithPersonCard(face, 'stranger', data), face);
// The SVG path is unchanged.
const svg = stageTrackerIcon('clanker', 'ham-ico ham-actor-ico', 'Next move: clanker');
assert.ok(stageTrackerWithPersonCard(svg, 'odttlnt', data).includes('<title>@odttlnt'), 'svg card unchanged');
`
	runStageTrackerRowActionsScript(t, script)
}

// TestStageTrackerActorFaceLoginMatchesKind: the chevron's face is drawn from
// stage_actor.login only when stage_actor is the kind the chevron shows, so a
// clanker chevron never shows another account's avatar.
func TestStageTrackerActorFaceLoginMatchesKind(t *testing.T) {
	html := indexHTML(t)
	script := stageTrackerRowsPreludeJS(t, html) + "\n" + jsFunc(t, html, "stageTrackerActorFaceLogin") + `
const assert = require('assert');
assert.strictEqual(stageTrackerActorFaceLogin({ stage_actor: { kind: 'clanker', login: 'odttlnt' } }, 'clanker'), 'odttlnt');
assert.strictEqual(stageTrackerActorFaceLogin({ stage_actor: { kind: 'hive', login: 'fixer' } }, 'clanker'), '', 'a different kind must not lend its login');
assert.strictEqual(stageTrackerActorFaceLogin({ stage_actor: { kind: 'clanker' } }, 'clanker'), '');
assert.strictEqual(stageTrackerActorFaceLogin({}, 'clanker'), '');
assert.strictEqual(stageTrackerActorFaceLogin(null, 'clanker'), '');
`
	runStageTrackerRowActionsScript(t, script)
}
