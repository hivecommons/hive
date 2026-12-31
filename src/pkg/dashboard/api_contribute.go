package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/netguard"
	"github.com/hivecommons/hive/pkg/scheduler"
)

const (
	defaultContributorsDir    = "/data/contributors"
	contributorAutoPromoteAt  = 5
	contributorTrustedAt      = 20
	defaultFederationRegistry = "/data/federation/registry.json"

	// inviteTokenTTL bounds how long a trusted invite link stays valid (issue
	// #2598). A trusted contributor mints a link; the invitee has this long to
	// follow it and register. Long enough to share over email/chat, short enough
	// that a leaked link stops working. Attribution — not access — so a generous
	// window is fine.
	inviteTokenTTL = 14 * 24 * time.Hour
	// inviteSecretFile persists the per-instance HMAC secret used to sign invite
	// tokens, so links survive a restart. Lives beside the contributor store.
	inviteSecretFile = ".invite-secret"
	// inviteSecretBytes is the length of the generated fallback signing secret.
	inviteSecretBytes = 32
	// contributorProfileFileMode is owner-only (audit N12, CWE-522). Contributor
	// profiles carry the registration-token hash and PII; at the previous 0644
	// every UID in the pod, agents included, could read them. Matches the 0600
	// the invite secret has always used.
	contributorProfileFileMode = 0o600
)

func contributorEligibleForTrusted(p *ContributorProfile) bool {
	return p != nil && p.TrustTier == "contributor" && p.TasksWithPR >= contributorTrustedAt
}

func contributorTrustedEligibilityCrossed(p *ContributorProfile, previousTasksWithPR int) bool {
	return contributorEligibleForTrusted(p) && previousTasksWithPR < contributorTrustedAt
}

func logTrustedEligibilityIfCrossed(logger *slog.Logger, p *ContributorProfile, previousTasksWithPR int) bool {
	if !contributorTrustedEligibilityCrossed(p, previousTasksWithPR) {
		return false
	}
	if logger != nil {
		logger.Info(fmt.Sprintf("%s eligible for trusted tier (needs operator grant)", p.GitHubUsername))
	}
	return true
}

// inviteTrustTiers are the trust tiers permitted to mint an invite link. Only a
// trusted, merger, or advisor contributor may invite; a newcomer/contributor/anonymous
// viewer may not. Enforced server-side (handleContributeInvite) — UI hiding is
// UX only.
var inviteTrustTiers = map[string]bool{"trusted": true, "merger": true, "advisor": true}

// inviteSigningSecret returns the HMAC key used to sign/verify invite tokens.
//
// Resolution order, most to least identity-bound:
//
//  1. hub.SpokeInviteKey() — the PER-HIVE invite key, either hub-injected as
//
// mintInviteToken builds an opaque, HMAC-signed invite token that carries the
// inviter's GitHub username and an expiry. Format: base64url(inviter) "." expiry
// "." base64url(hmac). The signature covers "inviter|expiry", so neither field
// can be tampered with without invalidating the token.
// verifyInviteToken checks an invite token's signature and expiry and returns
// the inviter username. An empty string means the token is invalid, tampered,
// or expired — the caller must treat that as "no attribution" (a plain
// self-registration), never as an error.
// ContributorPoolStatus summarizes the Contributors roster. Online uses the
// same presence predicate the stage tracker's waiting-on captions read
// (ContributeWSHub.Presence): a registered contributor whose relay
// heartbeat landed within governor.labels.stage.presence_window (15m by
// default). Active is the older "has a live socket" count kept for callers
// that still read it.
type ContributorPoolStatus struct {
	Active     int `json:"active"`
	Online     int `json:"online"`
	Registered int `json:"registered"`
	// OnlineIDs contains the ClankeR contributor IDs counted by Online.
	OnlineIDs []string `json:"online_ids"`
	// OnlineLogins names the people whose contributor relays are online.
	OnlineLogins []string `json:"online_logins"`
	// PresenceWindow is the window Online was judged against ("15m").
	PresenceWindow string         `json:"presence_window"`
	ByRole         map[string]int `json:"by_role,omitempty"`
	// Abandoned totals adopted PRs across all registered profiles, including
	// offline and revoked contributors. Login keys are canonical lowercase.
	Abandoned        int            `json:"abandoned"`
	AbandonedByLogin map[string]int `json:"abandoned_by_login"`
	// IDByLogin maps each registered contributor's canonical lowercase login
	// to their relay contributor id (c-<hex>), so the left menu can name the
	// person a row belongs to without a second request. Contributor ids are
	// relay identities, never GitHub logins, and never a source of an avatar
	// URL on their own.
	IDByLogin map[string]string `json:"id_by_login,omitempty"`
	// WorkingByLogin counts the items each contributor has in hand right now
	// (the live relay's primary task plus its fix tasks), keyed like the
	// other maps. Absent for a contributor with no work in flight.
	WorkingByLogin map[string]int `json:"working_by_login,omitempty"`
	// CompletedByLogin is the count of tasks each contributor has completed,
	// read from the profile's own counter. It is what the left menu's
	// contributor hover shows beside the current load.
	CompletedByLogin map[string]int `json:"completed_by_login,omitempty"`
}

func (s *Server) BuildContributorPoolStatus() *ContributorPoolStatus {
	profiles := listContributorProfiles()
	var heartbeats map[string]time.Time
	window := config.DefaultPresenceWindow
	if s.contributeHub != nil {
		heartbeats = s.contributeHub.LastHeartbeats()
		window = s.contributeHub.presenceWindow()
	}
	now := time.Now()
	for i := range profiles {
		profiles[i].Online = countOnlineContributors(profiles[i:i+1], heartbeats, window, now) == 1
	}
	return s.contributorPoolStatus(profiles, window)
}

func (s *Server) contributorPoolStatus(profiles []ContributorProfile, window time.Duration) *ContributorPoolStatus {
	active := 0
	onlineIDs := []string{}
	onlineLogins := []string{}
	seenLogins := make(map[string]bool)
	var byRole map[string]int
	if s.contributeHub != nil {
		active = s.contributeHub.ActiveCount()
		byRole = s.contributeHub.RoleBreakdown()
	}
	for _, p := range profiles {
		if !p.Online {
			continue
		}
		onlineIDs = append(onlineIDs, p.ContributorID)
		login := strings.ToLower(strings.TrimSpace(p.GitHubUsername))
		if login != "" && !seenLogins[login] {
			seenLogins[login] = true
			onlineLogins = append(onlineLogins, login)
		}
	}
	sort.Strings(onlineIDs)
	sort.Strings(onlineLogins)
	abandoned, abandonedByLogin := contributorAbandonedCounts(profiles)
	var working map[string]int
	if s.contributeHub != nil {
		working = s.contributeHub.WorkingByContributor()
	}
	return &ContributorPoolStatus{
		Abandoned:        abandoned,
		AbandonedByLogin: abandonedByLogin,
		Active:           active,
		Online:           len(onlineIDs),
		OnlineIDs:        onlineIDs,
		OnlineLogins:     onlineLogins,
		Registered:       len(profiles),
		PresenceWindow:   stageTrackerShortDuration(window),
		ByRole:           byRole,
		IDByLogin:        contributorIDsByLogin(profiles),
		WorkingByLogin:   working,
		CompletedByLogin: contributorCompletedByLogin(profiles),
	}
}

// contributorIDsByLogin maps each profile's canonical lowercase login to its
// relay contributor id. A login with no recorded id is left out rather than
// mapped to an empty string, so a consumer can tell "unknown" from "none".
func contributorIDsByLogin(profiles []ContributorProfile) map[string]string {
	out := make(map[string]string, len(profiles))
	for i := range profiles {
		login := strings.ToLower(strings.TrimSpace(profiles[i].GitHubUsername))
		id := strings.TrimSpace(profiles[i].ContributorID)
		if login == "" || id == "" {
			continue
		}
		out[login] = id
	}
	return out
}

// contributorCompletedByLogin reads each profile's own completion counter,
// the same number the contributor card shows (auto-promotion reads
// TasksWithPR, not this history counter). A contributor who has completed
// nothing is left out of the map rather than carried as an explicit zero;
// the hover omits the count for a missing key.
func contributorCompletedByLogin(profiles []ContributorProfile) map[string]int {
	out := make(map[string]int, len(profiles))
	for i := range profiles {
		login := strings.ToLower(strings.TrimSpace(profiles[i].GitHubUsername))
		if login == "" || profiles[i].TasksCompleted <= 0 {
			continue
		}
		out[login] = profiles[i].TasksCompleted
	}
	return out
}

// contributorAbandonedCounts reads the persisted counters, not the size of
// the recent-PR tooltip. Presence and trust tier do not filter historical cost.
func contributorAbandonedCounts(profiles []ContributorProfile) (int, map[string]int) {
	total := 0
	byLogin := make(map[string]int)
	for _, p := range profiles {
		total += p.Abandoned
		login := strings.ToLower(strings.TrimSpace(p.GitHubUsername))
		if login != "" {
			byLogin[login] += p.Abandoned
		}
	}
	return total, byLogin
}

// countOnlineContributors counts the registered profiles whose freshest
// relay heartbeat is within window of now — the tracker's presence
// predicate (liveConnectionsFor) applied across the registry, so the
// sidebar pill and the "(offline 13m)" caption never disagree. A profile
// with no heartbeat, or one exactly older than the window, is offline;
// a heartbeat landing exactly at the window edge still counts, as in
// liveConnectionsFor.
func countOnlineContributors(profiles []ContributorProfile, lastSeen map[string]time.Time, window time.Duration, now time.Time) int {
	return len(onlineContributorIDs(profiles, lastSeen, window, now))
}

func onlineContributorIDs(profiles []ContributorProfile, lastSeen map[string]time.Time, window time.Duration, now time.Time) []string {
	ids := []string{}
	if len(profiles) == 0 || len(lastSeen) == 0 {
		return ids
	}
	byUser := make(map[string]time.Time, len(lastSeen))
	for user, t := range lastSeen {
		login := strings.ToLower(strings.TrimSpace(user))
		if t.After(byUser[login]) {
			byUser[login] = t
		}
	}
	for _, p := range profiles {
		t, ok := byUser[strings.ToLower(strings.TrimSpace(p.GitHubUsername))]
		if ok && !t.IsZero() && now.Sub(t) <= window {
			ids = append(ids, p.ContributorID)
		}
	}
	sort.Strings(ids)
	return ids
}

func (s *Server) registerContributeRoutes() {
	// The in-pod adjudication lane leaves out rows a farm adjudicator holds
	// (clanker_adjudication_lane.go).
	scheduler.SetReviewerLaneFarmClaimed(s.adjudicationFarmClaimed)
	// The hive's own adjudicator's halves: recommendations through the
	// review-request drop box, and the items that ask a person on its kick
	// (clanker_adjudication_recommendation_inpod.go).
	s.registerInPodAdjudicator()
	// First put back any profile quarantined by mistake: an allowlisted login,
	// or one with verified ownership or completed work (#24354). Then
	// quarantine any bot/app/test contributor profiles that predate the
	// registration guard (isBotOrTestLogin). Both rename, never delete, and
	// are idempotent, so this is a safe boot-time migration.
	if restored, skipped, err := restoreQuarantinedContributorProfiles(); err != nil {
		s.logger.Error("contributor quarantine restore failed", "error", err, "restored", restored)
	} else {
		if len(restored) > 0 {
			s.logger.Warn("restored quarantined contributor profiles", "logins", restored)
		}
		if len(skipped) > 0 {
			s.logger.Warn("quarantined contributor profiles not restored: a live profile exists for the login", "logins", skipped)
		}
	}
	if moved, err := quarantineBotContributorProfiles(); err != nil {
		s.logger.Error("contributor bot-record quarantine failed", "error", err)
	} else if len(moved) > 0 {
		s.logger.Warn("quarantined bot/test contributor profiles; allowlist a real login via "+contributorLoginAllowlistEnv+" and restart to restore it", "logins", moved)
	}
	// Persist legacy token timestamps at migration, not their original signup.
	for _, p := range listContributorProfiles() {
		if err := s.contributorTokenPolicy().migrate(&p, time.Now().UTC()); err != nil {
			s.logger.Error("contributor token migration failed", "username", p.GitHubUsername, "error", err)
		}
	}
	if s.contributeHub != nil {
		s.contributeHub.Close()
	}
	s.startContributeHub()
	// Seed the collaborator graph from invite attribution recorded before
	// collaborators existed, so the dossier zone is not empty on hives that have
	// been running invites for months. Idempotent — a pair already on record is
	// skipped, so repeated restarts never inflate the counts.
	if n := backfillInviteCollaborations(); n > 0 {
		s.logger.Info("backfilled invite collaborations", "pairs", n)
	}
	s.mux.HandleFunc("GET /contribute", s.handleContributeLanding)
	// Path-style deep links: /contribute/onboarding|management|operations|leaderboard
	// (and the short id forms) all serve the SAME landing HTML — the client JS reads
	// location.pathname and activates the matching tab. The {tab} segment is not used
	// server-side; it exists so each tab is a real bookmarkable/shareable URL. Any
	// /contribute/<tab> is already treated as public by isPublicPath (server.go).
	s.mux.HandleFunc("GET /contribute/{tab}", s.handleContributeLanding)
	// Public dossier permalink: /contribute/dossier/{username} renders ANY
	// contributor's record, so a dossier is a shareable artifact rather than a
	// surface only its owner can see. Two path segments, so it never collides
	// with the single-segment {tab} pattern above. Owner-only controls (the edit
	// form, invite minting, style picker, quota) are withheld unless the viewer
	// IS the subject — see handleContributorDossierPage.
	s.mux.HandleFunc("GET /contribute/dossier/{username}", s.handleContributorDossierPage)
	s.mux.HandleFunc("GET /api/contribute/ws", s.contributeHub.HandleWS)
	s.mux.HandleFunc("POST /api/contribute/register", s.handleContributeRegister)
	// Trusted invite link (issue #2598). A trusted/merger/advisor contributor mints an
	// attributed invite link here; the caller's identity is resolved server-side
	// and their trust tier is verified IN-HANDLER (403 otherwise) — the /api/
	// contribute prefix is exempt from roleEnforcement's read-only block, so the
	// tier gate cannot be delegated to the middleware. UI hiding is UX only.
	s.mux.HandleFunc("POST /api/contribute/invite", s.handleContributeInvite)
	s.mux.HandleFunc("POST /api/contribute/reissue-token", s.handleContributeReissueToken)
	s.mux.HandleFunc("GET /api/contribute/token", s.handleContributeTokenStatus)
	s.mux.HandleFunc("GET /api/contribute/status", s.handleContributeStatus)
	// Contribution-eligible repositories (hivecommons/hive#12805): the ids a
	// relay may put in a repo_scope. Public like /status; no counts, no PII.
	s.mux.HandleFunc("GET /api/contribute/repositories", s.handleContributeRepositories)
	s.mux.HandleFunc("PUT /api/contribute/announcement", s.handleContributeAnnouncement)
	s.mux.HandleFunc("POST /api/contribute/announcement/dismiss", s.handleContributeAnnouncementDismiss)
	s.mux.HandleFunc("PUT /api/contribute/help-links", s.handleContributeHelpLinks)
	s.mux.HandleFunc("GET /api/contribute/activity", s.handleContributeActivity)
	s.mux.HandleFunc("GET /api/contribute/fleet", gzipJSON(s.handleContributeFleet))
	// Read-only name + relay-capability projection of the connected fleet
	// (hivecommons/hive#28841): Settings > Extensions needs only which
	// contributors support an extension, and used to hydrate from the whole
	// fleet snapshot to show that short list. Public like the fleet snapshot
	// it projects — usernames and client-declared capabilities only.
	s.mux.HandleFunc("GET /api/contribute/relay-peers", s.handleContributeRelayPeers)
	// Read-only live event stream for the Operations command center. Under the
	// /api/contribute* prefix, so isPublicPath (server.go) makes it PUBLIC —
	// anonymous viewers may subscribe to this read-only info. GET only.
	s.mux.HandleFunc("GET /api/contribute/events", s.handleContributeEvents)
	// Read-only ready-work QUEUE snapshot (the admissible issues waiting to be
	// picked off). Also public; a JSON fallback for the SSE hello payload.
	s.mux.HandleFunc("GET /api/contribute/queue", s.handleContributeQueue)
	// Read-only OPPORTUNISTIC WORK list (#2592): a small, curated set of admissible
	// issues NOT already at the front of the ready queue, ranked by a light recency
	// heat proxy. Public like the other /api/contribute* reads; cheap to compute.
	s.mux.HandleFunc("GET /api/contribute/opportunistic", s.handleContributeOpportunistic)
	// Read-only HIVE LIMITS (#2595): the per-tier managed-queue rate limits + the
	// viewer's own daily usage when we can identify them. Public read; the "you"
	// block is resolved server-side from the session / X-Hive-User header (never a
	// client-supplied username) so a viewer only ever sees their OWN usage.
	s.mux.HandleFunc("GET /api/contribute/limits", s.handleContributeLimits)
	// Read-only persistent hourly metrics (7-day, 168 buckets) feeding the
	// Operations + Leaderboard sparklines: queue depth, tasks/hour, fleet size,
	// and per-contributor completions. Public like the other /api/contribute*
	// reads (only counts + already-public usernames; no tokens, no PII). GET only,
	// no side effects. See contribute_metrics.go.
	s.mux.HandleFunc("GET /api/contribute/metrics", s.handleContributeMetrics)
	// Read-only effective-model ranking for the Operations page. Public-safe:
	// aggregate model/CLI counts only, no contributor usernames, tokens, reasons,
	// or per-contributor rows.
	s.mux.HandleFunc("GET /api/contribute/effective-models", s.handleContributeEffectiveModels)
	// Per-contributor PR outcomes with 14-day revert rate and outside-the-queue
	// share over the same PR history and window (#24054).
	s.mux.HandleFunc("GET /api/contribute/contributor-outcomes", s.handleContributeContributorOutcomes)
	// Eval family (hivecommons/hive#22316, children #22336/#22351/#22354/
	// #22357/#22358/#22359): the scored results, the Bradley-Terry
	// head-to-head, and the (off-by-default) blinded judge. The operator's
	// eval queue itself is registered below at /api/contribute/eval/tasks
	// (#22369). All clearly source:"eval"; none feed a production score.
	s.mux.HandleFunc("GET /api/contribute/eval-results", s.handleContributeEvalResults)
	s.mux.HandleFunc("GET /api/contribute/eval/ratings", s.handleContributeEvalRatings)
	s.mux.HandleFunc("GET /api/contribute/eval-head-to-head", s.handleContributeEvalHeadToHead)
	s.mux.HandleFunc("POST /api/contribute/eval-judge", s.handleContributeEvalJudgeRun)
	// Read-only SELF stats (#6543): the signed-in contributor's own issues-worked
	// (24h + all-time), PRs produced, and failures. Self-service like interests /
	// dossier above — the identity is resolved SERVER-SIDE and there is no
	// username parameter, so this endpoint can only ever answer for its caller
	// (an anonymous caller gets 401, not someone else's numbers). GET only.
	s.mux.HandleFunc("GET /api/contribute/me", s.handleContributeMe)
	s.mux.HandleFunc("GET /api/contribute/contributor", s.handleContributeContributor)
	// Read-only streamable-HTTP MCP endpoint for hub-launched contributor
	// agents. It stays under /api/contribute/ so it inherits the same gateway
	// identity path as the rest of the contributor API.
	s.mux.HandleFunc("POST /api/contribute/mcp", s.handleContributeMCP)
	s.mux.HandleFunc("POST /api/contribute/actions/dispatch", s.handleActionsDispatch)
	s.mux.HandleFunc("GET /api/contribute/operators/message", s.handleContributeOperatorMessage)
	s.mux.HandleFunc("POST /api/contribute/operators/message", s.handleContributeOperatorMessage)
	s.mux.HandleFunc("POST /api/contribute/operators/message/ack", s.handleContributeOperatorMessageAck)
	// Read-only per-backend RUN SCENARIOS: aggregates over the durable task-run
	// log (task_run_log.go) — scenario counts, sentinel-compliance share, and
	// duration percentiles per backend. Public like the other /api/contribute*
	// reads (aggregate counts only; no usernames, no reasons, no tokens).
	s.mux.HandleFunc("GET /api/contribute/run-stats", s.handleContributeRunStats)
	s.mux.HandleFunc("GET /api/contribute/run-stats/models", s.handleContributeRunStatsByModel)
	s.mux.HandleFunc("GET /api/contribute/wall", s.handleContributeWall)
	s.mux.HandleFunc("POST /api/contribute/wall", s.handleContributeWall)
	s.mux.HandleFunc("DELETE /api/contribute/wall/{id}", s.handleContributeWallDelete)
	s.mux.HandleFunc("POST /api/contribute/wall/{id}/hide", s.handleContributeWallHide)
	s.mux.HandleFunc("POST /api/contribute/wall/{id}/flag", s.handleContributeWallFlag)
	// Read-only TRIAGE ladder (#2612 part b): the contribute issues grouped into a
	// Warp-style lifecycle (Held back → Ready → Implementing → Reviewing → Closed),
	// DERIVED LIVE from the ready queue + fleet snapshot + the PR→issue link (part
	// c) — no new persistent store. Public like the other /api/contribute* reads
	// (only public issue metadata + public PR numbers; no tokens, no PII). Fetched
	// after page load so a slow GitHub PR-link lookup never delays the page render.
	s.mux.HandleFunc("GET /api/contribute/triage", s.handleContributeTriage)
	// Read-only REWORK queue (hivecommons/hive#23601): every open PR at a
	// rework stage (070 / 071 / 072 / 074), grouped Waiting on operator / Waiting
	// on author / Reworking / Hive fixing, projected from the memoised stage tracker plus
	// the fleet snapshot. Public like /triage, but a caller without a
	// dashboard role sees only the hive's public repositories.
	s.mux.HandleFunc("GET /api/contribute/rework", s.handleContributeRework)
	// Operator eval queue (hivecommons/hive#22339). Owner/read-write only,
	// enforced IN-HANDLER via requireContributorWrite (the prefix is public).
	s.mux.HandleFunc("GET /api/contribute/eval/tasks", s.handleContributeEvalTasks)
	s.mux.HandleFunc("POST /api/contribute/eval/tasks", s.handleContributeEvalTasks)
	// Operator priority override for the ready-work queue. Owner/read-write only —
	// enforced IN-HANDLER via requireContributorWrite because the /api/contribute
	// prefix is exempt from roleEnforcement's read-only block (see that helper).
	s.mux.HandleFunc("PUT /api/contribute/queue/order", s.handleContributeQueueOrder)
	// Operator HOLD toggle for the ready-work queue. Owner/read-write only, gated
	// exactly like queue/order above (in-handler requireContributorWrite). Parks an
	// issue so it is never offered until Resumed — a persistent hold DISTINCT from
	// the time-based cooldown. Body: {"key":"owner/repo#number","held":true|false}.
	s.mux.HandleFunc("POST /api/contribute/queue/hold", s.handleContributeQueueHold)
	// Resume-all (bulk clear): drops the ENTIRE operator hold set in one call so an
	// operator does not have to Resume parked issues one at a time. Same owner/read-
	// write gate and refreshAndPersist path as the single-issue hold endpoint above.
	s.mux.HandleFunc("POST /api/contribute/queue/hold/clear", s.handleContributeQueueHoldClear)
	// Manual standby dispatch (S5): owner/read-write only, no automatic path.
	// Body: {"lane":"quality","key":"owner/repo#123"}; omitting key dispatches
	// the first ready item in the lane.
	s.mux.HandleFunc("POST /api/contribute/standby/dispatch", s.handleContributeStandbyDispatch)
	// Owner clear for S6 standby suspension. Body identifies contributor + config
	// tuple; appending "cleared" reinstates future declarations for that tuple.
	s.mux.HandleFunc("POST /api/contribute/standby/clear", s.handleContributeStandbyClear)
	// Contributor-owned LABEL INTERESTS (#2637): a contributor's opt-in list of
	// GitHub labels they can help with, used to surface/prioritise matching issues
	// FOR THEM on the Operations queue. Self-service (identity resolved server-side,
	// never a client param), so a contributor reads/writes only their OWN interests;
	// it is a preference, not an operator control. GET reads, PUT replaces.
	s.mux.HandleFunc("GET /api/contribute/interests", s.handleContributeInterests)
	s.mux.HandleFunc("PUT /api/contribute/interests", s.handleContributeInterests)
	// Contributor-owned DOSSIER fields (archetype / specializations / testimony /
	// equipped title / credly link / emblem seed) — self-service like interests
	// above; identity resolved server-side, every field optional. See dossier.go.
	s.mux.HandleFunc("GET /api/contribute/dossier", s.handleContributeDossier)
	s.mux.HandleFunc("POST /api/contribute/dossier", s.handleContributeDossier)
	s.mux.HandleFunc("POST /api/contributors/tokens/revoke-all", s.handleContributorTokenRevoke)
	s.mux.HandleFunc("POST /api/contributors/{id}/token/revoke", s.handleContributorTokenRevoke)
	s.mux.HandleFunc("GET /api/contributors", gzipJSON(s.handleContributorsList))
	s.mux.HandleFunc("GET /api/contributors/registration-clients", s.handleContributorRegistrationClients)
	s.mux.HandleFunc("GET /api/contributors/{id}", s.handleContributorGet)
	s.mux.HandleFunc("POST /api/contributors/{id}/wall-mute", s.handleContributorWallMute)
	s.mux.HandleFunc("PUT /api/contributors/{id}/trust", s.handleContributorTrust)
	s.mux.HandleFunc("PUT /api/contributors/{id}/agent-role", s.handleContributorAgentRole)
	s.mux.HandleFunc("PUT /api/contributors/{id}/agent-role-grants", s.handleContributorAgentRoleGrants)
	s.mux.HandleFunc("PUT /api/contributors/{id}/model-exception", s.handleContributorModelExceptionPut)
	s.mux.HandleFunc("DELETE /api/contributors/{id}/model-exception", s.handleContributorModelExceptionDelete)
	s.mux.HandleFunc("POST /api/contributors/{id}/revoke", s.handleContributorRevoke)
	s.mux.HandleFunc("POST /api/contributors/{id}/requeue", s.handleContributorRequeue)
	s.mux.HandleFunc("DELETE /api/contributors/{id}", s.handleContributorDelete)

	s.mux.HandleFunc("GET /api/v1/", s.handleAPIv1)
	s.mux.HandleFunc("POST /api/v1/", s.handleAPIv1)
	s.mux.HandleFunc("GET /api/v1/contributor/me/waiting", s.handleContributorWaiting)
	s.mux.HandleFunc("GET /api/v1/contributor/me/stats", s.handleContributorStats)
	// Setter for the leaderboard_opt_out profile field (#25179, Forager H15):
	// token-authenticated like the stats endpoint above, so a contributor can
	// only change their OWN standing. See contribute_stats.go.
	s.mux.HandleFunc("PUT /api/v1/contributor/me/leaderboard-opt-out", s.handleContributorLeaderboardOptOut)
	s.mux.HandleFunc("GET /api/docs", s.handleAPIDocs)

	s.mux.HandleFunc("GET /leaderboard", s.handleLeaderboardPage)
	s.mux.HandleFunc("GET /api/leaderboard", s.handleLeaderboardAPI)
	s.mux.HandleFunc("GET /api/leaderboard/teams", s.handleTeamLeaderboardAPI)
	s.mux.HandleFunc("GET /api/leaderboard/style", s.handleLeaderboardStyle)
	s.registerBattleLogRoutes()
	// Central per-user "Me" profile — a HUB endpoint returning one contributor's
	// cross-hive profile (identity/tier/stats/milestones/hives/rank), aggregated
	// from central hub data (contributor store + LeaderboardForHub + federation
	// registry). Read-only; public via isPublicPath's /api/leaderboard prefix. The
	// Leaderboard tab calls it to render the personal "Me" card. See me_profile.go.
	s.mux.HandleFunc("GET /api/leaderboard/contributor/{username}", s.handleContributorProfile)
	// HERALDRY — the trimmed public Credly badges for one contributor (their own
	// credly.com profile mirrored through a 6h cache). Read-only; lives under the
	// /api/leaderboard prefix so isPublicPath makes it public like the profile
	// endpoint above. See dossier.go.
	s.mux.HandleFunc("GET /api/leaderboard/contributor/{username}/heraldry", s.handleContributorHeraldry)
	// Public social-card SVGs and share landing pages (#8843). The handlers
	// expose only the same contributor, achievement, and leaderboard facts already
	// visible through the public leaderboard/dossier surfaces.
	s.registerSocialCardRoutes()

	s.mux.HandleFunc("GET /api/hives", s.handleHivesList)
	s.mux.HandleFunc("POST /api/hives/register", s.handleHivesRegister)
	s.mux.HandleFunc("POST /api/hives/{id}/heartbeat", s.handleHivesHeartbeat)
	s.mux.HandleFunc("DELETE /api/hives/{id}", s.handleHivesDelete)
	s.mux.HandleFunc("POST /api/hives/onboard", s.handleHivesOnboard)

	// Read-only PER-RUN task history for one contributor (#7317): the records
	// behind /api/contribute/run-stats' aggregates — outcome, failure kind,
	// reason, duration, scenario, per task. Public like the other
	// /api/contribute* reads — see handleContributeRuns for why that posture is
	// inherited rather than chosen.
	s.mux.HandleFunc("GET /api/contribute/runs", s.handleContributeRuns)
	// Read-only HUB DECISIONS for one contributor (#7330): the refusals, fences
	// and ignored reports the hub makes ABOUT a contributor, which existed only
	// as slog lines on the hub's stdout. Owner/read-write ONLY — enforced
	// in-handler via hubDecisionViewer, because the /api/contribute prefix is
	// public in isPublicPath. Unlike a run's failure reason (already served
	// anonymously as last_failure on /api/contribute/fleet) these carry the
	// hub's internal protocol state, so the handler 403s rather than stripping.
	// Same tail-registration reasoning as the route above: api-reference.md
	// cites routes by file:line.
	s.mux.HandleFunc("GET /api/contribute/decisions", s.handleContributeDecisions)
	// Sign-in return trampoline for the public /contribute pages on a
	// hub-proxied spoke (#7453). It is public on the spoke and on the hub
	// auth-check: nginx may forward a signed-in grant-less contributor's
	// X-Hive-User headers through this trampoline, while a truly anonymous
	// visitor is sent to the hub login first. Tail-registered for the same
	// file:line reason.
	s.mux.HandleFunc("GET /auth/return", s.handleAuthReturn)
	// Register the admission preview at the tail to preserve API reference citations.
	s.mux.HandleFunc("GET /api/contribute/check", s.handleContributeCheck)
	s.mux.HandleFunc("GET /api/contributors/{id}/model-exception", s.handleContributorModelExceptionGet)
	// Local Clanker gate and gated review queue. Tail-registered for the same
	// file:line reason as the routes above. Both resolve identity server-side
	// and enforce the explicit Clanker role grant; being on the public
	// /api/contribute prefix only skips the dashboard login page, not this gate.
	s.mux.HandleFunc("GET /api/contribute/role-trust", s.handleContributeRoleTrust)
	s.mux.HandleFunc("GET /api/contribute/review-queue", s.handleContributeReviewQueue)
	// The generic role-work surface (hivecommons/hive#25060): one lane per
	// role, one claim record shape, the same pre-existing Clanker gate. The
	// reviewer queue above is the reviewer lane's existing consumer; these
	// routes add the claim lifecycle and the other roles' lanes.
	s.mux.HandleFunc("GET /api/contribute/role-work", s.workerRoute(s.handleClankerRoleWork))
	s.mux.HandleFunc("POST /api/contribute/role-work/claim", s.workerRoute(s.handleClankerRoleWorkClaim))
	s.mux.HandleFunc("POST /api/contribute/role-work/renew", s.workerRoute(s.handleClankerRoleWorkRenew))
	s.mux.HandleFunc("POST /api/contribute/role-work/release", s.workerRoute(s.handleClankerRoleWorkRelease))
	// The adjudicator's recommendation on an item that asks a person
	// (clanker_adjudication_recommendation.go, hivecommons/hive#28737).
	s.mux.HandleFunc("POST /api/contribute/role-work/recommendation", s.workerRoute(s.handleAdjudicationRecommendation))
	s.mux.HandleFunc("GET /api/contribute/role-work/facts", s.workerRoute(s.handleAdjudicatorFacts))
	s.mux.HandleFunc("GET /api/adjudicator/track-record", s.handleAdjudicatorTrackRecord)
	s.registerExternalAgentJoinRoutes()
	// Drain mode's question for a one-shot producer turn
	// (hivecommons/hive#26131). Tail-registered for the same file:line
	// reason as the routes above; same public prefix, same server-side
	// identity and grant gate as role-trust.
	s.mux.HandleFunc("GET /api/contribute/producer-allowed", s.handleContributeProducerAllowed)
	// A Clanker-run role reporting a turn's start and finish, the accounting
	// the governor's cadence is decided from (hivecommons/hive#26195).
	s.mux.HandleFunc("POST /api/contribute/role-turn", s.workerRoute(s.handleContributeRoleTurn))
	// The managed repositories a worker role covers, minus those a pause
	// holds back entirely, with each restricted repository named alongside
	// its setting (hivecommons/hive#28769): the list the producer
	// entry point and the lane worker's produce adapter substitute into the
	// prompt template's repository placeholders, so a worker-side list kept
	// by hand can no longer narrow a hive's coverage. Tail-registered for the
	// same file:line reason as the routes above; same public prefix, same
	// server-side identity and grant gate as producer-allowed.
	s.mux.HandleFunc("GET /api/contribute/role-repos", s.handleContributeRoleRepos)
}

// handleAuthReturn bounces a freshly signed-in visitor back to the same-origin
// path in ?to= (#7453). The Operations tab's "Sign in with GitHub" link used to
// point at "/" — the dashboard root, the only gated page a hosted spoke has —
// so a visitor who signed in landed on the dashboard and had to find their way
// back to /contribute/operations by hand. Linking to /contribute/operations
// itself would not work: /contribute is public, so the ingress never asks for
// a login there.
//
// Same-origin paths only: "to" must start with a single "/" (never "//" or a
// scheme), or the visitor is sent to /contribute. Nothing else is trusted from
// the query.
func (s *Server) handleAuthReturn(w http.ResponseWriter, r *http.Request) {
	if s.hubProxied() && strings.TrimSpace(r.Header.Get("X-Hive-User")) == "" {
		if hubLogin := s.hubLoginReturnURL(r); hubLogin != "" {
			http.Redirect(w, r, hubLogin, http.StatusFound)
			return
		}
	}
	http.Redirect(w, r, safeReturnPath(r.URL.Query().Get("to")), http.StatusFound)
}

func (s *Server) hubLoginReturnURL(r *http.Request) string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return ""
	}
	hubURL := strings.TrimRight(strings.TrimSpace(s.deps.Config.HubView().URL), "/")
	if hubURL == "" {
		return ""
	}
	if u, err := url.Parse(hubURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	current := s.oauthPublicOrigin(r) + r.URL.RequestURI()
	q := url.Values{}
	q.Set("redirect", current)
	return hubURL + "/login?" + q.Encode()
}

// authReturnDefault is where /auth/return sends a visitor whose ?to= is
// missing or not a same-origin path.
const authReturnDefault = "/contribute"

// safeReturnPath accepts only a same-origin absolute path: a leading "/",
// not "//" (protocol-relative) or "/\", no scheme, no host, no
// control characters.
func safeReturnPath(to string) string {
	if to == "" || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.HasPrefix(to, "/\\") {
		return authReturnDefault
	}
	if strings.ContainsAny(to, "\r\n\x00") {
		return authReturnDefault
	}
	// A string that starts with a single "/" has no scheme and no authority,
	// so the prefix checks above are the whole same-origin argument; no URL
	// parsing is needed (and none is done, to keep this file's route
	// registrations — cited by line in api-reference.md — where they are).
	return to
}

const maxRequestBodyBytes = 4096

// contributeRegisterRequest is the body POST /api/contribute/register decodes.
// It mirrors the client-side encoders (hivectl's registrationRequest; the
// terminal UI and web send the same fields); the wire-mirror parity gate
// holds hivectl's copy in step. force and invite are hub-only surfaces no
// hivectl register call sends, which the gate's baseline records.
type contributeRegisterRequest struct {
	GitHubUsername string `json:"github_username"`
	Force          bool   `json:"force"`
	// Invite is an optional trusted invite token (issue #2598). When present
	// and valid, the new profile records who invited them (InvitedBy). It
	// NEVER changes the tier — an invitee always joins as "newcomer".
	Invite string `json:"invite,omitempty"`
	// Client optionally names the tool the registration came through
	// (#24544). Kept raw so a malformed value is stored as "unknown"
	// instead of failing the decode — registration never fails on it.
	Client json.RawMessage `json:"client,omitempty"`
}

func (s *Server) handleContributeRegister(w http.ResponseWriter, r *http.Request) {
	var req contributeRegisterRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	username := strings.TrimSpace(req.GitHubUsername)
	if username == "" || !isValidUsername(username) {
		jsonError(w, "Invalid github_username", http.StatusBadRequest)
		return
	}
	// A GitHub App, bot, or synthetic test/probe login is never a newcomer
	// contributor. Reject it here so it never becomes a profile record; the
	// boot-time quarantine cleans up any that predate this guard. A login
	// with a bare "bot" segment is accepted when GitHub reports a User
	// account: an agent run under its own GitHub user (#24354).
	refused, confirmedAccountType, lookupErr := contributorLoginCheck(username)
	if refused {
		if lookupErr != nil {
			s.logger.Warn("contributor registration: GitHub account type check failed", "username", username, "error", lookupErr)
			jsonError(w, "could not confirm the GitHub account type for github_username — retry shortly", http.StatusServiceUnavailable)
			return
		}
		jsonError(w, "github_username may not be a bot, app, or test account", http.StatusBadRequest)
		return
	}

	const maxContributors = 500
	if len(listContributorProfiles()) >= maxContributors {
		jsonError(w, "contributor registration full — contact the hive administrator", http.StatusServiceUnavailable)
		return
	}

	existing, _ := loadContributorProfile(username)
	if existing != nil {
		if existing.TrustTier == "revoked" {
			jsonError(w, "Account revoked — contact the hive administrator to reinstate", http.StatusForbidden)
			return
		}
		// SECURITY: this endpoint is unauthenticated (username is self-asserted),
		// so it must NEVER reissue and return an existing contributor's token —
		// that was an account-takeover primitive (POST any known username with
		// force:true → receive their live token). Reissuing requires proving you
		// own the GitHub account, which POST /api/contribute/reissue-token does
		// (it validates a GitHub token). The legacy force:true flag is ignored.
		_ = req.Force
		jsonResponse(w, map[string]string{
			"contributor_id": existing.ContributorID,
			"message":        "Already registered — to rotate your token, POST /api/contribute/reissue-token with Authorization: Bearer <your GitHub token>",
		})
		return
	}

	profile, token := createContributorProfile(username, s.contributorTokenPolicy())
	profile.GitHubAccountType = confirmedAccountType
	profile.RegisteredVia = parseRegistrationClient(req.Client)

	// Attribution (issue #2598): if a valid trusted invite token accompanies the
	// registration, record who invited them. This is attribution ONLY — the tier
	// is still "newcomer" from createContributorProfile; an invite never elevates.
	// A missing/expired/tampered token is silently ignored (plain self-register).
	if inviter := verifyInviteToken(req.Invite, time.Now()); inviter != "" && inviter != username {
		profile.InvitedBy = inviter
		s.logger.Info("contributor registered via trusted invite", "username", username, "invited_by", inviter)
		// A redeemed invite is the first real relationship between two
		// contributors, so it is also the first entry in both dossiers'
		// Collaborators zone. Recorded after the profile is saved below.
		defer recordCollaboration(username, inviter, collabHowInvite, time.Now())
	}

	s.logger.Info("contributor registered", "username", username, "id", profile.ContributorID)

	// Clear plaintext token from disk — only the hash is needed for auth
	profile.TokenPlain = ""
	_ = saveContributorProfile(profile)

	jsonResponse(w, map[string]string{
		"contributor_id":     profile.ContributorID,
		"registration_token": token,
		"message":            "Registered successfully — save this token, it cannot be recovered",
	})
}

// resolveViewerUsername returns the GitHub username of the logged-in caller as
// the server sees it, mirroring handleGHUserAuthStatus: a per-user session first
// (direct-route spokes), then the hub-injected X-Hive-User header (hub-proxied),
// then the persisted owner token (single-owner spokes). Returns "" if the caller
// is anonymous. This is the SERVER-SIDE identity — it is not client-supplied, so
// the trust gate below cannot be spoofed by a request body.
//
// The owner-token fallback is ONLY for a single-owner spoke, where the one
// person who can reach the dashboard is the person who logged in. It must not
// run on a hub-proxied spoke: there the hub's nginx injects X-Hive-User for
// every signed-in visitor, so a request WITHOUT that header is an anonymous
// one — and /api/contribute* is public, so anonymous requests do arrive.
// Falling through handed every such visitor the hub owner's identity, and the
// Operations "Your contribution" panel then showed the owner's totals (300
// worked / 3066 failed on the projectbluefin hive) to anyone who opened the
// page signed out. Same rule handleAuthToken already applies.
func (s *Server) resolveViewerUsername(r *http.Request) string {
	if sess := s.sessionFromRequest(r); sess != nil {
		// A proven GitHub login link (#19992) is who this person is for
		// contributor features, which are keyed by GitHub login.
		if login := sess.activeGitHubLogin(time.Now()); login != "" {
			return login
		}
		return sess.Username
	}
	if hubUser := r.Header.Get("X-Hive-User"); hubUser != "" {
		return hubUser
	}
	// SECURITY (#7394, residual of #7362): ANY auth boundary makes an absent
	// session/X-Hive-User an anonymous caller — including a dashboard auth
	// token. /api/contribute* is public (isPublicPath), so on a token-protected
	// standalone spoke anonymous internet requests reach this code; the owner
	// fallback must not stand in for them. Same "genuinely open spoke"
	// predicate hubDecisionViewer and paneTailViewer use. The token-protected
	// owner still resolves via the device-flow session checked above.
	if s.directRouteAuthzEnabled() || s.hubProxied() || s.authToken != "" {
		return ""
	}
	tokenData, err := os.ReadFile(userTokenPath)
	if err != nil {
		return ""
	}
	token := strings.TrimSpace(string(tokenData))
	if token == "" {
		return ""
	}
	user, err := github.ValidateTokenCached(token, s.deps.Config.GitHub.OAuthAPIURL())
	if err != nil {
		return ""
	}
	return user.Login
}

// resolveContributeCaller returns the server-verified GitHub identity of the
// caller for contributor mutations, combining the two auth paths already used
// elsewhere in this file:
//   - the session / hub-injected identity (resolveViewerUsername), as the
//     invite handler uses; and
//   - an Authorization: Bearer <gh-token> validated against GitHub, exactly as
//     handleContributeReissueToken does.
//
// It returns "" when the caller is anonymous. The identity is never taken from
// the request body, so it cannot be spoofed by a client. Used to gate the
// register force:true rotation with the same authority as reissue-token (#2610).
func (s *Server) resolveContributeCaller(r *http.Request) string {
	if u := s.resolveViewerUsername(r); u != "" {
		return u
	}
	token := registrationTokenFromAuthorization(r)
	if token == "" {
		return ""
	}
	return validateGitHubToken(token, s.deps.Config.GitHub.OAuthAPIURL())
}

// resolveVerifiedContributorIdentity resolves the caller's GitHub login from a
// source the auth middleware already validated: the X-Hive-User it sets after
// checking the session against the live allowlist or verifying the hub's proxy
// proof, or a GitHub token validated against the API.
//
// It deliberately does NOT read the session cookie itself. These routes are on
// the public /api/contribute prefix, where the middleware (server.go, the
// public-path branch of authenticate) is what applies liveSessionRole and
// clears X-Hive-User for a user removed from a direct-route spoke's
// authorized_users. Re-reading the cookie here would let a revoked user coast
// on a stale session for the rest of its 30-day TTL and still receive
// allowed:true and the queue. The middleware also deletes any inbound
// X-Hive-User before re-setting it only behind a verified proxy proof, so the
// header is trustworthy by the time a handler sees it.
func (s *Server) resolveVerifiedContributorIdentity(r *http.Request) string {
	if user := strings.TrimSpace(r.Header.Get("X-Hive-User")); user != "" {
		return user
	}
	token := registrationTokenFromAuthorization(r)
	if token == "" {
		return ""
	}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return ""
	}
	return validateGitHubToken(token, s.deps.Config.GitHub.OAuthAPIURL())
}

// findContributorByVerifiedLogin resolves a contributor profile ONLY by the
// GitHub login the caller proved they own. findContributor also matches
// ContributorID, which is a public opaque id on contribute payloads; an account
// whose login happens to equal another contributor's id would otherwise inherit
// that profile's trust tier and Clanker grant. The same guard is applied by
// handleContributeContributor (contribute_person.go), and the hazard is noted
// in github_link.go next to contributorIDLikeRE.
func findContributorByVerifiedLogin(login string) *ContributorProfile {
	login = strings.TrimSpace(login)
	if login == "" {
		return nil
	}
	profile := findContributor(login)
	if profile == nil {
		return nil
	}
	if !strings.EqualFold(profile.GitHubUsername, login) {
		return nil
	}
	return profile
}

// auditActionClankerRoleRefused records an HTTP local-Clanker gate refusal so a
// denial can be explained later, the same way the relay path logs and audits a
// rejected role claim.
const auditActionClankerRoleRefused = "clanker-role-refused"

// clankerRefusalGate bounds the log and audit volume these public routes see
// from probing: one row per user, role and reason per minute for an identified
// caller, and one row per minute for ALL anonymous callers together. Anonymous
// callers are audited under "anonymous" rather than skipped, because a refusal
// with no identity is still a refusal an operator may need to explain; their
// key carries nothing the caller controls, so varying the query cannot mint
// fresh keys (or reset the gate's bounded key map) to flood the audit log.
var clankerRefusalGate = &warnGate{interval: time.Minute}

// clankerInvalidRole is logged and audited in place of a caller-supplied role
// that is not a configured agent name. The role-trust query is public, so the
// raw value is unbounded caller input: logging it verbatim would let a caller
// push the rotated audit history out with huge values or forge extra
// key=value pairs into the comma-separated audit detail.
const clankerInvalidRole = "invalid"

var clankerRoleNameRE = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// sanitizeClankerRole returns role when it is a short, plain agent name that is
// configured in cfg.Agents, and clankerInvalidRole otherwise (including when
// the hive config is unavailable).
func (s *Server) sanitizeClankerRole(role string) string {
	if !clankerRoleNameRE.MatchString(role) {
		return clankerInvalidRole
	}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return clankerInvalidRole
	}
	if _, ok := s.deps.Config.Agents[role]; !ok {
		return clankerInvalidRole
	}
	return role
}

// clankerConfigUnavailableReason is the one refusal that reports a hive fault
// rather than the gate deciding, so it is the one refusal logged at Warn.
const clankerConfigUnavailableReason = "hive configuration unavailable: trust state unknown"

func (s *Server) recordClankerGateRefusal(username, role, reason string) {
	if s == nil {
		return
	}
	// Backstop for every caller: whatever reaches the log is a plain name.
	if !clankerRoleNameRE.MatchString(role) {
		role = clankerInvalidRole
	}
	auditUser := username
	gateKey := auditUser + "|" + role + "|" + reason
	if auditUser == "" {
		auditUser = "anonymous"
		gateKey = auditUser
	}
	if _, ok := clankerRefusalGate.allow(gateKey, time.Now()); !ok {
		return
	}
	if s.logger != nil {
		// Info, not Warn (hivecommons/hive#25104): a refusal is the gate
		// working as designed (an anonymous probe, no profile, no grant),
		// and the audit row below is its durable record. At Warn the slog
		// feed filed anonymous probes of these public routes fleet-wide as
		// unclassified_error_repeated (7 in 10m on one hive). Only a missing
		// hive config, which is a hub fault, stays at Warn.
		level := slog.LevelInfo
		if reason == clankerConfigUnavailableReason {
			level = slog.LevelWarn
		}
		s.logger.Log(context.Background(), level, "[contribute] local Clanker role trust refused",
			"username", auditUser, "role", role, "reason", reason)
	}
	if s.audit != nil {
		s.AuditLog(auditUser, auditActionClankerRoleRefused,
			auditDetail("role", role, "reason", reason), "")
	}
}

// localClankerGate resolves the caller's permission to run a hive agent role in
// a local Clanker from the persisted contributor profile and the live hive
// config on every call. It delegates to the same role admission the contributor
// relay uses, with the stricter Clanker flag set: the role must be permitted in
// hub.clanker_agent_roles and the identity must hold an explicit grant in
// hub.clanker_agent_grants. An unknown profile or config fails closed. Reading
// the profile from disk on each call is what makes a grant removed in the
// dashboard take effect on the next resolution without a hive restart. The
// resolved profile is returned so a caller can answer without reading it again.
func (s *Server) localClankerGate(username, role string) (bool, string, *ContributorProfile) {
	if strings.TrimSpace(username) == "" {
		reason := "caller identity unknown: refusing"
		s.recordClankerGateRefusal("", role, reason)
		return false, reason, nil
	}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		reason := clankerConfigUnavailableReason
		s.recordClankerGateRefusal(username, role, reason)
		return false, reason, nil
	}
	profile := findContributorByVerifiedLogin(username)
	if profile == nil {
		reason := fmt.Sprintf("no contributor profile for %q: trust state unknown", username)
		s.recordClankerGateRefusal(username, role, reason)
		return false, reason, nil
	}
	// A hub value is only a carrier for the server's config here; the
	// constructor is deliberately not used, so no background goroutines or
	// contributor ledgers are created per request.
	h := &ContributeWSHub{server: s, logger: s.logger}
	allowed, reason := h.roleClaimAllowedForRunner(&ContributorConnection{profile: profile}, role, true)
	if !allowed {
		s.recordClankerGateRefusal(username, role, reason)
	}
	return allowed, reason, profile
}

// clankerGrantMaxRunners returns the runner cap on username's grant for role,
// or 0 when there is no config, no grant, or no cap.
func (s *Server) clankerGrantMaxRunners(username, role string) int {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return 0
	}
	return s.deps.Config.HubView().ClankerAgentGrantMaxRunners(username, role)
}

// handleContributeRoleTrust serves GET /api/contribute/role-trust?role=<role>: a
// preflight a local Clanker runner makes BEFORE starting any worker. It answers
// the stricter Clanker question (hub.clanker_agent_roles plus an explicit
// hub.clanker_agent_grants entry, at or above the role's trust tier) from the
// live contributor store. It is a status read, so it returns 200 with
// allowed=false plus a reason rather than a 403 that a hosted ingress
// custom-error page could swallow; the runner must treat anything but
// allowed=true as a refusal.
func (s *Server) handleContributeRoleTrust(w http.ResponseWriter, r *http.Request) {
	rawRole := normalizeAgentRole(r.URL.Query().Get("role"))
	// Only a configured agent name is ever echoed, logged, audited or passed
	// to the gate (whose refusal reasons quote the role). An empty role is
	// left empty so the gate can give its own "must name a role" reason.
	role := rawRole
	if role != "" {
		role = s.sanitizeClankerRole(rawRole)
	}
	resp := map[string]any{
		"role":    role,
		"allowed": false,
		// is_owner is always present and a boolean so a runner can read it
		// without a missing-key case; only a resolved caller can make it
		// true.
		"is_owner": false,
	}
	username := s.resolveVerifiedContributorIdentity(r)
	if username == "" {
		reason := "caller identity unknown: sign in or present a GitHub token; refusing"
		s.recordClankerGateRefusal("", role, reason)
		resp["reason"] = reason
		jsonResponse(w, resp)
		return
	}
	resp["github_username"] = username
	// is_owner lets a runner tell that the caller is the hive owner, which
	// is the one exemption from "a reviewer may not review its own work".
	// It is the explicit owner check, not the trust tier: a merger who is
	// not an owner answers false here and is still refused as
	// author_self_review if the worker authors the PR.
	resp["is_owner"] = s.isOwnerLogin(username)
	if role != rawRole {
		// Not a configured agent name. Refuse without consulting the gate,
		// so junk can never be evaluated as an agent literally named
		// "invalid".
		reason := "unknown agent role: refusing"
		s.recordClankerGateRefusal(username, role, reason)
		resp["reason"] = reason
		jsonResponse(w, resp)
		return
	}
	allowed, reason, profile := s.localClankerGate(username, role)
	if profile != nil {
		resp["trust_tier"] = profile.TrustTier
	}
	resp["allowed"] = allowed
	// The runner cap is part of the answer, not a separate call: a launcher
	// asks this before starting one more runner. max_runners 0 means no cap.
	// These are informational; `allowed` stays the identity/role answer so a
	// running farm can keep reading it every cycle.
	resp["max_runners"] = s.clankerGrantMaxRunners(username, role)
	resp["running"] = jsonRunnerCount(s, username, role)
	if !allowed {
		resp["reason"] = reason
	}
	jsonResponse(w, resp)
}

// jsonRunnerCount reads the live runner count for one login and role.
func jsonRunnerCount(s *Server, username, role string) int {
	if s == nil || s.contributeHub == nil {
		return 0
	}
	counts := s.clankerRunnerCounts(time.Now())
	return counts[strings.ToLower(strings.TrimSpace(username))][normalizeAgentRole(role)]
}

// handleContributeClankerGrant serves POST /api/contribute/clanker-grant: the
// All agents inspector's owner actions on a not-authorized Clanker row.
//
//	{"login":"alice","role":"scanner","action":"authorize"|"block"}
//
// "authorize" writes the missing grant through the same config path the
// governor hub settings use (hub.clanker_agent_roles plus a
// hub.clanker_agent_grants entry for the login, validated with
// ValidateClankerAgentSettings and persisted with saveConfig); "block" removes
// the grant and refuses the runner — every live connection of that login and
// role is closed with the reason, exactly like a governor save that revokes a
// grant. Both take effect immediately via RevalidateClankerAgents /
// RefuseClankerRunners. OWNER-ONLY: the row's actions are rendered for the
// owner, and the endpoint enforces the same gate, so a non-owner can see the
// not-authorized state but never act on it. The client refreshes from the hub
// after the call; this handler never answers with the new roster itself.
func (s *Server) handleContributeClankerGrant(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		Login  string `json:"login"`
		Role   string `json:"role"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid clanker-grant JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	login := strings.TrimSpace(req.Login)
	role := normalizeAgentRole(req.Role)
	// The action verb is not a role name: parse it with the plain string
	// helpers rather than the role-named normalizer.
	action := strings.TrimSpace(req.Action)
	if !strings.EqualFold(action, "authorize") && !strings.EqualFold(action, "block") {
		jsonError(w, "action must be authorize or block", http.StatusBadRequest)
		return
	}
	action = strings.ToLower(action)
	cfg := s.laneConfig()
	if cfg == nil {
		jsonError(w, "hive configuration unavailable", http.StatusInternalServerError)
		return
	}
	// Only a role the hub can resolve is ever stored, echoed or audited:
	// AgentRoleConfigured (the same AgentForRole resolution the relay
	// admission and the config validation apply, so a role an agent carries
	// under its Role field authorizes as well as its literal key) or the
	// hive-doctor role, which needs no agents entry. The bounded role-name
	// shape and the supervisor refusal still apply to all of them.
	resolvable := clankerRoleNameRE.MatchString(role) &&
		role != config.ClankerRoleSupervisor &&
		(cfg.AgentRoleConfigured(role) || role == clankerDoctorRole)
	if login == "" || role == "" || !resolvable {
		jsonError(w, "a Clanker grant needs a login and a configured agent role", http.StatusBadRequest)
		return
	}
	// One held update of the hub block: the grant list is read, checked and
	// replaced with no other writer able to publish in between
	// (config/hub_lock.go).
	hubUpdate := cfg.BeginHubUpdate()
	defer hubUpdate.Abort()
	prevRoles := hubUpdate.Hub.ClankerAgentRoles
	prevGrants := hubUpdate.Hub.ClankerAgentGrants
	switch action {
	case "authorize":
		roles := append([]string(nil), prevRoles...)
		if !hubUpdate.Hub.ClankerAgentRoleSet()[role] {
			roles = append(roles, role)
		}
		grants := append([]config.ClankerAgentGrant(nil), prevGrants...)
		if !hubUpdate.Hub.HasClankerAgentGrant(login, role) {
			grants = append(grants, config.ClankerAgentGrant{Login: login, Role: role})
		}
		if err := cfg.ValidateClankerAgentSettings(roles, grants); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		hubUpdate.Hub.ClankerAgentRoles = normalizeClankerAgentRoles(roles)
		hubUpdate.Hub.ClankerAgentGrants = normalizeClankerAgentGrants(grants)
	case "block":
		grants := make([]config.ClankerAgentGrant, 0, len(prevGrants))
		for _, grant := range prevGrants {
			if strings.EqualFold(strings.TrimSpace(grant.Login), login) && normalizeAgentRole(grant.Role) == role {
				continue
			}
			grants = append(grants, grant)
		}
		if err := cfg.ValidateClankerAgentSettings(prevRoles, grants); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		hubUpdate.Hub.ClankerAgentGrants = normalizeClankerAgentGrants(grants)
	}
	// Persist synchronously and roll back on refusal, like the governor hub
	// save: the caller must never be told "updated" while the config still
	// holds the old grant.
	hubUpdate.Commit()
	if err := s.saveConfig(); err != nil {
		hubUpdate.Rollback()
		jsonError(w, "saving config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "config_clanker_grant", auditDetail("section", "hub", "action", action, "login", login, "role", role), "")
	s.refreshAndPersist()
	if s.contributeHub != nil {
		// A block refuses the runner NOW, whatever path it connected by:
		// the Clanker path is closed by the re-validate below, and any
		// ordinary relay still holding the role is closed with the reason.
		if action == "block" {
			s.contributeHub.RefuseClankerRunners(login, role, "Clanker grant removed by the hive owner")
		}
		s.contributeHub.RevalidateClankerAgents()
	}
	okResponse(w, map[string]string{"status": "updated"})
}

// handleContributeReviewQueue serves GET /api/contribute/review-queue: the same
// ranked review queue as GET /api/review/queue, but reachable by a local
// Clanker runner that authenticates with a GitHub token instead of a dashboard
// session. The hive refuses the queue to any identity without an explicit
// Clanker grant for the reviewer role, so an untrusted runner cannot obtain
// work even though the /api/contribute prefix is public at the middleware.
func (s *Server) handleContributeReviewQueue(w http.ResponseWriter, r *http.Request) {
	username, failure := s.resolveVerifiedContributorIdentityDetail(r)
	if username == "" {
		s.recordClankerGateRefusal("", "reviewer", "GitHub identity required to read the reviewer queue")
		refuseUnverifiedGitHubIdentity(w, failure, "GitHub identity required to read the reviewer queue")
		return
	}
	if allowed, reason, _ := s.localClankerGate(username, "reviewer"); !allowed {
		jsonError(w, "reviewer role not permitted: "+reason, http.StatusForbidden)
		return
	}
	s.handleReviewQueue(w, r)
}

// handleContributeInvite mints a trusted, attributed invite link (issue #2598).
// It resolves the caller's identity server-side, loads their contributor
// profile, and requires their trust tier to be trusted, merger, or advisor — a newcomer,
// contributor, or anonymous caller gets 403. The returned token encodes the
// inviter so that whoever registers via the link is attributed to them while
// still joining as a plain newcomer (the register path never elevates tier).
func (s *Server) handleContributeInvite(w http.ResponseWriter, r *http.Request) {
	username := s.resolveViewerUsername(r)
	if username == "" {
		jsonError(w, "Sign in with GitHub to invite someone to contribute.", http.StatusUnauthorized)
		return
	}
	profile, _ := loadContributorProfile(username)
	if profile == nil {
		jsonError(w, "You need a contributor profile on this hive before you can invite others.", http.StatusForbidden)
		return
	}
	if !inviteTrustTiers[profile.TrustTier] {
		jsonError(w, "Only trusted, merger, or advisor contributors can invite others. Keep shipping to earn trust.", http.StatusForbidden)
		return
	}

	token := mintInviteToken(username, time.Now())
	// Build a shareable /contribute onboarding link carrying the invite token.
	// Same-origin only; the client just copies/shares it (no external fetch).
	scheme := "https"
	if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
		scheme = "http"
	}
	origin := scheme + "://" + r.Host
	inviteURL := origin + "/contribute/onboarding?invite=" + token

	s.logger.Info("trusted invite link minted", "inviter", username, "tier", profile.TrustTier)
	jsonResponse(w, map[string]any{
		"invite_url": inviteURL,
		"invite":     token,
		"inviter":    username,
		"expires_in": int(inviteTokenTTL.Seconds()),
	})
}

// reissueContributorToken generates a new registration token for an existing
// contributor, invalidating the previous one. Returns the new plaintext token.
// handleContributeReissueToken lets a contributor recover access by proving
// ownership of their GitHub identity. Requires Authorization: Bearer <gh-token>.
func (s *Server) handleContributeReissueToken(w http.ResponseWriter, r *http.Request) {
	// Authenticate via GitHub personal access token
	token := r.Header.Get("Authorization")
	if strings.HasPrefix(token, "Bearer ") {
		const bearerPrefixLen = 7 // len("Bearer ")
		token = token[bearerPrefixLen:]
	} else if strings.HasPrefix(token, "token ") {
		const tokenPrefixLen = 6 // len("token ")
		token = token[tokenPrefixLen:]
	} else {
		token = ""
	}

	// A rejected token is 401; a rate-limited check is 429 with Retry-After.
	username, failure := validateGitHubTokenDetail(token, s.deps.Config.GitHub.OAuthAPIURL())
	if username == "" {
		refuseUnverifiedGitHubIdentity(w, failure, "Invalid or missing GitHub token. Use: Authorization: Bearer <gh-personal-access-token>")
		return
	}

	profile, _ := loadContributorProfile(username)
	if profile == nil {
		jsonError(w, "Not registered as a contributor — register first via POST /api/contribute/register", http.StatusNotFound)
		return
	}
	if profile.TrustTier == "revoked" {
		jsonError(w, "Account revoked — contact the hive administrator to reinstate", http.StatusForbidden)
		return
	}

	newToken := reissueContributorToken(profile, s.contributorTokenPolicy())
	if newToken == "" {
		jsonError(w, "Token update failed; retry reissue-token", http.StatusConflict)
		return
	}
	s.logger.Info("contributor token reissued via GitHub auth", "username", username, "id", profile.ContributorID)

	jsonResponse(w, map[string]string{
		"contributor_id":     profile.ContributorID,
		"registration_token": newToken,
		"message":            "Token reissued — save this new token, it replaces the previous one",
	})
}

func (s *Server) handleContributeStatus(w http.ResponseWriter, r *http.Request) {
	profiles := listContributorProfiles()
	active := 0
	actionable, candidates := 0, 0
	// #19078: candidates is the contributor-workable candidate count;
	// candidatesRaw is the old raw scanner population, kept under an explicit
	// name for callers that read it. Umbrella and owner-only issues are
	// counted separately and are never offered to a contributor.
	candidatesRaw, umbrella, humanOnly := 0, 0, 0
	if s.contributeHub != nil {
		active = s.contributeHub.ActiveCount()
		// "Actionable" is the work a contributor can actually be offered, not the
		// scanner's raw candidate population. Reuse the same admission sweep as the
		// queue/assignment projection so disabled repositories, holds, cooldowns,
		// dependency gates, in-flight work and configured filters cannot make this
		// endpoint advertise work that the relay will reject as no_matching_work.
		snap := s.contributeHub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldNone)
		actionable = snap.offerableTotal
		candidates = snap.candidateTotal
		candidatesRaw = snap.candidateRawTotal
		umbrella = snap.umbrellaTotal
		humanOnly = snap.humanOnlyTotal
	} else {
		// Defensive fallback for partially constructed test/embedding servers. A
		// production route always has a contribute hub after registration.
		s.statusMu.RLock()
		if s.status != nil {
			for _, repo := range s.status.Repos {
				candidates += len(repo.ActionableIssues)
			}
			candidatesRaw = candidates
		}
		s.statusMu.RUnlock()
	}
	// #2567: identify WHICH surface answered. The Hub discovery front door and a
	// selected spoke both serve this exact handler with disjoint-looking payloads
	// and, until now, no discriminator — a wrong-base-URL request returned 200 and
	// looked valid. Add a "surface" discriminator plus the protocol/api version and
	// the served git SHA so a client can tell hub from spoke and a wrong URL fails
	// LOUDLY (identifiable) instead of silently. All fields are ADDITIVE — existing
	// consumers of the four fields above are unaffected. Also mirror the protocol
	// version in a response header for cheap client-side checks.
	w.Header().Set("X-Hive-Contribute-Protocol", contributorProtocolVersion)
	jsonResponse(w, map[string]any{
		"hub":                 "online",
		"active_contributors": active,
		"total_registered":    len(profiles),
		"actionable_items":    actionable,
		// Additive compatibility field for callers that need scanner health or want
		// to explain why admission reduced the raw population. This is deliberately
		// not named actionable: candidates may still be disabled or filtered out.
		"candidate_items": candidates,
		// #19078: umbrella / tracker issues and owner-only issues are not
		// contributor work. They stay actionable for the owner and the hive and
		// are counted here, outside actionable_items and candidate_items.
		// candidate_items_raw is the pre-exclusion scanner population.
		"umbrella_items":      umbrella,
		"human_only_items":    humanOnly,
		"candidate_items_raw": candidatesRaw,
		"surface":             s.contributeSurface(),
		"api_version":         contributorProtocolVersion,
		"served_sha":          versionShort,
		"announcement":        s.activeContributeAnnouncement(),
		"help_links":          s.contributeHelpLinks(),
		// #13458: the relay audit level this hive asks contributors to share,
		// shown on /contribute before setup. "" requests nothing.
		"audit_share_requested": s.contributeAuditShareRequest(),
		// #24543: the owner's project.description, "" when unset. A hive sends
		// it with actionable_items to its hub's register/heartbeat.
		"description": s.hiveDescription(),
	})
}

// contributeRepository is one contribution-eligible repository advertised by
// GET /api/contribute/repositories (hivecommons/hive#12805). ID is the
// canonical "{forge}/{host}/{owner}/{name}" a relay names in repo_scope.
type contributeRepository struct {
	ID       string `json:"id"`
	Forge    string `json:"forge"`
	Host     string `json:"host"`
	FullName string `json:"full_name"`
}

// contributeMonitoredRepo is one repository the hub monitors, as the
// contribute catalog reads it.
type contributeMonitoredRepo struct{ name, full string }

// contributeMonitoredRepos returns the hub's monitored repositories: the
// status snapshot selection reads, or before the first snapshot the configured
// project repos, qualified with the org exactly as buildRepos does.
func (s *Server) contributeMonitoredRepos() ([]contributeMonitoredRepo, *config.Config) {
	var repos []contributeMonitoredRepo
	s.statusMu.RLock()
	if s.status != nil {
		for _, r := range s.status.Repos {
			repos = append(repos, contributeMonitoredRepo{name: r.Name, full: r.Full})
		}
	}
	s.statusMu.RUnlock()

	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	if repos == nil && cfg != nil {
		for _, name := range cfg.Project.Repos {
			full := name
			if !strings.Contains(name, "/") {
				full = cfg.Project.Org + "/" + name
			}
			repos = append(repos, contributeMonitoredRepo{name: name, full: full})
		}
	}
	return repos, cfg
}

// contributeRefusedRepository is one monitored repository the contribute
// catalog does not offer, with the reason (hivecommons/hive#20414). Without
// it a refused repository left no trace in GET /api/contribute/repositories,
// so a Forgejo-only hive showed an empty catalog and no reason for it.
type contributeRefusedRepository struct {
	Forge    string `json:"forge"`
	Host     string `json:"host,omitempty"`
	FullName string `json:"full_name"`
	// Reason is the same filter name a relay's no_task reports:
	// unsupported_forge or disabled_repo.
	Reason string `json:"reason"`
}

// contributeRefusedRepositories lists the monitored repositories
// contributeEligibleRepositories leaves out, each with its reason.
func (s *Server) contributeRefusedRepositories() []contributeRefusedRepository {
	repos, cfg := s.contributeMonitoredRepos()
	out := make([]contributeRefusedRepository, 0)
	if cfg == nil {
		return out
	}
	disabled := cfg.HubView().DisabledRepos
	seen := make(map[string]bool, len(repos))
	for _, r := range repos {
		full := strings.Trim(strings.TrimSpace(r.full), "/")
		if full == "" || !strings.Contains(full, "/") || seen[strings.ToLower(full)] {
			continue
		}
		forge := cfg.ForgeKindForRepo(full)
		host := ""
		if u, err := url.Parse(cfg.ForgeURLForRepo(full)); err == nil {
			host = strings.ToLower(u.Host)
		}
		_, _, _, eligible := contributorRepoIdentity(cfg, full)
		reason := ""
		switch {
		case !eligible:
			reason = contributorRepoRefusal(cfg, full)
		case config.RepoMatchesAny(r.full, r.name, disabled):
			reason = filterDisabledRepo
		default:
			continue
		}
		seen[strings.ToLower(full)] = true
		out = append(out, contributeRefusedRepository{Forge: forge, Host: host, FullName: full, Reason: reason})
	}
	return out
}

// contributeEligibleRepositories lists the repositories contributors may be
// offered work from: the hub's monitored repositories minus hub.disabled_repos,
// matched with the same RepoMatchesAny rule selectTask applies. The monitored set
// is the status snapshot selection reads; before the first snapshot it is the
// configured project repos, qualified with the org exactly as buildRepos does.
func (s *Server) contributeEligibleRepositories() []contributeRepository {
	repos, cfg := s.contributeMonitoredRepos()

	var disabled []string
	if cfg != nil {
		disabled = cfg.HubView().DisabledRepos
	}
	out := make([]contributeRepository, 0, len(repos))
	seen := make(map[string]bool, len(repos))
	for _, r := range repos {
		full := strings.Trim(strings.TrimSpace(r.full), "/")
		if full == "" || !strings.Contains(full, "/") {
			continue
		}
		forge, host, _, eligible := contributorRepoIdentity(cfg, full)
		if !eligible {
			continue
		}
		if config.RepoMatchesAny(r.full, r.name, disabled) {
			continue
		}
		id := repoScopeID(forge, host, full)
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, contributeRepository{
			ID:       id,
			Forge:    forge,
			Host:     strings.ToLower(host),
			FullName: full,
		})
	}
	return out
}

// contributorRepoIdentity is shared by the catalog, queue and selector. A
// Forgejo integration must be scoped to this exact repository; a general forge
// credential or an integration for another repository is never sufficient.
func contributorRepoIdentity(cfg *config.Config, repo string) (forge, host, forgeURL string, eligible bool) {
	if cfg == nil || cfg.RepoOnGitHub(repo) {
		host = repoScopeDefaultHost
		if cfg != nil {
			host = cfg.GitHub.Forge()
		}
		return repoScopeDefaultForge, host, "", true
	}
	if cfg.ForgeKindForRepo(repo) != config.ForgeForgejo {
		return "", "", "", false
	}
	if err := forgejoTaskRepoEligible(cfg, repo); err != nil {
		return "", "", "", false
	}
	forgeURL = cfg.ForgeURLForRepo(repo)
	u, err := url.Parse(forgeURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || cfg.CheckForgeTokenHost(repo) != nil {
		return "", "", "", false
	}
	return config.ForgeForgejo, strings.ToLower(u.Host), forgeURL, true
}

// contributorRepoRefusal distinguishes unsupported forges from a Forgejo
// repository that cannot be scoped to a configured integration credential.
func contributorRepoRefusal(cfg *config.Config, repo string) string {
	if cfg != nil && cfg.ForgeKindForRepo(repo) == config.ForgeForgejo {
		return filterMissingForgejoCredential
	}
	return filterUnsupportedForge
}

// handleContributeRepositories serves GET /api/contribute/repositories
// (hivecommons/hive#12805): the contribution-eligible repositories a relay can
// select for its repo_scope. Public and unauthenticated like /status.
func (s *Server) handleContributeRepositories(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, map[string]any{
		"repositories": s.contributeEligibleRepositories(),
		"refused":      s.contributeRefusedRepositories(),
		"generated_at": time.Now().UTC().Format(time.RFC3339),
	})
}

// handleAPIv1Queue serves a paginated page of the offerable ready-work set
// (the same population /api/v1/status counts as actionable_items), so a
// downstream consumer can enumerate the full backlog instead of only the
// unpaginated /api/contribute/queue slice (hivecommons/hive#6537). Auth and
// the contributor allowlist are already enforced by handleAPIv1 before this
// is reached.
func (s *Server) handleAPIv1Queue(w http.ResponseWriter, r *http.Request) {
	limit := readyQueueDefaultLimit
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			jsonError(w, "invalid limit: must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = n
	}
	offset := 0
	if v := strings.TrimSpace(r.URL.Query().Get("offset")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			jsonError(w, "invalid offset: must be a non-negative integer", http.StatusBadRequest)
			return
		}
		offset = n
	}
	items, total := []ReadyQueueItem{}, 0
	if s.contributeHub != nil {
		items, total = s.contributeHub.admissionQueueRange(limit, offset, withheldNone)
	}
	jsonResponse(w, map[string]any{
		"queue":    items,
		"total":    total,
		"limit":    limit,
		"offset":   offset,
		"has_more": offset+len(items) < total,
	})
}

// contributeSurface reports which contributor surface this deployment presents
// so the /api/contribute/status response can discriminate the Hub discovery
// front door from a selected spoke (#2567). A hive that sits behind the hub's
// nginx auth-proxy (HubProxied) is a hosted SPOKE; otherwise it is the hub /
// standalone discovery surface. Read-only; derived from existing config, adds no
// new state or configuration.
func (s *Server) contributeSurface() string {
	if s.deps != nil && s.deps.Config != nil && s.deps.Config.Dashboard.HubProxied {
		return surfaceSpoke
	}
	return surfaceHub
}

// handleContributeActivity serves the recent contributor activity feed.
//
// Query params:
//
//	limit — how many of the MOST RECENT events to return. Omitted, non-numeric
//	        or <= 0 returns everything retained.
//
// `limit` used to be accepted and silently ignored: every request returned the
// whole ring whether it asked for 5 or for 300 (kubestellar/hive#5704).
//
// The response reports `retained` and `capacity` alongside the events because
// this feed is a BOUNDED RING and truncating it invisibly produced confidently
// wrong analysis rather than an obvious error — a reader counted one
// contributor's events over what they believed was a full day while actually
// reading a 50-event window shared with every other contributor on the hive.
// Two integers let a caller tell the three cases apart, which no amount of
// looking at the array alone can:
//
//	len(activity) < retained  — this response was cut short by `limit`
//	retained == capacity      — the ring is full, so older events have been
//	                            evicted; this is NOT the hive's full history
//	retained < capacity       — the hive really has produced only this many
//
// Deliberately NOT done here: growing the ring. `capacity` is the honest
// ceiling, and a request above it clamps visibly rather than pretending to
// serve history the hub never kept.
func (s *Server) handleContributeActivity(w http.ResponseWriter, r *http.Request) {
	limit := 0 // 0 = everything retained
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if s.contributeHub == nil {
		jsonResponse(w, map[string]any{
			"activity": []ActivityEntry{},
			"retained": 0,
			"capacity": maxActivityEntries,
		})
		return
	}
	all := s.contributeHub.RecentActivity()
	jsonResponse(w, map[string]any{
		"activity": limitActivity(all, limit),
		"retained": len(all),
		"capacity": maxActivityEntries,
	})
}

// ContributeAdmissionPolicy is a read-only summary of the merge/automation
// posture and the contributor admission filters that ALREADY exist server-side.
// It is surfaced to the Management & Operations tab so an operator can read what
// is configured; it adds no controls and changes nothing.
type ContributeAdmissionPolicy struct {
	Suspended           bool                                   `json:"suspended"`
	TitlesMode          string                                 `json:"titles_mode,omitempty"`
	AuthorsMode         string                                 `json:"authors_mode,omitempty"`
	LabelsMode          string                                 `json:"labels_mode,omitempty"`
	DenyTitles          []string                               `json:"deny_titles,omitempty"`
	DenyAuthors         []string                               `json:"deny_authors,omitempty"`
	DenyLabels          []string                               `json:"deny_labels,omitempty"`
	AllowLabels         []string                               `json:"allow_labels,omitempty"`
	AllowModels         []string                               `json:"allow_models,omitempty"`
	RepoFilters         map[string]config.ContributeRepoFilter `json:"repo_filters,omitempty"`
	RejectUnknownModels bool                                   `json:"reject_unknown_models"`
	MinReasoningEffort  string                                 `json:"min_reasoning_effort,omitempty"`
	RejectUnknownEffort bool                                   `json:"reject_unknown_effort"`
	// ModelNotice is the accepted-models notice contributors see
	// (hivecommons/hive#24110): readable names, effort floor, request link.
	ModelNotice config.ContributeModelNotice `json:"model_notice"`
	// ModelNamesWarning and the /regex/ entries of AllowModels are sent only to a
	// viewer who can edit the hub settings (revealModelAllowlist).
	ModelNamesWarning string `json:"model_names_warning,omitempty"`
	// AllowModelNames is the readable form of the allowlist while it is stored
	// but not enforced, sent only with the full AllowModels (#24637).
	AllowModelNames      []string `json:"allow_model_names,omitempty"`
	SkipAssignedToOthers bool     `json:"skip_assigned_to_others"`
	DisabledTiers        []string `json:"disabled_tiers,omitempty"`
	DisabledRepos        []string `json:"disabled_repos,omitempty"`
	AgentRoleGrantable   []string `json:"agent_role_grantable_roles,omitempty"`
	AgentRoleAssignable  []string `json:"agent_role_assignable_roles,omitempty"`
	AutoPromoteAt        int      `json:"auto_promote_at"`
	TrustedAt            int      `json:"trusted_at"`
}

// buildContributeAdmissionPolicy reads the configured contributor admission
// posture from the hub config. It never mutates config and returns a zero-value
// policy when config is unavailable.
func (s *Server) buildContributeAdmissionPolicy() ContributeAdmissionPolicy {
	p := ContributeAdmissionPolicy{
		AutoPromoteAt: contributorAutoPromoteAt,
		TrustedAt:     contributorTrustedAt,
	}
	if s.deps == nil || s.deps.Config == nil {
		return p
	}
	h := s.deps.Config.HubView()
	p.Suspended = h.ContributeSuspended
	p.TitlesMode = h.ContributeTitlesMode
	p.AuthorsMode = h.ContributeAuthorsMode
	p.LabelsMode = h.ContributeLabelsMode
	p.DenyTitles = h.ContributeDenyTitles
	p.DenyAuthors = h.ContributeDenyAuthors
	p.DenyLabels = h.ContributeDenyLabels
	p.AllowLabels = h.ContributeAllowLabels
	p.AllowModels = h.ContributeDisplayModelPatterns()
	p.RepoFilters = h.ContributeRepoFilters
	p.RejectUnknownModels = h.ContributeRejectUnknownModels
	p.MinReasoningEffort = h.ContributeMinReasoningEffort
	p.RejectUnknownEffort = h.ContributeRejectUnknownEffort
	p.ModelNotice = s.contributeModelNotice()
	p.SkipAssignedToOthers = h.ContributeSkipAssignedToOthers
	p.DisabledTiers = h.DisabledTiers
	p.DisabledRepos = h.DisabledRepos
	p.AgentRoleGrantable = contributorAgentRoleGrantableRoles(s.deps.Config)
	p.AgentRoleAssignable = contributorAgentRoleAssignableRoles(s.deps.Config)
	return p
}

// revealModelAllowlist adds what only a viewer who can edit the hub settings may
// see: the stored allowlist, /regex/ entries included, and the warning that
// contributors cannot see all of it (hivecommons/hive#24561).
func (s *Server) revealModelAllowlist(p *ContributeAdmissionPolicy) {
	if s.deps == nil || s.deps.Config == nil {
		return
	}
	p.AllowModels = s.deps.Config.HubView().ContributeAllowModels
	p.ModelNamesWarning = s.deps.Config.HubView().ContributeModelNamesWarning()
	if !s.deps.Config.HubView().ContributeModelsEnforced() {
		p.AllowModelNames = s.deps.Config.HubView().ContributeAllowlistNames()
	}
}

func contributorAgentRoleAssignableRoles(cfg *config.Config) []string {
	roles := []string{"scanner", "quality", "outreach"}
	if cfg != nil {
		set := cfg.HubView().ContributeDelegatableRoleSet()
		for role := range roleClaimNeedsGrant {
			role = normalizeAgentRole(role)
			if set[role] {
				roles = append(roles, role)
			}
		}
		clankerRoles := cfg.HubView().ClankerAgentRoleSet()
		for role := range ownerAssignableClankerRoles {
			if clankerRoles[role] {
				roles = append(roles, role)
			}
		}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(roles))
	for _, role := range roles {
		role = normalizeAgentRole(role)
		if role == "" || role == "supervisor" || seen[role] {
			continue
		}
		seen[role] = true
		out = append(out, role)
	}
	sort.Strings(out)
	return out
}

func contributorAgentRoleGrantableRoles(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	set := cfg.HubView().ContributeDelegatableRoleSet()
	roles := make([]string, 0, len(set))
	for role := range set {
		role = normalizeAgentRole(role)
		if role == "" || role == "supervisor" || !roleClaimNeedsGrant[role] {
			continue
		}
		roles = append(roles, role)
	}
	sort.Strings(roles)
	return roles
}

// handleContributeFleet serves the read-only fleet/work/policy snapshot that the
// Management & Operations tab hydrates. GET only, no side effects: it surfaces
// the hub's live connection state and the already-configured admission policy.
func (s *Server) handleContributeFleet(w http.ResponseWriter, r *http.Request) {
	// The answer varies by the viewer's role (pane tails, operator messages,
	// the model allowlist are kept or stripped per viewer), and the path is
	// public, so a shared cache must never store one viewer's copy for
	// another. Private, like the stage tracker's answer.
	w.Header().Set("Cache-Control", "private")
	snap := FleetSnapshot{Clankers: []FleetClanker{}, Work: []FleetWorkItem{}}
	// cooldownCount = completed issues still within their cooldown window (held out
	// of the queue); inFlightCount = issues currently held by a live connection.
	// Both are read-only tallies the queue header / Management tab surface (#2649
	// configurable cooldown).
	// heldCount = operator-held issues still in the actionable universe (would be
	// offerable but for the manual hold); the queue header surfaces it as "H on hold".
	cooldownCount, inFlightCount, heldCount := 0, 0, 0
	umbrellaCount, humanOnlyCount := 0, 0
	if s.contributeHub != nil {
		snap = s.contributeHub.FleetSnapshot()
		cooldownCount, inFlightCount = s.contributeHub.CooldownCounts()
		heldCount = s.contributeHub.HeldCount()
		umbrellaCount, humanOnlyCount = s.contributeHub.ExcludedCounts()
	}
	// hivecommons/hive#23606: the hive's own agents holding an issue or PR,
	// as sanitized rows beside the contributor rows. fleetHiveWork copies
	// named fields only, so no prompt, pane or token reaches a row, but a
	// row still names its repo, number and URL. A caller without a dashboard
	// role therefore only sees rows for the hive's public repositories.
	var hiveAllow func(string) bool
	if !s.fleetHiveViewerSeesAllRepos(r) {
		hiveAllow = s.publicRepos().allows
	}
	if hive := s.hiveFleetWork(hiveAllow); len(hive) > 0 {
		snap.Work = append(snap.Work, hive...)
		sort.SliceStable(snap.Work, func(i, j int) bool {
			if snap.Work[i].Repo != snap.Work[j].Repo {
				return snap.Work[i].Repo < snap.Work[j].Repo
			}
			return snap.Work[i].Number < snap.Work[j].Number
		})
	}
	// #7317 item 3: the live pane tail is gated exactly like the stored one on
	// /api/contribute/runs — see paneTailViewer. The snapshot builds it for
	// every viewer (it is a bounded copy, cheap) and this boundary decides who
	// gets it, so the same rule applies whether the contributor is still
	// connected or long gone.
	paneVisible := s.paneTailViewer(r)
	operatorMessageVisible := r.Header.Get("X-Hive-Role") == config.RoleOwner || r.Header.Get("X-Hive-Role") == config.RoleReadWrite
	if !paneVisible || !operatorMessageVisible {
		for i := range snap.Clankers {
			if !paneVisible {
				snap.Clankers[i].PaneTail = nil
			}
			if !operatorMessageVisible {
				snap.Clankers[i].OperatorMessages = nil
			}
		}
	}
	policy := s.buildContributeAdmissionPolicy()
	if paneVisible { // owner or read-write: the viewers who can edit the hub settings
		s.revealModelAllowlist(&policy)
	}
	jsonResponse(w, map[string]any{
		"clankers":          snap.Clankers,
		"work":              snap.Work,
		"policy":            policy,
		"cooldown_count":    cooldownCount,
		"in_flight_count":   inFlightCount,
		"held_count":        heldCount,
		"umbrella_count":    umbrellaCount,
		"human_only_count":  humanOnlyCount,
		"pane_tail_visible": paneVisible,
	})
}

// handleContributeRelayPeers serves the tiny connected-relay list the Settings
// > Extensions tab hydrates (hivecommons/hive#28841): one row per connection
// with the contributor's public name and the relay capabilities they declared,
// and nothing else. GET only, no side effects. It carries strictly less than
// the public fleet snapshot it projects, so it needs no viewer gating.
func (s *Server) handleContributeRelayPeers(w http.ResponseWriter, r *http.Request) {
	peers := []RelayPeerSummary{}
	if s.contributeHub != nil {
		peers = s.contributeHub.RelayPeers()
	}
	jsonResponse(w, map[string]any{"peers": peers})
}

// handleContributeQueue serves the read-only ready-work QUEUE — the admissible
// issues waiting to be picked off, derived from the SAME ActionableIssues set
// selectTask offers from (see ReadyQueue). GET only, public, no side effects. It
// is both a JSON fallback for browsers without EventSource and the same payload
// the SSE "hello" frame carries, so the queue renders even if the stream drops.
func (s *Server) handleContributeQueue(w http.ResponseWriter, r *http.Request) {
	// ?controls=1 adds the stored pinned order and hold set the queue controls
	// edit. They are the controls' own state, so they take the controls' own
	// gate (owner/read-write); without the parameter the GET stays public.
	controls := contributeQueueControlsRequested(r)
	if controls && !s.requireContributorWrite(w, r) {
		return
	}
	queue := []ReadyQueueItem{}
	resp := map[string]any{
		"queue_total": 0,
		"held_total":  0,
		// #19078: the umbrella and owner-only issues withheld from the queue.
		"umbrella_total":   0,
		"human_only_total": 0,
	}
	if s.contributeHub != nil {
		// One snapshot serves the queue and — only when the convergence toggle
		// is in shadow mode (#4246, default off) — the additive withheld /
		// coverage diagnostics from the SAME sweep. With the toggle off the
		// response is exactly the pre-diagnostics payload.
		//
		// #6902 adds an explicit opt-in on top: ?withheld=1 asks for the FULL
		// admission explanation (every gate, not only convergence). It is opt-in
		// precisely so the default payload every existing client already parses
		// stays byte-identical — a queue view that does not render the Withheld
		// section should not pay for it either.
		scope := s.contributeQueueWithheldScope(r)
		snap := s.contributeHub.admissionQueueSnapshot(readyQueueDefaultLimit, scope)
		queue = snap.queue
		resp["queue_total"] = snap.offerableTotal
		resp["held_total"] = snap.heldTotal
		resp["umbrella_total"] = snap.umbrellaTotal
		resp["human_only_total"] = snap.humanOnlyTotal
		if scope.collects() {
			resp["withheld"] = snap.withheld
			resp["admission_coverage"] = snap.coverage
		}
		if scope == withheldAll {
			// The count is of what the sweep RETAINED, which the limit bounds —
			// stated separately from the rendered rows so a truncated list does
			// not read as the whole population.
			resp["withheld_total"] = len(snap.withheld)
		}
	}
	resp["queue"] = queue
	// Label-affinity (#2637): if we can identify the viewer server-side and they
	// have declared label interests, personalise THIS response — tag matching
	// issues and float them to the front for them. Soft signal only: nothing is
	// filtered out, so a viewer with no interests (or none identifiable) gets the
	// exact shared queue. Resolved from session / X-Hive-User (never a client
	// param), so a viewer only ever personalises with their OWN interests.
	if username := s.resolveViewerUsername(r); username != "" {
		if profile := findContributor(username); profile != nil {
			personalizeQueueByInterests(queue, profile.LabelInterests)
			// #23728: mark the rows the assigner would refuse this viewer
			// and keep them off the top, after the interest float.
			s.contributeHub.markQueueNotOffered(queue, profile, time.Now())
			// Echo the viewer's own interests so the Operations tab can render the
			// editor pre-filled without a second round-trip.
			resp["interests"] = profile.LabelInterests
		}
	}
	if controls {
		resp["controls"] = s.contributeQueueControls()
	}
	jsonResponse(w, resp)
}

// maxLabelInterests caps how many label interests one contributor may declare. It
// is generous (a contributor could reasonably follow many hardware/area labels)
// yet bounds a hostile payload so a single profile file cannot be bloated. A
// submission over the cap is truncated, not rejected, so the save still succeeds.
const maxLabelInterests = 64

// maxLabelInterestLen bounds a single label string. GitHub labels are short; this
// is well above any real label yet stops a pathological entry from bloating the
// stored profile. Over-length entries are dropped.
const maxLabelInterestLen = 128

// handleContributeInterests is the contributor-owned read/write for their OWN
// label interests (#2637). GET returns the caller's current interests; PUT
// replaces them. Identity is resolved server-side (session / X-Hive-User / owner
// token / Bearer gh-token) via resolveContributeCaller — NEVER from the body — so
// a contributor can only ever read or write THEIR OWN interests, and an anonymous
// caller gets 401. This is a self-service PREFERENCE, not an operator control, so
// it deliberately does NOT require write-tier; any registered contributor may set
// what work they want surfaced to them.
// handleContributeMe serves the signed-in contributor their OWN contribution
// numbers (#6543): issues worked in the last 24 hours, issues worked all-time,
// how many of those produced a pull request (all-time and, since #7894, in the
// last 24 hours), and how many failed.
//
// Every number here already existed and was already load-bearing — TasksWithPR
// is the auto-promotion currency — but nothing on the Operations page ever
// showed it back to the person who earned it, so "tasks completed" could not be
// told apart from "pull requests shipped". This endpoint changes no schema; it
// reads the persisted profile and the hourly rings.
//
// Identity is resolved server-side (resolveContributeCaller) and there is NO
// username parameter, so the response is always the caller's own record. That
// matters because /api/contribute* is a PUBLIC prefix (isPublicPath): the gate
// has to live in the handler.
func (s *Server) handleContributeMe(w http.ResponseWriter, r *http.Request) {
	username := s.resolveContributeCaller(r)
	if username == "" {
		jsonError(w, "Sign in with GitHub to see your contribution stats.", http.StatusUnauthorized)
		return
	}
	profile := findContributor(username)
	if profile == nil {
		// Signed in, but never registered as a contributor on this hive. That is
		// a NORMAL state — the hive's own owner is routinely in it, having never
		// pointed a contributor agent at their own spoke — not a denial, so it
		// is a 200 with has_profile:false rather than a 403 (#12111). The status
		// matters beyond semantics: on a hosted spoke the hive-contribute
		// Ingress inherits the ingress-nginx controller's global
		// custom-http-errors list, which includes 403, so nginx swallowed the
		// JSON 403 and handed the browser the error backend's HTML as a 200.
		// The card then parsed HTML as JSON and told the owner it had hit a
		// bug. A 2xx is never intercepted, so the empty state always arrives.
		//
		// No counters are included: a reader must not mistake "no record" for
		// "a record of zero". github_username is the caller's own resolved
		// identity, so the card can address them by name.
		jsonResponse(w, map[string]any{
			"github_username": username,
			"has_profile":     false,
		})
		return
	}

	jsonResponse(w, s.contributorSummary(profile, username))
}

// contributorSummary builds the contribution figures for one registered
// contributor: what GET /api/contribute/me serves its owner and, for any login,
// GET /api/contribute/contributor serves the person panel (#24414). One builder
// serves both so the two can never disagree about the same person. username is
// the caller's spelling, used only when the profile stores none.
func (s *Server) contributorSummary(profile *ContributorProfile, username string) map[string]any {
	// The metrics rings are keyed on the profile's STORED github_username, which
	// is the case GitHub first registered. A session can hand us a different case
	// (see findContributor), so key the lookup off the profile, never the caller
	// string, or the 24h figure silently reads as "no history".
	seriesKey := profile.GitHubUsername
	if seriesKey == "" {
		seriesKey = username
	}
	store := s.contributeMetricsStore()
	recent, covered, known := store.userRecent(seriesKey, recentWindowBuckets)
	prRecent, prCovered, prKnown := store.userRecentPR(seriesKey, recentWindowBuckets)
	// The rings can only lose work (a restart before #22187 dropped the
	// unsampled delta), never invent it, so when the durable run log covers the
	// whole window and holds more, it is the truer count: it reconstructs the
	// lost buckets instead of waiting for the wrong window to age out.
	if done, prs, covers := readRecentRunCredits(s.taskRunLogPathOrDefault(), seriesKey,
		time.Now().Add(-recentWindowBuckets*time.Hour)); covers {
		if done > recent {
			recent, covered, known = done, recentWindowBuckets, true
		}
		if prs > prRecent {
			prRecent, prCovered, prKnown = prs, recentWindowBuckets, true
		}
	}

	resp := map[string]any{
		"github_username":      profile.GitHubUsername,
		"has_profile":          true,
		"trust_tier":           profile.TrustTier,
		"eligible_for_trusted": contributorEligibleForTrusted(profile),
		// Same field names as ContributorProfile so a reader of one payload can
		// read the other without a translation table.
		"total_tasks_completed":         profile.TasksCompleted,
		"total_tasks_completed_with_pr": profile.TasksWithPR,
		"total_tasks_failed":            profile.TasksFailed,
		"announcement_dismissed_id":     profile.DismissedContributeAnnouncementID,
		// tasks_completed_24h is the trailing 24 hourly buckets of this
		// contributor's own completion series. window_hours_covered says how much
		// history actually backed that sum, so a page can say "6h of history" on a
		// freshly-started spoke instead of labelling six hours as a day.
		"tasks_completed_24h": recent,
		"window_hours":        recentWindowBuckets,
		"window_hours_covered": func() int {
			if !known {
				return 0
			}
			return covered
		}(),
		// history_available distinguishes "no hourly series for you yet" (the spoke
		// has not rolled up since you registered) from a genuine zero. Without it a
		// brand-new contributor and an idle one look identical.
		"history_available": known,
		// prs_produced_24h is the trailing 24 buckets of this contributor's own
		// PR-producing completions (#7894), the per-hour counterpart of
		// total_tasks_completed_with_pr. It gets its own availability/coverage
		// pair rather than borrowing the completion series': the PR ring is
		// younger, so a spoke upgraded this morning has a day of completion
		// history and a few hours of PR history (none at all until its first
		// post-upgrade rollup), and the tile must say so rather than print a
		// zero labelled "24h".
		"prs_produced_24h": prRecent,
		"pr_window_hours_covered": func() int {
			if !prKnown {
				return 0
			}
			return prCovered
		}(),
		"pr_history_available": prKnown,
	}
	// #24414: the PR-less tile reads the verdict split, never the bare
	// "N shipped no PR" figure that counted runs which found nothing to do, or
	// asked a person, as failures (#24302).
	if split, ok := readNoPRVerdictSplit(s.taskRunLogPathOrDefault(), seriesKey); ok {
		resp["no_pr_split"] = split
	}
	return resp
}

func (s *Server) handleContributeInterests(w http.ResponseWriter, r *http.Request) {
	username := s.resolveContributeCaller(r)
	if username == "" {
		jsonError(w, "Sign in with GitHub to set your label interests.", http.StatusUnauthorized)
		return
	}
	profile := findContributor(username)
	if profile == nil {
		jsonError(w, "You need a contributor profile on this hive before you can set label interests.", http.StatusForbidden)
		return
	}

	if r.Method == http.MethodGet {
		interests := profile.LabelInterests
		if interests == nil {
			interests = []string{}
		}
		jsonResponse(w, map[string]any{"interests": interests})
		return
	}

	// PUT: replace the caller's interests with the submitted (sanitised) set.
	var body struct {
		Interests []string `json:"interests"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		jsonError(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	cleaned := sanitizeLabelInterests(body.Interests)
	profile.LabelInterests = cleaned
	if err := saveContributorProfile(profile); err != nil {
		s.logger.Error("failed to save contributor label interests", "username", username, "error", err)
		jsonError(w, "could not save label interests", http.StatusInternalServerError)
		return
	}
	s.logger.Info("contributor label interests updated", "username", username, "count", len(cleaned))
	jsonResponse(w, map[string]any{"interests": cleaned})
}

// sanitizeLabelInterests normalises a submitted interest list: trims/lower-cases
// each entry (so matching is predictable and case-insensitive), drops blanks and
// over-length entries, de-duplicates while preserving first-seen order, and caps
// the total. It never errors — a hostile or messy payload is cleaned into a safe
// stored set rather than rejected.
func sanitizeLabelInterests(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		n := normalizeLabelInterest(raw)
		if n == "" || len(n) > maxLabelInterestLen {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
		if len(out) >= maxLabelInterests {
			break
		}
	}
	return out
}

// handleContributeOpportunistic serves the read-only OPPORTUNISTIC WORK list
// (#2592): a small, curated set of admissible issues surfaced by a light recency
// heat proxy (see OpportunisticWork). GET only, PUBLIC (the /api/contribute prefix
// is exempt from the read-only block, and this is a read with no side effects), so
// anonymous viewers can SEE the discovery list. The "add to queue" ACTION goes
// through the existing owner/read-write queue-order endpoint, not this read.
func (s *Server) handleContributeOpportunistic(w http.ResponseWriter, r *http.Request) {
	items := []OpportunisticItem{}
	if s.contributeHub != nil {
		items = s.contributeHub.OpportunisticWork(opportunisticDefaultLimit)
	}
	jsonResponse(w, map[string]any{"opportunistic": items})
}

// tierLimitView is one tier's managed-queue caps, rendered readably by the UI.
type tierLimitView struct {
	Tier          string `json:"tier"`
	MaxPerHour    int    `json:"max_per_hour"`
	MaxPerDay     int    `json:"max_per_day"`
	MaxConcurrent int    `json:"max_concurrent"`
}

// limitsTierOrder is the trust progression, so the UI lists tiers newcomer→advisor
// rather than in Go map iteration order (non-deterministic).
var limitsTierOrder = []string{"newcomer", "contributor", "trusted", "merger", "advisor"}

// handleContributeLimits serves the hive's per-tier rate limits (#2595) plus the
// VIEWER's own daily/hourly usage when we can identify them. This makes the managed
// queue's trust-based rate limiting visible and reassuring — real config values only
// (Config.HubView().TierLimits, enforced in selectTask). GET only, PUBLIC (read, no side
// effects). The "you" block is resolved server-side from the session / X-Hive-User
// header — never a client param — so a viewer only ever sees their OWN usage; an
// anonymous viewer gets the tier table with no "you" block.
func (s *Server) handleContributeLimits(w http.ResponseWriter, r *http.Request) {
	var tiers []tierLimitView
	limitMap := map[string]config.TierRate{}
	if s.deps != nil && s.deps.Config != nil && s.deps.Config.HubView().TierLimits != nil {
		limitMap = s.deps.Config.HubView().TierLimits
	}
	for _, t := range limitsTierOrder {
		if tr, ok := limitMap[t]; ok {
			tiers = append(tiers, tierLimitView{Tier: t, MaxPerHour: tr.MaxPerHour, MaxPerDay: tr.MaxPerDay, MaxConcurrent: tr.MaxConcurrent})
		}
	}
	for name, tr := range limitMap {
		known := false
		for _, t := range limitsTierOrder {
			if t == name {
				known = true
				break
			}
		}
		if !known {
			tiers = append(tiers, tierLimitView{Tier: name, MaxPerHour: tr.MaxPerHour, MaxPerDay: tr.MaxPerDay, MaxConcurrent: tr.MaxConcurrent})
		}
	}

	resp := map[string]any{"tiers": tiers}

	username := ""
	if sess := s.sessionFromRequest(r); sess != nil {
		username = sess.Username
	} else if hu := r.Header.Get("X-Hive-User"); hu != "" {
		username = hu
	}
	if username != "" {
		profile := findContributor(username)
		tier := "newcomer"
		identity := username
		if profile != nil {
			if profile.TrustTier != "" {
				tier = profile.TrustTier
			}
			if profile.ContributorID != "" {
				identity = profile.ContributorID
			}
		}
		you := map[string]any{"username": username, "tier": tier}
		if s.contributeHub != nil {
			hour, day := s.contributeHub.rateWindowCounts(identity, time.Now())
			you["used_hour"] = hour
			you["used_day"] = day
		}
		if tr, ok := limitMap[tier]; ok {
			you["max_per_hour"] = tr.MaxPerHour
			you["max_per_day"] = tr.MaxPerDay
			you["max_concurrent"] = tr.MaxConcurrent
		}
		resp["you"] = you
	}
	jsonResponse(w, resp)
}

// maxQueueOrderKeys caps how many priority keys the operator override may carry.
// It is well above readyQueueDefaultLimit (the whole visible queue could be
// pinned) yet bounds a pathological / hostile payload so it can neither bloat
// hive.yaml nor slow the per-selectTask ordering lookup.
const maxQueueOrderKeys = 512

// queueOrderKeyPattern validates one "owner/repo#number" priority key. Keeping the
// stored override to well-formed keys means a malformed entry can never match a
// candidate (it would simply be a permanent no-op) and keeps hive.yaml clean.
var queueOrderKeyPattern = regexp.MustCompile(`^[^\s/#]+/[^\s/#]+#[0-9]+$`)

// handleContributeQueueOrder persists the OPERATOR PRIORITY OVERRIDE for the
// ready-work queue — the ordered "owner/repo#number" list the operator produced by
// dragging queue rows on the Operations tab. It is a CONTROL, so it is owner/read-
// write ONLY, enforced server-side by requireContributorWrite (a read/anon caller
// gets 403). It stores the order into Config.HubView().ContributeQueueOrder through the
// SAME refreshAndPersist path the Governor Hub admission settings use, so it
// survives restart. The override only changes OFFER PRIORITY: ReadyQueue and
// selectTask both apply it AFTER their admission/cooldown/disabled/in-flight
// exclusions, so a pinned issue that is filtered out or stale is skipped, never
// resurrected. It never bypasses any filter.
func (s *Server) handleContributeQueueOrder(w http.ResponseWriter, r *http.Request) {
	if !s.requireContributorWrite(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var body struct {
		Order []string `json:"order"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		jsonError(w, "invalid request", http.StatusBadRequest)
		return
	}
	if len(body.Order) > maxQueueOrderKeys {
		jsonError(w, "too many queue-order keys", http.StatusBadRequest)
		return
	}
	// Sanitise: keep only well-formed, unique keys, preserving the operator's order.
	// A malformed or duplicate key is dropped rather than rejected so a partially
	// stale UI payload still persists the good keys.
	seen := make(map[string]struct{}, len(body.Order))
	cleaned := make([]string, 0, len(body.Order))
	for _, k := range body.Order {
		k = strings.TrimSpace(k)
		if k == "" || !queueOrderKeyPattern.MatchString(k) {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		cleaned = append(cleaned, k)
	}
	s.deps.Config.UpdateHub(func(h *config.HubConfig) { h.ContributeQueueOrder = cleaned })
	s.auditFromRequest(r, "contribute_queue_order", auditDetail("keys", strconv.Itoa(len(cleaned))), "")
	s.refreshAndPersist()
	s.logger.Info("contribute queue order updated", "keys", len(cleaned))
	jsonResponse(w, map[string]any{"ok": true, "order": cleaned})
}

// maxQueueHoldKeys caps how many issues the operator may hold at once. Mirrors
// maxQueueOrderKeys: generous (the whole visible queue could conceivably be
// parked) yet bounds a hostile payload so the hold set can neither bloat hive.yaml
// nor slow the per-selectTask membership lookup.
const maxQueueHoldKeys = 512

// maxQueueHoldReasonLen bounds the OPTIONAL operator note stored with a hold so a
// stored reason can never balloon hive.yaml. A hold reason is a short annotation
// (why this issue is parked), not free-form prose, so a compact cap is plenty; an
// over-long note is truncated rather than rejected (the hold itself must still succeed).
const maxQueueHoldReasonLen = 200

// handleContributeQueueHold toggles the OPERATOR HOLD on one ready-work issue.
// A held issue is parked INDEFINITELY — never offered — until the operator Resumes
// it; this is DISTINCT from the time-based cooldown, which self-clears. It is a
// CONTROL, so owner/read-write ONLY, gated exactly like handleContributeQueueOrder
// via requireContributorWrite (a read/anon caller gets 403). The hold set lives in
// Config.HubView().ContributeQueueHold and persists through the SAME refreshAndPersist
// path as ContributeQueueOrder, so it survives restart. Body:
// {"key":"owner/repo#number","held":true|false} — held=true adds the key, false
// removes it. The key MUST be the canonical "owner/repo#number" form (validated
// against the same queueOrderKeyPattern) so it matches selectTask's exclusion key
// exactly (the #2648 class of silent miss).
func (s *Server) handleContributeQueueHold(w http.ResponseWriter, r *http.Request) {
	if !s.requireContributorWrite(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var body struct {
		Key  string `json:"key"`
		Held bool   `json:"held"`
		// Reason is an OPTIONAL short operator note explaining WHY the issue is being
		// parked, surfaced in the on-hold badge tooltip. Ignored when held=false (the
		// reason is dropped alongside the key on resume). Empty means "no note" — the
		// badge falls back to its generic text, so holding without a reason is unchanged.
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		jsonError(w, "invalid request", http.StatusBadRequest)
		return
	}
	key := strings.TrimSpace(body.Key)
	if key == "" || !queueOrderKeyPattern.MatchString(key) {
		jsonError(w, "invalid issue key", http.StatusBadRequest)
		return
	}
	// Bound the note so a stored reason can never balloon the persisted config.
	reason := strings.TrimSpace(body.Reason)
	if len(reason) > maxQueueHoldReasonLen {
		reason = reason[:maxQueueHoldReasonLen]
	}
	// Rebuild the hold set: drop the target key (and any malformed/duplicate
	// stragglers) first, then re-add it when held=true. This keeps the stored list
	// well-formed and unique regardless of prior state, and makes the toggle
	// idempotent (holding an already-held issue, or resuming an already-free one, is
	// a clean no-op that still persists the canonical set).
	seen := make(map[string]struct{})
	cleaned := make([]string, 0, len(s.deps.Config.HubView().ContributeQueueHold)+1)
	for _, k := range s.deps.Config.HubView().ContributeQueueHold {
		k = strings.TrimSpace(k)
		if k == "" || k == key || !queueOrderKeyPattern.MatchString(k) {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		cleaned = append(cleaned, k)
	}
	if body.Held {
		if len(cleaned) >= maxQueueHoldKeys {
			jsonError(w, "too many held issues", http.StatusBadRequest)
			return
		}
		cleaned = append(cleaned, key)
	}
	s.deps.Config.UpdateHub(func(h *config.HubConfig) { h.ContributeQueueHold = cleaned })
	// Maintain the OPTIONAL parallel reason map (#queue-hold-reason). On hold=true with
	// a non-empty note, store it under the canonical key; on hold=false (resume) or an
	// empty note, drop any prior entry. Prune to the current held set so a reason can
	// never outlive its hold. Built fresh each write (nil-safe) so it stays well-formed.
	reasons := pruneQueueHoldReasons(s.deps.Config.HubView().ContributeQueueHoldReasons, cleaned)
	if body.Held && reason != "" {
		reasons[key] = reason
	} else {
		delete(reasons, key)
	}
	if len(reasons) == 0 {
		reasons = nil // omitempty: no reasons => field absent, snapshot unchanged
	}
	s.deps.Config.UpdateHub(func(h *config.HubConfig) { h.ContributeQueueHoldReasons = reasons })
	s.auditFromRequest(r, "contribute_queue_hold", auditDetail("key", key, "held", strconv.FormatBool(body.Held)), "")
	s.refreshAndPersist()
	s.logger.Info("contribute queue hold updated", "key", key, "held", body.Held, "total_held", len(cleaned), "has_reason", body.Held && reason != "")
	jsonResponse(w, map[string]any{"ok": true, "key": key, "held": body.Held, "hold": cleaned, "reason": reason})
}

// handleContributeQueueHoldClear RESUMES ALL held issues in one call: it drops the
// entire operator hold set (ContributeQueueHold) and its parallel reason map, then
// persists through the SAME refreshAndPersist path as the single-issue hold endpoint.
// This is the bulk companion to handleContributeQueueHold — same owner/read-write
// gate (requireContributorWrite; a read/anon caller gets 403), same persistence.
// Idempotent: clearing an already-empty set is a clean no-op that still persists.
func (s *Server) handleContributeQueueHoldClear(w http.ResponseWriter, r *http.Request) {
	if !s.requireContributorWrite(w, r) {
		return
	}
	cleared := len(s.deps.Config.HubView().ContributeQueueHold)
	s.deps.Config.UpdateHub(func(h *config.HubConfig) { h.ContributeQueueHold = nil })
	s.deps.Config.UpdateHub(func(h *config.HubConfig) { h.ContributeQueueHoldReasons = nil })
	s.auditFromRequest(r, "contribute_queue_hold_clear", auditDetail("cleared", strconv.Itoa(cleared)), "")
	s.refreshAndPersist()
	s.logger.Info("contribute queue hold cleared (resume all)", "cleared", cleared)
	jsonResponse(w, map[string]any{"ok": true, "cleared": cleared, "hold": []string{}})
}

// pruneQueueHoldReasons returns a fresh copy of src keeping ONLY entries whose key is
// present in keep (the current held set). It is the invariant that keeps the parallel
// reason map from leaking a note for an issue that is no longer held. nil-safe: a nil
// src yields an empty (non-nil) map ready to write into.
func pruneQueueHoldReasons(src map[string]string, keep []string) map[string]string {
	held := make(map[string]struct{}, len(keep))
	for _, k := range keep {
		held[k] = struct{}{}
	}
	out := make(map[string]string, len(keep))
	for k, v := range src {
		if _, ok := held[k]; ok && strings.TrimSpace(v) != "" {
			out[k] = v
		}
	}
	return out
}

const maxUsernameLength = 39

var reservedUsernames = map[string]bool{
	"null": true, "undefined": true, "true": true, "false": true,
	"admin": true, "root": true, "system": true, "hive": true,
	"api": true, "contribute": true, "leaderboard": true,
}

func isValidUsername(s string) bool {
	if len(s) == 0 || len(s) > maxUsernameLength {
		return false
	}
	if reservedUsernames[strings.ToLower(s)] {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// privateURLDNSTimeout bounds DNS resolution inside the SSRF guard so a
// slow or malicious DNS server cannot block the handler indefinitely.
const privateURLDNSTimeout = 5 * time.Second

type hostResolver func(ctx context.Context, host string) ([]string, error)

var privateURLResolver hostResolver = defaultHostResolver

func defaultHostResolver(ctx context.Context, host string) ([]string, error) {
	resolveCtx, cancel := context.WithTimeout(ctx, privateURLDNSTimeout)
	defer cancel()
	return (&net.Resolver{}).LookupHost(resolveCtx, host)
}

// privateURLTestExemptHostPorts lets tests treat specific loopback host:port
// pairs (httptest servers, which always bind 127.0.0.1) as public, so SSRF
// behaviour can be exercised end-to-end without weakening the guard.
//
// It is EMPTY in production and only ever populated by test helpers, so real
// traffic sees the unmodified check. Entries are host:port, never a bare host,
// so an exemption cannot widen to all of loopback.
var privateURLTestExemptHostPorts map[string]struct{}

// isPrivateURL reports whether rawURL targets a destination that is not
// globally routable. It delegates to netguard, the one address classifier
// shared by every isPrivateURL site (#18991): literals in any spelling are
// classified with net/netip, names are resolved through privateURLResolver,
// and a resolver failure fails closed.
func isPrivateURL(ctx context.Context, rawURL string) bool {
	if len(privateURLTestExemptHostPorts) > 0 {
		hostPort := rawURL
		for _, scheme := range []string{"https://", "http://", "wss://", "ws://"} {
			if strings.HasPrefix(hostPort, scheme) {
				hostPort = strings.TrimPrefix(hostPort, scheme)
				break
			}
		}
		if idx := strings.IndexAny(hostPort, "/"); idx >= 0 {
			hostPort = hostPort[:idx]
		}
		if _, ok := privateURLTestExemptHostPorts[strings.ToLower(hostPort)]; ok {
			return false
		}
	}
	return netguard.IsPrivateURL(ctx, rawURL, netguard.Resolver(privateURLResolver))
}

// apiV1QueueAutomergePath is the documented shape of the queue-automerge
// endpoint: a live request carries concrete owner, repo and number segments
// in place of the braces, matched by the prefix and suffix checks in the
// default arm of handleAPIv1.
const apiV1QueueAutomergePath = "/api/v1/prs/{owner}/{repo}/{number}/queue-automerge"

// handleAPIv1 wraps contribute API endpoints with GitHub token auth.
//
// Authentication accepts BOTH the bearer scheme (hosted clients) and the legacy
// "token <pat>" scheme that `gh auth token` users and older hive CLIs send, so
// upgrading a hive never breaks existing scripts. Credentials in the query
// string (?token=) are NOT supported: query strings land in ingress and access
// logs.
//
// Authorization: every /api/v1 path except /api/v1/me is gated on the hive's
// authorized-users allowlist. The contributor data behind these reads
// (knowledge base, contributor roster, activity feed) is hive-private, so a
// merely-authenticated GitHub user must not be able to read it. /api/v1/me is
// exempt because it only ever returns the caller's own profile.
//
// Each case below spells the full route path so the dispatch registers the
// route where it is handled (src/docs/api-reference.md cites this file for
// every /api/v1 row; src/scripts/check-api-reference-citations.sh greps for
// the path in a case, HandleFunc argument or assignment).
func (s *Server) handleAPIv1(w http.ResponseWriter, r *http.Request) {
	// Defense in depth: strip any client-supplied identity headers up front so no
	// downstream handler can ever observe a client-forged identity on this route.
	r.Header.Del("X-Hive-User")
	r.Header.Del("X-Hive-Role")
	r.Header.Del(ownerRoleVerifiedHeader)

	var token string
	if auth := strings.Fields(r.Header.Get("Authorization")); len(auth) == 2 {
		// Both schemes carry a GitHub PAT; "token" is kept for compatibility.
		if strings.EqualFold(auth[0], "Bearer") || strings.EqualFold(auth[0], "token") {
			token = auth[1]
		}
	}
	if token == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"Invalid or missing GitHub token. Use: Authorization: Bearer <gh-token>"}`))
		return
	}

	username, failure := validateGitHubTokenDetail(token, s.deps.Config.GitHub.OAuthAPIURL())
	if username == "" {
		refuseUnverifiedGitHubIdentity(w, failure, "Invalid or missing GitHub token. Use: Authorization: Bearer <gh-token>")
		return
	}

	// Require allowlist authorization for every path except /api/v1/me, which is
	// self-scoped. Fail closed: an empty allowlist authorizes nobody.
	if !strings.HasPrefix(r.URL.Path, "/api/v1/me") {
		role, ok := s.deps.Config.Dashboard.AuthorizedRole(username)
		if !ok {
			jsonError(w, "forbidden: not authorized for this endpoint", http.StatusForbidden)
			return
		}
		r.Header.Set("X-Hive-User", username)
		r.Header.Set("X-Hive-Role", role)
		if isOwnerRole(role) {
			r.Header.Set(ownerRoleVerifiedHeader, "true")
		}
	}

	switch r.URL.Path {
	case "/api/v1/queue":
		// Paginated ready-work listing: supports ?limit=<int>&offset=<int>
		// Authentication and allowlist already enforced by handleAPIv1.
		s.handleAPIv1Queue(w, r)
	case "/api/v1/status":
		s.handleContributeStatus(w, r)
	case "/api/v1/activity":
		s.handleContributeActivity(w, r)
	case "/api/v1/contributors":
		s.handleContributorsList(w, r)
	case "/api/v1/knowledge":
		s.handleKnowledgeExport(w, r)
	case "/api/v1/me":
		profiles := listContributorProfiles()
		for _, p := range profiles {
			if strings.EqualFold(p.GitHubUsername, username) {
				p.TokenPlain = ""
				p.RegistrationToken = ""
				var liveStates map[string]ContributorLiveState
				if s.contributeHub != nil {
					liveStates = s.contributeHub.LiveStates()
				}
				if ls, ok := liveStates[p.ContributorID]; ok {
					p.Active = ls.Active
					p.CurrentTask = ls.CurrentTask
					p.ActiveTasks = ls.Tasks
					p.Sessions = ls.Sessions
				}
				jsonResponse(w, p)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"Not registered as a contributor. Run: just contribute-setup"}`))
	default:
		if !strings.HasPrefix(r.URL.Path, "/api/v1/prs/") || !strings.HasSuffix(r.URL.Path, "/queue-automerge") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"error":"Unknown endpoint","available":["/api/v1/status","/api/v1/queue","/api/v1/activity","/api/v1/contributors","/api/v1/knowledge","/api/v1/me","%s"]}`, apiV1QueueAutomergePath)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/prs/"), "/")
		if len(parts) != 4 || parts[3] != "queue-automerge" {
			jsonError(w, "Unknown endpoint", http.StatusNotFound)
			return
		}
		// queue-automerge mutates merge state, so it must never be reachable via
		// GET (or any other safe method) — that would let a link or image tag
		// trigger a merge and bypass the write gate.
		if r.Method != http.MethodPost {
			jsonError(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		role, ok := s.deps.Config.Dashboard.AuthorizedRole(username)
		if !ok {
			jsonError(w, "merger or owner access required", http.StatusForbidden)
			return
		}
		// Identity and role are resolved server-side from the validated token and
		// hive allowlist. Overwrite any client-supplied headers before reusing the
		// dashboard queue handler and its repo, self-review, and exact-head guards.
		r.Header.Set("X-Hive-User", username)
		r.Header.Set("X-Hive-Role", role)
		r.Header.Del(ownerRoleVerifiedHeader)
		if isOwnerRole(role) {
			r.Header.Set(ownerRoleVerifiedHeader, "true")
		}
		r.SetPathValue("owner", parts[0])
		r.SetPathValue("repo", parts[1])
		r.SetPathValue("number", parts[2])
		s.handleQueuePRAutoMerge(w, r)
	}
}

func (s *Server) handleAPIDocs(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	host = strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == ':' || c == '-' {
			return c
		}
		return -1
	}, host)
	scheme := "https"
	if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
		scheme = "http"
	}
	baseURL := scheme + "://" + host
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html>
<html><head><meta charset="UTF-8"><title>Hive API</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',sans-serif;background:#0d1117;color:#e6edf3;padding:40px;max-width:900px;margin:0 auto}
h1{margin-bottom:8px;font-size:1.8rem}
.subtitle{color:#8b949e;margin-bottom:32px}
h2{margin-top:32px;margin-bottom:12px;color:var(--cc-accent);font-size:1.2rem}
.endpoint{background:#161b22;border:1px solid #30363d;border-radius:8px;padding:16px;margin-bottom:12px}
.method{color:var(--cc-green);font-weight:bold;margin-right:8px}
.path{color:var(--cc-accent);font-family:monospace}
.desc{color:#8b949e;margin-top:4px;font-size:0.9rem}
pre{background:#0d1117;border:1px solid #30363d;border-radius:6px;padding:12px;margin-top:12px;overflow-x:auto;font-size:0.85rem;color:#e6edf3}
code{font-family:'SF Mono',monospace;font-size:0.85rem}
.token-box{background:#161b22;border:1px solid #f0883e;border-radius:8px;padding:16px;margin:16px 0}
.token-box h3{color:#f0883e;margin-bottom:8px}
a{color:var(--cc-accent)}
</style></head><body>
<h1>🐝 Hive API</h1>
<p class="subtitle">Authenticated access to the contributor API</p>

<div class="token-box">
<h3>Authentication</h3>
<p>Use your GitHub personal access token (from <code>gh auth token</code>):</p>
<pre>curl -H "Authorization: Bearer $(gh auth token)" %s/api/v1/status</pre>
</div>

<h2>Endpoints</h2>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/v1/status</span>
<div class="desc">Hub status — online, active contributors, actionable items</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/v1/status</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/v1/me</span>
<div class="desc">Your contributor profile — tasks completed, active sessions, current task</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/v1/me</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/v1/contributors</span>
<div class="desc">All registered contributors with live state</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/v1/contributors</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/v1/activity</span>
<div class="desc">Live activity feed — joined, left, picked up, completed events</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/v1/activity</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/v1/knowledge</span>
<div class="desc">Knowledge base export as markdown (used by agent.md)</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/v1/knowledge</pre>
</div>

<h2>Knowledge Sources</h2>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/knowledge/stats</span>
<div class="desc">Knowledge base stats — layers, fact counts, engine, health</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/knowledge/stats</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/knowledge/search?q=&lt;query&gt;&amp;limit=10</span>
<div class="desc">Search all knowledge facts by keyword</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/knowledge/search?q=autoscaling&amp;limit=10</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/knowledge/git-sources</span>
<div class="desc">List connected git sources</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/knowledge/git-sources</pre>
</div>

<div class="endpoint">
<span class="method">POST</span><span class="path">/api/knowledge/git-sources</span>
<div class="desc">Add a git source — clone a repo and index its markdown as knowledge facts</div>
<pre>curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"url":"https://github.com/org/repo","name":"my-docs","subpath":"docs","branch":"main","layer":"project"}' \
  %s/api/knowledge/git-sources</pre>
</div>

<div class="endpoint">
<span class="method">PUT</span><span class="path">/api/knowledge/git-sources</span>
<div class="desc">Edit a git source identified by url+subpath — a name/layer change updates in place; a new_url/new_subpath/branch change re-clones</div>
<pre>curl -X PUT -H "Authorization: ******" -H "Content-Type: application/json" \
  -d '{"url":"https://github.com/org/repo","subpath":"docs","name":"team-docs","layer":"org"}' \
  %s/api/knowledge/git-sources</pre>
</div>

<div class="endpoint">
<span class="method">DELETE</span><span class="path">/api/knowledge/git-sources</span>
<div class="desc">Remove a git source</div>
<pre>curl -X DELETE -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"url":"https://github.com/org/repo","subpath":"docs"}' \
  %s/api/knowledge/git-sources</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/knowledge/documents</span>
<div class="desc">List imported documents</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/knowledge/documents</pre>
</div>

<div class="endpoint">
<span class="method">POST</span><span class="path">/api/knowledge/documents</span>
<div class="desc">Import a document from URL — supports PDF, HTML, DOCX, plain text. Content is parsed into chunks and stored as knowledge facts.</div>
<pre>curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"url":"https://arxiv.org/pdf/2309.06180","name":"vllm-paper","layer":"community"}' \
  %s/api/knowledge/documents</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/knowledge/documents/{slug}</span>
<div class="desc">Get document metadata — title, source URL, fact count, fact slugs</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/knowledge/documents/vllm-paper</pre>
</div>

<div class="endpoint">
<span class="method">DELETE</span><span class="path">/api/knowledge/documents/{slug}</span>
<div class="desc">Delete a document and all its extracted facts</div>
<pre>curl -X DELETE -H "Authorization: Bearer $TOKEN" %s/api/knowledge/documents/vllm-paper</pre>
</div>

<div class="endpoint">
<span class="method">POST</span><span class="path">/api/knowledge/documents/{slug}/reimport</span>
<div class="desc">Re-fetch a document and re-extract facts (replaces old facts)</div>
<pre>curl -X POST -H "Authorization: Bearer $TOKEN" %s/api/knowledge/documents/vllm-paper/reimport</pre>
</div>

<div class="endpoint">
<span class="method">GET</span><span class="path">/api/knowledge/subscriptions</span>
<div class="desc">List wiki subscriptions (remote llm-wiki endpoints)</div>
<pre>curl -H "Authorization: Bearer $TOKEN" %s/api/knowledge/subscriptions</pre>
</div>

<div class="endpoint">
<span class="method">POST</span><span class="path">/api/knowledge/subscriptions</span>
<div class="desc">Add a wiki subscription</div>
<pre>curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"url":"https://wiki.example.com/mcp","name":"team-wiki","layer":"org"}' \
  %s/api/knowledge/subscriptions</pre>
</div>

<div class="endpoint">
<span class="method">POST</span><span class="path">/api/knowledge/import</span>
<div class="desc">Import facts from raw markdown or JSON content</div>
<pre>curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"content":"# Guard .join()\n\nAlways use (arr || []).join()","layer":"project","format":"markdown"}' \
  %s/api/knowledge/import</pre>
</div>

<h2>Token Management</h2>

<div class="endpoint">
<span class="method">POST</span><span class="path">/api/contribute/reissue-token</span>
<div class="desc">Reissue your registration token using GitHub auth — invalidates the old token</div>
<pre>curl -X POST -H "Authorization: Bearer $(gh auth token)" %s/api/contribute/reissue-token</pre>
</div>

<div class="endpoint">
<span class="method">POST</span><span class="path">/api/contribute/register</span>
<div class="desc">Register as a contributor (returns your token once). To rotate a lost token, use the reissue-token endpoint below with your GitHub token — registration cannot reissue.</div>
<pre>curl -X POST -d '{"github_username":"you","client":{"name":"curl"}}' %s/api/contribute/register</pre>
</div>

</body></html>`, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL, baseURL)
}

func (s *Server) contributorsDirOrDefault() string {
	if s != nil && s.contributorsDir != "" {
		return s.contributorsDir
	}
	if v := os.Getenv("HIVE_CONTRIBUTORS_DIR"); v != "" {
		return v
	}
	if s != nil && s.deps != nil {
		return contributorsDirFromConfig(s.deps.Config)
	}
	return getContributorsDir()
}

func (s *Server) SetContributorsDir(dir string) {
	if s != nil {
		s.contributorsDir = dir
	}
}

func contributorsDirFromConfig(cfg *config.Config) string {
	if cfg == nil {
		return defaultContributorsDir
	}
	for _, dir := range []string{
		cfg.Data.AgentsDir,
		cfg.Data.MetricsDir,
		cfg.Data.LogsDir,
		cfg.Data.ClaudeSessionsDir,
		cfg.Data.CopilotSessionsDir,
		cfg.Data.BobSessionsDir,
	} {
		root := dataRootFromDir(dir)
		if root != "" {
			return filepath.Join(root, "contributors")
		}
	}
	return defaultContributorsDir
}

func dataRootFromDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	clean := filepath.Clean(dir)
	if base := filepath.Base(clean); base == "contributors" {
		return filepath.Dir(clean)
	}
	parent := filepath.Dir(clean)
	if parent == "." || parent == string(filepath.Separator) {
		return ""
	}
	return parent
}

// limitActivity returns at most limit entries taken from the END of the feed —
// the most RECENT ones — preserving the oldest-first order callers already rely
// on (the dashboard's own field-log consumer does `acts.slice(-6).reverse()`).
//
// limit <= 0 means "everything retained", which is what every caller received
// before the parameter was honoured, so an omitted or unparseable limit changes
// nothing for them.
func limitActivity(entries []ActivityEntry, limit int) []ActivityEntry {
	if limit <= 0 || len(entries) <= limit {
		return entries
	}
	return entries[len(entries)-limit:]
}
