package panes

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/hivectl"
)

// Relays in the Hives overlay (#24315).
//
// A hive can carry named relays, each with its own backend, model and effort.
// They are drawn as indented lines under their hive, and the cursor walks hives
// and relays alike. Hive bindings are no-ops on a relay line (Selected reports
// nothing) so `enter` or `d` can never act on the hive above a relay by
// accident; the relay bindings act on the relay under the cursor:
//
//	n  add a relay to the hive under the cursor (or the relay's hive)
//	m  edit the relay's backend, model, effort and quota reserve — refused while it runs
//	o  start a stopped relay / stop a running one
//	w  open the relay's watch view (contribute-watch <name>)
//	d  remove the relay, after typing its name

// RelayStatus is a relay's running state as read from its instance directory.
type RelayStatus string

const (
	// RelayStatusChecking is a status read still outstanding.
	RelayStatusChecking RelayStatus = ""
	RelayStatusRunning  RelayStatus = "running"
	RelayStatusStopped  RelayStatus = "stopped"
	// RelayStatusUnknown is a status read that failed.
	RelayStatusUnknown RelayStatus = "unknown"
)

// RelayRow is one relay as the overlay draws it.
type RelayRow struct {
	Name         string
	Hive         string
	Backend      string
	Model        string
	Effort       string
	QuotaReserve hivectl.QuotaReserve
	Status       RelayStatus
}

// hivesLine is one cursor position: a hive (relay < 0) or one of its relays.
type hivesLine struct {
	row   int
	relay int
}

func hivesLines(rows []HiveRow) []hivesLine {
	lines := make([]hivesLine, 0, len(rows))
	for i, row := range rows {
		lines = append(lines, hivesLine{row: i, relay: -1})
		for j := range row.Relays {
			lines = append(lines, hivesLine{row: i, relay: j})
		}
	}
	return lines
}

// keyOf names line i so the cursor survives a reload that reorders rows.
func (o HivesOverlay) keyOf(i int) string {
	if i < 0 || i >= len(o.lines) {
		return ""
	}
	line := o.lines[i]
	if line.relay >= 0 {
		return "relay:" + strings.ToLower(o.rows[line.row].Relays[line.relay].Name)
	}
	return "hive:" + strings.ToLower(o.rows[line.row].Name)
}

func (o HivesOverlay) lineKey() string {
	if o.loading || !o.loaded {
		return ""
	}
	return o.keyOf(o.selected)
}

// SelectedRelay returns the relay under the cursor.
func (o HivesOverlay) SelectedRelay() (RelayRow, bool) {
	if o.loading || !o.loaded || o.selected < 0 || o.selected >= len(o.lines) {
		return RelayRow{}, false
	}
	line := o.lines[o.selected]
	if line.relay < 0 {
		return RelayRow{}, false
	}
	return o.rows[line.row].Relays[line.relay], true
}

// selectedHive is the hive under the cursor, or the hive of the relay under it.
func (o HivesOverlay) selectedHive() (HiveRow, bool) {
	if o.loading || !o.loaded || o.selected < 0 || o.selected >= len(o.lines) {
		return HiveRow{}, false
	}
	return o.rows[o.lines[o.selected].row], true
}

// SetCheckedBackends records the backends the relay form accepts.
func (o HivesOverlay) SetCheckedBackends(backends []string) HivesOverlay {
	o.backends = append([]string(nil), backends...)
	return o
}

// SetRelayStatus records one relay's status read. A relay seen running is no
// longer "starting".
func (o HivesOverlay) SetRelayStatus(name string, status RelayStatus) HivesOverlay {
	rows := append([]HiveRow(nil), o.rows...)
	found := false
	for i := range rows {
		for j := range rows[i].Relays {
			if strings.EqualFold(rows[i].Relays[j].Name, name) {
				relays := append([]RelayRow(nil), rows[i].Relays...)
				relays[j].Status = status
				rows[i].Relays = relays
				found = true
			}
		}
	}
	if !found {
		return o
	}
	o.rows = rows
	if status == RelayStatusRunning {
		o = o.SetRelayStarting(name, false)
	}
	return o
}

// SetRelayStarting marks a relay launched from this overlay as starting, or
// clears the mark.
func (o HivesOverlay) SetRelayStarting(name string, starting bool) HivesOverlay {
	next := make(map[string]bool, len(o.starting)+1)
	for k, v := range o.starting {
		next[k] = v
	}
	key := strings.ToLower(name)
	if starting {
		next[key] = true
	} else {
		delete(next, key)
	}
	o.starting = next
	return o
}

// RelayStarting reports whether a relay launched from this overlay has not
// been seen running yet.
func (o HivesOverlay) RelayStarting(name string) bool { return o.starting[strings.ToLower(name)] }

// clearStartedRelays drops starting marks for relays no longer listed.
func (o HivesOverlay) clearStartedRelays() HivesOverlay {
	if len(o.starting) == 0 {
		return o
	}
	listed := map[string]bool{}
	for _, row := range o.rows {
		for _, r := range row.Relays {
			listed[strings.ToLower(r.Name)] = true
		}
	}
	next := map[string]bool{}
	for k := range o.starting {
		if listed[k] {
			next[k] = true
		}
	}
	o.starting = next
	return o
}

// relayState is the status a relay row shows, counting a launch in progress.
func (o HivesOverlay) relayState(r RelayRow) string {
	if r.Status != RelayStatusRunning && o.RelayStarting(r.Name) {
		return "starting…"
	}
	if r.Status == RelayStatusChecking {
		return "checking…"
	}
	return string(r.Status)
}

// The relay form's fields, in tab order.
const (
	relayFieldName = iota
	relayFieldBackend
	relayFieldModel
	relayFieldEffort
	relayFieldQuotaReserve
	relayFieldQuotaReserveShort
	relayFieldQuotaReserveWeekly
	relayFieldCount
)

// relayForm is the add/edit relay form.
type relayForm struct {
	hive         string
	name         string
	backend      string
	model        string
	effort       string
	quotaReserve hivectl.QuotaReserve
}

func (f *relayForm) field(i int) *string {
	switch i {
	case relayFieldName:
		return &f.name
	case relayFieldBackend:
		return &f.backend
	case relayFieldModel:
		return &f.model
	case relayFieldEffort:
		return &f.effort
	case relayFieldQuotaReserve:
		return &f.quotaReserve.MinRemainingPct
	case relayFieldQuotaReserveShort:
		return &f.quotaReserve.ShortMinRemainingPct
	default:
		return &f.quotaReserve.WeeklyMinRemainingPct
	}
}

// listReady reports whether a list-screen binding may act.
func (o HivesOverlay) listReady() bool { return !o.pending && o.mode == hivesModeList }

// BeginAddRelay opens the relay form for the hive under the cursor (or the
// hive of the relay under it). The backend starts as the first checked one.
func (o HivesOverlay) BeginAddRelay() (HivesOverlay, bool) {
	if !o.listReady() {
		return o, false
	}
	hive, ok := o.selectedHive()
	if !ok {
		return o, false
	}
	o.mode = hivesModeRelayAdd
	o.relay = relayForm{hive: hive.Name}
	if len(o.backends) > 0 {
		o.relay.backend = o.backends[0]
	}
	o.field = relayFieldName
	o.actionErr, o.note = "", ""
	return o, true
}

// BeginEditRelay opens the relay form on the relay under the cursor. A relay
// that is running or starting is refused: it keeps the backend and model it
// started with, so an edit would silently not apply.
func (o HivesOverlay) BeginEditRelay() (HivesOverlay, bool) {
	if !o.listReady() {
		return o, false
	}
	relay, ok := o.SelectedRelay()
	if !ok {
		return o, false
	}
	if relay.Status == RelayStatusRunning || o.RelayStarting(relay.Name) {
		o.actionErr = RelayRunningRefusal(relay.Name)
		o.note = ""
		return o, false
	}
	o.mode = hivesModeRelayEdit
	o.relayTarget = relay
	o.relay = relayForm{
		hive: relay.Hive, name: relay.Name, backend: relay.Backend, model: relay.Model,
		effort: relay.Effort, quotaReserve: relay.QuotaReserve,
	}
	o.field = relayFieldBackend
	o.actionErr, o.note = "", ""
	return o, true
}

// RelayRunningRefusal is the message for a change to a running relay, shared
// by the overlay and the app's re-check.
func RelayRunningRefusal(name string) string {
	return fmt.Sprintf("relay %q is running — stop it (o) before changing it; a running relay keeps the backend and model it started with", name)
}

// BeginRemoveRelay opens the typed removal confirmation for the relay under
// the cursor; running relays are refused.
func (o HivesOverlay) BeginRemoveRelay() (HivesOverlay, bool) {
	if !o.listReady() {
		return o, false
	}
	relay, ok := o.SelectedRelay()
	if !ok {
		return o, false
	}
	if relay.Status == RelayStatusRunning || o.RelayStarting(relay.Name) {
		o.actionErr = RelayRunningRefusal(relay.Name)
		o.note = ""
		return o, false
	}
	o.mode = hivesModeRelayRemove
	o.relayTarget = relay
	o.typed = ""
	o.actionErr, o.note = "", ""
	return o, true
}

// ToggleRelay starts a stopped relay or stops a running one. A relay whose
// status is still being read, or that is already starting, is left alone.
func (o HivesOverlay) ToggleRelay() (HivesOverlay, HivesAction, bool) {
	if !o.listReady() {
		return o, HivesAction{}, false
	}
	relay, ok := o.SelectedRelay()
	if !ok {
		return o, HivesAction{}, false
	}
	switch {
	case o.RelayStarting(relay.Name):
		o.actionErr = fmt.Sprintf("relay %q is already starting", relay.Name)
		return o, HivesAction{}, false
	case relay.Status == RelayStatusRunning:
		return o.start("Stopping relay " + relay.Name), HivesAction{Kind: HivesActionStopRelay, Name: relay.Name, Relay: relay.Name}, true
	case relay.Status == RelayStatusStopped:
		return o.start("Starting relay " + relay.Name), HivesAction{Kind: HivesActionStartRelay, Name: relay.Name, Relay: relay.Name}, true
	default:
		o.actionErr = fmt.Sprintf("the status of relay %q is not known yet", relay.Name)
		return o, HivesAction{}, false
	}
}

// submitRelay validates the relay form or confirmation and emits its action.
// Name rules and the hive's model rules are checked by the app before any
// write; the form refuses what it can decide alone.
func (o HivesOverlay) submitRelay() (HivesOverlay, HivesAction, bool) {
	if o.mode == hivesModeRelayRemove {
		if !strings.EqualFold(strings.TrimSpace(o.typed), o.relayTarget.Name) {
			return o, HivesAction{}, false
		}
		return o.start("Removing relay " + o.relayTarget.Name), HivesAction{Kind: HivesActionRemoveRelay, Name: o.relayTarget.Name, Relay: o.relayTarget.Name}, true
	}
	f := o.relay
	name, backend := strings.TrimSpace(f.name), strings.TrimSpace(f.backend)
	model, effort := strings.TrimSpace(f.model), strings.TrimSpace(f.effort)
	if o.mode == hivesModeRelayEdit && backend != o.relayTarget.Backend && hivectl.BackendPicksModel(backend) &&
		model == strings.TrimSpace(o.relayTarget.Model) {
		model = "" // the previous backend's, still pre-filled; a model typed over it is kept
	}
	switch {
	case name == "" || backend == "" || (model == "" && !hivectl.BackendPicksModel(backend)):
		o.actionErr = "a relay needs a name, a backend and a model (bob needs no model)"
		return o, HivesAction{}, false
	case !validInstanceName(name):
		o.actionErr = fmt.Sprintf("relay name %q may use only letters, digits, '-', '_' and '.' (at most 64, not '.' or '..')", name)
		return o, HivesAction{}, false
	case !containsFold(o.backends, backend):
		o.actionErr = o.backendRefusal(backend)
		return o, HivesAction{}, false
	}
	quotaReserve := hivectl.QuotaReserve{
		MinRemainingPct:       strings.TrimSpace(f.quotaReserve.MinRemainingPct),
		ShortMinRemainingPct:  strings.TrimSpace(f.quotaReserve.ShortMinRemainingPct),
		WeeklyMinRemainingPct: strings.TrimSpace(f.quotaReserve.WeeklyMinRemainingPct),
	}
	if err := quotaReserve.Validate(); err != nil {
		o.actionErr = err.Error()
		return o, HivesAction{}, false
	}
	action := HivesAction{Name: f.hive, Relay: name, Backend: backend, Model: model, Effort: effort, QuotaReserve: quotaReserve}
	if o.mode == hivesModeRelayEdit {
		action.Kind, action.Name = HivesActionEditRelay, o.relayTarget.Name
		return o.start("Checking and saving relay " + name), action, true
	}
	action.Kind = HivesActionAddRelay
	return o.start("Checking " + f.hive + "'s model rules"), action, true
}

func (o HivesOverlay) backendRefusal(backend string) string {
	if len(o.backends) == 0 {
		return fmt.Sprintf("backend %q has not passed the preflight on this machine; run 'just contribute-check %s' first", backend, backend)
	}
	return fmt.Sprintf("backend %q has not passed the preflight on this machine (checked: %s); run 'just contribute-check %s' first",
		backend, strings.Join(o.backends, ", "), backend)
}

// validInstanceName mirrors hivectl.ValidateRelayName so the form refuses a
// bad name before anything leaves it.
func validInstanceName(name string) bool {
	if name == "" || len(name) > 64 || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func relayDisplayName(r RelayRow) string { return "└ " + r.Name }

func relayDescription(r RelayRow) string {
	effort := r.Effort
	if effort == "" {
		effort = "default"
	}
	model := r.Model
	if model == "" {
		model = "-"
	}
	return r.Backend + " · " + model + " · " + effort
}

// hivesRelayKeys is the relay bindings' footer line.
const hivesRelayKeys = "relays: n add  m edit  o start/stop  w watch  d remove"

func (o HivesOverlay) relayLine(i int, cols hiveColumns, contentWidth int) string {
	line := o.lines[i]
	relay := o.rows[line.row].Relays[line.relay]
	selected := i == o.selected
	cursor := "  "
	cursorStyle := hivesCellStyle(hivesCursorStyle, selected)
	if selected {
		cursor = "▸ "
	}
	space := hivesCellStyle(hivesNoteStyle, selected).Render(" ")
	state := o.relayState(relay)
	stateStyle := hivesWarningStyle
	switch relay.Status {
	case RelayStatusRunning:
		stateStyle = hivesSuccessStyle
	case RelayStatusStopped:
		stateStyle = hivesNoteStyle
	}
	text := fmt.Sprintf("%s%s%s%s%s%s%s%s%s%s%s",
		cursorStyle.Render(cursor), space,
		hiveColumn(relayDisplayName(relay), cols.name, selected), space,
		hiveColumn(relayDescription(relay), cols.hub, selected), space,
		hiveColumn("", hiveContribWidth, selected), space,
		hiveColumn("", hiveSessionWidth, selected), space,
		hiveStyledColumn(state, hiveReachableWidth, stateStyle, selected),
	)
	return padCells(text, contentWidth, selected)
}

func (o HivesOverlay) relayFormBody() string {
	var out strings.Builder
	if o.mode == hivesModeRelayEdit {
		out.WriteString(hivesTitleStyle.Render(fmt.Sprintf("Edit relay %q on %s", o.relayTarget.Name, o.relay.hive)))
	} else {
		out.WriteString(hivesTitleStyle.Render("Add a relay to " + o.relay.hive))
	}
	out.WriteString("\n\n")
	if o.mode == hivesModeRelayEdit {
		out.WriteString(o.inputLine("name   ", o.relay.name+" (fixed)", false))
	} else {
		out.WriteString(o.inputLine("name   ", o.relay.name, o.field == relayFieldName))
	}
	out.WriteString("\n")
	out.WriteString(o.inputLine("backend", o.relay.backend, o.field == relayFieldBackend))
	out.WriteString("\n")
	out.WriteString(o.inputLine("model  ", o.relay.model, o.field == relayFieldModel))
	out.WriteString("\n")
	out.WriteString(o.inputLine("effort ", o.relay.effort, o.field == relayFieldEffort))
	out.WriteString("\n")
	out.WriteString(o.inputLine("quota reserve (%)", o.relay.quotaReserve.MinRemainingPct, o.field == relayFieldQuotaReserve))
	out.WriteString("\n")
	out.WriteString(o.inputLine("short reserve (%)", o.relay.quotaReserve.ShortMinRemainingPct, o.field == relayFieldQuotaReserveShort))
	out.WriteString("\n")
	out.WriteString(o.inputLine("weekly reserve (%)", o.relay.quotaReserve.WeeklyMinRemainingPct, o.field == relayFieldQuotaReserveWeekly))
	out.WriteString("\n\n")
	checked := "none yet — run 'just contribute-check <backend>'"
	if len(o.backends) > 0 {
		checked = strings.Join(o.backends, ", ")
	}
	out.WriteString(hivesNoteStyle.Render(
		"Backends checked on this machine: " + checked + "\n" +
			"Effort: none|minimal|low|medium|high|xhigh|max|ultra, empty for the backend's default.\n" +
			"Reserves take whole percentages from 0 to 100. Leave empty to use launch defaults.\n" +
			"The relay shares the hive's registration; the hive's model allow-list and\n" +
			"effort floor are checked before it is saved. Start it with o, or\n" +
			"'just contribute-hive-instance <name>'."))
	if o.actionErr != "" {
		out.WriteString("\n\n" + hivesErrorStyle.Render(o.actionErr))
	}
	return out.String()
}

func (o HivesOverlay) relayRemoveBody() string {
	var out strings.Builder
	out.WriteString(hivesErrorStyle.Render(fmt.Sprintf("Remove relay %q from %s?", o.relayTarget.Name, o.relayTarget.Hive)))
	out.WriteString("\n\n")
	out.WriteString("The hive and its registration stay. The credential copies in the relay's\n" +
		"instance directory are deleted; its logs stay.")
	out.WriteString("\n\n")
	out.WriteString(fmt.Sprintf("Type the relay name (%s) to confirm:", o.relayTarget.Name))
	out.WriteString("\n  [" + o.typed + "]")
	if o.actionErr != "" {
		out.WriteString("\n\n" + hivesErrorStyle.Render(o.actionErr))
	}
	return out.String()
}
