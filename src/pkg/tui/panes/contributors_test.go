package panes

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
)

func contribKey(s string) tea.KeyMsg {
	switch s {
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

// TestContributorsEmptyRosterIsNotAFailedRead pins the AC's distinction: a
// successful empty read, a failed first read and no read yet are three
// different frames.
func TestContributorsEmptyRosterIsNotAFailedRead(t *testing.T) {
	waiting := NewContributors().View(100, 20)
	if !strings.Contains(waiting, placeholder) {
		t.Errorf("before any read the overlay should say %q:\n%s", placeholder, waiting)
	}

	empty := NewContributors().Apply(ContributorsMsg{Contributors: []client.Contributor{}}).View(100, 20)
	if !strings.Contains(empty, contributorsEmpty) {
		t.Errorf("empty roster view does not say %q:\n%s", contributorsEmpty, empty)
	}
	if strings.Contains(empty, "failed") || strings.Contains(empty, placeholder) {
		t.Errorf("empty roster view reads as a failure or as still waiting:\n%s", empty)
	}

	failed := NewContributors().Apply(ContributorsMsg{Err: errors.New("GET /api/contributors: Bad Gateway")}).View(100, 20)
	if !strings.Contains(failed, "contributors read failed") || !strings.Contains(failed, "Bad Gateway") {
		t.Errorf("failed read view does not report the failure:\n%s", failed)
	}
	if strings.Contains(failed, contributorsEmpty) {
		t.Errorf("failed read view claims an empty roster:\n%s", failed)
	}
}

// TestContributorsKeepsLastGoodRosterOnRefreshFailure: a refresh that fails
// keeps the rows but says they are stale.
func TestContributorsKeepsLastGoodRosterOnRefreshFailure(t *testing.T) {
	p := NewContributors().Apply(ContributorsMsg{Contributors: []client.Contributor{{ID: "c-1", GitHubUsername: "alice"}}})
	p = p.Refreshing()
	if view := p.View(100, 20); !strings.Contains(view, "refreshing") {
		t.Errorf("in-flight refresh not shown:\n%s", view)
	}
	p = p.Apply(ContributorsMsg{Err: errors.New("timeout")})
	view := p.View(100, 20)
	if !strings.Contains(view, "alice") || !strings.Contains(view, "refresh failed") {
		t.Errorf("refresh failure should keep rows and say so:\n%s", view)
	}
	if strings.Contains(view, "refreshing") {
		t.Errorf("completed refresh still shown as in flight:\n%s", view)
	}
}

// TestContributorsDistinctEntriesWithSameDisplayName pins that two
// registrations under one GitHub login stay two rows and that selection
// follows contributor_id across a refresh that reorders them.
func TestContributorsDistinctEntriesWithSameDisplayName(t *testing.T) {
	rows := []client.Contributor{
		{ID: "c-laptop", GitHubUsername: "octo", Active: true},
		{ID: "c-server", GitHubUsername: "octo", Online: true},
	}
	p := NewContributors().Apply(ContributorsMsg{Contributors: rows})
	view := p.View(110, 20)
	if !strings.Contains(view, "c-laptop") || !strings.Contains(view, "c-server") {
		t.Fatalf("both registrations should render:\n%s", view)
	}
	if got := strings.Count(view, "octo"); got != 2 {
		t.Errorf("display name rendered %d times, want 2 rows:\n%s", got, view)
	}
	if !strings.Contains(view, "2 contributors, 1 connected") {
		t.Errorf("title does not count both entries:\n%s", view)
	}

	p = p.Navigate(contribKey("j"))
	if sel, _ := p.Selected(); sel.ID != "c-server" {
		t.Fatalf("after j selected %q, want c-server", sel.ID)
	}

	// The server reorders the roster; the cursor stays on the same id even
	// though the display name at the old index is identical.
	p = p.Apply(ContributorsMsg{Contributors: []client.Contributor{rows[1], rows[0]}})
	if sel, _ := p.Selected(); sel.ID != "c-server" {
		t.Errorf("after reorder selected %q, want c-server", sel.ID)
	}
}

func TestContributorsNavigationClamps(t *testing.T) {
	p := NewContributors().Apply(ContributorsMsg{Contributors: []client.Contributor{{ID: "a"}, {ID: "b"}, {ID: "c"}}})
	for _, step := range []struct {
		key  string
		want string
	}{
		{"k", "a"}, {"down", "b"}, {"j", "c"}, {"j", "c"}, {"up", "b"}, {"g", "a"}, {"G", "c"},
	} {
		p = p.Navigate(contribKey(step.key))
		if sel, _ := p.Selected(); sel.ID != step.want {
			t.Fatalf("after %q selected %q, want %q", step.key, sel.ID, step.want)
		}
	}
}

func TestContributorsSelectionFallsBackWhenRowLeaves(t *testing.T) {
	p := NewContributors().Apply(ContributorsMsg{Contributors: []client.Contributor{{ID: "a"}, {ID: "b"}}})
	p = p.Navigate(contribKey("j"))
	p = p.Apply(ContributorsMsg{Contributors: []client.Contributor{{ID: "a"}}})
	if sel, ok := p.Selected(); !ok || sel.ID != "a" {
		t.Errorf("selected %+v ok=%v after the selected row left, want a", sel, ok)
	}
}

func TestContributorStatusAndTask(t *testing.T) {
	if got := ContributorStatus(client.Contributor{Active: true, Online: true}); got != "connected" {
		t.Errorf("active status = %q", got)
	}
	if got := ContributorStatus(client.Contributor{Online: true}); got != "online" {
		t.Errorf("online status = %q", got)
	}
	if got := ContributorStatus(client.Contributor{}); got != "offline" {
		t.Errorf("idle status = %q", got)
	}
	c := client.Contributor{
		CurrentTask: &client.ContributorTask{Repo: "hivecommons/hive", Number: 7},
		ActiveTasks: []client.ContributorTask{{Repo: "hivecommons/hive", Number: 7}, {Repo: "x/y", Number: 1}},
	}
	if got := contributorTask(c); got != "hivecommons/hive#7 (+1)" {
		t.Errorf("task = %q", got)
	}
	if got := contributorTask(client.Contributor{}); got != contributorsMissing {
		t.Errorf("no task = %q", got)
	}
}

func TestContributorsViewFitsItsBox(t *testing.T) {
	var rows []client.Contributor
	for i := 0; i < 40; i++ {
		rows = append(rows, client.Contributor{ID: "contributor-with-a-long-id", GitHubUsername: "someone-with-a-long-login-name"})
	}
	p := NewContributors().Apply(ContributorsMsg{Contributors: rows, Err: nil})
	p = p.Apply(ContributorsMsg{Err: errors.New("a long refresh error message that would otherwise wrap across the box")})
	for _, size := range [][2]int{{60, 20}, {100, 30}, {200, 50}} {
		view := p.View(size[0], size[1])
		if w := lipgloss.Width(view); w > size[0] {
			t.Errorf("at %dx%d overlay is %d wide", size[0], size[1], w)
		}
		if h := lipgloss.Height(view); h > size[1] {
			t.Errorf("at %dx%d overlay is %d tall", size[0], size[1], h)
		}
		if !strings.Contains(view, "esc close") {
			t.Errorf("at %dx%d the footer was cut:\n%s", size[0], size[1], view)
		}
	}
}
