package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/rebasemerge"
)

// Rework queue card on /contribute Operations (hivecommons/hive#23601).
//
// Fleet work → Reworking PRs lists only the repairs an agent is running now,
// and the Issue lifecycle card filed a PR sent back to its author under
// Reviewing, so a PR returned for CI, a conflict or a rebase and not yet picked
// up showed nowhere as rework. This card lists every open PR at a rework stage
// (070 fixing, 071 needs-author, 072 returned-to-contributor, 074
// adopted-by-hive) from the memoised stage tracker, which already carries who
// owes the fix, why, the nudges and the adoption clock; the fleet snapshot and
// the status payload's busy agents say who is actually on it now. Read-only;
// it adds no GitHub call and stores nothing.

// Rework queue groups, in render order.
const (
	// reworkGroupOperator: 071 / 072 waiting on an operator decision (adoption
	// is blocked so the hive will not take over on its own), with nobody
	// running a fix yet.
	reworkGroupOperator = "operator"
	// reworkGroupWaiting: 071 / 072 and nobody has a new commit up or a fix
	// session running.
	reworkGroupWaiting = "waiting"
	// reworkGroupReworking: 071 / 072 with a commit pushed after the return,
	// or a fix-pr / rework session running on the PR.
	reworkGroupReworking = "reworking"
	// reworkGroupHive: 070 (hive PR, hive fixing) and 074 (adopted by hive).
	reworkGroupHive = "hive"
)

var reworkGroupOrder = []string{reworkGroupOperator, reworkGroupWaiting, reworkGroupReworking, reworkGroupHive}

var reworkGroupLabel = map[string]string{ // #nosec G101 -- display labels for the card's groups ("Waiting on author"), not credentials
	reworkGroupOperator:  "Waiting on operator",
	reworkGroupWaiting:   "Waiting on author",
	reworkGroupReworking: "Reworking",
	reworkGroupHive:      "Hive fixing",
}

// Why a PR came back (ContributeReworkRow.Why).
const (
	reworkWhyCIFailed  = "ci_failed"
	reworkWhyConflicts = "conflicts"
	reworkWhyRebase    = "needs_rebase"
	reworkWhyChanges   = "changes_requested"
	reworkWhySignoff   = "signoff"
	reworkWhyOther     = "other"
)

// Parties on a rework row (ContributeReworkParty.Kind / ContributeReworkAgent.Kind).
const (
	reworkPartyHive    = "hive"
	reworkPartyClanker = "clanker"
	reworkPartyPerson  = "person"
)

// Author presence on a rework row.
const (
	reworkPresenceOnline  = "online"
	reworkPresenceOffline = "offline"
	reworkPresenceUnknown = "unknown"
)

// maxReworkRowsPerGroup bounds each group's list like the lifecycle card's
// rungs; Count still carries the true total.
const maxReworkRowsPerGroup = maxTriageIssuesPerLevel

// ContributeReworkParty is who owes the fix: the PR's author (a contributor's
// clanker or a person) or the hive once the PR is the hive's to fix.
type ContributeReworkParty struct {
	Kind  string `json:"kind"`
	Login string `json:"login,omitempty"`
}

// ContributeReworkAgent is who is actually running the fix right now, which
// can differ from who owes it: the author's relay, another contributor's
// clanker the fix was rerouted to, or one of the hive's own agents.
type ContributeReworkAgent struct {
	Kind  string `json:"kind"`
	Login string `json:"login,omitempty"`
	// Hive is the contributor's hive (its contributor ID) for a clanker.
	Hive string `json:"hive,omitempty"`
	// Agent is the hive agent's name for one of the hive's own agents.
	Agent   string `json:"agent,omitempty"`
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`
	// TaskID is the Fleet work row running the fix, when one is listed there.
	TaskID string     `json:"task_id,omitempty"`
	Since  *time.Time `json:"since,omitempty"`
}

// ContributeReworkRow is one open PR at a rework stage.
type ContributeReworkRow struct {
	Repo       string `json:"repo"`
	Number     int    `json:"number"`
	Title      string `json:"title,omitempty"`
	URL        string `json:"url,omitempty"`
	Author     string `json:"author,omitempty"`
	AuthorKind string `json:"author_kind,omitempty"`
	// Issues are the issues the PR closes (closing references only).
	Issues     []StageTrackerLinkedIssue `json:"issues,omitempty"`
	Stage      int                       `json:"stage"`
	StageLabel string                    `json:"stage_label,omitempty"`
	Group      string                    `json:"group"`
	OwedBy     ContributeReworkParty     `json:"owed_by"`
	// Reworker is nil while nobody is running a fix.
	Reworker *ContributeReworkAgent `json:"reworker,omitempty"`
	// Why is one of the reworkWhy* codes, WhyText its words, ChecksFailing
	// the failing checks on the current head when CI is red.
	Why           string   `json:"why"`
	WhyText       string   `json:"why_text"`
	ChecksFailing []string `json:"checks_failing,omitempty"`
	Caption       string   `json:"caption,omitempty"`
	// Since is when the fix was asked for (the rework request, else the
	// stage entry); Nudges how many nudges went out.
	Since       *time.Time `json:"since,omitempty"`
	Nudges      int        `json:"nudges,omitempty"`
	LastNudgeAt *time.Time `json:"last_nudge_at,omitempty"`
	// TakeoverAt is when the hive takes the PR over on its own; TakeoverDue
	// is true once that time has come (the next sweep adopts).
	TakeoverAt  *time.Time `json:"takeover_at,omitempty"`
	TakeoverDue bool       `json:"takeover_due,omitempty"`
	// AdoptionBlocked is the tracker's adoption.blocked_by reason when the
	// hive will not take the PR over on its own; AdoptionBlockedText is its
	// plain-words reason, DecisionQuestion and DecisionOptions come from the
	// tracker's decision_needed.
	AdoptionBlocked     string   `json:"adoption_blocked,omitempty"`
	AdoptionBlockedText string   `json:"adoption_blocked_text,omitempty"`
	DecisionQuestion    string   `json:"decision_question,omitempty"`
	DecisionOptions     []string `json:"decision_options,omitempty"`
	// Presence is the author's presence: online, offline or unknown.
	Presence string `json:"presence,omitempty"`
	// ReworkState is the tracker's rework pickup state (requested,
	// acknowledged, in_progress, pushed), when the row has one.
	ReworkState string     `json:"rework_state,omitempty"`
	ReworkSince *time.Time `json:"rework_since,omitempty"`
	// AdoptNow mirrors the tracker's Adopt now offer for an owner.
	AdoptNow bool `json:"adopt_now,omitempty"`
}

// contributeReworkGroup is one group of the card.
type contributeReworkGroup struct {
	Group string                `json:"group"`
	Label string                `json:"label"`
	Count int                   `json:"count"`
	Rows  []ContributeReworkRow `json:"rows"`
}

// contributeReworkSnapshot is GET /api/contribute/rework. Available is false
// while the hive has no stage tracker to read (no status yet).
type contributeReworkSnapshot struct {
	Available bool                    `json:"available"`
	Groups    []contributeReworkGroup `json:"groups"`
	Total     int                     `json:"total"`
}

// isReworkTrackerStage reports whether a PR row's stage is a rework stage.
func isReworkTrackerStage(stage int) bool {
	switch stage {
	case trackerNumberFixing, trackerNumberNeedsAuthor, trackerNumberReturned, trackerNumberAdopted:
		return true
	}
	return false
}

// contributeReworkRows projects the tracker rows at a rework stage. fleet
// names the contributor sessions running now; workers the hive's own busy
// agents (stageTrackerWorkersFromStatus); allow, when set, keeps only the
// repositories it accepts. Pure: everything it reads is passed in.
func contributeReworkRows(items []StageTrackerItem, fleet FleetSnapshot, workers map[string]stageTrackerWorker, allow func(repo string) bool) []ContributeReworkRow {
	var rows []ContributeReworkRow
	for _, it := range items {
		// An adopted original folded into the hive's copy is one logical PR
		// with that copy; the copy's row speaks for it.
		if it.Kind != "pr" || !isReworkTrackerStage(it.Stage) || it.SupersededBy != 0 {
			continue
		}
		if allow != nil && !allow(it.Repo) {
			continue
		}
		rows = append(rows, reworkRowFor(it, fleet, workers))
	}
	return rows
}

// buildContributeReworkQueue groups rows for the card: every group present,
// longest wait first, each list capped while Count keeps the true total.
func buildContributeReworkQueue(rows []ContributeReworkRow) contributeReworkSnapshot {
	byGroup := map[string][]ContributeReworkRow{}
	for _, row := range rows {
		byGroup[row.Group] = append(byGroup[row.Group], row)
	}
	snap := contributeReworkSnapshot{Available: true, Groups: make([]contributeReworkGroup, 0, len(reworkGroupOrder))}
	for _, g := range reworkGroupOrder {
		list := byGroup[g]
		sortReworkRows(list)
		count := len(list)
		if len(list) > maxReworkRowsPerGroup {
			list = list[:maxReworkRowsPerGroup]
		}
		if list == nil {
			list = []ContributeReworkRow{}
		}
		snap.Groups = append(snap.Groups, contributeReworkGroup{Group: g, Label: reworkGroupLabel[g], Count: count, Rows: list})
		snap.Total += count
	}
	return snap
}

// emptyContributeReworkSnapshot is the card's shape with nothing to read.
func emptyContributeReworkSnapshot() contributeReworkSnapshot {
	snap := buildContributeReworkQueue(nil)
	snap.Available = false
	return snap
}

// sortReworkRows puts the longest wait first, then repo and number.
func sortReworkRows(rows []ContributeReworkRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].Since, rows[j].Since
		if a != nil && b != nil && !a.Equal(*b) {
			return a.Before(*b)
		}
		if (a == nil) != (b == nil) {
			return a != nil
		}
		if rows[i].Repo != rows[j].Repo {
			return rows[i].Repo < rows[j].Repo
		}
		return rows[i].Number < rows[j].Number
	})
}

// reworkRowFor builds one row.
func reworkRowFor(it StageTrackerItem, fleet FleetSnapshot, workers map[string]stageTrackerWorker) ContributeReworkRow {
	row := ContributeReworkRow{
		Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL,
		Author: it.Author, AuthorKind: it.AuthorKind,
		Stage: it.Stage, StageLabel: it.StageLabel, Caption: it.Caption,
		Since: it.StageSince, Nudges: it.NudgeCount, LastNudgeAt: it.LastNudgeAt,
	}
	for _, li := range it.LinkedIssues {
		if li.Via == "" {
			row.Issues = append(row.Issues, li)
		}
	}
	if it.ClosedIssue != nil && len(row.Issues) == 0 {
		row.Issues = append(row.Issues, *it.ClosedIssue)
	}
	row.Why, row.WhyText, row.ChecksFailing = reworkWhy(it)
	if rw := it.Rework; rw != nil {
		row.ReworkState, row.ReworkSince = rw.State, rw.Since
		if rw.RequestedAt != nil {
			row.Since = rw.RequestedAt
		}
	}
	if row.Nudges == 0 && it.Adoption != nil {
		row.Nudges = it.Adoption.Nudges
	}
	row.Reworker = reworkAgentOn(it, fleet, workers)
	hiveStage := it.Stage == trackerNumberFixing || it.Stage == trackerNumberAdopted
	if hiveStage {
		row.OwedBy = ContributeReworkParty{Kind: reworkPartyHive}
		row.Group = reworkGroupHive
		return row
	}
	row.OwedBy = reworkAuthorParty(it)
	row.Presence = reworkPresence(it)
	row.TakeoverAt, row.TakeoverDue = reworkTakeover(it)
	reworkApplyAdoptionBlock(&row, it)
	if it.Takeover != nil {
		row.AdoptNow = it.Takeover.AdoptNow
	}
	row.Group = reworkGroupFor(row)
	return row
}

// reworkApplyAdoptionBlock fills the blocked-adoption reason and the
// operator's decision_needed prompt/options when automatic adoption is blocked.
func reworkApplyAdoptionBlock(row *ContributeReworkRow, it StageTrackerItem) {
	if it.Adoption == nil || it.Adoption.BlockedBy == "" {
		return
	}
	row.AdoptionBlocked = it.Adoption.BlockedBy
	row.AdoptionBlockedText = reworkAdoptionBlockedText(it.Adoption.BlockedBy, it.Adoption.Policy)
	if it.DecisionNeeded != nil {
		row.DecisionQuestion = strings.TrimSpace(it.DecisionNeeded.Question)
		row.DecisionOptions = reworkDecisionOptions(it.DecisionNeeded)
	}
}

// reworkGroupFor classifies a 071 / 072 row into Reworking, Waiting on
// operator (the tracker says the operator must settle the adoption hold),
// or Waiting on author. A hold the tracker does not ask the operator about
// (operator-admission, human-claim, covered-by-open-pr) stays Waiting on
// author: the operator has already decided or the wait belongs to someone
// else.
func reworkGroupFor(row ContributeReworkRow) string {
	switch {
	case row.Reworker != nil || row.ReworkState == reworkStateInProgress || row.ReworkState == reworkStatePushed:
		return reworkGroupReworking
	case row.AdoptionBlocked != "" && row.DecisionQuestion != "":
		return reworkGroupOperator
	default:
		return reworkGroupWaiting
	}
}

// reworkAuthorParty is the author who owes the fix on a 071 / 072 row.
func reworkAuthorParty(it StageTrackerItem) ContributeReworkParty {
	login := it.Author
	if it.Adoption != nil && it.Adoption.Author != "" {
		login = it.Adoption.Author
	} else if it.Presence != nil && it.Presence.Login != "" {
		login = it.Presence.Login
	}
	kind := reworkPartyPerson
	if it.AuthorKind == authorKindClanker || (it.Presence != nil && it.Presence.Kind == authorKindClanker) {
		kind = reworkPartyClanker
	}
	return ContributeReworkParty{Kind: kind, Login: login}
}

// reworkPresence is the author's presence as the tracker knows it.
func reworkPresence(it StageTrackerItem) string {
	if p := it.Presence; p != nil {
		switch p.State {
		case reworkPresenceOnline, reworkPresenceOffline:
			return p.State
		}
		return reworkPresenceUnknown
	}
	if a := it.Adoption; a != nil && a.AuthorRegistered {
		if a.AuthorOnline {
			return reworkPresenceOnline
		}
		return reworkPresenceOffline
	}
	return reworkPresenceUnknown
}

// reworkTakeover is when the hive takes the PR over on its own: the adoption
// engine's clock for a clanker's PR, the person takeover for a person's PR in
// a repository opted into it. When adoption is blocked on the current head,
// the hive will not take the PR over automatically even when
// Takeover.GraceElapsed is true for decision/wait tracking.
func reworkTakeover(it StageTrackerItem) (*time.Time, bool) {
	if it.Adoption != nil && it.Adoption.BlockedBy != "" {
		return nil, false
	}
	due := (it.Adoption != nil && it.Adoption.AutoDue) || (it.Takeover != nil && it.Takeover.GraceElapsed)
	switch {
	case it.Adoption != nil && it.Adoption.AutoAdoptAt != nil:
		return it.Adoption.AutoAdoptAt, due
	case it.Takeover != nil && it.Takeover.AutoAdoptAt != nil:
		return it.Takeover.AutoAdoptAt, due
	case it.Presence != nil && it.Presence.AdoptAt != nil:
		return it.Presence.AdoptAt, due
	case it.PersonTakeover != nil && it.PersonTakeover.At != nil:
		return it.PersonTakeover.At, due
	}
	return nil, due
}

// reworkAdoptionBlockedText returns the plain-words reason the hive will not
// take the PR over on its own when BlockedBy is set. The wording lives with
// the tracker (stageTrackerAdoptionBlockedText) so the Rework row and the
// Activity monitor's adoption pill cannot disagree.
func reworkAdoptionBlockedText(blockedBy, policy string) string {
	return stageTrackerAdoptionBlockedText(blockedBy, policy)
}

// reworkDecisionOptions extracts the short labels of enabled options from the
// tracker's decision_needed so the Rework queue row tells the operator what to
// decide instead of waiting for an automatic takeover.
func reworkDecisionOptions(d *StageTrackerDecision) []string {
	if d == nil || len(d.Options) == 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, opt := range d.Options {
		if !opt.Enabled {
			continue
		}
		label := reworkDecisionOptionLabel(opt)
		if label == "" || seen[label] {
			continue
		}
		seen[label] = true
		out = append(out, label)
	}
	return out
}

func reworkDecisionOptionLabel(opt StageTrackerDecisionOption) string {
	switch opt.Action {
	case decisionActionAdopt, decisionActionAdoptNow:
		// One word for the one offer (#25866): the policy ask and the DCO
		// path both label the option decisionLabelAdoptNow, so the rework
		// row summarises the same "Adopt now" every tracker surface shows.
		// The rebase-exhaustion "Adopt into fresh branch" is a distinct
		// affordance sharing the decide:adopt id and keeps its own words.
		if opt.Label == rebasemerge.OptionAdoptFreshLabel {
			return strings.TrimSpace(opt.Label)
		}
		return decisionLabelAdoptNow
	case decisionActionReleaseQueue:
		return "Release to queue"
	case decisionActionReroute:
		return "Reroute"
	case decisionActionHold:
		return "Hold"
	case decisionActionRelease:
		return "Release hold"
	}
	return strings.TrimSpace(opt.Label)
}

// reworkAgentOn names who is running a fix on the PR now: a contributor
// session listed in Fleet work first (it carries the hive, backend and
// model), then the relay the tracker says holds the fix task, then one of the
// hive's own busy agents. Nil when nobody is.
func reworkAgentOn(it StageTrackerItem, fleet FleetSnapshot, workers map[string]stageTrackerWorker) *ContributeReworkAgent {
	for _, w := range fleet.Work {
		if w.Number != it.Number || !strings.EqualFold(w.Repo, it.Repo) || w.Status != "in-progress" {
			continue
		}
		a := &ContributeReworkAgent{Kind: reworkPartyClanker, Login: w.GitHubUsername, Hive: w.ContributorID, Backend: w.CLIBackend, TaskID: w.TaskID}
		for _, c := range fleet.Clankers {
			if c.ContributorID == w.ContributorID && strings.EqualFold(c.GitHubUsername, w.GitHubUsername) {
				a.Model = c.Model
				if a.Backend == "" {
					a.Backend = c.CLIBackend
				}
				break
			}
		}
		return a
	}
	if rw := it.Rework; rw != nil && rw.State == reworkStateInProgress && rw.Actor != "" {
		return &ContributeReworkAgent{Kind: reworkPartyClanker, Login: rw.Actor, Since: rw.Since}
	}
	if w, ok := stageTrackerWorkerOn(workers, it.Repo, it.Number); ok {
		a := &ContributeReworkAgent{Kind: reworkPartyHive, Agent: w.Agent}
		if !w.At.IsZero() {
			a.Since = timePtr(w.At)
		}
		return a
	}
	return nil
}

// reviewerVerdictReasonPrefix starts every lane reason the review lane writes
// for a verdict that sent the head back.
const reviewerVerdictReasonPrefix = "reviewer-verdict:"

// reasonNamesChangesRequested reports whether a recorded reason names a
// request for changes, in any spelling the hive writes: changes-requested
// (the contributor lane, a person's review), changes_requested and
// request_changes (the review lane's verdicts).
func reasonNamesChangesRequested(reason string) bool {
	lower := strings.ToLower(reason)
	return strings.Contains(lower, "changes-requested") || strings.Contains(lower, "changes_requested") || strings.Contains(lower, "request_changes")
}

// stageReasonChangesRequested reports whether a lane reason says a review sent
// the pull request back: any reviewer verdict, or a request for changes.
func stageReasonChangesRequested(reason string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(reason)), reviewerVerdictReasonPrefix) || reasonNamesChangesRequested(reason)
}

// reasonIsReviewerVerdict reports whether a lane reason is the review lane's own
// verdict: the reviewer-verdict: prefix, or the changes_requested and
// request_changes spellings. The hyphenated changes-requested reasons are not
// verdicts: they come from a standing GitHub review, which
// `/hive decision approve` does not clear.
func reasonIsReviewerVerdict(reason string) bool {
	lower := strings.ToLower(strings.TrimSpace(reason))
	return strings.HasPrefix(lower, reviewerVerdictReasonPrefix) || strings.Contains(lower, "changes_requested") || strings.Contains(lower, "request_changes")
}

// reasonNamesRedCheck reports whether a recorded lane reason names a red
// check on the current head, in any spelling the hive writes: the
// check-failing:, required-check-failing: and optional-check-failing:
// prefixes, and the bare ci-red token. The optional prefix is included even
// though it does not make the row's CI red: it still names a check of the
// pull request's own. stageTrackerTrainUnderRepair is deliberately narrower
// (no optional prefix: an optional check does not put a row under repair),
// so a caller that wants both reads this helper too.
func reasonNamesRedCheck(reason string) bool {
	lower := strings.ToLower(strings.TrimSpace(reason))
	return strings.HasPrefix(lower, reworkReasonCheckPrefix) || strings.HasPrefix(lower, reworkReasonRequiredCheckPrefix) ||
		strings.HasPrefix(lower, reworkReasonOptionalCheckPrefix) || lower == "ci-red"
}

// reworkWhy classifies the lane's reason for sending the PR back. Checks
// carries the failing checks on the current head whenever CI is red there.
func reworkWhy(it StageTrackerItem) (code, text string, checks []string) {
	if ci := it.CIActivity; ci != nil && ci.State == "failing" {
		checks = slices.Clone(ci.ChecksFailing)
	}
	lower := strings.ToLower(strings.TrimSpace(it.Reason))
	switch {
	case lower == "conflicting" || lower == "not-mergeable" || strings.Contains(lower, "conflict"):
		return reworkWhyConflicts, "Merge conflicts", checks
	case strings.Contains(lower, "rebase"):
		return reworkWhyRebase, "Needs rebase", checks
	case stageTrackerAuthorDCOReason(it.Reason):
		return reworkWhySignoff, "Commit sign-off missing", checks
	case stageReasonChangesRequested(lower):
		return reworkWhyChanges, "Changes requested", checks
	case reasonNamesRedCheck(lower) || len(checks) > 0:
		return reworkWhyCIFailed, "CI failed", checks
	case slices.Contains(it.Modifiers, modNeedsRebase):
		return reworkWhyRebase, "Needs rebase", checks
	}
	// humanizeStageReason yields a lower-case clause; the pill reads as a sentence.
	if words := humanizeStageReason(it.Reason); words != "" {
		text = strings.ToUpper(words[:1]) + words[1:]
	} else if it.Caption != "" {
		text = it.Caption
	} else {
		text = "Returned for rework"
	}
	return reworkWhyOther, text, checks
}

// contributeTrackerItems reads the open tracker rows from the memoised
// /api/stage-tracker payload. preferStale: a reader here never waits on a
// rebuild when an older body exists, and it does not count as a tracker
// client (no SSE nudges). False while the hive has no status yet.
func (s *Server) contributeTrackerItems(ctx context.Context) ([]StageTrackerItem, bool) {
	if s == nil {
		return nil, false
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return nil, false
	}
	body, _, _, _ := s.stageTrackerPayloadFrom(ctx, status, time.Now().UTC(), false, true)
	if len(body) == 0 {
		return nil, false
	}
	var tracker struct {
		Items []StageTrackerItem `json:"items"`
	}
	if err := json.Unmarshal(body, &tracker); err != nil {
		return nil, false
	}
	return tracker.Items, true
}

// liveContributeReworkRows is contributeReworkRows over the live tracker,
// fleet and status; ok is false while there is no tracker to read.
func (s *Server) liveContributeReworkRows(ctx context.Context, allow func(repo string) bool) ([]ContributeReworkRow, bool) {
	items, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return nil, false
	}
	var fleet FleetSnapshot
	if s.contributeHub != nil {
		fleet = s.contributeHub.FleetSnapshot()
	}
	s.statusMu.RLock()
	workers := stageTrackerWorkersFromStatus(s.status)
	s.statusMu.RUnlock()
	return contributeReworkRows(items, fleet, workers, allow), true
}

// reworkViewerSeesAllRepos reports whether the caller may see rework rows of
// every repository the hive tracks: a dashboard role, or a hub with no auth
// configured at all (the same open posture paneTailViewer reads). Anyone else
// sees only the hive's public repositories, since the card carries what
// /api/stage-tracker carries and that endpoint is not public.
func (s *Server) reworkViewerSeesAllRepos(r *http.Request) bool {
	switch r.Header.Get("X-Hive-Role") {
	case config.RoleOwner, config.RoleReadWrite, config.RoleRead, config.RoleMerger:
		return true
	case "":
		return s.authToken == "" && !s.directRouteAuthzEnabled()
	}
	return false
}

// handleContributeRework serves GET /api/contribute/rework: the Rework queue
// card. Read-only and public like the other /api/contribute reads, limited to
// the hive's public repositories for a caller without a dashboard role.
func (s *Server) handleContributeRework(w http.ResponseWriter, r *http.Request) {
	var allow func(string) bool
	if !s.reworkViewerSeesAllRepos(r) {
		allow = s.publicRepos().allows
	}
	snap := emptyContributeReworkSnapshot()
	if rows, ok := s.liveContributeReworkRows(r.Context(), allow); ok {
		snap = buildContributeReworkQueue(rows)
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, snap)
}

// reworkIssueIndex answers, for the Issue lifecycle card, whether an issue's
// open PR is at a rework stage and in which group.
type reworkIssueIndex struct {
	byPR    map[string]string
	byIssue map[string]string
}

// newReworkIssueIndex indexes the rework rows by PR and by the open issues
// they close.
func newReworkIssueIndex(rows []ContributeReworkRow) reworkIssueIndex {
	idx := reworkIssueIndex{byPR: map[string]string{}, byIssue: map[string]string{}}
	for _, row := range rows {
		idx.byPR[prLinkKey(row.Repo, row.Number)] = row.Group
		for _, iss := range row.Issues {
			key := prLinkKey(row.Repo, iss.Number)
			if _, dup := idx.byIssue[key]; iss.State != "closed" && !dup {
				idx.byIssue[key] = row.Group
			}
		}
	}
	return idx
}

// group returns the rework group of issue repo#number, or "" when no PR at a
// rework stage covers it. pr is the issue's resolved PR link: when it names
// an open PR, that PR decides (a second PR in review keeps the issue in
// Reviewing); otherwise the tracker's closing links do.
func (idx reworkIssueIndex) group(repo string, number int, pr *prLinkStatus) string {
	if pr != nil && pr.State == prLinkStateOpen && pr.Number > 0 {
		return idx.byPR[prLinkKey(repo, pr.Number)]
	}
	return idx.byIssue[prLinkKey(repo, number)]
}
