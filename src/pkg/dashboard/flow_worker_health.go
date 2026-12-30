package dashboard

// FLOW WORKER HEALTH (hivecommons/hive#28746, part of the Flow panel
// #28692).
//
// By hand, an operator's round checks that reviewers and producers are
// running, that none were evicted or ran out of disk, and that CI runners
// are free. The hive knows part of that itself: which workers are connected
// and their roles (the agents menu's roster), and how deep the CI queue is
// per repository (governor.ci_pressure). What it cannot know — how many
// workers there should be, evictions, disk pressure on the workers'
// machines — belongs to the cluster they run in, and the hive does not reach
// into one. The worker autoscaler already talks to the hive, so it reports
// that half: per role, wanted, ready, and the evictions of the last hour
// with their reason.
//
// GET /api/flow-worker-health assembles the one line the Flow panel's
// Details shows:
//
//	Workers: 6 reviewers, 3 producers. CI queue: 12 waiting, oldest 14 min.
//
// With a fleet report the workers half reads "6 of 8 reviewers, 2 evicted
// for disk" for the roles the report covers. A hive without a report shows
// the counts it knows and says nothing about what it cannot know. The CI
// queue half comes from GitHub today; where the forge adapter reports no
// queue, that half is left out rather than shown as an error or a 0.
//
// When a role has waiting work and no worker, the sentence that names that
// stage says so — "Review is the limit: 21 changes wait and no reviewer is
// running." — and never adds a second sentence: the payload carries at most
// one (Limit), picked from the role with the most work waiting.
//
// POST /api/contribute/worker-fleet-report is the autoscaler's half:
//
//	{"roles":[{"role":"reviewer","wanted":8,"ready":6,
//	           "evictions":[{"count":2,"reason":"disk"}]}],
//	 "ttl_s":600}
//
// It is DISPLAY ONLY, exactly like worker presence: it feeds a health line,
// grants nothing, and is never read as liveness, a claim or a relay. Each
// reported role passes the gate a worker presence heartbeat for that role
// passes, plus the hive owner: the caller is the hive owner, or a verified
// contributor identity holding a Clanker grant for the role — so a report
// from somebody who may not send it is refused (403) rather than shaping
// the line. Rows the caller may report are stored; rows they may not are
// dropped and named in the response. The whole report lives under a TTL
// the caller asks for, so an autoscaler that stopped reporting is dropped
// instead of being stated as today's truth.
//
// The report store is package state, not a Server field: it is one
// display-only slot with no per-server wiring (the same shape
// ciPressureRelayLog and versionPendingChannel use), and keeping it off the
// Server monolith is what the dashboard shape admission test asks for.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const (
	// workerFleetReportDefaultTTLSec is the report lifetime when the caller
	// sends no ttl_s. The autoscaler polls every ~90 s, so ten minutes is a
	// few missed rounds before the line falls back to what the hive knows.
	workerFleetReportDefaultTTLSec = 600
	// workerFleetReportMinTTLSec / MaxTTLSec bound what a caller may ask
	// for: a short floor keeps a stopped autoscaler from being quoted, the
	// ceiling stops a caller manufacturing a long-lived report.
	workerFleetReportMinTTLSec = 60
	workerFleetReportMaxTTLSec = 3600
	// workerFleetReportMaxBodyBytes bounds the request body.
	workerFleetReportMaxBodyBytes = 1 << 14
	// workerFleetReportMaxRoles bounds the roles in one report (the fleet
	// has a handful; anything larger is a bad payload, not a fleet), and
	// workerFleetReportMaxEvictions the eviction reasons per role.
	workerFleetReportMaxRoles     = 32
	workerFleetReportMaxEvictions = 8
	// workerFleetReportMaxCount bounds wanted, ready and an eviction count:
	// a fleet larger than this is not a number the line can state honestly.
	workerFleetReportMaxCount = 10000
)

// workerFleetReportReasonRE bounds an eviction reason: a short plain phrase
// (disk, memory, node pressure), so caller text cannot push the health line
// or the log out with oversized values.
var workerFleetReportReasonRE = regexp.MustCompile(`^[A-Za-z0-9 ._:-]{1,48}$`)

// workerFleetEviction is one eviction group of the last hour: how many
// workers were evicted, and the cluster's word for why.
type workerFleetEviction struct {
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

// workerFleetRoleReport is one role's half of a fleet report: how many
// workers the autoscaler wants, how many are ready, and the evictions of
// the last hour.
type workerFleetRoleReport struct {
	Role      string                `json:"role"`
	Wanted    int                   `json:"wanted"`
	Ready     int                   `json:"ready"`
	Evictions []workerFleetEviction `json:"evictions,omitempty"`
}

// workerFleetReport is one stored report: the sender, when it arrived, when
// it stops being quoted, and the per-role rows. Immutable once stored; a
// new report replaces it whole.
type workerFleetReport struct {
	From       string
	ReceivedAt time.Time
	ExpiresAt  time.Time
	Roles      []workerFleetRoleReport
}

// workerFleetReportRequest is the POST body. Roles is required and
// non-empty: an empty report is a sign-off the autoscaler does not need
// (the TTL drops the report by itself).
type workerFleetReportRequest struct {
	Roles  []workerFleetRoleReport `json:"roles"`
	TTLSec int                     `json:"ttl_s"`
}

// workerFleetReportStore is the in-memory single-slot registry: the newest
// accepted report, dropped once its TTL lapses. One autoscaler scales a
// fleet (the single-owner rule), so one slot is the honest shape; a second
// sender's report simply replaces the first.
type workerFleetReportStore struct {
	mu     sync.Mutex
	report *workerFleetReport
}

// workerFleetReports is the process-wide store behind
// POST /api/contribute/worker-fleet-report and the health line's report
// half. Package state, not a Server field — see the file comment.
var workerFleetReports = newWorkerFleetReportStore()

func newWorkerFleetReportStore() *workerFleetReportStore {
	return &workerFleetReportStore{}
}

// Store keeps rep as the live report, replacing any previous one.
func (st *workerFleetReportStore) Store(rep *workerFleetReport) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.report = rep
}

// Get returns the live report at now, or nil when none is stored or the
// stored one is older than its TTL: an old report is dropped, never quoted.
func (st *workerFleetReportStore) Get(now time.Time) *workerFleetReport {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.report == nil || now.After(st.report.ExpiresAt) {
		return nil
	}
	return st.report
}

// role returns the report's row for role, or nil when it has none.
func (rep *workerFleetReport) role(role string) *workerFleetRoleReport {
	if rep == nil {
		return nil
	}
	for i := range rep.Roles {
		if rep.Roles[i].Role == role {
			return &rep.Roles[i]
		}
	}
	return nil
}

// normalizeWorkerFleetTTL applies the named default, floor and ceiling.
func normalizeWorkerFleetTTL(secs int) time.Duration {
	if secs <= 0 {
		secs = workerFleetReportDefaultTTLSec
	}
	if secs < workerFleetReportMinTTLSec {
		secs = workerFleetReportMinTTLSec
	}
	if secs > workerFleetReportMaxTTLSec {
		secs = workerFleetReportMaxTTLSec
	}
	return time.Duration(secs) * time.Second
}

// handleWorkerFleetReport serves POST /api/contribute/worker-fleet-report:
// the worker autoscaler's wanted/ready/eviction report for the health line.
// Display only, per-role authorized like a presence heartbeat, TTL-bounded.
func (s *Server) handleWorkerFleetReport(w http.ResponseWriter, r *http.Request) {
	var req workerFleetReportRequest
	r.Body = http.MaxBytesReader(w, r.Body, workerFleetReportMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid worker-fleet-report JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	username, failure := s.resolveVerifiedContributorIdentityDetail(r)
	if username == "" {
		// A check GitHub could not answer says nothing about the credential:
		// 429 or 503 with Retry-After, never the 401 that reads as rejected.
		if !refuseWorkerRouteIdentity(w, r, failure, "GitHub identity required to report the worker fleet") {
			jsonError(w, "GitHub identity required to report the worker fleet", http.StatusUnauthorized)
		}
		return
	}
	noteWorkerRouteLogin(r, username)
	if len(req.Roles) == 0 {
		jsonError(w, "a worker fleet report needs at least one role", http.StatusBadRequest)
		return
	}
	if len(req.Roles) > workerFleetReportMaxRoles {
		jsonError(w, "a worker fleet report names at most "+
			strconv.Itoa(workerFleetReportMaxRoles)+" roles", http.StatusBadRequest)
		return
	}

	// Validate every row, then authorize it per role with the same gate a
	// presence heartbeat for that role passes. Rows the caller may not
	// report are dropped and named; a caller who may report none of them is
	// refused whole, so a report from somebody who may not send it never
	// reaches the line.
	kept := make([]workerFleetRoleReport, 0, len(req.Roles))
	denied := make([]string, 0, len(req.Roles))
	seen := map[string]bool{}
	for _, row := range req.Roles {
		role := normalizeAgentRole(row.Role)
		safeRole := s.sanitizeClankerRole(role)
		if role == "" || role == config.ClankerRoleSupervisor || safeRole != role {
			// Do not echo caller-supplied text: the role name is bounded and
			// an unknown name is reported as the sanitized sentinel, exactly
			// as a presence heartbeat refuses one.
			jsonError(w, "agent role "+safeRole+" is not a configured role: refusing worker fleet report", http.StatusForbidden)
			return
		}
		if seen[role] {
			jsonError(w, "role "+role+" appears twice in the report", http.StatusBadRequest)
			return
		}
		seen[role] = true
		if row.Wanted < 0 || row.Wanted > workerFleetReportMaxCount ||
			row.Ready < 0 || row.Ready > workerFleetReportMaxCount {
			jsonError(w, "role "+role+" needs wanted and ready counts between 0 and "+
				strconv.Itoa(workerFleetReportMaxCount), http.StatusBadRequest)
			return
		}
		if len(row.Evictions) > workerFleetReportMaxEvictions {
			jsonError(w, "role "+role+" names at most "+
				strconv.Itoa(workerFleetReportMaxEvictions)+" eviction reasons", http.StatusBadRequest)
			return
		}
		evictions := make([]workerFleetEviction, 0, len(row.Evictions))
		for _, ev := range row.Evictions {
			reason := strings.TrimSpace(ev.Reason)
			if ev.Count < 1 || ev.Count > workerFleetReportMaxCount || !workerFleetReportReasonRE.MatchString(reason) {
				jsonError(w, "role "+role+" needs eviction counts of at least 1 and a short plain reason", http.StatusBadRequest)
				return
			}
			evictions = append(evictions, workerFleetEviction{Count: ev.Count, Reason: reason})
		}
		if allowed := s.isOwnerLogin(username); !allowed {
			allowed, _, _ = s.localClankerGate(username, role)
			if !allowed {
				denied = append(denied, role)
				continue
			}
		}
		kept = append(kept, workerFleetRoleReport{Role: role, Wanted: row.Wanted, Ready: row.Ready, Evictions: evictions})
	}
	if len(kept) == 0 {
		jsonError(w, "no reported role may be sent by this caller: refusing worker fleet report", http.StatusForbidden)
		return
	}

	now := time.Now().UTC()
	ttl := normalizeWorkerFleetTTL(req.TTLSec)
	rep := &workerFleetReport{
		From:       username,
		ReceivedAt: now,
		ExpiresAt:  now.Add(ttl),
		Roles:      kept,
	}
	workerFleetReports.Store(rep)
	stored := make([]string, 0, len(kept))
	for _, row := range kept {
		stored = append(stored, row.Role)
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"ok":            true,
		"display_only":  true,
		"stored_roles":  stored,
		"dropped_roles": denied,
		"expires_at":    rep.ExpiresAt.UTC().Format(time.RFC3339),
		"ttl_s":         int(ttl / time.Second),
	})
}

// flowCIQueue is the CI half of the health line, aggregated from the
// published per-repository CI pressure signals. Waiting is the summed
// queued-run count, Oldest the age of the oldest queued run across them.
type flowCIQueue struct {
	Waiting int
	Oldest  time.Duration
	Repos   int
}

// flowWorkerHealthInput is everything the health line is built from. Pure
// data, so the line's wording is testable without a live board: the roster
// counts and lane demand arrive already read.
type flowWorkerHealthInput struct {
	Workers map[string]int // role -> live authorized roster rows
	Waiting map[string]int // role -> runnable work waiting in the role's lane
	Report  *workerFleetReport
	CI      *flowCIQueue
}

// flowWorkerRoleCount is one role's live roster count, the figure the agents
// menu shows.
type flowWorkerRoleCount struct {
	Role  string `json:"role"`
	Count int    `json:"count"`
}

// flowWorkerFleetReportView is the report half the line quotes: who sent it,
// when it arrived and stops counting, and the per-role rows.
type flowWorkerFleetReportView struct {
	From       string                  `json:"from"`
	ReceivedAt string                  `json:"received_at"`
	ExpiresAt  string                  `json:"expires_at"`
	Roles      []workerFleetRoleReport `json:"roles"`
}

// flowCIQueueView is the CI half of the line as the payload carries it.
type flowCIQueueView struct {
	Waiting    int    `json:"waiting"`
	OldestAgeS int64  `json:"oldest_age_s"`
	Oldest     string `json:"oldest"`
	Repos      int    `json:"repos"`
}

// flowWaitingWithoutWorker is one role whose lane has waiting work and no
// worker running, with the sentence that names it.
type flowWaitingWithoutWorker struct {
	Role     string `json:"role"`
	Waiting  int    `json:"waiting"`
	Sentence string `json:"sentence"`
}

// flowWorkerHealthView is GET /api/flow-worker-health's answer: the one
// line, the facts it was built from, and — at most one — the sentence that
// names a stage whose work waits with no worker.
type flowWorkerHealthView struct {
	Line string `json:"line"`
	// Workers lists the roles with live authorized roster rows and their
	// counts, the same rows the agents menu shows.
	Workers []flowWorkerRoleCount `json:"workers,omitempty"`
	// FleetReport is present only while a live autoscaler report covers the
	// hive; a hive with no report shows the roster counts and says nothing
	// about what it cannot know.
	FleetReport *flowWorkerFleetReportView `json:"fleet_report,omitempty"`
	// CIQueue is present only when a forge adapter publishes a CI queue and
	// something is waiting in it; it never shows an error or a 0.
	CIQueue *flowCIQueueView `json:"ci_queue,omitempty"`
	// WaitingWithoutWorkers lists the roles whose lanes hold runnable work
	// with no worker running, most work waiting first.
	WaitingWithoutWorkers []flowWaitingWithoutWorker `json:"waiting_without_workers,omitempty"`
	// Limit is the one sentence naming the stage whose work waits with no
	// worker. Empty when every waiting role has a worker. Never a second
	// sentence: the panel states one problem, never two.
	Limit string `json:"limit,omitempty"`
}

// buildFlowWorkerHealth renders the health line and its facts. Pure: the
// same input always yields the same line, so the wording is pinned by tests
// alone.
func buildFlowWorkerHealth(in flowWorkerHealthInput) flowWorkerHealthView {
	out := flowWorkerHealthView{}

	// The workers half: a role the report covers reads "N of M <role>s"
	// (with its evictions), a role it does not reads the roster count. Only
	// roles somebody is running are named; a role with no worker and no
	// report row is the limit sentence's business, not this half's. The
	// count the line leads with also orders it — biggest fleet first, the
	// same lead the limit sentence takes with the most work waiting — with
	// the role name breaking ties, so the line is deterministic whatever
	// the map iteration order was.
	counts := map[string]int{}
	for role, count := range in.Workers {
		if count > 0 {
			counts[role] = count
		}
	}
	if in.Report != nil {
		for _, row := range in.Report.Roles {
			counts[row.Role] = row.Ready
		}
	}
	names := make([]string, 0, len(counts))
	for role := range counts {
		names = append(names, role)
	}
	sort.SliceStable(names, func(i, j int) bool {
		if counts[names[i]] != counts[names[j]] {
			return counts[names[i]] > counts[names[j]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, 0, len(names))
	for _, role := range names {
		if row := in.Report.role(role); row != nil {
			part := fmt.Sprintf("%d of %d %s", row.Ready, row.Wanted, flowWorkerRolePlural(role))
			for _, ev := range row.Evictions {
				part += fmt.Sprintf(", %d evicted for %s", ev.Count, ev.Reason)
			}
			parts = append(parts, part)
			continue
		}
		parts = append(parts, fmt.Sprintf("%d %s", counts[role], flowWorkerRoleWord(role, counts[role])))
	}
	line := "Workers: none."
	if len(parts) > 0 {
		line = "Workers: " + strings.Join(parts, ", ") + "."
	}
	// The CI half is left out when the forge reports no queue or nothing is
	// waiting: an indicator with no data hides, and never shows a 0.
	if in.CI != nil && in.CI.Waiting > 0 {
		line += fmt.Sprintf(" CI queue: %d waiting, oldest %s.", in.CI.Waiting, formatFlowCIAge(in.CI.Oldest))
	}
	out.Line = line

	for _, role := range sortedRoles(in.Workers) {
		if in.Workers[role] > 0 {
			out.Workers = append(out.Workers, flowWorkerRoleCount{Role: role, Count: in.Workers[role]})
		}
	}
	if in.Report != nil {
		out.FleetReport = &flowWorkerFleetReportView{
			From:       in.Report.From,
			ReceivedAt: in.Report.ReceivedAt.UTC().Format(time.RFC3339),
			ExpiresAt:  in.Report.ExpiresAt.UTC().Format(time.RFC3339),
			Roles:      in.Report.Roles,
		}
	}
	// The payload half carries the same never-a-0 rule the line half
	// applies: nothing waiting means no data, so the field is left out
	// rather than shown as a 0.
	if in.CI != nil && in.CI.Waiting > 0 {
		out.CIQueue = &flowCIQueueView{
			Waiting:    in.CI.Waiting,
			OldestAgeS: int64(in.CI.Oldest / time.Second),
			Oldest:     formatFlowCIAge(in.CI.Oldest),
			Repos:      in.CI.Repos,
		}
	}

	// A role whose lane holds waiting work with no worker running: the
	// roster shows none, and a report saying the cluster has some ready
	// counts as running (the cluster's truth is the worker's own). The role
	// with the most work waiting is the one the sentence names; there is
	// never a second sentence.
	for _, role := range sortedRoles(in.Waiting) {
		waiting := in.Waiting[role]
		if waiting <= 0 {
			continue
		}
		running := in.Workers[role] > 0
		if !running && in.Report != nil {
			if row := in.Report.role(role); row != nil && row.Ready > 0 {
				running = true
			}
		}
		if running {
			continue
		}
		out.WaitingWithoutWorkers = append(out.WaitingWithoutWorkers, flowWaitingWithoutWorker{
			Role:     role,
			Waiting:  waiting,
			Sentence: flowNoWorkerSentence(role, waiting),
		})
	}
	sort.SliceStable(out.WaitingWithoutWorkers, func(i, j int) bool {
		if out.WaitingWithoutWorkers[i].Waiting != out.WaitingWithoutWorkers[j].Waiting {
			return out.WaitingWithoutWorkers[i].Waiting > out.WaitingWithoutWorkers[j].Waiting
		}
		return out.WaitingWithoutWorkers[i].Role < out.WaitingWithoutWorkers[j].Role
	})
	if len(out.WaitingWithoutWorkers) > 0 {
		out.Limit = out.WaitingWithoutWorkers[0].Sentence
	}
	return out
}

// sortedRoles returns the map's keys in order, so every output below is
// deterministic whatever the map iteration order was.
func sortedRoles(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for role := range m {
		out = append(out, role)
	}
	sort.Strings(out)
	return out
}

// flowNoWorkerSentence is the sentence that names a stage whose work waits
// with no worker. Review keeps the Flow panel's own stage word and calls
// the waiting work what the panel calls it (a pull request is a change);
// every other role is named by its own word, and its waiting work items.
func flowNoWorkerSentence(role string, waiting int) string {
	stage, itemWord := "Review", "changes"
	if role != "reviewer" {
		stage = strings.ToUpper(role[:1]) + role[1:]
		itemWord = "items"
	}
	return fmt.Sprintf("%s is the limit: %d %s wait and no %s is running.", stage, waiting, itemWord, role)
}

// flowWorkerRolePlural is the role's name in the plural the line counts:
// "6 reviewers", "3 producers", and the report half's "6 of 8 reviewers".
func flowWorkerRolePlural(role string) string {
	if strings.HasSuffix(role, "s") {
		return role
	}
	return role + "s"
}

// flowWorkerRoleWord is the role's name as the roster count states it: "6
// reviewers", "3 producers" — and "1 scanner", a count of one taking the
// role's own word.
func flowWorkerRoleWord(role string, count int) string {
	if count == 1 {
		return role
	}
	return flowWorkerRolePlural(role)
}

// formatFlowCIAge renders a queued age the way the line states it: "14 min",
// then "2 h 5 min" once it is hours.
func formatFlowCIAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	mins := int(d / time.Minute)
	if mins < 1 {
		mins = 1
	}
	if mins < 60 {
		return fmt.Sprintf("%d min", mins)
	}
	hours, rem := mins/60, mins%60
	if rem == 0 {
		return fmt.Sprintf("%d h", hours)
	}
	return fmt.Sprintf("%d h %d min", hours, rem)
}

// handleFlowWorkerHealth serves GET /api/flow-worker-health: the Flow
// panel's worker and CI runner health line, from what the hive knows (the
// roster, the CI pressure signals) and what the worker autoscaler reported.
func (s *Server) handleFlowWorkerHealth(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	in := flowWorkerHealthInput{}

	// The roster: every live authorized worker row, counted per role. This
	// is the agents menu's own count, relay connections and external
	// presence heartbeats alike.
	workers := map[string]int{}
	for _, row := range s.contributeHub.ClankerAgents(now) {
		if row.Role != "" && !row.NotAuthorized {
			workers[row.Role]++
		}
	}
	in.Workers = workers

	// Waiting work, read only for a granted role with no live worker: the
	// lane demand reads are the dear ones, and a role whose workers are
	// running is not the limit however deep its lane is.
	waiting := map[string]int{}
	if cfg := s.laneConfig(); cfg != nil {
		for _, grant := range cfg.HubView().ClankerAgentGrants {
			role := normalizeAgentRole(grant.Role)
			if role == "" || workers[role] > 0 {
				continue
			}
			if _, read := waiting[role]; read {
				continue
			}
			waiting[role] = s.clankerRoleLaneDemand(role)
		}
	}
	in.Waiting = waiting

	// The fleet report, dropped by its TTL when it is old.
	in.Report = workerFleetReports.Get(now)

	// The CI queue: every published per-repo signal summed, oldest queued
	// age across them. Where no adapter publishes one, the half is left out.
	if snapshot := github.CIPressureSnapshot(); len(snapshot) > 0 {
		q := &flowCIQueue{Repos: len(snapshot)}
		for _, st := range snapshot {
			q.Waiting += st.Queued
			if age := time.Duration(st.OldestQueuedAgeS) * time.Second; age > q.Oldest {
				q.Oldest = age
			}
		}
		if q.Waiting > 0 {
			in.CI = q
		}
	}

	jsonResponse(w, buildFlowWorkerHealth(in))
}
