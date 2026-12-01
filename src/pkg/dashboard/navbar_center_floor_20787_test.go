package dashboard

import (
	"strings"
	"testing"
)

// TestNavbarCenterChipsKeepTheirTrack guards #20787: .oc-topbar-center is a
// size container, so its chips never set the middle grid track's minimum. A
// long project name took the whole track and the fleet breaker chip was
// clipped to "ning" next to the level chip. The track's floor is the chip
// group's width (published by topbar-strip.js), the chips never shrink, and
// the right cluster keeps its width at every desktop width so it cannot
// spill over the center either.
func TestNavbarCenterChipsKeepTheirTrack(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"--topbar-grid-columns: auto minmax(var(--topbar-center-min, 0px), 1fr) auto;",
		"#fleet-breaker-wrap { display: inline-flex; flex: 0 0 auto;",
		".oc-topbar-center .nav-chip { flex-shrink: 0; white-space: nowrap; }",
		"@media (min-width: 769px) {\n      .oc-topbar-right { min-width: max-content; }",
		"bar.style.setProperty('--topbar-center-min', topbarCenterMin(wrap))",
		"new ResizeObserver(reserve).observe(wrap);",
		"initTopbarCenterFloor();",
		// The floor is the chip's width only; up-next's gap and padding can
		// still overflow the group, so centering must be safe or the breaker
		// loses its left edge.
		".oc-topbar-center { justify-content: safe center; }",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("navbar #20787 center floor missing %q", want)
		}
	}
	if strings.Contains(html, "@media (min-width: 769px) and (max-width: 1400px) {\n      .oc-topbar-right") {
		t.Fatal("right cluster min-width guard must not stop at 1400px: a long project name squeezes it at wider desktops too")
	}
	// Every grid template that shows the center group must keep the floor.
	if strings.Contains(html, "--topbar-grid-columns: auto minmax(0, 1fr) auto;\n        --nav-chip-h") {
		t.Fatal("landscape coarse-pointer top bar shows the center group and must keep the --topbar-center-min floor")
	}
}
