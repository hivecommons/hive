package dashboard

import (
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Focused desktop widgets (RFC #22969 S-51 follow-up).
//
// The monolithic hive-status widget rendered the governor, the agent grid and
// the repo chips in one card. The five handlers below each serve ONE panel a
// desktop widget can poll on its own: activity, cost, governor, contributors
// and customers. Every payload is aggregate-only and read-only, admitted by the
// widget token exactly like /api/widget/summary and /api/widget/skin. None
// requires the status snapshot to exist: a hive that has not built one yet (or
// a test server) gets a valid, empty payload rather than an error, so the
// widget always renders its plain fallback.

const (
	// widgetActivityWindowHours is the default window the activity panel counts
	// over: one day, the desktop glance.
	widgetActivityWindowHours = 24
	// widgetActivityRecentRuns caps the recent-run list so the payload (and the
	// card) stays small.
	widgetActivityRecentRuns = 5
	// widgetCostWindowHours bounds the cost sparkline: two days of snapshots.
	widgetCostWindowHours = 48
	// widgetCostMaxPoints caps the sparkline length regardless of snapshot
	// density.
	widgetCostMaxPoints = 288
	// widgetContributorsTop is how many contributors the panel names.
	widgetContributorsTop = 5
	// widgetActivityDetailMaxItems bounds the activity-detail item list so a
	// big queue cannot bloat the payload or the card. The header counts still
	// describe the whole queue; the list is what is truncated.
	widgetActivityDetailMaxItems = 40
	// widgetActivityDetailTitleMax caps a rendered title so one long title
	// cannot dominate a row.
	widgetActivityDetailTitleMax = 80
	// widgetActivityDetailHoldLabel / ReleaseHoldLabel are the widget's short
	// control labels. The full sentences live in the row's tooltip; the chip
	// itself stays one or two words so it does not widen the row.
	widgetActivityDetailHoldLabel    = "Hold"
	widgetActivityDetailReleaseLabel = "Release hold"
	// widgetUsageMaxProviders bounds the mini usage horseshoes the cost and
	// governor panels carry so a hive with many providers keeps a compact row.
	widgetUsageMaxProviders = 4
)

// widgetStatusSnapshot returns the current status payload (may be nil) under
// the read lock, the same way handleWidget reads it.
func (s *Server) widgetStatusSnapshot() *StatusPayload {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return s.status
}

// ── Activity ────────────────────────────────────────────────────────────────

type widgetActivityRun struct {
	Title       string `json:"title"`
	Repo        string `json:"repo,omitempty"`
	Stage       string `json:"stage,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	CompletedAt string `json:"completedAt,omitempty"`
}

// widgetActivityResponse is the activity panel: recent runs, the PRs and
// issues the hive opened, and every merge observed in the watched repos, over
// the window, with a compact per-bucket merge sparkline.
//
// What each count measures (all over the same trailing WindowHours window,
// UTC, half-open [Since, now); the sources are the audit actions named):
//   - Merged: pr_merged entries, one per PR (terminal picks dedupe a merge
//     the hive made and then observed): every merge the hive performed
//     (sweep/queue/relay/forge/dashboard) plus every merge the PR poller
//     observed in a watched repo, whoever merged it (hive, human or other
//     automation). A PR opened before the window, by anyone, still counts
//     when it merges inside the window, so Merged can legitimately exceed
//     PRsOpened by an order of magnitude: they measure different populations
//     (any-author terminal events vs hive-filed creations).
//   - PRsOpened: agent_pr_created entries only: PRs the hive's agents opened.
//   - IssuesCreated: agent_issue_created + hive_issue_created entries only:
//     issues the hive filed.
//   - Closed: pr_closed entries: PRs closed without merging (hive-closed or
//     observed); a merged PR is never also counted here.
//
// The sparkline is the per-bucket Merged count (BucketSeconds per bucket)
// over the same window, with the still-filling trailing bucket trimmed.
type widgetActivityResponse struct {
	Available     bool   `json:"available"`
	WindowHours   int    `json:"windowHours"`
	Since         string `json:"since,omitempty"`
	PRsOpened     int    `json:"prsOpened"`
	IssuesCreated int    `json:"issuesCreated"`
	Merged        int    `json:"merged"`
	Closed        int    `json:"closed"`
	BucketSeconds int    `json:"bucketSeconds"`
	Sparkline     []int  `json:"sparkline"`
	// SparklinePartialOmitted is true when the trailing, still-filling bucket
	// was dropped: a per-interval series drawn with a partial sample reads as
	// a false collapse to zero at the right edge.
	SparklinePartialOmitted bool `json:"sparklinePartialOmitted"`
	// RunsKnown reports whether the run-history source could project runs at
	// all. False means the status snapshot carries no RunHistory block, which
	// RunHistory's own contract says must render "runs unknown", never zero:
	// an empty RecentRuns is then a missing source, not missing activity.
	// True with an empty RecentRuns means the history exists and genuinely
	// has no finished runs. RecentRuns itself is NOT window-filtered: it is
	// the most recent finished runs whenever they completed.
	RunsKnown  bool                `json:"runsKnown"`
	RecentRuns []widgetActivityRun `json:"recentRuns"`
}

func (s *Server) handleWidgetActivity(w http.ResponseWriter, r *http.Request) {
	s.setWidgetSkinDigest(w, r)
	resp := widgetActivityResponse{
		WindowHours: widgetActivityWindowHours,
		Sparkline:   []int{},
		RecentRuns:  []widgetActivityRun{},
	}
	status := s.widgetStatusSnapshot()
	resp.Available = status != nil

	audit := s.audit
	if audit == nil {
		audit = &AuditLog{}
	}
	now := time.Now().UTC()
	hours := widgetActivityWindowHours
	throughput := buildPRThroughputWindow(
		qualifyPRThroughputEntries(prThroughputEntries(audit), s.mergedRepoQualifier()),
		now, hours, "", prThroughputRoleMerged,
	)
	resp.Since = throughput.Since
	resp.PRsOpened = throughput.Opened
	resp.Merged = throughput.Merged
	resp.Closed = throughput.Closed
	resp.BucketSeconds = throughput.BucketSeconds
	for _, b := range throughput.Buckets {
		resp.Sparkline = append(resp.Sparkline, b.Merged)
	}
	// The final bucket is the current, still-filling hour; drawing it makes the
	// line dive toward zero at the right edge from nothing but incompleteness.
	resp.Sparkline, resp.SparklinePartialOmitted = trimPartialSparkline(resp.Sparkline)
	resp.IssuesCreated = widgetIssueCreatedCount(prThroughputEntries(audit), now, hours)

	if status != nil && status.RunHistory != nil {
		// The run history could be projected: an empty Recent below is a real
		// "no finished runs", never a missing source rendered as none.
		resp.RunsKnown = true
		for i := len(status.RunHistory.Recent) - 1; i >= 0 && len(resp.RecentRuns) < widgetActivityRecentRuns; i-- {
			run := status.RunHistory.Recent[i]
			resp.RecentRuns = append(resp.RecentRuns, widgetActivityRun{
				Title:       run.Title,
				Repo:        run.Repo,
				Stage:       run.Stage,
				Outcome:     run.Outcome,
				CompletedAt: run.CompletedAt,
			})
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, resp)
}

// widgetIssueCreatedCount counts issue-creation audit entries inside the
// window. Issues are not part of PRThroughput's Opened (which counts PRs only),
// so the activity panel reports them separately.
func widgetIssueCreatedCount(entries []AuditEntry, now time.Time, hours int) int {
	since := now.Add(-time.Duration(hours) * time.Hour)
	count := 0
	for _, e := range entries {
		if e.Action != ghpkg.AuditActionAgentIssueCreated && e.Action != ghpkg.AuditActionHiveIssueCreated {
			continue
		}
		t, ok := prThroughputTime(e)
		if !ok || t.Before(since) || !t.Before(now) {
			continue
		}
		count++
	}
	return count
}

// ── Cost ────────────────────────────────────────────────────────────────────

type widgetCostPoint struct {
	T   int64   `json:"t"`
	USD float64 `json:"usd"`
}

// widgetCostResponse is the cost panel: current spend, the day/week/month
// windows, the projection against the budget, and a cumulative-$ sparkline.
type widgetCostResponse struct {
	Available      bool              `json:"available"`
	TotalUSD       float64           `json:"totalUsd"`
	HourUSD        float64           `json:"hourUsd"`
	DayUSD         float64           `json:"dayUsd"`
	WeekUSD        float64           `json:"weekUsd"`
	MonthUSD       float64           `json:"monthUsd"`
	WindowsPriced  bool              `json:"windowsPriced"`
	BudgetPctUsed  float64           `json:"budgetPctUsed"`
	ProjectedPct   float64           `json:"projectedPct"`
	HoursRemaining float64           `json:"hoursRemaining"`
	TokenInput     int64             `json:"tokenInput"`
	TokenOutput    int64             `json:"tokenOutput"`
	WindowHours    int               `json:"windowHours"`
	Sparkline      []widgetCostPoint `json:"sparkline"`
	// Usage is the bounded per-provider mini horseshoe row (max
	// widgetUsageMaxProviders): provider label + % left only.
	Usage []widgetUsageReading `json:"usage"`
}

func (s *Server) handleWidgetCost(w http.ResponseWriter, r *http.Request) {
	s.setWidgetSkinDigest(w, r)
	resp := widgetCostResponse{
		WindowHours: widgetCostWindowHours,
		Sparkline:   []widgetCostPoint{},
		Usage:       []widgetUsageReading{},
	}
	status := s.widgetStatusSnapshot()
	resp.Available = status != nil

	resp.TotalUSD = s.estimatedCost().TotalUSD
	if status != nil {
		resp.HourUSD = status.FleetRun.HourUSD
		resp.DayUSD = status.FleetRun.DayUSD
		resp.WeekUSD = status.FleetRun.WeekUSD
		resp.MonthUSD = status.FleetRun.MonthUSD
		resp.WindowsPriced = status.FleetRun.WindowsPriced
		resp.BudgetPctUsed = status.Budget.PctUsed
		resp.ProjectedPct = status.Budget.ProjectedPct
		resp.HoursRemaining = status.Budget.HoursRemaining
		resp.TokenInput = status.Tokens.Totals.Input
		resp.TokenOutput = status.Tokens.Totals.Output
	}

	// The cost sparkline is cumulative estimated $, trimmed to the window and
	// capped so a dense snapshot ring cannot bloat the payload.
	cutoff := time.Now().Add(-time.Duration(widgetCostWindowHours) * time.Hour).UnixMilli()
	hist := s.CostHistory()
	for _, e := range hist {
		if e.Timestamp < cutoff {
			continue
		}
		// The sparkline is a CUMULATIVE estimated-$ series: a running total can
		// never decrease. A poll that read a partial or stale source lands a
		// sample below its predecessor; carry the predecessor forward so the
		// widget never draws a phantom cliff. Real growth is left untouched
		// (the series also has irregular gaps, which are acceptable as-is).
		usd := e.USD
		if n := len(resp.Sparkline); n > 0 && usd < resp.Sparkline[n-1].USD {
			usd = resp.Sparkline[n-1].USD
		}
		resp.Sparkline = append(resp.Sparkline, widgetCostPoint{T: e.Timestamp, USD: usd})
	}
	if len(resp.Sparkline) > widgetCostMaxPoints {
		resp.Sparkline = resp.Sparkline[len(resp.Sparkline)-widgetCostMaxPoints:]
	}

	resp.Usage = s.widgetUsageReadings()

	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, resp)
}

// ── Governor ────────────────────────────────────────────────────────────────

type widgetGovernorBudget struct {
	PctUsed        float64 `json:"pctUsed"`
	ProjectedPct   float64 `json:"projectedPct"`
	HoursRemaining float64 `json:"hoursRemaining"`
	Exhausted      bool    `json:"exhausted"`
}

type widgetGovernorHold struct {
	Issues int `json:"issues"`
	PRs    int `json:"prs"`
	Total  int `json:"total"`
}

// widgetGovernorResponse is the governor panel: status first (active, mode,
// breaker), then the budget, holds and paused lanes. Minimal numbers.
type widgetGovernorResponse struct {
	Available      bool     `json:"available"`
	Active         bool     `json:"active"`
	Mode           string   `json:"mode"`
	NextKick       string   `json:"nextKick,omitempty"`
	BreakerEngaged bool     `json:"breakerEngaged"`
	BreakerAgents  []string `json:"breakerAgents"`
	Issues         int      `json:"issues"`
	PRs            int      `json:"prs"`
	// BacklogIssues and BacklogPRs split the tracker's whole open backlog by
	// kind, and NeedsHuman counts the items parking on a person — the same
	// figures the activity-detail panel's BP header reports.
	BacklogIssues    int                  `json:"backlogIssues"`
	BacklogPRs       int                  `json:"backlogPRs"`
	NeedsHuman       int                  `json:"needsHuman"`
	Budget           widgetGovernorBudget `json:"budget"`
	Hold             widgetGovernorHold   `json:"hold"`
	SuppressedLanes  []string             `json:"suppressedLanes"`
	LanePauseReasons map[string]string    `json:"lanePauseReasons"`
	LaneQueueDepths  map[string]int       `json:"laneQueueDepths"`
	CoveredLanes     map[string]string    `json:"coveredLanes"`
	// Usage is the bounded per-provider mini horseshoe row (max
	// widgetUsageMaxProviders): provider label + % left only.
	Usage []widgetUsageReading `json:"usage"`
}

func (s *Server) handleWidgetGovernor(w http.ResponseWriter, r *http.Request) {
	s.setWidgetSkinDigest(w, r)
	resp := widgetGovernorResponse{
		BreakerAgents:    []string{},
		SuppressedLanes:  []string{},
		LanePauseReasons: map[string]string{},
		LaneQueueDepths:  map[string]int{},
		CoveredLanes:     map[string]string{},
		Usage:            []widgetUsageReading{},
	}
	status := s.widgetStatusSnapshot()
	resp.Available = status != nil

	if s.deps != nil && s.deps.AgentMgr != nil {
		resp.BreakerEngaged, resp.BreakerAgents = s.deps.AgentMgr.BreakerState()
		if resp.BreakerAgents == nil {
			resp.BreakerAgents = []string{}
		}
	}

	if status != nil {
		gov := status.Governor
		resp.Active = gov.Active
		resp.Mode = gov.Mode
		resp.NextKick = gov.NextKick
		resp.Issues = gov.Issues
		resp.PRs = gov.PRs
		resp.SuppressedLanes = append(resp.SuppressedLanes, gov.SuppressedLanes...)
		for lane, reason := range gov.LanePauseReasons {
			resp.LanePauseReasons[lane] = reason
		}
		for lane, depth := range gov.LaneQueueDepths {
			resp.LaneQueueDepths[lane] = depth
		}
		for lane, cov := range gov.CoveredLanes {
			if len(cov.Contributors) > 0 {
				resp.CoveredLanes[lane] = cov.Contributors[0]
			}
		}
		resp.Budget = widgetGovernorBudget{
			PctUsed:        status.Budget.PctUsed,
			ProjectedPct:   status.Budget.ProjectedPct,
			HoursRemaining: status.Budget.HoursRemaining,
			Exhausted:      status.Budget.Exhausted,
		}
		resp.Hold = widgetGovernorHold{
			Issues: status.Hold.Issues,
			PRs:    status.Hold.PRs,
			Total:  status.Hold.Total,
		}
		// Reuse the activity-detail backlog split so the two panels cannot
		// disagree on issues vs PRs or the needs-human count.
		now := time.Now().UTC()
		if tr := s.widgetTrackerPayload(r, status, now); tr != nil {
			resp.BacklogIssues, resp.BacklogPRs = widgetBacklogSplit(tr)
			resp.NeedsHuman = tr.NeedsHuman
		}
	}

	resp.Usage = s.widgetUsageReadings()

	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, resp)
}

// ── Contributors ────────────────────────────────────────────────────────────

type widgetContributor struct {
	Login      string `json:"login"`
	PRs        int    `json:"prs"`
	Completed  int    `json:"completed"`
	TrustTier  string `json:"trustTier,omitempty"`
	LastActive string `json:"lastActive,omitempty"`
}

// widgetContributorsResponse is the contributors panel: the pool counters and
// the top contributors by PRs reported. Contributor identities are not private
// (unlike customers); only the customers panel is aggregate-only.
type widgetContributorsResponse struct {
	Available  bool                `json:"available"`
	Registered int                 `json:"registered"`
	Online     int                 `json:"online"`
	Active     int                 `json:"active"`
	Abandoned  int                 `json:"abandoned"`
	TotalPRs   int                 `json:"totalPrs"`
	Top        []widgetContributor `json:"top"`
}

func (s *Server) handleWidgetContributors(w http.ResponseWriter, r *http.Request) {
	s.setWidgetSkinDigest(w, r)
	resp := widgetContributorsResponse{Top: []widgetContributor{}}
	status := s.widgetStatusSnapshot()
	resp.Available = status != nil

	if status != nil && status.ContributorPool != nil {
		pool := status.ContributorPool
		resp.Registered = pool.Registered
		resp.Online = pool.Online
		resp.Active = pool.Active
		resp.Abandoned = pool.Abandoned
	} else {
		pool := s.BuildContributorPoolStatus()
		if pool != nil {
			resp.Registered = pool.Registered
			resp.Online = pool.Online
			resp.Active = pool.Active
			resp.Abandoned = pool.Abandoned
		}
	}

	profiles := listContributorProfiles()
	sort.SliceStable(profiles, func(i, j int) bool {
		if profiles[i].TasksWithPR != profiles[j].TasksWithPR {
			return profiles[i].TasksWithPR > profiles[j].TasksWithPR
		}
		return profiles[i].TasksCompleted > profiles[j].TasksCompleted
	})
	for _, p := range profiles {
		resp.TotalPRs += p.TasksWithPR
		if len(resp.Top) >= widgetContributorsTop || p.GitHubUsername == "" {
			continue
		}
		resp.Top = append(resp.Top, widgetContributor{
			Login:      p.GitHubUsername,
			PRs:        p.TasksWithPR,
			Completed:  p.TasksCompleted,
			TrustTier:  p.TrustTier,
			LastActive: p.LastActive,
		})
	}

	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, resp)
}

// ── Customers ───────────────────────────────────────────────────────────────

// CustomerAggregate is the derived, aggregate-only customers view the widget
// renders. It mirrors pkg/customers.Stats but lives here so the dashboard
// package keeps its "no import of the people store" boundary. It carries
// NUMBERS ONLY: no name, identity, domain or repository can be represented.
type CustomerAggregate struct {
	Derived            bool           `json:"derived"`
	Total              int            `json:"total"`
	New7d              int            `json:"new7d"`
	New30d             int            `json:"new30d"`
	Previous30d        int            `json:"previous30d"`
	GrowthPct          float64        `json:"growthPct"`
	Active7d           int            `json:"active7d"`
	Active30d          int            `json:"active30d"`
	ByTag              map[string]int `json:"byTag"`
	Satisfaction       map[string]int `json:"satisfaction"`
	PendingSuggestions int            `json:"pendingSuggestions"`
	Sparkline          []int          `json:"sparkline"`
	// SparklinePartialOmitted is true when the trailing, still-filling day was
	// dropped (same false-collapse reason as the activity panel).
	SparklinePartialOmitted bool `json:"sparklinePartialOmitted"`
}

// customerAggregateSource is implemented by the customers adapter
// (cmd/hive/customerswire.go). The dashboard holds only the interface so it can
// serve the aggregate without importing the people store; a hive with the
// customers feature off simply does not implement it and the widget renders the
// empty, derived-labelled payload.
type customerAggregateSource interface {
	CustomerAggregate() (CustomerAggregate, bool)
}

func (s *Server) handleWidgetCustomers(w http.ResponseWriter, r *http.Request) {
	s.setWidgetSkinDigest(w, r)
	resp := CustomerAggregate{
		Derived:      true,
		ByTag:        map[string]int{},
		Satisfaction: map[string]int{},
		Sparkline:    []int{},
	}
	if h := s.customers.Load(); h != nil && h.svc != nil {
		if src, ok := h.svc.(customerAggregateSource); ok {
			if agg, ok := src.CustomerAggregate(); ok {
				resp = agg
				resp.Derived = true
				if resp.ByTag == nil {
					resp.ByTag = map[string]int{}
				}
				if resp.Satisfaction == nil {
					resp.Satisfaction = map[string]int{}
				}
				if resp.Sparkline == nil {
					resp.Sparkline = []int{}
				}
				resp.Sparkline, resp.SparklinePartialOmitted = trimPartialSparkline(resp.Sparkline)
				resp.GrowthPct = customerGrowthPct(resp.New30d, resp.Previous30d)
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, resp)
}

// customerGrowthPct is the period-over-period growth of the 30-day new-person
// count. A zero previous period reports 0 rather than dividing by zero; the
// widget shows "new base" when total>0 and previous is 0.
func customerGrowthPct(current, previous int) float64 {
	if previous <= 0 {
		return 0
	}
	return (float64(current-previous) / float64(previous)) * 100
}

// ── Activity detail ─────────────────────────────────────────────────────────

type widgetActivityDetailLane struct {
	Number int    `json:"number"`
	Name   string `json:"name"`
}

// widgetActivityDetailLaneNumbers is the Activity Monitor's main strip — the
// columns stage_tracker_vocabulary.go's trackerColumn* constants head, in
// pipeline order — plus the merged cap. It mirrors the SPA's
// STAGE_TRACKER_PATH ([0, 10, 20, 30, 50, 80]) plus its ✓ merged cap, so the
// widget reads the same lanes the monitor draws rather than inventing a new
// taxonomy. Each item's progress is stageTrackerItemColumn resolved against
// this list.
var widgetActivityDetailLaneNumbers = []int{
	trackerColumnOpen,
	trackerColumnActionable,
	trackerColumnClaimed,
	trackerColumnPR,
	trackerColumnReview,
	trackerColumnMergeGate,
	trackerColumnMerged,
}

// widgetActivityDetailLaneName is a lane's operator-facing heading: "Open" and
// "Merged" for the two caps, else the stage's short caption the monitor's
// column header prints (stageTrackerShort), derived from the same source.
func widgetActivityDetailLaneName(column int) string {
	switch column {
	case trackerColumnOpen:
		return "Open"
	case trackerColumnMerged:
		return "Merged"
	}
	if st := stageByNumber(column); st != stagelabels.None {
		if short := stageTrackerShort(st); short != "" {
			return short
		}
	}
	return strconv.Itoa(column)
}

func widgetActivityDetailLanes() []widgetActivityDetailLane {
	lanes := make([]widgetActivityDetailLane, 0, len(widgetActivityDetailLaneNumbers))
	for _, n := range widgetActivityDetailLaneNumbers {
		lanes = append(lanes, widgetActivityDetailLane{Number: n, Name: widgetActivityDetailLaneName(n)})
	}
	return lanes
}

type widgetActivityDetailItem struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Stage  int    `json:"stage"`
	// PR is, on an issue row, the furthest-along PR drawn on that row (the
	// one the monitor's stageTrackerSortKey anchors the row on); Stage, Lane
	// and the age are then that PR's. 0 when the row's own item leads, so a
	// single item (an issue with no PR yet, or a PR with no nested issue)
	// stays one entry.
	PR int `json:"pr,omitempty"`
	// PRTitle is the paired PR's title when PR is set — the second line the
	// widget renders under the issue's own kind/number and title. Empty for
	// an unpaired row. It is trimmed the same way as Title.
	PRTitle          string `json:"prTitle,omitempty"`
	Lane             int    `json:"lane"`
	LaneName         string `json:"laneName"`
	AgeSeconds       int64  `json:"ageSeconds"`
	NeedsHuman       bool   `json:"needsHuman"`
	OnHold           bool   `json:"onHold"`
	NeedsHumanReason string `json:"needsHumanReason,omitempty"`
	// CI is the row's head state the decision letters depend on:
	// "green", "red", "inconclusive", "running", or "" when unknown. On a
	// red or inconclusive head the widget hides the approve and merge
	// letters; only a head with a check actually failing names the delegate
	// letter "Ask author to fix CI", the same matrix as the Activity Monitor
	// (human_gate.ci).
	CI string `json:"ci,omitempty"`
	// SentinelAlert is true when a sentinel alert is open on the row's head.
	// A sentinel hold is a maintainer confirmation, so its delegate letter
	// stays "Let hive decide" even on a red head (hivecommons/hive#24344).
	SentinelAlert bool `json:"sentinelAlert,omitempty"`
	// Decisions are the row's human-decision verbs as the Activity Monitor
	// offers them, in the server's order: the parked row's own options
	// (Let hive decide, Approve, Accept triage) followed by the hold control
	// (Hold, or Release hold on a held row). The widget token is read-only,
	// so a decision renders as a labelled link that opens this exact item in
	// the dashboard, where the action executes under the operator's session.
	// Empty when the row offers none (a merged row, or a row nobody parked).
	Decisions []widgetActivityDetailDecision `json:"decisions,omitempty"`
	// ClaimantKind is who holds the row's live claim, in the tracker's author
	// kinds (hive / clanker / human) — the same claim record the Activity
	// Monitor's chevron suffix renders (stage_tracker_claimant.go), never
	// inferred from lane or age. ClaimantName is the compact holder identity
	// (the agent lane, the login, or the foreign hive) and ClaimantAgeSeconds
	// how long they have held the row. All three are omitempty, so an unheld
	// row's payload is unchanged and the widget draws no indicator.
	ClaimantKind       string `json:"claimantKind,omitempty"`
	ClaimantName       string `json:"claimantName,omitempty"`
	ClaimantAgeSeconds int64  `json:"claimantAgeSeconds,omitempty"`
}

// widgetActivityDetailDecision is one decision affordance on a widget row. It
// names the SPA action the dashboard would run and the operator-facing label
// the dashboard uses, so the widget reuses the monitor's wording instead of
// inventing its own. Enabled is the server's own answer (a held row's "Let
// hive decide" is off, and Reason says why); the widget links only the
// enabled ones.
type widgetActivityDetailDecision struct {
	Action  string `json:"action"`
	Label   string `json:"label"`
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty"`
}

// widgetActivityDetailResponse is the activity-detail panel: the hive's work
// lanes, a backlog / needs-human / moving header, and the bounded item list —
// each item with its lane progress (a chevron index) and age in the lane.
// Every count is over the Activity Monitor's rows (stageTrackerRowIndices),
// so Backlog and Total equal the monitor's count pill and the tracker's
// `rows`, not len(items) (hivecommons/hive#23622).
type widgetActivityDetailResponse struct {
	Available bool                       `json:"available"`
	Lanes     []widgetActivityDetailLane `json:"lanes"`
	Backlog   int                        `json:"backlog"`
	// Merged is the durable merge ledger's summary the Activity Monitor's
	// "Merged" chip reads (merged_ledger.go): AllTime is the number on that
	// chip, Today its count since midnight in TZ, Week the ledger's rolling
	// 7-day total, and Recent the repo/number
	// idents the monitor uses to settle a merge it just watched (the ledger's
	// newest entries united with the stage tracker's recently_merged window).
	// The block is a pointer so it is omitted when the stage-tracker payload
	// carries no merged ledger (an older hive, or no tracker yet): the widget
	// then hides its counter instead of drawing a fake zero. Reusing the
	// tracker's own summary keeps the widget's number identical to the
	// dashboard's by construction; DayStart carries the same midnight so a
	// merge the card watched land (but the ledger has not listed yet) is
	// added to "today" only when the dashboard's chip would add it too.
	Merged *widgetActivityDetailMerged `json:"merged,omitempty"`
	// BacklogIssues and BacklogPRs split the whole backlog by kind, computed
	// from the full tracker item set before the Items truncation.
	BacklogIssues int                        `json:"backlogIssues"`
	BacklogPRs    int                        `json:"backlogPRs"`
	NeedsHuman    int                        `json:"needsHuman"`
	OnHold        int                        `json:"onHold"`
	Moving        int                        `json:"moving"`
	Total         int                        `json:"total"`
	Truncated     bool                       `json:"truncated"`
	Items         []widgetActivityDetailItem `json:"items"`
}

// widgetActivityDetailMerged is the widget's copy of the durable merge
// ledger summary (StageTrackerMergedSummary), trimmed to what the card needs.
// AllTime, Today and Week carry the ledger's own numbers, never len(items). Recent
// carries only the identities of the newest merges — repo and number, no
// title, author or URL — because that is all the merge settlement the monitor
// does with them, and it keeps the widget payload free of PR content. TZ
// names the zone Today is computed in so the card's label can say which
// midnight it means, and DayStart is that midnight itself so the card can
// apply the same boundary to a merge it watched land but the ledger has not
// listed yet.
type widgetActivityDetailMerged struct {
	AllTime int `json:"allTime"`
	// Today counts merges since midnight in TZ.
	Today int `json:"today"`
	// DayStart is that midnight (RFC3339, in TZ). The Activity Monitor's
	// Merged chip adds a merge the tab watched land to its "today" only when
	// the merge is at or after day_start; the card reuses this instant so its
	// own "today" uses the identical boundary.
	// omitzero keeps an older hive's payload (no boundary) from emitting a
	// zero time the card would read as 1970.
	DayStart time.Time `json:"dayStart,omitzero"`
	// Week counts merges in the ledger's rolling 7-day window (the ledger's
	// total_7d: the 168 hours before the payload was built, not a calendar
	// week). It is a pointer so a payload from a hive that predates the window
	// omits the key while a genuine zero still emits `"week":0` — the widget
	// hides the 7d counter on absence, never on a real zero.
	Week *int   `json:"week,omitempty"`
	TZ   string `json:"tz,omitempty"`
	// VelocityPerHour is the merge rate over the trailing
	// VelocityWindowMinutes — the same mergedLedgerVelocity answer the
	// Activity Monitor's Merged chip renders, so the two surfaces agree by
	// construction. It is a pointer so a payload from an older hive (no
	// velocity in its tracker) omits the key while a genuine 0 still emits
	// `"velocityPerHour":0`: the card hides the rate on absence, never on a
	// real zero.
	VelocityPerHour *float64 `json:"velocityPerHour,omitempty"`
	// VelocityWindowMinutes names the rolling window the rate is measured
	// over (60), so the card's tooltip can say "trailing 60 min".
	VelocityWindowMinutes int `json:"velocityWindowMinutes,omitempty"`
	// MergedPerWeek is the projected merges per week, derived from
	// VelocityPerHour * 168. Nil when velocity is absent (older hive);
	// 0.0 when velocity is a genuine zero. Omitted when nil.
	MergedPerWeek *float64 `json:"mergedPerWeek,omitempty"`
	// MergedPerYear is the projected merges per year, derived from
	// VelocityPerHour * 8760. Nil when velocity is absent; 0.0 when zero.
	MergedPerYear *float64 `json:"mergedPerYear,omitempty"`
	// VelocitySeries is an hourly merges-per-hour series over the trailing
	// 24 hours (24 buckets, newest last), built from the ledger entries.
	// Nil when the ledger has no data for the window (older hive or no
	// merges in 24h); present (possibly all zeros) when the ledger covers
	// the window. Omitted when nil.
	VelocitySeries []float64                         `json:"velocitySeries,omitempty"`
	Recent         []widgetActivityDetailMergedEntry `json:"recent,omitempty"`
}

// widgetActivityDetailMergedEntry is one recent merge ident: the same
// repo#number key the Activity Monitor settles a merge on.
type widgetActivityDetailMergedEntry struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

// widgetActivityDetailMergedFrom projects the tracker's merged summary and
// recently-merged window into the widget's minimal block. The recent list is
// the monitor's union (ledger newest first, then the tracker window), deduped
// by repo#number and bounded to mergedLedgerRecentMax, so the widget settles
// a merge against exactly the idents the dashboard does.
func widgetActivityDetailMergedFrom(sum *StageTrackerMergedSummary, week *int, velocity *float64, velocityWindow *int, tr *StageTrackerResponse) *widgetActivityDetailMerged {
	if sum == nil {
		return nil
	}
	out := &widgetActivityDetailMerged{
		AllTime:               sum.AllTime,
		Today:                 sum.Today,
		DayStart:              sum.DayStart,
		Week:                  week,
		TZ:                    sum.TZ,
		VelocityPerHour:       sum.VelocityPerHour,
		MergedPerWeek:         sum.MergedPerWeek,
		MergedPerYear:         sum.MergedPerYear,
		VelocitySeries:        sum.VelocitySeries,
		VelocityWindowMinutes: sum.VelocityWindowMinutes,
	}
	seen := make(map[string]bool)
	add := func(repo string, number int) {
		if repo == "" || number <= 0 || len(out.Recent) >= mergedLedgerRecentMax {
			return
		}
		key := repo + "#" + strconv.Itoa(number)
		if seen[key] {
			return
		}
		seen[key] = true
		out.Recent = append(out.Recent, widgetActivityDetailMergedEntry{Repo: repo, Number: number})
	}
	for i := range sum.Recent {
		add(sum.Recent[i].Repo, sum.Recent[i].Number)
	}
	if tr != nil {
		for i := range tr.RecentlyMerged {
			add(tr.RecentlyMerged[i].Repo, tr.RecentlyMerged[i].Number)
		}
	}
	return out
}

// widgetTrackerPayload unmarshals the memoised stage-tracker payload for the
// activity-detail and governor panels. markServed=false adds no SSE nudges;
// preferStale keeps a widget poll from ever being the synchronous builder.
// Returns nil when the hive has no status snapshot or no payload yet.
func (s *Server) widgetTrackerPayload(r *http.Request, status *StatusPayload, now time.Time) *StageTrackerResponse {
	if status == nil {
		return nil
	}
	body, _, _, _ := s.stageTrackerPayloadFrom(r.Context(), status, now, false, true)
	if len(body) == 0 {
		return nil
	}
	var tr StageTrackerResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return nil
	}
	return &tr
}

// widgetBacklogSplit counts the tracker's whole item set by kind, the same
// "issue" vs "pr" semantics the stage tracker and monitor use. It runs over
// the full set before any widget truncation, so the header describes the whole
// backlog. Unknown kinds are counted as neither.
func widgetBacklogSplit(tr *StageTrackerResponse) (issues, prs int) {
	if tr == nil {
		return 0, 0
	}
	for i := range tr.Items {
		switch tr.Items[i].Kind {
		case "issue":
			issues++
		case "pr":
			prs++
		}
	}
	return issues, prs
}

// handleWidgetActivityDetail serves the activity-detail panel. It reuses the
// memoised /api/stage-tracker payload (never the synchronous builder) so a
// widget poll adds no evidence read, and reports the same lanes, rows,
// needs-human markers and per-row column the Activity Monitor renders. It
// carries the hive's own work queue (titles or short refs), never customer
// data, a token, a secret or a private setting.
func (s *Server) handleWidgetActivityDetail(w http.ResponseWriter, r *http.Request) {
	s.setWidgetSkinDigest(w, r)
	resp := widgetActivityDetailResponse{
		Lanes: widgetActivityDetailLanes(),
		Items: []widgetActivityDetailItem{},
	}
	status := s.widgetStatusSnapshot()
	resp.Available = status != nil
	if status != nil {
		now := time.Now().UTC()
		// markServed=false: an in-process reader adds no SSE nudges. preferStale
		// keeps this poll from ever being the synchronous tracker builder.
		body, _, _, _ := s.stageTrackerPayloadFrom(r.Context(), status, now, false, true)
		if len(body) > 0 {
			var tr StageTrackerResponse
			if err := json.Unmarshal(body, &tr); err == nil {
				// Probe for the presence of the `merged` block rather than
				// trusting the value struct: an older hive's payload omits it,
				// and a zero value there would read as a real "0 merged". A
				// pointer field is nil when the key is absent. Total7d is a
				// pointer within it for the same reason: an older tracker that
				// has the block but not the 7-day window must not report a
				// fake zero week.
				var mergedProbe struct {
					Merged *struct {
						Today                 int                 `json:"today"`
						Total7d               *int                `json:"total_7d"`
						AllTime               int                 `json:"all_time"`
						TZ                    string              `json:"tz"`
						DayStart              time.Time           `json:"day_start"`
						VelocityPerHour       *float64            `json:"velocity_per_hour"`
						VelocityWindowMinutes *int                `json:"velocity_window_minutes"`
						MergedPerWeek         *float64            `json:"merged_per_week"`
						MergedPerYear         *float64            `json:"merged_per_year"`
						VelocitySeries        []float64           `json:"velocity_series"`
						Recent                []MergedLedgerEntry `json:"recent"`
					} `json:"merged"`
				}
				if err := json.Unmarshal(body, &mergedProbe); err == nil && mergedProbe.Merged != nil {
					m := mergedProbe.Merged
					sum := &StageTrackerMergedSummary{
						AllTime:         m.AllTime,
						Today:           m.Today,
						TZ:              m.TZ,
						DayStart:        m.DayStart,
						Recent:          m.Recent,
						VelocityPerHour: m.VelocityPerHour,
						MergedPerWeek:   m.MergedPerWeek,
						MergedPerYear:   m.MergedPerYear,
						VelocitySeries:  m.VelocitySeries,
						VelocityWindowMinutes: func() int {
							// The window is only published when the velocity it
							// measures is: an older hive (nil velocity) must omit
							// both, never default to a live hive's 60 minutes.
							if m.VelocityPerHour == nil {
								return 0
							}
							if m.VelocityWindowMinutes != nil {
								return *m.VelocityWindowMinutes
							}
							return int(mergedLedgerVelocityWindow / time.Minute)
						}(),
					}
					resp.Merged = widgetActivityDetailMergedFrom(sum, m.Total7d, m.VelocityPerHour, m.VelocityWindowMinutes, &tr)
				}
				rows := widgetActivityDetailRows(&tr, now)
				resp.Total = len(rows)
				resp.Backlog = resp.Total
				// BP split counts the full item set by kind, before the item
				// list is truncated.
				resp.BacklogIssues, resp.BacklogPRs = widgetBacklogSplit(&tr)
				for _, row := range rows {
					if row.NeedsHuman {
						resp.NeedsHuman++
					}
					if row.OnHold {
						resp.OnHold++
					}
					if !row.NeedsHuman && !row.OnHold {
						resp.Moving++
					}
				}
				if len(rows) > widgetActivityDetailMaxItems {
					rows = rows[:widgetActivityDetailMaxItems]
				}
				resp.Items = rows
				resp.Truncated = len(resp.Items) < resp.Total
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, resp)
}

// widgetActivityDetailDecisionActions is the closed set of parked-row verbs the
// widget names on a row: the ones the monitor leads a decision target with
// (Let hive decide, Approve / Approve and let hive merge / Merge now, Accept
// triage). Every other menu verb (close, direction, reroute, adopt…) needs a
// dialog or context the dashboard owns, so it stays in the dashboard's row
// menu reached from the row link.
var widgetActivityDetailDecisionActions = map[string]bool{
	decisionActionDelegate:     true,
	decisionActionApprove:      true,
	decisionActionQueueMerge:   true,
	decisionActionMergeNow:     true,
	decisionActionAcceptTriage: true,
}

// widgetActivityDetailDecisions builds a row's decision affordances: the
// parked row's allowlisted options in the server's order, then the hold
// control. A merged row has no hold control (the monitor offers none); a held
// row offers Release hold instead of Hold. The labels are the server's own, so
// the widget speaks the dashboard's words.
func widgetActivityDetailDecisions(onHold, merged bool, dec *StageTrackerDecision) []widgetActivityDetailDecision {
	out := make([]widgetActivityDetailDecision, 0, 4)
	if dec != nil {
		for _, o := range dec.Options {
			if !widgetActivityDetailDecisionActions[o.Action] {
				continue
			}
			out = append(out, widgetActivityDetailDecision{
				Action:  o.Action,
				Label:   o.Label,
				Enabled: o.Enabled,
				Reason:  o.ReasonIfDisabled,
			})
		}
	}
	if !merged {
		if onHold {
			out = append(out, widgetActivityDetailDecision{Action: decisionActionRelease, Label: widgetActivityDetailReleaseLabel, Enabled: true})
		} else {
			out = append(out, widgetActivityDetailDecision{Action: decisionActionHold, Label: widgetActivityDetailHoldLabel, Enabled: true})
		}
	}
	return out
}

// widgetActivityDetailRows projects the Activity Monitor's rows
// (stageTrackerRowIndices), needs-human first then furthest along the
// pipeline; the caller bounds the list to widgetActivityDetailMaxItems. A PR
// drawn on its issue's row is not a line of its own: the issue's line takes
// the lane and age of its furthest such PR (as the monitor's
// stageTrackerSortKey anchors it) and its needs-human flag, so folding the PR
// never hides its ask. The paired PR's number and title ride along on the row
// (PR / PRTitle) so the widget can draw both identities; a PR with no nested
// issue stays a single row and never invents an issue pair. A truncating poll
// must never hide the asks either, so
// needs-human ordering comes before lane order.
func widgetActivityDetailRows(tr *StageTrackerResponse, now time.Time) []widgetActivityDetailItem {
	rowIdx := stageTrackerRowIndices(tr.Items)
	key := func(repo string, number int) string { return repo + "#" + strconv.Itoa(number) }
	issueRows := map[string]bool{}
	for _, i := range rowIdx {
		if it := &tr.Items[i]; it.Kind == "issue" {
			issueRows[key(it.Repo, it.Number)] = true
		}
	}
	onRow := map[string][]*StageTrackerItem{}
	for i := range tr.Items {
		pr := &tr.Items[i]
		if pr.Kind != "pr" || pr.NestedUnder == 0 {
			continue
		}
		if k := key(pr.Repo, pr.NestedUnder); issueRows[k] {
			onRow[k] = append(onRow[k], pr)
		}
	}
	laneOf := func(it *StageTrackerItem) (int, int) {
		column := stageTrackerItemColumn(it)
		laneIdx := slices.Index(widgetActivityDetailLaneNumbers, column)
		if laneIdx < 0 {
			laneIdx = 0
		}
		return column, laneIdx
	}
	items := make([]widgetActivityDetailItem, 0, len(rowIdx))
	for _, i := range rowIdx {
		it := &tr.Items[i]
		lead := it
		_, leadLane := laneOf(it)
		needsHuman, why := it.NeedsHuman, it.NeedsHumanWhy
		for _, pr := range onRow[key(it.Repo, it.Number)] {
			if _, lane := laneOf(pr); lead == it || lane > leadLane {
				lead, leadLane = pr, lane
			}
			if pr.NeedsHuman && !needsHuman {
				needsHuman, why = true, pr.NeedsHumanWhy
			}
		}
		column, laneIdx := laneOf(lead)
		// The decision rides on the item or, when the issue row's field is
		// absent, on the paired PR whose ask the row is showing. A merged row
		// keeps no hold control, so pass that in rather than inventing one.
		decision := it.DecisionNeeded
		if decision == nil {
			decision = lead.DecisionNeeded
		}
		merged := stageTrackerItemColumn(lead) == trackerColumnMerged
		out := widgetActivityDetailItem{
			Repo:          it.Repo,
			Number:        it.Number,
			Kind:          it.Kind,
			Title:         widgetActivityDetailTitle(it.Title),
			Stage:         lead.Stage,
			Lane:          laneIdx,
			LaneName:      widgetActivityDetailLaneName(column),
			NeedsHuman:    needsHuman,
			OnHold:        it.OnHold,
			CI:            stageTrackerHumanGateCIState(*lead),
			SentinelAlert: lead.SentinelAlert && !lead.SentinelNotice,
			Decisions:     widgetActivityDetailDecisions(it.OnHold, merged, decision),
		}
		if lead != it {
			out.PR = lead.Number
			out.PRTitle = widgetActivityDetailTitle(lead.Title)
		}
		since := lead.StageSince
		if since == nil {
			since = it.StageSince
		}
		if since != nil && now.After(*since) {
			out.AgeSeconds = int64(now.Sub(*since) / time.Second)
		}
		// The row's holder rides along the same way the decision does: the
		// issue's own live claim first, else the paired PR whose work the row
		// is showing. The claimant comes from the tracker's claim record, so
		// precedence matches the dashboard's (worker ledger, then the claim
		// marker, then an assignee, then the busy agent — resolved inside
		// stageTrackerIssueClaimant / stageTrackerPRClaimant before the
		// payload is built); an expired claim carries nothing.
		claimant := it.Claimant
		if claimant == nil {
			claimant = lead.Claimant
		}
		if kind, name, age := widgetActivityDetailClaimant(claimant, now); kind != "" || name != "" {
			out.ClaimantKind = kind
			out.ClaimantName = name
			out.ClaimantAgeSeconds = age
		}
		if why != nil {
			out.NeedsHumanReason = why.Reason
		}
		items = append(items, out)
	}
	slices.SortStableFunc(items, func(a, b widgetActivityDetailItem) int {
		if a.NeedsHuman != b.NeedsHuman {
			if a.NeedsHuman {
				return -1
			}
			return 1
		}
		return b.Lane - a.Lane
	})
	return items
}

// widgetActivityDetailClaimantKind maps the claimant record's kind onto the
// tracker's author kinds the widget renders (hive / clanker / human), so the
// row payload speaks the same vocabulary as claimant_kind on the tracker item.
// "" when the record carries a kind the widget does not name; the widget then
// falls back to its default holder treatment, never to a wrong name.
func widgetActivityDetailClaimantKind(kind string) string {
	switch kind {
	case claimantKindHiveAgent:
		return authorKindHive
	case claimantKindClanker:
		return authorKindClanker
	case claimantKindPerson:
		return authorKindHuman
	}
	return ""
}

// widgetActivityDetailClaimant carries the row's live claim: the holder's
// kind (hive / clanker / human), compact name and claim age. The claim record
// is the one the Activity Monitor renders (stageTrackerIssueClaimant /
// stageTrackerPRClaimant, fed by stageTrackerLiveIssueClaim), so the widget
// and the dashboard agree on who holds a row by construction — the widget
// never infers a holder from lane or age. An expired claim is not "working":
// a claim past its expiry (or a record that names neither a kind nor a
// holder) carries nothing, and the row draws no indicator rather than one
// the server would not consider live.
func widgetActivityDetailClaimant(c *StageTrackerClaimant, now time.Time) (kind, name string, age int64) {
	if c == nil {
		return "", "", 0
	}
	if c.ExpiresAt != nil && !now.Before(*c.ExpiresAt) {
		return "", "", 0
	}
	kind = widgetActivityDetailClaimantKind(c.Kind)
	for _, n := range []string{c.Agent, c.Login, c.Hive} {
		if n = strings.TrimSpace(n); n != "" {
			name = n
			break
		}
	}
	if kind == "" && name == "" {
		return "", "", 0
	}
	if c.Since != nil && now.After(*c.Since) {
		age = int64(now.Sub(*c.Since) / time.Second)
	}
	return kind, name, age
}

// widgetActivityDetailTitle trims a title to widgetActivityDetailTitleMax on a
// rune boundary so a multibyte title is never cut mid-rune.
func widgetActivityDetailTitle(title string) string {
	if len(title) <= widgetActivityDetailTitleMax {
		return title
	}
	runes := []rune(title)
	if len(runes) <= widgetActivityDetailTitleMax {
		return title
	}
	return string(runes[:widgetActivityDetailTitleMax]) + "…"
}

// trimPartialSparkline drops the trailing, still-filling bucket from a
// per-interval series: a partial sample reads as a false collapse to zero at
// the chart's right edge. It never empties a series (a single bucket stays)
// and reports whether a trim happened so the payload can say so.
func trimPartialSparkline(series []int) ([]int, bool) {
	if len(series) <= 1 {
		return series, false
	}
	return series[:len(series)-1], true
}
