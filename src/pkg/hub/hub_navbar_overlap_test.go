package hub

import (
	"strings"
	"testing"
)

// The hub navbar (assets/dashboard.html) is a three-column grid: brand, nav,
// right cluster (settings chip, version badge, Logout), with the signed-in
// viewer's avatar, flag, login and role riding the END of the nav itself
// (#nav-user). The overlap bug these tests regress: the nav's grid track was
// a bare `auto` track, which is content-sized and cannot shrink, so once the
// three clusters outgrew the bar (~1280px with a signed-in viewer) the grid
// overflowed, the nav's flex row squeezed its nowrap links, and the trailing
// avatar cluster - later in DOM order, unshrinkable (fixed 28px image,
// white-space: nowrap) - painted on top of the last nav item, truncating
// "Benchmarks" to "Be". A test that only checked that the items render is
// what let it through; these pin the LAYOUT mechanism instead.

// cssRuleBody returns the body of the CSS rule whose selector is the given
// selector as a PRIMARY selector (not merely part of a comma-separated list).
// It finds the rule where the selector appears at the start of the rule
// (after whitespace/newline) or as the last item in a comma list, followed
// directly by " {". This avoids matching a combined rule like
// ".brand, .header-link, .site-header nav {" when we want the standalone
// ".site-header nav {" rule.
func cssRuleBody(t *testing.T, selector string) string {
	t.Helper()
	html := dashScript(t)
	search := selector + " {"
	from := 0
	for {
		idx := strings.Index(html[from:], search)
		if idx < 0 {
			t.Fatalf("no CSS rule found for selector %q", selector)
		}
		idx += from
		// Check if this selector is primary: look backwards from idx to the
		// start of the line or previous '}', and verify there's no comma
		// immediately before the selector (ignoring whitespace).
		lineStart := strings.LastIndex(html[:idx], "\n")
		if lineStart < 0 {
			lineStart = 0
		}
		before := strings.TrimSpace(html[lineStart:idx])
		if !strings.HasSuffix(before, ",") {
			// This selector is not preceded by a comma on its line - it's a
			// primary selector for this rule.
			rest := html[idx+len(selector):]
			end := strings.Index(rest, "}")
			if end < 0 {
				t.Fatalf("CSS rule for %q has no closing brace", selector)
			}
			return rest[:end]
		}
		// This occurrence is part of a comma list where our selector is not
		// the last item; continue searching.
		from = idx + 1
	}
}

// TestNavbarNavTrackCanShrink: the nav's grid track must be minmax(0, ...)
// so the track - and with min-width: 0 the nav item inside it - can shrink
// below the nav's content width and absorb the deficit when the bar is
// squeezed. A bare `auto` track is content-sized and cannot shrink, which is
// what let the bar overflow and the avatar cluster land on "Benchmarks".
func TestNavbarNavTrackCanShrink(t *testing.T) {
	body := cssRuleBody(t, ".site-header")
	if !strings.Contains(body, "minmax(0, max-content)") {
		t.Errorf(".site-header grid-template-columns must size the nav track with minmax(0, max-content) so it can shrink below the nav's content; got:%s", body)
	}
	if strings.Contains(body, "1fr auto 1fr") {
		t.Error(".site-header grid-template-columns must not use a bare auto middle track: it cannot shrink, so a squeezed bar overflows and the nav's trailing avatar cluster paints over the last nav item")
	}
}

// TestNavbarEllipsisBeforeOverlap: the nav must ellipsize its own items
// before anything can overlap. min-width: 0 lets the nav grid item follow
// its shrinkable track; overflow: hidden on the nav clips whatever cannot
// shrink INSIDE the nav's box (so nav content can never paint over the
// settings chip, version badge or Logout in the next track); overflow:
// hidden on each link zeroes the link's automatic flex minimum so it may
// shrink below its word width, and text-overflow: ellipsis truncates it
// visibly. This is the mechanism that must hold at every width between the
// 900px collapse and the widest screen.
func TestNavbarEllipsisBeforeOverlap(t *testing.T) {
	nav := cssRuleBody(t, ".site-header nav")
	for _, want := range []string{"min-width: 0", "overflow: hidden"} {
		if !strings.Contains(nav, want) {
			t.Errorf(".site-header nav must declare %q so the nav shrinks with its track and clips inside its own box; got:%s", want, nav)
		}
	}
	link := cssRuleBody(t, ".site-header nav a")
	for _, want := range []string{"white-space: nowrap", "overflow: hidden", "text-overflow: ellipsis"} {
		if !strings.Contains(link, want) {
			t.Errorf(".site-header nav a must declare %q so nav items truncate with an ellipsis before anything overlaps; got:%s", want, link)
		}
	}
}

// TestNavbarAvatarClusterStaysInFlow: the avatar cluster (#nav-user: avatar,
// flag, login, role) must be laid out by the nav's flex flow - flex: none so
// it never shrinks under anything - and must never be absolutely or fixed
// positioned over the nav. An out-of-flow avatar is the other way this bug
// family recurs: it escapes the flex line and lands on whatever nav item
// happens to be beneath it.
func TestNavbarAvatarClusterStaysInFlow(t *testing.T) {
	body := cssRuleBody(t, ".nav-user")
	if !strings.Contains(body, "flex: none") {
		t.Errorf(".nav-user must be flex: none so the identity cluster keeps its width while nav links ellipsize; got:%s", body)
	}
	if pos := firstPositionDeclaration(body); pos != "" {
		t.Errorf(".nav-user must not be positioned out of the flex flow (found position: %s); the avatar cluster occupies its own pixels only while it stays in flow", pos)
	}

	// No rule touching any part of the avatar/flag cluster may take it out
	// of flow, and none of the cluster's JS-built markup may either.
	html := dashScript(t)
	for _, sel := range []string{".nav-user", ".nav-avatar", "#nav-user", "#nav-country", ".country-flag", ".country-flag-empty", ".country-edit-btn"} {
		from := 0
		for {
			idx := strings.Index(html[from:], sel+" {")
			if idx < 0 {
				break
			}
			idx += from
			rest := html[idx:]
			end := strings.Index(rest, "}")
			if end < 0 {
				break
			}
			if pos := firstPositionDeclaration(rest[:end]); pos != "" {
				t.Errorf("rule for %s declares position: %s - the avatar/flag cluster must stay in the nav's flex flow at every width", sel, pos)
			}
			from = idx + 1
		}
	}

	// The avatar cluster must be a child of the nav (a flex sibling of the
	// links, after Benchmarks), not a floating element of the header.
	navStart := strings.Index(html, `<header class="site-header">`)
	navEnd := strings.Index(html[navStart:], "</nav>")
	if navStart < 0 || navEnd < 0 {
		t.Fatal("site header nav markup not found")
	}
	navMarkup := html[navStart : navStart+navEnd]
	userIdx := strings.Index(navMarkup, `<span id="nav-user"`)
	benchIdx := strings.Index(navMarkup, `>Benchmarks</a>`)
	if userIdx < 0 {
		t.Fatal("#nav-user must stay inside the nav so the flex flow lays it out")
	}
	if benchIdx < 0 || userIdx < benchIdx {
		t.Error("#nav-user must come after the Benchmarks link inside the nav (trailing flex sibling), so the links shrink and ellipsize before the identity cluster")
	}
}

// TestNavbarNarrowCollapseIntact: below 900px the bar stacks into one column
// and the nav wraps, which is the narrow-width behavior the shrink rules
// above must complement, not replace - at narrow widths the nav collapses
// into its wrapped chip pattern instead of overlapping.
func TestNavbarNarrowCollapseIntact(t *testing.T) {
	html := dashScript(t)
	// There are two @media (max-width: 900px) queries in the stylesheet.
	// The first (for .access-modal-card) appears earlier; the second is the
	// responsive header collapse. Find the SECOND one.
	first := strings.Index(html, "@media (max-width: 900px)")
	if first < 0 {
		t.Fatal("the 900px header collapse media query is missing")
	}
	second := strings.Index(html[first+1:], "@media (max-width: 900px)")
	if second < 0 {
		t.Fatal("the responsive header 900px media query (second occurrence) is missing")
	}
	mediaIdx := first + 1 + second
	window := html[mediaIdx : mediaIdx+700]
	for _, want := range []string{
		"grid-template-columns: 1fr",
		".site-header nav { flex-wrap: wrap",
	} {
		if !strings.Contains(window, want) {
			t.Errorf("the 900px header collapse must keep %q (nav collapses by wrapping, never by overlapping); got window:%s", want, window)
		}
	}
}

// firstPositionDeclaration returns the value of the first position
// declaration in a CSS rule body, or "" when the rule declares none.
func firstPositionDeclaration(body string) string {
	idx := strings.Index(body, "position:")
	if idx < 0 {
		return ""
	}
	val := strings.TrimSpace(body[idx+len("position:"):])
	if semi := strings.IndexAny(val, ";}"); semi >= 0 {
		val = val[:semi]
	}
	return val
}
