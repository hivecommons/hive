package hub

import (
	"strings"
	"testing"
)

// The Beginner tier's per-hive surface (renderBeginnerHives in
// assets/dashboard.html) is one full-width ROW per hive, not a narrow card
// column: the hive's name, a plain state word and the one primary action on
// the head line, with the supporting facts (the repo it works on, one honest
// activity line) beneath. These tests pin the row's contents, its
// full-width layout, and the honesty rules: the state vocabulary, the
// activity line's never-fabricate invariant, and exactly one primary action.

// TestHubBeginnerRowContents pins what each Beginner row shows: name, state
// (Ready / Needs attention / Setting up), the repo as owner/name linked to
// its forge, one activity line, and the single "Open your hive" action.
func TestHubBeginnerRowContents(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{
		`function hiveBeginnerState(`,
		`'Setting up'`,
		`hub-beginner-state--setup`,
		`'Needs attention'`,
		`'Ready'`,
		`function hubBeginnerLastActive(`,
		`'No activity yet'`,
		`function hubBeginnerRepoFact(`,
		`Works on `,
		`hub-beginner-facts`,
		`Open your hive`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("beginner row markup missing %q", want)
		}
	}
}

// TestHubBeginnerRowStateVocabulary: the state is chosen from the hive's own
// evidence - no heartbeat at all means the spoke has never checked in, which
// is "Setting up", a different sentence from "something is broken"; once any
// heartbeat has landed, offline hives and hives with drift signals or
// unacknowledged alerts are "Needs attention"; everything else is "Ready".
// A hive whose registry entry was pruned after going silent keeps an
// offlineSince record: it went DOWN, it did not just appear, so it must read
// "Needs attention", never "Setting up". No lane numbers, ACMM levels,
// hashes or percentages may leak in.
func TestHubBeginnerRowStateVocabulary(t *testing.T) {
	html := dashScript(t)
	start := strings.Index(html, "function hiveBeginnerState(")
	if start < 0 {
		t.Fatal("hiveBeginnerState not found")
	}
	window := html[start : start+900]
	for _, want := range []string{
		`!h.lastHeartbeat && !h.offlineSince`,
		`Setting up`,
		`hiveBeginnerNeedsAttention(h)`,
		`Needs attention`,
		`Ready`,
	} {
		if !strings.Contains(window, want) {
			t.Errorf("hiveBeginnerState must derive %q from the hive's own evidence; got:%s", want, window)
		}
	}
	for _, banned := range []string{"lane", "ACMM", "level", "sha", "%"} {
		if strings.Contains(strings.ToLower(window), strings.ToLower(banned)) {
			t.Errorf("hiveBeginnerState must not surface operator vocabulary %q; got:%s", banned, window)
		}
	}
}

// TestHubBeginnerRowActivityHonesty: the activity line's sources are the
// payload's own timestamps - lastHeartbeat, or offlineSince for a
// pruned-offline hive whose heartbeat is gone. With neither, the row says
// "No activity yet" - it must never fabricate a relative time from now() or
// the page load. Ages are computed from the payload's own timestamp, spelled
// out in words because this row is the reader's first hive.
func TestHubBeginnerRowActivityHonesty(t *testing.T) {
	html := dashScript(t)
	start := strings.Index(html, "function hubBeginnerLastActive(")
	if start < 0 {
		t.Fatal("hubBeginnerLastActive not found")
	}
	window := html[start : start+1200]
	for _, want := range []string{
		`(h.lastHeartbeat || h.offlineSince)`,
		`isNaN(t)`,
		`return 'No activity yet'`,
		`TIMELINE_MS_PER_MIN`,
	} {
		if !strings.Contains(window, want) {
			t.Errorf("hubBeginnerLastActive must guard on the payload timestamp before computing anything (%q missing); got:%s", want, window)
		}
	}
	// The guard must come BEFORE any Date.now() call, so a hive with no
	// heartbeat can never reach the age arithmetic.
	guard := strings.Index(window, `return 'No activity yet'`)
	now := strings.Index(window, "Date.now()")
	if guard < 0 || now < 0 || now < guard {
		t.Errorf("hubBeginnerLastActive must return 'No activity yet' before any Date.now() arithmetic; got:%s", window)
	}
}

// TestHubBeginnerRowSinglePrimaryAction: exactly one PRIMARY action per row.
// The row's secondary management actions live behind the shared ⋯ menu
// (hiveMenuHTML), which is not a second primary action. The old per-card
// "Something needs fixing" link is gone from the rows, and so is the
// page-level "N hives need attention" strip (it repeated the row's own state
// word and counted alerts rather than hives), so no second primary action may
// appear inside renderBeginnerHives.
func TestHubBeginnerRowSinglePrimaryAction(t *testing.T) {
	html := dashScript(t)
	start := strings.Index(html, "function renderBeginnerHives(")
	if start < 0 {
		t.Fatal("renderBeginnerHives not found")
	}
	// The function body runs to the blank line before the next top-level
	// comment or function at the same indent.
	end := strings.Index(html[start:], "\n    function ")
	if end < 0 {
		end = strings.Index(html[start:], "\n    /* ")
	}
	if end < 0 {
		t.Fatal("could not find the end of renderBeginnerHives")
	}
	body := html[start : start+end]
	if n := strings.Count(body, "spokeOpenLink("); n != 1 {
		t.Errorf("renderBeginnerHives must build exactly ONE primary action per row via spokeOpenLink, found %d; got:%s", n, body)
	}
	for _, banned := range []string{
		`hubBeginnerShowAttention`,
		`Something needs fixing`,
		`hub-beginner-fix`,
	} {
		if strings.Contains(body, banned) {
			t.Errorf("renderBeginnerHives must not carry %q; got:%s", banned, body)
		}
	}
	// The redundant page-level attention strip is gone: neither the control id
	// nor the sentence link exists anywhere in the shipped page any more.
	for _, gone := range []string{
		`beginner-alert-line`,
		`See what needs fixing.`,
		`hubBeginnerShowAttention`,
	} {
		if strings.Contains(html, gone) {
			t.Errorf("the redundant beginner attention strip must be removed (%q still present)", gone)
		}
	}
}

// TestHubBeginnerNameIsLink: the hive name is the DOOR to the hive, styled
// like the page's other outbound links (blue, underlined, with the ↗ glyph
// the .hive-name-link affordance already draws) rather than as bold plain
// text. It reuses ssoDisplayLink/spokeOpenLink instead of a hand-built anchor.
func TestHubBeginnerNameIsLink(t *testing.T) {
	html := dashScript(t)

	for _, want := range []string{
		`function beginnerNameHTML(`,
		`spokeOpenLink(h, text, 'hive-name-link', 'hub-beginner-name hub-beginner-name-link')`,
		`beginnerNameHTML(h, label.line1)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("beginner hive name link missing %q", want)
		}
	}

	// The glyph and the blue colour come from the shared affordance, so the
	// page does not grow a second outbound-link style.
	linkRule := cssRuleBody(t, ".hive-name-link")
	for _, want := range []string{"color:", "font-weight:"} {
		if !strings.Contains(linkRule, want) {
			t.Errorf(".hive-name-link must keep carrying the link colour/weight; got:%s", linkRule)
		}
	}
	glyphRule := cssRuleBody(t, ".hive-name-link .open-glyph")
	if !strings.Contains(glyphRule, "display: inline-block") {
		t.Errorf(".open-glyph must stay the shared outbound arrow; got:%s", glyphRule)
	}
	underline := cssRuleBody(t, ".hive-name-link.hub-beginner-name-link")
	if !strings.Contains(underline, "text-decoration: underline") {
		t.Errorf("the beginner hive name must be underlined at rest; got:%s", underline)
	}
	// The name keeps its one-line ellipsis and flex sizing.
	nameRule := cssRuleBody(t, ".hub-beginner-name")
	for _, want := range []string{"text-overflow: ellipsis", "flex:"} {
		if !strings.Contains(nameRule, want) {
			t.Errorf(".hub-beginner-name must keep %q; got:%s", want, nameRule)
		}
	}
}

// TestHubYourHivesSectionHeader: the hive list is a NAMED section, headed
// "Your Hives" and styled by the same rule as the existing "Hub Banner" header
// so the page reads as sections rather than one column.
func TestHubYourHivesSectionHeader(t *testing.T) {
	html := dashScript(t)
	header := `<div class="hub-section-header"><h2 class="hub-section-heading">Your Hives</h2></div>`
	if !strings.Contains(html, header) {
		t.Fatalf("the hive list must carry a %q section header", "Your Hives")
	}
	if !strings.Contains(html, `<h2 class="hub-section-heading">Hub Banner</h2>`) {
		t.Fatalf("the Hub Banner header must use the shared .hub-section-heading recipe so the two headers match")
	}
	// The header sits immediately above the list it names.
	if idx, listIdx := strings.Index(html, header), strings.Index(html, `<div class="hive-layout">`); idx < 0 || listIdx < idx {
		t.Error("the Your Hives header must precede the hive list")
	}
	heading := cssRuleBody(t, ".hub-section-heading")
	for _, want := range []string{"font-size:", "color: var(--hub-dashboard-accent)"} {
		if !strings.Contains(heading, want) {
			t.Errorf(".hub-section-heading must declare %q; got:%s", want, heading)
		}
	}
}

// TestHubBeginnerRowIdentity: a Beginner row must answer "whose hive is this?"
// with the people on it, not just a bare name. The row renders the owner and
// the other members as small linked faces (accessFace -> linkedAvatar ->
// avatarProfileLink, so a GitHub face links to the profile), each with the
// country flag beside it when the member's record carries one. All of it reads
// the payload's own h.access / h.owner / h.ownerName; a missing list renders no
// strip rather than a guessed face.
func TestHubBeginnerRowIdentity(t *testing.T) {
	html := dashScript(t)

	for _, want := range []string{
		`function beginnerPeople(`,
		`function beginnerPersonHTML(`,
		`function beginnerPeopleHTML(`,
		// identity order: owner first, then the rest of h.access
		`h.owner`,
		`h.ownerName`,
		`identityProviderFromKey(h.owner)`,
		// faces go through the existing helper chain, not a new avatar builder
		`accessFace(a, BEGINNER_PEOPLE_PX`,
		`hub-beginner-people`,
		`hub-beginner-person`,
		// the no-profile wrapper is a class, not an inline style: the style
		// ratchet in pkg/dashboard/webstatic may not grow
		`hub-beginner-person-face`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("beginner row identity missing %q", want)
		}
	}

	// The faces identify the people; NO country flag rides the listing card.
	// A flag next to a hive name reads as the hive's country, so it was
	// removed from this row. The flag helper itself stays for the navbar and
	// every other place that shows a person's own flag.
	start := strings.Index(html, "function beginnerPersonHTML(")
	if start < 0 {
		t.Fatal("beginnerPersonHTML not found")
	}
	personBody := html[start:]
	if end := strings.Index(personBody, "\n    function "); end > 0 {
		personBody = personBody[:end]
	}
	if strings.Contains(personBody, "countryFlagHTML") || strings.Contains(personBody, "a.country") {
		t.Errorf("the beginner hive listing card must not draw a country flag beside a face; got:%s", personBody)
	}

	// The strip must be built from the payload's member list, never fabricated.
	peopleStart := strings.Index(html, "function beginnerPeople(")
	if peopleStart < 0 {
		t.Fatal("beginnerPeople not found")
	}
	window := html[peopleStart : peopleStart+1200]
	if !strings.Contains(window, `h.access || []`) {
		t.Errorf("beginnerPeople must read the payload's own h.access list; got:%s", window)
	}
	// The rows themselves must place the strip in the head line.
	render := html[strings.Index(html, "function renderBeginnerHives("):]
	if !strings.Contains(render, "beginnerPeopleHTML(h)") {
		t.Error("renderBeginnerHives must render the people strip")
	}
}

// TestHubBeginnerRowOutcome: the row's outcome line uses the counts the fleet
// table already reads (prsMerged90d / prsRejected90d / openPRs) and the models
// its agents run on (h.agents[].model). It renders nothing when those fields
// are absent - no invented zeros - and the copy stays plain words, not the
// operator vocabulary the Beginner tier exists to hide.
func TestHubBeginnerRowOutcome(t *testing.T) {
	html := dashScript(t)

	for _, want := range []string{
		`function hubBeginnerOutcomeFacts(`,
		`h.prsMerged90d`,
		`h.prsRejected90d`,
		`h.openPRs`,
		`hub-beginner-outcome`,
		`in the last 90 days`,
		`function hubBeginnerModels(`,
		`h.agents || []`,
		`.model`,
		`Runs on `,
		`BEGINNER_MODEL_MAX`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("beginner row outcome missing %q", want)
		}
	}

	// Every part is guarded: no merged and no rejected PRs means no sentence,
	// not "0 PRs merged".
	start := strings.Index(html, "function hubBeginnerOutcomeFacts(")
	if start < 0 {
		t.Fatal("hubBeginnerOutcomeFacts not found")
	}
	window := html[start : start+900]
	if !strings.Contains(window, `if (merged || rejected)`) {
		t.Errorf("the merged/rejected sentence must be conditional on a non-zero count; got:%s", window)
	}
	if !strings.Contains(window, `if (open)`) {
		t.Errorf("the open-PR sentence must be conditional on a non-zero count; got:%s", window)
	}
}

// TestHubBeginnerRowRecentActivity: the newest activity on the hive is shown
// in the dashboard's own timeline vocabulary, clipped to one line. It reads
// h.recentEvents, which the server only sends on owner/admin rows, and renders
// nothing when the list is absent.
func TestHubBeginnerRowRecentActivity(t *testing.T) {
	html := dashScript(t)

	for _, want := range []string{
		`function hubBeginnerRecentHTML(`,
		`h.recentEvents || []`,
		`TIMELINE_KINDS[ev.kind]`,
		`BEGINNER_RECENT_DETAIL_MAXLEN`,
		`hub-beginner-recent`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("beginner row recent activity missing %q", want)
		}
	}
	start := strings.Index(html, "function hubBeginnerRecentHTML(")
	if start < 0 {
		t.Fatal("hubBeginnerRecentHTML not found")
	}
	window := html[start : start+900]
	if !strings.Contains(window, `if (!ev) return ''`) {
		t.Errorf("hubBeginnerRecentHTML must render nothing when there is no event; got:%s", window)
	}
	// The event detail is server-reported, so it must be escaped before it
	// reaches the row's HTML.
	if !strings.Contains(window, `esc(detail)`) {
		t.Errorf("hubBeginnerRecentHTML must escape the event detail; got:%s", window)
	}
}

// TestHubBeginnerRowEnrichmentCSS pins the new row parts' layout: the people
// strip keeps its width while the name ellipsizes, and the outcome and recent
// lines wrap/clip instead of widening the row.
func TestHubBeginnerRowEnrichmentCSS(t *testing.T) {
	people := cssRuleBody(t, ".hub-beginner-people")
	for _, want := range []string{"display: inline-flex", "align-items: center", "flex: none"} {
		if !strings.Contains(people, want) {
			t.Errorf(".hub-beginner-people must declare %q; got:%s", want, people)
		}
	}
	outcome := cssRuleBody(t, ".hub-beginner-outcome")
	for _, want := range []string{"display: flex", "flex-wrap: wrap"} {
		if !strings.Contains(outcome, want) {
			t.Errorf(".hub-beginner-outcome must declare %q; got:%s", want, outcome)
		}
	}
	recent := cssRuleBody(t, ".hub-beginner-recent")
	for _, want := range []string{"white-space: nowrap", "text-overflow: ellipsis", "overflow: hidden"} {
		if !strings.Contains(recent, want) {
			t.Errorf(".hub-beginner-recent must declare %q so one long event stays on one line; got:%s", want, recent)
		}
	}
}

// TestHubBeginnerContentSpansHiddenFacetRail guards the layout that made the
// Beginner rows unreadable: .hive-layout's first grid track is reserved for
// the facet rail, and Beginner hides that rail, so the remaining content
// column was auto-placed into the narrow first track and the cards overflowed
// a ~34px column. The content column must span both tracks whenever the rail
// is tier-hidden.
func TestHubBeginnerContentSpansHiddenFacetRail(t *testing.T) {
	html := dashScript(t)
	if !strings.Contains(html, ".facet-shell.xp-tier-hidden + div { grid-column: 1 / -1; }") {
		t.Error("the hive-layout content column must span both tracks when the facet rail is tier-hidden (grid-column: 1 / -1); without it Beginner cards lay out in the rail's narrow first track")
	}
}

// TestHubBeginnerRowLayout: rows are full-width, one hive per line. The head
// line holds name, state and action in one flex row (wrapping only when it
// genuinely cannot fit); the name truncates with an ellipsis rather than
// wrapping over three lines; the supporting facts sit beneath.
func TestHubBeginnerRowLayout(t *testing.T) {
	card := cssRuleBody(t, ".hub-beginner-card")
	if strings.Contains(card, "max-width") {
		t.Errorf(".hub-beginner-card must be full-width (no max-width); got:%s", card)
	}
	for _, want := range []string{"display: flex", "flex-direction: column"} {
		if !strings.Contains(card, want) {
			t.Errorf(".hub-beginner-card must declare %q (a row block with a head line and facts beneath); got:%s", want, card)
		}
	}
	head := cssRuleBody(t, ".hub-beginner-card-head")
	for _, want := range []string{"display: flex", "align-items: center", "flex-wrap: wrap"} {
		if !strings.Contains(head, want) {
			t.Errorf(".hub-beginner-card-head must declare %q (name, state and action on one line where space allows); got:%s", want, head)
		}
	}
	name := cssRuleBody(t, ".hub-beginner-name")
	for _, want := range []string{"white-space: nowrap", "text-overflow: ellipsis", "min-width: 0"} {
		if !strings.Contains(name, want) {
			t.Errorf(".hub-beginner-name must declare %q so the hive name stays unbroken on one line where possible; got:%s", want, name)
		}
	}
	open := cssRuleBody(t, ".hub-beginner-open")
	if !strings.Contains(open, "margin-left: auto") {
		t.Errorf(".hub-beginner-open must ride the head line's free space (margin-left: auto); got:%s", open)
	}
}
