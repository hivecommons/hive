package dashboard

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Fleet work rows for the hive's own agents (hivecommons/hive#23606).
//
// The Fleet work card used to list only relay-connected contributor work, so
// a PR the hive adopted, a PR with the review swarm and a hive PR at
// stage/070-fixing never showed there. The data existed, but only on the
// operator-only /api/agents and /api/status. These rows are a sanitized
// projection of it onto the public /api/contribute/fleet snapshot: who
// (agent display name and role), which item, what it is doing, since when
// and on which backend/model. Nothing else. Prompts, kick logs, pane output,
// summaries and tokens never reach a hive row, because the projection copies
// named fields and never a whole agent record. A row does name its repo,
// number and URL, which can be a private repository, so the public endpoint
// drops rows for repos outside publicRepos() unless the caller holds a
// dashboard role (see fleetHiveViewerSeesAllRepos).
//
// Only agents holding a specific issue or PR appear. An idle agent, or one
// running a repo-wide sweep (supervisor, strategist, telemetry, ...), is not
// shown as a row and is not counted.

const (
	// FleetWhoHive and FleetWhoContributor label a Fleet work row's source.
	FleetWhoHive        = "hive"
	FleetWhoContributor = "contributor"

	// Hive row activities.
	FleetActivityFixing    = "fixing"
	FleetActivityReviewing = "reviewing"
	FleetActivityRework    = "rework"
	FleetActivityCIRepair  = "ci_repair"
)

// fleetHiveSweepRoles are the roles whose rounds sweep a whole repo or the
// hive rather than hold one item. A status-derived row is never built for
// them; a review or fix the planner dispatched to one still is, because that
// dispatch names the item.
var fleetHiveSweepRoles = map[string]bool{
	"supervisor":   true,
	"strategist":   true,
	"telemetry":    true,
	"operations":   true,
	"outreach":     true,
	"architect":    true,
	"guide":        true,
	"brainstorm":   true,
	"experimenter": true,
	"quality":      true,
	"sec-check":    true,
	"redteam":      true,
}

// fleetHiveItemActions are the audit actions that mean the agent is working
// an item it holds. Closing, merging and filing a new issue end or start
// nothing the agent keeps working on, so they do not make a row.
var fleetHiveItemActions = map[string]bool{
	"agent_pr_created":       true,
	"agent_comment_created":  true,
	"agent_issue_claimed":    true,
	"agent_label_applied":    true,
	"agent_review_requested": true,
	"agent_pr_reviewed":      true,
}

// fleetHiveDispatchState loads the review planner's dispatch state. A
// variable so tests can supply one without touching the default path.
var fleetHiveDispatchState = func() (review.DispatchState, error) {
	return review.LoadDispatchState("")
}

// fleetHiveWork builds the hive rows. status supplies the agents (only a
// working, unpaused agent can hold an item); ds supplies the planner's
// dispatched reviews and fixes; stageOf returns an item's current stage.
func fleetHiveWork(status *StatusPayload, ds review.DispatchState, stageOf func(repo string, number int) stagelabels.Stage) []FleetWorkItem {
	if status == nil {
		return nil
	}
	qualify := stageTrackerRepoQualifier(status)
	agents := make(map[string]*FrontendAgent, len(status.Agents))
	for i := range status.Agents {
		a := &status.Agents[i]
		agents[a.Name] = a
	}
	working := func(name string) *FrontendAgent {
		a := agents[name]
		if a == nil || a.Busy != "working" || a.Paused {
			return nil
		}
		return a
	}
	stage := func(repo string, number int) stagelabels.Stage {
		if stageOf == nil {
			return stagelabels.None
		}
		return stageOf(repo, number)
	}
	out := []FleetWorkItem{}
	seen := map[string]bool{}
	add := func(a *FrontendAgent, repo string, number int, activity string, started time.Time, model string) {
		repo = qualify(strings.TrimSpace(repo))
		if repo == "" || number <= 0 {
			return
		}
		key := fleetWorkKey("hive/"+a.Name, repo, number, "")
		if seen[key] {
			return
		}
		seen[key] = true
		item := FleetWorkItem{
			TaskID:     "hive:" + a.Name + ":" + repo + "#" + strconv.Itoa(number),
			Repo:       repo,
			Number:     number,
			CLIBackend: nonEmpty(a.CLI, a.GovBackend),
			Status:     "in-progress",
			URL:        "https://github.com/" + repo + "/issues/" + strconv.Itoa(number),
			Who:        FleetWhoHive,
			AgentName:  nonEmpty(a.DisplayName, a.Name),
			AgentRole:  nonEmpty(a.Role, a.BeadRole),
			Activity:   activity,
			Model:      nonEmpty(model, nonEmpty(a.Model, a.GovModel)),
		}
		if !started.IsZero() {
			item.StartedAt = started.UTC().Format(time.RFC3339)
		}
		if activity == FleetActivityRework || activity == FleetActivityCIRepair ||
			(activity == FleetActivityFixing && fleetHiveRepairStage(stage(repo, number))) {
			item.WorkKind = FleetWorkKindRework
		}
		out = append(out, item)
	}
	// Reviews the planner dispatched: the review swarm on a PR.
	for _, p := range ds.Pending {
		if a := working(p.Agent); a != nil {
			add(a, p.Repo, p.Number, FleetActivityReviewing, p.Dispatched, p.ReviewModel)
		}
	}
	// Fixes the planner dispatched after a changes-requested verdict. A fix
	// past review.DefaultPendingFixTTL, or with no or a future dispatch time,
	// is not shown: the planner keeps it until the PR closes, long after the
	// agent moved on (the same check as stage_tracker_activity.go and
	// stage_tracker_remediation.go; hivecommons/hive#25451).
	now := time.Now()
	for _, f := range ds.Fixes {
		if f.Dispatched.IsZero() || f.Dispatched.After(now) || now.Sub(f.Dispatched) > review.DefaultPendingFixTTL {
			continue
		}
		if a := working(f.Agent); a != nil {
			add(a, f.Repo, f.Number, FleetActivityRework, f.Dispatched, "")
		}
	}
	// Any other working agent whose current round acted on one item.
	for i := range status.Agents {
		a := &status.Agents[i]
		la := a.LastAction
		if working(a.Name) == nil || la == nil || !la.Current || la.Repo == "" || la.Number <= 0 {
			continue
		}
		role := normalizeAgentRole(nonEmpty(a.Role, a.BeadRole))
		if fleetHiveSweepRoles[role] || !fleetHiveItemActions[la.Action] {
			continue
		}
		started := parseFleetHiveTime(a.BusySince)
		if started.IsZero() {
			started = parseFleetHiveTime(la.At)
		}
		add(a, la.Repo, la.Number, fleetHiveActivity(role, la.Action, stage(qualify(la.Repo), la.Number)), started, "")
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		if out[i].Number != out[j].Number {
			return out[i].Number < out[j].Number
		}
		return out[i].AgentName < out[j].AgentName
	})
	return out
}

// fleetHiveActivity names what a status-derived hive row is doing.
func fleetHiveActivity(role, action string, stage stagelabels.Stage) string {
	switch {
	case action == "agent_pr_reviewed" || role == "reviewer":
		return FleetActivityReviewing
	case role == "ci-maintainer":
		return FleetActivityCIRepair
	case stage == stagelabels.Fixing:
		return FleetActivityRework
	}
	return FleetActivityFixing
}

// fleetHiveRepairStage is true for the stages where the hive is repairing a
// PR it owns or adopted, which the Reworking PRs filter selects.
func fleetHiveRepairStage(s stagelabels.Stage) bool {
	return s == stagelabels.Fixing || s == stagelabels.AdoptedByHive
}

func parseFleetHiveTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	return time.Time{}
}

// fleetHiveViewerSeesAllRepos reports whether the caller may see hive rows
// for every repository the hive works on: a dashboard role, or a hub with no
// auth configured at all (the same open posture paneTailViewer reads). Anyone
// else sees only rows for the hive's public repositories.
func (s *Server) fleetHiveViewerSeesAllRepos(r *http.Request) bool {
	switch r.Header.Get("X-Hive-Role") {
	case config.RoleOwner, config.RoleReadWrite, config.RoleRead, config.RoleMerger:
		return true
	case "":
		return s.authToken == "" && !s.directRouteAuthzEnabled()
	}
	return false
}

// fleetHivePRHeads maps "owner/repo#number" (lower case) to the PR head in
// the last enumeration snapshot. Held PRs count too: a fix can be out on one.
func fleetHivePRHeads(a *ghpkg.ActionableResult, qualify func(string) string) map[string]string {
	heads := map[string]string{}
	if a == nil {
		return heads
	}
	add := func(repo string, number int, head string) {
		if head != "" {
			heads[strings.ToLower(qualify(repo))+"#"+strconv.Itoa(number)] = head
		}
	}
	for _, h := range a.Hold.Items {
		if h.Type == "pr" {
			add(h.Repo, h.Number, h.HeadSHA)
		}
	}
	for _, pr := range a.PRs.Items {
		add(pr.Repo, pr.Number, pr.HeadSHA)
	}
	return heads
}

// fleetHiveOpenFixes drops the fixes whose PR has moved past the head the fix
// was dispatched for: the fix was pushed, so the agent is no longer working
// on it, but the planner keeps the entry until the PR closes. An unknown head
// on either side keeps the fix. It returns a new slice; fixes is not changed.
func fleetHiveOpenFixes(fixes []review.PendingFix, heads map[string]string, qualify func(string) string) []review.PendingFix {
	open := make([]review.PendingFix, 0, len(fixes))
	for _, f := range fixes {
		head := heads[strings.ToLower(qualify(f.Repo))+"#"+strconv.Itoa(f.Number)]
		if head != "" && f.HeadSHA != "" && !review.SameHeadSHA(head, f.HeadSHA) {
			continue
		}
		open = append(open, f)
	}
	return open
}

// hiveFleetWork returns the hive rows for the current status snapshot. A
// non-nil allow keeps only the rows whose repo it accepts.
func (s *Server) hiveFleetWork(allow func(string) bool) []FleetWorkItem {
	if s == nil {
		return nil
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return nil
	}
	ds, err := fleetHiveDispatchState()
	if err != nil {
		ds = review.DispatchState{}
	}
	qualify := stageTrackerRepoQualifier(status)
	ds.Fixes = fleetHiveOpenFixes(ds.Fixes, fleetHivePRHeads(s.lastActionableForPRModels(), qualify), qualify)
	store := s.stageStoreOrShared()
	stageOf := func(repo string, number int) stagelabels.Stage {
		if store == nil {
			return stagelabels.None
		}
		rec, ok := store.Get(stagelabels.Key(repo, number))
		if !ok {
			return stagelabels.None
		}
		return rec.Stage
	}
	rows := fleetHiveWork(status, ds, stageOf)
	if allow == nil {
		return rows
	}
	kept := rows[:0]
	for _, row := range rows {
		if allow(row.Repo) {
			kept = append(kept, row)
		}
	}
	return kept
}
