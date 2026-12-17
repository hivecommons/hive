package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// defaultModelExceptionDays is the expiry applied when an owner grants an
// exception without choosing one. No expiry is a deliberate opt-in.
const defaultModelExceptionDays = 14

// modelExceptionNoFloor is the min_reasoning_effort value that lifts the
// effort floor entirely for the excepted contributor.
const modelExceptionNoFloor = "none"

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
	if ex.MinReasoningEffort == modelExceptionNoFloor {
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
func (h *ContributeWSHub) admittedByModelException(p *ContributorProfile, model, backend, effort string) bool {
	if activeModelException(p, time.Now()) == nil {
		return false
	}
	// An empty model that reached this point was admitted pending (#24113),
	// not by the exception, which only ever admits a named model.
	if ok, _ := h.checkModelAllowed(model); !ok && model != "" {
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

func (s *Server) handleContributorModelExceptionPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	p := findContributor(r.PathValue("id"))
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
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
	var models []string
	for _, m := range req.Models {
		m = strings.TrimSpace(m)
		if m == "" {
			continue
		}
		if strings.Trim(m, "*") == "" {
			jsonError(w, "model pattern must name a model, not match every model", http.StatusBadRequest)
			return
		}
		models = append(models, m)
	}
	effort := strings.ToLower(strings.TrimSpace(req.MinReasoningEffort))
	if effort != "" && effort != modelExceptionNoFloor {
		var err error
		if effort, err = config.NormalizeContributeMinReasoningEffort(effort); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if len(models) == 0 && effort == "" {
		jsonError(w, "an exception needs at least one model pattern or an effort floor", http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	var expires time.Time
	if !req.NoExpiry {
		days := defaultModelExceptionDays
		if req.ExpiresInDays != nil {
			days = *req.ExpiresInDays
		}
		if days < 1 || days > 365 {
			jsonError(w, "expires_in_days must be between 1 and 365 (or set no_expiry)", http.StatusBadRequest)
			return
		}
		expires = now.Add(time.Duration(days) * 24 * time.Hour)
	}
	note := strings.TrimSpace(req.Note)
	if len(note) > 500 {
		note = note[:500]
	}
	p.ModelException = &ContributorModelException{
		Models: models, MinReasoningEffort: effort, ExpiresAt: expires,
		Note: note, GrantedBy: "owner", GrantedAt: now,
	}
	if err := saveContributorProfile(p); err != nil {
		jsonError(w, "Failed to save", http.StatusInternalServerError)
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
	p := findContributor(r.PathValue("id"))
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	if p.ModelException == nil {
		jsonResponse(w, map[string]any{"ok": true})
		return
	}
	p.ModelException = nil
	if err := saveContributorProfile(p); err != nil {
		jsonError(w, "Failed to save", http.StatusInternalServerError)
		return
	}
	s.auditModelException(p, "model_exception_removed", "")
	if s.contributeHub != nil {
		s.contributeHub.SetContributorModelException(r.PathValue("id"), nil)
	}
	jsonResponse(w, map[string]any{"ok": true})
}

func (s *Server) auditModelException(p *ContributorProfile, action, detail string) {
	if s.audit == nil {
		return
	}
	s.AuditLogRecord(p.GitHubUsername, action, detail, "", "", 0)
}
