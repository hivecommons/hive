package panes

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
)

// ContributorsMsg is the result of one GET /api/contributors read. Exactly one
// of Contributors and Err is meaningful: a failed read carries Err and leaves
// the roster as it was, so an outage can never be drawn as an empty roster.
type ContributorsMsg struct {
	Contributors []client.Contributor
	Err          error
	ObservedAt   time.Time
}

// Contributors is the read-only roster overlay (hivecommons/hive#23382). It
// shows the same list the web dashboard's contributor roster reads, with
// keyboard selection; it offers no actions.
//
// Rows are identified by contributor_id. Selection follows that id across
// refreshes, so a row reordering or a second registration under the same
// GitHub login cannot move the cursor onto a different contributor.
type Contributors struct {
	rows       []client.Contributor
	selected   int
	loaded     bool
	err        error
	refreshing bool
	observedAt time.Time
}

// NewContributors returns the overlay before any read has completed.
func NewContributors() Contributors { return Contributors{} }

// Refreshing marks a read as in flight so the overlay can say so.
func (p Contributors) Refreshing() Contributors {
	p.refreshing = true
	return p
}

// Apply records the outcome of a read.
func (p Contributors) Apply(msg ContributorsMsg) Contributors {
	p.refreshing = false
	if msg.Err != nil {
		// Keep the last good roster, if any, and say the refresh failed.
		p.err = msg.Err
		return p
	}
	var selectedID string
	if cur, ok := p.Selected(); ok {
		selectedID = cur.ID
	}
	p.rows = append([]client.Contributor(nil), msg.Contributors...)
	p.loaded = true
	p.err = nil
	p.observedAt = msg.ObservedAt
	if p.observedAt.IsZero() {
		p.observedAt = time.Now()
	}
	p.selected = 0
	for i, row := range p.rows {
		if selectedID != "" && row.ID == selectedID {
			p.selected = i
			break
		}
	}
	return p
}

// Selected returns the contributor under the cursor.
func (p Contributors) Selected() (client.Contributor, bool) {
	if p.selected < 0 || p.selected >= len(p.rows) {
		return client.Contributor{}, false
	}
	return p.rows[p.selected], true
}

// Navigate moves the selection for j/k, arrows, g/G and home/end. Every other
// key is ignored; the app owns refresh and close.
func (p Contributors) Navigate(msg tea.KeyMsg) Contributors {
	switch msg.String() {
	case "j", "down":
		if p.selected+1 < len(p.rows) {
			p.selected++
		}
	case "k", "up":
		if p.selected > 0 {
			p.selected--
		}
	case "g", "home":
		p.selected = 0
	case "G", "end":
		if len(p.rows) > 0 {
			p.selected = len(p.rows) - 1
		}
	}
	return p
}

const (
	contributorsTitle   = "CONTRIBUTORS"
	contributorsEmpty   = "no contributors registered"
	contributorsFooter  = "j/k move  r refresh  esc close"
	contributorsMissing = "-"

	contribIDWidth     = 14
	contribUserWidth   = 18
	contribStatusWidth = 9
	contribTierWidth   = 11
	contribSessWidth   = 4
)

var contributorsBoxStyle = helpBoxStyle

// View renders the overlay box, at most width x height cells. Placing it over
// the frame is the app's job, as with Help.
func (p Contributors) View(width, height int) string {
	// Border (2) and horizontal padding (2) surround the content.
	innerW := max(1, min(110, width-4)-4)
	innerH := max(1, height-2-2)

	lines := []string{p.titleLine()}
	lines = append(lines, "")

	var body []string
	switch {
	case !p.loaded && p.err != nil:
		body = append(body, "contributors read failed: "+p.err.Error())
	case !p.loaded:
		body = append(body, placeholder)
	case len(p.rows) == 0:
		body = append(body, contributorsEmpty)
	default:
		body = append(body, contributorsHeader())
		// Rows that fit after the title, blank, header, blank and footer
		// lines, and the two-line refresh failure notice when it is shown.
		reserved := 5
		if p.err != nil {
			reserved += 2
		}
		room := max(1, innerH-reserved)
		start := 0
		if p.selected >= room {
			start = p.selected - room + 1
		}
		end := min(len(p.rows), start+room)
		for i := start; i < end; i++ {
			body = append(body, contributorLine(p.rows[i], i == p.selected))
		}
	}
	if p.loaded && p.err != nil {
		body = append(body, "", "refresh failed, showing last good roster: "+p.err.Error())
	}
	lines = append(lines, body...)
	lines = append(lines, "")
	foot := contributorsFooter
	if p.refreshing {
		foot += "  refreshing..."
	}
	lines = append(lines, helpFootStyle.Render(foot))

	for i, line := range lines {
		lines[i] = lipgloss.NewStyle().Inline(true).MaxWidth(innerW).Render(line)
	}
	if len(lines) > innerH {
		lines = lines[:innerH]
	}
	return contributorsBoxStyle.Width(innerW + 2).Render(strings.Join(lines, "\n"))
}

func (p Contributors) titleLine() string {
	title := helpTitleStyle.Render(contributorsTitle)
	if !p.loaded {
		return title
	}
	connected := 0
	for _, row := range p.rows {
		if row.Active {
			connected++
		}
	}
	noun := "contributors"
	if len(p.rows) == 1 {
		noun = "contributor"
	}
	return fmt.Sprintf("%s  %d %s, %d connected", title, len(p.rows), noun, connected)
}

func contributorsHeader() string {
	return fmt.Sprintf("  %s %s %s %s %s %s",
		contribColumn("ID", contribIDWidth),
		contribColumn("USER", contribUserWidth),
		contribColumn("STATUS", contribStatusWidth),
		contribColumn("TIER", contribTierWidth),
		contribColumn("SESS", contribSessWidth),
		"TASK",
	)
}

func contributorLine(c client.Contributor, selected bool) string {
	cursor := " "
	if selected {
		cursor = ">"
	}
	return fmt.Sprintf("%s %s %s %s %s %s %s",
		cursor,
		contribColumn(c.ID, contribIDWidth),
		contribColumn(c.GitHubUsername, contribUserWidth),
		contribColumn(ContributorStatus(c), contribStatusWidth),
		contribColumn(c.TrustTier, contribTierWidth),
		contribColumn(strconv.Itoa(c.Sessions), contribSessWidth),
		contributorTask(c),
	)
}

// ContributorStatus is the roster's connection reading for one contributor:
// "connected" for a live relay connection, "online" for a recent heartbeat
// without one, otherwise "offline".
func ContributorStatus(c client.Contributor) string {
	switch {
	case c.Active:
		return "connected"
	case c.Online:
		return "online"
	default:
		return "offline"
	}
}

func contributorTask(c client.Contributor) string {
	task := c.CurrentTask
	if task == nil && len(c.ActiveTasks) > 0 {
		task = &c.ActiveTasks[0]
	}
	if task == nil {
		if c.LastActive != "" {
			return "last active " + c.LastActive
		}
		return contributorsMissing
	}
	ref := task.Repo
	if task.Number > 0 {
		ref += "#" + strconv.Itoa(task.Number)
	}
	if ref == "" {
		ref = task.TaskID
	}
	if extra := len(c.ActiveTasks) - 1; extra > 0 {
		ref += fmt.Sprintf(" (+%d)", extra)
	}
	return ref
}

func contribColumn(value string, width int) string {
	if value == "" {
		value = contributorsMissing
	}
	return lipgloss.NewStyle().Inline(true).Width(width).MaxWidth(width).Render(value)
}
