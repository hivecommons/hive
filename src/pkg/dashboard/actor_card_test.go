package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// TestActorCardTextPerKindJS executes the shared hover builder for every actor
// kind. It is one function on purpose: every face in the dashboard opens this
// card, so its content per kind is the contract.
func TestActorCardTextPerKindJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		jsConstLine(t, html, "ACTOR_CARD_KIND_HUMAN"),
		jsConstLine(t, html, "ACTOR_CARD_KIND_CLANKER"),
		jsConstLine(t, html, "ACTOR_CARD_KIND_HIVE"),
		jsConstLine(t, html, "ACTOR_CARD_KIND_BOT"),
		jsConstLine(t, html, "ACTOR_CARD_APP_SUFFIX"),
		jsFunc(t, html, "esc"),
		jsFunc(t, html, "actorCardLogin"),
		jsFunc(t, html, "actorCardKind"),
		jsFunc(t, html, "actorCardName"),
		jsFunc(t, html, "actorCardID"),
		jsFunc(t, html, "actorCardStats"),
		jsFunc(t, html, "actorCardText"),
		jsFunc(t, html, "actorCardAttach"),
	}, "\n") + `
const assert = require('assert');

// Human contributor: login, relay id, tier, then the two stats.
assert.strictEqual(
  actorCardText({ kind: 'human', login: 'alice', id: 'c-0123456789ab', tier: 'trusted', working: 2, completed: 14 }),
  '@alice · c-0123456789ab\nhuman contributor · trusted\n2 working · 14 completed');

// Clanker: same, plus the role it is acting in, admission, and the relay id.
assert.strictEqual(
  actorCardText({ kind: 'clanker', login: 'danathar', id: 'c-0123456789ab', tier: 'trusted', role: 'reviewer', admitted: true, working: 1, completed: 9 }),
  '@danathar · c-0123456789ab\nclanker · tier trusted · role reviewer · admitted · relay c-0123456789ab\n1 working · 9 completed');
` + `
// Hive agent (resident): agent@hive, the role, the model/backend it reports,
// and its task count only when the hive knows one.
assert.strictEqual(
  actorCardText({ kind: 'hive', agent: 'quality', hive: 'hosted-ibm-alchemy', role: 'quality', model: 'claude', backend: 'sonnet', tasks: 7 }),
  'quality@hosted-ibm-alchemy\nhive agent · role quality\nclaude sonnet\n7 tasks');
assert.strictEqual(
  actorCardText({ kind: 'hive', agent: 'quality', hive: 'x', role: 'quality' }),
  'quality@x\nhive agent · role quality');

// Bot: the login and the account kind, and NO invented stats even when a
// caller passes them.
const bot = actorCardText({ kind: 'bot', login: 'github-actions[bot]', working: 3, completed: 40 });
assert.strictEqual(bot, 'github-actions[bot]\napp account');
assert.ok(!bot.includes('working') && !bot.includes('completed'), 'a bot card invents no stats: ' + bot);
assert.strictEqual(actorCardText({ kind: 'bot', login: 'some-bot' }), 'some-bot\nbot account');

// The GitHub App suffix is enough to classify a bot with no explicit kind.
assert.strictEqual(actorCardText({ login: 'renovate[bot]' }), 'renovate[bot]\napp account');

// An identity the hive knows nothing about is a contributor, never a claim.
const unknown = actorCardText({ login: 'someone' });
assert.strictEqual(unknown, '@someone\ncontributor');
assert.ok(!unknown.includes('working'), 'no stat is invented: ' + unknown);

// A sourced zero is shown; an absent value is not.
assert.ok(actorCardText({ login: 'a', kind: 'human', working: 0 }).includes('0 working'));
assert.ok(!actorCardText({ login: 'a', kind: 'human' }).includes('working'));

// A relay identity that is not a c-<hex> is not printed as a relay.
assert.ok(!actorCardText({ kind: 'clanker', login: 'a', id: 'session-7' }).includes('relay'));
assert.ok(actorCardText({ kind: 'clanker', login: 'a', id: 'session-7' }).includes('session-7'), 'the stable id still shows');

// Attaching: an <img> face gets the card as its title, an <svg> as a <title>,
// and an image with no title is not left bare.
const img = actorCardAttach('<img class="ham-face" src="x" title="old">', { login: 'alice', id: 'c-0123456789ab' });
assert.ok(img.includes('title="@alice · c-0123456789ab'), img);
assert.ok(!img.includes('old'), 'the old title is replaced, not duplicated: ' + img);
const bare = actorCardAttach('<img src="x">', { login: 'alice' });
assert.ok(bare.includes('title="@alice'), bare);
const svg = actorCardAttach('<svg class="g"></svg>', { login: 'alice' });
assert.ok(svg.startsWith('<svg class="g"><title>@alice'), svg);

// A hostile login is escaped text, never markup.
const evil = actorCardAttach('<svg></svg>', { login: '<b>x</b>' });
assert.strictEqual((evil.match(/<b>/g) || []).length, 0, evil);
assert.ok(evil.includes('&lt;b&gt;'), evil);
`
	runStageTrackerRowActionsScript(t, script)
}

// TestActorCardSurfacesWiring pins every face to the one builder. A fourth
// ad-hoc title string is exactly what this replaced.
func TestActorCardSurfacesWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		// Rows, chevrons and PR refs (stageTrackerWithPersonCard).
		"if (typeof actorCardText === 'function' && actorCardText(actor)) return actorCardAttach(svgHtml, actor);",
		// Issue ref face.
		"const card = actorCardForLogin(actor.login, {",
		// All agents rows.
		"actorCardForLogin(login, { kind: 'clanker', role, admitted: true })",
		// Contributor hover.
		"const actor = typeof actorCardForLogin === 'function' ? actorCardForLogin(login) : null;",
		// The builder itself.
		"function actorCardText(a)",
		"function actorCardAttach(html, a)",
		"function actorCardForLogin(login, over)",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html is missing shared actor-card wiring %q", want)
		}
	}
}

// TestEnrichStageTrackerPeopleSourcesIdentityFacts: the hover's identity facts
// come from sources the item pass cannot see - the live role/admission from the
// relay hub, and the current load from the claims already counted. A person
// with no live role and no profile keeps those fields empty, so the card omits
// them instead of inventing a role or a tier.
func TestEnrichStageTrackerPeopleSourcesIdentityFacts(t *testing.T) {
	hub, s := clankerTestHub(t)
	s.deps.Config.Hub.ClankerAgentRoles = []string{"reviewer"}
	s.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	now := time.Now()
	hub.mu.Lock()
	hub.connections["c-alice"] = &ContributorConnection{
		profile:      &ContributorProfile{GitHubUsername: "alice", TrustTier: "trusted"},
		role:         "reviewer",
		clankerAgent: true,
		lastPong:     now,
	}
	hub.mu.Unlock()

	people := map[string]StageTrackerPerson{
		"alice": {Login: "alice", AllTime: StageTrackerPersonCounts{Claims: 2}},
		"bob":   {Login: "bob"},
	}
	s.enrichStageTrackerPeople(people)

	if got := people["alice"]; got.Role != "reviewer" || !got.Admitted || got.Working != 2 {
		t.Errorf("alice = %+v, want role reviewer, admitted, 2 working", got)
	}
	if got := people["bob"]; got.Role != "" || got.Admitted || got.Working != 0 || got.ContributorID != "" || got.Tier != "" {
		t.Errorf("bob = %+v, want every unsourced field empty", got)
	}
}
