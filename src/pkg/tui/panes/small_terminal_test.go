package panes_test

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// The smallest supported terminal. Overlays are centred inside it, so a box
// wider or taller than this is clipped by the terminal.
const smallW, smallH = 60, 20

func requireFits(t *testing.T, out string, w, h int) {
	t.Helper()
	for i, line := range strings.Split(out, "\n") {
		if got := lipgloss.Width(line); got > w {
			t.Errorf("line %d is %d cells wide, terminal is %d: %q", i, got, w, line)
		}
	}
	if got := lipgloss.Height(out); got > h {
		t.Errorf("overlay is %d lines tall, terminal is %d", got, h)
	}
}

func TestHelpFitsSmallTerminal(t *testing.T) {
	out := panes.HelpSized(smallW, smallH)
	requireFits(t, out, smallW, smallH)
	if !strings.Contains(out, "Keybindings") {
		t.Errorf("heading missing:\n%s", out)
	}
	if !strings.Contains(out, "press any key to dismiss") {
		t.Errorf("dismiss hint missing:\n%s", out)
	}
}

func TestHelpSizedLargeTerminalIsUnchanged(t *testing.T) {
	if got, want := panes.HelpSized(120, 40), panes.Help(); got != want {
		t.Errorf("120x40 help differs from the natural render:\n%s\nwant:\n%s", got, want)
	}
}

func manyPacks(n int) client.ACMMStatus {
	st := client.ACMMStatus{Level: 1}
	for i := 1; i <= n; i++ {
		st.Packs = append(st.Packs, client.Pack{
			Level: i, Name: "Level name", AgentCount: i, Current: i == 1,
			Description: "A fairly long description that has to wrap inside a narrow overlay box.",
			Governor:    client.PackGovernor{Modes: "supervised", MergePolicy: "lgtm"},
		})
	}
	return st
}

func TestACMMListFitsSmallTerminalAndKeepsSelection(t *testing.T) {
	const n = 6
	o := panes.NewACMMOverlay().SetStatus(manyPacks(n))
	for sel := 0; sel < n; sel++ {
		out := o.ViewSized(smallW, smallH)
		requireFits(t, out, smallW, smallH)
		if !strings.Contains(out, "ACMM level") {
			t.Errorf("selected %d: heading missing:\n%s", sel, out)
		}
		if !strings.Contains(out, "▸ L") || !strings.Contains(out, "▸ L"+string(rune('1'+sel))) {
			t.Errorf("selected %d: cursor row not visible:\n%s", sel, out)
		}
		o = o.Move(1)
	}
}

func TestACMMLargeTerminalIsUnchanged(t *testing.T) {
	o := panes.NewACMMOverlay().SetStatus(manyPacks(3))
	if got, want := o.ViewSized(120, 40), o.View(120); got != want {
		t.Errorf("120x40 ACMM differs from the natural render")
	}
}
