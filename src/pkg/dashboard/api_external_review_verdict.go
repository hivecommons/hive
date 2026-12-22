package dashboard

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// External review verdicts (a ClankeR on an operator's laptop delivering a
// review verdict to the hive).
//
// A reviewer outside the hive can post a GitHub comment, but the Activity
// Monitor's "Review n/5" counter only advances when a structured verdict
// reaches the hive's own review.Collect path. POST
// /api/contribute/review-verdict is that path: the caller authenticates with
// the same server-verified identity the contributor relay uses (a dashboard
// session, or a GitHub bearer token validated against the API, never an
// X-Hive-User header alone), the hive checks review.external_verdicts for the
// reviewer role, and ghpkg.Client.SubmitExternalVerdict performs the same
// admission and recording a resident verdict does.
//
// The route lives under /api/contribute so the dashboard middleware lets the
// bearer-token caller reach the handler; the handler does the real
// authentication and fails closed on an unknown caller.

const externalVerdictMaxBodyBytes = 1 << 20

type externalVerdictHTTPRequest struct {
	Repo    string          `json:"repo"`
	Number  int             `json:"number"`
	HeadSHA string          `json:"head_sha"`
	Body    string          `json:"body"`
	Report  json.RawMessage `json:"report"`
	// Instance and Role identify the reviewer-farm worker that claimed this
	// item's review lane (POST /api/contribute/role-work/claim): the hub
	// composes the claim holder as login#instance. Both are optional; a
	// verdict that sends them is checked against the lane claim so a STALE
	// holder — a worker whose claim expired after it died and whose item was
	// taken over by another worker of the SAME login — has its late verdict
	// refused instead of racing the new holder's turn. The check runs after
	// the verdict grant and never names another contributor: a claim held by
	// a different login does not refuse a verdict. A verdict without an
	// instance keeps today's behaviour, and an item nobody holds is claim
	// bookkeeping, not a verdict precondition.
	Instance string `json:"instance,omitempty"`
	Role     string `json:"role,omitempty"`
	// PostComment is the per-perspective delivery option. Omitted (the
	// default every existing caller keeps) posts the comment-only review
	// exactly as before. false records the perspective verdict and posts
	// nothing, so a reviewer that judges one perspective at a time advances
	// the Activity Monitor's "Review n/5" chevrons step by step; the
	// submission that completes the head's coverage posts the one aggregated
	// comment. true is the same as omitting it.
	PostComment *bool `json:"post_comment,omitempty"`
}

// resolveExternalReviewerIdentity returns the server-verified GitHub login of
// the caller, or "" when anonymous. It accepts a dashboard session or a
// GitHub token validated live against the API. It deliberately does NOT
// accept a bare X-Hive-User header: the external verdict route writes review
// state and must not trust a header a caller could set on a directly exposed
// spoke.
func (s *Server) resolveExternalReviewerIdentity(r *http.Request) string {
	if sess := s.sessionFromRequest(r); sess != nil {
		// Only a proven GitHub login link counts. sess.Username is the forge
		// or hub IdP display name, which need not be a GitHub login, and an
		// account named like a granted reviewer must not inherit the grant.
		return sess.activeGitHubLogin(time.Now())
	}
	token := registrationTokenFromAuthorization(r)
	if token == "" {
		return ""
	}
	apiURL := ""
	if s.deps != nil && s.deps.Config != nil {
		apiURL = s.deps.Config.GitHub.OAuthAPIURL()
	}
	return validateGitHubToken(token, apiURL)
}

func (s *Server) handleContributeReviewVerdict(w http.ResponseWriter, r *http.Request) {
	var req externalVerdictHTTPRequest
	r.Body = http.MaxBytesReader(w, r.Body, externalVerdictMaxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "invalid verdict request JSON: "+err.Error(), http.StatusBadRequest)
		return
	}

	login := s.resolveExternalReviewerIdentity(r)
	if login == "" {
		jsonError(w, "GitHub identity required to submit a review verdict", http.StatusUnauthorized)
		return
	}
	if s.deps == nil || s.deps.GHClient == nil {
		jsonError(w, "review verdict recording is not available on this hive", http.StatusServiceUnavailable)
		return
	}
	s.installExternalReviewerGrant()
	// A verdict that names the worker instance it claimed the review lane
	// with is checked against that claim — but only after the verdict grant,
	// and only against the caller's OWN login's fleet: the check exists for
	// the takeover inside one login's farm (this worker died, its claim
	// expired after the lane TTL, a coworker took the item over), so the late
	// verdict is refused as a stale holder instead of racing the new holder's
	// turn. A live claim held by ANOTHER login never refuses a verdict — the
	// claim serializes a login's own workers, and a reviewer holding a claim
	// must not be able to suppress a different worker's verdict — and a
	// caller the grant does not admit learns nothing about any claim. A
	// verdict without an instance is not checked, and an item nobody holds is
	// fine either way — the claim is bookkeeping, never a verdict
	// precondition.
	if req.Instance != "" && s.deps.GHClient.ExternalReviewerAllowed(login, req.Repo) {
		role := normalizeAgentRole(req.Role)
		if role == "" {
			role = "reviewer"
		}
		holder := laneClaimHolder(login, req.Instance)
		if claims := s.clankerLaneClaims(); claims != nil {
			if claim, held := claims.liveClaim(role, req.Repo, req.Number); held && !strings.EqualFold(claim.Holder, holder) && holderBelongsToLogin(claim.Holder, login) {
				// The same {ok, status, reason} shape every other verdict
				// refusal answers with, so a client reading `.reason` (the
				// shipped bin/hive-review-verdict.sh) prints this one too.
				writeJSONStatus(w, http.StatusConflict, map[string]any{
					"ok":              false,
					"status":          "stale_holder",
					"reason":          "stale holder: the " + role + " lane claim for " + req.Repo + "#" + strconv.Itoa(req.Number) + " is held by another worker of " + login + "; this worker's claim expired and a coworker took the item over",
					"github_username": login,
				})
				return
			}
		}
	}

	out, _ := s.deps.GHClient.SubmitExternalVerdict(r.Context(), ghpkg.ExternalVerdictRequest{
		Repo:        req.Repo,
		Number:      req.Number,
		HeadSHA:     req.HeadSHA,
		Login:       login,
		Body:        req.Body,
		Report:      string(req.Report),
		Instance:    req.Instance,
		PostComment: req.PostComment,
	})
	status := http.StatusOK
	if !out.OK {
		switch out.Status {
		case ghpkg.ExternalVerdictRefusedUnauthorized:
			status = http.StatusForbidden
		case ghpkg.ExternalVerdictRefusedDuplicate, ghpkg.ExternalVerdictRefusedRedCI:
			status = http.StatusConflict
		case ghpkg.ExternalVerdictRefusedRateLimit:
			status = http.StatusTooManyRequests
		case ghpkg.ExternalVerdictRefusedAuthor:
			status = http.StatusForbidden
		case ghpkg.ExternalVerdictRefusedShape, ghpkg.ExternalVerdictRefusedStaleHead:
			status = http.StatusUnprocessableEntity
		case ghpkg.ExternalVerdictFailedPost, ghpkg.ExternalVerdictFailedRecord:
			status = http.StatusBadGateway
		default:
			status = http.StatusBadRequest
		}
	}
	resp := map[string]any{
		"ok":               out.OK,
		"status":           out.Status,
		"reason":           out.Reason,
		"perspective":      out.Perspective,
		"head_sha":         out.HeadSHA,
		"comment_posted":   out.CommentPosted,
		"comment_deferred": out.CommentDeferred,
		"recorded":         out.Recorded,
		"github_username":  login,
	}
	// A rate-limited answer says how long to wait: the HTTP-standard
	// Retry-After header plus a retry_after_s field, so a delivery client
	// that reads either can hold the finished verdict and redeliver it after
	// the wait instead of discarding the review (hivecommons/hive#25951).
	if out.RetryAfterSeconds > 0 {
		resp["retry_after_s"] = out.RetryAfterSeconds
		w.Header().Set("Retry-After", strconv.Itoa(out.RetryAfterSeconds))
	}
	// A combined submission names every perspective it recorded. A single
	// object's response is unchanged: it carries only the one perspective
	// field it always has.
	if len(out.Perspectives) > 0 {
		resp["perspectives"] = out.Perspectives
	}
	// A mixed array also names the perspectives it skipped because a verdict
	// for this PR, head and perspective was already recorded. The two sets are
	// disjoint and together cover the submitted array, so a fan-out caller can
	// see that its new work landed and its repeated work did not.
	if len(out.Skipped) > 0 {
		resp["skipped"] = out.Skipped
	}
	writeJSONStatus(w, status, resp)
}

// handleContributeReviewVerdictCapabilities answers the capability probe the
// off-pod reviewer client (bin/hive-review-verdict.sh) sends before it
// delivers perspectives one at a time. It is read-only and names only the
// protocol options this hive's verdict route honours, so a client that talks
// to an older hive can fall back to the single combined submission instead of
// discovering the gap by posting one comment per perspective.
//
// It requires the same server-verified identity the POST does. It reads no
// state, but an open route on the verdict path still looks like an unguarded
// write surface to anyone probing a directly exposed spoke, and the client
// sends its token on the probe anyway.
func (s *Server) handleContributeReviewVerdictCapabilities(w http.ResponseWriter, r *http.Request) {
	if s.resolveExternalReviewerIdentity(r) == "" {
		jsonError(w, "GitHub identity required to probe the review verdict route", http.StatusUnauthorized)
		return
	}
	writeJSONStatus(w, http.StatusOK, map[string]any{
		"ok": true,
		// post_comment: the route honours post_comment:false, recording a
		// perspective verdict without posting, and posts the one aggregated
		// comment when the head's coverage completes.
		"post_comment": true,
	})
}

// writeJSONStatus writes v as JSON with the given status. Kept local so the
// handler's refusals carry the same fields as its success.
func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// installExternalReviewerGrant installs the review.external_verdicts grant,
// the owner exemption and the admission limits from the live config, so a
// change applies to the next verdict without a restart. A missing config
// fails closed. Both the HTTP verdict route and owner-assigned ClankeR
// reviews (hivecommons/hive#25133) call it before SubmitExternalVerdict.
func (s *Server) installExternalReviewerGrant() {
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return
	}
	cfg := s.deps.Config
	// The managed set is resolved per install, so an @managed grant follows
	// project.repos without a restart and without enumerating it.
	var managedRepos []string
	if cfg != nil {
		managedRepos = cfg.ManagedRepos()
	}
	s.deps.GHClient.SetExternalReviewerFunc(func(login, repo string) (bool, string) {
		if cfg == nil {
			return false, "no hive config loaded; external review verdicts are refused"
		}
		return cfg.Review.ExternalVerdicts.Allowed(login, repo, managedRepos)
	})
	// The owner exemption to the self-review rule: a missing config fails
	// closed (nobody is an owner).
	s.deps.GHClient.SetExternalVerdictOwnerFunc(s.isOwnerLogin)
	// The config loader has already validated the limits; an absent config
	// keeps the defaults.
	reviewerLimit, prLimit := config.DefaultExternalVerdictReviewerLimitPerHour, config.DefaultExternalVerdictPRLimitPerHour
	if cfg != nil {
		reviewerLimit, prLimit = cfg.Review.ExternalVerdicts.LimitsPerHour()
	}
	s.deps.GHClient.SetExternalVerdictLimits(reviewerLimit, prLimit)
	// The per-login aggregate bound is derived per login (an explicit
	// review.external_verdicts.login_limit_per_hour, or the login's reviewer
	// grant max_runners times the per-worker limit), so it is a resolver
	// rather than a flat value. Consulted per submission, so a grant change
	// applies to the next verdict without a restart; a missing config keeps
	// the fail-closed default the client applies on its own.
	s.deps.GHClient.SetExternalVerdictLoginLimitFunc(func(login string) int {
		if cfg == nil {
			return config.DefaultExternalVerdictLoginLimitPerHour
		}
		return cfg.ExternalVerdictLoginLimitPerHour(login)
	})
}
