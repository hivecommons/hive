package dashboard

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/actortrail"
	"github.com/hivecommons/hive/pkg/adjudication"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	forgequeue "github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The Hive activity monitor (GET /api/stage-tracker) is the dashboard's
// pizza-tracker view of the stage pipeline: one row per open issue / PR
// with the item's position on the stagelabels.Table, a human caption built
// from the stage and the lane's recorded reason, who must act next, the
// health modifiers riding alongside the stage, and the item's recent
// transition trail from the stage store. It reads only what the hive
// already has — the status snapshot (titles, authors, labels) and
// stagelabels.Shared() — so it costs no GitHub call, and it lists every
// open item the snapshot knows: the actionable and held sets plus the
// display-only records of what the enumeration sidelined (claimed,
// in-progress, covered, parked, filtered issues; draft and exempt PRs),
// which the first version dropped (hivecommons/hive#12682).
//
// The payload is built at most once per dashboard.stage_tracker.cache_ttl_s
// (default: the governor eval interval) and served from memory with an
// ETag and Cache-Control: max-age, so a dashboard full of pollers costs the
// process one JSON encode per TTL and GitHub nothing.

// StageTrackerResponse is the GET /api/stage-tracker payload.
type StageTrackerResponse struct {
	GeneratedAt time.Time `json:"generated_at"`
	// Source describes how the payload was served, not whether the
	// underlying repository scan was complete.
	Source string `json:"source"`
	// CacheTTLSeconds is the effective dashboard.stage_tracker.cache_ttl_s.
	CacheTTLSeconds int64                          `json:"cache_ttl_s"`
	HiveID          string                         `json:"hive_id,omitempty"`
	Stages          []StageTrackerStage            `json:"stages"`
	Items           []StageTrackerItem             `json:"items"`
	BasePreparation []StageTrackerPreparationQueue `json:"base_preparation,omitempty"`
	// MergeTrainModes says, per repository and base, how the merge train is
	// merging right now: one at a time, or a batch tested together on a
	// temporary branch (stage_tracker_merge_train_mode.go).
	MergeTrainModes []StageTrackerMergeTrainMode `json:"merge_train_modes,omitempty"`
	// MergeTrainStacks lists, per repository and base that has one, the
	// merge train tested as a stack on throwaway refs
	// (stage_tracker_merge_train_stack.go): the refs being tested with their
	// members and checks, and the base's running totals, next to the
	// one-at-a-time numbers. Absent when no ledger has anything to show.
	MergeTrainStacks     []StageTrackerMergeTrainStack `json:"merge_train_stacks,omitempty"`
	IntegrationQueues    []forgequeue.QueueObservation `json:"integration_queues,omitempty"`
	IntegrationExecution *IntegrationExecutionTracker  `json:"integration_execution,omitempty"`
	// OpenIssues and OpenPRs count Items by kind. Items is the canonical
	// open-items set (open_items.go), so these equal the Overview tile's
	// total open issues and PRs; the SPA prints them in the section header
	// and the node-driven tests pin the equality.
	OpenIssues int `json:"open_issues"`
	OpenPRs    int `json:"open_prs"`
	// OpenCountsStaleReason is set when the repository snapshot is stale
	// or incomplete. Counts then describe only the rows this payload has.
	OpenCountsStaleReason string `json:"open_counts_stale_reason,omitempty"`
	// Rows is the Activity Monitor's count pill: the rows its default view
	// draws (stageTrackerRowIndices). It sits below open_issues + open_prs
	// by the PRs drawn on a listed issue's row, the review notes folded
	// under their PR and the standing meta issues the monitor never lists,
	// so a reader that shows "items in the activity monitor" (the
	// activity-detail widget) prints the monitor's number rather than
	// len(items) (hivecommons/hive#23622).
	Rows int `json:"rows"`
	// AuthorKindLabels is true when at least one item carried an explicit
	// author/<kind> label, so the UI can say whether kinds are labelled or
	// inferred from the PR's hive markers.
	AuthorKindLabels bool `json:"author_kind_labels"`
	// NeedsHumanLabels is the "a person must act" label set
	// (needsHumanPresetLabels) the Projects preset filters by. The
	// tracker's own "Needs human" chip no longer reads it: it counts
	// StageTrackerItem.NeedsHuman (hivecommons/hive#15008).
	NeedsHumanLabels []string `json:"needs_human_labels,omitempty"`
	// NeedsHuman and OnHold count the corresponding per-item tracker flags,
	// which read each row's ownership decision when it carries one — the same
	// decision the SPA's chip and filter use — so the totals and the chips
	// cannot disagree.
	NeedsHuman int `json:"needs_human"`
	OnHold     int `json:"on_hold"`
	// WaitingOnPR counts Items whose only blocker is the open PR covering
	// them (StageTrackerItem.WaitingOnPR): an issue riding its covering PR's
	// human gate. That PR is counted once, on its own row, so these issues
	// are in this bucket and not in NeedsHuman or on_hold.
	WaitingOnPR int `json:"waiting_on_pr"`
	// Consistency counts the contradicting signals resolved while building
	// this payload (stage_tracker_consistency.go).
	Consistency StageTrackerConsistency `json:"consistency"`
	// Health is the one-line summary at the top of the activity monitor: how
	// many rows are moving, are your turn, wait on something else, and are
	// stuck. Your turn is the length of YourTurn below, and the rest is counted
	// from the answer each row is drawn from (stageTrackerCountHealth), so the
	// line, the lists and the rows cannot disagree. nil when decisions.one_rule.mode is off.
	Health *askpolicy.Health `json:"health,omitempty"`
	// Restart is set while the board shows the previous process's snapshot
	// (stage_tracker_freshness.go).
	Restart *StageTrackerRestart `json:"restart,omitempty"`
	// WaitingOnHuman lists the items parked on the operator / maintainers
	// (stage_tracker_waiting.go): the sidebar badge, topbar pill and
	// toast read it so a human wait is never silent.
	WaitingOnHuman StageTrackerWaitingOnHuman `json:"waiting_on_human"`
	// YourTurn is the same set under the one name every surface now uses
	// (hivecommons/hive#24141 P0-3): the Overview tile, the topbar pill, the
	// sidebar badge and the activity monitor chip all read this block and
	// open the same list. It points at a copy of WaitingOnHuman that shares
	// the same Items slice, never a second computation, so the two cannot
	// diverge.
	YourTurn *StageTrackerWaitingOnHuman `json:"your_turn,omitempty"`
	// HeadOverlap summarises the early head comparison per repository: how
	// many open PRs are compared, the early trains with their metrics and
	// consolidation signal, and the merged PRs' outcomes
	// (stage_tracker_head_overlap.go). Absent when the comparison is off.
	HeadOverlap *StageTrackerHeadOverlapSummary `json:"head_overlap,omitempty"`
	// Workflows names the workflow model each bound repository follows and
	// its column layout (hivecommons/hive#17620); absent when no repository
	// is bound.
	Workflows *StageTrackerWorkflows `json:"workflows,omitempty"`
	// RecentlyMerged lists the pull requests GitHub reports merged within
	// stageTrackerMergedWindow, whoever merged them: the audit log's
	// pr_merged entries (the hive's own sweep, queue, relay and forge
	// merges, written the instant the merge call returns, and the PR
	// poller's observations of human merges) united with the merged
	// ledger's entries over the same window (webhook `closed` deliveries
	// and their confirming reads, the closed sweep). Items only ever lists
	// open work, so a merged PR simply drops out of Items on the next
	// build; this side list is the terminal snapshot that lets the SPA
	// tell "merged" from "closed" between two polls and celebrate the
	// right rows. Before hivecommons/hive#16658 it carried audit entries
	// only, so a merge by a human (`gh pr merge`) reached it minutes
	// after the row had left — or never, when the PR poller's settle
	// scan was behind — and the row vanished in silence.
	RecentlyMerged []StageTrackerMerged `json:"recently_merged,omitempty"`
	// RecentlyClosed lists the pull requests that left Items closed but
	// not merged within stageTrackerMergedWindow — superseded, withdrawn,
	// closed by a decision — as the webhook / sweep / audit paths saw them
	// (stage_tracker_recently_closed.go). With RecentlyMerged it lets the
	// SPA tell a close from a merge when a row vanishes between two polls
	// and say so instead of staying silent (hivecommons/hive#15808).
	RecentlyClosed []StageTrackerClosed `json:"recently_closed,omitempty"`
	// People is the per-person clanker counts block keyed by lower-case
	// login (stage_tracker_people.go): the Activity monitor's hover
	// popover on a person and its group-by-contributor headers read it
	// (hivecommons/hive#22383).
	People map[string]StageTrackerPerson `json:"people,omitempty"`
	// MergedHoldMS is dashboard.stage_tracker.merged_hold_s in
	// milliseconds: how long the SPA may keep a vanished row at "Merging ·
	// merge landed" while it waits for the merged fact.
	MergedHoldMS int `json:"merged_hold_ms"`
	// Merged24h is the same list over the last 24 hours, newest first. It
	// seeded the SPA's former "Merged today" counter; the Merged chip now
	// reads Merged (the durable ledger) and this stays for older SPAs.
	// Best effort: the in-memory audit ring is the only source.
	Merged24h []StageTrackerMerged `json:"merged_24h,omitempty"`
	// Merged is the durable merge ledger's summary (merged_ledger.go):
	// counts for today (in the spoke's zone), 7 and 30 days, all time, and
	// the last few merges. Unlike RecentlyMerged it survives a roll, so it
	// is what the "Merged" chip shows.
	Merged StageTrackerMergedSummary `json:"merged"`
	// Flow is what the title bar's Produced, Moving and Merged gauges add
	// to Health and Merged (flow_history.go); absent without a snapshot.
	Flow *StageTrackerFlow `json:"flow,omitempty"`
	// Settings carries the operator-tunable timings the tracker's settings
	// modal edits (hivecommons/hive#15813), so every viewer — not only the
	// owner who may read /api/config/dashboard — sees the live values.
	Settings StageTrackerSettings `json:"settings"`

	// freshness is this build's fact-freshness context
	// (stage_tracker_freshness.go): when each kind of fact was observed and
	// how old each may be. Unexported: server-side only, never serialised.
	freshness trackerFreshness
	// droppedClosed is the listed pull requests the build dropped because a
	// fresher record already terminalled them (stageTrackerDropClosedRows),
	// by stageTrackerItemKey; counted into Consistency. Unexported.
	droppedClosed map[string]bool
}

// StageTrackerSettings is the live value of the timing knobs the Activity
// Monitor settings modal edits: dashboard.stage_tracker.toast_info_s,
// dashboard.stage_tracker.toast_error_s and
// auto_merge.contributor_lane.soak_minutes.
type StageTrackerSettings struct {
	ToastInfoS  int `json:"toast_info_s"`
	ToastErrorS int `json:"toast_error_s"`
	SoakMinutes int `json:"soak_minutes"`
	// View is dashboard.stage_tracker.view, the row view a browser with no
	// choice of its own opens in ("simple" or "detailed").
	View string `json:"view"`
}

// StageTrackerMerged is one recently merged pull request.
type StageTrackerMerged struct {
	Repo     string    `json:"repo"`
	Number   int       `json:"number"`
	MergedAt time.Time `json:"merged_at"`
	// MergedBy is MergedByHive when the hive performed the merge, else the
	// merger's GitHub login; "" when not (yet) known. The SPA's merge
	// toast reads it ("merged by 🐝 hive" / "merged by @login").
	MergedBy string `json:"merged_by,omitempty"`
	// PostMerge is the followed post-merge pipeline status of the merged
	// pull request (stage_tracker_postmerge.go, hivecommons/hive#28725):
	// what the bound workflows' post-merge runs say about it while the
	// hive keeps looking. Absent when the repository's model declares no
	// post-merge pipelines or the follow has not read it yet.
	PostMerge *StageTrackerPostMerge `json:"post_merge,omitempty"`
}

// StageTrackerClosed is one recently closed, unmerged pull request.
type StageTrackerClosed struct {
	Repo     string    `json:"repo"`
	Number   int       `json:"number"`
	ClosedAt time.Time `json:"closed_at"`
}

// stageTrackerMergedWindow bounds RecentlyMerged (and RecentlyClosed). It is deliberately much
// longer than the cache TTL plus the SPA's 30 s poll: a tab that missed a
// few polls (throttled in the background) still sees the merge it was
// watching for, and the SPA dedupes per PR so a longer list never replays.
const stageTrackerMergedWindow = 30 * time.Minute

// stageTrackerMergedDayWindow bounds Merged24h.
const stageTrackerMergedDayWindow = 24 * time.Hour

var stageTrackerAuditNumberRe = regexp.MustCompile(`(?:^|[,\s])number=(\d+)`)

// stageTrackerRepoQualifier maps the short repo name a configured repo
// goes by in audit entries (the PR poller's terminal observations record
// `repo=hive`) to the owner/name Items carry (`hivecommons/hive`), so the
// SPA's merge detector can match the two. Names already qualified, and
// short names no configured repo accounts for, pass through unchanged.
func stageTrackerRepoQualifier(status *StatusPayload) func(string) string {
	full := map[string]string{}
	if status != nil {
		for _, repo := range status.Repos {
			name := overviewRepoName(repo)
			if short := name[strings.LastIndex(name, "/")+1:]; short != "" && short != name {
				if prev, dup := full[short]; dup && prev != name {
					full[short] = "" // ambiguous across owners: leave as is
					continue
				}
				full[short] = name
			}
		}
	}
	return func(repo string) string {
		if strings.Contains(repo, "/") {
			return repo
		}
		if q := full[repo]; q != "" {
			return q
		}
		return repo
	}
}

// stageTrackerRecentlyMerged lists the PRs merged within
// now-stageTrackerMergedWindow, by anyone: the pr_merged audit entries in
// the in-memory ring united with the merged ledger's entries over the same
// window, newest first, one entry per (repo, number) after qualify has
// mapped short repo names onto the owner/name Items use. The ring holds
// auditRingCap entries and is the only audit source consulted — a window
// this short never needs the on-disk log, and reading files on every
// tracker build would defeat its cache.
func (s *Server) stageTrackerRecentlyMerged(now time.Time, qualify func(string) string) []StageTrackerMerged {
	return s.stageTrackerMergedSince(now, stageTrackerMergedWindow, qualify)
}

// stageTrackerMergedSince is stageTrackerRecentlyMerged over any window.
func (s *Server) stageTrackerMergedSince(now time.Time, window time.Duration, qualify func(string) string) []StageTrackerMerged {
	if s == nil {
		return nil
	}
	if qualify == nil {
		qualify = func(repo string) string { return repo }
	}
	index := map[string]int{}
	var out []StageTrackerMerged
	key := func(repo string, number int) string { return strings.ToLower(repo) + "#" + strconv.Itoa(number) }
	// An audit entry whose short repo name no configured repo accounts for
	// stays short, while the ledger qualified the same merge with the
	// configured org: match the two on the short name so one merge is
	// listed once.
	short := func(repo string) string { return strings.ToLower(repo[strings.LastIndex(repo, "/")+1:]) }
	shortIndex := map[string]int{}
	// Audit entries first: the hive's own merge writes one the instant the
	// merge call returns, so its merged_at is the sharpest.
	if s.audit != nil {
		for _, e := range s.audit.RecentWithPrefixSince(now.Add(-window), github.AuditActionPRMerged) {
			if e.Action != github.AuditActionPRMerged {
				continue
			}
			repo, ok := collect.AuditEntryRepo(e)
			if !ok {
				continue
			}
			repo = qualify(repo)
			attrs := parseAuditDetailAttrs(e.Detail)
			number := e.Target
			if number == 0 {
				if m := stageTrackerAuditNumberRe.FindStringSubmatch(e.Detail); m != nil {
					number, _ = strconv.Atoi(m[1])
				}
			}
			if number <= 0 {
				continue
			}
			k := key(repo, number)
			if i, dup := index[k]; dup {
				if out[i].MergedBy == "" {
					out[i].MergedBy = mergedByFromAudit(attrs)
				}
				continue
			}
			at, err := time.Parse(time.RFC3339, e.Timestamp)
			if err != nil {
				at = now
			}
			index[k] = len(out)
			if !strings.Contains(repo, "/") {
				shortIndex[key(short(repo), number)] = len(out)
			}
			out = append(out, StageTrackerMerged{Repo: repo, Number: number, MergedAt: at.UTC(), MergedBy: mergedByFromAudit(attrs)})
		}
	}
	// Then the ledger: a merge GitHub reported through a webhook, its
	// confirming read or the closed sweep, by whoever performed it, is a
	// terminal fact for the SPA the moment the row leaves — it must not
	// wait for the PR poller's settle scan to write an audit line.
	for _, e := range s.mergedLedger().Since(now.Add(-window), now) {
		repo := qualify(e.Repo)
		k := key(repo, e.Number)
		i, dup := index[k]
		if !dup {
			i, dup = shortIndex[key(short(repo), e.Number)]
		}
		if dup {
			if out[i].MergedBy == "" {
				out[i].MergedBy = e.MergedBy
			}
			continue
		}
		index[k] = len(out)
		out = append(out, StageTrackerMerged{Repo: repo, Number: e.Number, MergedAt: e.MergedAt.UTC(), MergedBy: e.MergedBy})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].MergedAt.Equal(out[j].MergedAt) {
			return out[i].MergedAt.After(out[j].MergedAt)
		}
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Number < out[j].Number
	})
	return out
}

// StageTrackerStage is one row of stagelabels.Table as the strip needs it.
type StageTrackerStage struct {
	Number      int    `json:"number"`
	Slug        string `json:"slug"`
	Label       string `json:"label"`
	Short       string `json:"short"`
	Description string `json:"description"`
	Issue       bool   `json:"issue"`
	PR          bool   `json:"pr"`
	// Main marks a segment of the strip; a stage that is not Main is a
	// detour rendered as a badge on the BranchFrom segment.
	Main       bool `json:"main"`
	BranchFrom int  `json:"branch_from,omitempty"`
	// DwellSeconds is the expected dwell after which the item is stalled
	// (0 = open-ended), after config overrides.
	DwellSeconds int64 `json:"dwell_seconds"`
	// FallsTo lists the lower stages (same item kind) a move from this
	// stage to is a genuine regression (stagelabels.IsRegression), so the
	// event line can say "fell back to" only for those. Lower stages not
	// listed are forward or neutral: 015 → 010 is triage accepted, 085 →
	// 080 a decision made, 072 → 070 the author resuming.
	FallsTo []int `json:"falls_to,omitempty"`
}

// StageTrackerHop is one entry of an item's transition trail.
type StageTrackerHop struct {
	Number int       `json:"number"`
	Slug   string    `json:"slug"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
	// From is the stage number left (0 on the first observation);
	// Regressed marks the hop as a backward move.
	From      int  `json:"from,omitempty"`
	Regressed bool `json:"regressed,omitempty"`
}

// StageTrackerItem is one open issue or PR on the tracker.
type StageTrackerItem struct {
	// ForgeWarnings describe workflow assumptions the item's forge cannot supply.
	ForgeWarnings  []string              `json:"forge_warnings,omitempty"`
	CIActivity     *StageTrackerActivity `json:"ci_activity,omitempty"`
	ReviewActivity *StageTrackerActivity `json:"review_activity,omitempty"`
	CodeActivity   *StageTrackerActivity `json:"code_activity,omitempty"`
	// Remediation is the pickup evidence behind a red PR's code activity
	// (stage_tracker_remediation.go); absent while nobody has picked it up.
	Remediation *StageTrackerRemediation `json:"remediation,omitempty"`
	// Deferral is the hive's standing deferral of the current head
	// (stage_tracker_deferral.go); set only while the PR in progress
	// chevron reads "Deferred".
	Deferral *StageTrackerDeferral `json:"deferral,omitempty"`
	// DisplayColumn is presentation only; native stages, filters and merge gates remain unchanged.
	DisplayColumn int                           `json:"display_column,omitempty"`
	Preparation   *StageTrackerPreparation      `json:"preparation,omitempty"`
	TrainBatch    int                           `json:"train_batch,omitempty"` // the open train pull request testing this PR in a batch now (stage_tracker_merge_train_mode.go)
	Superseded    *github.ReviewQueueSuperseded `json:"superseded,omitempty"`
	Repo          string                        `json:"repo"`
	Number        int                           `json:"number"`
	Kind          string                        `json:"kind"`
	Title         string                        `json:"title"`
	URL           string                        `json:"url,omitempty"`
	Author        string                        `json:"author,omitempty"`
	// Abandoned is the idle clock's reason for a contributor PR flagged
	// abandoned (governor.labels.stage.abandon_after): "abandoned 9d:
	// check-failing:unit", with " (trusted contributor timer)" when
	// abandon_after_trusted ran. Reason keeps the recorded park reason; the
	// caption leads with this instead.
	Abandoned string `json:"abandoned,omitempty"`
	// Head is the PR head SHA the lane last evaluated ("" for issues), so
	// a "waiting for a verdict" caption can name the revision it waits on.
	Head    string `json:"head,omitempty"`
	BaseRef string `json:"base_ref,omitempty"`
	// reasonOnOtherHead records that the store record the row reads was
	// observed on a commit the PR has since replaced (Record.ActivityHead
	// differs from Head). Reason still carries the recorded text for the
	// caption, but the one human-need rule (human_need.go) reads it as none,
	// as the ownership pass does (stageReasonFor). Not serialized: it is a
	// property of this build's read, not of the row.
	reasonOnOtherHead bool
	// trainsDisabled records that auto_merge.merge_train.enabled is false on
	// this build's configuration: no row then says it waits for a merge train
	// slot, because nothing runs the trains that wait names
	// (hivecommons/hive#28600). Not serialized: it is this build's
	// configuration, not the row's.
	trainsDisabled bool
	// hardSuppressLabels records the owner-configured hard-suppress label
	// buckets for this build so row-level human-gate checks honour Settings ->
	// Labels overrides without re-reading server config. Not serialized.
	hardSuppressLabels config.HardSuppressLabelsConfig
	// ReasonHead is the commit the stage pass read Reason on
	// (Record.ActivityHead), "" when unrecorded. Unlike reasonOnOtherHead
	// it survives the payload's JSON round-trip, so the rework lanes that
	// read the memoised payload can tell a change request on a commit the
	// PR has since replaced from one on its head (hivecommons/hive#26470).
	ReasonHead     string `json:"reason_head,omitempty"`
	ClaimReference bool   `json:"claim_reference,omitempty"`
	IsTracker      bool   `json:"is_tracker,omitempty"`

	ReviewConversationBlocker string `json:"review_conversation_blocker,omitempty"`

	// Umbrella is the rule that marks an open issue an umbrella (label:epic,
	// marker, title-prefix:[epic], task-list, sub-issues, tracker-detector),
	// and OwnerOnly the rule that marks it owner-only (hivecommons/hive#19078).
	// Display only: the issue keeps its stage and stays actionable for the
	// owner and the hive; the contributor relay is never offered it.
	Umbrella  string                `json:"umbrella,omitempty"`
	OwnerOnly string                `json:"owner_only,omitempty"`
	Children  *github.IssueChildren `json:"children,omitempty"`
	// OpenChildren is how many sub-issues of a decomposed parent are still
	// open (the stage engine's "waiting on N open child issue(s)" suffix on
	// a 010 reason). Non-zero means the parent is tracking its children,
	// not waiting on the scanner, and the row reads "Tracking", not
	// "Actionable" (hivecommons/hive#16481).
	OpenChildren int `json:"open_children,omitempty"`
	// Labels are the item's GitHub labels as the snapshot saw them, so the
	// dashboard can offer a label filter without a second endpoint.
	Labels    []string   `json:"labels,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// Bucket is the enumeration bucket of an item outside the actionable
	// set (claimed, in_progress, claimed_by_pr, filtered, hive_advisory,
	// reporter_triage, draft, …) and BucketReason the enumeration's note;
	// both empty for an actionable or held item.
	Bucket       string `json:"bucket,omitempty"`
	BucketReason string `json:"bucket_reason,omitempty"`
	// Withheld is set on an issue the ONE admission ladder
	// (contribute_offerability.go) refuses for every contributor right now —
	// a live claim, an open covering PR, a tracker, a cooldown — while the
	// row's stage still reads as workable (labels lag the ledger;
	// measured live 2026-12-20). The board must not claim an item is workable
	// when the hive withholds it: the row's pill says what holds it and what
	// releases it, unless the row already draws its covering PR. Absent on rows that already say why they
	// are parked (a hold pill, a needs-human gate, an enumeration bucket, a
	// dependency refusal whose caption names its blockers).
	Withheld *StageTrackerWithheld `json:"withheld,omitempty"`
	// AuthorKind is human / clanker / hive ("" = unknown) and
	// AuthorKindSource says whether it came from an author/<kind> label
	// ("label"), was inferred from the PR's hive markers ("inferred"),
	// from hub-verified relay evidence in the audit trail ("relay",
	// which outranks the App login and stale author/* labels) or
	// from the author's contributor-hub registration ("registry").
	AuthorKind       string `json:"author_kind,omitempty"`
	AuthorKindSource string `json:"author_kind_source,omitempty"`
	// EndUserIssue marks an issue whose author is a person the hive
	// classifies as an end user (the customers `end-user` tag). The row
	// shows a chip for it and the payload orders it ahead of ordinary work
	// within the same stage and attention tier. It is never set on a PR.
	EndUserIssue bool `json:"end_user_issue,omitempty"`
	// PriorityReasons says why the hive hands this item out before others
	// (hub.priority_items, hivecommons/hive#26224): "starred" (a user whose
	// role counts starred it - not necessarily the viewer), "end_user" (an
	// end-user customer's issue) "high_priority" (a label that counts as
	// high priority) and/or "unblocks" (a blocked item waits for it). Absent on an ordinary item. It describes the offer
	// order only: a held, withheld or gated row keeps its hold.
	PriorityReasons []string `json:"priority_reasons,omitempty"`
	// FromFork / MaintainerCanModify are the PR's head facts: a fork head is
	// adoptable only when its author allowed maintainer edits. Adoptable is
	// true for a red contributor PR parked at 085 that the stage-074 adoption
	// machinery can take over, so the decision vocabulary can offer the same
	// adopt action the 074 rows do (hivecommons/hive#24247).
	FromFork            bool `json:"from_fork,omitempty"`
	MaintainerCanModify bool `json:"maintainer_can_modify,omitempty"`
	Adoptable           bool `json:"adoptable,omitempty"`
	// WorkflowPath marks a head whose recorded diff fence edits a fenced
	// file — a CI workflow / action definition, a workflow boundary guard
	// rule file or a pinned workflow golden file: the hive never publishes
	// those upstream, so the head cannot be superseded and its human route
	// stands.
	WorkflowPath bool `json:"workflow_path,omitempty"`
	// AdoptFenced marks a head the hive already knows edits a fenced file
	// (stageTrackerAdoptWorkflowFenced): adoption would refuse it, so Adopt
	// now is offered disabled with the reason — on an Adoptable park row and
	// on the 090 card's adopt-signed answer — while the takeover-free
	// "Release to the fix queue" that rides Adoptable stays
	// (hivecommons/hive#28704).
	AdoptFenced bool `json:"adopt_fenced,omitempty"`
	// AdoptionQueued / Adopted read the stage record's adoption write: an
	// adopt already queued for the sweep, or a head already adopted. Either
	// leaves the "waiting on you" count immediately.
	AdoptionQueued bool `json:"adoption_queued,omitempty"`
	Adopted        bool `json:"adopted,omitempty"`
	// LiveHolder names the worker the role-work lane or the worker-presence
	// registry reports holding this item right now (hivecommons/hive#25460).
	// While it is set the row reads Remediating, carries no author-owned
	// wait, and offers no takeover (stage_tracker_live_holder.go).
	LiveHolder *StageTrackerLiveHolder `json:"live_holder,omitempty"`
	// heldHumanActor keeps the person the chevron's actor named before a
	// live holder took the face (stageTrackerApplyLiveHolderIdentity): the
	// row can still need that person (the pass clears Adoption and Presence
	// but not AuthorKind, so NeedsHuman keeps its conservative reading), and
	// stageTrackerHumanAttention reads the ask's owner and specific reason
	// from a human stage_actor. Server-side only, never in the payload.
	heldHumanActor *StageTrackerActor
	// attrAgent / attrBackend / attrModel are a PR's `— hive:` attribution
	// trailer values (github.PullRequest.HiveAgent / HiveBackend /
	// HiveModel). Server-side only: the People block carries the newest
	// per person (stage_tracker_people.go).
	attrAgent, attrBackend, attrModel string
	// duplicateHeldBy is the PR the stage record holds this one behind as a
	// duplicate, 0 when not held (hivecommons/hive#29023). Server-side only,
	// not in the payload: readers past the JSON round-trip take the hold
	// from the merge gate (heldDuplicateOf).
	duplicateHeldBy int
	// authorTrusted is the enumeration's github.Issue.AuthorTrusted for an
	// issue row (false when unknown). Server-side only, not in the payload:
	// it drops the needs-triage chip and the triage question on a trusted
	// author's issue (hivecommons/hive#13298).
	authorTrusted bool
	// needsHumanMark is who put needs-human on the row, nil while unread
	// (stage_tracker_needs_human_mark.go).
	needsHumanMark *needsHumanMark
	// fromSavedBoard: the row is the previous process's, shown until this one
	// has read it (stage_tracker_saved_board.go).
	fromSavedBoard bool
	// laneTakesAuthor: a merge lane accepted the author of this head
	// (stagelabels.Record.LaneAcceptsAuthor) or trusts the author by its own
	// rule (mergeLaneTrustsAuthor), so nobody is asked about who wrote it.
	laneTakesAuthor bool
	// What a pull request row knows about the merge kinds nothing else
	// states (stage_tracker_merge_kinds.go). Server-side only.
	forwardMerge, signOffRed, levelGateOnly bool
	laneMergeKind                           askpolicy.MergeKind
	// Repository merge policy used by the ask rule. Server-side only.
	personMerges          bool
	personMergesACMMLevel int
	// Tier is the author/<tier> admission label without its prefix.
	Tier string `json:"tier,omitempty"`
	// Origin is the origin/<source> provenance label without its prefix:
	// which hive component created the item ("" = none, e.g. human-filed).
	Origin string `json:"origin,omitempty"`
	// Credits are the issue or PR body's role credit entries in the order
	// the roles worked it (`spektacular`, `decomposer:scanner`,
	// `consolidator:bundle`; github.ParseCreditMarker), drawn as one badge
	// each (hivecommons/hive#23629, PR rows hivecommons/hive#23707). Empty
	// when the body carries none.
	Credits []string `json:"credits,omitempty"`
	// Pipeline is the actor trail read from the claim ledger: which root RFC
	// a child came from, who filed it, who claimed it, which consolidator
	// folded it and which PR carries it. It is display-only metadata; nil on
	// an item outside the Spek pipeline, so an ordinary row is unchanged.
	Pipeline *actortrail.Pipeline `json:"pipeline,omitempty"`
	// Lane is the pipeline route the item is on: issue, hive or contributor.
	Lane string `json:"lane"`
	// Private is true when the row's repository is not in the hive's public
	// set (HIVE_PUBLIC_REPOS or a public hive's own project repos — the same
	// set the hub activity digest trusts, stamped by encodeStageTracker).
	// The dashboard's "Report this row" (hivecommons/hive#28749) leaves a
	// private repository's title and text out of the feedback form it
	// prefills, because that report is filed in a public repository.
	Private bool `json:"private,omitempty"`
	// Stage is the stage number (0 = no stage known); StageSince is when
	// the item entered it (nil when only the label is known).
	Stage      int        `json:"stage"`
	StageSlug  string     `json:"stage_slug,omitempty"`
	StageLabel string     `json:"stage_label,omitempty"`
	StageSince *time.Time `json:"stage_since,omitempty"`
	// Mirrored is true for an issue whose stage is its covering PR's.
	Mirrored bool `json:"mirrored,omitempty"`
	// Reason is the lane's recorded reason token; Caption is the human
	// sentence built from stage + reason; Actor is who must act next.
	Reason  string `json:"reason,omitempty"`
	Caption string `json:"caption"`
	Actor   string `json:"actor,omitempty"`
	// Ownership is the decision used by the status overview for this row; it
	// also decides the row's NeedsHuman / OnHold flags and the SPA's
	// "Needs human" / "On hold" chips and filters (your_turn / hold pill).
	Ownership *Ownership `json:"ownership,omitempty"`
	// Finisher says whether the hive can take the item to the end on its
	// own, from the status refresh's your-turn decision (#11507) rather
	// than the current step, so a gate a person owns further on (a required
	// approval, a hand merge) shows from the start: "hive" when nothing in
	// the decision waits on a person, "person" when it is the operator's
	// turn, "elsewhere" when it waits on someone else (a person's hold, a
	// covering PR, a reporter, an open blocker, or its author: a PR returned
	// to them or a person's draft), and empty when the snapshot carries no
	// decision.
	// FinisherVerb and FinisherReason are the decision's verb and reason.
	Finisher       string `json:"finisher,omitempty"`
	FinisherVerb   string `json:"finisher_verb,omitempty"`
	FinisherReason string `json:"finisher_reason,omitempty"`
	// NoteChangedAt is when the caption last changed meaning: the stage
	// entry, a new reason class, or a soak that ran out. A caption whose
	// text moves while this stands still (a soak countdown) is the same
	// note; the SPA refreshes the words in place and ages the note from
	// here, not from the sweep that re-read it (hivecommons/hive#15729).
	NoteChangedAt *time.Time `json:"note_changed_at,omitempty"`
	// Modifiers are the health and control markers in effect and drawn as
	// pills: stalled, regressed, hold, needs-human, needs-decision
	// (stage/045 on an issue or stage/085 on a PR carried as a park
	// signal), needs-rebase, blocked, draft, unauthorized. A merge-gate
	// marker on a PR that has not reached the gate band is not listed
	// here; it waits in DeferredModifiers.
	Modifiers []string `json:"modifiers"`
	// DeferredModifiers are the merge-gate markers held back while the PR
	// is still in motion before the gate (needs-human, needs-decision,
	// sentinel, a merge-time unauthorized step): nothing a person does now
	// moves the row, so the tracker draws no pill and "Needs attention"
	// does not count them until the PR reaches stage/080 or later. The
	// labels themselves are untouched; this is presentation only.
	DeferredModifiers []string `json:"deferred_modifiers,omitempty"`
	// Advisory is set on an issue that is a note for maintainers, not work
	// (triage/advisory label, dedupe checklist, "Decision required: no"):
	// read it, then close it (hivecommons/hive#15381). Its Chip is the
	// Open chevron's word; the row never counts as stalled or attention.
	Advisory *StageTrackerAdvisory `json:"advisory,omitempty"`
	// NeedsHuman is true when a person's decision or action is the ONLY
	// thing that advances the item. A row carrying an ownership decision
	// (Ownership) reads that decision alone — your_turn — the same field the
	// SPA's chip and filter use. Otherwise the stage/modifier fallback
	// (stageTrackerNeedsHuman) decides: stages 015 triage-needed, 045/085
	// needs-decision, 071/072 needs-author / returned-to-contributor with a
	// human author, 090 ready-for-human-merge, or a needs-human /
	// needs-decision / unauthorized pill. A hold is NOT this (OnHold): the
	// owner chose to pause it. Neither are stalled, a handled regression,
	// blocked-on-pr, 040 covered or a PR ready for auto-merge — the hive
	// advances those (hivecommons/hive#15008).
	NeedsHuman bool `json:"needs_human,omitempty"`
	// WaitingOnPR is true on an issue whose only blocker is the open PR
	// that covers it (stageTrackerIssueWaitingOnCoveringPR): the row rides
	// its covering PR's stage and reason ("open PR #N covers it (PR at
	// 085-needs-decision)") and that PR row carries the gate. Counting the
	// issue too reported one blocker as two human gates, so such an issue
	// is counted in the payload's waiting_on_pr bucket instead of
	// needs_human; its reason and caption stay as they were.
	WaitingOnPR bool `json:"waiting_on_pr,omitempty"`
	// HumanAttention is the current item's actionable human requirement,
	// separate from an actor/claimant icon or optional delegation action.
	HumanAttention *StageTrackerHumanAttention `json:"human_attention,omitempty"`
	// NeedsHumanWhy names the kind of wait and its one-line reason on every
	// row a person must move (filed-for-help when no other claimer exists,
	// blocked-on-owner, decision-pending, level-gate, hive-hold,
	// needs-approval, triage, author, needs-human); NeedsHuman is true whenever
	// it is set. A row whose ownership decision says it is not the operator's
	// turn is not NeedsHuman and so carries no reason (stageTrackerHumanCounts).
	// FiledForHelp is the agent named by the issue body's filed-for-help
	// marker: that agent is never handed the issue back unless
	// project.filed_for_help_release_after releases it.
	NeedsHumanWhy           *StageTrackerNeedsHumanWhy `json:"needs_human_why,omitempty"`
	FiledForHelp            string                     `json:"filed_for_help,omitempty"`
	filedForHelpStuckReason string
	// finishedParentWhy is set on a parent issue whose children are all closed
	// and that the hive leaves open: the reason, in the owner's words.
	finishedParentWhy string
	// issueChurnReason is set by stageTrackerApplyIssueChurn on an actionable
	// issue the contributor queue withholds for issue_churn.
	issueChurnReason string
	// workerFinding is set by stageTrackerApplyWorkerFindings on a row no
	// worker will be offered again: the sentence the owner is asked with.
	workerFinding string
	// workerUnmoved is set by the same pass on an issue row the workers'
	// loop guard parked (simpleKeepUnmoved): workers left it without a pull
	// request, the turns were spent and the hive asked the owner. Unlike
	// workerFinding it does not depend on the row's stage, so the flow panel
	// can count the park itself (hivecommons/hive#28745).
	workerUnmoved bool
	// takeoverDue is set by stageTrackerCoverAbandoned on a row whose worker or
	// contributor is gone while somebody else takes it over: it asks nobody
	// (simple_takeover.go).
	takeoverDue bool
	// forkTakeoverHeld is the fork takeover rule's held fact
	// (stageTrackerForkTakeoverHeld): a hold a person stands behind, with
	// the hive's own gate labels left out when the store proves the hive
	// itself applied them (hivecommons/hive#29441). It is not the row's
	// merge hold: a gate label still parks the row while the engine takes
	// the fork over through it.
	forkTakeoverHeld bool
	// loneAsk is set by stageTrackerSettleLoneAsk on a row whose next step the
	// hive takes itself on its next sweep (lone_ask.go).
	// retryAt is when, zero for at once.
	loneAsk bool
	retryAt time.Time
	// workerBlocked is what a worker said it was blocked by, in its words, when
	// that report stands. returnedTurns is how many workers in a row took the
	// issue and left it without a pull request.
	workerBlocked string
	returnedTurns int
	// mergedCover is the merged pull request on record for the issue.
	mergedCover string
	// baseMergeNote says the head is on offer to its author's own relay for a
	// base merge (clanker_lane_base_moved.go).
	baseMergeNote string
	// baseRedWait is set by the same pass on a pull request that is red only
	// because its base branch is: what it waits for
	// (workflow_simple_base_red.go).
	baseRedWait string
	// rerunRefused is set by the same pass on a pull request that needs only a
	// re-run of its checks GitHub does not let the hive start
	// (stage_tracker_rerun_refused.go).
	rerunRefused bool
	// remainderDone is set with it when the worker says nothing is left of a
	// partly done issue: the row offers Close and "Say what is left".
	remainderDone bool
	// likelyDone is set by applyStageTrackerLikelyDone on the one row it
	// captions: an issue the hive marked likely done that would otherwise
	// read 000-new (hivecommons/hive#26579). The decision dispatch reads it
	// (decisionForLikelyDoneIssue) so the row the caption calls the
	// maintainer's move carries the maintainer's lead action.
	likelyDone bool
	// verifyPending is set by the build on a likely-done issue whose one
	// verification is still to come: no agent claim on it postdates the
	// covering merge, so the verify-once kick (cmd/hive/verifyonce.go) has
	// not made its verification yet. While it is set the row asks nobody —
	// the hive verifies the issue against the merged diff, and the verified
	// result closes or re-offers it (hivecommons/hive#27810). False when no
	// claims ledger runs or the merged-PR context is missing: no
	// verification is coming then, so the row keeps its ask.
	verifyPending bool
	// verifyUnchecked is how long ago the covering merge was when no agent
	// checked the issue inside stageTrackerVerifyLimit: the row then says so
	// and asks. "" otherwise.
	verifyUnchecked string
	// ownerWillDo is set when a person pressed "I will do it" and nothing
	// newer happened (stage_tracker_owner_will_do.go).
	ownerWillDo bool
	// decisionRecorded is set by stageTrackerApplyRecordedDecision: a
	// person's decision stands on this issue, so the row does not ask.
	decisionRecorded bool
	// FiledForHelpIssue is, on a PR parked at 085 because its agent filed
	// the issue it works on for outside help, that issue's number (same
	// repository); FiledForHelp then names the filer. The row's "Let <filer>
	// work on this" releases that issue (hivecommons/hive#24141).
	FiledForHelpIssue int `json:"filed_for_help_issue,omitempty"`
	// filedForHelpFilerCanClaim: the filer's own lane could claim the stuck
	// issue once the marker is gone. filedForHelpReleaseOff /
	// filedForHelpReleaseAfter / filedForHelpReleaseAt read
	// project.filed_for_help_release_after for the row's tooltip.
	// filedForHelpReleased: a maintainer released the PR's issue from the
	// dashboard since the park was read.
	filedForHelpFilerCanClaim bool
	filedForHelpReleaseOff    bool
	filedForHelpReleaseAfter  string
	filedForHelpReleaseAt     time.Time
	filedForHelpReleased      bool
	// OnHold is true when the item wears a hold pill and, when it carries an
	// ownership decision, that decision does not say your_turn (a held
	// your-turn row is a needs-human row — the hold is the operator's to
	// release): paused on purpose, not the operator's move. Without a
	// decision the hold pill alone decides. OnHold false does NOT mean the
	// row is unheld: code that must skip every held row reads the hold pill
	// (stageTrackerOnHold) too.
	OnHold bool `json:"on_hold,omitempty"`
	// WaitingOnYou is true when the item is parked on the signed-in
	// operator / maintainers (stage_tracker_waiting.go); WaitKind names
	// why (needs-decision, triage, ready-for-human-merge, approve-needed,
	// returned-to-contributor, returned-to-contributor-offline,
	// re-review-requested, other-human-wait).
	WaitingOnYou bool   `json:"waiting_on_you,omitempty"`
	WaitKind     string `json:"wait_kind,omitempty"`
	// HealthGroup is the count of the health line the item is in ("moving",
	// "your-turn", "waiting-outside", "stuck", "held"), and what the line's
	// filters match (stageTrackerCountHealth). Empty when it is in none.
	HealthGroup askpolicy.Group `json:"health_group,omitempty"`
	// Hold says who set the `hold` label and why, when the stage-label
	// pass could read it (hivecommons/hive#15020): the pill then reads
	// "Held by hive · reporter trust (issue #N by @X, contributor)" or
	// "Held by @login" instead of a bare "hold".
	Hold *StageTrackerHold `json:"hold,omitempty"`
	// SHAHold says an issue is held by the SHA-hold gate (`needs-sha`) or
	// that a maintainer waived it (`sha-waived`), with the ready-made pill,
	// hover text and chevron note (hivecommons/hive#18866). Absent otherwise.
	SHAHold *StageTrackerSHAHold `json:"sha_hold,omitempty"`
	// RegressedFrom / RegressedTo / RegressedAt / RegressedReason narrate
	// the unresolved regression behind the `regressed` modifier: the
	// high-water stage the item fell from, the stage that fall landed on
	// (the item may have fallen further since), when, and the reason
	// recorded with the fall.
	RegressedFrom   int        `json:"regressed_from,omitempty"`
	RegressedTo     int        `json:"regressed_to,omitempty"`
	RegressedAt     *time.Time `json:"regressed_at,omitempty"`
	RegressedReason string     `json:"regressed_reason,omitempty"`
	// StallCycles is how many times the item has re-entered a stage it had
	// already visited with the current reason class on the current head
	// (pkg/stallfallback). StallBudget is the reason's tolerance, and
	// StallAction/StallActor name the fallback that runs when the budget is
	// spent and who performs it, so the board and the 2h age audit see the
	// countdown and its terminating outcome instead of an item that looks
	// busy while it loops.
	StallCycles int    `json:"stall_cycles,omitempty"`
	StallBudget int    `json:"stall_budget,omitempty"`
	StallAction string `json:"stall_action,omitempty"`
	StallActor  string `json:"stall_actor,omitempty"`
	// MergeGate narrates a PR's position at the merge gate (060 / 080 /
	// 095 / 100): state, what holds it, whether hive's merge sweep is on
	// it now, the next pass and the soak countdown (hivecommons/hive#15073).
	MergeGate *StageTrackerMergeGate `json:"merge_gate,omitempty"`
	// HumanGate is the row's live human-gate state: the reasons a person is
	// owed something now, the verbs that would act, and what the item
	// waits on when nothing is owed (stage_tracker_gate.go).
	HumanGate *StageTrackerHumanGate `json:"human_gate,omitempty"`
	// MergeBlocker is what keeps a PR whose review is complete out of the
	// merge queue, and what clears it (stage_tracker_merge_blocker.go).
	MergeBlocker *StageTrackerMergeBlocker `json:"merge_blocker,omitempty"`
	// MidFlight is what a PR's CURRENT head still waits on (CI running,
	// review queued or in progress, or activity on file for an earlier
	// head): while set, no decision is offered on the row and the server's
	// delegated decision answers no-effect (stage_tracker_midflight.go).
	MidFlight *StageTrackerMidFlight `json:"mid_flight,omitempty"`
	// Soak is the soak clock while the lane holds this head for the soak
	// window, at 060/080/095: when it started, when it ends, the window
	// and the head it was measured on. The SPA counts it down in place.
	Soak *StageTrackerSoak `json:"soak,omitempty"`
	// RebaseMerge is set while an operator's "Rebase, then merge as
	// maintainer" follow-through runs on the PR (or just settled): its
	// state and the row caption to show in place of the lane's.
	RebaseMerge *StageTrackerRebaseMerge `json:"rebase_merge,omitempty"`
	// Rebase is set on a conflicting PR the fixer is rebasing on the hive's
	// behalf: which attempt of the loop guard this is, or that the hive
	// ran out and a person must resolve it.
	Rebase *StageTrackerRebase `json:"rebase,omitempty"`
	// ciRed is the listing's CI verdict on the current head (failure or
	// named failing checks), unexported: the merge train view drops such
	// a row from its train (hivecommons/hive#15825) whatever its record
	// says — a header read "8 PRs" over seven seats because a red 090
	// row was counted.
	ciRed bool
	// failingChecks names the checks the listing saw fail on the current
	// head, for a row whose CI track does not name them (hivecommons/hive#28997).
	failingChecks []string
	// ciChecking is a real check observed running on this snapshot's head
	// with no failing checks, not a pending reviewer or meta check.
	ciChecking bool
	// ciJobSince is when the newest job still going on the head started.
	ciJobSince *time.Time
	// ciUnsettled is the listing's "CI has not settled" (pr.CIChecksRunning):
	// a non-meta check on the head still runs, also when another failed. The
	// adopt gate reads it: no takeover mid-run (hivecommons/hive#24922).
	ciUnsettled bool
	// ciGreen is the listing's settled green on the current head: no check
	// runs, none failed and the status is success. Unexported: the "nothing
	// to change" wording reads it (hivecommons/hive#27329).
	ciGreen bool
	// CIFailingSignatures maps each check the listing saw red on the current
	// head to the signature of the error it printed
	// (askpolicy.FailureSignature over the failure annotations read for the
	// head), "" per check that carried none. The shared-CI count keys on it,
	// so two heads red on one check with two different errors are two
	// problems, not one shared failure (hivecommons/hive#27771). Kept out
	// of the JSON: only the ask policy reads it.
	CIFailingSignatures map[string]string `json:"-"`
	// baseConflict is GitHub's conflict with the base (or the needs-rebase
	// label); noChangeWait is what a row withheld as "nothing to change" waits
	// for (stage_tracker_real_blocker.go).
	baseConflict bool
	noChangeWait string
	// ConflictsWithBase is baseConflict for readers of the payload: a row that
	// waits on a decision names that wait instead of its conflict.
	ConflictsWithBase bool `json:"conflicts_with_base,omitempty"`
	// ParkedFix is set on a pull request that waits on a decision while workers
	// are offered, or hold, the one mechanical job its head needs: "rebase" or
	// "ci" (hub.simple_parked_fix). The row then reads PR in progress with the
	// decision deferred; the question and its label are untouched.
	ParkedFix string `json:"parked_fix,omitempty"`
	// lastPushAt and lastProgressAt are the stage record's newest head change
	// and newest activity; `work` is judged on them.
	lastPushAt, lastProgressAt time.Time
	// hiveSignedCommits are the commits on this head signed off by the hive
	// rather than the author; the sign-off decision names them.
	hiveSignedCommits []string
	// What `work.review` is judged on besides the review track
	// (stage_tracker_work_review.go): the red checks the review lane refuses
	// this head for, a person's newest review of it, and whether this hive
	// asks no reviewer, so a person must review.
	reviewRefusedChecks []string
	personReview        stageTrackerHolder
	reviewByPerson      bool
	// blockedWait is what a `blocked` issue says it waits for, blockedWhy the
	// sentence made of it (stage_tracker_blocked_why.go).
	blockedWait github.BlockedWait
	blockedWhy  string
	// blockedOpenRefs is how many open issues and pull requests that sentence
	// names, and blockedCycle that the issue and what it waits for wait for
	// each other (stage_tracker_quiet_wait.go).
	blockedOpenRefs int
	blockedCycle    bool
	// hiveAuthored is true when the PR is one of this hive's own posting
	// identities (the App bot, the configured ai_author), not only what the
	// author/<kind> label says. Unexported: the adopt offering gate reads it;
	// the row's kind, lane and actor stay as derived.
	hiveAuthored bool
	// workflowOpened is true when a workflow of the repository opened the PR
	// (authorkind.WorkflowRun), whatever login it carries.
	workflowOpened bool
	// linkedIssueNotPlanned is true when a closing issue of the PR is closed
	// as not planned, so the PR may be moot. Unexported: the adopt offering
	// gate reads it and points at closing the PR instead.
	linkedIssueNotPlanned bool
	// reviewAnswered is true when a person's recorded decision, or the accepted
	// approver's GitHub Approve (hivecommons/hive#28611), stands on this head
	// after the review verdict that asked it. Unexported:
	// stageTrackerReviewDecisionAnsweredHere reads it.
	reviewAnswered bool
	// ciReportingStalled is the your-turn decision's instruction for a PR
	// whose required check GitHub still reports unfinished after its job
	// finished (ownership_ci_reporting.go), and ciReportingStalledHead the
	// head that decision was made for; unexported: the payload shows it as
	// needs_human_why, never as a stage.
	ciReportingStalled     string
	ciReportingStalledHead string
	// hiveFixStalled is the your-turn decision's reason for a hive PR
	// stalled at 070 that nothing in the hive will fix
	// (ownership_hive_fix_stalled.go), and hiveFixStalledHead the head that
	// decision was made for; unexported like ciReportingStalled.
	hiveFixStalled     string
	hiveFixStalledHead string
	// SentinelAlert is true on a PR the suspicious-activity sentinel flagged:
	// it wears the configured alert label (sentinel.label, default
	// sentinel-alert) or the review evidence bundle for its current head
	// records sentinel findings. A webhook label patch flips it without
	// waiting for the next governor cycle. SentinelFindings counts the
	// findings in that bundle (0 when only the label says so) and
	// SentinelReason is the first finding's summary, so the lane text can
	// name why a person must look (hivecommons/hive: "Sentinel alert ·
	// needs human").
	SentinelAlert    bool   `json:"sentinel_alert,omitempty"`
	SentinelFindings int    `json:"sentinel_findings,omitempty"`
	SentinelReason   string `json:"sentinel_reason,omitempty"`
	// SentinelDetails names each finding's rule and flagged paths (bounded
	// per finding) so the decision dialog can say which files, not just how
	// many.
	SentinelDetails []SentinelDetail `json:"sentinel_details,omitempty"`
	// SentinelNotice marks verified informational findings without the live
	// blocking label. The notice remains visible but is not a decision gate.
	SentinelNotice bool `json:"sentinel_notice,omitempty"`
	// HumanApprover is the trusted merger whose GitHub Approve review on
	// the current head settled a requires_human verdict or a manual-merge
	// lane rule (the `:human-approved@login` suffix on the stage reason).
	// ManualMerge is true when the stage reason is a lane rule the hive
	// never merges unattended (fenced-file edits, removed tests,
	// a human-merge path): at 090 the merge gate then reads "Awaiting
	// human merge" and names the approver, since the only step left is
	// the maintainer's merge click.
	HumanApprover string `json:"human_approver,omitempty"`
	ManualMerge   bool   `json:"manual_merge,omitempty"`
	// TrustedAuthorMerges is, at 085, the label that stops the merge when
	// the stage pass recorded the head as a requires_human park the
	// trusted-author lane merges anyway once green (its review gate does not
	// enforce, hivecommons/hive#19421); "" otherwise. The decision popover
	// then does not say the hive will not merge it.
	TrustedAuthorMerges string `json:"trusted_author_merges,omitempty"`
	// ChangesAddressedBy names the people whose CHANGES_REQUESTED review
	// still stands on GitHub although their review was re-requested (the
	// hive re-requests it once it has addressed every point,
	// hivecommons/hive#19538): the row reads "changes addressed,
	// re-approve" instead of a bare "needs decision", and an owner can
	// approve the head.
	ChangesAddressedBy []string `json:"changes_addressed_by,omitempty"`
	// ChangesRequestedBy names the people whose CHANGES_REQUESTED review
	// GitHub still counts against the PR: its review decision is changes
	// requested, and the reviewer is an OWNER, MEMBER or COLLABORATOR of the
	// repository (stageTrackerChangesRequestedBy), on any commit. At 090 the
	// decision card says that review is what GitHub will not merge past.
	ChangesRequestedBy []string `json:"changes_requested_by,omitempty"`
	// RequestedChanges is the reviewer’s evidence for the row’s exact head.
	RequestedChanges review.RequestedChanges `json:"requested_changes,omitempty"`
	// changesRequestedOnOlderCommit records that the newest trusted human
	// change request standing on the PR was submitted against an older
	// commit than the head (prChangeRequestOnOlderCommit): GitHub keeps it
	// blocking after the push, so the merge-queue wait names it as the
	// blocker it is (hivecommons/hive#26394). Unexported: the sentence, not
	// the fact, is the payload.
	changesRequestedOnOlderCommit bool
	// changeRequestCommitKnown: the forge named the commit of every standing
	// change request. Where it does not, the stage engine's re-review park is
	// what says the author has pushed since (stageTrackerSetChangeRequests).
	changeRequestCommitKnown bool
	// mergePoolBlockedNote is the clause naming the labelled PRs in this
	// repository's merge pool a standing change request blocks, for the
	// rows queued behind them (stageTrackerResolveHumanGates fills it):
	// "waits behind #N, which a change request from @x blocks". Empty when
	// no pool member is blocked (hivecommons/hive#26394).
	mergePoolBlockedNote string
	// HumanMergeReason is, at 090, the compact code naming why a person
	// and not the hive merges this PR (prstage.HumanMergeReason*:
	// "workflow-files", "untrusted-author", "branch-protection", …;
	// "policy" when the lane reason has no more specific code), and
	// HumanMergeReasonText the one-sentence tooltip for it, so the gate
	// cell reads "Ready for human merge · fenced files" rather than
	// leaving the owner to ask why (hivecommons/hive#14658).
	HumanMergeReason     string `json:"human_merge_reason,omitempty"`
	HumanMergeReasonText string `json:"human_merge_reason_text,omitempty"`
	// AdmittedBy is the person's trust override standing on the current
	// head ("operator-approval:<login>", hivecommons/hive#15136): their
	// Approve admitted the head to the contributor lane, which merges it
	// as-is after checks and soak, and the adoption engine leaves the PR
	// alone while it stands. Empty when nobody admitted this head.
	AdmittedBy string `json:"admitted_by,omitempty"`
	// DCOUnsigned / DCOTotal are the stage record's commit check for the
	// current head (0/0 when not cached): how many of the PR's commits lack
	// a Signed-off-by. The 090 decision reads them to say, before anyone
	// presses Approve, that merging as-is would fail DCO and to offer
	// re-authoring as a separate choice (hivecommons/hive#15136).
	DCOUnsigned int `json:"dco_unsigned,omitempty"`
	DCOTotal    int `json:"dco_total,omitempty"`
	// FirstCommitAt is, on a PR, when its earliest commit was authored, from
	// the stage pass's own commit read; absent until a head has been read.
	FirstCommitAt *time.Time `json:"first_commit_at,omitempty"`
	// Simple is the row's one resolved answer to which column it is in and
	// whether a person must decide it (stage_tracker_consistency.go).
	Simple *StageTrackerSimple `json:"simple,omitempty"`
	// nextStep / nextStepMoved / nextStepAnswer are the early-stage row's
	// answer to "is the next step being taken?" (stage_tracker_next_step.go).
	// hiveID tells this hive's own pause label from another hive's.
	nextStep       *trackerNextStep
	nextStepMoved  *nextStepMove
	nextStepAnswer string
	// noProgress is why "Let hive decide" stopped sending the issue back to
	// workers, while that stands (delegated_no_progress.go).
	noProgress string
	hiveID     string
	// Work is who is working on the item right now, or why nobody counts as
	// doing so (stage_tracker_work.go). On an issue it is its covering PR's.
	Work *StageTrackerWork `json:"work,omitempty"`
	// UnauthorizedStep is set when the item wears hive:unauthorized: the
	// step the hive's GitHub App is not permitted to take, in words
	// ("approve workflow runs"), from the `unauthorized:<step>` stage
	// reason; the PR in progress chevron reads "Waiting for @who · <step>
	// on GitHub" (hive#16524). Unauthorized is the pill's tooltip naming
	// the permission and the human action (hivecommons/hive#14589).
	UnauthorizedStep string `json:"unauthorized_step,omitempty"`
	Unauthorized     string `json:"unauthorized,omitempty"`
	// DecisionNeeded is set on a row parked on a person (085 / 045 / 015,
	// the needs-human or needs-decision pill): what the person must
	// decide, who asked, the plain-words blocker and the actions that
	// advance it, under the row context menu's action ids. See
	// stage_tracker_decision.go.
	DecisionNeeded *StageTrackerDecision `json:"decision_needed,omitempty"`
	// Blocker is the structured blocker recorded on a parked issue — what
	// the hive cannot do itself (a missing App permission, a CLA) — from
	// pkg/blocker's ledger. The pill reads "Blocked · <short>" instead of
	// "Needs human decision" and "Let hive decide" is disabled with the
	// reason (hivecommons/hive#15099).
	Blocker *StageTrackerBlocker `json:"blocker,omitempty"`
	// StaleLabels are control labels the row still wears that its stage
	// has outrun, so they are not read as modifiers: `needs-triage` on an
	// issue at 020 or later (015 is not a gate; the reconciler removes the
	// label on its next pass, hivecommons/hive#14586). Rendered as a muted
	// operator tooltip, never as the stage word.
	StaleLabels []string `json:"stale_labels,omitempty"`
	// LabelsSuppressed is the write-back gate's reason when it kept this
	// row's stage label off GitHub: the stage shown is the hive's record,
	// not a label on the item. "" when the labels carry the stage.
	LabelsSuppressed string `json:"labels_suppressed,omitempty"`
	// MergeTrain is set on a PR riding a conflict-aware merge train
	// (hivecommons/hive#15117): its position, the front, the PRs ahead and
	// the overlapping files. See stage_tracker_merge_train.go.
	MergeTrain *StageTrackerMergeTrain `json:"merge_train,omitempty"`
	// LeftTrain is set on a PR the view took out of its merge train
	// because it is under repair — being fixed, waiting on its author,
	// parked on a decision, or red (stageTrackerTrainUnderRepair). The
	// row rides no train and wears no ordinal; the hover says so.
	LeftTrain *StageTrackerLeftTrain `json:"left_train,omitempty"`
	// Overlap is set on a PR short of the merge queue (below 080) whose
	// changed files overlap another open PR's: the planner has ordered
	// them, but the merge train is a merge-queue concept and this row is
	// not in the queue yet. No train, no ordinal — one hint naming the PR
	// it will queue behind (stageTrackerOverlapHint).
	Overlap *StageTrackerOverlap `json:"overlap,omitempty"`
	// HeadOverlap is the early comparison of this PR's head with every other
	// open PR's (stage_tracker_head_overlap.go): absent until the head's
	// file list has been read.
	HeadOverlap *StageTrackerHeadOverlap `json:"head_overlap,omitempty"`
	// BlockedOn lists the open GitHub "blocked by" dependencies ("repo#N")
	// of an issue the scheduler withholds from every kick until they close
	// (scheduler.partitionBlockedIssues). Without it a sequenced sub-issue
	// read as plain Actionable nobody was picking up (hivecommons/hive#14765);
	// the row wears the `blocked` modifier and the caption names the wait.
	// A `blocked` issue parked on another issue by the hive's
	// `<!-- hive:blocked-on issue=owner/repo#N -->` marker (or the
	// enumeration's "blocked on issue owner/repo#N" reason) joins the same
	// list (stageTrackerBlockedOnIssue); it has no blocked_on_pr.
	BlockedOn []string `json:"blocked_on,omitempty"`
	// BlockedOnPR names the pull request a `blocked` issue waits on, from
	// the `<!-- hive:blocked-on pr=owner/repo#N -->` marker the review-
	// backlog filer and the blocked sweep write (or the enumeration's
	// "blocked on owner/repo#N" reason when only that is at hand). The pill
	// reads "blocked on #N" and links to it; the caption says what lifts
	// the block. State comes from the hive's caches only, never a fresh
	// GitHub call (hivecommons/hive#14952; #14863 wore a bare grey `blocked`).
	BlockedOnPR *StageTrackerBlockedOnPR `json:"blocked_on_pr,omitempty"`
	// BlockedOwnerReason is set on a `blocked` issue whose blocker is a
	// person's action (`<!-- hive:blocked-on kind=owner-action reason="..." -->`):
	// the reason line ("needs an owner action: ..."). The row is Needs human
	// with that line (stage_tracker_blocked_owner.go).
	BlockedOwnerReason string `json:"blocked_owner_reason,omitempty"`
	// BlockedOutsideReason is set on a `blocked` issue whose blocker is an
	// event nobody in the project can bring about
	// (`<!-- hive:blocked-on kind=outside-event reason="..." recheck="..." -->`):
	// the reason line ("waiting on an outside event: ..."). The row is
	// nobody's turn — never Needs human — and the sweep re-triages it on
	// the marker's recheck date (stage_tracker_blocked_outside.go).
	BlockedOutsideReason string     `json:"blocked_outside_reason,omitempty"`
	NudgeCount           int        `json:"nudge_count,omitempty"`
	LastNudgeAt          *time.Time `json:"last_nudge_at,omitempty"`
	AdoptedBy            int        `json:"adopted_by,omitempty"`
	// AdoptedByState qualifies AdoptedBy when the hive's copy is not simply
	// open (hivecommons/hive#15052): "closed" — the copy was closed without
	// merging and the hive is re-adopting; "closed-twice" — two copies were
	// closed within the hour, so the hive stopped and a person must decide;
	// "copy-failed" — a close-first copy failed and the original was
	// reopened for a person (hivecommons/hive#15135).
	AdoptedByState string `json:"adopted_by_state,omitempty"`
	// SupersededBy is, on an adopted original still open while the hive's
	// copy is live (AdoptedBy with no failed / closed state), that copy:
	// the SPA folds such a row into the copy's "adopted from" chip instead
	// of listing it — a superseded PR is closed and not listed, never a
	// second row for one logical PR (hivecommons/hive#15526 under #15511
	// read as two PRs). 0 when the copy is gone and the original is live
	// work again.
	SupersededBy int `json:"superseded_by,omitempty"`
	// Supersedes names the closed original this PR replaced (the hive's
	// close-first supersession, hivecommons/hive#15135). The original is
	// closed, unmerged, and never a tracker row; this is the only trace of
	// it the tracker draws — a small chip on the live PR.
	Supersedes *StageTrackerSupersedes `json:"supersedes,omitempty"`
	// Lineage is, on the hive's copy of an adopted PR, where it came from
	// (adopted from @x's #N, when, why) and, on a still-open original,
	// which copy superseded it (stage_tracker_lineage.go). Optional; a
	// row with no adoption history carries none.
	Lineage *StageTrackerLineage `json:"lineage,omitempty"`
	// Adoption is, on a nudged PR at stage/072, whether adoption is due,
	// what holds it, and the author's live presence, with the plain-words
	// line the row shows instead of a bare "Returned to contributor"
	// (hivecommons/hive#14524).
	Adoption *StageTrackerAdoption `json:"adoption,omitempty"`
	// Presence is, on a PR row waiting on a named person, whether that
	// person's clanker is online / offline / not registered here and the
	// hive's likely next move (wait or adopt, with the adopt-at time), so
	// the waiting-on pill can carry an indicator (hivecommons/hive#15051).
	Presence *StageTrackerPresence `json:"presence,omitempty"`
	// Rework is, on a PR row returned to its author (071 / 072), whether
	// the rework request has been picked up: requested, acknowledged,
	// in_progress or pushed, with the evidence (hivecommons/hive#15280,
	// stage_tracker_rework.go).
	Rework *StageTrackerRework `json:"rework,omitempty"`
	// Push is, on a PR row in the CI / Review column, the push the hive
	// waits on or the one that just landed, so the gray pill can say
	// "waiting on @zoe to push · 38m" or "@zoe pushed abc1234 · 2m"
	// (hivecommons/hive#15784, stage_tracker_push.go).
	Push *StageTrackerPush `json:"push,omitempty"`
	// Takeover is, on a 072 / 071 clanker PR, the operator's Adopt now /
	// Reroute offer and any pending reroute or forced adoption
	// (hivecommons/hive#15038, stage_tracker_takeover.go).
	Takeover *StageTrackerTakeover `json:"takeover,omitempty"`
	// PRWait is, on a pull request in progress that nobody works on, who
	// has it and until when (stage_tracker_pr_wait.go,
	// hivecommons/hive#27329). Absent on every other row.
	PRWait *StageTrackerPRWait `json:"pr_wait,omitempty"`
	// PersonTakeover is, on a person's 071 / 072 PR in a repository opted
	// into governor.labels.stage.adoption.person_after, when the hive takes
	// it over (hivecommons/hive#19395, stage_tracker_person_takeover.go).
	PersonTakeover *StageTrackerPersonTakeover `json:"person_takeover,omitempty"`
	// ClaimantKind is the author kind of whoever holds the live claim on a
	// claimed issue (human / clanker / hive), from the worker-claim ledger.
	ClaimantKind string `json:"claimant_kind,omitempty"`
	// Claimant names who holds the row — the agent, clanker owner or person
	// — for the chevron suffix and the "Held by:" hover line
	// (stage_tracker_claimant.go).
	Claimant *StageTrackerClaimant `json:"claimant,omitempty"`
	// LastIdle is set on an issue row whose latest contributor-relay task
	// ended with no pull request and no verdict: the reason on record, so
	// the row says why the relay dropped the issue
	// (contribute_idle_completions.go).
	LastIdle *StageTrackerLastIdle `json:"last_idle,omitempty"`
	// StageActor is who holds the next move on this row — hive, clanker,
	// human, a foreign bot, or nobody — with the plain-words why. The SPA
	// draws the stage pill's actor icon from StageActor.Kind only
	// (stage_tracker_actor.go).
	StageActor *StageTrackerActor `json:"stage_actor,omitempty"`
	LinkedPR   int                `json:"linked_pr,omitempty"`
	// LinkedPRs lists the open pull requests covering an issue (the one
	// named in the stage reason first) with everything the tracker needs
	// to draw each as a sub-row nested under the issue.
	LinkedPRs []StageTrackerLinkedPR `json:"linked_prs,omitempty"`
	// TriagePR is, on an issue waiting on a maintainer's triage (015, the
	// needs-triage pill, or a 000-new reporter-trust hold), the open
	// contributor PR that covers it: the row reads "Triage needed ·
	// contributor PR #N open" and its menu links the PR beside Accept
	// triage (hivecommons/hive#19843). Display only — the triage gate and
	// the PR's merge-side reporter-trust hold are unchanged.
	TriagePR *StageTrackerTriagePR `json:"triage_pr,omitempty"`
	// triageWaiting latches stageTrackerWaitsOnTriage before the linked-PR
	// pass clears a 000-new hold's New block (stageTrackerLinkedPRProgress).
	triageWaiting bool
	// NestedUnder is, on a PR, the issue in the same repo whose row nests
	// it (0 when the PR has no listed issue and stands on its own).
	NestedUnder int `json:"nested_under,omitempty"`
	// ReviewNoteOf is, on a `blocked` review-backlog issue ("Review backlog
	// (<perspective>): …", with or without the `[reviewer]` prefix), the
	// open source PR in the same repo it waits on. The SPA folds such issues
	// under the PR's row as one muted "N review notes blocked on this PR"
	// line — or, when the PR is not a row, into the lowest-numbered note of
	// the group — instead of N first-class rows (hivecommons/hive: 16 of 62
	// open items were blocked review notes). 0 on every other item.
	ReviewNoteOf int `json:"review_note_of,omitempty"`
	// ReviewNotes lists, on a PR, the blocked review-backlog issues folded
	// under it (ReviewNoteOf == this PR), lowest number first.
	ReviewNotes []StageTrackerReviewNote `json:"review_notes,omitempty"`
	// LinkedIssues lists, on a PR, the issues GitHub says it closes
	// (closingIssuesReferences, i.e. the PR body's Fixes/Closes/Resolves
	// keywords) in the same repo, so a PR whose issue is not listed —
	// already closed, or outside the snapshot — can still name it in the
	// issue slot of its row instead of standing there itself. Closing
	// links come first; after them the soft links the PR's own text
	// yields (`Refs #N`, `(#N, part 1)` titles, first-paragraph mentions:
	// github.PRReferencedIssues), each tagged with Via, so a PR that
	// works towards an issue joins its row instead of standing as an
	// orphan (hivecommons/hive#13544).
	LinkedIssues []StageTrackerLinkedIssue `json:"linked_issues,omitempty"`
	// ClosedIssue is set on a PR that stands as its own row because every
	// issue it closes is already closed: the PR's stage drives the strip
	// and its timestamps sort it, and the row sinks to the bottom of its
	// column (hivecommons/hive#14655). The closed issue still leads the
	// row in the issue slot — struck through, with a `closed` chip, or
	// `closed by #N` when ClosedBy names the merged PR that closed it
	// (hivecommons/hive#15232) — exactly as a soft-linked closed issue
	// does; the PR never takes the issue slot itself. StateReason
	// "not_planned" adds an "issue closed (not planned)" chip so the reader
	// can tell the PR may be moot.
	ClosedIssue *StageTrackerLinkedIssue `json:"closed_issue,omitempty"`
	// LastOperatorAction is the newest owner row action recorded for the
	// item (approve, give-direction, hold, let-hive-decide, …) with what
	// became of it, and OperatorActionCount how many were recorded; the
	// row's ✓ badge and its hover read these (operator_actions.go).
	LastOperatorAction *StageTrackerOperatorAction `json:"last_operator_action,omitempty"`
	// AutoAction is the newest step the hive took by itself on this head
	// instead of asking a person: a send-back to rebase or to get CI green, a
	// hand-back to the fix lane, or a CI re-run (simple_auto_action.go).
	AutoAction *StageTrackerAutoAction `json:"auto_action,omitempty"`
	// ActorKind says who produced the item's most recent recorded activity,
	// human (a dashboard action) or clanker (a relay session holding the
	// work), recorded from evidence, never guessed from the shared
	// contributor login (actor_kind.go). ActorSession is that relay session's
	// id when ActorKind is clanker. Both omit when nothing recorded who
	// produced it: absent means unknown, and the row renders the distinct
	// unknown indicator, never a confident human or clanker.
	ActorKind    string `json:"actor_kind,omitempty"`
	ActorSession string `json:"actor_session,omitempty"`
	// Decided is the post-decision state machine (hivecommons/hive#15126):
	// set once the newest recorded operator action is a decision (let hive
	// decide with a verdict, approve, queue-merge, merge-now). While its
	// effect is pending the row is projected onto the decided stage.
	Decided *StageTrackerDecided `json:"decided,omitempty"`
	// AdoptedFrom is set on the hive's copy of an adopted PR: the original
	// and the decision that led to the adoption.
	AdoptedFrom         *StageTrackerAdoptedFrom `json:"adopted_from,omitempty"`
	OperatorActionCount int                      `json:"operator_action_count,omitempty"`
	// ActionHistory lists what people did to the item from the dashboard,
	// oldest first, cut to the newest stageTrackerActionHistoryMax;
	// ActionHistoryEarlier counts the older ones left out. The history icon
	// in the row's time column reads both (stage_tracker_action_history.go).
	ActionHistory        []StageTrackerActionHistoryEntry `json:"action_history,omitempty"`
	ActionHistoryEarlier int                              `json:"action_history_earlier,omitempty"`
	// New is set on a 000-new item — open, unplaced, nothing holding it —
	// with who moves it next and the gates ahead; the Open column renders
	// it as "New · waiting for …" (hivecommons/hive#15094).
	New     *StageTrackerNew  `json:"new,omitempty"`
	History []StageTrackerHop `json:"history"`
	// Recommendation is the adjudicator's standing recommendation on a row
	// that asks a person (pkg/adjudication, hivecommons/hive#28737): approve,
	// send-back, hold, close or needs-owner, with its reason and the revision
	// it read. A record on another revision, or on a row that no longer asks,
	// is not shown.
	Recommendation *adjudication.Record `json:"recommendation,omitempty"`
	// AdjudicatorSays is what the adjudicator recorded about this version of
	// the item, as one plain line beside the choice. It is information only:
	// nothing that decides reads it (hivecommons/hive#28783).
	AdjudicatorSays string `json:"adjudicator_says,omitempty"`
	// bodyDigest is an issue's title-and-body digest, the issue's stand-in
	// for a head when a recommendation is read.
	bodyDigest string
	// headReview is the hive's review of exactly Head, as the recommendation
	// check reads it; nil when the head has none.
	headReview *adjudication.Review
}

// StageTrackerLinkedIssue is one issue a PR closes, as its row's issue
// slot needs it. State is "open" / "closed" when known, "" otherwise.
type StageTrackerLinkedIssue struct {
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	State  string `json:"state,omitempty"`
	// StateReason is GitHub's stateReason for a closed issue, lower-cased
	// ("completed", "not_planned", "duplicate"); "" when unknown.
	StateReason string `json:"state_reason,omitempty"`
	// ClosedBy is, on a closed issue, the number of the merged pull request
	// in the same repo that closed it when that PR is not the one carrying
	// this link (the merged ledger's record of what it was nested under);
	// 0 when unknown. The row's chip reads `closed by #N` so a PR still
	// open against an issue another PR already delivered reads as the
	// duplicate it is (hivecommons/hive#15232).
	ClosedBy int `json:"closed_by,omitempty"`
	// Listed is true when the issue has its own row in this response; the
	// PR is then nested under it and never drawn as a top-level row.
	Listed bool `json:"listed,omitempty"`
	// Via is how the link was found: "" for GitHub's closing reference or
	// a closing keyword hive read itself, else one of github.PRLinkVia*
	// ("refs", "title", "mention"); the UI draws those as a soft `refs`
	// link rather than a closing one.
	Via string `json:"via,omitempty"`
	// Private is true when the entry's repository is outside the public
	// set (the parent row's own flag, stamped by encodeStageTracker): the
	// issue lives in the PR's repository, so a linked-issue badge a menu
	// acts on knows what "Report this row" must leave out
	// (hivecommons/hive#28749).
	Private bool `json:"private,omitempty"`
}

// StageTrackerLinkedPR is one covering PR nested under an issue row.
type StageTrackerLinkedPR struct {
	ReviewConversationBlocker string `json:"review_conversation_blocker,omitempty"`

	CIActivity     *StageTrackerActivity       `json:"ci_activity,omitempty"`
	ReviewActivity *StageTrackerActivity       `json:"review_activity,omitempty"`
	CodeActivity   *StageTrackerActivity       `json:"code_activity,omitempty"`
	DisplayColumn  int                         `json:"display_column,omitempty"`
	HumanAttention *StageTrackerHumanAttention `json:"human_attention,omitempty"`
	Preparation    *StageTrackerPreparation    `json:"preparation,omitempty"`
	BaseRef        string                      `json:"base_ref,omitempty"`
	Number         int                         `json:"number"`
	Title          string                      `json:"title,omitempty"`
	URL            string                      `json:"url,omitempty"`
	Author         string                      `json:"author,omitempty"`
	AuthorKind     string                      `json:"author_kind,omitempty"`
	Stage          int                         `json:"stage,omitempty"`
	StageSince     *time.Time                  `json:"stage_since,omitempty"`
	Caption        string                      `json:"caption,omitempty"`
	// UnauthorizedStep mirrors the PR's own field so the nested chevron
	// reads "Waiting for @who · <step> on GitHub" too (hive#16524).
	UnauthorizedStep string `json:"unauthorized_step,omitempty"`
	// NoteChangedAt mirrors the PR row's: when the caption last changed
	// meaning.
	NoteChangedAt *time.Time `json:"note_changed_at,omitempty"`
	Modifiers     []string   `json:"modifiers,omitempty"`
	// DeferredModifiers mirrors the nested PR's own row field: the
	// merge-gate pills it is not yet drawing.
	DeferredModifiers []string `json:"deferred_modifiers,omitempty"`
	// SentinelAlert / SentinelReason mirror the nested PR's own row fields
	// so a sub-row under an issue names the alert too.
	SentinelAlert   bool             `json:"sentinel_alert,omitempty"`
	SentinelReason  string           `json:"sentinel_reason,omitempty"`
	SentinelDetails []SentinelDetail `json:"sentinel_details,omitempty"`
	SentinelNotice  bool             `json:"sentinel_notice,omitempty"`
	// HumanApprover / ManualMerge / HumanMergeReason(Text) mirror the
	// nested PR's 090 fields so a sub-row's gate cell says why a person
	// merges it, as the top-level row would (hivecommons/hive#14658).
	HumanApprover        string `json:"human_approver,omitempty"`
	ManualMerge          bool   `json:"manual_merge,omitempty"`
	HumanMergeReason     string `json:"human_merge_reason,omitempty"`
	HumanMergeReasonText string `json:"human_merge_reason_text,omitempty"`
	// AdmittedBy / DCOUnsigned / DCOTotal mirror the nested PR's trust
	// override and commit check (#15136) so the sub-row's confirmations
	// carry the same caveats.
	AdmittedBy  string `json:"admitted_by,omitempty"`
	DCOUnsigned int    `json:"dco_unsigned,omitempty"`
	DCOTotal    int    `json:"dco_total,omitempty"`
	// Finisher, FinisherVerb and FinisherReason mirror the nested PR's own
	// row fields, so an issue riding its PR says who finishes the PR.
	Finisher       string `json:"finisher,omitempty"`
	FinisherVerb   string `json:"finisher_verb,omitempty"`
	FinisherReason string `json:"finisher_reason,omitempty"`
	Head           string `json:"head,omitempty"`
	// Claimant mirrors the nested PR's holder so the sub-row's chevron
	// names them too.
	Claimant *StageTrackerClaimant `json:"claimant,omitempty"`
	// DecisionNeeded mirrors the nested PR's own row field so the issue's
	// sub-row can open the same "Needs human" popover.
	DecisionNeeded *StageTrackerDecision `json:"decision_needed,omitempty"`
	// MergeGate mirrors the PR item's (#15073): a nested Soaking sub-row
	// shows its clock through the gate's soak_until.
	MergeGate  *StageTrackerMergeGate  `json:"merge_gate,omitempty"`
	MergeTrain *StageTrackerMergeTrain `json:"merge_train,omitempty"`
	// HumanGate mirrors the nested PR's own row gate (stage_tracker_gate.go).
	HumanGate *StageTrackerHumanGate `json:"human_gate,omitempty"`
	// MergeBlocker mirrors the nested PR's own row field.
	MergeBlocker *StageTrackerMergeBlocker `json:"merge_blocker,omitempty"`
	// MidFlight mirrors the nested PR's own row field (stage_tracker_midflight.go).
	MidFlight *StageTrackerMidFlight `json:"mid_flight,omitempty"`
	// LeftTrain mirrors the nested PR's own row field so the sub-row's
	// hover can say it left its train while under repair.
	LeftTrain *StageTrackerLeftTrain `json:"left_train,omitempty"`
	Overlap   *StageTrackerOverlap   `json:"overlap,omitempty"`
	// HeadOverlap mirrors the nested PR's own early head comparison
	// (stage_tracker_head_overlap.go) so its sub-row wears the same chip.
	HeadOverlap *StageTrackerHeadOverlap `json:"head_overlap,omitempty"`
	Soak        *StageTrackerSoak        `json:"soak,omitempty"`
	// Adoption mirrors the nested PR's own row field (hivecommons/hive#14524).
	Adoption *StageTrackerAdoption `json:"adoption,omitempty"`
	// LastOperatorAction / OperatorActionCount mirror the nested PR's own
	// row fields so its sub-row wears the ✓ badge too.
	LastOperatorAction  *StageTrackerOperatorAction `json:"last_operator_action,omitempty"`
	OperatorActionCount int                         `json:"operator_action_count,omitempty"`
	// ActorKind / ActorSession mirror the nested PR's own row fields so its
	// sub-row draws the same producer indicator (actor_kind.go).
	ActorKind    string `json:"actor_kind,omitempty"`
	ActorSession string `json:"actor_session,omitempty"`
	// Decided / AdoptedBy / AdoptedByState / AdoptedFrom mirror the nested
	// PR's own row fields (hivecommons/hive#15126): the sub-row reads the
	// decided state and its adoption pairing.
	Decided        *StageTrackerDecided     `json:"decided,omitempty"`
	AdoptedBy      int                      `json:"adopted_by,omitempty"`
	AdoptedByState string                   `json:"adopted_by_state,omitempty"`
	AdoptedFrom    *StageTrackerAdoptedFrom `json:"adopted_from,omitempty"`
	// Lineage mirrors the nested PR's own row field.
	Lineage *StageTrackerLineage `json:"lineage,omitempty"`
	// State is "closed" for an adopted original the hive (or a person)
	// closed once its copy existed (hivecommons/hive#15126): the sub-row
	// is one muted line "#N <title> superseded · closed · hive adopted →
	// #M" with no chevron track, listed only while the copy is listed open
	// (hivecommons/hive#15511). SupersededBy is the copy (set on an open
	// original too, once the copy exists); Title is cached from the copy
	// (same commits, same title), never fetched live.
	State        string `json:"state,omitempty"`
	SupersededBy int    `json:"superseded_by,omitempty"`
	// Hold mirrors the nested PR's own row field (hivecommons/hive#15020).
	Hold *StageTrackerHold `json:"hold,omitempty"`
	// StageActor mirrors the nested PR's own row field so the sub-row's
	// pill wears the same actor icon.
	StageActor *StageTrackerActor `json:"stage_actor,omitempty"`
	// Work is the PR row's own (stage_tracker_work.go).
	Work *StageTrackerWork `json:"work,omitempty"`
	// DrawnUnder is the issue whose row draws this PR's full sub-row (the
	// PR's NestedUnder). A PR that closes several open issues (`Closes
	// #14910` and `Closes #14911` in one body) is listed by each of them,
	// but its live strip is drawn once, under this issue; every other
	// parent shows a compact "↳ #N · under #M" reference instead of a
	// second identical row (hivecommons/hive#14921 drew twice).
	DrawnUnder int `json:"drawn_under,omitempty"`
	// AlsoCloses is set only on the listing drawn here (DrawnUnder == the
	// parent issue): the other listed open issues this PR also closes
	// (number, title, url), lowest number first, so the PR's sub-row can
	// name them back — the reciprocal of the "↳ #N · under #M" chip
	// (hivecommons/hive#15806).
	AlsoCloses []StageTrackerLinkedIssue `json:"also_closes,omitempty"`
	// Presence mirrors the nested PR's own row field (hivecommons/hive#15051).
	Presence *StageTrackerPresence `json:"presence,omitempty"`
	// Rework mirrors the nested PR's own row field (hivecommons/hive#15280).
	Rework *StageTrackerRework `json:"rework,omitempty"`
	// Push mirrors the nested PR's own row field (hivecommons/hive#15784).
	Push *StageTrackerPush `json:"push,omitempty"`
	// Takeover mirrors the nested PR's own row field (hivecommons/hive#15038).
	Takeover *StageTrackerTakeover `json:"takeover,omitempty"`
	// Supersedes mirrors the nested PR's own row field.
	Supersedes *StageTrackerSupersedes `json:"supersedes,omitempty"`
	// Private is true when the entry's repository is outside the public
	// set (the parent row's own flag, stamped by encodeStageTracker). The
	// parent's flag governs the sub-row's text: a cross-repo covering PR
	// (the claim's PRRepo may differ from Repo, pkg/github/prclaims.go)
	// survives only as a bare number and URL — its content is filled from
	// a PR row in the issue's own repository alone — so the sub-row a menu
	// acts on knows what "Report this row" must leave out
	// (hivecommons/hive#28749).
	Private bool `json:"private,omitempty"`
}

// StageTrackerSupersedes is the closed original a live PR replaced
// (StageTrackerItem.Supersedes). ClosedAt is when the hive recorded the
// supersession; Open is true when the original could not be closed (a
// fork PR the App may not close) and was left open with the note.
type StageTrackerSupersedes struct {
	Number   int        `json:"number"`
	URL      string     `json:"url,omitempty"`
	ClosedAt *time.Time `json:"closed_at,omitempty"`
	Open     bool       `json:"open,omitempty"`
}

// StageTrackerHold is the row's hold provenance (stagelabels.HoldProvenance
// in payload shape). By is "hive" for the hive's own holds, else the login.
type StageTrackerHold struct {
	By          string     `json:"by"`
	Source      string     `json:"source,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	Since       *time.Time `json:"since,omitempty"`
	Issue       int        `json:"issue,omitempty"`
	Reporter    string     `json:"reporter,omitempty"`
	Association string     `json:"association,omitempty"`
	// Pill is the ready-made pill text ("Held by hive · reporter trust
	// (issue #15017 by @Karibhou, contributor)").
	Pill string `json:"pill"`
}

// stageTrackerHoldFrom maps the store's provenance to the payload; nil when
// the record has none, or the row no longer wears the label it explains (a gate
// label of the hive's own is a question, not a hold).
func stageTrackerHoldFrom(rec stagelabels.Record, hasRec bool, labels []string) *StageTrackerHold {
	if !hasRec || rec.Hold == nil || strings.TrimSpace(rec.Hold.By) == "" || github.IsHiveGateLabel(rec.Hold.LabelOrHold()) ||
		!slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(strings.TrimSpace(l), rec.Hold.LabelOrHold()) }) {
		return nil
	}
	h := &StageTrackerHold{By: rec.Hold.By, Source: rec.Hold.Source, Reason: rec.Hold.Reason, Issue: rec.Hold.Issue, Reporter: rec.Hold.Reporter, Association: strings.ToLower(rec.Hold.Association), Pill: rec.Hold.Pill()}
	if !rec.Hold.Since.IsZero() {
		t := rec.Hold.Since
		h.Since = &t
	}
	return h
}

const (
	finisherHive      = "hive"
	finisherPerson    = "person"
	finisherElsewhere = "elsewhere"
)

func stageTrackerFinisher(o *Ownership) (finisher, verb, reason string) {
	switch {
	case o == nil:
		return "", "", ""
	case o.YourTurn:
		return finisherPerson, o.Verb, o.Reason
	case o.WaitingElsewhere:
		return finisherElsewhere, "", o.Reason
	}
	return finisherHive, "", ""
}

func stageTrackerSetFinisher(it *StageTrackerItem, decisions map[string]Ownership, draft bool) {
	it.Ownership = ownershipFor(decisions, it.Kind, it.Number)
	it.Finisher, it.FinisherVerb, it.FinisherReason = stageTrackerFinisher(it.Ownership)
	if it.Finisher != finisherHive {
		return
	}
	baseRed := stageTrackerBaseRedFinisherReason(*it)
	switch {
	case it.Stage == trackerNumberNeedsAuthor, it.Stage == trackerNumberReturned, it.Stage == stagelabels.PossiblyExisting.Number():
		it.Finisher, it.FinisherReason = finisherElsewhere, it.Caption
	case draft && it.AuthorKind == authorKindHuman:
		it.Finisher, it.FinisherReason = finisherElsewhere, "Draft — its author must mark it ready for review"
	case it.Kind == "pr" && it.Stage == trackerNumberFixing && stageTrackerBotAuthor(it.Author, it.AuthorKind):
		// A foreign bot's PR the lane filed under 070: no hive lane pushes
		// to it (stageTrackerBotFixingCaption), the bot's next run replaces
		// it (projectbluefin/utah#1490, #1497).
		it.Finisher, it.FinisherReason = finisherElsewhere, "Bot-authored PR (@"+it.Author+"): "+stageTrackerBotWaitWords
	case baseRed != "":
		it.Finisher, it.FinisherReason = finisherElsewhere, baseRed
	}
}

// stageTrackerBaseRedFinisherReason says why a PR held at 050 / 060
// because its base branch or a shared CI incident is red waits on that
// recovery rather than on a hive lane (prstage.StageReasonBaseBranchRed,
// prstage.StageReasonSharedCIIncident); "" for any other row.
func stageTrackerBaseRedFinisherReason(it StageTrackerItem) string {
	if it.Kind != "pr" || (it.Stage != trackerNumberReviewPending && it.Stage != trackerNumberReviewed) {
		return ""
	}
	reason, _ := stagelabels.HumanApprovedReason(it.Reason)
	if rest, ok := strings.CutPrefix(reason, stageengineprstage.StageReasonBaseBranchRed); ok {
		checks := ""
		if rest = strings.TrimSpace(rest); rest != "" {
			checks = " (" + strings.ReplaceAll(rest, ",", ", ") + ")"
		}
		return "Red because the base branch is red" + checks + "; it moves on once the base branch's CI recovers"
	}
	if rest, ok := strings.CutPrefix(reason, stageengineprstage.StageReasonSharedCIIncident); ok {
		return sharedCIIncidentWaitReason(strings.TrimSpace(rest))
	}
	return ""
}

// sharedCIIncidentWaitPrefix leads the wait reason of a PR red because of
// a numbered shared-CI incident.
const sharedCIIncidentWaitPrefix = "Red because of shared-CI incident #"

// sharedCIIncidentWaitReason says that a PR red because of shared-CI
// incident number incident ("" when unknown) waits on it. The 050 / 060
// finisher above and the stalled 070 rule (ownership_hive_fix_stalled.go)
// share it.
func sharedCIIncidentWaitReason(incident string) string {
	if incident == "" {
		return "Red because of a shared-CI incident; it moves on once the incident closes"
	}
	return sharedCIIncidentWaitPrefix + incident + "; it moves on once the incident closes"
}

// Stage numbers the tracker lays out by. Pinned to stagelabels.Table in
// stage_tracker_test.go.
const (
	trackerNumberReviewed      = 60
	trackerNumberAwaitingMerge = 80
	trackerNumberReviewPending = 50
	trackerNumberFixing        = 70
	trackerNumberNeedsAuthor   = 71
	trackerNumberReturned      = 72
	trackerNumberAdopted       = 74
	trackerNumberNeedsDecision = 85
	// trackerNumberIssueDecision is the issue parking stage (045): a main
	// issue-side stop, not a detour off the merge gate.
	trackerNumberIssueDecision = 45
	trackerNumberReadyForHuman = 90
	trackerNumberPreMergeSoak  = 95
	trackerNumberCoveredByPR   = 40
	trackerNumberClaimed       = 20
	trackerNumberPRInProgress  = 30
	trackerNumberActionable    = 10
	// trackerNumberTriageNeeded is the untriaged-actionable stage (015): it
	// lights the Actionable column with the word "Triage needed".
	trackerNumberTriageNeeded = 15
	// trackerNumberPossiblyExists is the prior-art park (017): the issue
	// lights the Actionable column with the word "Possibly exists" and
	// waits on its author (hivecommons/hive#13575).
	trackerNumberPossiblyExists = 17
	// trackerNumberOpenForDiscussion is the unclaimed proposal / design
	// issue (018): it lights the Actionable column with the words "Open for
	// discussion" — no agent work is queued on it (hivecommons/hive#17150).
	trackerNumberOpenForDiscussion = 18
	stageTrackerHistoryMaxItems    = stagelabels.HistoryLimit
)

// Modifier names (also the CSS hooks in index.html).
const (
	modStalled       = "stalled"
	modRegressed     = "regressed"
	modHold          = "hold"
	modNeedsHuman    = "needs-human"
	modNeedsDecision = "needs-decision"
	modNeedsTriage   = "needs-triage"
	// modPossibleDupe: the issue carries the prior-art park label; the
	// chip reads "possible dupe".
	modPossibleDupe = "possible-dupe"
	modNeedsRebase  = "needs-rebase"
	modBlocked      = "blocked"
	modDraft        = "draft"
	// modUnauthorized: the item wears stagelabels.UnauthorizedLabel — the
	// hive's GitHub App lacks the permission for its next step and a
	// person must take it (hivecommons/hive#14589).
	modUnauthorized = "unauthorized"
	// modSentinel names the sentinel chip in DeferredModifiers; the chip
	// itself is drawn from SentinelAlert, never from Modifiers.
	modSentinel = "sentinel"
)

// prowWIPLabel is prow's work-in-progress marker: it rides every draft PR
// (and a "WIP" title) and is dropped when the author marks the PR ready.
// On the tracker it is the draft state, not a maintainer hold, so a row
// wearing only it reads "draft" rather than "hold" (hivecommons/hive#14572).
const prowWIPLabel = "do-not-merge/work-in-progress"

// Lane names.
const (
	laneIssue       = "issue"
	laneHive        = "hive"
	laneContributor = "contributor"
)

// Author kinds, mirrored by value from pkg/authorkind (hivecommons/hive#12573)
// so this file works whether or not that package has landed.
const (
	authorKindHuman    = "human"
	authorKindClanker  = "clanker"
	authorKindHive     = "hive"
	authorKindLabelPfx = "author/"
	authorKindSrcLabel = "label"
	authorKindSrcInfer = "inferred"
	// authorKindSrcRelay is trusted relay evidence from the audit trail. It
	// outranks a stale author/hive label and the App login on task-token PRs.
	authorKindSrcRelay = "relay"
	// authorKindSrcRegistry: the author has a contributor-hub profile on
	// this hive, so its connected clanker pushed the item (authorkind rule
	// "registry", the same one the stage engine applies).
	authorKindSrcRegistry = "registry"
	botLoginSuffix        = "[bot]"
)

// stageTrackerRegistryAuthorKind overlays the contributor-hub registry on
// an inferred author kind, mirroring pkg/authorkind's registry rule
// (RelayKnown → Clanker) so the tracker row and its claimant agree with the stage
// engine's own classification (hivecommons/hive#16015). An author/<kind>
// label and a hive (App-authored) verdict are stronger and stand; a
// registered contributor's login otherwise reads clanker, source registry.
func stageTrackerRegistryAuthorKind(kind, source, author string, isClankerOwner func(string) bool) (string, string) {
	if source == authorKindSrcLabel || kind == authorKindHive || isClankerOwner == nil {
		return kind, source
	}
	if author = strings.TrimSpace(author); author == "" || !isClankerOwner(author) {
		return kind, source
	}
	return authorKindClanker, authorKindSrcRegistry
}

// stageTrackerBranchFrom says which main segment a detour stage hangs off.
// The PR strip collapses 050 and 060 into one "CI / Review" chevron (060 is
// pre-admission: approved, CI still pending or red), so review-side detours
// hang off 050; see stageTrackerColumn for the full stage → column table.
func stageTrackerBranchFrom(number int) int {
	switch number {
	case trackerNumberFixing, trackerNumberNeedsAuthor, trackerNumberReturned, trackerNumberAdopted:
		return trackerNumberReviewPending
	case trackerNumberNeedsDecision, trackerNumberReadyForHuman:
		return trackerNumberAwaitingMerge
	}
	return 0
}

// stageTrackerShort is the segment caption: short enough for a ~26px strip.
func stageTrackerShort(s stagelabels.Stage) string {
	switch s {
	case stagelabels.Excluded:
		// Presentation only: an excluded issue is still open work, so the
		// strip's neutral word is the Open column's. The reason rides the
		// caption and the row's qualifier ("Open · hold", "Open · filtered").
		return "Open"
	case stagelabels.Actionable:
		return "Actionable"
	case stagelabels.TriageNeeded:
		return "Triage needed"
	case stagelabels.PossiblyExisting:
		return "Possibly exists"
	case stagelabels.OpenForDiscussion:
		return "Open for discussion"
	case stagelabels.Claimed:
		return "Claimed"
	case stagelabels.PRInProgress:
		return "PR in progress"
	case stagelabels.CoveredByPR:
		return "Covered by PR"
	case stagelabels.IssueNeedsDecision:
		return "Needs human decision"
	case stagelabels.ReviewPending:
		return "CI / Review"
	case stagelabels.Reviewed:
		return "Review passed"
	case stagelabels.Fixing:
		return stageTrackerRemediatingWord
	case stagelabels.NeedsAuthor:
		return "Needs author"
	case stagelabels.ReturnedToContributor:
		return "Returned to contributor"
	case stagelabels.AdoptedByHive:
		return "Adopted by hive"
	case stagelabels.AwaitingMergeAdmission:
		return "Merge queue"
	case stagelabels.NeedsDecision:
		return "Needs human decision"
	case stagelabels.ReadyForHumanMerge:
		return "Ready for human merge"
	case stagelabels.PreMergeSoak:
		return "Soaking"
	case stagelabels.MergeQueue:
		return "Merge queue"
	}
	return s.Slug()
}

func stageTrackerStages(overrides map[string]time.Duration) []StageTrackerStage {
	out := make([]StageTrackerStage, 0, len(stagelabels.Table))
	for _, d := range stagelabels.Table {
		branch := stageTrackerBranchFrom(d.Number)
		description := d.Description
		if d.Stage == stagelabels.Fixing {
			description = stageTrackerRemediationNeededCaption
		}
		out = append(out, StageTrackerStage{
			Number: d.Number, Slug: d.Slug, Label: d.Stage.Label(), Short: stageTrackerShort(d.Stage),
			Description: description, Issue: d.Issue, PR: d.PR, Main: branch == 0, BranchFrom: branch,
			DwellSeconds: int64(stagelabels.Dwell(d.Stage, overrides) / time.Second),
			FallsTo:      stageTrackerFallsTo(d),
		})
	}
	return out
}

// stageTrackerFallsTo is the ordered list of lower same-kind stage numbers
// that are a regression from d (stagelabels.IsRegression).
func stageTrackerFallsTo(d stagelabels.Definition) []int {
	var out []int
	for _, to := range stagelabels.Table {
		if (d.Issue && to.Issue || d.PR && to.PR) && stagelabels.IsRegression(d.Stage, to.Stage) {
			out = append(out, to.Number)
		}
	}
	return out
}

var trackerPRNumberRE = regexp.MustCompile(`#(\d+)`)

// stageTrackerAuthorKind classifies relay evidence first, then an explicit
// author/<kind> label, else from the hive markers the snapshot kept.
func stageTrackerAuthorKind(labels []string, author string, appAuthored, hiveAttributed, relayPushed bool) (kind, source string) {
	if relayPushed {
		return authorKindClanker, authorKindSrcRelay
	}
	for _, l := range labels {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case authorKindLabelPfx + authorKindHive:
			return authorKindHive, authorKindSrcLabel
		case authorKindLabelPfx + authorKindClanker:
			if kind != authorKindHive {
				kind = authorKindClanker
			}
		case authorKindLabelPfx + authorKindHuman:
			if kind == "" {
				kind = authorKindHuman
			}
		}
	}
	if kind != "" {
		return kind, authorKindSrcLabel
	}
	switch {
	case appAuthored:
		return authorKindHive, authorKindSrcInfer
	case hiveAttributed:
		return authorKindClanker, authorKindSrcInfer
	}
	for _, l := range labels {
		if strings.HasPrefix(strings.ToLower(l), "agent/") {
			return authorKindHive, authorKindSrcInfer
		}
	}
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(author)), botLoginSuffix) {
		return "", ""
	}
	if strings.TrimSpace(author) == "" {
		return "", ""
	}
	return authorKindHuman, authorKindSrcInfer
}

func stageTrackerRelayPushed(pr github.PullRequest) bool {
	return pr.AppAuthored && github.OpenPRAuthorLookup("").Author(pr.Repo, pr.Number, pr.CreatedAt).RelayPushed()
}

// stageTrackerTier is the author/<tier> admission label without its prefix.
func stageTrackerTier(labels []string) string {
	for _, l := range labels {
		lower := strings.ToLower(strings.TrimSpace(l))
		rest, ok := strings.CutPrefix(lower, stagelabels.AuthorPrefix)
		if !ok {
			continue
		}
		switch rest {
		case "trusted", "contributor", "newcomer", "untrusted":
			return rest
		}
	}
	return ""
}

// stageTrackerSentinelMoreFormat renders how many findings follow the one
// named in SentinelReason.
const stageTrackerSentinelMoreFormat = " (+%d more)"

// stageTrackerSentinel reports whether the sentinel alert on repo#number
// at head still stands. The live labels decide: the sweep announces a
// blocking finding through the configured alert label, and a maintainer
// removing that label is the sweep's own clearance signal
// (sentinelClearedByMaintainer), so a webhook label patch flips the gate at
// once. The verified review evidence bundle for head supplies the findings
// count and the first finding's summary, and promotes the alert on its own
// only for a notice-only finding (a trusted author's PR: comment, never the
// label), since no label ever carried that one. A blocking finding whose
// label is gone is reported as cleared — findings and reason still fill
// the tooltip, alert does not. One file read per PR with a known head,
// ENOENT when the sentinel never wrote one; the tracker payload is memoised
// so this runs once per snapshot, not per request. A person's sentinel
// acknowledgment on the bundle (evidence.ActionSentinelAcknowledged — the
// owner's Approve decision on a flagged PR) is the human review a
// notice-only alert asked for, so it clears the bundle-promoted alert (the
// label, while still on, still stands); the reason then names who
// acknowledged it.
func (s *Server) stageTrackerSentinel(verifier *github.ReviewEvidenceVerifier, repo string, number int, head string, labels []string) (alert bool, findings int, reason string, details []SentinelDetail) {
	label := s.sentinelLabel()
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			alert = true
			break
		}
	}
	if head == "" || verifier == nil {
		return alert, 0, "", s.sentinelDetailsFor(repo, number, head)
	}
	b, err := github.LoadVerifiedReviewEvidence(github.ReviewEvidencePath("", repo, number, head), *verifier)
	if err != nil || b == nil || len(b.Sentinel) == 0 {
		// No bundle: the sweep's own ring still knows the paths.
		return alert, 0, "", s.sentinelDetailsFor(repo, number, head)
	}
	details = sentinelDetailsFromEvidence(b.Sentinel)
	findings = len(b.Sentinel)
	reason = strings.TrimSpace(b.Sentinel[0].Summary)
	if reason == "" {
		reason = strings.TrimSpace(b.Sentinel[0].Rule)
	}
	if findings > 1 {
		reason += fmt.Sprintf(stageTrackerSentinelMoreFormat, findings-1)
	}
	if by := b.SentinelAcknowledgedBy(); by != "" {
		// The label, while still on, is the sweep's live block; only the
		// bundle-promoted alert is answered by the acknowledgment.
		return alert, findings, reason + stageTrackerSentinelAckSuffix + by, details
	}
	for _, f := range b.Sentinel {
		if f.Notice {
			alert = true
			break
		}
	}
	return alert, findings, reason, details
}

// stageTrackerSentinelAckSuffix precedes the login of the person whose
// approval acknowledged the bundle's sentinel findings.
const stageTrackerSentinelAckSuffix = " — acknowledged by @"
