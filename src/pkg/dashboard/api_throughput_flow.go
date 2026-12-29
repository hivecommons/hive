package dashboard

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The Throughput section's flow diagram (hivecommons/hive#28087): an
// income-statement view of one cohort — every issue opened in a chosen
// window (24 hours, 7 days or 30 days) — traced to where the work came
// from and where it went. The card answers two questions the counts
// cannot: who brought the work in, and what happened to the rest.
//
// One fixed cohort, four existing records, no new persistence and no
// GitHub call:
//
//   - the cohort and each item's open/close times come from the durable
//     issue-activity rollup the metrics collector refreshes hourly
//     (issue_activity_rollup.go) — GitHub truth for every author, so a
//     human-filed issue is as visible as a hive-filed one;
//   - the source bands come from the rollup's author kind, the same
//     classification the work-balance panel and the evidence backfill
//     read (github.IssueActivityAuthorKind) — there is no second
//     classifier here;
//   - "merged" comes from the merged ledger (merged_ledger.go): an issue
//     is merged when a ledger entry names it as the issue its PR was
//     nested under, best effort exactly as the tracker's "closed by #N"
//     chip reads it;
//   - the current stage and the wait of every still-open cohort issue
//     come from the Activity monitor's own rows (the cached
//     /api/stage-tracker items), so the diagram and the board cannot
//     disagree.
//
// Read-only reporting; nothing here is consulted by merge eligibility.

const (
	// throughputFlowDefaultHours is the window when ?hours is absent.
	throughputFlowDefaultHours = 24
	// throughputFlowMaxHours caps a window at 30 days: the issue rollup's
	// own lookback is 42 days, so a longer window would report a partial
	// cohort as if it were complete.
	throughputFlowMaxHours = 30 * 24
	// throughputFlowCacheTTL is how long a computed answer is reused. The
	// rollup refreshes hourly and the board every tracker build; five
	// minutes keeps the diagram honest without recomputing on every poll.
	throughputFlowCacheTTL = 5 * time.Minute
)

// ThroughputFlow band keys. Fixed vocabularies, shared by the server, the
// SPA and the tests, so the diagram, its table and the sum invariant all
// name the same bands.
const (
	throughputFlowSourceHuman   = "human"
	throughputFlowSourceAgent   = "agent"
	throughputFlowSourceBot     = "bot"
	throughputFlowSourceUnknown = "unknown"

	throughputFlowOutcomeMerged = "merged"
	throughputFlowOutcomeClosed = "closed"
	throughputFlowOutcomeOpen   = "open"

	throughputFlowStageOpen       = "open"
	throughputFlowStageClaimed    = "claimed"
	throughputFlowStagePR         = "pr"
	throughputFlowStageCI         = "ci"
	throughputFlowStageReview     = "review"
	throughputFlowStageMergeQueue = "merge_queue"
	throughputFlowStageMerged     = "merged"
	throughputFlowStageClosed     = "closed"

	throughputFlowFateWaiting  = "waiting_person"
	throughputFlowFateHeld     = "held"
	throughputFlowFateMoving   = "moving"
	throughputFlowFateOffBoard = "off_board"
	throughputFlowFateMerged   = "merged"
	throughputFlowFateClosed   = "closed"
)

// throughputFlowSourceLabels, throughputFlowOutcomeLabels,
// throughputFlowStageLabels and throughputFlowFateLabels name every band
// the response may carry. Labels live server-side so the diagram, its
// table and the exported image can never disagree about a category name.
var (
	throughputFlowSourceLabels = map[string]string{
		throughputFlowSourceHuman:   "opened by people",
		throughputFlowSourceAgent:   "opened by agents",
		throughputFlowSourceBot:     "opened by other automation",
		throughputFlowSourceUnknown: "source unrecorded",
	}
	throughputFlowOutcomeLabels = map[string]string{
		throughputFlowOutcomeMerged: "merged — a fix landed",
		throughputFlowOutcomeClosed: "closed without a merge",
		throughputFlowOutcomeOpen:   "still open",
	}
	throughputFlowStageLabels = map[string]string{
		throughputFlowStageOpen:       "Open",
		throughputFlowStageClaimed:    "Claimed",
		throughputFlowStagePR:         "PR in progress",
		throughputFlowStageCI:         "CI",
		throughputFlowStageReview:     "Review",
		throughputFlowStageMergeQueue: "Merge queue",
		throughputFlowStageMerged:     "Merged",
		throughputFlowStageClosed:     "Closed",
	}
	throughputFlowFateLabels = map[string]string{
		throughputFlowFateWaiting:  "waiting on a person",
		throughputFlowFateHeld:     "held",
		throughputFlowFateMoving:   "moving",
		throughputFlowFateOffBoard: "not on the board",
		throughputFlowFateMerged:   "merged",
		throughputFlowFateClosed:   "closed without merging",
	}
)

// ThroughputFlow is the GET /api/throughput-flow response.
type ThroughputFlow struct {
	GeneratedAt time.Time `json:"generated_at"`
	// Hours is the window actually applied (after clamping).
	Hours int `json:"hours"`
	// WindowStart is when the cohort window opens: the cohort is every
	// issue opened at or after it.
	WindowStart time.Time `json:"window_start"`
	// Repo is the exact repository filter applied, or empty for all repos.
	Repo string `json:"repo,omitempty"`
	// Cohort is the number of issues opened in the window — the total the
	// middle band draws and both right-hand sides must sum to.
	Cohort   int                    `json:"cohort"`
	Coverage ThroughputFlowCoverage `json:"coverage"`
	Outcome  ThroughputFlowOutcome  `json:"outcome"`
	Stage    ThroughputFlowStage    `json:"stage"`
}

// ThroughputFlowCoverage states whether the records behind the cohort
// cover the whole window. The rollup's Since is the earliest instant it
// covers completely; a window that starts before it may be missing items.
type ThroughputFlowCoverage struct {
	Complete bool      `json:"complete"`
	Since    time.Time `json:"since"`
	// Note is the one-sentence caption the card prints: what a partial
	// window means, or that the record covers it all.
	Note string `json:"note"`
}

// ThroughputFlowBand is one band of the diagram: a category and how many
// cohort items sit in it.
type ThroughputFlowBand struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// ThroughputFlowEdge is one band-to-band flow of the diagram, so the SPA
// can draw every ribbon without re-deriving the grouping.
type ThroughputFlowEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Count int    `json:"count"`
}

// ThroughputFlowOutcome is the "Where the work went" view: sources on the
// left, the cohort total in the middle, outcomes on the right. Every
// cohort item is in exactly one source band and exactly one outcome band,
// so Sources, Outcomes and Cohort all sum to the same number.
type ThroughputFlowOutcome struct {
	Sources  []ThroughputFlowBand `json:"sources"`
	Outcomes []ThroughputFlowBand `json:"outcomes"`
	// Edges carry source→outcome counts.
	Edges []ThroughputFlowEdge `json:"edges"`
}

// ThroughputFlowStage is the "By stage" view: where each cohort issue
// rests now (the seven pipeline stages plus the two terminal states) on
// the left of the ribbons, and what stopped or waits there on the right.
// Stages, Fates and Cohort all sum to the same number.
type ThroughputFlowStage struct {
	Stages []ThroughputFlowBand `json:"stages"`
	Fates  []ThroughputFlowBand `json:"fates"`
	// Edges carry stage→fate counts.
	Edges []ThroughputFlowEdge `json:"edges"`
}

// throughputFlowInputs is everything buildThroughputFlow reads, gathered
// by the handler and by nothing else, so the aggregation is testable
// without a server.
type throughputFlowInputs struct {
	// Rollup is the durable issue-activity rollup (the cohort).
	Rollup IssueActivityRollup
	// Items is the Activity monitor's open-item rows (current stage and
	// wait of the still-open cohort issues).
	Items []StageTrackerItem
	// Merged is the merged ledger's entries from WindowStart on: every PR
	// that could have closed a cohort issue.
	Merged []MergedLedgerEntry
}

// throughputFlowStageBand maps a stage number onto the diagram's stage
// bands. The ladder is the board's own: below 020 an issue is open; 020
// claimed; 030–045 a PR is under way or covers it; 050 the review swarm
// has it; 060–074 checks are pending or red and being fixed; 080 and
// later it sits at the merge gate. Merged and closed are terminal states
// the caller assigns, not stages the board reports.
func throughputFlowStageBand(stage int) string {
	switch {
	case stage >= 80:
		return throughputFlowStageMergeQueue
	case stage >= 60:
		return throughputFlowStageCI
	case stage >= 50:
		return throughputFlowStageReview
	case stage >= 30:
		return throughputFlowStagePR
	case stage >= 20:
		return throughputFlowStageClaimed
	default:
		return throughputFlowStageOpen
	}
}

// throughputFlowSourceBand maps the rollup's author kind onto a source
// band; an unrecorded kind is its own band rather than a silent drop.
func throughputFlowSourceBand(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "human":
		return throughputFlowSourceHuman
	case "agent":
		return throughputFlowSourceAgent
	case "bot":
		return throughputFlowSourceBot
	}
	return throughputFlowSourceUnknown
}

// buildThroughputFlow runs the diagram's aggregation for one window. The
// cohort is every issue in the rollup opened inside the window (repo
// filtered when repo is not empty); each member lands in exactly one
// source band, one outcome band, one stage band and one fate band, so
// every column sums to Cohort.
func buildThroughputFlow(in throughputFlowInputs, now time.Time, hours int, repo string) ThroughputFlow {
	if hours <= 0 {
		hours = throughputFlowDefaultHours
	}
	if hours > throughputFlowMaxHours {
		hours = throughputFlowMaxHours
	}
	windowStart := now.Add(-time.Duration(hours) * time.Hour)
	out := ThroughputFlow{
		GeneratedAt: now.UTC(),
		Hours:       hours,
		WindowStart: windowStart.UTC(),
		Repo:        repo,
	}

	// Coverage: the rollup says since when its record is complete.
	switch {
	case in.Rollup.Since.IsZero():
		out.Coverage = ThroughputFlowCoverage{
			Note: "No issue record yet — the flow appears once the metrics collector has run; it refreshes hourly.",
		}
	case windowStart.Before(in.Rollup.Since):
		out.Coverage = ThroughputFlowCoverage{
			Since: in.Rollup.Since.UTC(),
			Note: fmt.Sprintf("The issue record covers back to %s; the window starts before that, so items opened earlier in the window may be missing.",
				in.Rollup.Since.UTC().Format("2006-01-02 15:04 UTC")),
		}
	default:
		out.Coverage = ThroughputFlowCoverage{
			Complete: true,
			Since:    in.Rollup.Since.UTC(),
			Note:     "The issue record covers the whole window.",
		}
	}

	// The merged determination: a ledger entry whose PR was nested under
	// the issue. Only merges from the window's start on can close an issue
	// opened inside it, which is exactly the slice the handler passes.
	mergedClosed := map[string]bool{}
	for _, e := range in.Merged {
		if e.Issue <= 0 {
			continue
		}
		if repo != "" && !strings.EqualFold(e.Repo, repo) {
			continue
		}
		mergedClosed[strings.ToLower(e.Repo)+"#"+strconv.Itoa(e.Issue)] = true
	}

	// The board's own rows: the current stage and wait of the still-open
	// cohort issues.
	type flowBoardRow struct {
		stage      int
		needsHuman bool
		onHold     bool
	}
	board := map[string]flowBoardRow{}
	for _, it := range in.Items {
		if it.Kind != "issue" {
			continue
		}
		if repo != "" && !strings.EqualFold(it.Repo, repo) {
			continue
		}
		board[strings.ToLower(it.Repo)+"#"+strconv.Itoa(it.Number)] = flowBoardRow{stage: it.Stage, needsHuman: it.NeedsHuman, onHold: it.OnHold}
	}

	srcCounts := map[string]int{}
	outcomeCounts := map[string]int{}
	stageCounts := map[string]int{}
	fateCounts := map[string]int{}
	srcOutcome := map[[2]string]int{}
	stageFate := map[[2]string]int{}

	// One minute of clock skew, the same slack the merged ledger's Summary
	// allows: an issue GitHub dates a breath into the future still counts.
	future := now.Add(time.Minute)
	for _, a := range in.Rollup.Issues {
		if repo != "" && !strings.EqualFold(a.Repo, repo) {
			continue
		}
		if a.CreatedAt.IsZero() || a.CreatedAt.Before(windowStart) || a.CreatedAt.After(future) {
			continue
		}
		key := strings.ToLower(a.Repo) + "#" + strconv.Itoa(a.Number)
		src := throughputFlowSourceBand(a.Kind)

		// Exactly one outcome, one stage and one fate per item. Merged is
		// checked first — the ledger's merge fact is sharper than a rollup
		// that may not have caught the close yet — then the rollup's close,
		// and only then the board's view of a still-open issue.
		var outcome, stage, fate string
		switch {
		case mergedClosed[key]:
			outcome, stage, fate = throughputFlowOutcomeMerged, throughputFlowStageMerged, throughputFlowFateMerged
		case !a.ClosedAt.IsZero() && !a.ClosedAt.After(future):
			outcome, stage, fate = throughputFlowOutcomeClosed, throughputFlowStageClosed, throughputFlowFateClosed
		default:
			outcome = throughputFlowOutcomeOpen
			if row, ok := board[key]; ok {
				stage = throughputFlowStageBand(row.stage)
				switch {
				case row.needsHuman:
					fate = throughputFlowFateWaiting
				case row.onHold:
					fate = throughputFlowFateHeld
				default:
					fate = throughputFlowFateMoving
				}
			} else {
				// Open, but the monitor does not list it: a standing meta
				// issue, a filtered row or an item outside the enumeration.
				// Said, not folded silently into "moving".
				stage, fate = throughputFlowStageOpen, throughputFlowFateOffBoard
			}
		}

		out.Cohort++
		srcCounts[src]++
		outcomeCounts[outcome]++
		stageCounts[stage]++
		fateCounts[fate]++
		srcOutcome[[2]string{src, outcome}]++
		stageFate[[2]string{stage, fate}]++
	}

	out.Outcome = ThroughputFlowOutcome{
		Sources: throughputFlowBands(throughputFlowSourceLabels, []string{
			throughputFlowSourceHuman, throughputFlowSourceAgent, throughputFlowSourceBot, throughputFlowSourceUnknown,
		}, srcCounts),
		Outcomes: throughputFlowBands(throughputFlowOutcomeLabels, []string{
			throughputFlowOutcomeMerged, throughputFlowOutcomeClosed, throughputFlowOutcomeOpen,
		}, outcomeCounts),
		Edges: throughputFlowEdges(srcOutcome),
	}
	out.Stage = ThroughputFlowStage{
		Stages: throughputFlowBands(throughputFlowStageLabels, []string{
			throughputFlowStageOpen, throughputFlowStageClaimed, throughputFlowStagePR,
			throughputFlowStageCI, throughputFlowStageReview, throughputFlowStageMergeQueue,
			throughputFlowStageMerged, throughputFlowStageClosed,
		}, stageCounts),
		Fates: throughputFlowBands(throughputFlowFateLabels, []string{
			throughputFlowFateWaiting, throughputFlowFateHeld, throughputFlowFateMoving,
			throughputFlowFateOffBoard, throughputFlowFateMerged, throughputFlowFateClosed,
		}, fateCounts),
		Edges: throughputFlowEdges(stageFate),
	}
	return out
}

// throughputFlowBands assembles one column's bands in a fixed order with
// their labels; a band with no items is carried as a zero so the shape of
// the answer never depends on the data.
func throughputFlowBands(labels map[string]string, order []string, counts map[string]int) []ThroughputFlowBand {
	out := make([]ThroughputFlowBand, 0, len(order))
	for _, key := range order {
		out = append(out, ThroughputFlowBand{Key: key, Label: labels[key], Count: counts[key]})
	}
	return out
}

// throughputFlowEdges turns the band-to-band counts into a deterministic,
// count-sorted edge list; zero-count flows carry no ribbon.
func throughputFlowEdges(counts map[[2]string]int) []ThroughputFlowEdge {
	keys := make([][2]string, 0, len(counts))
	for k := range counts {
		if counts[k] > 0 {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		if keys[i][0] != keys[j][0] {
			return keys[i][0] < keys[j][0]
		}
		return keys[i][1] < keys[j][1]
	})
	out := make([]ThroughputFlowEdge, 0, len(keys))
	for _, k := range keys {
		out = append(out, ThroughputFlowEdge{From: k[0], To: k[1], Count: counts[k]})
	}
	return out
}

// handleThroughputFlow serves GET /api/throughput-flow?hours=N[&repo=…].
// Answers are cached per (hours, repo) for throughputFlowCacheTTL: the
// rollup behind them refreshes at most hourly and the board at its own
// pace, so a recomputation per poll would buy nothing.
func (s *Server) handleThroughputFlow(w http.ResponseWriter, r *http.Request) {
	hours := throughputFlowDefaultHours
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			jsonError(w, "hours must be a positive integer (24, 168 or 720)", http.StatusBadRequest)
			return
		}
		hours = n
	}
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repo != "" && !validPRThroughputRepo(repo) {
		jsonError(w, "repo must be owner/name", http.StatusBadRequest)
		return
	}

	cacheKey := strconv.Itoa(hours) + "|" + strings.ToLower(repo)
	now := time.Now()
	s.throughputFlowCacheMu.Lock()
	if entry, ok := s.throughputFlowCache[cacheKey]; ok && now.Sub(entry.at) < throughputFlowCacheTTL {
		s.throughputFlowCacheMu.Unlock()
		jsonResponse(w, entry.flow)
		return
	}
	s.throughputFlowCacheMu.Unlock()

	in := throughputFlowInputs{
		Rollup: loadIssueActivityRollup(issueActivityPath),
		Items:  s.throughputFlowBoardItems(),
		Merged: s.mergedLedger().Since(now.Add(-time.Duration(hours)*time.Hour), now),
	}
	flow := buildThroughputFlow(in, now, hours, repo)

	s.throughputFlowCacheMu.Lock()
	if s.throughputFlowCache == nil {
		s.throughputFlowCache = map[string]throughputFlowCacheEntry{}
	}
	s.throughputFlowCache[cacheKey] = throughputFlowCacheEntry{at: now, flow: flow}
	s.throughputFlowCacheMu.Unlock()
	jsonResponse(w, flow)
}

// throughputFlowBoardItems copies the Activity monitor's cached rows for
// the diagram's still-open cohort issues, the same rows
// itemOpenedOnBoard reads.
func (s *Server) throughputFlowBoardItems() []StageTrackerItem {
	s.stageTrackerCacheMu.Lock()
	defer s.stageTrackerCacheMu.Unlock()
	if len(s.stageTrackerCache.items) == 0 {
		return nil
	}
	out := make([]StageTrackerItem, len(s.stageTrackerCache.items))
	copy(out, s.stageTrackerCache.items)
	return out
}

// throughputFlowCacheEntry is one memoised /api/throughput-flow answer.
type throughputFlowCacheEntry struct {
	at   time.Time
	flow ThroughputFlow
}
