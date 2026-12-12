package panes

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/hivecommons/hive/pkg/tui/client"
)

// ApprovalDecision is one resolution the approvals overlay sends: approve or
// deny the requests named by IDs, in list order. One id goes through
// POST /api/approvals/resolve, several through POST /api/approvals/bulk.
type ApprovalDecision struct {
	Approve bool
	IDs     []string
}

func (d ApprovalDecision) verb() string {
	if d.Approve {
		return "Approve"
	}
	return "Deny"
}

func (d ApprovalDecision) pastTense() string {
	if d.Approve {
		return "Approved"
	}
	return "Denied"
}

func (d ApprovalDecision) effect() string {
	if d.Approve {
		return "Each approved request is released to run as its agent asked."
	}
	return "Denied requests do not run; each requesting agent is told it was denied."
}

func (d ApprovalDecision) equal(other ApprovalDecision) bool {
	return d.Approve == other.Approve && slices.Equal(d.IDs, other.IDs)
}

// approvalConfirmTargets is how many targets the confirmation lists by name
// before it summarises the rest as a count.
const approvalConfirmTargets = 5

// ApprovalsOverlay is the approvals desk (`D`): the pending requests as the
// hive last reported them, a cursor, a selection, and the y/n confirmation and
// request in flight.
//
// Like FleetOverlay it is a value type and not a Pane; app.go routes every key
// to it while it is open. The selection map and the decision slices are never
// mutated in place: every change builds a new one, so copies of the overlay
// never share a change.
//
// A DECISION IS OFFERED ONLY FOR A KNOWN LIST. Approve and deny address the
// rows of the last accepted read, so nothing is offered before the first read,
// while a re-read is outstanding, or when the read failed — including the 403 a
// non-owner gets, which is shown as the reason instead.
type ApprovalsOverlay struct {
	desk       client.Approvals
	loadErr    error
	loaded     bool
	refreshing bool
	refreshID  uint64
	cursor     int
	selected   map[string]bool
	confirming *ApprovalDecision
	pending    *ApprovalDecision
	err        string
	notice     string
}

// NewApprovalsOverlay returns the overlay with no read. The caller starts the
// first read with BeginRefresh.
func NewApprovalsOverlay() ApprovalsOverlay { return ApprovalsOverlay{} }

// BeginRefresh marks a new read as outstanding and returns its id. Only the
// read carrying the newest id is accepted.
func (o ApprovalsOverlay) BeginRefresh() (ApprovalsOverlay, uint64) {
	o.refreshID++
	o.refreshing = true
	return o, o.refreshID
}

// SetSnapshot records the read with the given id; a superseded read is
// dropped. The cursor stays on the same request when it is still pending, and
// the selection keeps only requests that are.
func (o ApprovalsOverlay) SetSnapshot(id uint64, desk client.Approvals, err error) ApprovalsOverlay {
	if id != o.refreshID {
		return o
	}
	current := ""
	if row, ok := o.cursorRow(); ok {
		current = row.ID
	}
	o.loaded = true
	o.refreshing = false
	o.loadErr = err
	if err != nil {
		o.desk = client.Approvals{}
	} else {
		o.desk = desk
	}

	kept := make(map[string]bool, len(o.selected))
	for i, row := range o.desk.Items {
		if row.ID == current {
			o.cursor = i
		}
		if o.selected[row.ID] {
			kept[row.ID] = true
		}
	}
	o.selected = kept
	o.cursor = min(o.cursor, max(len(o.desk.Items)-1, 0))
	return o
}

// Refreshing reports whether a read is outstanding.
func (o ApprovalsOverlay) Refreshing() bool { return o.refreshing }

// Pending reports whether a resolution is in flight.
func (o ApprovalsOverlay) Pending() bool { return o.pending != nil }

// Confirming reports whether the y/n confirmation is open.
func (o ApprovalsOverlay) Confirming() bool { return o.confirming != nil }

// Rows returns the pending requests of the last accepted read.
func (o ApprovalsOverlay) Rows() []client.ApprovalRow { return o.desk.Items }

// Cursor returns the index of the row under the cursor.
func (o ApprovalsOverlay) Cursor() int { return o.cursor }

// Selected returns the selected request ids, in list order.
func (o ApprovalsOverlay) Selected() []string {
	var ids []string
	for _, row := range o.desk.Items {
		if o.selected[row.ID] {
			ids = append(ids, row.ID)
		}
	}
	return ids
}

// Actionable reports whether a decision can be offered: the list is known,
// readable, enabled and not empty, and nothing is in flight.
func (o ApprovalsOverlay) Actionable() bool {
	return o.loaded && !o.refreshing && o.loadErr == nil && o.desk.Enabled &&
		len(o.desk.Items) > 0 && !o.Pending()
}

func (o ApprovalsOverlay) cursorRow() (client.ApprovalRow, bool) {
	if o.cursor < 0 || o.cursor >= len(o.desk.Items) {
		return client.ApprovalRow{}, false
	}
	return o.desk.Items[o.cursor], true
}

// locked reports whether the cursor and selection are frozen: a question or a
// request in flight names its targets, which must not change under it.
func (o ApprovalsOverlay) locked() bool { return o.Confirming() || o.Pending() }

// Move steps the cursor by delta, clamped to the rows.
func (o ApprovalsOverlay) Move(delta int) ApprovalsOverlay {
	if o.locked() || len(o.desk.Items) == 0 {
		return o
	}
	o.cursor = min(max(o.cursor+delta, 0), len(o.desk.Items)-1)
	return o
}

// ToggleSelect adds the row under the cursor to the selection, or removes it.
func (o ApprovalsOverlay) ToggleSelect() ApprovalsOverlay {
	row, ok := o.cursorRow()
	if o.locked() || !ok {
		return o
	}
	next := make(map[string]bool, len(o.selected)+1)
	for id := range o.selected {
		next[id] = true
	}
	if next[row.ID] {
		delete(next, row.ID)
	} else {
		next[row.ID] = true
	}
	o.selected = next
	return o
}

// ToggleSelectAll selects every row, or clears the selection when every row is
// already selected.
func (o ApprovalsOverlay) ToggleSelectAll() ApprovalsOverlay {
	if o.locked() || len(o.desk.Items) == 0 {
		return o
	}
	if len(o.Selected()) == len(o.desk.Items) {
		o.selected = nil
		return o
	}
	next := make(map[string]bool, len(o.desk.Items))
	for _, row := range o.desk.Items {
		next[row.ID] = true
	}
	o.selected = next
	return o
}

// targets returns the rows a decision addresses: the selection when there is
// one, otherwise the row under the cursor.
func (o ApprovalsOverlay) targets() []client.ApprovalRow {
	var rows []client.ApprovalRow
	for _, row := range o.desk.Items {
		if o.selected[row.ID] {
			rows = append(rows, row)
		}
	}
	if len(rows) > 0 {
		return rows
	}
	if row, ok := o.cursorRow(); ok {
		return []client.ApprovalRow{row}
	}
	return nil
}

// BeginConfirm opens the y/n confirmation for approving (approve=true) or
// denying the targets. It sends nothing. ok is false when no decision is
// offered, or when the selection is larger than one bulk request may carry.
func (o ApprovalsOverlay) BeginConfirm(approve bool) (ApprovalsOverlay, bool) {
	if !o.Actionable() || o.Confirming() {
		return o, false
	}
	rows := o.targets()
	if len(rows) == 0 {
		return o, false
	}
	o.notice = ""
	if len(rows) > client.MaxBulkApprovals {
		o.err = fmt.Sprintf("%d requests selected; resolve at most %d at once", len(rows), client.MaxBulkApprovals)
		return o, false
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	o.confirming = &ApprovalDecision{Approve: approve, IDs: ids}
	o.err = ""
	return o, true
}

// CancelConfirm closes the confirmation without sending anything.
func (o ApprovalsOverlay) CancelConfirm() ApprovalsOverlay {
	if o.Pending() {
		return o
	}
	o.confirming = nil
	return o
}

// Confirm accepts the open confirmation and marks its decision as in flight.
// The returned decision is the one the caller must send; ok is false when no
// confirmation is open, so a stray y sends nothing.
func (o ApprovalsOverlay) Confirm() (ApprovalsOverlay, ApprovalDecision, bool) {
	if !o.Confirming() || o.Pending() {
		return o, ApprovalDecision{}, false
	}
	decision := *o.confirming
	o.confirming = nil
	o.pending = &decision
	return o, decision, true
}

// SetActionResult records the outcome of the decision in flight. err fails the
// request as a whole; otherwise results carries one entry per id the server
// reported on. An id with no entry is counted as not resolved: the overlay only
// reports a resolution the server confirmed, so a read-only operator or a
// partial bulk never sees a success it did not get. The selection is cleared
// either way, and the caller re-reads the list afterwards.
func (o ApprovalsOverlay) SetActionResult(decision ApprovalDecision, results []client.ApprovalItemResult, err error) ApprovalsOverlay {
	if o.pending == nil || !o.pending.equal(decision) {
		return o
	}
	o.pending = nil
	o.selected = nil
	o.notice = ""
	o.err = ""
	n := len(decision.IDs)
	if err != nil {
		o.err = fmt.Sprintf("%s %s failed: %s", decision.verb(), requestCount(n), client.ApprovalErrorText(err))
		return o
	}

	byID := make(map[string]client.ApprovalItemResult, len(results))
	for _, r := range results {
		byID[r.ID] = r
	}
	var failures []string
	for _, id := range decision.IDs {
		r, ok := byID[id]
		switch {
		case !ok:
			failures = append(failures, id+": no result reported")
		case !r.OK:
			reason := r.Error
			if reason == "" {
				reason = "not resolved"
			}
			failures = append(failures, id+": "+reason)
		}
	}
	done := n - len(failures)
	switch {
	case len(failures) == 0:
		o.notice = fmt.Sprintf("%s %s", decision.pastTense(), requestCount(n))
	case done == 0:
		o.err = fmt.Sprintf("%s failed for all %s:\n%s", decision.verb(), requestCount(n), strings.Join(failures, "\n"))
	default:
		o.err = fmt.Sprintf("%s %d of %s; %d not resolved:\n%s",
			decision.pastTense(), done, requestCount(n), len(failures), strings.Join(failures, "\n"))
	}
	return o
}

func requestCount(n int) string {
	if n == 1 {
		return "1 request"
	}
	return fmt.Sprintf("%d requests", n)
}

// Notice is the receipt of the last resolution the server confirmed in full.
func (o ApprovalsOverlay) Notice() string { return o.notice }

// Err is the failure of the last resolution, whole or partial.
func (o ApprovalsOverlay) Err() string { return o.err }

// approvalChromeLines is the overlay's fixed vertical chrome around the rows:
// the border's two lines, the title, the subtitle and the blank lines that
// separate the rows from the text above and below them.
const approvalChromeLines = 6

// approvalRowLines is how many lines one request takes in the list.
const approvalRowLines = 2

// View renders the overlay's box within width x height; placing it over the
// frame is the app's job.
func (o ApprovalsOverlay) View(width, height int) string {
	contentWidth := min(96, max(3, width-6))
	// The box's horizontal padding is inside its Width, so every line is
	// clipped or wrapped to what is left once it is taken off.
	inner := contentWidth - 2
	wrap := lipgloss.NewStyle().Width(inner)

	var tail strings.Builder
	if o.confirming != nil {
		tail.WriteString("\n" + o.confirmText(inner) + "\n")
	}
	if o.err != "" {
		tail.WriteString("\n" + fleetErrorStyle.Render(wrap.Render(o.err)) + "\n")
	}
	if o.notice != "" {
		tail.WriteString("\n" + wrap.Render(o.notice) + "\n")
	}
	tail.WriteString("\n")
	tail.WriteString(fleetNoteStyle.Render(wrap.Render(o.footer())))

	budget := max(approvalRowLines, height-approvalChromeLines-lipgloss.Height(tail.String()))
	list, subtitle := o.listView(inner, budget/approvalRowLines)

	var body strings.Builder
	body.WriteString(fleetTitleStyle.Render("Pending approvals"))
	body.WriteString("\n")
	body.WriteString(fleetNoteStyle.Render(ansi.Truncate(subtitle, inner, "…")))
	body.WriteString("\n\n")
	body.WriteString(list)
	body.WriteString("\n")
	body.WriteString(tail.String())
	return fleetBoxStyle.Width(contentWidth).Render(body.String())
}

// listView renders at most visible rows, scrolled to keep the cursor in view,
// and the subtitle that goes with them.
func (o ApprovalsOverlay) listView(width, visible int) (string, string) {
	switch {
	case !o.loaded:
		return "loading…", "loading…"
	case o.loadErr != nil:
		return lipgloss.NewStyle().Width(width).Render(unavailableText(o.loadErr)), o.refreshSuffix("not readable")
	case !o.desk.Enabled:
		return lipgloss.NewStyle().Width(width).Render("The approval desk is not enabled on this hive."),
			o.refreshSuffix("approval desk off")
	case len(o.desk.Items) == 0:
		return "No pending approvals.", o.refreshSuffix("0 pending")
	}

	rows := o.desk.Items
	visible = max(1, visible)
	start := min(max(0, o.cursor-visible+1), max(0, len(rows)-visible))
	end := min(len(rows), start+visible)

	lines := make([]string, 0, (end-start)*approvalRowLines)
	for i := start; i < end; i++ {
		head, detail := o.rowLines(i, width)
		lines = append(lines, head, detail)
	}

	summary := fmt.Sprintf("%d pending", len(rows))
	if n := len(o.Selected()); n > 0 {
		summary += fmt.Sprintf(" · %d selected", n)
	}
	if o.desk.PolicyBugCount > 0 {
		summary += fmt.Sprintf(" · %d queued at L6+", o.desk.PolicyBugCount)
	}
	if end-start < len(rows) {
		summary += fmt.Sprintf(" · showing %d–%d", start+1, end)
	}
	return strings.Join(lines, "\n"), o.refreshSuffix(summary)
}

func (o ApprovalsOverlay) refreshSuffix(summary string) string {
	if o.refreshing {
		return summary + " · refreshing…"
	}
	return summary
}

// rowLines renders request i as two lines: what was asked, then why it waits.
func (o ApprovalsOverlay) rowLines(i, width int) (string, string) {
	row := o.desk.Items[i]
	cursor := "  "
	if i == o.cursor {
		cursor = "> "
	}
	mark := "[ ] "
	if o.selected[row.ID] {
		mark = "[x] "
	}
	head := cursor + mark + approvalLabel(row)
	if i == o.cursor {
		head = fleetCursorStyle.Render(ansi.Truncate(head, width, "…"))
	} else {
		head = ansi.Truncate(head, width, "…")
	}
	detail := "      " + approvalDetail(row)
	return head, fleetNoteStyle.Render(ansi.Truncate(detail, width, "…"))
}

// approvalLabel identifies a request: who asked for which tool, against what.
func approvalLabel(row client.ApprovalRow) string {
	parts := []string{row.Agent, row.Tool}
	if target := approvalTarget(row); target != "" {
		parts = append(parts, target)
	}
	label := strings.Join(nonEmpty(parts), " · ")
	if row.Title != "" {
		label += " — " + row.Title
	}
	if label == "" {
		return row.ID
	}
	return label
}

func approvalTarget(row client.ApprovalRow) string {
	switch {
	case row.Repo != "" && row.Number > 0:
		return fmt.Sprintf("%s#%d", row.Repo, row.Number)
	case row.Repo != "":
		return row.Repo
	case row.Number > 0:
		return fmt.Sprintf("#%d", row.Number)
	}
	return ""
}

// approvalDetail is why the request waits and what would resolve it.
func approvalDetail(row client.ApprovalRow) string {
	var parts []string
	if row.PolicyBug {
		parts = append(parts, fmt.Sprintf("POLICY BUG: queued at L%d", row.ACMMLevel))
	}
	if row.QueuedAt != "" {
		parts = append(parts, "queued "+fleetTime(row.QueuedAt))
	}
	if row.ExpiresAt != "" {
		parts = append(parts, "expires "+fleetTime(row.ExpiresAt))
	}
	if row.Rule != "" {
		rule := "rule " + row.Rule
		if row.RuleAction != "" {
			rule += " → " + row.RuleAction
		}
		parts = append(parts, rule)
	}
	if row.Rationale != "" {
		parts = append(parts, strings.Join(strings.Fields(row.Rationale), " "))
	}
	return strings.Join(parts, " · ")
}

func nonEmpty(parts []string) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// confirmText states the decision and names its targets before anything is
// sent: the question, its effect, and up to approvalConfirmTargets requests.
func (o ApprovalsOverlay) confirmText(width int) string {
	d := *o.confirming
	labels := make(map[string]string, len(o.desk.Items))
	for _, row := range o.desk.Items {
		labels[row.ID] = approvalLabel(row)
	}
	lines := []string{
		fleetTitleStyle.Render(fmt.Sprintf("%s %s?", d.verb(), requestCount(len(d.IDs)))),
		lipgloss.NewStyle().Width(width).Render(d.effect()),
	}
	for i, id := range d.IDs {
		if i == approvalConfirmTargets {
			lines = append(lines, fmt.Sprintf("  …and %d more", len(d.IDs)-i))
			break
		}
		label := labels[id]
		if label == "" {
			label = id
		}
		lines = append(lines, ansi.Truncate("  • "+label, width, "…"))
	}
	return strings.Join(lines, "\n")
}

func (o ApprovalsOverlay) footer() string {
	switch {
	case o.Pending():
		return "working…"
	case o.Confirming():
		return "y confirm  n/esc cancel"
	case o.Actionable():
		target := "a approve  x deny"
		if n := len(o.Selected()); n > 0 {
			target = fmt.Sprintf("a approve %d  x deny %d", n, n)
		}
		return "j/k move  space select  * all  " + target + "  r refresh  esc close"
	case o.refreshing:
		return "esc close"
	}
	return "r refresh  esc close"
}
