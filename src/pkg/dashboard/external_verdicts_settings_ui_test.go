package dashboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Settings → Features → Review Gate → External review verdicts. The section is
// owner-only, stages the whole review.external_verdicts block, and explains
// exactly what the grant does and refuses. The shipped JavaScript runs in node.

const externalVerdictsStubs = `
const assert = require('node:assert/strict');
const _configState = { dirty: {}, data: {} };
const esc = s => String(s == null ? '' : s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const yamlHint = k => '[' + k + ']';
const settingHelpMark = () => '?';
function markDirty(section, key, value) {
  if (!_configState.dirty[section]) _configState.dirty[section] = {};
  _configState.dirty[section][key] = value;
}
`

const externalVerdictsScript = `
const rv = { external_verdicts: { enabled: true, grants: [{ login: 'octocat', role: 'reviewer', repos: ['acme/widgets'] }] } };

// Owner: the switch, the table and one row per grant with its repo chips.
const html = renderExternalVerdictsSection(rv, true);
assert(html.includes('id="rv-external-verdicts-switch"'), html);
assert(html.includes('role="switch"') && html.includes('aria-checked="true"'), html);
assert.equal((html.match(/class="ev-grant-row"/g) || []).length, 1, html);
assert(html.includes('value="octocat"'), html);
assert(html.includes('data-repo="acme/widgets"'), html);
assert(html.includes('<code>reviewer</code>'), html);
assert(html.includes('data-action="gh108"') && html.includes('data-action="gh110"') && html.includes('data-action="gh109"'), html);
assert(html.includes('id="ev-grant-repo-0"'), html);
// Every shipped control carries an experience tag (the untagged-control ratchet).
for (const action of ['gh106', 'gh107', 'gh108', 'gh109', 'gh110', 'gh111', 'gh112']) {
  const at = html.indexOf('data-action="' + action + '"') >= 0 ? html.indexOf('data-action="' + action + '"') : html.indexOf('data-change-action="' + action + '"');
  assert(at >= 0, action);
  const tagStart = html.lastIndexOf('<', at);
  const tagEnd = html.indexOf('>', at);
  const tag = html.slice(tagStart, tagEnd + 1);
  assert(tag.includes('data-ux-tier="advanced"'), action + ': ' + tag);
}

// Non-owner: nothing at all, because the server refuses the save.
assert.equal(renderExternalVerdictsSection(rv, false), '');

// Off with no grants still renders the switch and an empty-state row.
const off = renderExternalVerdictsSection({ external_verdicts: { enabled: false, grants: [] } }, true);
assert(off.includes('aria-checked="false"') && !off.includes('config-toggle-switch on'), off);
assert(off.includes('No grants. Add one to name a reviewer.'), off);

// Every YAML key the block stores has a hint, which is what the settings
// parity guard looks for. The leaf names are assembled so this test file does
// not itself satisfy the corpus scan the parity guard performs.
for (const key of ['enabled', 'grants[].login', 'grants[].repos[]', 'grants[].role', 'reviewer_limit_per_hour', 'pr_limit_per_hour', 'reviews_per_runner_per_hour', 'pr_reviews_per_hour'].map(k => 'review.external_verdicts.' + k)) {
  assert(html.includes('[' + key + ']'), key);
}

// The admission limits are visible, prefilled with the effective values the
// server reports, and staged with the block so an edit cannot silently drop a
// raised limit.
const limited = renderExternalVerdictsSection({ external_verdicts: { enabled: true, grants: [], reviewer_limit_per_hour: 240, pr_limit_per_hour: 60 } }, true);
assert(limited.includes('id="rv-external-verdicts-reviewer-limit"'), limited);
assert(limited.includes('id="rv-external-verdicts-pr-limit"'), limited);
assert(limited.includes('value="240"'), limited);
assert(limited.includes('value="60"'), limited);
let withLimits = externalVerdictsNormalized({ enabled: true, grants: [], reviewer_limit_per_hour: 240, pr_limit_per_hour: 60 });
assert.equal(withLimits.reviewer_limit_per_hour, 240);
assert.equal(withLimits.pr_limit_per_hour, 60);
const viaGrant = externalVerdictsWithGrant(withLimits, 'bob', ['o/r']);
assert.equal(viaGrant.reviewer_limit_per_hour, 240, 'adding a grant must keep a raised limit');
assert.equal(viaGrant.pr_limit_per_hour, 60, 'adding a grant must keep a raised limit');
assert.equal(externalVerdictsNormalized({}).reviewer_limit_per_hour, null, 'an empty field means the server default');
assert.equal(externalVerdictLimitNumber(''), null);

// The review rates that scale the limits to a granted fleet are edited and
// staged with the block too, so a grant edit cannot clear them.
const rated = renderExternalVerdictsSection({ external_verdicts: { enabled: true, grants: [], reviews_per_runner_per_hour: 12, pr_reviews_per_hour: 7 } }, true);
assert(rated.includes('id="rv-external-verdicts-runner-reviews"'), rated);
assert(rated.includes('id="rv-external-verdicts-pr-reviews"'), rated);
assert(rated.includes('value="12"'), rated);
assert(rated.includes('value="7"'), rated);
const withRates = externalVerdictsNormalized({ enabled: true, grants: [], reviews_per_runner_per_hour: 12, pr_reviews_per_hour: 7 });
const ratesViaGrant = externalVerdictsWithGrant(withRates, 'bob', ['o/r']);
assert.equal(ratesViaGrant.reviews_per_runner_per_hour, 12, 'adding a grant must keep the per-runner review rate');
assert.equal(ratesViaGrant.pr_reviews_per_hour, 7, 'adding a grant must keep the per-PR review rate');
assert.equal(externalVerdictsNormalized({}).reviews_per_runner_per_hour, null, 'an empty field means the server default');
assert.equal(externalVerdictsNormalized({}).pr_reviews_per_hour, null, 'an empty field means the server default');
assert.equal(externalVerdictLimitNumber('  30 '), 30);

// The security copy is exact about what enabling does and refuses.
for (const line of [
  'A granted login may record a review verdict only for the repositories its grant covers.',
  'A grant with no repositories covers every repository this hive manages, including one added later, and nothing outside that set.',
  'The hive posts the review as a comment under its own App identity, with a footer naming that contributor.',
  'It never approves and never merges.',
  'The route refuses an ungranted login, an out-of-grant repository, a pull request the login authored, and a stale head.',
  'The grant requires the reviewer role.',
  'The hive does not check a contributor tier on this route, so grant only a login you already trust.',
  'An empty grant list admits nobody even while the switch is on.'
]) {
  assert(html.includes(line), line);
}

// A stored role the loader accepted is shown as stored and preserved through
// an edit; the editor never rewrites it to reviewer behind the operator's back.
const oddRole = renderExternalVerdictsSection({ external_verdicts: { enabled: true, grants: [{ login: 'x', role: 'scanner', repos: ['o/r'] }] } }, true);
assert(oddRole.includes('<code>scanner</code>') && oddRole.includes('data-role="scanner"'), oddRole);
assert.equal(externalVerdictsNormalized({ grants: [{ login: 'x', role: 'scanner', repos: ['o/r'] }] }).grants[0].role, 'scanner');
const noRole = renderExternalVerdictsSection({ external_verdicts: { enabled: true, grants: [{ login: 'x', repos: ['o/r'] }] } }, true);
assert(noRole.includes('<code>(none)</code>') && noRole.includes('data-role=""'), noRole);

// Every rendered value is escaped, including a value that tries to close the
// attribute.
const hostile = renderExternalVerdictsSection({ external_verdicts: { enabled: true, grants: [{ login: '<img src=x onerror=alert(1)>', role: 'reviewer', repos: ['acme/"><b>bold</b>'] }] } }, true);
assert(!hostile.includes('<img'), hostile);
assert(!hostile.includes('<b>bold</b>'), hostile);
assert(hostile.includes('&lt;img src=x onerror=alert(1)&gt;'), hostile);
assert(hostile.includes('acme/&quot;&gt;&lt;b&gt;bold&lt;/b&gt;'), hostile);

// Grant and repo edits are pure, so add and remove cannot silently drop the
// other fields.
let ev = externalVerdictsWithGrant({ enabled: false, grants: [] }, ' bob ', [' o/r ']);
assert.equal(ev.enabled, false);
assert.deepEqual(ev.grants, [{ login: 'bob', role: 'reviewer', repos: ['o/r'] }]);
ev = externalVerdictsWithGrant(ev, 'carol', []);
assert.equal(ev.grants.length, 2);
ev = externalVerdictsWithoutGrant(ev, 0);
assert.deepEqual(ev.grants.map(g => g.login), ['carol']);

let withRepo = externalVerdictsWithRepo(ev, 0, 'acme/widgets');
assert.deepEqual(withRepo.grants[0].repos, ['acme/widgets']);
withRepo = externalVerdictsWithRepo(withRepo, 0, 'ACME/Widgets');
assert.deepEqual(withRepo.grants[0].repos, ['acme/widgets'], 'a repo differing only by case is the same repo');
assert.equal(externalVerdictsWithRepo(ev, 0, 'not-a-repo'), null);
assert.equal(externalVerdictsWithRepo(ev, 9, 'acme/widgets'), null);

// hivecommons/hive#26099: a grant with no repositories covers every managed
// repository, and the row says so instead of rendering an empty cell.
const noRepos = renderExternalVerdictsSection({ external_verdicts: { enabled: true, grants: [{ login: 'octocat', role: 'reviewer', repos: [] }] } }, true);
assert(noRepos.includes('Every repository this hive manages'), noRepos);
assert(!html.includes('ev-grant-all-managed'), 'a grant that names repositories must not claim the managed default');
// The @managed sentinel can be added from the editor, in any case.
assert.equal(externalVerdictRepoName(' @Managed '), '@managed');
assert.deepEqual(externalVerdictsWithRepo(ev, 0, '@managed').grants[0].repos, ['@managed']);
assert.equal(externalVerdictRepoName('@all'), '');
assert.equal(externalVerdictRepoName('*'), '');

// Drift is visible: the server reports the managed repositories a saved grant
// does not reach, and the row names them with how to close the gap.
const drifted = { external_verdicts: { enabled: true,
  grants: [{ login: 'OctoCat', role: 'reviewer', repos: ['acme/widgets'] }, { login: 'bob', role: 'reviewer', repos: ['@managed'] }],
  grant_coverage: [
    { login: 'octocat', effective_repos: ['acme/widgets'], covers_all_managed: false, uncovered_managed_repos: ['acme/gadgets', 'acme/<b>x</b>'] },
    { login: 'bob', effective_repos: ['@managed'], covers_all_managed: true, uncovered_managed_repos: [] }
  ] } };
const driftHtml = renderExternalVerdictsSection(drifted, true);
assert.equal((driftHtml.match(/class="config-help ev-grant-drift"/g) || []).length, 1, driftHtml);
assert(driftHtml.includes('Not covered: <code>acme/gadgets</code>, <code>acme/&lt;b&gt;x&lt;/b&gt;</code>.'), driftHtml);
assert(driftHtml.includes('<code>@managed</code>'), driftHtml);
assert(!driftHtml.includes('<b>x</b>'), driftHtml);
assert.deepEqual(externalVerdictUncoveredByLogin(drifted.external_verdicts), { octocat: ['acme/gadgets', 'acme/<b>x</b>'] });
assert.deepEqual(externalVerdictUncoveredByLogin({}), {});
assert.deepEqual(externalVerdictUncoveredByLogin(null), {});
// One uncovered repository reads in the singular.
const oneMissing = renderExternalVerdictsSection({ external_verdicts: { enabled: true, grants: [{ login: 'a', role: 'reviewer', repos: ['o/r'] }], grant_coverage: [{ login: 'a', uncovered_managed_repos: ['o/s'] }] } }, true);
assert(oneMissing.includes('This hive manages this repository, but the grant does not name it'), oneMissing);
// A staged edit hides the report: it describes the saved grants, not the edit.
markDirty('review', 'external_verdicts', externalVerdictsNormalized(drifted.external_verdicts));
assert(!renderExternalVerdictsSection(drifted, true).includes('ev-grant-drift'), 'a staged edit must hide the saved coverage report');
_configState.dirty = {};
withRepo = externalVerdictsWithoutRepo(withRepo, 0, 'acme/widgets');
assert.deepEqual(withRepo.grants[0].repos, []);
`

func TestExternalVerdictsSettingsSectionOwnerOnlyAndComplete(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(html, "${renderExternalVerdictsSection(rv, rvCanEdit)}") {
		t.Fatal("Settings → Features does not render the external review verdicts section in the review settings")
	}
	fn := jsFunc(t, html, "renderExternalVerdictsSection")
	if !strings.Contains(fn, "if (!canEdit) return '';") {
		t.Fatal("the external review verdicts section is not owner-gated in the renderer")
	}
	helpers := ""
	for _, name := range []string{
		"externalVerdictsNormalized",
		"externalVerdictLimitNumber",
		"externalVerdictRepoName",
		"externalVerdictUncoveredByLogin",
		"externalVerdictsWithGrant",
		"externalVerdictsWithoutGrant",
		"externalVerdictsWithRepo",
		"externalVerdictsWithoutRepo",
		"externalVerdictRepoChipHtml",
		"externalVerdictGrantRowHtml",
		"renderExternalVerdictsSection",
		"markDirty",
	} {
		helpers += jsFunc(t, html, name) + "\n"
	}
	runNodeScript(t, externalVerdictsStubs+helpers+externalVerdictsScript)
}

// The settings parity guard requires every config leaf to be referenced by the
// dashboard. This block was excused by the allowlist while it was hive.yaml
// only; the new control must cover it, and the excusals must be gone.
func TestExternalVerdictsSettingsParityCoverage(t *testing.T) {
	html := indexHTML(t)
	// The leaf names are assembled rather than written out so this test does
	// not satisfy the parity guard's corpus scan by itself: the UI must.
	leaves := []string{"enabled", "grants[].login", "grants[].repos[]", "grants[].role", "reviewer_limit_per_hour", "pr_limit_per_hour", "reviews_per_runner_per_hour", "pr_reviews_per_hour"}
	allow, err := os.ReadFile(filepath.Join("settings_parity_allowlist.txt"))
	if err != nil {
		t.Fatalf("read settings parity allowlist: %v", err)
	}
	for _, leaf := range leaves {
		key := "review.external_verdicts." + leaf
		if !strings.Contains(html, "yamlHint('"+key+"')") {
			t.Errorf("%s has no YAML-key hint in the dashboard", key)
		}
		if strings.Contains(string(allow), key) {
			t.Errorf("settings parity allowlist still excuses %s although the dashboard now edits it", key)
		}
	}
}
