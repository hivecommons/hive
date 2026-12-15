package panes

import (
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/theme"
)

// Binding is one row of the help overlay's key table.
type Binding struct {
	// Keys is the binding as an operator types it ("tab / shift+tab").
	Keys string
	// Action is what the binding does, from the design doc's table.
	Action string
	// Scope is where the binding applies — "global", or the pane that must be
	// focused for it to do anything.
	Scope string
	// Available reports whether pressing Keys does something TODAY.
	//
	// The design doc's §4 table is a ROADMAP: some of its rows belong to tasks
	// that have not landed. app.go's footerText already refuses to advertise
	// those ("showing them now would advertise actions that silently do
	// nothing"), and the same rule matters more here, because help is exactly
	// where an operator goes to find out what they can do. So the overlay shows
	// the whole table — the roadmap is useful — but says plainly which half is
	// live.
	//
	// A task that wires its key flips this flag, which the golden test then
	// forces it to notice.
	Available bool
}

// HelpBindings is the keybinding table from src/docs/design/tui.md §4, in the
// design doc's own order, with each row flagged for whether it works yet.
//
// Transcribed rather than derived: there is no runtime registry of bindings to
// read (app.go's Update switches on key strings directly), so this is a second
// copy of the same facts and the golden test is what keeps it honest.
func HelpBindings() []Binding {
	return []Binding{
		{Keys: "tab / shift+tab", Action: "Cycle pane focus forward / backward", Scope: "global", Available: true},
		{Keys: "z / enter", Action: "Zoom the focused pane; z or esc restores the grid", Scope: "global", Available: true},
		{Keys: "?", Action: "Toggle this help overlay", Scope: "global", Available: true},
		{Keys: "q / ctrl+c", Action: "Quit", Scope: "global", Available: true},
		{Keys: "j / k, ↓ / ↑", Action: "Move the selection within the focused pane", Scope: "list panes", Available: true},
		{Keys: "p", Action: "Pause or resume the selected agent", Scope: "Agents pane", Available: true},
		{Keys: "m", Action: "Open the model picker for the selected agent", Scope: "Agents pane", Available: true},
		{Keys: "K", Action: "Kick the selected agent now", Scope: "Agents pane", Available: true},
		// Read-only (hivecommons/hive#23376): live output and kick history.
		{Keys: "i", Action: "Inspect the selected agent's output and kicks", Scope: "Agents pane", Available: true},
		// hivecommons/hive#23375: every write behind it is confirmed first.
		{Keys: "c", Action: "Restart, tune, switch or pin the selected agent", Scope: "Agents pane", Available: true},
		{Keys: "r", Action: "Focus the Runs pane", Scope: "global", Available: true},
		{Keys: "A", Action: "Open the ACMM level overlay", Scope: "global", Available: true},
		// "(local)" was dropped from the scope when #5644 landed: `a` now
		// reaches remote and containerized hives through the dashboard's
		// terminal proxy, with local tmux kept as the co-located fast path.
		{Keys: "a", Action: "Attach agent / approve run", Scope: "Agents/Runs", Available: true},
		{Keys: "x", Action: "Reject selected run", Scope: "Runs pane", Available: true},
		// Global like `A`, and for a stronger reason: the hives list is the set
		// of hives this MACHINE lends a CLI to, not a property of the hive the
		// rest of the frame describes.
		{Keys: "H", Action: "Open the Hives overlay (switch, add, remove, rename)", Scope: "global", Available: true},
		// Global for the same reason as `A`: the roster belongs to the hive,
		// not to a focused pane. Read-only (hivecommons/hive#23382).
		{Keys: "C", Action: "Open the Contributors roster (r refresh, esc close)", Scope: "global", Available: true},
		{Keys: "S", Action: "List Inception sessions and attach to one", Scope: "global", Available: true},
		{Keys: "F", Action: "Open fleet controls (breaker, Drain mode, boost)", Scope: "global", Available: true},
		{Keys: "D", Action: "Open the approvals inbox (approve or deny)", Scope: "global", Available: true},
		{Keys: "Q", Action: "Open the read-only review queue (r refresh)", Scope: "global", Available: true},
	}
}

var (
	// The overlay is drawn with a THICK border for the same reason the focused
	// pane is (see app.go): test and CI terminals render through termenv's
	// Ascii profile with colours stripped, so a colour-only distinction would
	// be invisible in exactly the environment the golden file pins. The border
	// weight survives every profile.
	helpBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.ThickBorder()).
			BorderForeground(theme.BorderFocus).
			Padding(0, 1)
	helpTitleStyle   = lipgloss.NewStyle().Bold(true)
	helpSectionStyle = lipgloss.NewStyle().Bold(true)
	helpFootStyle    = lipgloss.NewStyle().Faint(true)
	helpKeyStyle     = lipgloss.NewStyle().Bold(true)
)

// helpUnavailableHeading introduces the roadmap half of the table. It names the
// reason rather than just the state, so the rows below read as "coming", not as
// "broken".
const helpUnavailableHeading = "Not wired up yet — listed because the design reserves them"

// helpDismiss tells the operator how to get out. A modal that does not say how
// to close it is the same trap as a full-screen program that does not say how
// to quit, which is why app.go's splash names `q`.
const helpDismiss = "press any key to dismiss"

// Help renders the help overlay's box: the keybinding table, bordered and
// sized to its own content.
//
// It returns the BOX only, not a positioned frame. Placing it — centring it
// over the grid — is the app's job, the same division pane.go already draws
// between a pane's content and the chrome around it. That keeps this function
// independent of the terminal size, which in turn is what lets the golden test
// pin it without a running program.
func Help() string { return HelpSized(0, 0) }

// HelpSized is Help constrained to a width x height terminal (either <= 0 means
// unconstrained). Rows wider than the box are truncated, the blank spacer lines
// are dropped when the table is too tall, and if it still does not fit the
// remaining rows are cut with a "+N more" line. The border, title and dismiss
// hint always stay visible.
func HelpSized(width, height int) string {
	bindings := HelpBindings()

	// Column widths are measured from the data rather than hardcoded, so a
	// task adding a binding cannot silently misalign the table. lipgloss.Width
	// is used instead of len: the arrow keys in the table are multi-byte, and
	// byte length would over-pad their column.
	keyW, actionW := 0, 0
	for _, b := range bindings {
		keyW = max(keyW, lipgloss.Width(b.Keys))
		actionW = max(actionW, lipgloss.Width(b.Action))
	}

	row := func(b Binding) string {
		return helpKeyStyle.Width(keyW).Render(b.Keys) + "  " +
			lipgloss.NewStyle().Width(actionW).Render(b.Action) + "  " +
			b.Scope
	}

	// Anything that must fit a terminal is laid out line by line so the height
	// can be trimmed. A natural-size render (width/height <= 0) is unchanged.
	innerW, innerH := 0, 0
	if width > 0 {
		innerW = max(1, width-4) // border (2) + horizontal padding (2)
	}
	if height > 0 {
		innerH = max(1, height-2) // border (2)
	}
	if innerH > 0 {
		// Count what the natural layout would take; if it fits, fall through.
		natural := 4 // title, blank, blank, footer
		for _, b := range bindings {
			if b.Available {
				natural++
			}
		}
		if un := unavailableBindings(bindings); len(un) > 0 {
			natural += 2 + len(un)
		}
		if natural > innerH {
			return helpCompact(bindings, row, innerW, innerH)
		}
	}

	var body strings.Builder
	body.WriteString(helpTitleStyle.Render("Keybindings"))
	body.WriteString("\n\n")
	for _, b := range bindings {
		if b.Available {
			body.WriteString(row(b) + "\n")
		}
	}
	// The roadmap section is drawn only when it has rows. T19 wired `A`, the
	// last unavailable binding in the design doc's §4 table, so today it has
	// none — and a heading reading "Not wired up yet" above nothing at all
	// would say the opposite of the truth it was written to tell. The section
	// is kept rather than deleted because the table is a transcription of a
	// design doc that can gain rows again.
	if unavailable := unavailableBindings(bindings); len(unavailable) > 0 {
		body.WriteString("\n")
		body.WriteString(helpSectionStyle.Render(helpUnavailableHeading))
		body.WriteString("\n")
		for _, b := range unavailable {
			body.WriteString(row(b) + "\n")
		}
	}
	body.WriteString("\n")
	body.WriteString(helpFootStyle.Render(helpDismiss))

	if innerW > 0 {
		return helpBoxStyle.Render(clampLines(body.String(), innerW))
	}
	return helpBoxStyle.Render(body.String())
}

// helpCompact lays the table out for a terminal too short for the natural
// layout: no spacer lines, rows truncated to innerW, and a "+N more" line
// replacing whatever rows do not fit in innerH lines.
func helpCompact(bindings []Binding, row func(Binding) string, innerW, innerH int) string {
	var rows []string
	for _, b := range bindings {
		rows = append(rows, row(b))
	}
	lines := []string{helpTitleStyle.Render("Keybindings")}
	room := innerH - 2 // title and dismiss hint
	if room < len(rows) {
		keep := max(0, room-1)
		more := len(rows) - keep
		rows = append(rows[:keep:keep], helpFootStyle.Render("+"+itoa(more)+" more"))
	}
	lines = append(lines, rows...)
	lines = append(lines, helpFootStyle.Render(helpDismiss))
	return helpBoxStyle.Render(clampLines(strings.Join(lines, "\n"), innerW))
}

// clampLines truncates every line of s to at most w cells.
func clampLines(s string, w int) string {
	if w <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if lipgloss.Width(l) > w {
			lines[i] = lipgloss.NewStyle().MaxWidth(w).Render(l)
		}
	}
	return strings.Join(lines, "\n")
}

func itoa(n int) string { return strconv.Itoa(n) }

// unavailableBindings returns the rows whose keys are not wired yet.
func unavailableBindings(bindings []Binding) []Binding {
	var out []Binding
	for _, b := range bindings {
		if !b.Available {
			out = append(out, b)
		}
	}
	return out
}
