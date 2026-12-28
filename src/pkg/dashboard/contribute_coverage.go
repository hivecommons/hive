package dashboard

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

// clankerDoctorRole is the role name a Clanker runs to appear as a hive
// doctor (hivecommons/hive#24939). The section that lists doctors is
// data-driven: it renders whoever the server reports, and this is the one
// place the role name is decided.
const clankerDoctorRole = "hive-doctor"

// clankerAgentRuns lists the live Clanker-run agents. It takes h.mu.RLock to
// snapshot the connections and releases it before the live grant re-check,
// which counts runners and therefore takes the same read lock. Each entry is
// a CONNECTION (login plus role), never a role name:
// the hive's own in-process agent of that role is a different runner and must
// not inherit the label.
//
// A connection counts while its heartbeat is fresh and it holds a role. That
// is deliberately NOT the same test as the admission gate: a contributor
// relay can hold a delegatable role without ever asking for the granted-agent
// path, and it is still an agent running on someone's laptop, which is what
// the operator asked to see (a hired grant with nothing connected stays
// invisible, because liveness is required either way). Admission only decides
// whether the live grant is re-checked: an admitted connection is dropped as
// soon as the role or grant behind it is revoked, so revocation still stops
// the row on the next build rather than at the relay's next reconnect.
// Admitted distinguishes the two on the row itself.
func (h *ContributeWSHub) clankerAgentRuns(now time.Time) []FrontendClankerAgent {
	roles, _ := h.clankerRosterRuns(now)
	return roles
}

// clankerRosterRuns is clankerAgentRuns plus the task-driven rows
// (ClankerTaskAgents), both collected in the same pass over the connections
// under one acquisition of the hub lock. A connection can change its role
// while it is connected; read in two passes it could be listed under its
// role and as task-driven in one answer, or in neither.
func (h *ContributeWSHub) clankerRosterRuns(now time.Time) (roleRows, taskRows []FrontendClankerAgent) {
	type run struct {
		conn                              *ContributorConnection
		connID                            string
		login, role, since, contributorID string
		items                             []FrontendClankerAgentItem
		admitted                          bool
		lastSeen                          time.Time
		modelPending                      bool
	}
	var runs []run
	var taskRuns []clankerTaskRun
	h.mu.RLock()
	for id, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		// A connection with no role is a task-driven session, never a role
		// row: its row is built by the task list's own rule.
		if taskRow, listed := clankerTaskRowLocked(c, now); listed {
			c.mu.Unlock()
			taskRuns = append(taskRuns, clankerTaskRun{connID: id, row: taskRow})
			continue
		}
		role := normalizeAgentRole(c.role)
		fresh := now.Sub(c.lastPong) <= wsHeartbeatTimeout
		login := ""
		contributorID := ""
		if c.profile != nil {
			login = strings.TrimSpace(c.profile.GitHubUsername)
			contributorID = strings.TrimSpace(c.profile.ContributorID)
		}
		since := ""
		if !c.connectedAt.IsZero() {
			since = c.connectedAt.UTC().Format(time.RFC3339)
		}
		clanker := c.clankerAgent
		// RevalidateClankerAgents clears clankerAgent on a revoked Clanker and
		// leaves the socket registered until cleanup. clankerAgentAdmitted
		// survives that, so a demoted connection is a revoked Clanker, never an
		// ordinary relay role holder, and must not be listed as one.
		demoted := c.clankerAgentAdmitted && !c.clankerAgent
		items := relayClankerItemsLocked(c)
		lastSeen := c.lastPong
		// Admitted without a model: the hub withholds all work until the
		// relay reports an accepted one, so the socket is up but the runner
		// is not yet taking anything.
		modelPending := !c.modelPendingSince.IsZero()
		c.mu.Unlock()
		if role == "" || !fresh || login == "" || demoted {
			continue
		}
		runs = append(runs, run{
			conn: c, connID: id, login: login, role: role, since: since,
			contributorID: contributorID, items: items, admitted: clanker,
			lastSeen: lastSeen, modelPending: modelPending,
		})
	}
	h.mu.RUnlock()

	// The live grant re-check runs with the lock released: admission counts
	// the live runners, which takes the same read lock. It is a no-op for a
	// connection that never took the granted-agent path.
	type servedRun struct {
		connID string
		row    FrontendClankerAgent
	}
	var served []servedRun
	for _, r := range runs {
		if ok, _ := h.clankerAgentStillAllowed(r.conn); !ok {
			continue
		}
		row := FrontendClankerAgent{
			Login:         r.login,
			Role:          r.role,
			Since:         r.since,
			ContributorID: r.contributorID,
			Admitted:      r.admitted,
			Transport:     ClankerTransportRelay,
			Items:         r.items,
			LastSeen:      clankerRosterTime(r.lastSeen),
			State:         clankerRelayRowState(r.items, r.modelPending),
		}
		// An ordinary relay role claim is admitted once at auth time and
		// never re-checked, so a role the config has since stopped
		// permitting (removed from the delegatable list, agent disabled,
		// tier floor raised, operator grant removed) keeps its socket and
		// its row. The hub would refuse the claim today, so the row says
		// so: NotAuthorized plus the refusal the hub would give, verbatim.
		// The check is the ORDINARY path's own gate (clankerAgent false),
		// read with no locks held, like the Clanker re-check above it.
		if !r.admitted {
			if ok, reason := h.roleClaimAllowedForRunner(r.conn, r.role, false); !ok {
				row.NotAuthorized = true
				row.AuthorizationReason = reason
			}
		}
		served = append(served, servedRun{connID: r.connID, row: row})
	}
	// Deterministic order, including between two connections of the same
	// person and role: the ordinal below must not shuffle between polls.
	sort.Slice(served, func(i, j int) bool {
		a, b := served[i].row, served[j].row
		if a.Role != b.Role {
			return a.Role < b.Role
		}
		if a.Login != b.Login {
			return a.Login < b.Login
		}
		if a.Since != b.Since {
			return a.Since < b.Since
		}
		if a.ContributorID != b.ContributorID {
			return a.ContributorID < b.ContributorID
		}
		return served[i].connID < served[j].connID
	})
	out := make([]FrontendClankerAgent, 0, len(served))
	ordinals := make(map[string]int, len(served))
	for _, s := range served {
		// Ordinal per (role, login): exactly the pairs the sidebar collapses
		// into one aggregate row. The order above is deterministic, but the
		// ordinal is recomputed on every poll, so it renumbers when an earlier
		// sibling disconnects; treat the id as a display label, not identity.
		group := s.row.Role + "\x00" + s.row.Login
		ordinals[group]++
		s.row.InstanceID = clankerInstanceID(s.row.ContributorID, s.row.Login, ordinals[group])
		out = append(out, s.row)
	}
	return out, clankerTaskRowsOrdered(taskRuns)
}

// clankerInstanceID is a human-distinguishable label for one instance (not a
// durable identity: the ordinal renumbers when a sibling leaves): the
// contributor id plus a one-based ordinal within its
// (role, login) group. The login is the fallback when the profile carries no
// contributor id.
func clankerInstanceID(contributorID, login string, ordinal int) string {
	base := strings.TrimSpace(contributorID)
	if base == "" {
		base = strings.TrimSpace(login)
	}
	return base + "-" + strconv.Itoa(ordinal)
}

// relayClankerItemsLocked renders the work a live connection holds right now.
// The caller holds c.mu. The primary task and every in-flight fix-pr task are
// included, because a Clanker fans out to subagents, de-duplicated by target
// so the same repo#number cannot appear twice. Completed tasks are not stored
// on the connection, so there is no history to filter out. The item list is
// display only: the assignment itself stays in currentTask / fixTasks, and
// nothing reads this copy back as a claim.
func relayClankerItemsLocked(c *ContributorConnection) []FrontendClankerAgentItem {
	if c == nil {
		return nil
	}
	var items []FrontendClankerAgentItem
	seen := make(map[string]bool, 1+len(c.fixTasks))
	add := func(t *WSTaskAssign, fallbackKind string, since time.Time) {
		if t == nil || strings.TrimSpace(t.Repo) == "" {
			return
		}
		key := clankerActiveItemKey(t)
		if seen[key] {
			return
		}
		seen[key] = true
		item := frontendClankerItem(t, fallbackKind)
		item.Since = clankerRosterTime(since)
		item.Source = clankerItemSourceDispatch
		items = append(items, item)
	}
	// Fix tasks first: when the primary task and a fix task share a target
	// (a review or eval assignment on the same PR the relay is also fixing),
	// the fix-pr row must win the per-target dedupe. The roster is the board
	// chip's input, and a primary-task row there would report the runner as
	// anything-but-the-fixer — the same first-match masking the holder
	// lookup guards against (stageTrackerRunHolderFor).
	for id, t := range c.fixTasks {
		add(t, "fix-pr", c.fixTasksAt[id])
	}
	// The primary task's start is its assignment on this socket, or the
	// original assignment a resumed task carried over, or when the hub first
	// issued it: the same order the run log anchors a duration on.
	primarySince := c.taskAssignedAt
	if primarySince.IsZero() {
		primarySince = c.resumedAssignedAt
	}
	if primarySince.IsZero() {
		primarySince = c.taskIssuedAt
	}
	add(c.currentTask, "task", primarySince)
	sort.Slice(items, func(i, j int) bool {
		if items[i].Repo != items[j].Repo {
			return items[i].Repo < items[j].Repo
		}
		if items[i].Number != items[j].Number {
			return items[i].Number < items[j].Number
		}
		return items[i].TaskID < items[j].TaskID
	})
	return items
}

// clankerActiveItemKey identifies one work target: the repo and number when
// the task names a target, else the task id.
func clankerActiveItemKey(t *WSTaskAssign) string {
	if t.Repo != "" && t.Number > 0 {
		return strings.ToLower(t.Repo) + "#" + strconv.Itoa(t.Number)
	}
	return "task:" + t.TaskID
}

// clankerFallbackItemURL builds a link for a held task that carries no URL
// (a resumed task is rebuilt with ForgeURL set and URL empty). It follows the
// task's own forge: GitHub (the default) links to github.com, GitLab, Gitea
// and Forgejo link under the task's ForgeURL with each forge's path shape.
// A non-GitHub task with no ForgeURL gets no link rather than a fabricated
// github.com one, and the sidebar renders the item as plain text.
func clankerFallbackItemURL(t *WSTaskAssign, isPR bool) string {
	if t == nil || t.Repo == "" || t.Number <= 0 {
		return ""
	}
	num := strconv.Itoa(t.Number)
	forge := strings.ToLower(strings.TrimSpace(t.Forge))
	switch forge {
	case "", config.ForgeGitHub:
		segment := "issues"
		if isPR {
			segment = "pull"
		}
		return "https://github.com/" + t.Repo + "/" + segment + "/" + num
	case config.ForgeGitLab, config.ForgeGitea, config.ForgeForgejo:
		base := strings.TrimRight(strings.TrimSpace(t.ForgeURL), "/")
		if !strings.HasPrefix(strings.ToLower(base), "http://") && !strings.HasPrefix(strings.ToLower(base), "https://") {
			return ""
		}
		switch {
		case forge == config.ForgeGitLab && isPR:
			return base + "/" + t.Repo + "/-/merge_requests/" + num
		case forge == config.ForgeGitLab:
			return base + "/" + t.Repo + "/-/issues/" + num
		case isPR:
			return base + "/" + t.Repo + "/pulls/" + num
		default:
			return base + "/" + t.Repo + "/issues/" + num
		}
	}
	return ""
}

// frontendClankerItem copies the operator-visible fields of a held task. The
// projection is field-by-field so a token, prompt or other task plumbing can
// never ride along.
func frontendClankerItem(t *WSTaskAssign, fallbackKind string) FrontendClankerAgentItem {
	kind := strings.TrimSpace(t.Kind)
	if kind == "" {
		kind = fallbackKind
	}
	url := strings.TrimSpace(t.URL)
	if url == "" {
		url = clankerFallbackItemURL(t, kind == taskKindFixPR || kind == "pr")
	}
	// The state word is the runner's work, not its transport: a fix-pr task
	// is remediation, and the board's PR-in-progress chevron calls the same
	// pickup "Remediating". Keeping the two words equal is what lets an
	// operator match a board chip to a row in the left menu.
	state := "working"
	if kind == taskKindFixPR {
		state = codeStateRemediating
	}
	return FrontendClankerAgentItem{
		Repo: t.Repo, Number: t.Number, Kind: kind, State: state,
		Title: t.Title, URL: url, TaskID: t.TaskID,
	}
}

// ClankerAgents reports the live Clanker-run agents, keyed by connection, PLUS
// the heartbeat-only external workers the dashboard cannot otherwise see. Both
// are display rows; only the relay rows come from real connections.
//
// The separation is deliberate and load-bearing: externalWorkerAgents reads a
// TTL store, never the connections map, so an external row can never hold a
// lane claim, satisfy contributor-first coverage, keep a task alive, count
// toward max_runners, or make liveness true. Transport names which is which.
func (h *ContributeWSHub) ClankerAgents(now time.Time) []FrontendClankerAgent {
	out, _ := h.ClankerAgentsAndTasks(now)
	return out
}

// ClankerAgentsAndTasks is ClankerAgents plus the task-driven sessions
// (ClankerTaskAgents), read from the connections in one pass under one
// acquisition of the hub lock (clankerRosterRuns).
func (h *ContributeWSHub) ClankerAgentsAndTasks(now time.Time) (agents, taskAgents []FrontendClankerAgent) {
	if h == nil {
		return nil, nil
	}
	out, tasks := h.clankerRosterRuns(now)
	if h.server != nil {
		out = append(out, h.server.externalWorkerAgents(now)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return out[i].Role < out[j].Role
		}
		if !strings.EqualFold(out[i].Login, out[j].Login) {
			return strings.ToLower(out[i].Login) < strings.ToLower(out[j].Login)
		}
		// Relay rows first, then external rows, so a person's real connection
		// is never pushed below a heartbeat.
		if out[i].Transport != out[j].Transport {
			return out[i].Transport == "relay"
		}
		return out[i].Instance < out[j].Instance
	})
	// Drain mode holds producer Clankers too; every reader of these rows
	// (status poll, SSE frames) sees the same mark (hivecommons/hive#26131).
	stampClankerProducerDrain(out, h.producerDrainConfig(), now)
	// The governor's cadence for each row's role (hivecommons/hive#26195).
	h.roleCadenceServer().stampClankerRoleCadence(out, now)
	return out, tasks
}

// ClankerDoctors reports the hive doctors currently connected: live
// Clanker-run agents whose role is clankerDoctorRole. Each entry names the
// authenticated person, so one person can be both an ordinary agent's runner
// and a doctor without either row impersonating the other.
func (h *ContributeWSHub) ClankerDoctors(now time.Time) []FrontendDoctor {
	if h == nil {
		return nil
	}
	runs := h.clankerAgentRuns(now)
	out := make([]FrontendDoctor, 0, len(runs))
	for _, run := range runs {
		// A doctor's authority is the owner's per-contributor grant, not a role
		// claim. clankerAgentRuns intentionally lists ordinary role
		// holders for All agents, so the admission rule that keeps a non-doctor
		// out of THIS list belongs here, not there.
		if run.Role != clankerDoctorRole || !run.Admitted {
			continue
		}
		out = append(out, FrontendDoctor{Login: run.Login, Role: run.Role, Since: run.Since})
	}
	return out
}

// RoleCoverage reports which connected contributor relays are acting as which
// agent role right now, keyed by role, for the governor's contributor-first
// gate (`agents.<name>.contributor_first`; see pkg/governor/contributor_first.go).
//
// A relay counts as covering a role when ALL of these hold:
//
//   - its EFFECTIVE role is that role — the owner's "Acting as" assignment
//     after it has overridden whatever the relay requested, which is what
//     c.role already holds once the hub admitted the claim;
//   - its heartbeat is fresh, by the same wsHeartbeatTimeout rule
//     FleetSnapshot uses to mark a relay stale, so a relay whose socket died
//     silently cannot keep the resident agent idle;
//   - it is signed in as a contributor with a GitHub login;
//   - the operator has not suspended contributions (hub.contribute_suspended).
//     The suspend switch refuses work to every relay while their sockets stay
//     up, so a connected relay is then covering nothing; reporting it as
//     coverage would turn "pause contributors" into "pause the lane";
//   - it has not declared standby (standby_declare, accepted or not). A
//     standby relay stays connected but never asks for ordinary work; it only
//     takes what an owner dispatches to it by hand, so it drains nothing;
//   - it has not reported a quota hold (quota_hold, capability
//     quota_hold_v1). A relay whose quota guard is holding withholds `ready`
//     and declines pushed work, so it is connected and covering nothing.
//     Observed on 2026-11-08: a relay held at 15% of its weekly window kept
//     the scanner lane "covered" while nobody worked it. A relay too old to
//     send quota_hold is still counted, as before;
//   - it has not reported an expired login (login_hold, capability
//     login_hold_v1): the CLI refuses every prompt until someone signs in, so
//     the relay is connected and covering nothing. A relay too old to send
//     login_hold is still counted, as before;
//   - it has not reported that it is busy on another hive (busy_elsewhere,
//     capability busy_elsewhere_v1) while holding no task from this one. A
//     relay subscribed to several hives works one task at a time; while that
//     task belongs to another hive it heartbeats and keeps its role here but
//     asks this hub for nothing. Observed on 2026-11-09: a relay set "Acting
//     as: scanner" on one hive spent the next seven minutes on another hive's
//     tasks and sent the first hive no ready. Its next ready here clears the
//     report (see busyElsewhereLocked). A relay too old to send busy_elsewhere
//     is still counted, as before;
//   - it is not in a failure-streak pause: a relay whose runtime keeps dying
//     is connected but is not doing the lane's work;
//   - the hub is not holding it for an exhausted provider quota
//     (contribute_quota_hold.go): task selection hands it nothing until the
//     quota is back, whether or not the relay reported a quota hold itself;
//   - its identity has not used up its hourly or daily task allowance
//     (hub.tier_limits max_per_hour / max_per_day for its trust tier; a
//     Clanker-run agent is sized by its grant and has no such allowance, see
//     tierMeterKey). Task
//     selection refuses such a relay with hourly_limit / daily_limit until the
//     window rolls, so it takes nothing in the meantime. The check is
//     tierRateLimitReached, the same function selection refuses with, so the
//     two can never disagree about which limits apply or how they are counted;
//   - its profile is not revoked and its trust tier is not in
//     hub.disabled_tiers. The check is tierAccessGateReason, the rule a resume
//     is refused with and whose disabled-tier half (tierDisabled) refuses a
//     fresh assignment, so a relay the hub will not hand work to is never
//     reported as working the lane;
//   - it has not been answered no_matching_work (or repo_unmintable, its
//     re-scan form, or queue_empty, its empty-queue form, or
//     agent_role_no_work_lane, its no-lane form) continuously for coverageNoWorkWindow while holding no
//     task. Such a relay is connected but working nothing: the queue has
//     nothing it may take — or, for agent_role_no_work_lane, the hub will
//     never hand the relay anything, because its role produces work on its
//     own cadence and has no work lane (#26207), so a contributor_first
//     lane it keeps "covering" would withhold the resident agent's kicks
//     for as long as it stays connected. Observed on 2026-11-08: a relay
//     covered the scanner lane while
//     every ready it sent was answered no_matching_work. One empty answer
//     between two tasks does not drop it (see coverageNoWorkWindow). A relay
//     held out of every queued repository by a push hold
//     (contribute_repo_push_hold.go) is answered no_matching_work too, so
//     this rule drops it the same way.
//
// A relay that is busy on a task still counts — it is draining the lane,
// which is the point. That includes a relay working only a fix-pr task, and a
// relay whose last answer was no_matching_work but which has been handed work
// since. Standby, quota hold, a used-up allowance and a closed tier do not
// wait for the task to end: each means the relay will not take the lane's NEXT
// item, which is what the governor is deciding whether to withhold. (Holding
// max_concurrent tasks is different: that relay is busy, and counts. So is a
// relay busy on another hive that this hub has also handed a task or a fix-pr
// task: it is working this lane too.) Whether
// the relay is ALLOWED the role (trust tier, grants, the delegatable list) was
// settled when the hub set c.role. The one exception is a Clanker-run
// connection: its grant is re-derived here, so a revoked Clanker stops covering
// a lane on the next coverage sample instead of waiting for its heartbeat.
func (h *ContributeWSHub) RoleCoverage(now time.Time) map[string]governor.ContributorCoverage {
	if h == nil || h.contributionsSuspended() {
		return nil
	}
	type candidate struct {
		role, login, identity, account, tier string
		conn                                 *ContributorConnection
		clanker                              bool
	}
	var candidates []candidate
	h.mu.RLock()
	for _, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		role := normalizeAgentRole(c.role)
		fresh := now.Sub(c.lastPong) <= wsHeartbeatTimeout
		login, tier := "", ""
		if c.profile != nil {
			login = strings.TrimSpace(c.profile.GitHubUsername)
			tier = c.profile.TrustTier
		}
		notTakingWork := c.standbyDeclared || len(c.standby) > 0 || c.quotaHeld || c.loginHeld || c.busyElsewhereLocked()
		queueEmpty := c.noWorkForWindowLocked(now)
		// clankerAgent is cleared by a dashboard revoke before the connection is
		// cleaned up; clankerAgentAdmitted survives that so this loop still
		// applies the Clanker admission instead of treating the demoted
		// connection as an ordinary relay (which the flag-only check would).
		admittedClanker := c.clankerAgent || c.clankerAgentAdmitted
		// The key the rate allowance is counted under: empty for a
		// Clanker-run agent, which hub.tier_limits do not meter
		// (tierMeterKey), exactly as selection reads it.
		meterKey := tierMeterKeyLocked(c)
		c.mu.Unlock()
		if role == "" || !fresh || login == "" || notTakingWork || queueEmpty {
			continue
		}
		candidates = append(candidates, candidate{role: role, login: login, identity: identityOf(c), account: meterKey, tier: tier, conn: c, clanker: admittedClanker})
	}
	h.mu.RUnlock()

	// A Clanker-run connection must still hold the grant that admitted it.
	// The heartbeat re-check usually closes it first; this keeps a coverage
	// report sampled in that window from counting a revoked Clanker. The check
	// runs after the lock is released because admission counts the live
	// runners and takes the same read lock.
	if len(candidates) > 0 {
		kept := candidates[:0]
		for _, cand := range candidates {
			if cand.clanker {
				if ok, _ := h.roleClaimAllowedForRunner(cand.conn, cand.role, true); !ok {
					continue
				}
			}
			kept = append(kept, cand)
		}
		candidates = kept
	}

	// The failure-streak ledger, the quota holds and the assignment-rate
	// windows each have their own lock (failureStreakMu, quotaHoldMu, rateMu);
	// they are consulted here with h.mu released. (The hold mutexes are
	// leaves, taken with nothing else held or wanted, so standby dispatch
	// may take them under h.mu.RLock; nothing takes h.mu while holding one.)
	// The rate check is a scan of at most a day of assignment stamps for one
	// identity, once per candidate per governor evaluation, and never takes
	// selectMu. The tier gate reads only the config, from the tier copied out
	// under c.mu above.
	byRole := make(map[string]map[string]struct{})
	for _, cand := range candidates {
		if h.tierAccessGateReason(cand.tier) != "" {
			continue
		}
		if paused, _, _ := h.contributorFailureStreakActive(cand.identity, now); paused {
			continue
		}
		if _, held := h.contributorQuotaHoldActive(cand.identity, now); held {
			continue
		}
		if h.tierRateLimitReached(cand.account, cand.tier, now).Reason != "" {
			continue
		}
		if byRole[cand.role] == nil {
			byRole[cand.role] = make(map[string]struct{})
		}
		byRole[cand.role][cand.login] = struct{}{}
	}
	if len(byRole) == 0 {
		return nil
	}
	out := make(map[string]governor.ContributorCoverage, len(byRole))
	for role, logins := range byRole {
		list := make([]string, 0, len(logins))
		for login := range logins {
			list = append(list, login)
		}
		sort.Strings(list)
		out[role] = governor.ContributorCoverage{Contributors: list}
	}
	return out
}

// coverageNoWorkWindow is how long a relay holding no task must have been
// answered nothing but no_matching_work / repo_unmintable /
// agent_role_no_work_lane before RoleCoverage stops counting it.
//
// Two minutes, measured from the FIRST answer of the run. An idle relay asks
// again 30 s after each task_unavailable (TASK_UNAVAILABLE_RETRY_MS in
// bin/contributor-relay.js), so that is five empty answers in a row: one
// empty answer between two tasks, with work arriving on the next ask, never
// reaches it. It is a time, not an answer count, so a relay that asks less
// often (or stops asking) is judged on how long it has been idle, not on how
// many times it happened to ask. It does not need to be longer to stop the
// resident agent flapping: RoleCoverage is sampled once per governor
// evaluation (governor.eval_interval_s, 300 s by default, sooner on webhook
// triggers), and a role that drops out of the report is still withheld for
// contributor_first_grace (10 min by default) before the resident agent is
// kicked, so a relay that finds work again inside the grace keeps the lane.
const coverageNoWorkWindow = 2 * time.Minute

// idleRunKey folds the task_unavailable reasons that mean "nothing in the queue
// for this relay" into one run: the re-scan wrapper in selectTask renames
// no_matching_work to repo_unmintable when it dropped an unmintable repo on the
// way, so the two can alternate on consecutive readies with nothing changing.
// queue_empty (#19093) is no_matching_work split out for a queue with no
// actionable item at all; it is the same "no work for you" answer, so it
// continues the run too. agent_role_no_work_lane (#26207) is the same answer
// made permanent: a producer role with no work lane (or any role the lane table
// gives no work) is told "nothing due" on every ready for as long as it stays
// connected, so it continues the run and drops cover after the window like the
// others — before #26207 such a relay was eventually answered no_matching_work
// (or handed fix work), and a relay that can never be handed anything must not
// keep a contributor_first lane covered while the resident agent waits.
func idleRunKey(reason string) string {
	switch reason {
	case taskUnavailableRepoUnmintable, taskUnavailableQueueEmpty, taskUnavailableRoleNoLane:
		return taskUnavailableNoMatchingWork
	}
	return reason
}

// noteIdleReasonLocked records reason as the task_unavailable answer just sent
// to c, starting a new run unless it continues the current one. The caller
// holds c.mu.
func (c *ContributorConnection) noteIdleReasonLocked(reason string, now time.Time) {
	if c.lastIdleReasonSince.IsZero() || idleRunKey(reason) != idleRunKey(c.lastIdleReason) {
		c.lastIdleReasonSince = now
	}
	c.lastIdleReason = reason
}

// clearIdleReasonLocked ends the idle run: c has been handed work. The caller
// holds c.mu.
func (c *ContributorConnection) clearIdleReasonLocked() {
	c.lastIdleReason = ""
	c.lastIdleReasonSince = time.Time{}
}

// noWorkForWindowLocked reports whether c holds no task (primary or fix-pr)
// and has been answered no_matching_work / repo_unmintable /
// agent_role_no_work_lane continuously for at least coverageNoWorkWindow at
// now. The caller holds c.mu.
func (c *ContributorConnection) noWorkForWindowLocked(now time.Time) bool {
	if c.currentTask != nil || len(c.fixTasks) > 0 {
		return false
	}
	if c.lastIdleReasonSince.IsZero() || idleRunKey(c.lastIdleReason) != taskUnavailableNoMatchingWork {
		return false
	}
	return now.Sub(c.lastIdleReasonSince) >= coverageNoWorkWindow
}

// busyElsewhereLocked reports whether c has said it is working another hive's
// task (busy_elsewhere) and this hub has handed it no task of its own, primary
// or fix-pr. The caller holds c.mu.
//
// There is no wall-clock expiry. The flag is per connection, so a socket close
// or a relay restart drops it with the connection; the relay clears it when the
// other task ends, and the relay's next ready here clears it too (handleReady).
// A timeout would only re-count a relay that is still busy on a long task —
// the bug this check exists to stop — while a flag left set by mistake errs
// the safe way: the resident agent works the lane, as it would without
// contributor_first.
func (c *ContributorConnection) busyElsewhereLocked() bool {
	return c.busyElsewhere && c.currentTask == nil && len(c.fixTasks) == 0
}

// contributionsSuspended mirrors the task-selection gate in
// contribute_select.go: with hub.contribute_suspended set, no relay is handed
// work, whatever role it holds.
func (h *ContributeWSHub) contributionsSuspended() bool {
	return h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil &&
		h.server.deps.Config.HubView().ContributeSuspended
}

// ContributorRoleCoverage is the eval cycle's entry point to RoleCoverage. It
// is nil-safe on both the server and the hub: a hive without the contribute
// hub reports no coverage, and the governor treats nil as "nobody is covering
// anything".
func (s *Server) ContributorRoleCoverage(now time.Time) map[string]governor.ContributorCoverage {
	if s == nil || s.contributeHub == nil {
		return nil
	}
	return s.contributeHub.RoleCoverage(now)
}

// frontendLaneCoverage renders the governor's covered-lane map for the status
// payload, timestamps as RFC 3339 strings like the other FrontendGovernor
// times.
func frontendLaneCoverage(in map[string]governor.LaneCoverage) map[string]FrontendLaneCoverage {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]FrontendLaneCoverage, len(in))
	for lane, cov := range in {
		fc := FrontendLaneCoverage{Contributors: append([]string(nil), cov.Contributors...)}
		if !cov.Since.IsZero() {
			fc.Since = cov.Since.UTC().Format(time.RFC3339)
		}
		if !cov.LastSeen.IsZero() {
			fc.LastSeen = cov.LastSeen.UTC().Format(time.RFC3339)
		}
		if !cov.GraceUntil.IsZero() {
			fc.GraceUntil = cov.GraceUntil.UTC().Format(time.RFC3339)
		}
		out[lane] = fc
	}
	return out
}
