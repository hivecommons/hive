package dashboard

import (
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Decisions made on the forge, recorded beside the adjudicator's
// recommendations so the track record rests on the cases people really
// decided (hivecommons/hive#28820). Before this, a merge, a close or a
// maintainer command on the forge ended the case as "no decision to
// compare", and a revert of a merged change was not seen at all.
//
// The record stays forge-neutral: what arrives here is a repository, an item
// id, a login and an instant, all compared opaquely. The GitHub-specific
// reading of a delivery lives in pkg/github (webhook_forge_decisions.go);
// a merge's attribution arrives through the merged ledger, which every forge
// path already feeds.
//
// Every leg goes through Track.DecidedKnown, which drops a decision on an
// item the record holds nothing for — a repository merges and closes all
// day, and only the items the adjudicator was offered count — and nothing
// here decides anything: the recommendations stay in shadow mode.

// forgeDecisionBotMarker tail- and head-marks a login that is automation
// rather than a person, the same shapes mergedAuthorKind reads.
func forgeDecisionBotMarker(login string) bool {
	login = strings.TrimSpace(login)
	return strings.HasSuffix(strings.ToLower(login), "[bot]") || strings.HasPrefix(strings.ToLower(login), "app/")
}

// noteAdjudicatorForgeMerge is the merged ledger's new-entry observer for
// the track record. A person merging a change decided to take it, so the
// merge counts as their approval with their name and the merge's own
// instant. The hive's own automatic merge — and any other bot's, or a merge
// whose merger was not read — decided nothing a person agreed with: it ends
// the case as merged with nobody's name on it, which the report counts as
// no decision to compare, never as agreement.
func (s *Server) noteAdjudicatorForgeMerge(e MergedLedgerEntry) {
	if s == nil || e.Number <= 0 || strings.TrimSpace(e.Repo) == "" {
		return
	}
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	at := e.MergedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	o := adjudication.Outcome{Decision: adjudication.DecisionMerged, At: at}
	if by := strings.TrimSpace(e.MergedBy); by != "" && by != MergedByHive && !forgeDecisionBotMarker(by) {
		o.By, o.Means = by, adjudication.Approve
	}
	s.logTrackWrite(track.DecidedKnown(s.canonicalLaneRepo(e.Repo), strconv.Itoa(e.Number), o))
	s.noteAdjudicatorForgeRevertText(e.Repo, e.Number, e.Title, "", at)
}

// noteAdjudicatorForgeRevertText marks the cases a merged pull request's
// text names as reverted (`Reverts #N`, GitHub's Revert button quoting the
// original's number) as taken back at the revert's own merge instant. A
// revert that names a commit SHA alone cannot be resolved to an item here;
// the delivery path (adjudicatorNoteForgeRevert) reads the body too, and a
// revert that names nothing is the same accepted limit the review-evidence
// linker lives with.
func (s *Server) noteAdjudicatorForgeRevertText(repo string, number int, title, body string, at time.Time) {
	if !evidence.LooksLikeRevert(title, body) {
		return
	}
	targets := evidence.ParseRevertTargets(repo, number, title, body)
	if len(targets.PRs) == 0 {
		return
	}
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	repo = s.canonicalLaneRepo(repo)
	for _, n := range targets.PRs {
		s.logTrackWrite(track.Reverted(repo, strconv.Itoa(n), at))
	}
}

// adjudicatorNoteForgeRevert records a merged revert a webhook delivery
// reported — the fuller read of the two, because the delivery carries the
// body the merged ledger does not (`Reverts owner/repo#N`), and it runs
// beside the review-evidence linker that already parses the same delivery.
func (s *Server) adjudicatorNoteForgeRevert(r github.WebhookRevert) {
	if s == nil || r.Number <= 0 || len(r.Targets) == 0 {
		return
	}
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	repo := s.canonicalLaneRepo(r.Repo)
	for _, n := range r.Targets {
		s.logTrackWrite(track.Reverted(repo, strconv.Itoa(n), r.At))
	}
}

// adjudicatorNoteForgeClosed records a person's close read off the forge:
// a pull request closed without merging, or an issue closed, by a person
// the delivery names. It amounts to closing the item, with their name and
// the close's own instant; the hive's own closes never reach here (the
// sender is not a person), so they stay without a name, as the hive's own
// automatic merges do.
func (s *Server) adjudicatorNoteForgeClosed(c github.WebhookClosed) {
	if s == nil || c.Number <= 0 || strings.TrimSpace(c.Repo) == "" || strings.TrimSpace(c.By) == "" {
		return
	}
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	at := c.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	s.logTrackWrite(track.DecidedKnown(s.canonicalLaneRepo(c.Repo), strconv.Itoa(c.Number), adjudication.Outcome{
		By: c.By, Decision: adjudication.DecisionClosed, Means: adjudication.Close, At: at}))
}

// forgeCommandMeans is what a maintainer's `/hive` command on the forge
// amounts to, the same recommendations the dashboard's row actions map to.
// `/hive done` — the owner did a step only they could do — decides nothing
// that compares, so it carries no meaning; the decision is still recorded
// with the person's name and the time.
var forgeCommandMeans = map[string]adjudication.Recommendation{
	"approve":  adjudication.Approve,
	"decision": adjudication.SendBack,
	"note":     adjudication.SendBack,
	"fixed":    adjudication.Close,
	"close":    adjudication.Close,
	"hold":     adjudication.Hold,
}

// AdjudicatorNoteForgeCommand records a maintainer's `/hive` command read
// off the forge by the un-park sweep, with their name and the time the
// hive answered it. Events that name no command — a decision made through
// the dashboard — are already recorded as the operator action they are and
// are left alone here.
func (s *Server) AdjudicatorNoteForgeCommand(event github.IssueUnparkEvent, at time.Time) {
	if s == nil || event.Number <= 0 || strings.TrimSpace(event.Repo) == "" || strings.TrimSpace(event.Actor) == "" {
		return
	}
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	command := strings.ToLower(strings.TrimSpace(event.Command))
	if command == "" {
		return
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	s.logTrackWrite(track.DecidedKnown(s.canonicalLaneRepo(event.Repo), strconv.Itoa(event.Number), adjudication.Outcome{
		By: event.Actor, Decision: command, Means: forgeCommandMeans[command], Note: event.Decision, At: at}))
}

// AdjudicatorNoteForgeChangeRequest records a maintainer's answer recorded
// against a pull request head: a trusted review, a typed `/hive decision`,
// a `/hive approve` that released a hold, or a stage label moved by hand —
// the record every lane already reads. A delegated record is the hive's own
// direction for a person who clicked "Let hive decide", not that person's
// answer, and is not counted as one.
func (s *Server) AdjudicatorNoteForgeChangeRequest(req review.HumanChangeRequest) {
	if s == nil || req.Number <= 0 || strings.TrimSpace(req.Repo) == "" || strings.TrimSpace(req.Actor) == "" || req.Delegated {
		return
	}
	track := s.adjudicatorTrack()
	if track == nil {
		return
	}
	means := adjudication.SendBack
	if req.IsApproval() {
		means = adjudication.Approve
	}
	at := req.CommentedAt
	if at.IsZero() {
		at = req.RecordedAt
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	s.logTrackWrite(track.DecidedKnown(s.canonicalLaneRepo(req.Repo), strconv.Itoa(req.Number), adjudication.Outcome{
		By: req.Actor, Decision: req.Source, Means: means, At: at}))
}
