package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// fillPane paints every cell it is given with one rune, so a rendered frame
// shows exactly where each pane's content starts and ends. It records the
// width it was last laid out at, which is how the focus tests below see a
// reflow.
type fillPane struct {
	glyph rune
	width *int
}

func (f fillPane) Init() tea.Cmd                        { return nil }
func (f fillPane) Update(tea.Msg) (panes.Pane, tea.Cmd) { return f, nil }
func (f fillPane) Title() string                        { return string(f.glyph) }
func (f fillPane) View(width, height int) string {
	*f.width = width
	if width <= 0 || height <= 0 {
		return ""
	}
	line := strings.Repeat(string(f.glyph), width)
	lines := make([]string, height)
	for i := range lines {
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// fillGlyphs are runes neither the header nor the footer ever draws, so any
// occurrence in a frame is pane content.
var fillGlyphs = []rune{'α', 'β', 'γ', 'δ', 'ε'}

func modelWithFills() (model, []int) {
	m := newModel()
	widths := make([]int, paneCount)
	for i := range m.panes {
		m.panes[i] = fillPane{glyph: fillGlyphs[i], width: &widths[i]}
	}
	return m, widths
}

func isFillGlyph(r rune) bool {
	for _, g := range fillGlyphs {
		if r == g {
			return true
		}
	}
	return false
}

// assertPanesSeparated fails when two different panes' content touches on any
// line of the frame — the "$8.1009:21:00" defect from #23393, where the last
// cell of one pane read as the first character of its neighbour's.
func assertPanesSeparated(t *testing.T, view string) {
	t.Helper()
	for n, line := range strings.Split(view, "\n") {
		runes := []rune(line)
		for i := 1; i < len(runes); i++ {
			a, b := runes[i-1], runes[i]
			if a != b && isFillGlyph(a) && isFillGlyph(b) {
				t.Fatalf("line %d: pane content %q runs straight into %q with no separator:\n%s", n, a, b, line)
			}
		}
	}
}

// TestAdjacentPanesNeverTouch covers every layout the grid can draw: the
// populated 2x2 grid at each focus (the issue's 120x40 case, where two
// unfocused bottom panes used to abut), the short-wide two-column layout, the
// narrow single column, and zoom.
func TestAdjacentPanesNeverTouch(t *testing.T) {
	cases := []struct {
		name   string
		w, h   int
		focus  int
		zoomed bool
	}{
		{"2x2 agents focused", comfortableWidth, comfortableHeight, paneAgentsIndex, false},
		{"2x2 governor focused", comfortableWidth, comfortableHeight, paneGovernorIndex, false},
		{"2x2 tokens focused", comfortableWidth, comfortableHeight, paneTokensIndex, false},
		{"2x2 events focused", comfortableWidth, comfortableHeight, paneEventsIndex, false},
		{"2x2 runs focused", comfortableWidth, comfortableHeight, paneRunsIndex, false},
		{"2x2 odd size", 151, 41, paneGovernorIndex, false},
		{"two columns", comfortableWidth, comfortableHeight - 1, paneEventsIndex, false},
		{"two columns wrapping", comfortableWidth, minHeight, paneRunsIndex, false},
		{"single column", minWidth, minHeight, paneTokensIndex, false},
		{"zoomed", comfortableWidth, comfortableHeight, paneEventsIndex, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := modelWithFills()
			sized, _ := m.Update(tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			m = sized.(model)
			m.focus = tc.focus
			m.zoomed = tc.zoomed

			view := m.View()
			assertFrameFits(t, view, tc.w, tc.h)
			for i, line := range strings.Split(view, "\n") {
				if lw := lipgloss.Width(line); lw != tc.w {
					t.Fatalf("line %d is %d cells wide, want exactly %d:\n%q", i, lw, tc.w, line)
				}
			}
			assertPanesSeparated(t, view)
			for _, i := range m.visiblePaneIndexes(selectGridShape(tc.w, tc.h)) {
				if !strings.ContainsRune(view, fillGlyphs[i]) {
					t.Fatalf("visible pane %d drew nothing: its separator space came out of its content", i)
				}
			}
		})
	}
}

// TestFocusChangeKeepsPaneContentWidth pins that the separator is chrome both
// styles reserve equally: moving focus onto or off a pane must not change the
// width it lays out at, or every tab press would reflow the table columns.
func TestFocusChangeKeepsPaneContentWidth(t *testing.T) {
	m, widths := modelWithFills()
	sized, _ := m.Update(tea.WindowSizeMsg{Width: comfortableWidth, Height: comfortableHeight})
	m = sized.(model)

	m.View()
	unfocused := append([]int(nil), widths...)
	for i := range paneCount {
		m.focus = i
		m.View()
		if widths[i] != unfocused[i] {
			t.Fatalf("pane %d lays out at %d cells focused but %d unfocused", i, widths[i], unfocused[i])
		}
	}
}

// TestTokensCostDoesNotRunIntoEvents is the issue's reproduction with the real
// panes: populated Tokens and Events side by side in the 120x40 grid with
// Agents focused. The cost must be followed by a gap, not by the next pane's
// timestamp, and the totals row must still be on screen.
func TestTokensCostDoesNotRunIntoEvents(t *testing.T) {
	sized, _ := newModel().Update(tea.WindowSizeMsg{Width: comfortableWidth, Height: comfortableHeight})
	m := sized.(model)
	m, _ = m.broadcast(panes.TokensMsg{
		Agents: []panes.TokenRow{{
			Agent:       "reviewer",
			TokenCounts: panes.TokenCounts{Input: 1_400_000, Output: 186_000, CostUSD: 8.10, CostKnown: true},
		}},
		Total: panes.TokenCounts{Input: 1_400_000, Output: 186_000, CostUSD: 8.10, CostKnown: true},
	})
	m, _ = m.broadcast(panes.EventsMsg{Events: []client.Event{
		{Timestamp: "2026-12-12T09:21:00Z", Action: "eval", Agent: "reviewer"},
		{Timestamp: "2026-12-12T09:28:00Z", Action: "kick", Agent: "reviewer"},
	}})

	view := m.View()
	assertFrameFits(t, view, comfortableWidth, comfortableHeight)
	sawTotal := false
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "total") && strings.Contains(line, "$8.10") {
			sawTotal = true
		}
		for _, cell := range []string{"$8.10", "COST"} {
			idx := strings.Index(line, cell)
			if idx < 0 || idx+len(cell) == len(line) {
				continue
			}
			if next := []rune(line[idx+len(cell):])[0]; next != ' ' {
				t.Fatalf("%q is followed by %q, not a gap:\n%s", cell, next, line)
			}
		}
	}
	if !sawTotal {
		t.Fatalf("the Tokens totals row is missing from the 120x40 grid:\n%s", view)
	}
}
