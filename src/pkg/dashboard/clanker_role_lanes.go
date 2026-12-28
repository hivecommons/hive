package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Clanker role lanes: what work a Clanker running a hive agent ROLE may take,
// and where that work comes from (hivecommons/hive#25060).
//
// Before this, a granted Clanker could hold almost any role but only the
// reviewer had work it could reach: the reviewer has a purpose-built queue
// (GET /api/review/queue) and a gated route (GET /api/contribute/review-queue),
// while every other role's work only reached resident agents through kicks.
// Worse, the scanner role matched EVERY actionable issue before any lane check
// (issueMatchesAgentRole's `role == "scanner"` early return), so a scanner
// Clanker was a wildcard that took ordinary issues instead of scanner work.
//
// This file is the one table that answers, for each configured role:
//
//   - Kind: review_queue (the reviewer's ranked PR queue), ci_queue (open
//     PRs with failing checks), adjudication_queue (escalated hive PRs
//     awaiting a verdict, clanker_adjudication_lane.go), issue_lane
//     (actionable issues that match the lane's own filters), or none.
//   - Reason: for none, the sentence an operator and a Clanker see explaining
//     why the role has no separable work stream. A role is never offered to a
//     Clanker as supported when no work exists for it.
//
// The table decides WHAT WORK EXISTS. It does not decide WHO may take it: a
// Clanker still has to be listed in hub.clanker_agent_roles and hold an
// explicit hub.clanker_agent_grants entry, exactly as before
// (config.ClankerAgentAllowed, roleClaimAllowedForRunner).

// clankerLaneKind is the work source a Clanker role resolves to.
type clankerLaneKind string

const (
	// clankerLaneReviewQueue is the reviewer's ranked PR review queue, built
	// from the same snapshot and verdict artifact GET /api/review/queue serves.
	clankerLaneReviewQueue clankerLaneKind = "review_queue"
	// clankerLaneIssues is the actionable-issue lane: issues that match the
	// role's own lane filters (its lane label, lane_keywords or
	// detect_keywords) — except the scanner, whose lane is the board's
	// actionable band itself (scanner_lane_eligibility.go).
	clankerLaneIssues clankerLaneKind = "issue_lane"
	// clankerLaneCIQueue is the CI lane: open pull requests whose checks are
	// failing or unstable, read from the same actionable snapshot the review
	// queue ranks. CI work is per-PR (a failing check on a specific head),
	// not per-issue, so it cannot be served by the issue lane.
	clankerLaneCIQueue clankerLaneKind = "ci_queue"
	// clankerLaneCadence is the cadence lane: the role's unit of work is "a
	// turn is due", decided by the governor's cadence for the role
	// (role_cadence.go), so the lane offers exactly one turn item while a
	// turn may start and nothing while it may not (clanker_cadence_lane.go).
	// A role whose queue effect is `produces` and whose lane would otherwise
	// be none (strategist, redteam) resolves here, and so does dedupe, whose
	// table row names this lane: its turns are the only
	// work it has, and the lane, claim, presence and scaling surfaces are
	// the ones every other role already uses.
	clankerLaneCadence clankerLaneKind = "cadence"
	// clankerLaneNone means the role has no separable work stream a Clanker
	// can be handed. Items are never offered for it and the refusal names
	// Reason.
	clankerLaneNone clankerLaneKind = "none"
)

// clankerLane is one role's resolved work source.
type clankerLane struct {
	Kind clankerLaneKind `json:"lane"`
	// Source is the human-readable work source ("the ranked review queue").
	Source string `json:"source,omitempty"`
	// Reason explains a none lane. Empty for a real lane.
	Reason string `json:"reason,omitempty"`
}

// clankerRoleLaneTable is the data table of role -> work stream. It covers
// every role the repository ships: the ACMM packs and the known-agent metadata
// in config/defaults.go. A configured role that is not named here is resolved
// by the same rules below (lane filters, else none), so the mapping is
// exhaustive over the live config, not merely over this list.
var clankerRoleLaneTable = map[string]clankerLane{
	"reviewer": {
		Kind:   clankerLaneReviewQueue,
		Source: "the ranked review queue (the same list GET /api/review/queue serves)",
	},
	"scanner": {
		Kind:   clankerLaneIssues,
		Source: "the issues the board shows in its actionable band (stage/010-actionable or stage/015-triage-needed, unclaimed and uncovered)",
	},
	"quality": {
		Kind:   clankerLaneIssues,
		Source: "actionable issues in the quality lane",
	},
	"ci-maintainer": {
		Kind:   clankerLaneCIQueue,
		Source: "open pull requests whose checks are failing or unstable, read from the same snapshot the review queue ranks",
	},
	"architect": {
		Kind:   clankerLaneIssues,
		Source: "actionable issues in the architect lane",
	},
	"outreach": {
		Kind:   clankerLaneIssues,
		Source: "actionable issues in the outreach lane",
	},
	"guide": {
		Kind:   clankerLaneIssues,
		Source: "actionable issues in the guide (documentation) lane",
	},
	"operations": {
		Kind:   clankerLaneIssues,
		Source: "actionable issues in the operations lane",
	},
	"telemetry": {
		Kind:   clankerLaneIssues,
		Source: "actionable issues in the telemetry lane",
	},
	"sec-check": {
		Kind:   clankerLaneIssues,
		Source: "actionable issues in the sec-check lane",
	},
	"experimenter": {
		Kind:   clankerLaneIssues,
		Source: "actionable issues in the experimenter lane",
	},
	// The roles below have no issue-shaped or queue-shaped stream. Each "none"
	// row ships with a reason, so the dashboard can say so instead of offering
	// a role that would sit idle; dedupe is the exception, a cadence lane.
	"supervisor": {
		Kind:   clankerLaneNone,
		Reason: "supervisor manages the fleet and is never runnable by a Clanker",
	},
	"strategist": {
		Kind:   clankerLaneNone,
		Reason: "strategist does advisory, cadence-kicked work with no separable work stream",
	},
	"dedupe": {
		// Its work is one repository-wide consolidation turn, not items, so
		// the turn is the lane's one item. Named here because the class rule
		// in resolveClankerLane covers producers only and dedupe resolves.
		Kind:   clankerLaneCadence,
		Source: cadenceLaneSource,
	},
	"redteam": {
		Kind:   clankerLaneNone,
		Reason: "redteam runs an operator-triggered drill against its own scoped repository, not queued work",
	},
	"brainstorm": {
		Kind:   clankerLaneNone,
		Reason: "brainstorm is advisory and cadence-kicked; it has no separable work stream",
	},
	"hive-doctor": {
		Kind:   clankerLaneNone,
		Reason: "hive-doctor is a diagnostic wrapper, not an agent role with queued work",
	},
}

// clankerLaneFiltersFor returns the lane filters a role matches issues by:
// its configured lane_keywords and detect_keywords.
func clankerLaneFiltersFor(agent config.AgentConfig) []string {
	out := make([]string, 0, len(agent.LaneKeywords)+len(agent.DetectKeywords))
	out = append(out, agent.LaneKeywords...)
	out = append(out, agent.DetectKeywords...)
	return out
}

// resolveClankerLane resolves one configured agent NAME (the key a Clanker
// names in its role claim) to its work lane. The adjudicator is resolved first:
// the agent named adjudicator, or a reviewer-role agent whose queue_effect is
// resolves, gets the adjudication lane (agentAdjudicates), even though its Role
// is reviewer. Otherwise the agent's own Role wins over its name when it names
// one, so a replica or an agent named after its function lands on the lane of
// that role.
//
// A role's lane comes from the table when the table names it, from its lane
// filters when it configures any, and otherwise from its lane LABEL: a
// configured role the table does not name is an issue lane reachable by issues
// labelled with its lane name. The table decides which work exists for the
// shipped roles and which roles have none; it never silently refuses a
// configured role's label-routed work.
func resolveClankerLane(cfg *config.Config, role string) clankerLane {
	role = normalizeAgentRole(role)
	if role == "" {
		return clankerLane{Kind: clankerLaneNone, Reason: "a Clanker-run hive agent must name a role"}
	}
	if role == config.ClankerRoleSupervisor {
		return clankerRoleLaneTable[config.ClankerRoleSupervisor]
	}
	if cfg == nil {
		return clankerLane{Kind: clankerLaneNone, Reason: "hive configuration unavailable: no work source can be resolved"}
	}
	agent, ok := cfg.Agents[role]
	if !ok {
		return clankerLane{Kind: clankerLaneNone, Reason: "agent role " + role + " is not configured on this hive, so it has no work lane"}
	}
	if !agent.Enabled {
		return clankerLane{Kind: clankerLaneNone, Reason: "agent role " + role + " is disabled on this hive, so its lane offers nothing"}
	}
	// The adjudicator is asked before the role table: its Role is the
	// scheduler's reviewer role, which the table maps to the review queue,
	// but its work is the escalated pull requests, not reviews
	// (clanker_adjudication_lane.go).
	if agentAdjudicates(cfg, role, agent) {
		return clankerLane{Kind: clankerLaneAdjudication, Source: adjudicationLaneSource}
	}
	canonical := normalizeAgentRole(agent.Role)
	if canonical == "" {
		canonical = role
	}
	spec, named := clankerRoleLaneTable[canonical]
	switch {
	case named && spec.Kind == clankerLaneReviewQueue:
		return spec
	case named && spec.Kind == clankerLaneNone:
		// A producer the table marks "none" has one separable unit of work
		// after all: a turn, when the governor's cadence for the role says
		// one is due. Its lane is the cadence lane
		// (hivecommons/hive#26319 step 5), so the role is served by the same
		// role-work listing, claim protocol, presence call and scaling
		// signal as every other role instead of a scheduler-only entry
		// point. A role of any other class (brainstorm is unclassified,
		// supervisor never runs) keeps its none lane: its
		// turns are not governor-paced Clanker work, so there is no due-turn
		// item for a cadence lane to serve.
		if cfg.AgentQueueEffect(role) == config.QueueEffectProduces {
			return clankerLane{Kind: clankerLaneCadence, Source: cadenceLaneSource}
		}
		return spec
	case len(trimNonEmpty(clankerLaneFiltersFor(agent))) > 0:
		if named {
			return spec
		}
		return clankerLane{
			Kind:   clankerLaneIssues,
			Source: "actionable issues matching the " + canonical + " lane filters",
		}
	default:
		if named {
			// The table's row decides. An issue lane is supported even before
			// an operator adds lane_keywords, because an issue labelled with
			// the lane still routes to it; a cadence lane needs no filters.
			return spec
		}
		// A configured role the table does not name is NOT refused here: an
		// issue labelled with its lane name still routes to it, which is the
		// historical behaviour. The table is authoritative only about the
		// roles it marks "none" (a role with no separable work stream); it is
		// not a second gate over configured work.
		return clankerLane{
			Kind:   clankerLaneIssues,
			Source: "actionable issues labelled with the " + canonical + " lane (no lane_keywords or detect_keywords configured)",
		}
	}
}

// issueMatchesAgentRole reports whether an actionable issue belongs to role's
// lane. It replaces the old scanner wildcard: a role only matches work by its
// own lane's filters.
//
//   - A none role matches no issue: it has no work stream at all.
//   - A ci_queue role matches no issue either: its work is pull requests,
//     served by GET /api/contribute/role-work, never by the issue selector.
//   - The scanner role matches by the BOARD's actionable band, not by
//     keywords: every issue the Activity Monitor shows at stage/010-actionable
//     (or 015, from which the scanner claims exactly as from 010) and that is
//     neither held nor claimed is scanner work — that is what the board's 010
//     caption says ("waiting for the scanner to pick it up"), and a keyword
//     match over titles is not (scanner_lane_eligibility.go). The classifier's
//     lane field does not fence the scanner out of an actionable issue: the
//     board shows no agent lane for issues, only the stage band.
//   - Every other role: an issue whose lane field names a DIFFERENT role is
//     not this role's work, even when a keyword happens to overlap.
//   - An issue whose lane field names this role matches.
//   - Otherwise the role's lane_keywords and detect_keywords match the title
//     and labels, case-insensitively, falling back to the role's own name when
//     it configures no keywords (historical behaviour, preserved for reviewer).
//
// The old `role == "scanner"` early return is gone: a scanner with a disabled
// lane, or an issue outside the scanner lane's filters, is no longer offered to
// it. That is the wildcard fix.
//
// issue is one actionable-issue map from the status snapshot (the shape
// forEachActionableIssue hands its callback); repoFull is the snapshot's
// canonical owner/name spelling, which the scanner band's stage-record lookup
// keys on.
func (h *ContributeWSHub) issueMatchesAgentRole(role, repoFull string, issue map[string]any) bool {
	role = normalizeAgentRole(role)
	if role == "" {
		// No role is a plain contributor: the caller never filters by lane.
		return true
	}
	var cfg *config.Config
	if h != nil && h.server != nil && h.server.deps != nil {
		cfg = h.server.deps.Config
	}
	if cfg != nil {
		// A real hive answers from the table. A legacy or unit-test hub with
		// no config keeps the historical keyword behaviour below (its role
		// name is still only a keyword, never a wildcard).
		if kind := resolveClankerLane(cfg, role).Kind; kind == clankerLaneNone || kind == clankerLaneCIQueue || kind == clankerLaneAdjudication || kind == clankerLaneCadence {
			return false
		}
	}
	var agent config.AgentConfig
	canonical := role
	if cfg != nil {
		if configured, ok := cfg.Agents[role]; ok {
			agent = configured
			if r := normalizeAgentRole(configured.Role); r != "" {
				canonical = r
			}
		}
	}
	if canonical == clankerRoleScanner {
		// The board's actionable band, not a keyword lane: measured live
		// (2026-12-20), the keyword half offered a PR-covered and an
		// unstaged issue while five stage/010-actionable issues sat
		// unlisted (scanner_lane_eligibility.go).
		return h.scannerLaneClaimable(repoFull, issue, time.Now())
	}
	title, _ := issue["title"].(string)
	lane, _ := issue["lane"].(string)
	labels := stringSliceFromAny(issue["labels"])
	lane = normalizeAgentRole(lane)
	if lane != "" {
		if lane == role || lane == canonical {
			return true
		}
		// The enumerator said this item belongs to another role's lane. Do not
		// steal it on a keyword match: that is how a wildcard lane drains the
		// queue.
		return false
	}
	keywords := trimNonEmpty(clankerLaneFiltersFor(agent))
	if len(keywords) == 0 {
		// Historical fallback, kept so a role that names no keywords still
		// matches issues that mention it (and so reviewer matching is
		// unchanged): the role's own name is the last-resort filter. It is a
		// keyword, never a wildcard.
		keywords = []string{canonical}
	}

	hay := strings.ToLower(title + " " + strings.Join(labels, " "))
	for _, kw := range keywords {
		if strings.Contains(hay, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}
