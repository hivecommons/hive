package dashboard

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Sentinel release feedback (hivecommons/hive#22233, #22246, #22247).
//
// GET /api/sentinel/refinements groups the maintainer releases the sweep
// recorded (pkg/github sentinelReleases, seeded with the two releases
// cited in #22233) by (path, shape) into proposed rule refinements for the
// dashboard Security tab: "do not alert on <shape> under <path>", with the
// releases that support it. A proposal is offered only for pairs a
// maintainer has neither confirmed nor dismissed; behavior-class
// detections (credential paths, privilege escalation, secret exposure,
// remote code execution) are never offered because they are never
// recorded.
//
// The mutations are OWNER-ONLY. Confirm writes the refinement into the
// `sentinel.refinements` list in hive.yaml (the dashboard config save
// path, the same leaves the operator can edit by hand:
// `sentinel.refinements[].path` and `sentinel.refinements[].shape`), where
// the next sweep's evaluator reads it: sensitive_path stops firing on that
// exact path and shape, every behavior rule still fires, and reverting the
// entry removes the refinement (the hunk-aware rule of #22243 still applies
// on its own). Dismiss remembers the decision next to the recorded
// releases so the same releases are not proposed again. Nothing is refined
// without a maintainer's confirmation unless the operator opted into
// `sentinel.auto_refine` (#22248, default off): then a pair released at
// `sentinel.auto_refine.min_releases` distinct heads is refined
// automatically, at most `sentinel.auto_refine.max_shapes` pairs at once.
// The GET lists that journal under "auto" (each entry with its supporting
// releases) and Revert also reverts an active automatic refinement.

// sentinelRefinementRelease is one supporting release of a proposal.
type sentinelRefinementRelease struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	Head       string    `json:"head"`
	ReleasedBy string    `json:"released_by"`
	At         time.Time `json:"at"`
}

// sentinelRefinementProposal is one (path, shape) group with the releases
// that support it, newest first.
type sentinelRefinementProposal struct {
	Path     string                      `json:"path"`
	Shape    string                      `json:"shape"`
	Releases []sentinelRefinementRelease `json:"releases"`
}

// handleSentinelRefinementsGet serves GET /api/sentinel/refinements.
func (s *Server) handleSentinelRefinementsGet(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, s.sentinelRefinementPayload(nil))
}

// sentinelRefinementPayload is the GET body (and every mutation's reply):
// the proposals, the confirmed refinements, the auto-refinement journal
// and the auto-refinement policy in force. extra keys are merged in.
func (s *Server) sentinelRefinementPayload(extra map[string]interface{}) map[string]interface{} {
	proposals, confirmed := s.sentinelRefinementState()
	auto := []github.SentinelAutoRefinement{}
	var policy config.SentinelAutoRefine
	if s.deps != nil {
		if client := s.deps.GHClient; client != nil {
			auto = append(auto, client.SentinelAutoRefinements()...)
		}
		if s.deps.Config != nil {
			policy = s.deps.Config.Sentinel.AutoRefine
		}
	}
	out := map[string]interface{}{
		"proposals": proposals,
		"confirmed": confirmed,
		"auto":      auto,
		"auto_refine": map[string]interface{}{
			"enabled":      policy.Enabled,
			"min_releases": policy.MinReleasesOrDefault(),
			"max_shapes":   policy.MaxShapesOrDefault(),
		},
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// sentinelRefinementState computes the Security tab's view: the proposals
// still awaiting a decision and the confirmed refinements. nil slices
// render as empty JSON arrays, never null.
func (s *Server) sentinelRefinementState() ([]sentinelRefinementProposal, []config.SentinelRefinement) {
	dismissed := map[string]bool{}
	confirmed := map[string]bool{}
	byPair := map[string]*sentinelRefinementProposal{}
	if s.deps != nil {
		if client := s.deps.GHClient; client != nil {
			for _, d := range client.SentinelRefinementDismissals() {
				dismissed[strings.TrimSpace(d.Path)+"\x00"+strings.TrimSpace(d.Shape)] = true
			}
			// A pair auto-refined and still active is listed in the
			// journal with its Revert, not proposed again.
			for _, a := range client.SentinelAutoRefinements() {
				if a.Active() {
					dismissed[strings.TrimSpace(a.Path)+"\x00"+strings.TrimSpace(a.Shape)] = true
				}
			}
			for _, rec := range client.SentinelReleaseRecords() {
				key := strings.TrimSpace(rec.Path) + "\x00" + strings.TrimSpace(rec.Shape)
				if dismissed[key] || confirmed[key] {
					continue
				}
				p, ok := byPair[key]
				if !ok {
					p = &sentinelRefinementProposal{Path: strings.TrimSpace(rec.Path), Shape: strings.TrimSpace(rec.Shape)}
					byPair[key] = p
				}
				p.Releases = append(p.Releases, sentinelRefinementRelease{
					Repo: rec.Repo, Number: rec.Number, Head: rec.Head,
					ReleasedBy: rec.ReleasedBy, At: rec.At,
				})
			}
		}
		if s.deps.Config != nil {
			for _, ref := range s.deps.Config.Sentinel.Refinements {
				confirmed[strings.TrimSpace(ref.Path)+"\x00"+strings.TrimSpace(ref.Shape)] = true
			}
		}
	}
	// A pair confirmed after its records were read is not proposed.
	for key, p := range byPair {
		if confirmed[key] {
			delete(byPair, key)
			continue
		}
		sort.SliceStable(p.Releases, func(i, j int) bool { return p.Releases[i].At.After(p.Releases[j].At) })
	}
	keys := make([]string, 0, len(byPair))
	for key := range byPair {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	proposals := make([]sentinelRefinementProposal, 0, len(byPair))
	for _, key := range keys {
		proposals = append(proposals, *byPair[key])
	}
	var confirmedList []config.SentinelRefinement
	if s.deps != nil && s.deps.Config != nil {
		confirmedList = append(confirmedList, s.deps.Config.Sentinel.Refinements...)
	}
	if confirmedList == nil {
		confirmedList = []config.SentinelRefinement{}
	}
	return proposals, confirmedList
}

// sentinelRefinementBody is the shared request shape of the three
// mutations: the (path, shape) pair the proposal named.
type sentinelRefinementBody struct {
	Path  string `json:"path"`
	Shape string `json:"shape"`
}

// validateSentinelRefinementPair trims and checks the pair against the
// shapes a refinement may name.
func validateSentinelRefinementPair(body sentinelRefinementBody) (string, string, int, string) {
	path := strings.TrimSpace(body.Path)
	shape := strings.TrimSpace(body.Shape)
	if path == "" || shape == "" {
		return "", "", http.StatusBadRequest, "path and shape are required"
	}
	for _, known := range config.SentinelRefinableShapes() {
		if known == shape {
			return path, shape, 0, ""
		}
	}
	return "", "", http.StatusBadRequest, "unknown shape " + shape
}

// handleSentinelRefinementsConfirm serves POST
// /api/sentinel/refinements/confirm: it writes the confirmed refinement
// into `sentinel.refinements` (hive.yaml) so the next sweep stops
// alerting on that exact (path, shape). Idempotent: confirming an already
// confirmed pair succeeds without duplicating the entry.
func (s *Server) handleSentinelRefinementsConfirm(w http.ResponseWriter, r *http.Request) {
	s.sentinelRefinementMutate(w, r, "confirm")
}

// handleSentinelRefinementsRevert serves POST
// /api/sentinel/refinements/revert: it removes the refinement from
// `sentinel.refinements` and reverts an active automatic refinement of
// the pair (#22248, kept in the journal as reverted), restoring the
// sensitive_path alert on that (path, shape) from the next sweep.
func (s *Server) handleSentinelRefinementsRevert(w http.ResponseWriter, r *http.Request) {
	s.sentinelRefinementMutate(w, r, "revert")
}

// sentinelRefinementMutate is the shared confirm/revert path: validate the
// pair, apply it to a copy of the sentinel block, refuse anything
// ValidateSentinel rejects, then persist. The in-memory change is rolled
// back when the save fails, so a refused write never leaves config and
// hive.yaml disagreeing.
func (s *Server) sentinelRefinementMutate(w http.ResponseWriter, r *http.Request, action string) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body sentinelRefinementBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	path, shape, status, msg := validateSentinelRefinementPair(body)
	if status != 0 {
		jsonError(w, msg, status)
		return
	}
	cfg := s.deps.Config
	if action == "revert" {
		// An automatic refinement (#22248) lives in the release journal,
		// not hive.yaml: revert it there, keeping the entry as reverted.
		user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
		autoReverted := s.deps.GHClient != nil && s.deps.GHClient.RevertSentinelAutoRefinement(path, shape, user)
		if autoReverted {
			s.auditFromRequest(r, "sentinel_refinement_auto_revert", auditDetail("path", path, "shape", shape, "by", user), "")
			inConfig := false
			for _, ref := range cfg.Sentinel.Refinements {
				if strings.TrimSpace(ref.Path) == path && strings.TrimSpace(ref.Shape) == shape {
					inConfig = true
				}
			}
			if !inConfig {
				jsonResponse(w, s.sentinelRefinementPayload(map[string]interface{}{"ok": true}))
				return
			}
		}
	}
	var next []config.SentinelRefinement
	for _, ref := range cfg.Sentinel.Refinements {
		if strings.TrimSpace(ref.Path) == path && strings.TrimSpace(ref.Shape) == shape {
			continue
		}
		next = append(next, ref)
	}
	if action == "confirm" {
		next = append(next, config.SentinelRefinement{Path: path, Shape: shape})
	}
	if len(next) == 0 {
		next = nil
	}
	// Validate the whole resulting block before touching the live config.
	candidate := cfg.Sentinel
	candidate.Refinements = next
	if err := config.ValidateSentinel(candidate); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	previous := cfg.Sentinel.Refinements
	cfg.Sentinel.Refinements = next
	if status, err := s.saveConfigStrict(); err != nil {
		cfg.Sentinel.Refinements = previous
		jsonError(w, err.Error(), status)
		return
	}
	s.auditFromRequest(r, "sentinel_refinement_"+action, auditDetail("path", path, "shape", shape), "")
	s.refreshAndPersist()
	jsonResponse(w, s.sentinelRefinementPayload(map[string]interface{}{"ok": true}))
}

// handleSentinelRefinementsDismiss serves POST
// /api/sentinel/refinements/dismiss: it remembers the dismissed (path,
// shape) next to the recorded releases, so those releases are not
// proposed again. A later release of the same pair is a new proposal.
func (s *Server) handleSentinelRefinementsDismiss(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil {
		jsonError(w, "dashboard dependencies unavailable", http.StatusServiceUnavailable)
		return
	}
	var body sentinelRefinementBody
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	path, shape, status, msg := validateSentinelRefinementPair(body)
	if status != 0 {
		jsonError(w, msg, status)
		return
	}
	if s.deps.GHClient == nil {
		jsonError(w, "GitHub client not configured", http.StatusServiceUnavailable)
		return
	}
	user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	s.deps.GHClient.DismissSentinelRefinement(path, shape, user)
	s.auditFromRequest(r, "sentinel_refinement_dismiss", auditDetail("path", path, "shape", shape, "by", user), "")
	jsonResponse(w, s.sentinelRefinementPayload(map[string]interface{}{"ok": true}))
}
