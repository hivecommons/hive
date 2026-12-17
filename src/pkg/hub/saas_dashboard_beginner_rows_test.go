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

// TestHubBeginnerRowSinglePrimaryAction: exactly one action per row. The old
// per-card "Something needs fixing" link is gone from the rows - the
// page-level "N hives need attention" line (the alerts panel's beginner
// summary) is the single pointer into what needs fixing - and no second
// action may appear inside renderBeginnerHives.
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
			t.Errorf("renderBeginnerHives must not carry %q - the page-level attention line owns that pointer; got:%s", banned, body)
		}
	}
	// The page-level line itself must stay, as a link. The JS source uses a
	// ternary for singular/plural; search for the invariant suffix.
	if !strings.Contains(html, `attention.</b> See what needs fixing.`) {
		t.Error("the page-level \"N hives need attention. See what needs fixing.\" line must stay (beginner-alert-line)")
	}
	if !strings.Contains(html, `data-experience-control="beginner-alert-line" data-ux-tier="beginner"`) {
		t.Error("the page-level attention line must stay tier-gated beginner-only (beginner-alert-line)")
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
