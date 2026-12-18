package panes

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/theme"
)

// FleetControl is one row of the fleet overlay.
type FleetControl int

// The overlay's rows, in display order.
const (
	FleetBreaker FleetControl = iota
	FleetDrain
	FleetBoost
	fleetControlCount
)

// FleetAction is one write the fleet overlay can send. The zero value is "no
// action", which is what a row whose state is unknown offers.
type FleetAction int

// The six writes, two per control.
const (
	FleetActionNone FleetAction = iota
	FleetEngageBreaker
	FleetReleaseBreaker
	FleetEnableDrain
	FleetDisableDrain
	FleetSetBoost
	FleetClearBoost
)

// fleetActionText is what the overlay says about one action: the footer verb,
// the confirmation question, the effect the question may not omit, and the
// receipt after the server accepted it.
type fleetActionText struct {
	verb     string
	question string
	effect   string
	done     string
}

var fleetActionTexts = map[FleetAction]fleetActionText{
	FleetEngageBreaker: {
		verb:     "engage",
		question: "Engage the circuit breaker?",
		effect:   "Pauses every running agent that is not on-demand.",
		done:     "Circuit breaker engaged",
	},
	FleetReleaseBreaker: {
		verb:     "release",
		question: "Release the circuit breaker?",
		effect:   "Resumes only the agents the breaker paused and still holds.",
		done:     "Circuit breaker released",
	},
	FleetEnableDrain: {
		verb:     "enable",
		question: "Enable Drain mode?",
		effect:   "Pauses every producing agent until Drain mode is disabled.",
		done:     "Drain mode enabled",
	},
	FleetDisableDrain: {
		verb:     "disable",
		question: "Disable Drain mode?",
		effect:   "Restores the cadences the producing agents had before.",
		done:     "Drain mode disabled",
	},
	FleetSetBoost: {
		verb:     "set",
		question: "Set the governor boost?",
		effect: "Runs the scanner-role agents at the continuous cadence for 24h, " +
			"or until the queue empties or the token budget is reached.",
		done: "Governor boost set",
	},
	FleetClearBoost: {
		verb:     "clear",
		question: "Clear the governor boost?",
		effect:   "Returns the boosted agents to their normal cadence.",
		done:     "Governor boost cleared",
	},
}

// Done is the receipt for an action the server accepted.
func (a FleetAction) Done() string { return fleetActionTexts[a].done }

// FleetSnapshot is one read of all three controls. Each control carries its own
// error because the reads fail independently: GET /api/breaker is open to any
// authenticated role while the other two are owner-only, so a non-owner sees
// the breaker and is told why the rest are missing.
type FleetSnapshot struct {
	Breaker    client.BreakerState
	BreakerErr error
	Drain      client.ProducerHold
	DrainErr   error
	Boost      client.GovernorBoost
	BoostErr   error
}

// FleetOverlay is the `F` overlay's state: the last snapshot, the cursor, and
// the y/n confirmation and request in flight.
//
// Like ACMMOverlay it is a value type and not a Pane; app.go routes every key
// to it while it is open.
//
// AN ACTION IS OFFERED ONLY FOR A KNOWN STATE. The write a row offers is chosen
// from the state the server last reported (engaged → release, off → engage),
// so a row whose read failed, or a snapshot being replaced after a write,
// offers nothing: the overlay never guesses which way a toggle would go.
type FleetOverlay struct {
	snap       FleetSnapshot
	loaded     bool
	refreshing bool
	refreshID  uint64
	cursor     int
	confirming FleetAction
	pending    FleetAction
	err        string
	notice     string
}

// NewFleetOverlay returns the overlay with no snapshot. The caller starts the
// first read with BeginRefresh.
func NewFleetOverlay() FleetOverlay { return FleetOverlay{} }

// BeginRefresh marks a new read as outstanding and returns its id. Only the
// snapshot carrying the newest id is accepted, so a slow read issued before a
// write cannot overwrite the state read after it.
func (o FleetOverlay) BeginRefresh() (FleetOverlay, uint64) {
	o.refreshID++
	o.refreshing = true
	return o, o.refreshID
}

// SetSnapshot records the read with the given id. A superseded read is dropped.
func (o FleetOverlay) SetSnapshot(id uint64, snap FleetSnapshot) FleetOverlay {
	if id != o.refreshID {
		return o
	}
	o.snap = snap
	o.loaded = true
	o.refreshing = false
	return o
}

// Refreshing reports whether a read is outstanding.
func (o FleetOverlay) Refreshing() bool { return o.refreshing }

// Pending reports whether a write is in flight.
func (o FleetOverlay) Pending() bool { return o.pending != FleetActionNone }

// Confirming reports whether the y/n confirmation is open.
func (o FleetOverlay) Confirming() bool { return o.confirming != FleetActionNone }

// Selected returns the control under the cursor.
func (o FleetOverlay) Selected() FleetControl { return FleetControl(o.cursor) }

// Move steps the cursor by delta, clamped to the rows. It does nothing while a
// confirmation or a write is open, so the row a question refers to cannot change
// under it.
func (o FleetOverlay) Move(delta int) FleetOverlay {
	if o.Confirming() || o.Pending() {
		return o
	}
	o.cursor = min(max(o.cursor+delta, 0), int(fleetControlCount)-1)
	return o
}

// ActionFor returns the write the control offers in its current state. ok is
// false while the state is unknown: before the first read, while a read is
// outstanding, or when the control's read failed.
func (o FleetOverlay) ActionFor(c FleetControl) (FleetAction, bool) {
	if !o.loaded || o.refreshing {
		return FleetActionNone, false
	}
	switch c {
	case FleetBreaker:
		if o.snap.BreakerErr != nil {
			return FleetActionNone, false
		}
		if o.snap.Breaker.Engaged {
			return FleetReleaseBreaker, true
		}
		return FleetEngageBreaker, true
	case FleetDrain:
		if o.snap.DrainErr != nil {
			return FleetActionNone, false
		}
		if o.snap.Drain.Engaged {
			return FleetDisableDrain, true
		}
		return FleetEnableDrain, true
	case FleetBoost:
		if o.snap.BoostErr != nil {
			return FleetActionNone, false
		}
		if o.snap.Boost.Active {
			return FleetClearBoost, true
		}
		return FleetSetBoost, true
	}
	return FleetActionNone, false
}

// BeginConfirm opens the y/n confirmation for the selected row's action. It
// sends nothing. ok is false when the row offers no action or a write is
// already in flight.
func (o FleetOverlay) BeginConfirm() (FleetOverlay, bool) {
	if o.Pending() || o.Confirming() {
		return o, false
	}
	action, ok := o.ActionFor(o.Selected())
	if !ok {
		return o, false
	}
	o.confirming = action
	o.err = ""
	o.notice = ""
	return o, true
}

// CancelConfirm closes the confirmation without sending anything.
func (o FleetOverlay) CancelConfirm() FleetOverlay {
	if o.Pending() {
		return o
	}
	o.confirming = FleetActionNone
	return o
}

// Confirm accepts the open confirmation and marks its write as in flight. The
// returned action is the one write the caller must send; ok is false when no
// confirmation is open, so a stray y sends nothing.
func (o FleetOverlay) Confirm() (FleetOverlay, FleetAction, bool) {
	if !o.Confirming() || o.Pending() {
		return o, FleetActionNone, false
	}
	action := o.confirming
	o.confirming = FleetActionNone
	o.pending = action
	return o, action, true
}

// SetActionResult records the outcome of the write in flight. A failure is
// reported as a failure, and the receipt is only shown for a write the server
// accepted; either way the caller re-reads the state afterwards.
func (o FleetOverlay) SetActionResult(action FleetAction, err error) FleetOverlay {
	if o.pending != action {
		return o
	}
	o.pending = FleetActionNone
	if err != nil {
		o.notice = ""
		what := strings.TrimSuffix(fleetActionTexts[action].question, "?")
		if client.IsForbidden(err) {
			o.err = what + " failed: owner access required"
		} else {
			o.err = fmt.Sprintf("%s failed: %v", what, err)
		}
		return o
	}
	o.err = ""
	o.notice = action.Done()
	return o
}

var (
	fleetBoxStyle    = lipgloss.NewStyle().Border(lipgloss.ThickBorder()).BorderForeground(theme.BorderFocus).Padding(0, 1)
	fleetTitleStyle  = lipgloss.NewStyle().Bold(true)
	fleetErrorStyle  = lipgloss.NewStyle().Bold(true)
	fleetNoteStyle   = lipgloss.NewStyle().Faint(true)
	fleetCursorStyle = lipgloss.NewStyle().Bold(true)
)

// fleetLabels are the row names, padded to one column in View.
var fleetLabels = [fleetControlCount]string{
	FleetBreaker: "Circuit breaker",
	FleetDrain:   "Drain mode",
	FleetBoost:   "Governor boost",
}

// View renders the overlay's box; placing it over the frame is the app's job.
func (o FleetOverlay) View(width int) string {
	contentWidth := min(72, max(1, width-6))

	var body strings.Builder
	body.WriteString(fleetTitleStyle.Render("Fleet controls"))
	body.WriteString("\n")
	body.WriteString(fleetNoteStyle.Render(o.subtitle()))
	body.WriteString("\n\n")

	labelW := 0
	for _, l := range fleetLabels {
		labelW = max(labelW, lipgloss.Width(l))
	}
	// Two columns of cursor, the label, two of gap; the state wraps in the rest.
	stateW := max(1, contentWidth-2-labelW-2)
	for i := range fleetControlCount {
		cursor := "  "
		label := lipgloss.NewStyle().Width(labelW).Render(fleetLabels[i])
		if i == o.Selected() {
			cursor = "> "
			label = fleetCursorStyle.Width(labelW).Render(fleetLabels[i])
		}
		state := lipgloss.NewStyle().Width(stateW).Render(o.stateText(i))
		body.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, cursor, label, "  ", state))
		body.WriteString("\n")
	}

	if text, ok := fleetActionTexts[o.confirming]; ok && o.Confirming() {
		body.WriteString("\n" + fleetTitleStyle.Render(text.question) + "\n" + text.effect + "\n")
	}
	if o.err != "" {
		body.WriteString("\n" + fleetErrorStyle.Render(o.err) + "\n")
	}
	if o.notice != "" {
		body.WriteString("\n" + o.notice + "\n")
	}
	body.WriteString("\n")
	body.WriteString(fleetNoteStyle.Render(o.footer()))
	return fleetBoxStyle.Width(contentWidth).Render(body.String())
}

func (o FleetOverlay) subtitle() string {
	switch {
	case !o.loaded:
		return "loading…"
	case o.refreshing:
		return "refreshing…"
	default:
		return "state as last reported by the hive"
	}
}

func (o FleetOverlay) footer() string {
	switch {
	case o.Pending():
		return "working…"
	case o.Confirming():
		return "y confirm  n/esc cancel"
	}
	if action, ok := o.ActionFor(o.Selected()); ok {
		return "j/k move  enter " + fleetActionTexts[action].verb + "  esc close"
	}
	return "j/k move  esc close"
}

// stateText describes one control as the server last reported it.
func (o FleetOverlay) stateText(c FleetControl) string {
	if !o.loaded {
		return "loading…"
	}
	switch c {
	case FleetBreaker:
		if o.snap.BreakerErr != nil {
			return unavailableText(o.snap.BreakerErr)
		}
		b := o.snap.Breaker
		if !b.Engaged {
			return "released"
		}
		if len(b.Agents) == 0 {
			return "ENGAGED — holding no agents"
		}
		return fmt.Sprintf("ENGAGED — holding %d: %s", len(b.Agents), strings.Join(b.Agents, ", "))
	case FleetDrain:
		if o.snap.DrainErr != nil {
			return unavailableText(o.snap.DrainErr)
		}
		d := o.snap.Drain
		if !d.Engaged {
			return "off"
		}
		text := "ENABLED until released"
		if d.Until != "" {
			text = "ENABLED until " + fleetTime(d.Until)
		}
		if d.Reason != "" {
			text += " — " + d.Reason
		}
		return text
	case FleetBoost:
		if o.snap.BoostErr != nil {
			return unavailableText(o.snap.BoostErr)
		}
		b := o.snap.Boost
		if !b.Active {
			return "off"
		}
		text := "ACTIVE until " + fleetTime(b.ExpiresAt)
		if len(b.Agents) > 0 {
			text += " · " + strings.Join(b.Agents, ", ")
		}
		return text + fmt.Sprintf(" · %d issues taken", b.IssuesTaken)
	}
	return ""
}

func unavailableText(err error) string {
	if client.IsForbidden(err) {
		return "unavailable: owner access required"
	}
	return fmt.Sprintf("unavailable: %v", err)
}

// fleetTime renders an RFC3339 timestamp in UTC to the minute, or the raw value
// when it does not parse.
func fleetTime(raw string) string {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return raw
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}
