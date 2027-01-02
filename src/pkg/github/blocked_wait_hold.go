package github

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// Holds for the waits no open item can settle (hivecommons/hive#29179).
//
// A block that waits on a date, an outside event, an owner's action or a
// missing file is not waiting on anything the hive can watch close: it sat
// behind the `blocked` label — no stage, no claim, nobody's turn — until a
// date passed or a human lifted it. Such a wait is a hold: the sweep moves it
// once onto the plain `hold` label with its reason recorded, so the item
// follows the hold behaviour agents and operators already know (a person
// releases it by removing the label) while the row still says what it waits
// for.
//
// The reason and the recheck date live in the hold-source ledger beside the
// hold's source (blocked_wait): the enumeration reads them back for the held
// row without touching GitHub, and a restart loses nothing. Where the wait
// gave a date — a recheck-after deadline, an outside-event marker's recheck,
// or the bounded look of hub.blocked_recheck — the hive looks again on it and
// lifts its own hold so the item is re-triaged. A wait on a missing file is
// looked at for the link that ends it: recheckHeldArtifacts lifts the hive's
// own hold once a comment after the marker links a file with the recorded
// name (hivecommons/hive#22011's predicate, carried over from the block).
// An owner's action has neither: only a person lifts that hold.
//
// A hold a person applied or re-applied is never lifted here: the newest
// hold-label event names whose it is (holdLabelHiveApplied), and a person's
// instruction outranks the wait the hive recorded. The move onto the hold
// has the same floor on the block it acts on: only a `blocked` whose newest
// labeled event names the hive itself is moved, so a person's block stays
// theirs (blockedLabelActor, as the marker-less repairs read it).

// blockedWaitHoldLabel is the label the sweep's move puts on: the plain
// `hold`, which every hold reader already matches (stagelabels.
// MergeHoldLabels) and which the hold-source detection attributes through the
// local record rather than reading as the dashboard's own pause. It is not
// the hive-scoped hive-pause/<id> spelling on purpose: that label is the
// dashboard pause, and a wait hold must stay visible as its own source.
const blockedWaitHoldLabel = "hold"

// blockedWaitHoldLabelColor and blockedWaitHoldLabelDescription are the hold
// label's own colour and reading: one pair shared by the sweep's move and the
// recording path's hold, so the two writes cannot drift apart (the relay
// carries the same pair for its own hold).
const (
	blockedWaitHoldLabelColor       = "8250df"
	blockedWaitHoldLabelDescription = "Hive hold: agents will not act on this item until a person removes this label."
)

// BlockedWaitKindDate is the wait kind of a recheck-after deadline. The
// owner-action and outside-event kinds reuse the blocked-on marker kinds.
const BlockedWaitKindDate = "date"

// blockedWaitHoldMarker opens the note the move posts, so a person reading
// the thread can tell the hive's hold note from any other comment.
const blockedWaitHoldMarker = "<!-- hive:held-wait -->"

// blockedWaitHoldRecord is one moved wait: what the item waits on, and when
// the hive looks again. Kind is BlockedKindOwnerAction,
// BlockedKindOutsideEvent, BlockedWaitKindDate or BlockedKindArtifact (whose
// Reason is the file name waited on); Recheck is zero for an owner's action
// and for a file, neither of which a date re-triages.
type blockedWaitHoldRecord struct {
	Kind    string    `json:"kind"`
	Reason  string    `json:"reason,omitempty"`
	Recheck time.Time `json:"recheck,omitzero"`
	HeldAt  time.Time `json:"held_at"`
}

// blockedWaitHoldDue is one ledgered wait whose recheck has come due.
type blockedWaitHoldDue struct {
	Repo   string
	Number int
	Record blockedWaitHoldRecord
}

// RecordBlockedWaitHold writes the wait a moved block rests on into the
// hold-source ledger, beside the blocked_wait source RecordHoldSource noted.
// It is a local write only and never touches GitHub.
func RecordBlockedWaitHold(repo string, number int, record blockedWaitHoldRecord) error {
	if number <= 0 || strings.TrimSpace(repo) == "" {
		return nil
	}
	holdSourcesMu.Lock()
	defer holdSourcesMu.Unlock()
	l := readHoldSourceLedgerLocked(HoldSourcesPath)
	if record.HeldAt.IsZero() {
		record.HeldAt = time.Now().UTC()
	}
	l.Waits[holdSourceKey(HoldKindIssue, repo, number)] = record
	if err := writeHoldSourceLedgerLocked(HoldSourcesPath, l); err != nil {
		return fmt.Errorf("recording the held wait for %s#%d: %w", repo, number, err)
	}
	return nil
}

// blockedWaitHoldRecordFor reads the wait recorded for repo#number's hold.
func blockedWaitHoldRecordFor(repo string, number int) (blockedWaitHoldRecord, bool) {
	holdSourcesMu.Lock()
	defer holdSourcesMu.Unlock()
	l := readHoldSourceLedgerLocked(HoldSourcesPath)
	record, ok := l.Waits[holdSourceKey(HoldKindIssue, repo, number)]
	return record, ok
}

// forgetBlockedWaitHold drops repo#number's recorded wait: the hold is over,
// or a person owns the label now.
func forgetBlockedWaitHold(repo string, number int) {
	holdSourcesMu.Lock()
	defer holdSourcesMu.Unlock()
	l := readHoldSourceLedgerLocked(HoldSourcesPath)
	key := holdSourceKey(HoldKindIssue, repo, number)
	if _, ok := l.Waits[key]; !ok {
		return
	}
	delete(l.Waits, key)
	_ = writeHoldSourceLedgerLocked(HoldSourcesPath, l)
}

// dueBlockedWaitHolds lists the recorded waits whose recheck has come due.
// An owner's action has no recheck and is never due: a person lifts it. A
// wait on a file is never due either; heldArtifactWaits lists those instead.
func dueBlockedWaitHolds(now time.Time) []blockedWaitHoldDue {
	holdSourcesMu.Lock()
	defer holdSourcesMu.Unlock()
	l := readHoldSourceLedgerLocked(HoldSourcesPath)
	var due []blockedWaitHoldDue
	for key, record := range l.Waits {
		if record.Recheck.IsZero() || now.Before(record.Recheck) {
			continue
		}
		repo, number, ok := parseHoldSourceKey(key)
		if !ok {
			continue
		}
		due = append(due, blockedWaitHoldDue{Repo: repo, Number: number, Record: record})
	}
	return due
}

// parseHoldSourceKey reads an item key of the ledger back into its repo and
// number: "<kind>:<owner/repo>#<number>", the kind ignored.
func parseHoldSourceKey(key string) (repo string, number int, ok bool) {
	_, rest, found := strings.Cut(key, ":")
	if !found {
		return "", 0, false
	}
	ref, num, found := strings.Cut(rest, "#")
	if !found {
		return "", 0, false
	}
	n := 0
	for _, c := range num {
		if c < '0' || c > '9' {
			return "", 0, false
		}
		n = n*10 + int(c-'0')
	}
	if n <= 0 || strings.TrimSpace(ref) == "" {
		return "", 0, false
	}
	return ref, n, true
}

// holdBlockedWait moves t's block onto the hold label: `hold` goes on, the
// wait and its recheck are recorded, `blocked` comes off, and one note names
// the wait and what releases it. kind says which wait it is; reason is its
// words (empty for a date, whose recheck carries it); recheck is when the
// hive looks again, zero for an owner's action. It reports false — the block
// stays as it was, and the next pass retries — when a write fails. A pass
// that did not read the comments must not call it: the newest marker, not
// the row's reason, says what the item waits on. Only a block whose newest
// `blocked` labeled event names the hive itself is moved: a person's block
// is theirs, like the marker-less repairs leave a person's label alone.
func (c *Client) holdBlockedWait(ctx context.Context, t blockedIssueTarget, kind, reason string, recheck time.Time, res *BlockedIssueResult, logger *slog.Logger) bool {
	if c == nil || c.client == nil {
		return false
	}
	logger = c.nonNilLogger(logger)
	full := t.repo
	// The reason is echoed into the hive's own note and record, and the
	// marker carrying it is a comment anyone can write: bound it as the
	// marker parser bounds its own (one short line, nothing that could
	// break out of the note), whatever path it arrived by.
	reason = cleanBlockedOwnerReason(reason)
	// The write-back gate is asked as blocked_repair, the kind the blocked
	// sweep's own repairs rest on, but only once the fact is established
	// the way the marker-less repairs establish it (askHumanBlockedMarkerless):
	// the newest `blocked` labeled event names one of the hive's own
	// accounts, so the hive has already written to the item and the gate
	// does not hold the move back for the item predating the hive's write
	// access or lacking the opt-in label (Item.HiveAppliedBlock). The
	// marker alone must not carry that fact — an owner-action marker is
	// accepted from any author — or a forged comment on a person-blocked
	// issue would make the hive write past those consent checks. A block a
	// person applied, or one no labeled event attributes, is left alone.
	// A pause, the repo mode and the kind's level still refuse the move.
	actor, found, err := c.blockedLabelActor(ctx, t.repo, t.number)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: could not read who blocked a wait", "repo", t.repo, "issue", t.number, "error", err)
		return false
	}
	if !found || (!c.isOwnBotLogin(actor) && !c.IsHiveAuthorLogin(actor)) {
		// A person's block is theirs: the wait stays behind the label they
		// chose, and only a person lifts it. The held-note memory is
		// dropped so a later hold on this issue is logged again.
		forgetBlockedRepairHeld(c, t)
		logger.Log(ctx, slog.LevelDebug, "blocked sweep: wait not moved; the blocked label is not the hive's", "repo", t.repo, "issue", t.number, "actor", actor)
		return false
	}
	item, err := c.WritebackItemForNumber(ctx, full, t.number)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: could not read a wait-hold target", "repo", t.repo, "issue", t.number, "error", err)
		return false
	}
	item.HiveAppliedBlock = true
	gateRepo := c.blockedRepairRepo(t.repo)
	if d := c.WritebackAllowed(gateRepo, item, writeback.KindBlockedRepair, blockedWaitHoldNote(kind, reason, recheck)); !d.Allowed {
		// Like the marker-less repairs: say the hold once per issue and
		// reason, then at debug level, and let the next pass retry.
		level := slog.LevelDebug
		if c.WritebackGate().NoteHeld(gateRepo, t.number, writeback.KindBlockedRepair, d.Reason) {
			level = slog.LevelInfo
		}
		logger.Log(ctx, level, "blocked sweep: wait hold held by the write-back gate", "repo", t.repo, "issue", t.number, "reason", d.Reason, "detail", d.Detail)
		return false
	}
	c.WritebackGate().ForgetHeld(gateRepo, t.number, writeback.KindBlockedRepair)
	if !labelPresent(t.labels, blockedWaitHoldLabel) {
		if err := c.EnsureIssueLabel(ctx, full, blockedWaitHoldLabel, blockedWaitHoldLabelColor, blockedWaitHoldLabelDescription); err != nil {
			res.Errors++
			logger.Warn("blocked sweep: could not ensure the hold label for a wait", "repo", t.repo, "issue", t.number, "error", err)
			return false
		}
		if err := c.AddLabels(ctx, full, t.number, []string{blockedWaitHoldLabel}); err != nil { // writeback:gated
			res.Errors++
			logger.Warn("blocked sweep: could not hold a wait", "repo", t.repo, "issue", t.number, "error", err)
			return false
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: full, Number: t.number}, "label", blockedWaitHoldLabel)
	}
	// The label is on: from here the item is held, so the local records and
	// the note may fail without the block coming back.
	if err := RecordHoldSource(HoldKindIssue, full, t.number, HoldSourceBlockedWait); err != nil {
		logger.Warn("blocked sweep: could not record the hold's source", "repo", t.repo, "issue", t.number, "error", err)
	}
	if err := RecordBlockedWaitHold(full, t.number, blockedWaitHoldRecord{Kind: kind, Reason: reason, Recheck: recheck, HeldAt: time.Now().UTC()}); err != nil {
		logger.Warn("blocked sweep: could not record the held wait", "repo", t.repo, "issue", t.number, "error", err)
	}
	if err := c.unblockIssue(ctx, full, t.number); err != nil {
		res.Errors++
		logger.Warn("blocked sweep: could not take the blocked label off a held wait", "repo", t.repo, "issue", t.number, "error", err)
		return false
	}
	forgetBlockedRepairHeld(c, t)
	// The note opens with blockedWaitHoldMarker, so a person reading the
	// thread can tell the hive's hold note from any other comment; one note
	// per move, never re-posted by a later pass.
	if err := c.CreateIssueCommentBudgeted(ctx, full, t.number, blockedWaitHoldNote(kind, reason, recheck)); err != nil {
		logger.Warn("blocked sweep: held-wait note not posted", "repo", t.repo, "issue", t.number, "error", err)
	}
	res.Held++
	logger.Info("blocked sweep: wait moved onto the hold label", "repo", t.repo, "issue", t.number, "kind", kind, "recheck", recheck.Format(time.RFC3339))
	return true
}

// blockedWaitLeadRE matches the leading wait clause a report's reason often
// carries — "waiting on ", "waiting for ", "blocked on " — while the note's
// sentence already names the waiting: it reads "waits on an outside event
// (the first outside usage report)", not "... (waiting on the first outside
// usage report)". Only the note's parenthesis folds the redundancy; the
// recorded reason keeps the worker's words verbatim.
var blockedWaitLeadRE = regexp.MustCompile(`(?i)\A(?:waiting|waits|blocked)\s+(?:on|for|to)\s+`)

// blockedWaitNoteWords is reason with that leading clause taken off, for the
// note's parenthesis alone.
func blockedWaitNoteWords(reason string) string {
	return strings.TrimSpace(blockedWaitLeadRE.ReplaceAllString(strings.TrimSpace(reason), ""))
}

// blockedWaitHoldNote is the note the move posts. It names the wait, the
// label that holds the item and what releases it, so a person reading the
// issue knows what the hold is and how it ends.
func blockedWaitHoldNote(kind, reason string, recheck time.Time) string {
	var b strings.Builder
	b.WriteString(blockedWaitHoldMarker + "\n")
	wait := "a date"
	switch kind {
	case BlockedKindOwnerAction:
		wait = "an owner's action"
		if r := blockedWaitNoteWords(reason); r != "" {
			wait += " (" + r + ")"
		}
	case BlockedKindOutsideEvent:
		wait = "an outside event"
		if r := blockedWaitNoteWords(reason); r != "" {
			wait += " (" + r + ")"
		}
	case BlockedKindArtifact:
		wait = "an attached file"
		if r := strings.TrimSpace(reason); r != "" {
			wait += " (`" + r + "`)"
		}
	case BlockedWaitKindDate:
		if !recheck.IsZero() {
			wait = "the date " + recheck.UTC().Format(time.DateOnly)
		}
	}
	fmt.Fprintf(&b, "Held: this issue waits on %s. It is a hold, not a block: `%s` is applied and agents stay off this item until a person removes that label", wait, blockedWaitHoldLabel)
	switch {
	case kind == BlockedKindArtifact:
		b.WriteString(", and the hive lifts the hold once a comment links that file")
	case kind != BlockedKindOwnerAction && !recheck.IsZero():
		fmt.Fprintf(&b, ", and the hive looks again on %s and lifts the hold then", recheck.UTC().Format(time.DateOnly))
	}
	b.WriteString(".\n")
	if kind == BlockedKindOwnerAction {
		b.WriteString("It is the owner's turn: only a person can take this step.\n")
	}
	return b.String()
}

// recheckHeldWaits lifts the hive's own holds whose recorded wait has come
// due, so the item is re-triaged as the date promised. A person's hold is
// never lifted: the newest hold-label event names whose it is. An item that
// closed, or whose hold is already gone, only forgets its record.
func (c *Client) recheckHeldWaits(ctx context.Context, repos []string, logger *slog.Logger) {
	if c == nil || c.client == nil {
		return
	}
	logger = c.nonNilLogger(logger)
	swept := map[string]bool{}
	for _, repo := range repos {
		swept[strings.ToLower(strings.TrimSpace(repo))] = true
	}
	for _, due := range dueBlockedWaitHolds(blockedSweepNow()) {
		if ctx.Err() != nil {
			return
		}
		if len(swept) > 0 && !swept[strings.ToLower(strings.TrimSpace(due.Repo))] {
			continue
		}
		owner, name := c.splitRepo(due.Repo)
		issue, _, err := c.client.Issues.Get(ctx, owner, name, due.Number)
		if err != nil {
			logger.Warn("blocked sweep: could not read a held wait for its recheck", "repo", due.Repo, "issue", due.Number, "error", err)
			continue
		}
		if !strings.EqualFold(issue.GetState(), "open") || !labelPresent(extractLabels(issue.Labels), blockedWaitHoldLabel) {
			// The wait is over some other way: the hold is gone or the
			// item closed. Only the record is left to clean up.
			forgetBlockedWaitHold(due.Repo, due.Number)
			continue
		}
		ours, err := c.holdLabelHiveApplied(ctx, owner, name, due.Number, blockedWaitHoldLabel)
		if err != nil {
			logger.Warn("blocked sweep: could not read who holds a waited hold", "repo", due.Repo, "issue", due.Number, "error", err)
			continue
		}
		if !ours {
			// A person applied or re-applied this hold: their instruction
			// is never lifted by the recheck (hivecommons/hive#29179).
			forgetBlockedWaitHold(due.Repo, due.Number)
			continue
		}
		// The hold about to lift is the hive's own (holdLabelHiveApplied
		// above) and the wait record is the move's, so the gate is asked as
		// blocked_repair with the item stating the hive applied the label:
		// the same floor the move that put the hold on rests on.
		item := c.WritebackItemForIssue(Issue{
			Number:    due.Number,
			Author:    safeGetLogin(issue.GetUser()),
			Labels:    extractLabels(issue.Labels),
			CreatedAt: issue.GetCreatedAt().Time,
		})
		item.HiveAppliedBlock = true
		gateRepo := c.blockedRepairRepo(due.Repo)
		if d := c.WritebackAllowed(gateRepo, item, writeback.KindBlockedRepair, blockedWaitRecheckNote(due.Record)); !d.Allowed {
			level := slog.LevelDebug
			if c.WritebackGate().NoteHeld(gateRepo, due.Number, writeback.KindBlockedRepair, d.Reason) {
				level = slog.LevelInfo
			}
			logger.Log(ctx, level, "blocked sweep: due held wait not lifted; the write-back gate held it", "repo", due.Repo, "issue", due.Number, "reason", d.Reason, "detail", d.Detail)
			continue
		}
		c.WritebackGate().ForgetHeld(gateRepo, due.Number, writeback.KindBlockedRepair)
		if err := c.RemoveLabel(ctx, due.Repo, due.Number, blockedWaitHoldLabel); err != nil { // writeback:gated
			logger.Warn("blocked sweep: could not lift a due held wait", "repo", due.Repo, "issue", due.Number, "error", err)
			continue
		}
		// A worker's "blocked" report from before the date is answered by
		// the recheck, as by a blocker that closed (noteBlockerClosedAt,
		// the same record liftBlockedDeadline leaves).
		c.noteBlockerClosedAt(due.Repo, due.Number, due.Record.Recheck)
		forgetBlockedWaitHold(due.Repo, due.Number)
		notifyItemRefresh(due.Repo, due.Number, false)
		// The note opens with blockedUnblockedMarker and hands the wait to
		// whoever takes the item next: one note per lift, never re-posted by
		// a later pass.
		if err := c.CreateIssueCommentBudgeted(ctx, due.Repo, due.Number, blockedWaitRecheckNote(due.Record)); err != nil {
			logger.Warn("blocked sweep: held-wait recheck note not posted", "repo", due.Repo, "issue", due.Number, "error", err)
		}
		logger.Info("blocked sweep: held wait rechecked, hold lifted", "repo", due.Repo, "issue", due.Number, "kind", due.Record.Kind)
	}
}

// blockedWaitRecheckNote is the note the recheck posts: the date came, the
// hold is off, and the next worker gathers the evidence rather than only
// restarting the wait.
func blockedWaitRecheckNote(record blockedWaitHoldRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nUnblocked: the wait's recheck date %s passed, and the hive lifted its hold.", blockedUnblockedMarker, record.Recheck.UTC().Format(time.RFC3339))
	if reason := strings.TrimSpace(record.Reason); reason != "" {
		fmt.Fprintf(&b, " It waited on: %s.", reason)
	}
	return b.String() + "\n" + blockedRecheckAsk + "\n"
}

// heldArtifactWaits lists the recorded waits that wait on a missing file.
// They have no recheck date to come due; the link that ends them is what the
// pass looks for.
func heldArtifactWaits() []blockedWaitHoldDue {
	holdSourcesMu.Lock()
	defer holdSourcesMu.Unlock()
	l := readHoldSourceLedgerLocked(HoldSourcesPath)
	var waiting []blockedWaitHoldDue
	for key, record := range l.Waits {
		if record.Kind != BlockedKindArtifact {
			continue
		}
		repo, number, ok := parseHoldSourceKey(key)
		if !ok {
			continue
		}
		waiting = append(waiting, blockedWaitHoldDue{Repo: repo, Number: number, Record: record})
	}
	return waiting
}

// recheckHeldArtifacts lifts the hive's own holds whose recorded wait is a
// missing file, once a comment after the marker links a file with the
// recorded name (hivecommons/hive#22011's predicate, carried over from the
// block the wait used to be, hivecommons/hive#29179). A person's hold is
// never lifted, and an item that closed, or whose hold is already gone, only
// forgets its record — which is also how a person's lift cleans the ledger
// up on the next pass. A newer marker that waits on a different file moves
// the record to it, as the newest marker always governs what an item waits
// on. The pass bounds its comment reads at the sweep's own budget, so a
// large set of held waits costs no more than the blocked sweep beside it.
func (c *Client) recheckHeldArtifacts(ctx context.Context, repos []string, logger *slog.Logger) {
	if c == nil || c.client == nil {
		return
	}
	logger = c.nonNilLogger(logger)
	swept := map[string]bool{}
	for _, repo := range repos {
		swept[strings.ToLower(strings.TrimSpace(repo))] = true
	}
	lookups := 0
	for _, due := range heldArtifactWaits() {
		if ctx.Err() != nil {
			return
		}
		if len(swept) > 0 && !swept[strings.ToLower(strings.TrimSpace(due.Repo))] {
			continue
		}
		owner, name := c.splitRepo(due.Repo)
		issue, _, err := c.client.Issues.Get(ctx, owner, name, due.Number)
		if err != nil {
			logger.Warn("blocked sweep: could not read a held wait for its file", "repo", due.Repo, "issue", due.Number, "error", err)
			continue
		}
		if !strings.EqualFold(issue.GetState(), "open") || !labelPresent(extractLabels(issue.Labels), blockedWaitHoldLabel) {
			// The wait is over some other way: the hold is gone or the
			// item closed (a person's lift lands here too). Only the
			// record is left to clean up.
			forgetBlockedWaitHold(due.Repo, due.Number)
			continue
		}
		ours, err := c.holdLabelHiveApplied(ctx, owner, name, due.Number, blockedWaitHoldLabel)
		if err != nil {
			logger.Warn("blocked sweep: could not read who holds a waited hold", "repo", due.Repo, "issue", due.Number, "error", err)
			continue
		}
		if !ours {
			// A person applied or re-applied this hold: their instruction
			// is never lifted by the file's arrival (hivecommons/hive#29179).
			forgetBlockedWaitHold(due.Repo, due.Number)
			continue
		}
		if lookups >= blockedSweepCommentLookups {
			return
		}
		lookups++
		comments, err := c.listIssueComments(ctx, owner, name, due.Number)
		if err != nil {
			logger.Warn("blocked sweep: could not read a held wait's comments for its file", "repo", due.Repo, "issue", due.Number, "error", err)
			continue
		}
		bodies := make([]string, 0, len(comments))
		for _, cm := range comments {
			bodies = append(bodies, cm.GetBody())
		}
		artifact, landed, ok := blockedArtifactWait(issue.GetBody(), bodies)
		if !ok {
			// No artifact wait any more: the newest marker names some other
			// wait, and a person reading the thread sees it. The hold is a
			// person's to lift.
			continue
		}
		if artifact != due.Record.Reason {
			// A newer marker waits on a different file: the record follows
			// it, so the row keeps saying what the item waits for.
			if err := RecordBlockedWaitHold(due.Repo, due.Number, blockedWaitHoldRecord{Kind: BlockedKindArtifact, Reason: artifact, HeldAt: due.Record.HeldAt}); err != nil {
				logger.Warn("blocked sweep: could not re-record a held wait's file", "repo", due.Repo, "issue", due.Number, "error", err)
			}
			continue
		}
		if !landed {
			continue
		}
		// The file has landed and the hold about to lift is the hive's own,
		// so the gate is asked as blocked_repair with the item stating the
		// hive applied the label: the same floor the move that put the hold
		// on rests on.
		item := c.WritebackItemForIssue(Issue{
			Number:    due.Number,
			Author:    safeGetLogin(issue.GetUser()),
			Labels:    extractLabels(issue.Labels),
			CreatedAt: issue.GetCreatedAt().Time,
		})
		item.HiveAppliedBlock = true
		gateRepo := c.blockedRepairRepo(due.Repo)
		if d := c.WritebackAllowed(gateRepo, item, writeback.KindBlockedRepair, blockedArtifactLandedNote(artifact)); !d.Allowed {
			level := slog.LevelDebug
			if c.WritebackGate().NoteHeld(gateRepo, due.Number, writeback.KindBlockedRepair, d.Reason) {
				level = slog.LevelInfo
			}
			logger.Log(ctx, level, "blocked sweep: landed artifact hold not lifted; the write-back gate held it", "repo", due.Repo, "issue", due.Number, "reason", d.Reason, "detail", d.Detail)
			continue
		}
		c.WritebackGate().ForgetHeld(gateRepo, due.Number, writeback.KindBlockedRepair)
		if err := c.RemoveLabel(ctx, due.Repo, due.Number, blockedWaitHoldLabel); err != nil { // writeback:gated
			logger.Warn("blocked sweep: could not lift a held wait for its landed file", "repo", due.Repo, "issue", due.Number, "error", err)
			continue
		}
		forgetBlockedWaitHold(due.Repo, due.Number)
		notifyItemRefresh(due.Repo, due.Number, false)
		// The note opens with blockedUnblockedMarker, as the unblocked notes
		// the block's own lift always posted: one note per lift, never
		// re-posted by a later pass.
		if err := c.CreateIssueCommentBudgeted(ctx, due.Repo, due.Number, blockedArtifactLandedNote(artifact)); err != nil {
			logger.Warn("blocked sweep: held-wait file note not posted", "repo", due.Repo, "issue", due.Number, "error", err)
		}
		logger.Info("blocked sweep: held wait's file landed, hold lifted", "repo", due.Repo, "issue", due.Number, "artifact", artifact)
	}
}

// IssueWait is the wait a worker's blocked report names when no open item can
// settle it: one of the hold kinds above, its words, and when the hive looks
// again (zero for an owner's action and for a file, neither of which a date
// re-triages).
type IssueWait struct {
	Kind    string
	Reason  string
	Recheck time.Time
	// StepAsk is set only on the zero wait ClassifyIssueWait returns with
	// ok=false when the newest owner marker carries a step request: the wait
	// is the sweep's to take (hivecommons/hive#27719), not a hold's.
	StepAsk bool
}

// ClassifyIssueWait reads what repo#number's newest wait marker says it waits
// on: the same scan the blocked sweep's move rests on, so a hold this returns
// and the sweep's move are one answer, not two. A marker that asks for one of
// the hive's own steps is left to the sweep (it takes the step itself,
// hivecommons/hive#27719), and a read that fails classifies nothing.
func (c *Client) ClassifyIssueWait(ctx context.Context, repo string, number int) (IssueWait, bool) {
	if c == nil || c.client == nil {
		return IssueWait{}, false
	}
	scan, err := c.blockedSweepComments(ctx, repo, number, time.Time{})
	if err != nil {
		return IssueWait{}, false
	}
	if scan.owner && scan.stepAsk != nil {
		return IssueWait{StepAsk: true}, false
	}
	switch {
	case scan.owner && scan.stepAsk == nil:
		return IssueWait{Kind: BlockedKindOwnerAction, Reason: scan.ownerReason}, true
	case scan.outside:
		return IssueWait{Kind: BlockedKindOutsideEvent, Reason: scan.outsideReason, Recheck: scan.outsideRecheck}, true
	case scan.artifact != "":
		return IssueWait{Kind: BlockedKindArtifact, Reason: scan.artifact}, true
	}
	return IssueWait{}, false
}

// HoldIssueOnWait is the recording path's half of the move above
// (hivecommons/hive#29179, order-of-work step 2): a worker's blocked report
// that names a wait no open item can settle — a person's action, an outside
// event, a date or a missing file — puts repo#number on hold for it at once,
// instead of applying `blocked` first and waiting for the sweep's move. The
// label, the recorded wait and the note are exactly the move's, so a row held
// here and a row the sweep moved read the same.
//
// It reports false — nothing was written, and the caller keeps today's
// booking — when the item is closed or unreadable, or when the `blocked`
// label it already carries is a person's (their block is theirs, as the move
// leaves it) or cannot be attributed. An item that already carries `hold`
// only has its recorded wait refreshed: the label and the note are already
// there, and the newest report governs what the row says it waits on.
func (c *Client) HoldIssueOnWait(ctx context.Context, repo string, number int, wait IssueWait) bool {
	if c == nil || c.client == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return false
	}
	logger := c.nonNilLogger(nil)
	owner, name := c.splitRepo(repo)
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		logger.Warn("blocked report: could not read the issue to hold its wait", "repo", repo, "number", number, "error", err)
		return false
	}
	if !strings.EqualFold(issue.GetState(), "open") {
		return false
	}
	labels := extractLabels(issue.Labels)
	full := owner + "/" + name
	reason := cleanBlockedOwnerReason(wait.Reason)
	if labelPresent(labels, blockedWaitHoldLabel) {
		// Already held: the relay's label and note, or an earlier hold. Only
		// the recorded wait follows the newest report; the recheck lift still
		// refuses a hold a person applied or re-applied.
		_ = RecordHoldSource(HoldKindIssue, full, number, HoldSourceBlockedWait)
		if err := RecordBlockedWaitHold(full, number, blockedWaitHoldRecord{Kind: wait.Kind, Reason: reason, Recheck: wait.Recheck, HeldAt: time.Now().UTC()}); err != nil {
			logger.Warn("blocked report: could not record the held wait", "repo", repo, "number", number, "error", err)
		}
		return true
	}
	blocked := labelPresent(labels, BlockedLabel)
	if blocked {
		// The move's floor: only a block whose newest labeled event names the
		// hive itself is taken off. A person's block is theirs.
		actor, found, err := c.blockedLabelActor(ctx, repo, number)
		if err != nil || !found || (!c.isOwnBotLogin(actor) && !c.IsHiveAuthorLogin(actor)) {
			logger.Log(ctx, slog.LevelDebug, "blocked report: wait not held; the blocked label is not the hive's", "repo", repo, "number", number, "actor", actor, "error", err)
			return false
		}
	}
	if err := c.EnsureIssueLabel(ctx, full, blockedWaitHoldLabel, blockedWaitHoldLabelColor, blockedWaitHoldLabelDescription); err != nil {
		logger.Warn("blocked report: could not ensure the hold label for a wait", "repo", repo, "number", number, "error", err)
		return false
	}
	if err := c.AddLabels(ctx, full, number, []string{blockedWaitHoldLabel}); err != nil { // writeback:solicited the worker's own blocked report on this item
		logger.Warn("blocked report: could not hold a wait", "repo", repo, "number", number, "error", err)
		return false
	}
	c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
		WriteTarget{Repo: full, Number: number}, "label", blockedWaitHoldLabel)
	// The label is on: from here the item is held, so the local records, the
	// label swap and the note may fail without the report changing nothing.
	_ = RecordHoldSource(HoldKindIssue, full, number, HoldSourceBlockedWait)
	if err := RecordBlockedWaitHold(full, number, blockedWaitHoldRecord{Kind: wait.Kind, Reason: reason, Recheck: wait.Recheck, HeldAt: time.Now().UTC()}); err != nil {
		logger.Warn("blocked report: could not record the held wait", "repo", repo, "number", number, "error", err)
	}
	if blocked {
		if err := c.unblockIssue(ctx, full, number); err != nil {
			logger.Warn("blocked report: could not take the blocked label off a held wait", "repo", repo, "number", number, "error", err)
		}
	}
	// The note opens with blockedWaitHoldMarker, so a person reading the
	// thread can tell the hive's hold note from any other comment; one note
	// per hold, never re-posted by a later report, as the sweep's move above.
	if err := c.CreateIssueCommentBudgeted(ctx, full, number, blockedWaitHoldNote(wait.Kind, reason, wait.Recheck)); err != nil { // writeback:solicited the worker's own blocked report on this item
		logger.Warn("blocked report: held-wait note not posted", "repo", repo, "number", number, "error", err)
	}
	notifyItemRefresh(repo, number, false)
	logger.Info("blocked report: issue held for its wait", "repo", repo, "number", number, "kind", wait.Kind)
	return true
}

// nonNilLogger returns logger, or the client's own, or the default.
func (c *Client) nonNilLogger(logger *slog.Logger) *slog.Logger {
	if logger != nil {
		return logger
	}
	if c != nil && c.logger != nil {
		return c.logger
	}
	return slog.Default()
}
