package dashboard

import (
	"regexp"
	"strings"
	"testing"
)

// TestSidebarContributorRowShowsLogin: the expanded Contributors row names the
// person by GitHub login. The relay id (c-<hex>) is a debugging key and stays
// in the hover; it must not be the visible name.
func TestSidebarContributorRowShowsLogin(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		jsVarLine(t, html, "NAV_CHILD_LIMIT_DEFAULT"),
		jsFunc(t, html, "escapeHtml"),
		jsFunc(t, html, "ocNavChildText"),
		jsFunc(t, html, "ocNavChildEmpty"),
		jsFunc(t, html, "ocNavChildRow"),
		jsFunc(t, html, "ocNavViewAllRow"),
		jsFunc(t, html, "ocNavContributorStats"),
		jsFunc(t, html, "ocNavContributorActiveLogins"),
		jsFunc(t, html, "ocNavContributorsRows"),
	}, "\n") + `
const assert = require('assert');
// The avatar carries the picture; this test is about the label and the hover.
function ocNavAvatarHtml() { return '<span class="oc-nav-child-avatar"></span>'; }
// No status pool in this harness: the roster renders unfiltered, so the
// login-less fallback row is still exercised.
const window = {};
const _contributorsLoaded = true;
const _cachedContributors = [
  { github_username: 'alice', contributor_id: 'c-aaaa1111aaaa', online: true, total_tasks_completed: 14, active: true, active_tasks: [{}, {}] },
  { contributor_id: 'c-bbbb2222bbbb', online: false, total_tasks_completed: 0 },
];
const rows = ocNavContributorsRows();
assert.ok(rows.includes('@alice'), 'the login is the visible name: ' + rows);
assert.ok(!/>c-aaaa1111aaaa</.test(rows), 'the relay id is not the visible name: ' + rows);
assert.ok(rows.includes('alice · c-aaaa1111aaaa'), 'the relay id stays in the hover: ' + rows);
assert.ok(rows.includes('working 2') && rows.includes('completed 14'), rows);
// A profile with no login still identifies itself rather than rendering blank.
assert.ok(rows.includes('>c-bbbb2222bbbb<'), 'a login-less profile falls back to its id: ' + rows);
`
	runStageTrackerRowActionsScript(t, script)
}

// TestSidebarCustomerRowShowsPills: the right-hand column is the customer's
// classification (their confirmed tag pills), never the internal person id. A
// customer with no classification gets no pill rather than a fabricated one.
func TestSidebarCustomerRowShowsPills(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		jsVarLine(t, html, "NAV_CHILD_LIMIT_DEFAULT"),
		jsFunc(t, html, "escapeHtml"),
		jsFunc(t, html, "ocNavChildText"),
		jsFunc(t, html, "ocNavChildEmpty"),
		jsFunc(t, html, "ocNavChildRow"),
		jsFunc(t, html, "ocNavViewAllRow"),
		jsFunc(t, html, "ocNavCustomersRows"),
	}, "\n") + `
const assert = require('assert');
function customersGithubLogin() { return ''; }
function customersAvatarHtml() { return '<span class="oc-nav-child-avatar"></span>'; }
function customersTagPills(p) { return p && p.tags && p.tags.length ? '<span class="kc-pill customers-pill">end user</span>' : ''; }
const _customersData = { people: [
  { id: 'p_ab3941d41859', name: 'an0099', tags: [{ name: 'end user', state: 'on' }] },
  { id: 'p_431238005b5a', name: 'arteeh', tags: [] },
] };
const rows = ocNavCustomersRows();
assert.ok(rows.includes('end user'), 'the classification pill renders: ' + rows);
assert.ok(!/>p_ab3941d41859</.test(rows), 'the person id is not the visible column: ' + rows);
assert.ok(rows.includes('p_ab3941d41859'), 'the id stays in the hover: ' + rows);
// The unclassified customer shows no pill and no id column.
const arteeh = (rows.match(/<button[^>]*data-arg0="p_431238005b5a"[\s\S]*?<\/button>/) || [''])[0];
assert.ok(arteeh.includes('arteeh'), 'the unclassified row is present: ' + rows);
assert.ok(!arteeh.includes('oc-nav-child-pills'), 'no pill is invented for an unclassified customer: ' + arteeh);
`
	runStageTrackerRowActionsScript(t, script)
}

// TestSidebarChevronIsFirstChild: every left-menu section that expands puts its
// disclosure button before the item, matching the Agents and Hive Doctors rows,
// and the four the operator named are all included.
func TestSidebarChevronIsFirstChild(t *testing.T) {
	html := indexHTML(t)
	rowRE := regexp.MustCompile(`(?s)<div class="oc-nav-row">.*?</div>`)
	rows := rowRE.FindAllString(html, -1)
	for _, section := range []string{"inbox-section", "calendar-section", "customers-section", "sessions-section", "repos-section", "contributors-section"} {
		var row string
		for _, r := range rows {
			if strings.Contains(r, `data-arg0="`+section+`"`) {
				row = r
				break
			}
		}
		if row == "" {
			t.Fatalf("no nav row found for %s", section)
		}
		btn := strings.Index(row, "oc-nav-disclosure")
		item := strings.Index(row, `data-section="`+section+`"`)
		if btn < 0 || item < 0 {
			t.Fatalf("%s row is missing its disclosure or item: %s", section, row)
		}
		if btn > item {
			t.Errorf("%s: the chevron is not the first child (button at %d, item at %d)", section, btn, item)
		}
	}
	// The chevron keeps its hit target and matches the tree rows' gap; the
	// right-hand margin that pushed it to the far edge is gone. Its arrow is
	// the tree rows' chevron: the same ▼ glyph, --fs-2xs, normal line height
	// and down-when-expanded rotation, sized flush right so the gap to the
	// icon is the tree rows' --oc-nav-item-gap.
	for _, want := range []string{
		".oc-nav-row:has(> .oc-nav-disclosure) { gap: var(--oc-nav-item-gap); padding-left: calc(var(--oc-nav-item-pad-x) + var(--oc-nav-grip-w) - var(--sp-7)); }",
		".oc-nav-row:has(> .oc-nav-disclosure) > .oc-nav-item { padding-left: var(--sp-0); }",
		"width: calc(var(--sp-7) + var(--sp-4)); height: var(--sp-7);",
		"justify-content: flex-end;",
		"font-size: var(--fs-2xs); line-height: normal;",
		"transform: rotate(-90deg);",
		`.oc-nav-disclosure[aria-expanded="true"] .oc-nav-disclosure-arrow { transform: none; }`,
		`<span class="oc-nav-disclosure-arrow" aria-hidden="true">▼</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("chevron styling is missing %q", want)
		}
	}
	if strings.Contains(html, "margin: 1px 8px 1px 0;") {
		t.Error("the disclosure still carries the right-edge margin that put the chevron last")
	}
}
