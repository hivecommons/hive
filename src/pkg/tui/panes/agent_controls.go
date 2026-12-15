package panes

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/theme"
)

// AgentControl is one row of the agent controls overlay (hivecommons/hive#23375).
type AgentControl int

// The overlay's rows, in display order.
const (
	AgentControlRestart AgentControl = iota
	AgentControlResetRestarts
	AgentControlEffort
	AgentControlBackend
	AgentControlPinBackend
	AgentControlPinModel
	agentControlCount
)

// AgentChangeKind is the write an AgentChange sends.
type AgentChangeKind int

// The writes. The zero value is "no change".
const (
	AgentChangeNone AgentChangeKind = iota
	AgentChangeRestart
	AgentChangeResetRestarts
	AgentChangeEffort
	AgentChangeBackend
	AgentChangePin
	AgentChangeUnpin
)

// AgentChange is one write, fully addressed: the agent it was proposed for is
// part of the value, so the request sent after confirmation goes to that agent
// whatever the roster has done since.
type AgentChange struct {
	Kind  AgentChangeKind
	Agent string
	// Value is the effort (client.EffortDefault clears it), the backend, or
	// the pin dimension (client.PinDimensionCLI / PinDimensionModel).
	Value string
}

// The web dashboard's option lists, mirrored so the terminal offers exactly
// what the agent card offers (pkg/dashboard/static/index.html):
//
//   - agentBackendOptions is KNOWN_BACKENDS; configured gateway names are
//     appended at read time, as backendOptionList does.
//   - backendReasoningEfforts is BACKEND_REASONING_EFFORTS, the backends whose
//     effort is one list for every model.
//   - modelScopedEffortBackends is MODEL_SCOPED_EFFORT_BACKENDS, whose levels
//     come per model from GET /api/config/backends.
var (
	agentBackendOptions = []string{
		"claude", "copilot", "bob", "gemini", "agy", "omp", "codex", "goose",
		"aider", "cline", "vllm", "llm-d", "litellm", "openrouter", "watsonx",
	}
	backendReasoningEfforts = map[string][]string{
		"codex":  {"minimal", "low", "medium", "high", "xhigh"},
		"agy":    {"low", "medium", "high"},
		"claude": {"low", "medium", "high", "xhigh", "max"},
	}
	modelScopedEffortBackends = []string{"omp", "litellm", "copilot"}
)

// AgentControlsSnapshot is one read of what the controls need. The reads fail
// independently: without settings no setting can be changed, without the
// catalog only a model-scoped effort is unknown, and without the gateway list
// the backend choices fall back to the built-in ones, as on the web card.
type AgentControlsSnapshot struct {
	Settings    client.AgentSettings
	SettingsErr error
	Catalog     []client.BackendCatalogEntry
	CatalogErr  error
	Gateways    []string
}

// AgentControlsOverlay is the `c` overlay's state: the agent it was opened for,
// the last snapshot, the row cursor, the open choice list, and the y/n
// confirmation and request in flight.
//
// Like FleetOverlay it is a value type and not a Pane; app.go routes every key
// to it while it is open. A change is offered only from a known state, and
// nothing is sent until the operator confirms a question naming the agent and
// the change.
type AgentControlsOverlay struct {
	agent   string
	display string

	snap       AgentControlsSnapshot
	loaded     bool
	refreshing bool
	refreshID  uint64
	cursor     int

	// choosing is the row whose choice list is open (effort or backend), or
	// agentControlCount when none is.
	choosing     AgentControl
	choices      []agentChoice
	choiceCursor int

	confirming AgentChange
	pending    AgentChange
	err        string
	notice     string
}

// agentChoice is one entry of an open choice list.
type agentChoice struct {
	value   string
	label   string
	current bool
}

// NewAgentControlsOverlay returns the overlay for one agent with no snapshot.
// The caller starts the first read with BeginRefresh.
func NewAgentControlsOverlay(agent, display string) AgentControlsOverlay {
	if display == "" {
		display = agent
	}
	return AgentControlsOverlay{agent: agent, display: display, choosing: agentControlCount}
}

// Agent is the config-key name every write is addressed to.
func (o AgentControlsOverlay) Agent() string { return o.agent }

// BeginRefresh marks a new read as outstanding and returns its id. Only the
// newest read is accepted, so one issued before a write cannot overwrite the
// state read after it.
func (o AgentControlsOverlay) BeginRefresh() (AgentControlsOverlay, uint64) {
	o.refreshID++
	o.refreshing = true
	return o, o.refreshID
}

// SetSnapshot records the read with the given id; a superseded read is dropped.
func (o AgentControlsOverlay) SetSnapshot(id uint64, snap AgentControlsSnapshot) AgentControlsOverlay {
	if id != o.refreshID {
		return o
	}
	o.snap = snap
	o.loaded = true
	o.refreshing = false
	return o
}

// Refreshing reports whether a read is outstanding.
func (o AgentControlsOverlay) Refreshing() bool { return o.refreshing }

// Pending reports whether a write is in flight.
func (o AgentControlsOverlay) Pending() bool { return o.pending.Kind != AgentChangeNone }

// Confirming reports whether the y/n confirmation is open.
func (o AgentControlsOverlay) Confirming() bool { return o.confirming.Kind != AgentChangeNone }

// Choosing reports whether a choice list is open.
func (o AgentControlsOverlay) Choosing() bool { return o.choosing != agentControlCount }

// Proposed is the change the open confirmation would send.
func (o AgentControlsOverlay) Proposed() AgentChange { return o.confirming }

// Selected returns the row under the cursor.
func (o AgentControlsOverlay) Selected() AgentControl { return AgentControl(o.cursor) }

// Move steps the row cursor, or the choice cursor while a list is open. It does
// nothing while a confirmation or write is open, so what a question refers to
// cannot change under it.
func (o AgentControlsOverlay) Move(delta int) AgentControlsOverlay {
	if o.Confirming() || o.Pending() {
		return o
	}
	if o.Choosing() {
		o.choiceCursor = min(max(o.choiceCursor+delta, 0), max(len(o.choices)-1, 0))
		return o
	}
	o.cursor = min(max(o.cursor+delta, 0), int(agentControlCount)-1)
	return o
}

// settingsKnown is whether the last read reported the agent's settings.
func (o AgentControlsOverlay) settingsKnown() bool {
	return o.loaded && !o.refreshing && o.snap.SettingsErr == nil
}

// Enter acts on the selected row: it opens the choice list for effort and
// backend, and the confirmation for every other row. It sends nothing. ok is
// false when the row offers nothing in its current state.
func (o AgentControlsOverlay) Enter() (AgentControlsOverlay, bool) {
	if o.Pending() || o.Confirming() {
		return o, false
	}
	if o.Choosing() {
		return o.chooseSelected()
	}
	row := o.Selected()
	switch row {
	case AgentControlEffort, AgentControlBackend:
		choices, ok := o.choicesFor(row)
		if !ok {
			return o, false
		}
		o.choosing = row
		o.choices = choices
		o.choiceCursor = 0
		for i, c := range choices {
			if c.current {
				o.choiceCursor = i
				break
			}
		}
		o.err, o.notice = "", ""
		return o, true
	}
	change, ok := o.changeFor(row)
	if !ok {
		return o, false
	}
	o.confirming = change
	o.err, o.notice = "", ""
	return o, true
}

// chooseSelected turns the highlighted choice into a confirmation. The value
// already in effect is not a change, so it offers nothing.
func (o AgentControlsOverlay) chooseSelected() (AgentControlsOverlay, bool) {
	if o.choiceCursor < 0 || o.choiceCursor >= len(o.choices) {
		return o, false
	}
	choice := o.choices[o.choiceCursor]
	if choice.current {
		return o, false
	}
	kind := AgentChangeEffort
	if o.choosing == AgentControlBackend {
		kind = AgentChangeBackend
	}
	o.confirming = AgentChange{Kind: kind, Agent: o.agent, Value: choice.value}
	return o, true
}

// Back closes the confirmation, or the choice list when no confirmation is
// open. It sends nothing. ok is false when neither is open, so the caller can
// close the overlay instead.
func (o AgentControlsOverlay) Back() (AgentControlsOverlay, bool) {
	if o.Pending() {
		return o, true
	}
	if o.Confirming() {
		o.confirming = AgentChange{}
		return o, true
	}
	if o.Choosing() {
		o.choosing = agentControlCount
		o.choices = nil
		return o, true
	}
	return o, false
}

// Confirm accepts the open confirmation and marks its write as in flight. The
// returned change is the one write the caller must send; ok is false when no
// confirmation is open, so a stray y sends nothing.
func (o AgentControlsOverlay) Confirm() (AgentControlsOverlay, AgentChange, bool) {
	if !o.Confirming() || o.Pending() {
		return o, AgentChange{}, false
	}
	change := o.confirming
	o.confirming = AgentChange{}
	o.choosing = agentControlCount
	o.choices = nil
	o.pending = change
	return o, change, true
}

// SetActionResult records the outcome of the write in flight. A refused or
// failed write is shown as a failure with the server's answer, never as a
// receipt. It returns the receipt for a write the server accepted.
func (o AgentControlsOverlay) SetActionResult(change AgentChange, result client.AgentControlResult, err error) (AgentControlsOverlay, string) {
	if o.pending != change {
		return o, ""
	}
	o.pending = AgentChange{}
	if err != nil {
		o.notice = ""
		what := strings.TrimSuffix(change.Question(o.snap.Settings), "?")
		if client.IsForbidden(err) {
			o.err = what + " failed: owner access required"
		} else {
			o.err = fmt.Sprintf("%s failed: %v", what, err)
		}
		return o, ""
	}
	o.err = ""
	o.notice = change.Receipt(result)
	return o, o.notice
}

// changeFor is the write a non-choice row offers in the current state.
func (o AgentControlsOverlay) changeFor(row AgentControl) (AgentChange, bool) {
	switch row {
	case AgentControlRestart:
		return AgentChange{Kind: AgentChangeRestart, Agent: o.agent}, true
	case AgentControlResetRestarts:
		return AgentChange{Kind: AgentChangeResetRestarts, Agent: o.agent}, true
	case AgentControlPinBackend, AgentControlPinModel:
		// Pin or unpin depends on the pin state, so it needs a current read:
		// the overlay never guesses which way a toggle goes.
		if !o.settingsKnown() {
			return AgentChange{}, false
		}
		dimension, pinned := client.PinDimensionCLI, o.snap.Settings.BackendPinned()
		if row == AgentControlPinModel {
			dimension, pinned = client.PinDimensionModel, o.snap.Settings.ModelPinned()
		}
		kind := AgentChangePin
		if pinned {
			kind = AgentChangeUnpin
		}
		return AgentChange{Kind: kind, Agent: o.agent, Value: dimension}, true
	}
	return AgentChange{}, false
}

// choicesFor builds the effort or backend choice list from the last read.
func (o AgentControlsOverlay) choicesFor(row AgentControl) ([]agentChoice, bool) {
	if !o.settingsKnown() {
		return nil, false
	}
	s := o.snap.Settings
	switch row {
	case AgentControlEffort:
		levels, err := o.effortLevels()
		if err != nil || len(levels) == 0 {
			return nil, false
		}
		label := "default"
		if advertised := o.advertisedDefaultEffort(); advertised != "" {
			label = "default (model: " + advertised + ")"
		}
		choices := []agentChoice{{value: client.EffortDefault, label: label, current: s.ReasoningEffort == ""}}
		for _, level := range levels {
			choices = append(choices, agentChoice{value: level, label: level, current: level == s.ReasoningEffort})
		}
		return choices, true
	case AgentControlBackend:
		var choices []agentChoice
		for _, b := range o.backendOptions() {
			choices = append(choices, agentChoice{value: b, label: b, current: b == s.CLI})
		}
		return choices, len(choices) > 0
	}
	return nil, false
}

// backendOptions is the web card's list: the known backends, then each
// configured gateway whose name is not already one of them.
func (o AgentControlsOverlay) backendOptions() []string {
	out := slices.Clone(agentBackendOptions)
	for _, g := range o.snap.Gateways {
		if !slices.ContainsFunc(agentBackendOptions, func(b string) bool { return strings.EqualFold(b, g) }) {
			out = append(out, g)
		}
	}
	return out
}

// effortLevels is the web card's reasoningEffortsForAgent: per model for the
// model-scoped backends, one list per backend otherwise, nothing for a backend
// without an effort control. The error is the catalog read's, when a
// model-scoped backend needed it.
func (o AgentControlsOverlay) effortLevels() ([]string, error) {
	s := o.snap.Settings
	if !slices.Contains(modelScopedEffortBackends, s.CLI) {
		return backendReasoningEfforts[s.CLI], nil
	}
	if o.snap.CatalogErr != nil {
		return nil, o.snap.CatalogErr
	}
	perModel := o.catalogEntry(s.CLI).ReasoningEfforts
	if levels, ok := perModel[s.Model]; ok {
		return levels, nil
	}
	tail := modelTail(s.Model)
	for id, levels := range perModel {
		if id == s.Model || modelTail(id) == tail {
			return levels, nil
		}
	}
	return nil, nil
}

func (o AgentControlsOverlay) advertisedDefaultEffort() string {
	s := o.snap.Settings
	return o.catalogEntry(s.CLI).DefaultReasoningEfforts[s.Model]
}

func (o AgentControlsOverlay) catalogEntry(backend string) client.BackendCatalogEntry {
	for _, e := range o.snap.Catalog {
		if e.ID == backend {
			return e
		}
	}
	return client.BackendCatalogEntry{}
}

func modelTail(model string) string {
	if i := strings.LastIndex(model, "/"); i >= 0 {
		return model[i+1:]
	}
	return model
}

// Question names the agent and the change, as the confirmation asks it.
// settings supplies the current values the pin questions name.
func (c AgentChange) Question(settings client.AgentSettings) string {
	switch c.Kind {
	case AgentChangeRestart:
		return "Restart " + c.Agent + "?"
	case AgentChangeResetRestarts:
		return "Reset " + c.Agent + "'s restart counter?"
	case AgentChangeEffort:
		if c.Value == client.EffortDefault {
			return "Set " + c.Agent + "'s reasoning effort to the default?"
		}
		return "Set " + c.Agent + "'s reasoning effort to " + c.Value + "?"
	case AgentChangeBackend:
		return "Switch " + c.Agent + " to " + c.Value + "?"
	case AgentChangePin:
		current := settings.CLI
		if c.Value == client.PinDimensionModel {
			current = settings.Model
		}
		if current == "" {
			return "Pin " + c.Agent + "'s " + pinNoun(c.Value) + "?"
		}
		return "Pin " + c.Agent + "'s " + pinNoun(c.Value) + " at " + current + "?"
	case AgentChangeUnpin:
		return "Unpin " + c.Agent + "'s " + pinNoun(c.Value) + "?"
	}
	return ""
}

// Effect is what the confirmation says the change does, so the question cannot
// hide a restart.
func (c AgentChange) Effect() string {
	switch c.Kind {
	case AgentChangeRestart:
		return "Kills the current session; the supervisor starts a fresh one. A kick still being delivered is cancelled, not replayed."
	case AgentChangeResetRestarts:
		return "Zeroes the restart count the crash-loop breaker escalates on."
	case AgentChangeEffort:
		return "Saves the effort and restarts the session so it applies."
	case AgentChangeBackend:
		return "Saves the backend and restarts the session; an agent that is not running picks it up when it starts."
	case AgentChangePin:
		return "Saves the pin; the governor stops changing this agent's " + pinNoun(c.Value) + "."
	case AgentChangeUnpin:
		return "Removes the pin; the governor may change this agent's " + pinNoun(c.Value) + " again."
	}
	return ""
}

// Receipt describes a write the server accepted, from the server's answer.
func (c AgentChange) Receipt(r client.AgentControlResult) string {
	agent := r.Agent
	if agent == "" {
		agent = c.Agent
	}
	var text string
	switch c.Kind {
	case AgentChangeRestart:
		text = agent + " restarted — the supervisor will respawn it"
		if r.KickCancelled {
			text = agent + " restarted — the pending kick was cancelled, not replayed"
		}
	case AgentChangeResetRestarts:
		text = agent + " restart counter reset"
	case AgentChangeEffort:
		effort := r.ReasoningEffort
		if effort == "" {
			effort = client.EffortDefault
		}
		text = agent + " reasoning effort → " + effort + " (session restarted)"
	case AgentChangeBackend:
		backend := r.Backend
		if backend == "" {
			backend = c.Value
		}
		text = agent + " backend → " + backend + " (session restarted)"
		if r.SavedNotApplied() && r.Message != "" {
			text = agent + " backend → " + backend + ": " + r.Message
		}
	case AgentChangePin:
		text = agent + " " + pinNoun(c.Value) + " pinned"
		if r.Value != "" {
			text += " at " + r.Value
		}
	case AgentChangeUnpin:
		text = agent + " " + pinNoun(c.Value) + " unpinned"
	}
	if r.Warning != "" {
		text += " — " + r.Warning
	}
	return text
}

func pinNoun(dimension string) string {
	if dimension == client.PinDimensionModel {
		return "model"
	}
	return "backend"
}

var (
	agentControlsBoxStyle    = lipgloss.NewStyle().Border(lipgloss.ThickBorder()).BorderForeground(theme.BorderFocus).Padding(0, 1)
	agentControlsTitleStyle  = lipgloss.NewStyle().Bold(true)
	agentControlsNoteStyle   = lipgloss.NewStyle().Faint(true)
	agentControlsCursorStyle = lipgloss.NewStyle().Bold(true)
)

var agentControlLabels = [agentControlCount]string{
	AgentControlRestart:       "Restart",
	AgentControlResetRestarts: "Reset restarts",
	AgentControlEffort:        "Reasoning effort",
	AgentControlBackend:       "Backend",
	AgentControlPinBackend:    "Backend pin",
	AgentControlPinModel:      "Model pin",
}

// agentControlsFixedLines is every line the box draws besides the choice
// entries while a list is open: border (2), title, subtitle, blank, the rows,
// blank, list title, blank, footer.
const agentControlsFixedLines = 2 + 3 + int(agentControlCount) + 4

// View renders the overlay's box for a width x height terminal (height <= 0
// means unconstrained); placing it over the frame is the app's job. A choice
// list longer than the room left is shown as a window that follows the cursor.
func (o AgentControlsOverlay) View(width, height int) string {
	contentWidth := min(72, max(1, width-6))

	var body strings.Builder
	body.WriteString(agentControlsTitleStyle.Render("Agent controls — " + o.display))
	body.WriteString("\n")
	body.WriteString(agentControlsNoteStyle.Render(o.subtitle()))
	body.WriteString("\n\n")

	labelW := 0
	for _, l := range agentControlLabels {
		labelW = max(labelW, lipgloss.Width(l))
	}
	stateW := max(1, contentWidth-2-labelW-2)
	for i := range agentControlCount {
		cursor := "  "
		label := lipgloss.NewStyle().Width(labelW).Render(agentControlLabels[i])
		if i == o.Selected() {
			cursor = "> "
			label = agentControlsCursorStyle.Width(labelW).Render(agentControlLabels[i])
		}
		state := lipgloss.NewStyle().Width(stateW).Render(o.stateText(i))
		body.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, cursor, label, "  ", state))
		body.WriteString("\n")
	}

	if o.Choosing() && !o.Confirming() {
		start, end := 0, len(o.choices)
		title := agentControlLabels[o.choosing] + " for " + o.agent
		if height > 0 && end > max(1, height-agentControlsFixedLines) {
			room := max(1, height-agentControlsFixedLines)
			start = min(max(o.choiceCursor-room/2, 0), len(o.choices)-room)
			end = start + room
			title += fmt.Sprintf(" (%d/%d)", o.choiceCursor+1, len(o.choices))
		}
		body.WriteString("\n" + agentControlsTitleStyle.Render(title) + "\n")
		for i := start; i < end; i++ {
			c := o.choices[i]
			cursor := "  "
			if i == o.choiceCursor {
				cursor = "> "
			}
			line := c.label
			if c.current {
				line += " (current)"
			}
			if i == o.choiceCursor {
				line = agentControlsCursorStyle.Render(line)
			}
			body.WriteString(cursor + line + "\n")
		}
	}
	if o.Confirming() {
		body.WriteString("\n" + agentControlsTitleStyle.Render(o.confirming.Question(o.snap.Settings)) + "\n" +
			lipgloss.NewStyle().Width(contentWidth).Render(o.confirming.Effect()) + "\n")
	}
	if o.err != "" {
		body.WriteString("\n" + agentControlsTitleStyle.Width(contentWidth).Render(o.err) + "\n")
	}
	if o.notice != "" {
		body.WriteString("\n" + lipgloss.NewStyle().Width(contentWidth).Render(o.notice) + "\n")
	}
	body.WriteString("\n")
	body.WriteString(agentControlsNoteStyle.Render(o.footer()))
	return agentControlsBoxStyle.Width(contentWidth).Render(body.String())
}

func (o AgentControlsOverlay) subtitle() string {
	switch {
	case !o.loaded:
		return "loading…"
	case o.refreshing:
		return "refreshing…"
	case o.snap.SettingsErr != nil:
		return unavailableText(o.snap.SettingsErr)
	default:
		return "as last reported by the hive"
	}
}

func (o AgentControlsOverlay) footer() string {
	switch {
	case o.Pending():
		return "working…"
	case o.Confirming():
		return "y confirm  n/esc cancel"
	case o.Choosing():
		return "j/k move  enter choose  esc back"
	}
	return "j/k move  enter select  r refresh  esc close"
}

// stateText describes one row as the server last reported it.
func (o AgentControlsOverlay) stateText(row AgentControl) string {
	if !o.loaded {
		return "loading…"
	}
	if o.snap.SettingsErr != nil {
		if row == AgentControlRestart || row == AgentControlResetRestarts {
			return "available"
		}
		return "unknown"
	}
	s := o.snap.Settings
	switch row {
	case AgentControlRestart:
		return "kill and respawn the session"
	case AgentControlResetRestarts:
		return strconv.Itoa(s.Restarts) + " restarts counted"
	case AgentControlEffort:
		levels, err := o.effortLevels()
		switch {
		case err != nil:
			return unavailableText(err)
		case len(levels) == 0:
			return "no effort control for " + valueOrDash(s.CLI)
		case s.ReasoningEffort == "":
			return "default"
		}
		return s.ReasoningEffort
	case AgentControlBackend:
		return valueOrDash(s.CLI)
	case AgentControlPinBackend:
		return pinnedText(s.BackendPinned())
	case AgentControlPinModel:
		return pinnedText(s.ModelPinned())
	}
	return ""
}

func pinnedText(pinned bool) string {
	if pinned {
		return "PINNED"
	}
	return "not pinned"
}

func valueOrDash(v string) string {
	if v == "" {
		return "—"
	}
	return v
}
