package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/prosefilter"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// The adjudicator's recommendation on an item that asks a person
// (hivecommons/hive#28737, #28793, part of #28692).
//
// What ships here is the record: kept, checked against facts the hive reads
// itself, and set on the board's row (StageTrackerItem.Recommendation) for the
// Flow card's "Your turn" section to show beside every item that asks a
// person. Rendering it there, and approving the recommended ones together, is
// the board's front-end work, not this file's. pkg/adjudication holds the
// record and the check; this file keeps the record, reads the facts and serves
// the route.
//
// The record is written through one route, POST
// /api/contribute/role-work/recommendation, by a caller whose verified login
// holds a role that resolves to the adjudication lane. Who recommended comes
// from that identity, never from the body. The lane's level gate applies:
// below scheduler.ReviewerLaneMinACMMLevel the route refuses.
//
// Writing a recommendation writes nothing to the forge: no label, no comment,
// no push. The four verdicts of the escalated-PR lane are unchanged.
//
// An approval stands only when the facts the hive reads itself support it
// (adjudication.Check), when the record arrives and, for what the board knows
// without a forge call, again each time the stage tracker reads it. A record
// is void, and not shown, once the item's revision changes or it stops asking.

// recommendationFactsTimeout bounds the forge reads behind one check: the
// change, its checks, its commits and its files.
const recommendationFactsTimeout = 30 * time.Second

// Refusals of the recommendation route itself (not of an approval).
const (
	recommendationStatusNotAsking = "not_asking"
	recommendationStatusRecorded  = "recorded"
	recommendationReasonNotSaved  = "recommendation_not_saved"
)

// redTeamLabel is the label the hive puts on the red-team lane's issues.
const redTeamLabel = "agent/" + config.RedTeamRole

// recommendationIssueWorker is the agent whose right to open pull requests
// decides whether an approved issue can be worked on at a level.
const recommendationIssueWorker = "scanner"

// recommendationKey identifies one item in the ledger.
func recommendationKey(repo, id string) string {
	return normalizeClankerLaneRepo(repo) + "#" + id
}

// recommendationType is the record's type for a stage-tracker row's kind.
func recommendationType(kind string) string {
	if strings.EqualFold(kind, "pr") {
		return adjudication.TypeChange
	}
	return adjudication.TypeIssue
}

// recommendationFor returns the stored record on an item, void or not.
func (st *clankerLaneClaimStore) recommendationFor(repo, id string) (adjudication.Record, bool) {
	if st == nil {
		return adjudication.Record{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	rec, ok := st.recommendations[recommendationKey(repo, id)]
	return rec, ok
}

// recordRecommendation stores rec, replacing any earlier one on the item, and
// reports whether it is durable. A locked ledger is tried again, as a ruling
// is.
func (st *clankerLaneClaimStore) recordRecommendation(rec adjudication.Record) bool {
	if st == nil {
		return false
	}
	for attempt := 0; attempt < adjudicationRecordAttempts; attempt++ {
		if st.tryRecordRecommendation(rec) {
			return true
		}
	}
	return false
}

func (st *clankerLaneClaimStore) tryRecordRecommendation(rec adjudication.Record) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger == nil && st.path != "" {
		// The cross-process ledger lock is contended or unavailable and this
		// store persists: nothing is recorded, in memory or on disk, so the
		// caller's "not saved; send it again" stays true — the board never
		// shows a record the delivering worker was told had failed.
		return false
	}
	if unlockLedger != nil {
		defer unlockLedger()
	}
	if st.recommendations == nil {
		st.recommendations = map[string]adjudication.Record{}
	}
	st.recommendations[recommendationKey(rec.Repo, rec.ID)] = rec
	for len(st.recommendations) > clankerLaneNoWorkMax {
		oldest, found := "", false
		for key, r := range st.recommendations {
			if !found || r.At.Before(st.recommendations[oldest].At) {
				oldest, found = key, true
			}
		}
		delete(st.recommendations, oldest)
	}
	st.persistLocked()
	return true
}

// recommendationRow is the part of a stage-tracker row the route reads: the
// set of items that ask a person comes from the tracker's own answer, not
// from a second rule.
type recommendationRow struct {
	Repo               string              `json:"repo"`
	Number             int                 `json:"number"`
	Kind               string              `json:"kind"`
	Title              string              `json:"title"`
	Author             string              `json:"author,omitempty"`
	Labels             []string            `json:"labels"`
	Origin             string              `json:"origin"`
	ChangesRequestedBy []string            `json:"changes_requested_by"`
	SentinelAlert      bool                `json:"sentinel_alert"`
	SentinelReason     string              `json:"sentinel_reason"`
	Simple             *StageTrackerSimple `json:"simple"`
}

func (r recommendationRow) asks() bool { return r.Simple != nil && r.Simple.NeedsDecision }

// recommendationReads are the reads a check rests on. Tests replace them; a
// nil field uses the hive's own.
type recommendationReads struct {
	row    func(ctx context.Context, repo, id string) (recommendationRow, bool, error)
	change func(ctx context.Context, repo, id string) (forge.ChangeFacts, error)
	issue  func(ctx context.Context, repo, id string) (open bool, title, body string, err error)
	review func(repo, id, revision string) (review.Aggregate, bool)
}

var recommendationTestReads recommendationReads

// recommendationTrackerRow finds an item in the stage tracker's latest answer.
// A stale answer is used rather than building one in the request.
func (s *Server) recommendationTrackerRow(ctx context.Context, repo, id string) (recommendationRow, bool, error) {
	if recommendationTestReads.row != nil {
		return recommendationTestReads.row(ctx, repo, id)
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return recommendationRow{}, false, fmt.Errorf("the hive has not built its stage tracker since it started")
	}
	body, _, _, _ := s.stageTrackerPayloadFrom(ctx, status, mergedLedgerNow().UTC(), false, true)
	if body == nil {
		return recommendationRow{}, false, fmt.Errorf("the stage tracker could not be read")
	}
	var resp struct {
		Items []recommendationRow `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return recommendationRow{}, false, fmt.Errorf("the stage tracker could not be decoded: %w", err)
	}
	want := normalizeClankerLaneRepo(repo)
	for _, row := range resp.Items {
		if strconv.Itoa(row.Number) == id && laneRepoMatches(row.Repo, want) {
			return row, true, nil
		}
	}
	return recommendationRow{}, false, nil
}

// recommendationReview is the hive's review of exactly this revision, with no
// fallback to an older one.
func recommendationReview(repo, id, revision string) (review.Aggregate, bool) {
	if recommendationTestReads.review != nil {
		return recommendationTestReads.review(repo, id, revision)
	}
	number, err := strconv.Atoi(id)
	if err != nil {
		return review.Aggregate{}, false
	}
	art, err := review.LoadArtifact("")
	if err != nil {
		return review.Aggregate{}, false
	}
	atHead := stageTrackerVerdictLookup(&art)
	if a, ok := atHead(repo, number, revision); ok {
		return a, true
	}
	if _, bare, _ := strings.Cut(repo, "/"); bare != "" {
		return atHead(bare, number, revision)
	}
	return review.Aggregate{}, false
}

// recommendationReviewFacts reads a review as the check needs it. An approving
// perspective that still named a defect counts: a remark (severity info) or a
// finding outside the change does not.
func recommendationReviewFacts(a review.Aggregate) adjudication.Review {
	out := adjudication.Review{
		Finished: a.Verdict != "" && a.Verdict != review.VerdictIncomplete && !a.AwaitingDecision && !a.ReviewError,
		Approved: a.Verdict == review.VerdictApprove,
	}
	for _, p := range a.Owed {
		if _, answered := a.Perspectives[p]; !answered {
			out.Finished = false
		}
	}
	for p, v := range a.Perspectives {
		if v != review.VerdictApprove {
			out.Blocking = append(out.Blocking, string(p))
		}
	}
	slices.Sort(out.Blocking)
	for _, f := range a.Findings {
		if review.InScopeFinding(f.Finding) && f.Finding.Severity != outputschema.SeverityInfo {
			out.Defects = append(out.Defects, strings.TrimSpace(f.Finding.Title))
		}
	}
	return out
}

func (s *Server) recommendationReadChange(ctx context.Context, repo, id string) (forge.ChangeFacts, error) {
	if recommendationTestReads.change != nil {
		return recommendationTestReads.change(ctx, repo, id)
	}
	var reader forge.ChangeFactsReader
	if s.deps != nil {
		reader = forge.NewGitHubChangeFactsReader(s.deps.GHClient)
	}
	if reader == nil {
		return forge.ChangeFacts{}, fmt.Errorf("this hive has no way to read a change on its forge")
	}
	return reader.ReadChangeFacts(ctx, repo, id)
}

func (s *Server) recommendationReadIssue(ctx context.Context, repo, id string) (open bool, title, body string, err error) {
	if recommendationTestReads.issue != nil {
		return recommendationTestReads.issue(ctx, repo, id)
	}
	number, err := strconv.Atoi(id)
	if err != nil {
		return false, "", "", err
	}
	if s.deps == nil || s.deps.GHClient == nil {
		return false, "", "", fmt.Errorf("this hive has no way to read an issue on its forge")
	}
	snap, err := s.deps.GHClient.ReadIssueSnapshot(ctx, repo, number)
	return strings.EqualFold(snap.State, "open"), snap.Title, snap.Body, err
}

// recommendationLevel fills the level facts for a repository. The level is the
// one in force there: the hive's, which the repository's own policy can only
// lower.
func (s *Server) recommendationLevel(f *adjudication.Facts, repo string) {
	f.LevelNeeded = config.SelfMergeMinACMMLevel
	if f.Type == adjudication.TypeIssue {
		// Approving an issue lets a worker open a pull request for it.
		f.LevelNeeded = config.MinACMMLevel
		for f.LevelNeeded < config.MaxACMMLevel && !crux.DefaultAgentMode(recommendationIssueWorker, f.LevelNeeded).CanPush() {
			f.LevelNeeded++
		}
	}
	if cfg := s.laneConfig(); cfg != nil {
		f.Level = cfg.EffectiveACMMLevelForRepo(repo)
		f.MergeOff = !cfg.RepoAutoMergeEnabled(repo)
	}
}

// recommendationPersonMerges is why a person must merge the change, "" when
// they need not, read from whatever title and labels the caller holds: the
// change's at record time, the board row's at read time, because a label or a
// title marker can arrive without a new head revision.
func recommendationPersonMerges(cfg *config.Config, title string, labels []string) string {
	if cfg == nil {
		return ""
	}
	held, why := cfg.AutoMerge.HumanMergeRule().RequiresHumanMerge(title, labels)
	if !held {
		return ""
	}
	if label, ok := strings.CutPrefix(why, "label:"); ok {
		return "it carries the label " + label
	}
	return "its title marks a breaking change"
}

// recommendationRedTeam reports whether an item belongs to the red-team lane,
// from the agent that wrote it, its label, its title or a file it changes.
func recommendationRedTeam(cfg *config.Config, agents, labels []string, title string, paths []string) bool {
	for _, a := range agents {
		if a != "" && cfg.IsRedTeamAgent(a) {
			return true
		}
	}
	named := func(text string) bool {
		text = strings.ToLower(text)
		return strings.Contains(text, "redteam") || strings.Contains(text, "red-team") || strings.Contains(text, "red team")
	}
	return slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), redTeamLabel) }) ||
		named(title) || slices.ContainsFunc(paths, named)
}

// recommendationFacts reads everything the check needs about an item. A read
// that fails leaves its part unset, which refuses an approval.
func (s *Server) recommendationFacts(ctx context.Context, rec adjudication.Record, row recommendationRow) (adjudication.Facts, forge.ChangeFacts) {
	ctx, cancel := context.WithTimeout(ctx, recommendationFactsTimeout)
	defer cancel()
	cfg := s.laneConfig()
	f := adjudication.Facts{Type: rec.Type}
	s.recommendationLevel(&f, rec.Repo)
	if rec.Type == adjudication.TypeIssue {
		open, title, body, err := s.recommendationReadIssue(ctx, rec.Repo, rec.ID)
		if err != nil {
			return f, forge.ChangeFacts{}
		}
		f.Open, f.Revision = open, review.PullRequestBodyDigest(title, body)
		f.RedTeam = recommendationRedTeam(cfg, []string{row.Origin}, row.Labels, title, nil)
		return f, forge.ChangeFacts{}
	}
	change, err := s.recommendationReadChange(ctx, rec.Repo, rec.ID)
	if err != nil {
		return f, forge.ChangeFacts{}
	}
	f.Open, f.Revision, f.Author = change.Open, change.Head, change.Author
	f.ChecksRead, f.Checks = change.ChecksRead, change.Checks
	f.RequiredRead, f.RequiredNotReported = change.RequiredRead, change.RequiredNotReported
	f.CommitsRead = change.CommitsRead
	for _, message := range change.CommitMessages {
		f.AICreditLines = append(f.AICreditLines, prosefilter.AIAttributionLines(message)...)
	}
	f.PathsRead, f.Paths = change.PathsRead, change.Paths
	if a, ok := recommendationReview(rec.Repo, rec.ID, change.Head); ok {
		f.Review = recommendationReviewFacts(a)
	}
	f.ChangesRequestedBy = row.ChangesRequestedBy
	f.PersonMerges = recommendationPersonMerges(cfg, change.Title, change.Labels)
	f.AuthorTrusted = s.mergeLaneTrustsAuthor(rec.Repo, change.Author)
	f.RedTeam = recommendationRedTeam(cfg, []string{change.Agent, row.Origin}, change.Labels, change.Title, change.Paths)
	f.SecurityAlert = recommendationAlert(row.SentinelAlert || len(sentinelLabelsOn(change.Labels, s.sentinelLabel())) > 0, row.SentinelReason)
	if cfg != nil {
		f.ProtectedPaths = cfg.AutoMerge.HumanMergePathsFor(rec.Repo)
		if cfg.AutoMerge.DecisionGate.IsEnabled() {
			f.ProtectedPaths = slices.Concat(f.ProtectedPaths, cfg.AutoMerge.DecisionGate.EffectivePaths())
		}
	}
	return f, change
}

// recommendationAlert is the alert's reason in words, "" when there is none.
func recommendationAlert(alert bool, reason string) string {
	if !alert {
		return ""
	}
	return firstNonEmpty(strings.TrimSpace(reason), "the hive has not recorded why")
}

// recommendationRequest is the route's body. Who wrote it is not in it, beyond
// the worker process the caller names.
type recommendationRequest struct {
	Role           string   `json:"role"`
	Instance       string   `json:"instance"`
	Repo           string   `json:"repo"`
	ID             string   `json:"id"`
	Type           string   `json:"type"`
	Recommendation string   `json:"recommendation"`
	Reason         string   `json:"reason"`
	Note           string   `json:"note"`
	Checked        []string `json:"checked"`
	Revision       string   `json:"revision"`
}

// record is the normalized, not yet checked record the request asks for.
func (req recommendationRequest) record() adjudication.Record {
	rec := adjudication.Record{
		Repo: req.Repo, ID: req.ID, Type: req.Type, Revision: req.Revision, Instance: strings.TrimSpace(req.Instance),
		Recommendation: adjudication.Recommendation(req.Recommendation),
		Reason:         github.SanitizeWorkerSuppliedText(req.Reason),
		Note:           github.SanitizeWorkerSuppliedText(req.Note),
	}
	for _, c := range req.Checked {
		rec.Checked = append(rec.Checked, github.SanitizeWorkerSuppliedText(c))
	}
	rec.Normalize()
	return rec
}

// errRecommendationNotSaved reports that the lane claim ledger stayed locked,
// so nothing was recorded and the caller may retry.
var errRecommendationNotSaved = errors.New("the lane claim ledger stayed locked")

// adjudicationRecordRecommendation checks rec against the facts the hive
// reads itself and stores it. This is the one path a recommendation takes:
// the worker route and the in-pod request file (in-pod,
// clanker_adjudication_recommendation_inpod.go) both call it, so there is no
// second fact check and no second store. rec must already carry its identity
// (By, Login, Instance) and have passed Validate; its Repo must be canonical.
//
// The answer's status is recommendationStatusNotAsking when the item does not
// ask a person right now: nothing was recorded, and the same request again
// will not help. err is non-nil only for a read or a save that failed; the
// caller may retry. On success rec carries what was stored — an approval the
// facts refused has become needs-owner with every fact named.
func (s *Server) adjudicationRecordRecommendation(ctx context.Context, rec *adjudication.Record) (status string, err error) {
	row, found, err := s.recommendationTrackerRow(ctx, rec.Repo, rec.ID)
	if err != nil {
		return "", fmt.Errorf("the stage tracker could not be read: %w", err)
	}
	if !found || !row.asks() || recommendationType(row.Kind) != rec.Type {
		return recommendationStatusNotAsking, nil
	}
	facts, change := s.recommendationFacts(ctx, *rec, row)
	rec.Refuse(adjudication.Check(rec.Revision, facts))
	// The item's author is a fact the hive read, never a field of the
	// request: the track record's per-author cap counts on it
	// (hivecommons/hive#28821).
	rec.Author = strings.TrimSpace(firstNonEmpty(facts.Author, row.Author))
	kind := adjudicationKind(*rec, row, change, facts.AuthorTrusted)
	// Self-tuning (hivecommons/hive#28821): where people often decided
	// otherwise on items of this kind, the hive records "needs the owner" in
	// place of the guess; where they agreed, the record may hedge less. It
	// runs only while adjudicator_self_tuning (under hub) is on, and never
	// changes the fact check above, what the refusals say, or shadow mode.
	if stance := s.adjudicatorStance(kind); stance != adjudication.StanceNeutral {
		rec.Stance = stance
		if stance == adjudication.StanceCautious {
			rec.TuneToOwner()
		}
	}
	rec.At = mergedLedgerNow().UTC()
	if !s.clankerLaneClaims().recordRecommendation(*rec) {
		return "", errRecommendationNotSaved
	}
	s.logger.Info("[clanker-lane] adjudication recommendation recorded",
		"repo", rec.Repo, "id", rec.ID, "by", rec.By, "login", rec.Login, "instance", rec.Instance,
		"recommendation", rec.Recommendation, "requested", rec.Requested, "refusals", len(rec.Refusals),
		"stance", string(rec.Stance), "tuned", rec.Tuned)
	if track := s.adjudicatorTrack(); track != nil {
		s.logTrackWrite(track.Recommended(*rec, kind))
	}
	return "", nil
}

// handleAdjudicationRecommendation serves POST
// /api/contribute/role-work/recommendation.
func (s *Server) handleAdjudicationRecommendation(w http.ResponseWriter, r *http.Request) {
	var req recommendationRequest
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid recommendation JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	username, role, ok := s.gateRoleWorkCaller(w, r, req.Role)
	if !ok {
		return
	}
	if lane := resolveClankerLane(s.laneConfig(), role); lane.Kind != clankerLaneAdjudication {
		jsonError(w, "only an adjudicator records a recommendation: role "+role+" does not work the adjudication lane", http.StatusForbidden)
		return
	}
	if dormant := s.adjudicationLaneDormantReason(); dormant != "" {
		jsonError(w, dormant, http.StatusConflict)
		return
	}
	rec := req.record()
	noteWorkerRouteInstance(r, rec.Instance)
	if rec.Instance != "" && !clankerLaneInstanceRE.MatchString(rec.Instance) {
		jsonError(w, "invalid instance: must be 1-64 characters of letters, digits, dots, underscores or dashes", http.StatusBadRequest)
		return
	}
	if err := rec.Validate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	rec.Repo = s.canonicalLaneRepo(rec.Repo)
	rec.By, rec.Login = role, username
	// The reads behind one check outlive a caller that hangs up
	// (context.WithoutCancel, the recordLaneNoWorkOutcome rule): a worker's
	// delivery timeout is shorter than the 30 seconds these reads may take,
	// and canceling them with the request would store unread-facts refusals
	// for a change the hive read moments later — misstating a green change as
	// unread and burning the turn that delivered it.
	fctx := context.WithoutCancel(r.Context())
	status, err := s.adjudicationRecordRecommendation(fctx, &rec)
	switch {
	case err != nil && errors.Is(err, errRecommendationNotSaved):
		writeWorkerRouteFailure(w, r, http.StatusServiceUnavailable, recommendationReasonNotSaved,
			"the recommendation could not be saved; send it again", "the lane claim ledger stayed locked", adjudicationReadRetry)
	case err != nil:
		writeWorkerRouteFailure(w, r, http.StatusServiceUnavailable, workerRouteReasonPullRequestUnreadable,
			"the stage tracker could not be read, so nothing was recorded", err.Error(), adjudicationReadRetry)
	case status == recommendationStatusNotAsking:
		writeJSONStatus(w, http.StatusConflict, map[string]any{
			"ok": false, "status": recommendationStatusNotAsking, "repo": rec.Repo, "id": rec.ID,
			"error": "this item does not ask a person right now, so there is nothing to recommend and nothing was recorded",
		})
	default:
		writeJSONStatus(w, http.StatusOK, map[string]any{"ok": true, "status": recommendationStatusRecorded, "recommendation": rec.Show(s.adjudicatorShadow())})
	}
}

// stageTrackerApplyRecommendations sets `recommendation` on every row that
// asks a person and has a standing record, and `adjudicator_says`, the same or
// the lane's verdict as one line. A record on another revision, or on
// a row that no longer asks, is void and left off. An approval is checked
// again against what the row says now. Rows are those of one settled build;
// nothing here calls the forge.
func (s *Server) stageTrackerApplyRecommendations(items []StageTrackerItem) {
	claims := s.clankerLaneClaims()
	if claims == nil {
		return
	}
	shadow := s.adjudicatorShadow()
	for i := range items {
		it := &items[i]
		if it.Simple == nil || !it.Simple.NeedsDecision {
			continue
		}
		rec, ok := claims.recommendationFor(s.canonicalLaneRepo(it.Repo), strconv.Itoa(it.Number))
		if ok && rec.Stands(recommendationType(it.Kind), recommendationRevision(*it)) {
			if rec.Recommendation == adjudication.Approve {
				rec.Refuse(adjudication.Check(rec.Revision, s.recommendationRowFacts(rec, *it)))
			}
			shown := rec.Show(shadow)
			it.Recommendation = &shown
		}
		it.AdjudicatorSays = adjudicatorSays(flowRecommendation(claims, *it))
	}
}

// adjudicatorSays is a recommendation as one line of text, "" when there is
// none. A label with no record behind it names no version of the item, so it
// says nothing here.
func adjudicatorSays(rec *autobalance.Recommendation) string {
	if rec == nil || rec.Revision == "" {
		return ""
	}
	says := rec.Says
	if says == "" {
		says = "The adjudicator has looked at this."
	}
	return strings.Join(strings.Fields(says+" "+rec.Reason), " ")
}

// recommendationRevision is what a recommendation on the row is tied to: a
// pull request's head, an issue's text.
func recommendationRevision(it StageTrackerItem) string {
	if recommendationType(it.Kind) == adjudication.TypeChange {
		return it.Head
	}
	return it.bodyDigest
}

// recommendationRowFacts is the part of the check a board row can answer
// again. What cannot change on one revision (its commits, files and author)
// was settled when the record arrived; what can change without one — a
// person's request for changes, the checks, the review, and the person-merge
// rule and the red-team mark, whose label or title marker arrives without a
// new head — is read again here. Open stays true because a closed item has no
// row to recheck: the build drops closed issues and pull requests before this
// runs.
func (s *Server) recommendationRowFacts(rec adjudication.Record, it StageTrackerItem) adjudication.Facts {
	f := adjudication.Facts{
		Type: rec.Type, Open: true, Revision: rec.Revision, ChecksRead: true, CommitsRead: true, PathsRead: true, AuthorTrusted: true,
		ChangesRequestedBy: it.ChangesRequestedBy, SecurityAlert: recommendationAlert(it.SentinelAlert, it.SentinelReason),
		// The row names only the checks that fail or re-run, so a row that
		// knows of neither carries one nameless passed check: the record-time
		// check read the head's real checks, and the row reports none against
		// them here.
		Checks: []adjudication.CheckResult{{State: adjudication.CheckPassed}},
		// The row cannot read the branch's required list; the forge read
		// when the record arrived owns that fact. A required check that
		// has not reported still refuses here through the row's own
		// pending tally, which the CI track folds into ChecksPending.
		RequiredRead: true,
	}
	f.PersonMerges = recommendationPersonMerges(s.laneConfig(), it.Title, it.Labels)
	f.RedTeam = recommendationRedTeam(s.laneConfig(), []string{it.Origin}, it.Labels, it.Title, nil)
	s.recommendationLevel(&f, rec.Repo)
	if it.headReview != nil {
		f.Review = *it.headReview
	}
	if ci := it.CIActivity; ci != nil && strings.EqualFold(ci.Head, it.Head) {
		for _, name := range ci.ChecksFailing {
			f.Checks = append(f.Checks, adjudication.CheckResult{Name: name, State: adjudication.CheckFailed})
		}
		for _, name := range ci.ChecksPending {
			f.Checks = append(f.Checks, adjudication.CheckResult{Name: name, State: adjudication.CheckRunning, Queue: github.IsPolicyVerdictCheck(name) && !github.IsDCOContext(name)})
		}
	}
	return f
}

// The Flow panel's "Your turn" list (hivecommons/hive#28692, step 4), read from
// the board. What a recommendation is worth is decided in pkg/adjudication:
// the board settles the record on the row (stageTrackerApplyRecommendations)
// and this file only carries it into the list.

// flowYourTurn is the payload's one "Your turn" list (hivecommons/hive#28903),
// each with its flags and recommendation, in the same order. It decides nothing
// about who is asked and leaves nothing out, so the card counts what the badge
// counts. An issue that shows its pull request is decided on the pull request.
func flowYourTurn(cfg *config.Config, claims *clankerLaneClaimStore, resp *StageTrackerResponse) []autobalance.TurnRow {
	key := func(kind, repo string, number int) string { return repo + "/" + kind + "#" + strconv.Itoa(number) }
	list := resp.YourTurn
	if list == nil {
		list = &resp.WaitingOnHuman
	}
	items, listed := map[string]StageTrackerItem{}, map[string]bool{}
	for _, it := range resp.Items {
		items[key(it.Kind, it.Repo, it.Number)] = it
	}
	for _, w := range list.Items {
		listed[key(w.Type, w.Repo, w.Number)] = true
	}
	rows := []autobalance.TurnRow{}
	for _, w := range list.Items {
		own := key(w.Type, w.Repo, w.Number)
		it, ok := items[own]
		if !ok {
			it = StageTrackerItem{Kind: w.Type, Repo: w.Repo, Number: w.Number}
		}
		why, under := "", ""
		if it.Simple != nil {
			why = it.Simple.Why
			if at := key("pr", it.Repo, it.Simple.PR); it.Kind == "issue" && !it.Simple.Own && !listed[at] {
				if change, ok := items[at]; ok {
					it = change
				}
			}
		}
		if it.NestedUnder > 0 {
			under = key("issue", it.Repo, it.NestedUnder)
		}
		row := flowYourTurnRow(cfg, claims, it)
		row.Key, row.Under, row.Why, row.Since = own, under, why, w.Since
		rows = append(rows, row)
	}
	return rows
}

// flowYourTurnRow is one item with its flags and what the adjudicator says
// about its current revision.
func flowYourTurnRow(cfg *config.Config, claims *clankerLaneClaimStore, it StageTrackerItem) autobalance.TurnRow {
	facts := stageTrackerAskFacts(it)
	row := autobalance.TurnRow{Repo: it.Repo, ID: strconv.Itoa(it.Number), Type: adjudication.TypeIssue, Title: it.Title, URL: it.URL, Author: it.Author,
		AuthorTrusted: it.authorTrusted || it.AuthorKind == authorKindHive, Since: it.StageSince}
	if it.Kind == "pr" {
		row.Type, row.Revision, row.AuthorTrusted = adjudication.TypeChange, it.Head, !facts.Untrusted()
	}
	// The rule names one merge kind; the lane's and the row's own are read
	// too, so one flag never hides another.
	kinds := []askpolicy.MergeKind{facts.MergeKind, it.laneMergeKind, askpolicy.MergeKind(it.HumanMergeReason)}
	for _, f := range []struct {
		flag string
		on   bool
	}{
		{autobalance.FlagSecurity, it.SentinelAlert || it.Simple != nil && it.Simple.Security},
		{autobalance.FlagWorkflow, it.WorkflowPath || slices.Contains(kinds, askpolicy.MergeKindWorkflowFiles)},
		{autobalance.FlagProtected, slices.Contains(kinds, askpolicy.MergeKindHumanMergePath)},
		{autobalance.FlagAdopters, slices.Contains(kinds, askpolicy.MergeKindAdoptersFile)},
		{autobalance.FlagRedTeam, it.attrAgent != "" && cfg.IsRedTeamAgent(it.attrAgent)},
		{autobalance.FlagUntrusted, !row.AuthorTrusted},
	} {
		if f.on {
			row.Flags = append(row.Flags, f.flag)
		}
	}
	row.Recommendation = flowRecommendation(claims, it)
	// The page and a bulk approval read the same answer.
	row.Selectable = row.MayApproveTogether(it.WaitingOnYou && it.Simple != nil && it.Simple.Approve == decisionActionApprove)
	return row
}

// flowRecommendation is what the adjudicator says about the item's current
// revision. The board settles the record before the row carries it
// (stageTrackerApplyRecommendations): a record on another revision is void,
// and an approval the hive's own facts refuse was turned into "needs the
// owner" (adjudication.Record.Stands and Refuse), so this only puts the record
// in the row's short form. Failing a record, a verdict the adjudication lane
// delivered on an escalated pull request is read as a recommendation; nil
// while there is neither. None of today's verdicts approves the change:
// repair and de-escalate judge why it got stuck, so they say nothing here. A
// record that can recommend an approval is hivecommons/hive#28737.
func flowRecommendation(claims *clankerLaneClaimStore, it StageTrackerItem) *autobalance.Recommendation {
	if rec := it.Recommendation; rec != nil {
		out := &autobalance.Recommendation{Recommendation: rec.Recommendation, Says: rec.Says, Shadow: rec.Shadow, Reason: rec.Reason, Revision: rec.Revision, By: rec.By, At: rec.At}
		if rec.Requested == adjudication.Approve && len(rec.Refusals) > 0 {
			// The hive refused the approval the adjudicator asked for: the row
			// names the facts that refused it, not the reason it gave.
			why := make([]string, 0, len(rec.Refusals))
			for _, r := range rec.Refusals {
				why = append(why, r.Detail)
			}
			out.Reason = "It asked to approve, and the hive refused: " + strings.Join(why, " ")
		}
		return out
	}
	if it.Kind != "pr" {
		return nil
	}
	said := map[string]string{
		adjudicationOutcomeRecommendClose: "It recommends closing this. Its comment says why.",
		adjudicationOutcomeHandOff:        "Only a person can do the next step. Its comment names it.",
	}
	if r, ok := claims.ruling(it.Repo, it.Number); ok && r.Pending == nil && said[r.Outcome] != "" {
		// Record.Stands decides void: the verdict is about another head.
		judged := adjudication.Record{Type: adjudication.TypeChange, Revision: r.HeadSHA}
		if !judged.Stands(adjudication.TypeChange, it.Head) {
			return nil
		}
		reason := said[r.Outcome]
		if r.Outcome == adjudicationOutcomeHandOff && r.NextStep != "" {
			reason = "Only a person can do the next step: " + r.NextStep
		}
		return &autobalance.Recommendation{Recommendation: adjudication.NeedsOwner, Reason: reason, Revision: r.HeadSHA, By: r.Holder, At: r.At}
	}
	// The adjudicator inside the hive leaves its label and no record.
	outcome := ""
	switch {
	case stageTrackerHasLabel(it.Labels, scheduler.ReviewerRecommendCloseLabel):
		outcome = adjudicationOutcomeRecommendClose
	case stageTrackerHasLabel(it.Labels, scheduler.ReviewerHandoffLabel):
		outcome = adjudicationOutcomeHandOff
	default:
		return nil
	}
	return &autobalance.Recommendation{Recommendation: adjudication.NeedsOwner, Reason: said[outcome]}
}

// approvalPin ties a person's approval to what they saw: the revision, the
// press of the Flow panel's Approve button it belongs to, and what the
// adjudicator had said. The last two are for the audit log.
type approvalPin struct{ Head, Bulk, Adjudicated string }

// flowBulkNameRE is what one press of the Approve button may be called, up to
// 40 letters, digits and hyphens, so a name cannot carry anything into the
// audit detail.
var flowBulkNameRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// flowApprovalMovedHead is the one refusal for an approval whose item has
// newer commits than the head the person judged, shared by the single
// approval's 409 and the bulk path's.
const flowApprovalMovedHead = "Not approved: there are new commits since this was judged. Look at it again."

// flowBulkApproval checks an approval that is one of several given at once.
// The page selects the rows, so the server asks again: each must be one the
// adjudicator recommends approving, at the revision it judged. It returns the
// adjudicator's reason, or why the approval is refused. An approval given on
// its own passes.
func flowBulkApproval(s *Server, repo string, number int, itemType, decision string, body repoItemDecisionRequest) (reason, refusal string, code int) {
	if body.Bulk == "" {
		return "", "", 0
	}
	if !flowBulkNameRE.MatchString(strings.ToLower(body.Bulk)) ||
		decision != repoItemDecisionApprove || itemType != "pr" || strings.TrimSpace(body.Head) == "" || body.OverrideReason != "" {
		return "", "a bulk approval takes pull requests only, each with its head, and overrides nothing", http.StatusBadRequest
	}
	it, ok := s.stageTrackerItemFor(repo, number)
	if !ok || it.Kind != "pr" {
		return "", "Not approved: it is no longer on the board.", http.StatusConflict
	}
	if it.Head != strings.TrimSpace(body.Head) {
		return "", flowApprovalMovedHead, http.StatusConflict
	}
	// A flag does not refuse: a person may tick a flagged row by hand.
	row := flowYourTurnRow(s.deps.Config, s.clankerLaneClaims(), it)
	if !row.Selectable {
		return "", "Not approved: the adjudicator does not recommend approving this now.", http.StatusConflict
	}
	return row.Recommendation.Reason, "", 0
}
