package dashboard

import (
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"golang.org/x/time/rate"
)

const (
	externalJoinReviewTTL = 24 * time.Hour
	externalAgentTokenTTL = time.Hour
	// externalJoinLimit is the global backstop on enrollments;
	// externalJoinSourceLimit caps how many unfinished device-flow starts one
	// source address may hold. Only starting/authorizing requests count: they
	// are anonymous and live at most 15 minutes, whereas pending reviews (24h)
	// and issued tokens (1h) belong to an already verified sponsor and must not
	// occupy a source's slots. The source is the connection's remote address;
	// forwarding headers are never trusted, so behind a reverse proxy the cap
	// applies to the proxy address as a whole. The route is meant for direct
	// tailnet access.
	externalJoinLimit       = 256
	externalJoinSourceLimit = 4
	externalJoinMaxSources  = 4096

	// Limiter and flow timing policy; contributor-mcp-join.md documents these.
	externalJoinStartInterval = 100 * time.Millisecond // global start backstop refill
	externalJoinStartBurst    = 50
	externalJoinSrcStartEvery = time.Second // per-source start refill
	externalJoinSrcStartBurst = 5
	externalJoinSrcPollRate   = rate.Limit(5) // per-source poll and whoami, per second
	externalJoinSrcPollBurst  = 20
	externalJoinStartingTTL   = time.Minute      // a start must reach GitHub within this
	externalJoinFlowMaxTTL    = 15 * time.Minute // cap on GitHub's device-code lifetime
	externalJoinMinInterval   = 5                // seconds; floor on the poll interval
	externalJoinSlowDownBump  = 5 * time.Second

	scopeContributorClaim  = "contributor:claim"
	scopeContributorSubmit = "contributor:submit"
	// externalAgentTier and externalAgentMaxClaims are the fixed credential
	// policy for every enrolled agent: no stored record promotes one yet.
	externalAgentTier      = "newcomer"
	externalAgentMaxClaims = 1
)

// externalAgentScopes lists every scope an issued token carries.
var externalAgentScopes = []string{scopeContributorClaim, scopeContributorSubmit}

var externalAgentName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}$`)

type externalAgentIdentity struct {
	Identity  string   `json:"identity"`
	Tier      string   `json:"tier"`
	Scopes    []string `json:"scopes"`
	MaxClaims int      `json:"max_claims"`
}

type externalJoinRequest struct {
	ID         string    `json:"id"`
	Identity   string    `json:"identity"`
	Status     string    `json:"status"`
	ExpiresAt  time.Time `json:"expires_at"`
	Source     string    `json:"source"`
	StartedAt  time.Time `json:"started_at"`
	agent      string
	secret     [32]byte
	deviceCode string
	interval   time.Duration
	nextPoll   time.Time
	polling    bool
	tokenHash  [32]byte
}

// Enrollment credentials are separate from relay and dashboard ones; a restart ends them.
type externalAgentJoin struct {
	mu       sync.Mutex
	requests map[string]*externalJoinRequest
	starts   *rate.Limiter // global backstop, applied after the per-source limiter
	startSrc *sourceLimiters
	pollSrc  *sourceLimiters // poll, whoami and MCP traffic, per source (MCP: per agent once authenticated)
	tools    *externalAgentTools
}

// sourceLimiters keeps one token bucket per source address so one caller
// cannot drain the budget of the others.
type sourceLimiters struct {
	mu    sync.Mutex
	m     map[string]*rate.Limiter
	limit rate.Limit
	burst int
}

func newSourceLimiters(limit rate.Limit, burst int) *sourceLimiters {
	return &sourceLimiters{m: make(map[string]*rate.Limiter), limit: limit, burst: burst}
}

func (s *sourceLimiters) allow(source string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.m) >= externalJoinMaxSources {
		s.m = make(map[string]*rate.Limiter)
	}
	l, ok := s.m[source]
	if !ok {
		l = rate.NewLimiter(s.limit, s.burst)
		s.m[source] = l
	}
	return l.Allow()
}

func newExternalAgentJoin() *externalAgentJoin {
	return &externalAgentJoin{
		requests: make(map[string]*externalJoinRequest),
		starts:   rate.NewLimiter(rate.Every(externalJoinStartInterval), externalJoinStartBurst),
		startSrc: newSourceLimiters(rate.Every(externalJoinSrcStartEvery), externalJoinSrcStartBurst),
		pollSrc:  newSourceLimiters(externalJoinSrcPollRate, externalJoinSrcPollBurst),
	}
}

// heldStarts counts the unfinished device-flow starts a source holds. The
// caller holds j.mu.
func (j *externalAgentJoin) heldStarts(source string) int {
	held := 0
	for _, other := range j.requests {
		if other.Source == source && (other.Status == "starting" || other.Status == "authorizing") {
			held++
		}
	}
	return held
}

func (j *externalAgentJoin) prune(now time.Time) {
	for id, req := range j.requests {
		if !now.Before(req.ExpiresAt) {
			delete(j.requests, id)
		}
	}
}

// authenticate is the scoped credential check for contributor MCP operations.
// A token is only valid for an approved identity and the specified scope.
func (j *externalAgentJoin) authenticate(token, scope string, now time.Time) (externalAgentIdentity, bool) {
	if token == "" || (scope != scopeContributorClaim && scope != scopeContributorSubmit) {
		return externalAgentIdentity{}, false
	}
	digest := sha256.Sum256([]byte(token))
	j.mu.Lock()
	defer j.mu.Unlock()
	j.prune(now)
	for _, req := range j.requests {
		if req.Status == "issued" && subtle.ConstantTimeCompare(req.tokenHash[:], digest[:]) == 1 {
			return externalAgentIdentity{Identity: req.Identity, Tier: externalAgentTier, Scopes: slices.Clone(externalAgentScopes), MaxClaims: externalAgentMaxClaims}, true
		}
	}
	return externalAgentIdentity{}, false
}

// authenticateExternalAgent is the shared boundary for contributor_mcp_tools.go.
func (s *Server) authenticateExternalAgent(token, scope string) (externalAgentIdentity, bool) {
	if s.externalAgentJoin == nil || s.deps == nil || s.deps.Config == nil || !s.deps.Config.Contribute.ExternalAgentJoin || !s.githubSignInEnabled() {
		return externalAgentIdentity{}, false
	}
	return s.externalAgentJoin.authenticate(token, scope, time.Now())
}

func (s *Server) externalJoinLogger() *slog.Logger {
	if s != nil && s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

func (s *Server) registerExternalAgentJoinRoutes() {
	j := newExternalAgentJoin()
	s.externalAgentJoin = j
	enabled := func(w http.ResponseWriter) bool {
		w.Header().Set("Cache-Control", "no-store")
		if s.deps == nil || s.deps.Config == nil || !s.deps.Config.Contribute.ExternalAgentJoin || !s.githubSignInEnabled() {
			jsonError(w, "external agent enrollment disabled", http.StatusNotFound)
			return false
		}
		return true
	}
	s.mux.HandleFunc("POST /api/contribute/mcp/join", func(w http.ResponseWriter, r *http.Request) {
		if !enabled(w) {
			return
		}
		if !j.startSrc.allow(clientAddress(r)) || !j.starts.Allow() {
			jsonError(w, "join rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		var body struct {
			Agent string `json:"agent"`
		}
		if decodeBody(r, &body) != nil || !externalAgentName.MatchString(body.Agent) {
			jsonError(w, "invalid agent name", http.StatusBadRequest)
			return
		}
		id, err := newDeviceFlowID()
		if err != nil {
			jsonError(w, "could not start enrollment", http.StatusInternalServerError)
			return
		}
		secret, err := newDeviceFlowID()
		if err != nil {
			jsonError(w, "could not start enrollment", http.StatusInternalServerError)
			return
		}
		now := time.Now()
		j.mu.Lock()
		j.prune(now)
		source := clientAddress(r)
		if j.heldStarts(source) >= externalJoinSourceLimit {
			j.mu.Unlock()
			jsonError(w, "too many pending enrollments from this address", http.StatusTooManyRequests)
			return
		}
		if len(j.requests) >= externalJoinLimit {
			j.mu.Unlock()
			jsonError(w, "enrollment capacity reached", http.StatusTooManyRequests)
			return
		}
		req := &externalJoinRequest{ID: id, agent: body.Agent, Source: source, StartedAt: now, secret: sha256.Sum256([]byte(secret)), Status: "starting", ExpiresAt: now.Add(externalJoinStartingTTL)}
		j.requests[id] = req
		j.mu.Unlock()
		gh := s.deps.Config.GitHub
		state, err := github.StartDeviceFlow(gh.OAuthClientIDResolved(), gh.OAuthBaseURL(), gh.OAuthAPIURL())
		j.mu.Lock()
		defer j.mu.Unlock()
		if err != nil || state == nil || state.DeviceCode == "" || state.ExpiresIn <= 0 || j.requests[id] != req {
			delete(j.requests, id)
			s.externalJoinLogger().Warn("external agent join: GitHub device flow start failed", "error", err, "source", source)
			jsonError(w, "GitHub device flow unavailable", http.StatusBadGateway)
			return
		}
		req.deviceCode = state.DeviceCode
		req.interval = time.Duration(max(externalJoinMinInterval, state.Interval)) * time.Second
		req.nextPoll = time.Now().Add(req.interval)
		req.ExpiresAt = time.Now().Add(min(time.Duration(state.ExpiresIn)*time.Second, externalJoinFlowMaxTTL))
		req.Status = "authorizing"
		jsonResponse(w, map[string]any{"id": id, "secret": secret, "user_code": state.UserCode, "verification_uri": state.VerificationURI, "expires_at": req.ExpiresAt, "interval": int(req.interval.Seconds())})
	})
	s.mux.HandleFunc("POST /api/contribute/mcp/join/poll", func(w http.ResponseWriter, r *http.Request) {
		if !enabled(w) {
			return
		}
		if !j.pollSrc.allow(clientAddress(r)) {
			jsonError(w, "poll rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		var body struct {
			ID     string `json:"id"`
			Secret string `json:"secret"`
		}
		if decodeBody(r, &body) != nil {
			jsonError(w, "invalid enrollment", http.StatusBadRequest)
			return
		}
		j.mu.Lock()
		j.prune(time.Now())
		req := j.requests[body.ID]
		digest := sha256.Sum256([]byte(body.Secret))
		if req == nil || body.Secret == "" || subtle.ConstantTimeCompare(req.secret[:], digest[:]) != 1 {
			j.mu.Unlock()
			jsonError(w, "invalid enrollment", http.StatusUnauthorized)
			return
		}
		if req.Status == "approved" {
			token, err := newDeviceFlowID()
			if err != nil {
				j.mu.Unlock()
				jsonError(w, "could not issue credential", http.StatusInternalServerError)
				return
			}
			token = "hive_contrib_" + token
			req.tokenHash = sha256.Sum256([]byte(token))
			req.secret = [32]byte{}
			req.Status = "issued"
			req.ExpiresAt = time.Now().Add(externalAgentTokenTTL)
			expires := req.ExpiresAt
			j.mu.Unlock()
			jsonResponse(w, map[string]any{"status": "issued", "token": token, "expires_at": expires})
			return
		}
		if req.Status != "authorizing" {
			status := req.Status
			j.mu.Unlock()
			jsonResponse(w, map[string]string{"status": status})
			return
		}
		if req.polling || time.Now().Before(req.nextPoll) {
			j.mu.Unlock()
			jsonError(w, "poll too early", http.StatusTooManyRequests)
			return
		}
		req.polling = true
		code := req.deviceCode
		j.mu.Unlock()
		gh := s.deps.Config.GitHub
		token, status, err := github.PollDeviceFlow(gh.OAuthClientIDResolved(), code, gh.OAuthBaseURL(), gh.OAuthAPIURL())
		var user *github.GitHubUser
		if err == nil && status == "complete" {
			user, err = github.ValidateTokenWithContext(r.Context(), token, gh.OAuthAPIURL())
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.requests[body.ID] != req || req.Status != "authorizing" || !time.Now().Before(req.ExpiresAt) {
			jsonError(w, "enrollment expired or revoked", http.StatusUnauthorized)
			return
		}
		req.polling = false
		if err != nil {
			if status == "" {
				// Transport or parse failure reaching GitHub: the device code is
				// still unspent, so keep the enrollment and let the agent retry.
				req.nextPoll = time.Now().Add(req.interval)
				s.externalJoinLogger().Warn("external agent join: GitHub poll unavailable", "error", err, "source", req.Source)
				jsonError(w, "GitHub temporarily unavailable, retry", http.StatusBadGateway)
				return
			}
			// GitHub rejected the flow (denied/expired) or the code was spent and
			// the identity lookup failed; the enrollment cannot continue.
			delete(j.requests, body.ID)
			s.externalJoinLogger().Warn("external agent join: GitHub authorization failed", "error", err, "status", status, "source", req.Source)
			jsonError(w, "GitHub authorization failed", http.StatusUnauthorized)
			return
		}
		if status == "slow_down" {
			req.interval += externalJoinSlowDownBump
		}
		req.nextPoll = time.Now().Add(req.interval)
		if status == "authorization_pending" || status == "slow_down" {
			jsonResponse(w, map[string]string{"status": status})
			return
		}
		if user == nil || !externalAgentName.MatchString(strings.ToLower(user.Login)) {
			delete(j.requests, body.ID)
			s.externalJoinLogger().Warn("external agent join: GitHub identity unusable", "source", req.Source)
			jsonError(w, "GitHub identity unavailable", http.StatusUnauthorized)
			return
		}
		req.Identity = strings.ToLower(user.Login) + "/" + req.agent
		for _, other := range j.requests {
			if other != req && other.Identity == req.Identity && other.Status != "revoked" {
				delete(j.requests, body.ID)
				jsonError(w, "identity already enrolled", http.StatusConflict)
				return
			}
		}
		req.deviceCode = ""
		req.Status = "pending"
		req.ExpiresAt = time.Now().Add(externalJoinReviewTTL)
		s.audit.Log(user.Login, "external_agent_join", req.Identity, "source="+req.Source+" started="+req.StartedAt.UTC().Format(time.RFC3339))
		jsonResponse(w, map[string]string{"status": req.Status, "identity": req.Identity})
	})
	s.mux.HandleFunc("GET /api/contribute/mcp/whoami", func(w http.ResponseWriter, r *http.Request) {
		if !enabled(w) {
			return
		}
		if !j.pollSrc.allow(clientAddress(r)) {
			jsonError(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		identity, valid := s.authenticateExternalAgent(token, "contributor:claim")
		if !ok || !valid {
			jsonError(w, "invalid contributor credential", http.StatusUnauthorized)
			return
		}
		jsonResponse(w, identity)
	})
	s.mux.HandleFunc("GET /api/contributors/mcp/join", func(w http.ResponseWriter, r *http.Request) {
		if !enabled(w) || !requireOwnerRole(w, r) {
			return
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		j.prune(time.Now())
		requests := make([]externalJoinRequest, 0)
		for _, req := range j.requests {
			if req.Identity != "" {
				requests = append(requests, *req)
			}
		}
		jsonResponse(w, requests)
	})
	s.mux.HandleFunc("POST /api/contributors/mcp/join/{id}/{decision}", func(w http.ResponseWriter, r *http.Request) {
		if !enabled(w) || !requireOwnerRole(w, r) {
			return
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		j.prune(time.Now())
		req := j.requests[r.PathValue("id")]
		if req == nil || req.Identity == "" {
			jsonError(w, "enrollment not found", http.StatusNotFound)
			return
		}
		switch r.PathValue("decision") {
		case "approve":
			if req.Status != "pending" {
				jsonError(w, "enrollment is not pending", http.StatusConflict)
				return
			}
			req.Status = "approved"
		case "revoke":
			req.Status = "revoked"
			req.secret = [32]byte{}
			req.tokenHash = [32]byte{}
		default:
			jsonError(w, "invalid decision", http.StatusBadRequest)
			return
		}
		s.auditFromRequest(r, "external_agent_"+r.PathValue("decision"), req.Identity, "source="+req.Source+" started="+req.StartedAt.UTC().Format(time.RFC3339))
		jsonResponse(w, req)
	})
	s.registerExternalAgentToolRoutes(enabled)
}
