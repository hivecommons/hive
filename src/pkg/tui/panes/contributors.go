package panes

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/theme"
)

// ContributorsOverlay is the `C` overlay: a read-only view of the contributor
// roster from GET /api/contributors, with the connected contributors first.
//
// Like ACMMOverlay it is a VALUE type and NOT a Pane. The roster is a property
// of the hive rather than of a selected agent, so it opens from anywhere and
// takes its keys from app.go's modal branch. It has no write actions: trust,
// revoke and requeue stay on the web dashboard.
//
// Three states are kept apart, because an operator reads them differently:
// still loading, a read that failed, and a successful read of an empty
// roster. A refresh that fails after a good read keeps the last roster on
// screen under the error, so a transient failure does not blank the list.
type ContributorsOverlay struct {
	loading bool
	loaded  bool
	err     string

	rows []client.Contributor
	pool *client.ContributorPool

	// dupLogins marks logins held by more than one entry. Such rows carry
	// their contributor ID so two entries never read as one.
	dupLogins map[string]bool

	// selected indexes rows. It is a position, and is re-anchored to the same
	// contributor ID across refreshes so the cursor does not jump.
	selected int
}

// NewContributorsOverlay returns the overlay in its loading state. The app
// opens it and issues the roster read in the same Update.
func NewContributorsOverlay() ContributorsOverlay {
	return ContributorsOverlay{loading: true}
}

// Loading reports whether a roster read is outstanding.
func (o ContributorsOverlay) Loading() bool { return o.loading }

// Loaded reports whether at least one roster read has succeeded.
func (o ContributorsOverlay) Loaded() bool { return o.loaded }

// Err returns the last read's error message, or "" after a successful read.
func (o ContributorsOverlay) Err() string { return o.err }

// Rows returns the roster in display order.
func (o ContributorsOverlay) Rows() []client.Contributor { return o.rows }

// BeginRefresh marks a new read as outstanding. The current roster stays on
// screen until the answer arrives.
func (o ContributorsOverlay) BeginRefresh() ContributorsOverlay {
	o.loading = true
	return o
}

// SetRoster records a successful read.
func (o ContributorsOverlay) SetRoster(roster client.ContributorRoster) ContributorsOverlay {
	prevID := ""
	if c, ok := o.Selected(); ok {
		prevID = c.ContributorID
	}
	o.loading = false
	o.loaded = true
	o.err = ""
	o.pool = roster.Pool
	o.rows = orderContributors(roster.Contributors)
	o.dupLogins = duplicateLogins(o.rows)
	o.selected = 0
	for i, c := range o.rows {
		if prevID != "" && c.ContributorID == prevID {
			o.selected = i
			break
		}
	}
	return o
}

// SetError records a failed read. A roster from an earlier successful read is
// kept and shown under the error.
func (o ContributorsOverlay) SetError(err error) ContributorsOverlay {
	o.loading = false
	if client.IsForbidden(err) {
		o.err = "Contributors unavailable: access denied"
	} else {
		o.err = fmt.Sprintf("Contributors unavailable: %v", err)
	}
	return o
}

// Move steps the cursor by delta, clamped to the list.
func (o ContributorsOverlay) Move(delta int) ContributorsOverlay {
	if len(o.rows) == 0 {
		o.selected = 0
		return o
	}
	o.selected = min(max(o.selected+delta, 0), len(o.rows)-1)
	return o
}

// Selected returns the contributor under the cursor.
func (o ContributorsOverlay) Selected() (client.Contributor, bool) {
	if o.selected < 0 || o.selected >= len(o.rows) {
		return client.Contributor{}, false
	}
	return o.rows[o.selected], true
}

// orderContributors puts working and online contributors first and revoked
// ones last, as the web roster does, keeping server order otherwise. It copies
// so the caller's slice is untouched, and it never merges entries.
func orderContributors(in []client.Contributor) []client.Contributor {
	out := append([]client.Contributor(nil), in...)
	rank := func(c client.Contributor) int {
		switch {
		case c.TrustTier == "revoked":
			return 3
		case c.Active:
			return 0
		case c.Online:
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	return out
}

func duplicateLogins(rows []client.Contributor) map[string]bool {
	count := map[string]int{}
	for _, c := range rows {
		count[strings.ToLower(c.GitHubUsername)]++
	}
	dup := map[string]bool{}
	for login, n := range count {
		if n > 1 {
			dup[login] = true
		}
	}
	return dup
}

// contributorStatus words a contributor's connection state. Active means a
// relay is connected and working; online means a heartbeat inside the
// presence window.
func contributorStatus(c client.Contributor) string {
	switch {
	case c.Active:
		return "active"
	case c.Online:
		return "online"
	default:
		return "offline"
	}
}

var (
	contribBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.ThickBorder()).
			BorderForeground(theme.BorderFocus).
			Padding(0, 1)
	contribTitleStyle  = lipgloss.NewStyle().Bold(true)
	contribErrorStyle  = lipgloss.NewStyle().Bold(true)
	contribNoteStyle   = lipgloss.NewStyle().Faint(true)
	contribCursorStyle = lipgloss.NewStyle().Bold(true)
)

const contributorsFooter = "j/k move  r refresh  esc close"

// View renders the overlay's box sized to the terminal it is given. Placing
// it over the frame is the app's job.
func (o ContributorsOverlay) View(width, height int) string {
	contentWidth := min(84, max(1, width-6))

	var body strings.Builder
	body.WriteString(contribTitleStyle.Render("Contributors"))
	body.WriteString("\n")
	body.WriteString(contribNoteStyle.Render(truncateEnd(o.subtitle(), contentWidth)))
	body.WriteString("\n\n")
	body.WriteString(o.body(contentWidth, height))
	body.WriteString("\n\n")
	body.WriteString(contribNoteStyle.Render(contributorsFooter))
	return contribBoxStyle.Width(contentWidth).Render(body.String())
}

func (o ContributorsOverlay) subtitle() string {
	if !o.loaded {
		return "registered -"
	}
	online, active := 0, 0
	for _, c := range o.rows {
		if c.Online {
			online++
		}
		if c.Active {
			active++
		}
	}
	s := fmt.Sprintf("%d registered, %d online, %d active", len(o.rows), online, active)
	if o.pool != nil && o.pool.PresenceWindow != "" {
		s += " (presence window " + o.pool.PresenceWindow + ")"
	}
	if o.loading {
		s += ", refreshing…"
	}
	return s
}

func (o ContributorsOverlay) body(width, height int) string {
	var out strings.Builder
	if o.err != "" {
		out.WriteString(contribErrorStyle.Render(truncateEnd(o.err, width)))
		if !o.loaded {
			return out.String()
		}
		out.WriteString("\n" + contribNoteStyle.Render("Showing the last roster read."))
		out.WriteString("\n\n")
	}
	switch {
	case !o.loaded:
		out.WriteString("Loading contributors…")
		return out.String()
	case len(o.rows) == 0:
		out.WriteString("No contributors registered on this hive.")
		return out.String()
	}

	// The box carries a title, subtitle, footer, detail block, border and
	// blank separators; what is left of the terminal is the list window.
	reserved := 18
	if o.err != "" {
		reserved += 3
	}
	visible := max(3, height-reserved)
	start, end := listWindow(o.selected, len(o.rows), visible)
	for i := start; i < end; i++ {
		out.WriteString(o.row(i, width) + "\n")
	}
	out.WriteString(contribNoteStyle.Render(fmt.Sprintf("%d of %d", o.selected+1, len(o.rows))))
	out.WriteString("\n\n")
	out.WriteString(o.detail(width))
	return out.String()
}

func listWindow(selected, total, visible int) (int, int) {
	if total <= visible {
		return 0, total
	}
	start := min(max(selected-visible/2, 0), total-visible)
	return start, start + visible
}

// row is one roster line: cursor, status, login, tier and current task,
// clipped to width before it is styled so escape codes are never cut.
func (o ContributorsOverlay) row(i, width int) string {
	c := o.rows[i]
	cursor := "  "
	if i == o.selected {
		cursor = "▸ "
	}
	login := "@" + c.GitHubUsername
	if c.GitHubUsername == "" {
		login = "(no login)"
	}
	if o.dupLogins[strings.ToLower(c.GitHubUsername)] {
		login += " [" + c.ContributorID + "]"
	}
	tier := c.TrustTier
	if tier == "" {
		tier = "-"
	}
	line := truncateEnd(cursor+fmt.Sprintf("%-7s  %-24s  %-11s  %s",
		contributorStatus(c), login, tier, taskSummary(c)), width)
	if i == o.selected {
		return contribCursorStyle.Render(line)
	}
	return line
}

func taskSummary(c client.Contributor) string {
	t := c.CurrentTask
	if t == nil && len(c.ActiveTasks) > 0 {
		t = &c.ActiveTasks[0]
	}
	if t == nil {
		return "-"
	}
	s := formatContributorTask(*t)
	if n := len(c.ActiveTasks); n > 1 {
		s += fmt.Sprintf(" (+%d)", n-1)
	}
	return s
}

func formatContributorTask(t client.ContributorTask) string {
	ref := t.Repo
	if t.Number > 0 {
		ref = fmt.Sprintf("%s#%d", t.Repo, t.Number)
	}
	if ref == "" {
		ref = t.TaskID
	}
	if t.Title != "" {
		return ref + " " + t.Title
	}
	return ref
}

// detail describes the selected contributor in full.
func (o ContributorsOverlay) detail(width int) string {
	c, ok := o.Selected()
	if !ok {
		return ""
	}
	dash := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	cli := c.CLIBackend
	if cli != "" && c.Model != "" {
		cli += " · " + c.Model
	}
	sessions := "-"
	if c.Sessions > 0 {
		sessions = fmt.Sprintf("%d", c.Sessions)
	}
	tasks := "-"
	if len(c.ActiveTasks) > 0 {
		parts := make([]string, 0, len(c.ActiveTasks))
		for _, t := range c.ActiveTasks {
			parts = append(parts, formatContributorTask(t))
		}
		tasks = strings.Join(parts, "; ")
	} else if c.CurrentTask != nil {
		tasks = formatContributorTask(*c.CurrentTask)
	}
	rows := [][2]string{
		{"id", dash(c.ContributorID)},
		{"cli", dash(cli)},
		{"role", dash(c.PreferredRole)},
		{"sessions", sessions},
		{"tasks", tasks},
		{"done", fmt.Sprintf("%d completed, %d failed", c.TasksCompleted, c.TasksFailed)},
		{"last seen", dash(c.LastActive)},
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		lines = append(lines, truncateEnd(fmt.Sprintf("%-9s %s", r[0], r[1]), width))
	}
	return strings.Join(lines, "\n")
}
