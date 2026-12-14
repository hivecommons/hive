package panes

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
)

var governorObservedAt = time.Date(2026, 8, 29, 22, 5, 0, 0, time.UTC)

func populatedGovernorMsg() GovernorMsg {
	return GovernorMsg{
		Status: client.GovernorStatus{
			GovernorState: client.GovernorState{
				Active:           true,
				Mode:             "busy",
				Issues:           5,
				PRs:              2,
				NextKick:         "8/29 3:09 PM PDT",
				NextKickAt:       "2026-08-29T22:09:00Z",
				NextAgents:       []string{"scanner", "quality"},
				SuppressedLanes:  []string{"outreach"},
				LanePauseReasons: map[string]string{"outreach": "budget_exhausted"},
			},
			ACMMLevel:           4,
			ACMMLevelConfigured: true,
		},
		EvalInterval: 5 * time.Minute,
		ObservedAt:   governorObservedAt,
	}
}

func TestGovernorRendersPopulatedStatus(t *testing.T) {
	next, cmd := NewGovernor().Update(populatedGovernorMsg())
	if cmd != nil {
		t.Fatal("GovernorMsg produced a command")
	}
	view := next.View(48, 12)
	for _, want := range []string{
		"mode     BUSY",
		"queue    7 actionable",
		"next eval in 4m",
		"next     scanner, quality",
		"held     outreach (out of budget)",
		"interval 5m",
		"acmm     L4",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("populated view missing %q:\n%s", want, view)
		}
	}
}

func TestGovernorStopsWaitingAfterZeroValueStatus(t *testing.T) {
	if view := NewGovernor().View(40, 10); !strings.Contains(view, placeholder) {
		t.Fatalf("pre-poll view missing %q:\n%s", placeholder, view)
	}

	next, _ := NewGovernor().Update(GovernorMsg{})
	view := next.View(40, 10)
	if strings.Contains(view, placeholder) {
		t.Fatalf("successful zero-value status still renders %q:\n%s", placeholder, view)
	}
	if strings.Contains(view, "L1") {
		t.Fatalf("an unconfigured ACMM level rendered as an explicit L1:\n%s", view)
	}
}

func TestGovernorScheduleRequiresNextKickAndInterval(t *testing.T) {
	for _, tc := range []struct {
		name     string
		msg      GovernorMsg
		wantNext string
		wantInt  string
	}{
		{
			name: "not scheduled",
			msg: GovernorMsg{Status: client.GovernorStatus{GovernorState: client.GovernorState{
				Active: true, Mode: "idle",
			}}},
			wantNext: "next eval —",
			wantInt:  "interval —",
		},
		{
			name: "cadence without live schedule",
			msg: GovernorMsg{
				Status: client.GovernorStatus{GovernorState: client.GovernorState{
					Active: true, Mode: "quiet",
				}},
				EvalInterval: 90 * time.Second,
			},
			wantNext: "next eval —",
			wantInt:  "interval 1m30s",
		},
		{
			// A hive older than nextKickAt sends only the display string,
			// which cannot be parsed, so the pane states the bound instead of
			// claiming the interval is the time left.
			name: "older hive without nextKickAt",
			msg: GovernorMsg{
				Status: client.GovernorStatus{GovernorState: client.GovernorState{
					Active: true, Mode: "busy", NextKick: "8/29 3:09 PM PDT",
				}},
				EvalInterval: 5 * time.Minute,
			},
			wantNext: "next eval within 5m",
			wantInt:  "interval 5m",
		},
		{
			name: "nextKickAt counts down without the interval",
			msg: GovernorMsg{
				Status: client.GovernorStatus{GovernorState: client.GovernorState{
					Active: true, Mode: "busy", NextKickAt: "2026-08-29T22:05:40Z",
				}},
				ObservedAt: governorObservedAt,
			},
			wantNext: "next eval in 40s",
			wantInt:  "interval —",
		},
		{
			name: "overdue evaluation is delayed",
			msg: GovernorMsg{
				Status: client.GovernorStatus{GovernorState: client.GovernorState{
					Active: true, Mode: "busy", NextKickAt: "2026-08-29T21:52:00Z",
				}},
				EvalInterval: 5 * time.Minute,
				ObservedAt:   governorObservedAt,
			},
			wantNext: "next eval delayed 13m",
			wantInt:  "interval 5m",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, _ := NewGovernor().Update(tc.msg)
			view := next.View(48, 12)
			for _, want := range []string{tc.wantNext, tc.wantInt} {
				if !strings.Contains(view, want) {
					t.Errorf("view missing %q:\n%s", want, view)
				}
			}
		})
	}
}

func TestGovernorIgnoresForeignMessagesAndKeys(t *testing.T) {
	loaded, _ := NewGovernor().Update(populatedGovernorMsg())
	before := loaded.View(48, 12)

	type otherPaneMsg struct{ Data string }
	for _, msg := range []tea.Msg{
		otherPaneMsg{Data: "not for you"},
		tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")},
	} {
		after, cmd := loaded.Update(msg)
		if cmd != nil {
			t.Errorf("%T produced a command", msg)
		}
		if got := after.View(48, 12); got != before {
			t.Errorf("%T changed the pane:\nbefore:\n%s\nafter:\n%s", msg, before, got)
		}
	}
}

func TestGovernorViewFillsItsBoxExactly(t *testing.T) {
	loaded, _ := NewGovernor().Update(populatedGovernorMsg())
	for _, dims := range [][2]int{{48, 12}, {20, 8}, {80, 20}} {
		w, h := dims[0], dims[1]
		view := loaded.View(w, h)
		if lines := strings.Count(view, "\n") + 1; lines != h {
			t.Errorf("View(%d,%d) rendered %d lines, want exactly %d", w, h, lines, h)
		}
		if got := visibleWidth(view); got != w {
			t.Errorf("View(%d,%d) widest line is %d cells, want exactly %d", w, h, got, w)
		}
	}
	for _, dims := range [][2]int{{0, 5}, {5, 0}, {-1, -1}} {
		if got := loaded.View(dims[0], dims[1]); got != "" {
			t.Errorf("View(%d,%d) = %q, want empty", dims[0], dims[1], got)
		}
	}
}

func TestFormatGovernorDuration(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{0, "—"},
		{-time.Second, "—"},
		{500 * time.Millisecond, "<1s"},
		{45 * time.Second, "45s"},
		{5 * time.Minute, "5m"},
		{90 * time.Second, "1m30s"},
		{2 * time.Hour, "2h"},
	} {
		if got := formatGovernorDuration(tc.in); got != tc.want {
			t.Errorf("formatGovernorDuration(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestGovernorCountdown(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{
		{45 * time.Second, "in 45s"},
		{4*time.Minute + 12*time.Second, "in 4m"},
		{4*time.Minute + 40*time.Second, "in 5m"},
		{time.Hour, "in 1h"},
		{time.Hour + 29*time.Minute + 40*time.Second, "in 1h 30m"},
		{0, "due now"},
		{-59 * time.Second, "due now"},
		{-90 * time.Second, "delayed 1m"},
		{-2 * time.Hour, "delayed 2h"},
		{-(2*time.Hour + 5*time.Minute), "delayed 2h 5m"},
	} {
		if got := governorCountdown(tc.in); got != tc.want {
			t.Errorf("governorCountdown(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestGovernorHeldLanesNameTheReason(t *testing.T) {
	msg := populatedGovernorMsg()
	msg.Status.SuppressedLanes = []string{"outreach", "triage", "docs"}
	msg.Status.LanePauseReasons = map[string]string{
		"outreach": "budget_exhausted",
		"triage":   "owner hold",
	}
	next, _ := NewGovernor().Update(msg)
	want := "held     outreach (out of budget), triage (owner hold), docs"
	if view := next.View(80, 12); !strings.Contains(view, want) {
		t.Errorf("view missing %q:\n%s", want, view)
	}
}

// TestGovernorClipsLongRowsInsteadOfWrapping pins that a long agent list
// cannot push the rows below it out of the pane: contentView wraps overlong
// lines, so every row has to arrive already clipped.
func TestGovernorClipsLongRowsInsteadOfWrapping(t *testing.T) {
	msg := populatedGovernorMsg()
	msg.Status.NextAgents = []string{"scanner", "quality", "reviewer", "architect", "outreach", "ci-maintainer"}
	next, _ := NewGovernor().Update(msg)
	view := next.View(40, 12)
	for _, want := range []string{"next     scanner, quality, reviewer, ar…", "acmm     L4"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
}
