package panes

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
)

func TestAgentDetailIgnoresResultsForAnotherAgent(t *testing.T) {
	o := NewAgentDetailOverlay("scanner", "")
	o = o.SetOutput("reviewer", client.PaneOutput{Agent: "reviewer", Lines: []string{"reviewer output"}}, nil)
	o = o.SetHistory("reviewer", client.AgentKickOutcomes{Detail: true, Agent: "reviewer",
		Kicks: []client.KickOutcome{{Agent: "reviewer", Summary: "reviewer kick"}}}, nil)

	view := o.View(100, 30)
	if strings.Contains(view, "reviewer output") || strings.Contains(view, "reviewer kick") {
		t.Fatalf("a result for another agent was shown:\n%s", view)
	}
	if !o.Loading() {
		t.Error("a result for another agent settled this agent's reads")
	}
}

func TestAgentDetailDropsKicksNamingAnotherAgent(t *testing.T) {
	o := NewAgentDetailOverlay("scanner", "")
	o = o.SetHistory("scanner", client.AgentKickOutcomes{Detail: true, Agent: "scanner", Kicks: []client.KickOutcome{
		{Agent: "scanner", Summary: "opened PR #7"},
		{Agent: "reviewer", Summary: "reviewed"},
	}}, nil)
	view := o.View(100, 30)
	if !strings.Contains(view, "opened PR #7") || strings.Contains(view, "reviewed") {
		t.Fatalf("history mixed agents:\n%s", view)
	}
}

func TestAgentDetailShowsOutputAndHistory(t *testing.T) {
	o := NewAgentDetailOverlay("scanner", "Scanner").WithState("paused", "operator pause")
	o = o.SetOutput("scanner", client.PaneOutput{Agent: "scanner", Lines: []string{"first", "last line", "", ""}}, nil)
	o = o.SetHistory("scanner", client.AgentKickOutcomes{Detail: true, Agent: "scanner", Kicks: []client.KickOutcome{
		{Agent: "scanner", Summary: "opened PR #7", At: time.Now().Add(-2 * time.Hour), TriggerKind: "governor"},
	}}, nil)

	view := o.View(100, 30)
	for _, want := range []string{"Agent Scanner (scanner)", "State: paused, operator pause", "last line", "opened PR #7", "2h ago", "via governor"} {
		if !strings.Contains(view, want) {
			t.Errorf("view does not contain %q:\n%s", want, view)
		}
	}
	if o.Loading() {
		t.Error("both reads answered but the view is still loading")
	}
}

func TestAgentDetailDistinguishesEmptyFromDeniedAndUnavailable(t *testing.T) {
	empty := NewAgentDetailOverlay("scanner", "")
	empty = empty.SetOutput("scanner", client.PaneOutput{Agent: "scanner"}, nil)
	empty = empty.SetHistory("scanner", client.AgentKickOutcomes{Agent: "scanner"}, nil)
	view := empty.View(100, 30)
	if !strings.Contains(view, agentDetailNoOutput) || !strings.Contains(view, agentDetailNoHistory) {
		t.Errorf("empty reads not shown as empty:\n%s", view)
	}

	forbidden := &client.APIError{StatusCode: http.StatusForbidden, Method: http.MethodGet, Path: "/api/pane/scanner"}
	unavailable := &client.APIError{StatusCode: http.StatusServiceUnavailable, Method: http.MethodGet, Path: "/api/kick-outcomes"}
	denied := NewAgentDetailOverlay("scanner", "")
	denied = denied.SetOutput("scanner", client.PaneOutput{}, forbidden)
	denied = denied.SetHistory("scanner", client.AgentKickOutcomes{}, unavailable)
	view = denied.View(100, 30)
	if !strings.Contains(view, "Output denied") {
		t.Errorf("a 403 output read is not shown as denied:\n%s", view)
	}
	if !strings.Contains(view, "Kick history unavailable on this hive") {
		t.Errorf("a 503 history read is not shown as unavailable:\n%s", view)
	}
	if strings.Contains(view, agentDetailNoOutput) || strings.Contains(view, agentDetailNoHistory) {
		t.Errorf("a failed read is shown as empty:\n%s", view)
	}

	failed := NewAgentDetailOverlay("scanner", "").SetOutput("scanner", client.PaneOutput{}, errors.New("connection refused"))
	if view := failed.View(100, 30); !strings.Contains(view, "Output unavailable: connection refused") {
		t.Errorf("a transport failure is not shown as unavailable:\n%s", view)
	}
}

func TestAgentDetailFailedReloadDropsEarlierOutput(t *testing.T) {
	o := NewAgentDetailOverlay("scanner", "")
	o = o.SetOutput("scanner", client.PaneOutput{Lines: []string{"old secret-free line"}}, nil)
	o = o.Reload().SetOutput("scanner", client.PaneOutput{}, &client.APIError{StatusCode: http.StatusForbidden})
	if view := o.View(100, 30); strings.Contains(view, "old secret-free line") {
		t.Fatalf("output from before a denied read is still shown:\n%s", view)
	}
}

func TestAgentDetailFitsTheMinimumTerminal(t *testing.T) {
	lines := make([]string, 300)
	for i := range lines {
		lines[i] = strings.Repeat("x", 200)
	}
	lines[len(lines)-1] = "tail"
	o := NewAgentDetailOverlay("scanner", "").SetOutput("scanner", client.PaneOutput{Lines: lines}, nil)
	view := o.View(60, 20)
	if h := lipgloss.Height(view); h > 20 {
		t.Errorf("view is %d rows high, want <= 20", h)
	}
	if w := lipgloss.Width(view); w > 60 {
		t.Errorf("view is %d columns wide, want <= 60", w)
	}
	if !strings.Contains(view, "tail") {
		t.Errorf("the newest output line is not shown:\n%s", view)
	}
}

func TestAgentDetailStripsControlCharacters(t *testing.T) {
	o := NewAgentDetailOverlay("scanner", "").SetOutput("scanner", client.PaneOutput{Lines: []string{"a\x1b[2Jb"}}, nil)
	if view := o.View(100, 30); strings.Contains(view, "\x1b[2J") {
		t.Fatal("an escape sequence from agent output reached the frame")
	}
}

func TestSelectedAgentStateMatchesTheRow(t *testing.T) {
	p := NewAgents()
	next, _ := p.Update(AgentsMsg{
		Agents: []client.Agent{agent("scanner")},
		States: map[string]AgentState{"scanner": {Status: AgentStatusError, Label: "blocked", Detail: "waiting on review"}},
	})
	name, label, detail, ok := next.(Agents).SelectedAgentState()
	if !ok || name != "scanner" || label != "blocked" || detail != "waiting on review" {
		t.Fatalf("SelectedAgentState() = %q, %q, %q, %v", name, label, detail, ok)
	}
	if _, _, _, ok := NewAgents().SelectedAgentState(); ok {
		t.Error("SelectedAgentState() reported a row before any snapshot")
	}
}
