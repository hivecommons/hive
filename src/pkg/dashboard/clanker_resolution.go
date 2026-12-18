package dashboard

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// Clanker MTTR and rework (hivecommons/hive#20604).
//
// The ledger joins events the hive already produces into one record per
// clanker PR:
//
//   - grab: the hub's task assignment of an issue to the clanker (the same
//     moment the relay_task_assigned audit row records);
//   - link: the clanker's task_complete that reported a verified PR for that
//     issue (the task-run log's pr_url);
//   - head: every stage-pass observation of the PR's head, with its CI and
//     review state (automerge.ContributorHeadSink), and every branch update
//     the hive performed on it;
//   - resolution: the merged ledger's first record of the merge, the audit
//     log's pr_closed, or the hive adopting the PR (the abandoned counter).
//
// MTTR is grab to merge. The grab is the merging clanker's own: the earliest
// assignment of the issue to that clanker within clankerGrabLookback before
// the PR was linked, so a task re-assigned to another clanker is credited to
// the clanker whose PR merged, measured from that clanker's grab, never from
// the first clanker's.
//
// A rework is a push by the clanker (a new head the hive did not push) after
// CI failed on the previous head, or while a review kickback stood against
// it. A head the hive pushed (update-branch, an in-place adoption push) is a
// rebase and never a rework.

const (
	clankerResolutionFileName = "clanker-resolution.json"
	clankerResolutionVersion  = 1
	// clankerGrabLookback bounds how far back an earlier grab of the same
	// issue by the same clanker still counts as the start: an offer the
	// clanker declined months ago is not the start of this PR's work.
	clankerGrabLookback = 30 * 24 * time.Hour
	// clankerHiveUpdateWindow is how long after a hive branch update the next
	// new head is attributed to the hive.
	clankerHiveUpdateWindow = 30 * time.Minute
	// clankerOpenRetention drops a PR record that never resolved.
	clankerOpenRetention = 180 * 24 * time.Hour
	// clankerMaxRecords caps the file; the oldest resolved records go first.
	clankerMaxRecords = 20000
	// clankerMaxGrabs caps the pending-grab map.
	clankerMaxGrabs = 20000
	// clankerPRRowsMax is how many per-PR rows the contributors API carries
	// per clanker (newest first).
	clankerPRRowsMax = 20
	// clankerBackfillWindow is how far back the audit and merged ledgers
	// reach (audit MaxAge), so how far back a backfilled link can still
	// learn its outcome.
	clankerBackfillWindow = auditMaxAgeDays * 24 * time.Hour
)

// PR states on a ledger record.
const (
	clankerPRStateOpen      = "open"
	clankerPRStateMerged    = "merged"
	clankerPRStateClosed    = "closed"
	clankerPRStateAbandoned = "abandoned"
)

// What one new head on a tracked PR was.
const (
	clankerPushPlain        = "push"
	clankerPushHiveRebase   = "hive_rebase"
	clankerPushReworkCI     = "rework_ci"
	clankerPushReworkReview = "rework_review"
)

// clankerResolutionPath overrides the ledger file in tests; "" means
// clanker-resolution.json under the contributors dir when it exists.
var clankerResolutionPath = ""

// ClankerPRRecord is one clanker PR on the ledger.
type ClankerPRRecord struct {
	Username   string    `json:"username"`
	Repo       string    `json:"repo"`
	PR         int       `json:"pr"`
	Issue      int       `json:"issue,omitempty"`
	GrabbedAt  time.Time `json:"grabbed_at"`
	LinkedAt   time.Time `json:"linked_at"`
	State      string    `json:"state"`
	ResolvedAt time.Time `json:"resolved_at,omitzero"`
	// ReworkTracked is false on a record backfilled from history: its
	// pushes were never observed, so it counts toward MTTR only.
	ReworkTracked bool `json:"rework_tracked,omitempty"`
	ReworkCI      int  `json:"rework_ci,omitempty"`
	ReworkReview  int  `json:"rework_review,omitempty"`
	Backfilled    bool `json:"backfilled,omitempty"`
	// Head is the last observed head, with what was seen on it. The flags
	// are sticky for the head; HeadInherited marks flags carried over a
	// hive rebase until the new head's own CI settles.
	Head          string `json:"head,omitempty"`
	HeadCIFailed  bool   `json:"head_ci_failed,omitempty"`
	HeadKickback  bool   `json:"head_kickback,omitempty"`
	HeadInherited bool   `json:"head_inherited,omitempty"`
	// KickbackAnswered: the standing kickback was already counted for a
	// push; it is not counted again until a new one is raised.
	KickbackAnswered bool `json:"kickback_answered,omitempty"`
	// HiveUpdatedFrom is the head the hive last updated the branch from.
	HiveUpdatedFrom string    `json:"hive_updated_from,omitempty"`
	HiveUpdatedAt   time.Time `json:"hive_updated_at,omitzero"`
}

// ClankerPRRow is the per-PR view on the contributors API.
type ClankerPRRow struct {
	Repo          string `json:"repo"`
	PR            int    `json:"pr"`
	Issue         int    `json:"issue,omitempty"`
	State         string `json:"state"`
	GrabbedAt     string `json:"grabbed_at"`
	ResolvedAt    string `json:"resolved_at,omitempty"`
	MTTRSeconds   int64  `json:"mttr_s,omitempty"`
	ReworkTracked bool   `json:"rework_tracked"`
	ReworkCI      int    `json:"rework_ci"`
	ReworkReview  int    `json:"rework_review"`
}

// ClankerStatsEntry is one clanker's stats plus its recent PRs, as the
// contributors API carries them.
type ClankerStatsEntry struct {
	spoke.ClankerStats
	PRs []ClankerPRRow `json:"prs,omitempty"`
}

// clankerHeadObservation is what one stage pass saw on a PR's head.
type clankerHeadObservation struct {
	Head      string
	CIFailed  bool
	CIPending bool
	// CIGreen: the pass knows CI passed on Head. Neither CIFailed nor
	// CIGreen means CI is unknown on this observation.
	CIGreen  bool
	Kickback bool
	// KickbackHead is the head the standing kickback was raised against,
	// when known.
	KickbackHead string
	HivePushed   bool
	At           time.Time
}

// setClankerKickback records the kickback state observed on head. A
// kickback is counted once: KickbackAnswered stays set while the same
// kickback stands (a GitHub change request stands across pushes until the
// reviewer re-reviews), and clears when none stands or one is raised
// against head itself.
func setClankerKickback(rec *ClankerPRRecord, o clankerHeadObservation, head string) {
	rec.HeadKickback = o.Kickback
	if !o.Kickback || (o.KickbackHead != "" && o.KickbackHead == head) {
		rec.KickbackAnswered = false
	}
}

// setClankerCI records the CI state observed on the record's head. A red is
// a fact about the head and stays; a red carried over a hive rebase
// (HeadInherited) is replaced only once the rebased head's CI is known.
func setClankerCI(rec *ClankerPRRecord, o clankerHeadObservation) {
	switch {
	case o.CIFailed:
		rec.HeadCIFailed, rec.HeadInherited = true, false
	case rec.HeadInherited && o.CIGreen:
		rec.HeadCIFailed, rec.HeadInherited = false, false
	}
}

// applyClankerHead folds one head observation into rec. It returns what the
// observation was when the head moved (clankerPush*; "" when it did not) and
// whether rec changed. Pure.
func applyClankerHead(rec *ClankerPRRecord, o clankerHeadObservation) (string, bool) {
	if o.Head == "" {
		return "", false
	}
	before := *rec
	if rec.Head == "" {
		rec.Head = o.Head
		setClankerCI(rec, o)
		setClankerKickback(rec, o, o.Head)
		return "", true
	}
	if o.Head == rec.Head {
		setClankerCI(rec, o)
		setClankerKickback(rec, o, rec.Head)
		return "", *rec != before
	}
	kind := classifyClankerPush(*rec, o)
	switch kind {
	case clankerPushHiveRebase:
		// A rebase answers nothing the clanker was asked: a standing
		// kickback carries over, and so does a red CI until the rebased
		// head's own CI is known.
		rec.HeadKickback = rec.HeadKickback || o.Kickback
		rec.HeadInherited = true
		setClankerCI(rec, o)
	default:
		if rec.ReworkTracked {
			switch kind {
			case clankerPushReworkCI:
				rec.ReworkCI++
			case clankerPushReworkReview:
				rec.ReworkReview++
			}
		}
		if kind == clankerPushReworkReview {
			rec.KickbackAnswered = true
		}
		rec.HeadCIFailed, rec.HeadInherited = o.CIFailed, false
		setClankerKickback(rec, o, o.Head)
	}
	rec.Head = o.Head
	rec.HiveUpdatedFrom, rec.HiveUpdatedAt = "", time.Time{}
	return kind, true
}

// classifyClankerPush says what a new head on rec was: the hive's rebase,
// a rework after a review kickback, a rework after a red CI, or a plain
// push. A push that answers both a fresh kickback and a red CI is one
// rework, counted as review: the kickback is the request the clanker was
// answering. A kickback already answered by an earlier push is not counted
// again, so a red CI behind it still counts as CI.
func classifyClankerPush(rec ClankerPRRecord, o clankerHeadObservation) string {
	if o.HivePushed {
		return clankerPushHiveRebase
	}
	if rec.HiveUpdatedFrom != "" && rec.HiveUpdatedFrom == rec.Head && !o.At.Before(rec.HiveUpdatedAt) && o.At.Sub(rec.HiveUpdatedAt) <= clankerHiveUpdateWindow {
		return clankerPushHiveRebase
	}
	switch {
	case rec.HeadKickback && !rec.KickbackAnswered:
		return clankerPushReworkReview
	case rec.HeadCIFailed:
		return clankerPushReworkCI
	}
	return clankerPushPlain
}

// clankerResolutionFile is the on-disk shape.
type clankerResolutionFile struct {
	Version int `json:"version"`
	// ReworkSince is when this hive started observing clanker pushes.
	ReworkSince  time.Time            `json:"rework_since"`
	BackfilledAt time.Time            `json:"backfilled_at,omitzero"`
	Grabs        map[string]time.Time `json:"grabs,omitempty"`
	PRs          []ClankerPRRecord    `json:"prs"`
}

// clankerLedger is the persistent ledger; build it with newClankerLedger.
type clankerLedger struct {
	mu           sync.Mutex
	path         string
	reworkSince  time.Time
	backfilledAt time.Time
	grabs        map[string]time.Time
	prs          map[string]*ClankerPRRecord
	fromDisk     bool
}

func clankerKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

func clankerGrabKey(user, repo string, issue int) string {
	return strings.ToLower(strings.TrimSpace(user)) + "|" + clankerKey(repo, issue)
}

// newClankerLedger loads path ("" keeps the ledger in memory). A fresh
// ledger starts rework tracking at now.
func newClankerLedger(path string, now time.Time) *clankerLedger {
	l := &clankerLedger{path: path, reworkSince: now.UTC(), grabs: map[string]time.Time{}, prs: map[string]*ClankerPRRecord{}}
	if path == "" {
		return l
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return l
	}
	var f clankerResolutionFile
	if json.Unmarshal(data, &f) != nil {
		return l
	}
	l.fromDisk = true
	if !f.ReworkSince.IsZero() {
		l.reworkSince = f.ReworkSince
	}
	l.backfilledAt = f.BackfilledAt
	for k, v := range f.Grabs {
		l.grabs[k] = v
	}
	for i := range f.PRs {
		rec := f.PRs[i]
		if rec.Repo == "" || rec.PR <= 0 || rec.Username == "" {
			continue
		}
		l.prs[clankerKey(rec.Repo, rec.PR)] = &rec
	}
	return l
}

func (l *clankerLedger) needsBackfill() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.backfilledAt.IsZero()
}

// NoteGrab records the clanker's assignment of an issue. The earliest grab
// within clankerGrabLookback is kept.
func (l *clankerLedger) NoteGrab(user, repo string, issue int, at time.Time) {
	if l == nil || strings.TrimSpace(user) == "" || strings.TrimSpace(repo) == "" || issue <= 0 {
		return
	}
	key := clankerGrabKey(user, repo, issue)
	l.mu.Lock()
	defer l.mu.Unlock()
	if prev, ok := l.grabs[key]; ok && !prev.After(at) && at.Sub(prev) <= clankerGrabLookback {
		return
	}
	l.grabs[key] = at.UTC()
	l.pruneLocked(at)
	l.persistLocked()
}

// LinkPR records that the clanker's completed task for repo#issue shipped
// prURL. assignedAt is the completing task's own assignment, the fallback
// grab. It reports whether a new record was created.
func (l *clankerLedger) LinkPR(user, repo string, issue int, prURL string, assignedAt, now time.Time) bool {
	prRepo, pr := parsePRURL(prURL)
	if l == nil || strings.TrimSpace(user) == "" || prRepo == "" || pr <= 0 {
		return false
	}
	key := clankerKey(prRepo, pr)
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.prs[key]; ok {
		return false
	}
	grab := assignedAt
	if issue > 0 && strings.TrimSpace(repo) != "" {
		gk := clankerGrabKey(user, repo, issue)
		if g, ok := l.grabs[gk]; ok && !g.After(now) && now.Sub(g) <= clankerGrabLookback && (grab.IsZero() || g.Before(grab)) {
			grab = g
		}
		delete(l.grabs, gk)
	}
	if grab.IsZero() || grab.After(now) {
		grab = now
	}
	l.prs[key] = &ClankerPRRecord{
		Username: strings.TrimSpace(user), Repo: prRepo, PR: pr, Issue: issue,
		GrabbedAt: grab.UTC(), LinkedAt: now.UTC(), State: clankerPRStateOpen, ReworkTracked: true,
	}
	l.pruneLocked(now)
	l.persistLocked()
	return true
}

// ObserveHead folds a stage-pass head observation into the PR's record; PRs
// no clanker linked, and resolved PRs, are ignored.
func (l *clankerLedger) ObserveHead(repo string, number int, o clankerHeadObservation) string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.prs[clankerKey(repo, number)]
	if !ok || rec.State != clankerPRStateOpen {
		return ""
	}
	kind, changed := applyClankerHead(rec, o)
	if changed {
		l.persistLocked()
	}
	return kind
}

// HiveBranchUpdated notes that the hive updated the PR's branch from
// fromHead: the next new head is the hive's.
func (l *clankerLedger) HiveBranchUpdated(repo string, number int, fromHead string, at time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.prs[clankerKey(repo, number)]
	if !ok || rec.State != clankerPRStateOpen {
		return
	}
	if fromHead == "" {
		// An unpinned update-branch was made against whatever head the
		// PR had: the last one the stage pass saw.
		fromHead = rec.Head
	}
	if fromHead == "" {
		return
	}
	rec.HiveUpdatedFrom, rec.HiveUpdatedAt = fromHead, at.UTC()
	l.persistLocked()
}

// Resolve records a PR's outcome. An adoption (abandoned) is final; a merge
// overrides a close (a reopened PR that then merged); a close only moves an
// open PR.
// HasPR reports whether the ledger has recorded a contributor task's PR for
// this repository and PR number. It is the durable half of the
// clanker-requested policy's relay-provenance check: the record survives the
// relay task's lease, so a relay PR is never parked or closed after its task
// ends (hivecommons/hive#23935).
func (l *clankerLedger) HasPR(repo string, number int) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.prs[clankerKey(repo, number)]
	return ok
}

// ClankerLedgerHasPR is the exported form of the ledger's HasPR, for the
// hive command's client wiring.
func (s *Server) ClankerLedgerHasPR(repo string, number int) bool {
	l := s.clankerLedger()
	if l == nil {
		return false
	}
	return l.HasPR(repo, number)
}

func (l *clankerLedger) Resolve(repo string, number int, state string, at time.Time) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.prs[clankerKey(repo, number)]
	if !ok || !clankerResolutionAllowed(rec.State, state) {
		return false
	}
	if at.IsZero() {
		at = time.Now()
	}
	rec.State, rec.ResolvedAt = state, at.UTC()
	l.persistLocked()
	return true
}

// Reopen returns an abandoned PR to open when the hive gives it back to its
// author (hivecommons/hive#25037). Any other state is left alone.
func (l *clankerLedger) Reopen(repo string, number int) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.prs[clankerKey(repo, number)]
	if !ok || rec.State != clankerPRStateAbandoned {
		return false
	}
	rec.State, rec.ResolvedAt = clankerPRStateOpen, time.Time{}
	l.persistLocked()
	return true
}

func clankerResolutionAllowed(from, to string) bool {
	switch to {
	case clankerPRStateAbandoned:
		// A merged PR stays merged: a late adoption report (the engine
		// reports second takeovers too) must not pull it out of MTTR.
		return from == clankerPRStateOpen || from == clankerPRStateClosed
	case clankerPRStateMerged:
		return from == clankerPRStateOpen || from == clankerPRStateClosed
	case clankerPRStateClosed:
		return from == clankerPRStateOpen
	}
	return false
}

// samplesLocked groups the resolved records by lowercased username.
func (l *clankerLedger) samplesLocked() map[string][]spoke.ClankerSample {
	out := map[string][]spoke.ClankerSample{}
	for _, rec := range l.prs {
		s, ok := clankerSample(*rec)
		if !ok {
			continue
		}
		u := strings.ToLower(rec.Username)
		out[u] = append(out[u], s)
	}
	return out
}

func clankerSample(rec ClankerPRRecord) (spoke.ClankerSample, bool) {
	switch rec.State {
	case clankerPRStateMerged:
		return spoke.ClankerSample{
			Outcome: spoke.ClankerOutcomeMerged, ResolvedAt: rec.ResolvedAt, MTTR: rec.ResolvedAt.Sub(rec.GrabbedAt),
			ReworkTracked: rec.ReworkTracked, ReworkCI: rec.ReworkCI, ReworkReview: rec.ReworkReview,
		}, true
	case clankerPRStateClosed, clankerPRStateAbandoned:
		return spoke.ClankerSample{Outcome: spoke.ClankerOutcomeClosed, ResolvedAt: rec.ResolvedAt}, true
	}
	return spoke.ClankerSample{}, false
}

// AllStats returns every clanker's stats keyed by lowercased username.
func (l *clankerLedger) AllStats(now time.Time) map[string]spoke.ClankerStats {
	out := map[string]spoke.ClankerStats{}
	if l == nil {
		return out
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for u, samples := range l.samplesLocked() {
		out[u] = spoke.SummarizeClankerStats(samples, now, l.reworkSince)
	}
	return out
}

// Rows lists a clanker's PRs, newest first (by resolution, then link), at
// most limit.
func (l *clankerLedger) Rows(user string, limit int) []ClankerPRRow {
	return l.RowsByUser(limit)[strings.ToLower(strings.TrimSpace(user))]
}

// RowsByUser is Rows for every clanker at once, keyed by lowercased
// username, in one pass over the ledger.
func (l *clankerLedger) RowsByUser(limit int) map[string][]ClankerPRRow {
	out := map[string][]ClankerPRRow{}
	if l == nil {
		return out
	}
	grouped := map[string][]ClankerPRRecord{}
	l.mu.Lock()
	for _, rec := range l.prs {
		u := strings.ToLower(rec.Username)
		grouped[u] = append(grouped[u], *rec)
	}
	l.mu.Unlock()
	for u, recs := range grouped {
		out[u] = clankerRows(recs, limit)
	}
	return out
}

// clankerRows renders recs newest first (by resolution, then link), at most
// limit.
func clankerRows(recs []ClankerPRRecord, limit int) []ClankerPRRow {
	sort.Slice(recs, func(i, j int) bool {
		a, b := clankerRecordTime(recs[i]), clankerRecordTime(recs[j])
		if !a.Equal(b) {
			return a.After(b)
		}
		return clankerKey(recs[i].Repo, recs[i].PR) < clankerKey(recs[j].Repo, recs[j].PR)
	})
	if limit > 0 && len(recs) > limit {
		recs = recs[:limit]
	}
	rows := make([]ClankerPRRow, 0, len(recs))
	for _, rec := range recs {
		row := ClankerPRRow{
			Repo: rec.Repo, PR: rec.PR, Issue: rec.Issue, State: rec.State,
			GrabbedAt:     rec.GrabbedAt.UTC().Format(time.RFC3339),
			ReworkTracked: rec.ReworkTracked, ReworkCI: rec.ReworkCI, ReworkReview: rec.ReworkReview,
		}
		if !rec.ResolvedAt.IsZero() {
			row.ResolvedAt = rec.ResolvedAt.UTC().Format(time.RFC3339)
		}
		if rec.State == clankerPRStateMerged {
			row.MTTRSeconds = int64(max(rec.ResolvedAt.Sub(rec.GrabbedAt), 0).Seconds())
		}
		rows = append(rows, row)
	}
	return rows
}

func clankerRecordTime(rec ClankerPRRecord) time.Time {
	if !rec.ResolvedAt.IsZero() {
		return rec.ResolvedAt
	}
	return rec.LinkedAt
}

// pruneLocked drops stale grabs and never-resolved records, then caps both
// maps. Caller holds l.mu.
func (l *clankerLedger) pruneLocked(now time.Time) {
	for k, at := range l.grabs {
		if now.Sub(at) > clankerGrabLookback {
			delete(l.grabs, k)
		}
	}
	if len(l.grabs) > clankerMaxGrabs {
		keys := make([]string, 0, len(l.grabs))
		for k := range l.grabs {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return l.grabs[keys[i]].Before(l.grabs[keys[j]]) })
		for _, k := range keys[:len(keys)-clankerMaxGrabs] {
			delete(l.grabs, k)
		}
	}
	for k, rec := range l.prs {
		if rec.State == clankerPRStateOpen && now.Sub(rec.LinkedAt) > clankerOpenRetention {
			delete(l.prs, k)
		}
	}
	if len(l.prs) > clankerMaxRecords {
		keys := make([]string, 0, len(l.prs))
		for k := range l.prs {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			return clankerRecordTime(*l.prs[keys[i]]).Before(clankerRecordTime(*l.prs[keys[j]]))
		})
		for _, k := range keys[:len(keys)-clankerMaxRecords] {
			delete(l.prs, k)
		}
	}
}

func (l *clankerLedger) persistLocked() {
	if l.path == "" {
		return
	}
	f := clankerResolutionFile{Version: clankerResolutionVersion, ReworkSince: l.reworkSince, BackfilledAt: l.backfilledAt, Grabs: l.grabs}
	keys := make([]string, 0, len(l.prs))
	for k := range l.prs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f.PRs = append(f.PRs, *l.prs[k])
	}
	data, err := json.Marshal(f)
	if err != nil {
		return
	}
	if err := writeFileAtomicUnique(l.path, data); err != nil {
		slog.Error("clanker resolution ledger write failed", "error", err)
	}
}

// clankerBackfillInput is the history a first boot folds in.
type clankerBackfillInput struct {
	// Runs are task-run log records (completions carry the verified PR).
	Runs []TaskRunRecord
	// Assigns are relay_task_assigned audit entries (the grabs).
	Assigns []AuditEntry
	// Merged are merged-ledger entries; Closed are pr_closed audit entries.
	Merged []MergedLedgerEntry
	Closed []AuditEntry
	// Abandoned is the set of clankerKey(repo, pr) the hive adopted.
	Abandoned map[string]time.Time
	// Qualify maps a short audit repo onto owner/repo.
	Qualify func(string) string
}

// backfill folds history in once: every completed run that shipped a
// verified PR becomes a record (ReworkTracked false: its pushes were never
// observed), its grab the earliest relay_task_assigned of the issue by the
// same clanker within the lookback (else the run's own start), its outcome
// whatever the merged ledger, the audit log and the abandoned records know.
// A link older than the audit window whose outcome is unknown is skipped.
// It returns the number of records added.
func (l *clankerLedger) backfill(in clankerBackfillInput, now time.Time) int {
	if l == nil {
		return 0
	}
	qualify := in.Qualify
	if qualify == nil {
		qualify = func(s string) string { return s }
	}
	assigned := map[string][]time.Time{}
	for _, e := range in.Assigns {
		at, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil || e.Target <= 0 || e.Repo == "" || e.User == "" {
			continue
		}
		k := clankerGrabKey(e.User, qualify(e.Repo), e.Target)
		assigned[k] = append(assigned[k], at.UTC())
	}
	merged := map[string]time.Time{}
	for _, e := range in.Merged {
		merged[clankerKey(e.Repo, e.Number)] = e.MergedAt
	}
	closed := map[string]time.Time{}
	for _, e := range in.Closed {
		at, err := time.Parse(time.RFC3339, e.Timestamp)
		if err != nil || e.Repo == "" {
			continue
		}
		number := e.Target
		if number <= 0 {
			number, _ = strconv.Atoi(parseAuditDetailAttrs(e.Detail)["number"])
		}
		if number > 0 {
			closed[clankerKey(qualify(e.Repo), number)] = at.UTC()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	added := 0
	for _, run := range in.Runs {
		if run.Outcome != outcomeCompleted || run.PRURL == "" || run.Username == "" {
			continue
		}
		prRepo, pr := parsePRURL(run.PRURL)
		if prRepo == "" || pr <= 0 {
			continue
		}
		// A fix-pr or review task names the PR itself: not an issue grab.
		if strings.EqualFold(prRepo, run.Repo) && pr == run.Number {
			continue
		}
		key := clankerKey(prRepo, pr)
		if _, ok := l.prs[key]; ok {
			continue
		}
		linked, err := time.Parse(time.RFC3339, run.TS)
		if err != nil {
			continue
		}
		grab := linked.Add(-time.Duration(run.DurationS * float64(time.Second)))
		for _, at := range assigned[clankerGrabKey(run.Username, run.Repo, run.Number)] {
			if at.Before(grab) && !at.After(linked) && linked.Sub(at) <= clankerGrabLookback {
				grab = at
			}
		}
		rec := &ClankerPRRecord{
			Username: run.Username, Repo: prRepo, PR: pr, Issue: run.Number,
			GrabbedAt: grab.UTC(), LinkedAt: linked.UTC(), State: clankerPRStateOpen, Backfilled: true,
		}
		switch {
		case !in.Abandoned[key].IsZero():
			rec.State, rec.ResolvedAt = clankerPRStateAbandoned, in.Abandoned[key]
		case !merged[key].IsZero():
			rec.State, rec.ResolvedAt = clankerPRStateMerged, merged[key]
		case !closed[key].IsZero():
			rec.State, rec.ResolvedAt = clankerPRStateClosed, closed[key]
		case now.Sub(linked) > clankerBackfillWindow:
			continue
		}
		l.prs[key] = rec
		added++
	}
	l.backfilledAt = now.UTC()
	l.pruneLocked(now)
	l.persistLocked()
	return added
}

// clankerLedger returns the server's ledger, building (and on first boot
// backfilling) it on first use.
func (s *Server) clankerLedger() *clankerLedger {
	if s == nil {
		return nil
	}
	s.clankerOnce.Do(func() {
		path := clankerResolutionPath
		if path == "" {
			if dir := getContributorsDir(); dir != "" {
				if _, err := os.Stat(dir); err == nil {
					path = filepath.Join(dir, clankerResolutionFileName)
				}
			}
		}
		now := time.Now()
		l := newClankerLedger(path, now)
		if l.needsBackfill() {
			added := l.backfill(s.clankerBackfillInput(now), now)
			if s.logger != nil {
				s.logger.Info("clanker resolution ledger backfilled", "records", added, "rework_since", l.reworkSince.Format(time.RFC3339))
			}
		}
		s.clanker = l
	})
	return s.clanker
}

// clankerBackfillInput gathers the history the first boot folds in.
func (s *Server) clankerBackfillInput(now time.Time) clankerBackfillInput {
	in := clankerBackfillInput{Abandoned: map[string]time.Time{}, Qualify: s.mergedRepoQualifier()}
	runPath := taskRunLogPath
	if s.contributeHub != nil {
		runPath = s.contributeHub.taskRunLogPath()
	}
	for _, p := range []string{runPath + ".1", runPath} {
		if runs, err := readTaskRunsForUser(p, "", 0, 0); err == nil {
			in.Runs = append(in.Runs, runs...)
		}
	}
	if s.audit != nil {
		in.Assigns = s.audit.ActionsWithPrefixSince(time.Time{}, "relay_task_assigned", "")
		in.Assigns = append(in.Assigns, s.audit.RecentWithPrefixSince(time.Time{}, "relay_task_assigned")...)
		in.Closed = s.audit.ActionsWithPrefixSince(time.Time{}, github.AuditActionPRClosed, "")
		in.Closed = append(in.Closed, s.audit.RecentWithPrefixSince(time.Time{}, github.AuditActionPRClosed)...)
	}
	if ml := s.mergedLedger(); ml != nil {
		in.Merged = ml.Since(time.Time{}, now)
	}
	for _, p := range listContributorProfiles() {
		for _, a := range p.AbandonedPRs {
			at, err := time.Parse(time.RFC3339, a.At)
			if err != nil {
				at = now
			}
			in.Abandoned[clankerKey(a.Repo, a.PR)] = at.UTC()
		}
	}
	return in
}

// noteClankerMerged is the merged ledger's new-merge observer.
func (s *Server) noteClankerMerged(e MergedLedgerEntry) {
	s.clankerLedger().Resolve(e.Repo, e.Number, clankerPRStateMerged, e.MergedAt)
}

// noteClankerClosedAudit is the audit log's pr_closed observer.
func (s *Server) noteClankerClosedAudit(e AuditEntry) {
	if e.Action != github.AuditActionPRClosed || e.Repo == "" {
		return
	}
	number := e.Target
	if number <= 0 {
		number, _ = strconv.Atoi(parseAuditDetailAttrs(e.Detail)["number"])
	}
	if number <= 0 {
		return
	}
	at, err := time.Parse(time.RFC3339, e.Timestamp)
	if err != nil {
		at = time.Now()
	}
	s.clankerLedger().Resolve(s.mergedRepoQualifier()(e.Repo), number, clankerPRStateClosed, at)
}

// clankerStatsByUser returns every clanker's stats (lowercased username).
func (s *Server) clankerStatsByUser(now time.Time) map[string]spoke.ClankerStats {
	return s.clankerLedger().AllStats(now)
}

// clankerStatsFor returns username's stats, nil when the clanker has no
// resolved PR on this hive.
func clankerStatsFor(all map[string]spoke.ClankerStats, username string) *spoke.ClankerStats {
	st, ok := all[strings.ToLower(strings.TrimSpace(username))]
	if !ok || st.Empty() {
		return nil
	}
	return &st
}

// isClankerIssueTask reports whether a task assignment is an issue grab
// (not a fix-pr, review or external task).
func isClankerIssueTask(t *WSTaskAssign) bool {
	return t != nil && t.Number > 0 && t.Repo != "" && (t.Kind == "" || t.Kind == "issue")
}

// noteClankerGrab records an issue assignment for the MTTR start.
func (h *ContributeWSHub) noteClankerGrab(user string, t *WSTaskAssign, at time.Time) {
	if h == nil || h.server == nil || !isClankerIssueTask(t) {
		return
	}
	h.server.clankerLedger().NoteGrab(user, t.Repo, t.Number, at)
}

// noteClankerPRLinked records the verified PR a completed issue task shipped.
func (h *ContributeWSHub) noteClankerPRLinked(user string, t *WSTaskAssign, prURL string, assignedAt time.Time) {
	if h == nil || h.server == nil || prURL == "" || !isClankerIssueTask(t) {
		return
	}
	if h.server.clankerLedger().LinkPR(user, t.Repo, t.Number, prURL, assignedAt, time.Now()) {
		h.server.resolveLateClankerLink(user, prURL)
	}
}

// resolveLateClankerLink settles a PR whose outcome was recorded before the
// clanker's task_complete linked it (a slow relay, a fast merge): the
// merged ledger's and the abandoned recorder's hooks fired before there
// was a record to resolve.
func (s *Server) resolveLateClankerLink(user, prURL string) {
	repo, pr := parsePRURL(prURL)
	if repo == "" || pr <= 0 {
		return
	}
	ledger := s.clankerLedger()
	if p := findContributor(user); p != nil {
		for _, a := range p.AbandonedPRs {
			if clankerKey(a.Repo, a.PR) != clankerKey(repo, pr) {
				continue
			}
			at, err := time.Parse(time.RFC3339, a.At)
			if err != nil {
				at = time.Now()
			}
			ledger.Resolve(repo, pr, clankerPRStateAbandoned, at)
			return
		}
	}
	if e, ok := s.mergedLedger().Entry(repo, pr); ok {
		ledger.Resolve(repo, pr, clankerPRStateMerged, e.MergedAt)
	}
}

// ContributorHead implements automerge.ContributorHeadSink.
func (h *ContributeWSHub) ContributorHead(_ context.Context, ch automerge.ContributorHead) {
	if h == nil || h.server == nil {
		return
	}
	kind := h.server.clankerLedger().ObserveHead(ch.Repo, ch.Number, clankerHeadObservation{
		Head: ch.HeadSHA, CIFailed: ch.CIFailed, CIPending: ch.CIPending, CIGreen: ch.CIGreen,
		Kickback: ch.ReviewKickback, KickbackHead: ch.KickbackHead, HivePushed: ch.HivePushed, At: ch.At,
	})
	if kind != "" && kind != clankerPushPlain && h.logger != nil {
		h.logger.Info("[contribute-ws] clanker PR head moved", "repo", ch.Repo, "pr", ch.Number, "author", ch.Author, "head", ch.HeadSHA, "kind", kind)
	}
}

// HiveBranchUpdated implements automerge.ContributorHeadSink.
func (h *ContributeWSHub) HiveBranchUpdated(_ context.Context, repo string, number int, fromHead string, at time.Time) {
	if h == nil || h.server == nil {
		return
	}
	h.server.clankerLedger().HiveBranchUpdated(repo, number, fromHead, at)
}

var _ automerge.ContributorHeadSink = (*ContributeWSHub)(nil)

// NoteHiveBranchUpdated is the GitHub client's update-branch observer
// (github.Client.SetBranchUpdatedHook): every base sync the hive makes on
// a clanker PR, whichever path made it, is a rebase and not a rework.
func (s *Server) NoteHiveBranchUpdated(repo string, number int, fromHead string, at time.Time) {
	if s == nil {
		return
	}
	s.clankerLedger().HiveBranchUpdated(s.mergedRepoQualifier()(repo), number, fromHead, at)
}
