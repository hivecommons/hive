package dashboard

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

var (
	inviteSecretOnce  sync.Once
	inviteSecretCache []byte
)

// inviteSigningSecret returns the HMAC key used to sign/verify invite tokens.
//
// Resolution order, most to least identity-bound:
//
//  1. hub.SpokeInviteKey() — the PER-HIVE invite key, either hub-injected as
//     HIVE_INVITE_KEY or self-derived from HIVE_HUB_SECRET + HIVE_ID as
//     HMAC(master, "hive-invite-v1" || 0x00 || hiveID). Both lanes are per-hive,
//     so an invite link minted on one tenant is meaningless on another.
//  2. A lazily generated, persisted per-instance random secret beside the
//     contributor store, when the hive cannot identify itself at all.
//
// !! The RAW MASTER lane is DELETED. !!
//
// It read HIVE_HUB_SECRET and used the master ITSELF as the HMAC key. Measured on
// the live fleet, that was the lane actually in use on 65/65 spokes —
// HIVE_INVITE_KEY is emitted by the provisioning template but is not carried by
// the perhive_env_reconcile sweep, so no live spoke has ever been handed it.
// Since the master is fleet-uniform (65/65 spokes, one distinct value), every
// spoke signed invites with an identical key and the per-hive binding that
// provisionInviteKey exists to provide was not in force anywhere.
//
// Self-deriving in lane 1 is what makes deleting the master lane safe WITHOUT
// waiting for a re-provision: the per-hive invite key is a pure function of the
// master and the HIVE_ID a spoke already holds, so every spoke computes the
// correct value the moment it rolls this code — the same in-place cutover
// SpokeHeartbeatKey's lane 2 uses for the bearer (audit F2).
//
// Either way the secret never leaves the server — the token the client sees is
// opaque. NOTE: invite tokens are signed with this key, so a hive whose key
// CHANGES invalidates in-flight invite links; this change re-keys each spoke
// exactly once, and an invalid invite degrades to "no attribution" (a plain
// self-registration), never to an error. That is why the invite key is safe to
// cut over in place while the terminal key is not re-keyed here at all.
func inviteSigningSecret() []byte {
	inviteSecretOnce.Do(func() {
		if v := strings.TrimSpace(spoke.SpokeInviteKey()); v != "" {
			inviteSecretCache = []byte(v)
			return
		}
		path := filepath.Join(getContributorsDir(), inviteSecretFile)
		if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
			inviteSecretCache = []byte(strings.TrimSpace(string(data)))
			return
		}
		secret := randomHex(inviteSecretBytes)
		ensureDir(getContributorsDir())
		_ = os.WriteFile(path, []byte(secret), 0o600)
		inviteSecretCache = []byte(secret)
	})
	return inviteSecretCache
}

// mintInviteToken builds an opaque, HMAC-signed invite token that carries the
// inviter's GitHub username and an expiry. Format: base64url(inviter) "." expiry
// "." base64url(hmac). The signature covers "inviter|expiry", so neither field
// can be tampered with without invalidating the token.
func mintInviteToken(inviter string, now time.Time) string {
	exp := strconv.FormatInt(now.Add(inviteTokenTTL).Unix(), 10)
	encInviter := base64.RawURLEncoding.EncodeToString([]byte(inviter))
	mac := hmac.New(sha256.New, inviteSigningSecret())
	mac.Write([]byte(encInviter + "|" + exp))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return encInviter + "." + exp + "." + sig
}

// verifyInviteToken checks an invite token's signature and expiry and returns
// the inviter username. An empty string means the token is invalid, tampered,
// or expired — the caller must treat that as "no attribution" (a plain
// self-registration), never as an error.
func verifyInviteToken(token string, now time.Time) string {
	parts := strings.Split(strings.TrimSpace(token), ".")
	const inviteTokenParts = 3
	if len(parts) != inviteTokenParts {
		return ""
	}
	encInviter, exp, sig := parts[0], parts[1], parts[2]
	mac := hmac.New(sha256.New, inviteSigningSecret())
	mac.Write([]byte(encInviter + "|" + exp))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return ""
	}
	expUnix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || now.Unix() > expUnix {
		return ""
	}
	inviter, err := base64.RawURLEncoding.DecodeString(encInviter)
	if err != nil || !isValidUsername(string(inviter)) {
		return ""
	}
	return string(inviter)
}

func getContributorsDir() string {
	if v := os.Getenv("HIVE_CONTRIBUTORS_DIR"); v != "" {
		return v
	}
	return defaultContributorsDir
}

// ── Bot / app / test login exclusion ───────────────────────────────────────
//
// The contributor store is keyed by a SELF-ASSERTED GitHub login: the
// registration endpoint is unauthenticated (ownership is proved later, via
// /api/contribute/reissue-token, which sets GitHubVerifiedAt), so nothing
// upstream stops a request from naming a GitHub App, a bot, or a synthetic
// test/probe account. Those are never newcomers — a bot cannot earn trust or
// complete a task as a person — and they inflate the contributors count and the
// public Contributors widget. A live hive accumulated such a record
// ("kubestellar-bot-zz1": self-registered 2026-12-11, zero tasks) because the
// only username check was syntactic.
//
// isBotOrTestLogin is the single guard. It is applied two ways: registration
// REJECTS a matching login, and boot QUARANTINES any profile that slipped in
// before the guard existed.

// loginSegmentSeparators split a login into the whole segments the bot/test
// heuristic matches. Matching whole segments (not substrings) keeps a real
// person such as "talbot" or "attested" out of the net.
const loginSegmentSeparators = "-_."

// botLoginSegment is a whole separator-delimited segment that marks a login as
// a bot/app identity. GitHub appends "[bot]" to every App installation's login,
// and a renamed/cloned bot (e.g. a test copy of a real bot such as
// "kubestellar-bot-zz1", or "renovate-bot") carries the same "bot" segment.
const botLoginSegment = "bot"

// testLoginSegments are unambiguous synthetic-account tokens. Only whole
// segments match, so a real login that merely contains them is unaffected.
var testLoginSegments = map[string]bool{
	"zzz": true, "probe": true, "seed": true, "dummy": true, "fake": true,
}

// contributorLoginAllowlistEnv lets an operator un-block a real login whose
// name happens to trip the heuristic, without a code change. Comma-separated,
// case-insensitive.
const contributorLoginAllowlistEnv = "HIVE_CONTRIBUTOR_LOGIN_ALLOWLIST"

func contributorLoginAllowedByOverride(login string) bool {
	raw := strings.TrimSpace(os.Getenv(contributorLoginAllowlistEnv))
	if raw == "" {
		return false
	}
	for _, entry := range strings.Split(raw, ",") {
		if strings.EqualFold(strings.TrimSpace(entry), login) {
			return true
		}
	}
	return false
}

// isBotOrTestLogin reports whether login is a GitHub App/bot identity or an
// obviously synthetic test/probe account by NAME alone. An empty login is
// treated as excluded. A login whose only match is a bare "bot" segment
// (loginHasBareBotSegment) is a name heuristic, not proof: a real person may
// run their agent under a dedicated GitHub user such as "alice-bot"
// (hivecommons/hive#24354). Registration therefore asks GitHub before
// refusing such a login (contributorLoginRefused), and the boot pass never
// quarantines a profile that has verified ownership or completed work.
func isBotOrTestLogin(login string) bool {
	l := strings.ToLower(strings.TrimSpace(login))
	if l == "" {
		return true
	}
	if contributorLoginAllowedByOverride(l) {
		return false
	}
	return isAppOrTestLogin(l) || loginHasBareBotSegment(l)
}

// loginSegments splits a lower-cased login into its whole segments.
func loginSegments(l string) []string {
	return strings.FieldsFunc(l, func(r rune) bool {
		return strings.ContainsRune(loginSegmentSeparators, r)
	})
}

// isAppOrTestLogin is the part of the heuristic that no GitHub account type
// can clear: a GitHub App identity ("[bot]" suffix) or a synthetic test/probe
// token. l must already be lower-cased and trimmed.
func isAppOrTestLogin(l string) bool {
	if l == "" || strings.HasSuffix(l, "[bot]") {
		return true
	}
	for _, seg := range loginSegments(l) {
		if testLoginSegments[seg] {
			return true
		}
	}
	return false
}

// loginHasBareBotSegment reports whether l carries a whole "bot" segment
// (e.g. "renovate-bot", "alice_bot"). l must already be lower-cased and trimmed.
func loginHasBareBotSegment(l string) bool {
	for _, seg := range loginSegments(l) {
		if seg == botLoginSegment {
			return true
		}
	}
	return false
}

// githubAccountTypeUser is the "type" GitHub reports for a person's (or a
// machine user's) account, as opposed to "Bot" or "Organization".
const githubAccountTypeUser = "User"

// errGitHubAccountNotFound means GitHub has no account with that login.
var errGitHubAccountNotFound = errors.New("github account not found")

const githubAccountTypeFetchTimeout = 5 * time.Second

// lookupGitHubAccountType returns the account "type" GitHub reports for a
// login (GET /users/{login}). It is a var so tests stub it.
var lookupGitHubAccountType = fetchGitHubAccountType

func fetchGitHubAccountType(login string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, githubUserAPIBase+"/users/"+url.PathEscape(login), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "hive-dashboard-contribute")
	req.Header.Set("Accept", "application/vnd.github+json")
	client := &http.Client{Timeout: githubAccountTypeFetchTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return "", errGitHubAccountNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github returned %d", resp.StatusCode)
	}
	var payload struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	}
	const maxUserPayloadBytes = 1 << 20
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxUserPayloadBytes)).Decode(&payload); err != nil {
		return "", err
	}
	if !strings.EqualFold(payload.Login, login) {
		return "", errGitHubAccountNotFound
	}
	return payload.Type, nil
}

// contributorLoginRefused is the registration guard. It refuses an App
// identity or a synthetic test login outright. A login whose only match is a
// bare "bot" segment is refused only when GitHub does not confirm a "User"
// account: an agent run under its own GitHub user ("alice-bot") is a real
// contributor setup (hivecommons/hive#24354). lookupErr is non-nil when the
// account type could not be checked at all (not a 404), so the caller can
// tell the person to retry instead of calling them a bot.
func contributorLoginRefused(login string) (refused bool, lookupErr error) {
	refused, _, lookupErr = contributorLoginCheck(login)
	return refused, lookupErr
}

// contributorLoginCheck is contributorLoginRefused that also returns the
// account type GitHub confirmed ("" when no lookup was needed or it failed),
// so registration can record it on the profile (hivecommons/hive#24401).
func contributorLoginCheck(login string) (refused bool, accountType string, lookupErr error) {
	l := strings.ToLower(strings.TrimSpace(login))
	if !isBotOrTestLogin(l) {
		return false, "", nil
	}
	if l == "" || isAppOrTestLogin(l) {
		return true, "", nil
	}
	accountType, err := lookupGitHubAccountType(strings.TrimSpace(login))
	if err != nil {
		if errors.Is(err, errGitHubAccountNotFound) {
			return true, "", nil
		}
		return true, "", err
	}
	return accountType != githubAccountTypeUser, accountType, nil
}

// contributorProfileHasStanding reports whether a profile proves a real,
// working contributor: verified ownership of the login, a GitHub-confirmed
// "User" account type recorded at registration (hivecommons/hive#24401), or
// completed work. A
// profile with standing is never quarantined for its name alone, and one
// already quarantined is restored (hivecommons/hive#24354).
func contributorProfileHasStanding(p *ContributorProfile) bool {
	if p == nil {
		return false
	}
	return strings.TrimSpace(p.GitHubVerifiedAt) != "" ||
		p.GitHubAccountType == githubAccountTypeUser ||
		p.TasksCompleted > 0 || p.TasksWithPR > 0
}

// readContributorProfileFile parses one profile file; nil when unreadable.
func readContributorProfileFile(path string) *ContributorProfile {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var p ContributorProfile
	if json.Unmarshal(data, &p) != nil {
		return nil
	}
	return &p
}

// contributorQuarantineDir is where bot/test profiles already on disk are
// moved. It sits INSIDE the contributors dir but is a directory, and
// listContributorProfiles reads only top-level *.json files, so a quarantined
// profile is never listed again.
const contributorQuarantineDir = "quarantine"

// quarantineBotContributorProfiles moves every existing contributor profile
// whose login is a bot/app/test identity out of the live store and into
// <contributors>/quarantine/, preserving the original bytes for an operator to
// inspect or reinstate (a second record for a login already quarantined is
// kept beside it with a ".dup-<nanos>" suffix). A profile with standing (verified ownership or
// completed work) is never moved on its name alone. It RENAMES, never
// deletes, and is idempotent: a second run finds nothing left to move.
// Returns the logins moved this run.
func quarantineBotContributorProfiles() ([]string, error) {
	dir := getContributorsDir()
	ensureDir(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var moved []string
	var firstErr error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		login := strings.TrimSuffix(e.Name(), ".json")
		if !isBotOrTestLogin(login) {
			continue
		}
		if contributorProfileHasStanding(readContributorProfileFile(filepath.Join(dir, e.Name()))) {
			continue
		}
		qdir := filepath.Join(dir, contributorQuarantineDir)
		if err := os.MkdirAll(qdir, 0o700); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// Never overwrite a record already quarantined under this login (it
		// may be an older profile with standing awaiting restore); a
		// duplicate gets a suffix restoreQuarantinedContributorProfiles
		// ignores, kept for the operator.
		dest := filepath.Join(qdir, e.Name())
		if _, statErr := os.Stat(dest); statErr == nil {
			dest += fmt.Sprintf(".dup-%d", time.Now().UTC().UnixNano())
		}
		if err := os.Rename(filepath.Join(dir, e.Name()), dest); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		moved = append(moved, login)
	}
	return moved, firstErr
}

// restoreQuarantinedContributorProfiles moves a quarantined profile back into
// the live store, bytes unchanged (tier, history and token hash included),
// when it should never have been quarantined: its login no longer matches the
// guard (for example the operator allowlisted it via
// HIVE_CONTRIBUTOR_LOGIN_ALLOWLIST), or the profile has standing (verified
// ownership or completed work). A login that already has a live profile is
// left in quarantine and reported in skipped, so a restore never overwrites
// a newer registration (hivecommons/hive#24354).
func restoreQuarantinedContributorProfiles() (restored, skipped []string, err error) {
	dir := getContributorsDir()
	qdir := filepath.Join(dir, contributorQuarantineDir)
	entries, readErr := os.ReadDir(qdir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return nil, nil, nil
		}
		return nil, nil, readErr
	}
	live := map[string]bool{}
	if liveEntries, listErr := os.ReadDir(dir); listErr == nil {
		for _, e := range liveEntries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				live[strings.ToLower(strings.TrimSuffix(e.Name(), ".json"))] = true
			}
		}
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		login := strings.TrimSuffix(e.Name(), ".json")
		if isBotOrTestLogin(login) && !contributorProfileHasStanding(readContributorProfileFile(filepath.Join(qdir, e.Name()))) {
			continue
		}
		if live[strings.ToLower(login)] {
			skipped = append(skipped, login)
			continue
		}
		if renameErr := os.Rename(filepath.Join(qdir, e.Name()), filepath.Join(dir, e.Name())); renameErr != nil {
			if err == nil {
				err = renameErr
			}
			continue
		}
		live[strings.ToLower(login)] = true
		restored = append(restored, login)
	}
	return restored, skipped, err
}

type ContributorOperatorMessage struct {
	ID             string `json:"id"`
	Text           string `json:"text"`
	Sender         string `json:"sender,omitempty"`
	CreatedAt      string `json:"created_at"`
	DeliveredAt    string `json:"delivered_at,omitempty"`
	AcknowledgedAt string `json:"acknowledged_at,omitempty"`
	Reply          string `json:"reply,omitempty"`
}

type ContributorProfile struct {
	GitHubUsername    string    `json:"github_username"`
	ContributorID     string    `json:"contributor_id"`
	RegistrationToken string    `json:"registration_token"`
	TokenIssuedAt     time.Time `json:"token_issued_at"`
	TokenExpiresAt    time.Time `json:"token_expires_at"`
	TokenLastUsedAt   time.Time `json:"token_last_used_at"`
	TokenRotationDue  bool      `json:"token_rotation_due,omitempty"`
	TokenPlain        string    `json:"registration_token_plain,omitempty"`
	// GitHubAccountType is the account type GitHub confirmed at registration
	// for a bot-named login (e.g. "User" for "alice-bot"). It is not proof of
	// ownership, so it never sets GitHubVerifiedAt; it only keeps the boot
	// quarantine from moving the profile before its first task (#24401).
	GitHubAccountType string `json:"github_account_type,omitempty"`
	TrustTier         string `json:"trust_tier"`
	// TierHistory is the append-only provenance of TrustTier: one entry per
	// real change (registration, operator set/revoke, auto-promotion) naming
	// who moved the tier, when, from what and why. It is what answers "who
	// changed this contributor to trusted?" — every writer goes through
	// applyContributorTierChange, which also refuses to record a no-op.
	TierHistory     []ContributorTierChange `json:"tier_history,omitempty"`
	PreferredRole   string                  `json:"preferred_role,omitempty"`
	CLIBackend      string                  `json:"cli_backend,omitempty"`
	Model           string                  `json:"model,omitempty"`
	ReasoningEffort string                  `json:"reasoning_effort,omitempty"`
	// ReasoningEffortSource is the provenance of the last-reported effort
	// (hivecommons/hive#22397): explicit_override, observed, inferred_default
	// or unknown. Absent or unrecognized relay values are stored as unknown;
	// the hub never infers provenance. Display only.
	ReasoningEffortSource string `json:"reasoning_effort_source,omitempty"`
	// ModelSource / ResolvedModel: provenance of the last-reported model and a
	// router alias's upstream model (hivecommons/hive#23359). Display only.
	// ResolvedModelStatus is why the relay's LiteLLM lookup did not resolve
	// the alias (hivecommons/hive#25034); display only.
	ModelSource         string `json:"model_source,omitempty"`
	ResolvedModel       string `json:"resolved_model,omitempty"`
	ResolvedModelSource string `json:"resolved_model_source,omitempty"`
	ResolvedModelStatus string `json:"resolved_model_status,omitempty"`
	KnowledgeLoaded     *bool  `json:"knowledge_loaded,omitempty"`
	KnowledgeError      string `json:"knowledge_error,omitempty"`
	// AdvisorModel / AdvisorEffort: the last-reported second model that
	// reviewed this contributor's work (hivecommons/hive#7760). Display only.
	AdvisorModel  string `json:"advisor_model,omitempty"`
	AdvisorEffort string `json:"advisor_effort,omitempty"`
	// Team is opt-in contributor runtime metadata used only for public,
	// aggregate distro/OS/agent leaderboards. Relays send it only when the
	// operator enables team metadata locally; it intentionally contains no
	// hostname, username, IP address, or hardware serial.
	Team      *ContributorTeamMetadata `json:"team,omitempty"`
	AvatarURL string                   `json:"avatar_url,omitempty"`
	// InvitedBy records the GitHub username of the TRUSTED/advisor contributor
	// who invited this person via a trusted invite link (issue #2598). It is
	// pure attribution: it never affects TrustTier (an invitee always joins as
	// "newcomer"). Empty for self-registered contributors.
	InvitedBy string `json:"invited_by,omitempty"`
	// RegisteredVia is the client the first registration named
	// (hivecommons/hive#24544): self-reported, set once at registration and
	// never overwritten. A measurement only — no trust, tier or admission
	// decision reads it — and served to the owner only as a count per client
	// (handleContributorRegistrationClients), never per person.
	RegisteredVia *ContributorRegistrationClient `json:"registered_via,omitempty"`
	// GitHubVerifiedAt is when the contributor last proved they own
	// GitHubUsername by presenting a GitHub token for that login
	// (POST /api/contribute/reissue-token). Registration alone is
	// self-asserted and leaves it empty. Contributor claims carry
	// verified=true only when this is set, and the contributor-lane
	// auto-merge tier requires it (#12041).
	GitHubVerifiedAt string `json:"github_verified_at,omitempty"`
	RegisteredAt     string `json:"registered_at"`
	TasksCompleted   int    `json:"total_tasks_completed"`
	// TasksWithPR counts only completions that reported a pull request.
	// Auto-promotion reads this rather than TasksCompleted, so write access is
	// never granted for completions where nothing was shown to have shipped.
	TasksWithPR        int                   `json:"total_tasks_completed_with_pr"`
	EligibleForTrusted bool                  `json:"eligible_for_trusted,omitempty"`
	TasksFailed        int                   `json:"total_tasks_failed"`
	LastActive         string                `json:"last_active,omitempty"`
	LastCompletedTask  *WSTaskAssign         `json:"last_completed_task,omitempty"`
	RateLimits         ContributorRateLimits `json:"rate_limits"`
	// Abandoned counts PRs of this contributor the hive adopted (in place or
	// by supersession, operator takeovers included), one per PR; AbandonedPRs
	// holds the records. Written by recordContributorAbandon and append-only
	// across saves (hivecommons/hive#15782).
	Abandoned    int                        `json:"abandoned"`
	AbandonedPRs []ContributorAbandonRecord `json:"abandoned_prs,omitempty"`

	// LeaderboardOptOut keeps the contributor off the public leaderboard and
	// makes the stats endpoint answer leaderboard: null (#25051). Set by the
	// contributor themself via PUT /api/v1/contributor/me/leaderboard-opt-out
	// (#25179); the registry file carries it.
	LeaderboardOptOut bool `json:"leaderboard_opt_out,omitempty"`
	// LabelInterests is the contributor's OPT-IN list of GitHub issue labels they
	// want to help with (issue #2637) — e.g. a contributor with an NVIDIA machine
	// subscribes to "nvidia" so nvidia-labelled work surfaces first for them. It is
	// a SOFT signal only: the Operations ready-work queue highlights and sorts
	// matching issues to the front FOR THIS VIEWER, but never hard-filters the
	// queue, so a contributor with no interests set (or an issue with no labels) is
	// never starved of work. Matching is exact on the label NAME, case-insensitive.
	// Stored here (the existing per-contributor profile store) rather than in a new
	// subsystem; empty/omitted for contributors who set none.
	LabelInterests []string `json:"label_interests,omitempty"`
	// DismissedContributeAnnouncementID records the latest operator announcement
	// this contributor dismissed, so Operations hides it across browsers until the
	// server rotates the announcement id on text change.
	DismissedContributeAnnouncementID string `json:"dismissed_contribute_announcement_id,omitempty"`
	// AgentRoleGrants is the operator-managed per-contributor allow-list for
	// claiming spoke agent roles that require explicit grant (for example
	// ci-maintainer). It never changes the contributor's trust tier or credentials.
	AgentRoleGrants []string `json:"agent_role_grants,omitempty"`
	// AssignedAgentRole is the owner-selected effective clanker role. Empty means
	// no owner override (the relay's optional HIVE_AGENT_ROLE claim may apply);
	// "none" is an explicit owner override to general contribute work.
	AssignedAgentRole string `json:"assigned_agent_role,omitempty"`
	// RelayAgentRoles is the owner's role for single relays, keyed by session
	// label. An entry wins over AssignedAgentRole for that relay: a role,
	// "none" (general work) or "unassigned" (the relay's own HIVE_AGENT_ROLE).
	// Never changed in place: every update stores a new map.
	RelayAgentRoles map[string]string `json:"relay_agent_roles,omitempty"`
	// ModelException is an owner-granted, time-limited exception to the hive's
	// Model Filter and effort floor for this one contributor (#24114).
	ModelException *ContributorModelException `json:"model_exception,omitempty"`
	// ── Contributor dossier (self-service, ALL optional — see dossier.go) ──
	// Free-choice identity fields the contributor sets themselves via
	// POST /api/contribute/dossier. They gate nothing, decay never, and are
	// sanitised/bounded on write (and HTML-escaped again on render).
	Archetype       string   `json:"archetype,omitempty"`
	Specializations []string `json:"specializations,omitempty"`
	Testimony       string   `json:"testimony,omitempty"`
	EquippedTitle   string   `json:"equipped_title,omitempty"`
	// CredlyName is the contributor's Credly vanity name ([a-z0-9-] only); when
	// set, the heraldry endpoint mirrors their PUBLIC Credly badges.
	CredlyName string `json:"credly_name,omitempty"`
	// EmblemSeed seeds the CSS-generative identity emblem (client-side only).
	EmblemSeed string `json:"emblem_seed,omitempty"`
	// Collaborators is the append-only record of people this contributor has
	// worked alongside — see collaborators.go. Written symmetrically to both
	// parties; never decays, never removed.
	Collaborators    []CollaboratorRecord         `json:"collaborators,omitempty"`
	OperatorMessages []ContributorOperatorMessage `json:"operator_messages,omitempty"`
	Active           bool                         `json:"active,omitempty"`
	// Online is the tracker's presence verdict (heartbeat within
	// governor.labels.stage.presence_window); filled on the list response
	// only, never persisted.
	Online      bool           `json:"online,omitempty"`
	CurrentTask *WSTaskAssign  `json:"current_task,omitempty"`
	ActiveTasks []WSTaskAssign `json:"active_tasks,omitempty"`
	Sessions    int            `json:"sessions,omitempty"`
	// RepoPushHolds lists the repositories this contributor is not offered
	// tasks from right now because their agent could not push to their fork
	// (contribute_repo_push_hold.go); filled on the list response only,
	// never persisted.
	RepoPushHolds []ContributorRepoPushHoldView `json:"repo_push_holds,omitempty"`
	// CanUpdateWorkflows is what the live relay sessions declared about the
	// workflow scope of their GitHub token (#23930); filled on the list
	// response only, never persisted.
	CanUpdateWorkflows *bool `json:"can_update_workflows,omitempty"`
	// QuotaHolds lists the holds that keep this contributor from being
	// offered any task right now because their provider account is out of
	// quota (contribute_quota_hold.go), one per relay session; filled on the
	// list response only, never persisted.
	QuotaHolds []ContributorQuotaHoldView `json:"quota_holds,omitempty"`
	// CredentialProblem is the latest blocked verdict this contributor's
	// agent reported whose reason was their own tooling or GitHub credential
	// (token rejected, PAT refused by an org): the hub kept the issue queued
	// for others and shows the failure here so the contributor can fix it
	// (contribute_credential_problem.go, hivecommons/hive#24385). Filled on
	// the list response only, never persisted.
	CredentialProblem *ContributorCredentialProblemView `json:"credential_problem,omitempty"`
	// Version is the profile's optimistic-concurrency token (hivecommons/hive H2,
	// CWE-613/639). It is bumped on every persisted change. A caller that loaded the
	// profile at version N may only persist its edit if the on-disk version is still
	// N (saveContributorProfileCAS); a concurrent writer that already advanced the
	// version wins, and the stale writer must reload and re-apply. Before this, a WS
	// path holding a profile pointer captured at auth could save it back minutes
	// later and silently CLOBBER an admin revoke that happened in between —
	// restoring "contributor" over "revoked" and re-granting write access. Absent
	// (0) on legacy on-disk profiles, which the CAS treats as "unversioned" and
	// upgrades on first write. omitempty so existing files are byte-compatible.
	Version int `json:"version,omitempty"`
}

type ContributorRateLimits struct {
	MaxConcurrent int `json:"max_concurrent_tasks"`
	MaxPerHour    int `json:"max_tasks_per_hour"`
	MaxPerDay     int `json:"max_tasks_per_day"`
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func ensureDir(dir string) {
	_ = os.MkdirAll(dir, 0o755)
}

func loadContributorProfile(username string) (*ContributorProfile, error) {
	if strings.Contains(username, "..") || strings.Contains(username, "/") || strings.Contains(username, "\\") {
		return nil, fmt.Errorf("invalid username")
	}
	data, err := os.ReadFile(filepath.Join(getContributorsDir(), username+".json"))
	if err != nil {
		return nil, err
	}
	var p ContributorProfile
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// contributorSaveMu serializes profile writes across ALL goroutines (H2,
// CWE-613/639). Every persisted mutation goes through saveContributorProfile, which
// reloads the on-disk profile under this lock, reconciles it with the caller's copy,
// bumps the version, and writes — so two concurrent writers (e.g. a WS stats update
// and an admin revoke) can never race to clobber each other's change. The lock is
// process-wide (the store is a single directory on the hive's PVC) and held only for
// the brief read-reconcile-write window.
var contributorSaveMu sync.Mutex

// terminalTiers are trust tiers that, once written to disk, are SERVER-AUTHORITATIVE
// and TERMINAL for non-admin writers (H2). A WS-path save carrying a live in-memory
// profile pointer must never be able to move the tier OUT of one of these — that was
// the account-un-revoke primitive: a stale WS save after an admin revoke restored
// "contributor". Only the admin trust/revoke handlers (which pass adminOverride) may
// change a terminal tier.
func isTerminalTier(tier string) bool {
	return tier == "revoked"
}

func saveContributorProfile(p *ContributorProfile) error {
	return saveContributorProfileCAS(p, false)
}

// saveContributorProfileCAS persists a contributor profile under the global save
// lock with optimistic-concurrency and the revocation-terminal invariant (H2,
// CWE-613/639). It:
//
//   - reloads the CURRENT on-disk profile (if any) under contributorSaveMu;
//   - enforces the terminal-tier fence UNLESS adminOverride: if the disk copy is in a
//     terminal tier (revoked) but the incoming copy is not, the incoming TrustTier is
//     OVERRIDDEN back to the disk value, so a stale WS save cannot un-revoke an
//     account. Admin paths (trust/revoke) pass adminOverride=true to intentionally
//     change a terminal tier;
//   - detects a lost update: when the caller's Version is non-zero and the disk
//     Version has advanced past it, the write is rejected with errProfileConflict so
//     the caller can reload+retry rather than clobber the newer state;
//   - bumps Version and writes atomically (temp + rename).
//
// A first-ever write (no disk file) or a legacy unversioned profile (Version 0)
// proceeds and is upgraded to version 1+.
func saveContributorProfileCAS(p *ContributorProfile, adminOverride bool) error {
	return saveContributorProfileTokenCAS(p, adminOverride, false)
}

func saveContributorProfileTokenCAS(p *ContributorProfile, adminOverride, tokenUpdate bool) error {
	if strings.Contains(p.GitHubUsername, "..") || strings.Contains(p.GitHubUsername, "/") || strings.Contains(p.GitHubUsername, "\\") {
		return fmt.Errorf("invalid username for save")
	}
	contributorSaveMu.Lock()
	defer contributorSaveMu.Unlock()
	return saveContributorProfileLocked(p, adminOverride, tokenUpdate, false)
}

// updateContributorProfile applies mutate to the current on-disk profile and
// writes it, all under contributorSaveMu, so the read-modify-write cannot lose
// a race to another writer (hivecommons/hive#24150). It suits updates that
// overwrite fields from fresh input and so have no stale base to protect.
// mutate returns false to skip the write; the loaded profile is then returned
// unchanged. A missing profile yields (nil, nil).
func updateContributorProfile(username string, mutate func(*ContributorProfile) bool) (*ContributorProfile, error) {
	return updateContributorProfileOpts(username, false, mutate)
}

// updateContributorProfileOpts is updateContributorProfile; removesAbandons
// says mutate may drop abandon records, so the save keeps the mutated list
// instead of merging the disk copy back in.
func updateContributorProfileOpts(username string, removesAbandons bool, mutate func(*ContributorProfile) bool) (*ContributorProfile, error) {
	if strings.Contains(username, "..") || strings.Contains(username, "/") || strings.Contains(username, "\\") {
		return nil, fmt.Errorf("invalid username for save")
	}
	contributorSaveMu.Lock()
	defer contributorSaveMu.Unlock()
	p, err := loadContributorProfile(username)
	if err != nil || p == nil {
		return p, err
	}
	if !mutate(p) {
		return p, nil
	}
	if err := saveContributorProfileLocked(p, false, false, removesAbandons); err != nil {
		return nil, err
	}
	return p, nil
}

// saveContributorProfileLocked is the body of saveContributorProfileTokenCAS;
// the caller holds contributorSaveMu.
func saveContributorProfileLocked(p *ContributorProfile, adminOverride, tokenUpdate, removesAbandons bool) error {
	// Reload the authoritative on-disk copy (bypasses any in-memory staleness).
	if cur, err := loadContributorProfile(p.GitHubUsername); err == nil && cur != nil {
		// Revocation is server-authoritative and terminal for non-admin writers:
		// never let a non-admin save move the tier out of a terminal state.
		if !adminOverride && isTerminalTier(cur.TrustTier) && !isTerminalTier(p.TrustTier) {
			p.TrustTier = cur.TrustTier
		}
		// Optimistic-concurrency: reject a stale writer whose base version is behind
		// the disk. A zero base version (legacy/unversioned caller) is exempt so
		// existing call sites keep working; those saves still get the terminal-tier
		// fence above.
		if (p.Version != 0 && p.Version < cur.Version) || (tokenUpdate && p.Version != cur.Version) {
			return errProfileConflict
		}
		if !tokenUpdate {
			p.RegistrationToken = cur.RegistrationToken
			p.TokenIssuedAt = cur.TokenIssuedAt
			p.TokenExpiresAt = cur.TokenExpiresAt
			p.TokenLastUsedAt = cur.TokenLastUsedAt
		}
		p.Version = cur.Version
		// Abandon records are append-only: a writer holding an older copy
		// must not drop one recorded since it loaded. A writer that loaded
		// under this lock and removed one on purpose (removesAbandons) is
		// the only exception.
		if !removesAbandons {
			p.AbandonedPRs = mergeContributorAbandons(cur.AbandonedPRs, p.AbandonedPRs)
		}
	}
	p.Abandoned = len(p.AbandonedPRs)
	p.Version++

	ensureDir(getContributorsDir())
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(getContributorsDir(), p.GitHubUsername+".json")
	tmpPath := path + ".tmp"
	// SECURITY (audit N12, CWE-522): owner-only. These profiles hold the
	// registration-token HASH plus contributor PII (username, avatar, trust
	// tier, activity), and 0644 made every one of them readable by any UID in
	// the pod — including agent UIDs. Compare the invite secret at :79, which
	// has always been 0600. The mode goes on the TEMP file, before the rename,
	// so there is no window where the final path is world-readable.
	if err := os.WriteFile(tmpPath, data, contributorProfileFileMode); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// errProfileConflict is returned by saveContributorProfileCAS when a stale writer's
// base version is behind the current on-disk version (H2). The caller should reload
// the profile, re-apply its intended change, and retry.
var errProfileConflict = fmt.Errorf("contributor profile version conflict")

func listContributorProfiles() []ContributorProfile {
	ensureDir(getContributorsDir())
	entries, err := os.ReadDir(getContributorsDir())
	if err != nil {
		return nil
	}
	var profiles []ContributorProfile
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(getContributorsDir(), e.Name()))
		if err != nil {
			continue
		}
		var p ContributorProfile
		if json.Unmarshal(data, &p) == nil && p.GitHubUsername != "" && p.ContributorID != "" {
			profiles = append(profiles, p)
		}
	}
	return profiles
}

func createContributorProfile(username string, policies ...contributorTokenPolicy) (*ContributorProfile, string) {
	cid := "c-" + randomHex(6)
	token := randomHex(32)
	now := time.Now().UTC()
	p := &ContributorProfile{
		GitHubUsername:    username,
		ContributorID:     cid,
		RegistrationToken: sha256Hex(token),
		TokenPlain:        token,
		RegisteredAt:      now.Format(time.RFC3339),
		RateLimits: ContributorRateLimits{
			MaxConcurrent: 1,
			MaxPerHour:    3,
			MaxPerDay:     10,
		},
	}
	applyContributorTierChange(p, contributorTierNewcomer, tierChangeByRegistration, "self-registered", tierChangeSourceRegistration, now)
	policyOrDefault(policies).issue(p, now)
	_ = saveContributorProfile(p)
	return p, token
}

func findContributor(id string) *ContributorProfile {
	if strings.Contains(id, "/") || strings.Contains(id, "\\") || strings.Contains(id, "..") {
		return nil
	}
	// Fast path: try direct file lookup by username (O(1) disk read)
	if p, err := loadContributorProfile(id); err == nil {
		return p
	}
	// Slow path: scan all profiles to match by contributor_id OR by GitHub
	// username case-insensitively. The fast path above is an exact-case file
	// lookup, but a GitHub login's case is not stable across the surfaces that
	// call us: the profile file is written under whatever case first registered
	// it, while a viewer resolved from the OAuth session (resolveViewerUsername)
	// can arrive in a different case. The Leaderboard's "YOU" badge already
	// matches the viewer to their row case-insensitively (uname.toLowerCase()
	// === ccMeUsername.toLowerCase()), so the interests attach on the queue
	// endpoint must resolve the SAME contributor the SAME way — otherwise a
	// signed-in, leaderboard-present contributor whose stored filename differs
	// only in case gets a nil profile and the "My label interests" editor never
	// un-hides (issue #2637 follow-up). EqualFold mirrors the leaderboard match.
	profiles := listContributorProfiles()
	for i := range profiles {
		if profiles[i].ContributorID == id || strings.EqualFold(profiles[i].GitHubUsername, id) {
			return &profiles[i]
		}
	}
	return nil
}

// ContributorTrustTierByLogin returns the operator-set trust tier recorded in
// this hive's contributor registry for a GitHub login (case-insensitive), or
// ok=false when the login has no profile. It is the registry read behind the
// contributor-lane auto-merge registry admission path (automerge.Options.
// ContributorRegistryTier): the tier on the profile, not a claim marker, is
// the operator's statement of trust for the login.
func ContributorTrustTierByLogin(login string) (tier string, ok bool) {
	login = strings.TrimSpace(strings.TrimPrefix(login, "@"))
	if login == "" {
		return "", false
	}
	p := findContributor(login)
	if p == nil || !strings.EqualFold(p.GitHubUsername, login) {
		return "", false
	}
	return p.TrustTier, true
}

// ContributorTierAndVerifiedByLogin returns the contributor registry's tier
// for a GitHub login and whether the profile has proven it owns that login
// (GitHubVerifiedAt set), or ok=false when the login has no profile. It is
// the registry read behind the clanker-requested policy's tier approval
// source (hivecommons/hive#23935): a tier approves only a verified login,
// and a revoked profile never approves (the caller checks the tier).
func ContributorTierAndVerifiedByLogin(login string) (tier string, verified bool, ok bool) {
	login = strings.TrimSpace(strings.TrimPrefix(login, "@"))
	if login == "" {
		return "", false, false
	}
	p := findContributor(login)
	if p == nil || !strings.EqualFold(p.GitHubUsername, login) {
		return "", false, false
	}
	return p.TrustTier, strings.TrimSpace(p.GitHubVerifiedAt) != "", true
}

// ContributorTierRevoked is the terminal tier a revoked contributor profile
// carries; it never approves anything.
const ContributorTierRevoked = "revoked"

func registrationTokenFromAuthorization(r *http.Request) string {
	authz := r.Header.Get("Authorization")
	if strings.HasPrefix(authz, "Bearer ") {
		const bearerPrefixLen = 7 // len("Bearer ")
		return authz[bearerPrefixLen:]
	}
	if strings.HasPrefix(authz, "token ") {
		const tokenPrefixLen = 6 // len("token ")
		return authz[tokenPrefixLen:]
	}
	return ""
}

func (s *Server) contributorProfileFromAuthorization(r *http.Request) *ContributorProfile {
	p, _ := authenticateContributorToken(registrationTokenFromAuthorization(r), s.contributorTokenPolicy())
	return p
}

// reissueContributorToken generates a new registration token for an existing
// contributor, invalidating the previous one. Returns the new plaintext token.
// Its only caller (handleContributeReissueToken) has just validated a GitHub
// token for p.GitHubUsername, so the login is recorded as verified (#12041).
func reissueContributorToken(p *ContributorProfile, policies ...contributorTokenPolicy) string {
	const tokenBytes = 32 // 256-bit token
	newToken := randomHex(tokenBytes)
	p.RegistrationToken = sha256Hex(newToken)
	p.TokenPlain = ""
	p.GitHubVerifiedAt = time.Now().UTC().Format(time.RFC3339)
	policyOrDefault(policies).issue(p, time.Now().UTC())
	if err := saveContributorProfileTokenCAS(p, false, true); err != nil {
		return ""
	}
	return newToken
}

// Trust tier names the registry stores. The admin handler validates against
// this set; the lane and relay read the raw string.
const (
	contributorTierNewcomer    = "newcomer"
	contributorTierContributor = "contributor"
	contributorTierTrusted     = "trusted"
	contributorTierMerger      = "merger"
	contributorTierAdvisor     = "advisor"
	contributorTierRevoked     = "revoked"
)

// Actors and sources recorded on a ContributorTierChange. By is an operator
// login for operator changes; these constants cover the machine writers.
const (
	tierChangeByAutoPromotion = "hive:auto-promotion"
	tierChangeByRegistration  = "hive:registration"

	tierChangeSourceOperator      = "operator"
	tierChangeSourceAutoPromotion = "auto-promotion"
	tierChangeSourceRegistration  = "registration"

	// contributorTierHistoryMax bounds the per-profile history; a tier is
	// changed by hand a handful of times over a contributor's life, so the
	// oldest entries are dropped only under pathological churn.
	contributorTierHistoryMax = 50
	// contributorTierReasonMax bounds the operator-supplied reason text.
	contributorTierReasonMax = 240
)

// auditActionContributorTierChanged is the audit.jsonl action every tier
// change writes, alongside the TierHistory entry on the profile.
const auditActionContributorTierChanged = "contributor-tier-changed"

// ContributorTierChange is one entry of ContributorProfile.TierHistory.
type ContributorTierChange struct {
	Tier   string `json:"tier"`
	Prev   string `json:"prev,omitempty"`
	At     string `json:"at"`
	By     string `json:"by"`
	Reason string `json:"reason,omitempty"`
	Source string `json:"source"`
}

// applyContributorTierChange moves p to tier and records the change on
// TierHistory. It returns the entry and true when the tier actually changed;
// a write of the tier the profile already holds is a no-op that touches
// neither TrustTier nor the history, so repeated saves never spam it.
func applyContributorTierChange(p *ContributorProfile, tier, by, reason, source string, now time.Time) (ContributorTierChange, bool) {
	if p == nil {
		return ContributorTierChange{}, false
	}
	tier = strings.ToLower(strings.TrimSpace(tier))
	if tier == "" || tier == p.TrustTier {
		return ContributorTierChange{}, false
	}
	reason = strings.TrimSpace(sanitizeString(reason))
	if len(reason) > contributorTierReasonMax {
		reason = reason[:contributorTierReasonMax]
	}
	ch := ContributorTierChange{
		Tier:   tier,
		Prev:   p.TrustTier,
		At:     now.UTC().Format(time.RFC3339),
		By:     strings.TrimSpace(by),
		Reason: reason,
		Source: source,
	}
	p.TrustTier = tier
	p.TierHistory = append(p.TierHistory, ch)
	if n := len(p.TierHistory); n > contributorTierHistoryMax {
		p.TierHistory = append([]ContributorTierChange(nil), p.TierHistory[n-contributorTierHistoryMax:]...)
	}
	return ch, true
}

// currentTierChange is the history entry that set the tier the profile holds
// now, or false when the tier predates history (legacy profile) or the
// history was rewritten past it.
func currentTierChange(p *ContributorProfile) (ContributorTierChange, bool) {
	if p == nil {
		return ContributorTierChange{}, false
	}
	for i := len(p.TierHistory) - 1; i >= 0; i-- {
		if p.TierHistory[i].Tier == p.TrustTier {
			return p.TierHistory[i], true
		}
	}
	return ContributorTierChange{}, false
}

// tierChangeAuditDetail is the audit.jsonl detail for a tier change: the
// same fields as the TierHistory entry, in the key=value form the rest of
// the log uses.
func tierChangeAuditDetail(username string, ch ContributorTierChange) string {
	return auditDetail("username", username, "tier", ch.Tier, "prev", ch.Prev, "by", ch.By, "reason", ch.Reason, "source", ch.Source)
}
