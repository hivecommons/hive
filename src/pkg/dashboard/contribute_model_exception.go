package dashboard

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// ContributorModelException lets one contributor use models the hive-wide
// Model Filter refuses, and optionally a lower effort floor, so the hive can
// test a model before deciding to allow it for everyone (#24114). It widens
// model and effort admission only; trust tier, rate limits and review rules
// are untouched. It is never included in the public fleet response.
type ContributorModelException struct {
	Models []string `json:"models"`
	// MinReasoningEffort replaces the hive floor for this contributor: a ladder
	// level, or "none" for no floor. Empty leaves the hive floor in force.
	MinReasoningEffort string `json:"min_reasoning_effort,omitempty"`
	// ExpiresAt is zero only for a deliberate no-expiry grant.
	ExpiresAt time.Time `json:"expires_at,omitempty"`
	Note      string    `json:"note,omitempty"`
	GrantedBy string    `json:"granted_by,omitempty"`
	GrantedAt time.Time `json:"granted_at"`
}

// activeModelException returns the contributor's exception when it exists and
// has not expired at now.
func activeModelException(p *ContributorProfile, now time.Time) *ContributorModelException {
	if p == nil || p.ModelException == nil || p.TrustTier == "revoked" {
		return nil
	}
	ex := p.ModelException
	if !ex.ExpiresAt.IsZero() && !now.Before(ex.ExpiresAt) {
		return nil
	}
	return ex
}

// checkModelAllowedFor is checkModelAllowed with the contributor's exception.
// The hive-wide filter runs first; the exception is consulted only when it
// would refuse, and it admits only a named, non-empty model.
func (h *ContributeWSHub) checkModelAllowedFor(p *ContributorProfile, model string) (bool, []string) {
	ok, accepted := h.checkModelAllowed(model)
	if ok {
		return true, accepted
	}
	if ex := activeModelException(p, time.Now()); ex != nil && model != "" && config.MatchesModel(model, ex.Models) {
		return true, nil
	}
	return false, accepted
}

// checkEffortAllowedFor is checkEffortAllowed with the contributor's exception.
func (h *ContributeWSHub) checkEffortAllowedFor(p *ContributorProfile, backend, effort string) (bool, string) {
	ok, floor := h.checkEffortAllowed(backend, effort)
	if ok {
		return true, ""
	}
	ex := activeModelException(p, time.Now())
	if ex == nil || ex.MinReasoningEffort == "" {
		return false, floor
	}
	if ex.MinReasoningEffort == config.ModelExceptionNoFloor {
		return true, ""
	}
	meets, known := config.ReasoningEffortMeetsFloor(backend, effort, ex.MinReasoningEffort)
	if known && meets {
		return true, ""
	}
	return false, ex.MinReasoningEffort
}

// admittedByModelException reports whether the hive-wide checks alone would
// have refused this relay, so the connect audit row can mark it.
func (h *ContributeWSHub) admittedByModelException(p *ContributorProfile, model, backend, effort, fusionTier string) bool {
	if activeModelException(p, time.Now()) == nil {
		return false
	}
	// An empty model that reached this point was admitted pending (#24113),
	// not by the exception, which only ever admits a named model.
	if ok, _ := h.checkRelayModelAllowed(nil, backend, model, fusionTier); !ok && model != "" {
		return true
	}
	ok, _ := h.checkEffortAllowed(backend, effort)
	return !ok
}

// SetContributorModelException copies an owner-granted (or removed) model
// exception onto that contributor's live connections and re-runs the Model
// Filter on each, so a hold lifts or applies at once (#24654). A connection
// otherwise keeps the profile copy it took when it connected, so an exception
// granted afterwards would be ignored — a relay held when Reject Unknown
// Models was turned on stays held, and one admitted by a since-removed
// exception keeps being served — until the relay reconnects.
func (h *ContributeWSHub) SetContributorModelException(contributorID string, ex *ContributorModelException) {
	if h == nil || contributorID == "" {
		return
	}
	h.mu.RLock()
	var targets []*ContributorConnection
	for _, c := range h.connections {
		c.mu.Lock()
		matches := c.profile != nil && (c.profile.ContributorID == contributorID || strings.EqualFold(c.profile.GitHubUsername, contributorID))
		c.mu.Unlock()
		if matches {
			targets = append(targets, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.mu.Lock()
		if c.profile != nil {
			if ex == nil {
				c.profile.ModelException = nil
			} else {
				// Copy, so a later edit of the saved profile cannot mutate the
				// exception live connections run against.
				cp := *ex
				c.profile.ModelException = &cp
			}
		}
		c.mu.Unlock()
		h.recheckConnectionModel(c)
	}
}

// modelExceptionRevision identifies the stored exception and its contributor.
// Unrelated profile updates (for example task counters) do not invalidate it.
func modelExceptionRevision(p *ContributorProfile) string {
	data, _ := json.Marshal(p.ModelException)
	return fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(p.ContributorID+"\x00"+p.GitHubUsername+"\x00"+string(data))))
}

func (s *Server) handleContributorModelExceptionGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	p := findContributor(r.PathValue("id"))
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	revision := modelExceptionRevision(p)
	w.Header().Set("ETag", revision)
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, map[string]any{
		"github_username": p.GitHubUsername,
		"trust_tier":      p.TrustTier,
		"model_exception": p.ModelException,
		"revision":        revision,
	})
}

func (s *Server) handleContributorModelExceptionPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		Models             []string `json:"models"`
		MinReasoningEffort string   `json:"min_reasoning_effort"`
		ExpiresInDays      *int     `json:"expires_in_days"`
		NoExpiry           bool     `json:"no_expiry"`
		Note               string   `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "Invalid request", http.StatusBadRequest)
		return
	}
	models, effort, err := config.NormalizeModelExceptionRules(req.Models, req.MinReasoningEffort)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	var expires time.Time
	if !req.NoExpiry {
		days := config.DefaultModelExceptionDays
		if req.ExpiresInDays != nil {
			days = *req.ExpiresInDays
		}
		if days < 1 || days > 365 {
			jsonError(w, "expires_in_days must be between 1 and 365 (or set no_expiry)", http.StatusBadRequest)
			return
		}
		expires = now.Add(time.Duration(days) * 24 * time.Hour)
	}
	exception := &ContributorModelException{
		Models: models, MinReasoningEffort: effort, ExpiresAt: expires,
		Note: config.NormalizeModelExceptionNote(req.Note), GrantedBy: "owner", GrantedAt: now,
	}
	p, _ := updateModelException(w, r, exception)
	if p == nil {
		return
	}
	s.auditModelException(p, "model_exception_granted", fmt.Sprintf("models=%s effort=%s expires=%s",
		strings.Join(models, ","), effort, expires.Format(time.RFC3339)))
	if s.contributeHub != nil {
		s.contributeHub.SetContributorModelException(r.PathValue("id"), p.ModelException)
	}
	jsonResponse(w, map[string]any{"ok": true, "model_exception": p.ModelException})
}

func (s *Server) handleContributorModelExceptionDelete(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	p, changed := updateModelException(w, r, nil)
	if p == nil {
		return
	}
	if changed {
		s.auditModelException(p, "model_exception_removed", "")
	}
	if s.contributeHub != nil {
		s.contributeHub.SetContributorModelException(r.PathValue("id"), nil)
	}
	jsonResponse(w, map[string]any{"ok": true})
}

// updateModelException checks If-Match under the profile save lock. The
// admin MCP uses it to cover the interval between its confirm read and the
// write. Dashboard requests can still save without a precondition.
func updateModelException(w http.ResponseWriter, r *http.Request, exception *ContributorModelException) (*ContributorProfile, bool) {
	ifMatch := r.Header.Get("If-Match")
	p := findContributor(r.PathValue("id"))
	if p == nil {
		writeModelExceptionMissing(w, ifMatch)
		return nil, false
	}
	stale, changed := false, false
	p, err := updateContributorProfile(p.GitHubUsername, func(current *ContributorProfile) bool {
		stale = ifMatch != "" && ifMatch != modelExceptionRevision(current)
		if stale || (exception == nil && current.ModelException == nil) {
			return false
		}
		current.ModelException = exception
		changed = true
		return true
	})
	switch {
	case stale:
		jsonError(w, "Model exception changed after preview", http.StatusPreconditionFailed)
	case os.IsNotExist(err):
		writeModelExceptionMissing(w, ifMatch)
	case err != nil:
		jsonError(w, "Failed to save", http.StatusInternalServerError)
	default:
		return p, changed
	}
	return nil, false
}

func writeModelExceptionMissing(w http.ResponseWriter, ifMatch string) {
	if ifMatch != "" {
		jsonError(w, "Contributor no longer exists", http.StatusPreconditionFailed)
		return
	}
	jsonError(w, "Contributor not found", http.StatusNotFound)
}

func (s *Server) auditModelException(p *ContributorProfile, action, detail string) {
	if s.audit == nil {
		return
	}
	s.AuditLogRecord(p.GitHubUsername, action, detail, "", "", 0)
}
