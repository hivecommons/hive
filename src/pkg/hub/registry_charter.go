package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Charter provenance sources (hivecommons/hive#26148, RFC #5691 slice 1).
const (
	// CharterSourceSpoke marks a charter the spoke reported from its own
	// project config.
	CharterSourceSpoke = "spoke"
	// CharterSourceHub marks a charter a hub operator set as an override.
	CharterSourceHub = "hub"
)

// RegistryCharterOverride is a hub operator's override of one spoke's
// charter (hivecommons/hive#26148, RFC #5691 slice 1): the value the fleet
// view shows instead of the spoke-reported one, with the provenance of when
// it was set and by whom. An override with an empty Value is a deliberate
// retirement — the spoke keeps reporting its own charter, and the fleet view
// shows none — so "no charter" stays distinguishable from "no override".
type RegistryCharterOverride struct {
	Value     string `json:"value"`
	UpdatedAt string `json:"updated_at,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
}

// refreshEffectiveCharter recomputes Charter and CharterSource from
// CharterSpoke and CharterOverride. The override wins whenever it exists —
// including an empty-valued one (retirement) — because the operator's last
// word is more recent than whatever the spoke's config said. Otherwise the
// spoke-reported value stands, and no charter at all leaves the source empty
// so clients read "absent", never "unknown origin".
func (e *RegistryEntry) refreshEffectiveCharter() {
	if e.CharterOverride != nil {
		e.Charter = e.CharterOverride.Value
		e.CharterSource = CharterSourceHub
		return
	}
	e.Charter = e.CharterSpoke
	if e.CharterSpoke == "" {
		e.CharterSource = ""
		return
	}
	e.CharterSource = CharterSourceSpoke
}

// handleSetHiveCharter is PUT /api/saas/hives/{id}/charter: a hub operator
// sets (or re-scopes, or retires with an empty value) the fleet-side charter
// override for one spoke. Admin-gated — the override is the hub operator's
// edit right; the spoke's own value stays in the spoke's project config,
// where only the hive owner can change it.
func (s *HubServer) handleSetHiveCharter(w http.ResponseWriter, r *http.Request) {
	s.handleCharterOverride(w, r, true)
}

// handleDeleteHiveCharter is DELETE /api/saas/hives/{id}/charter: removes the
// override so the spoke-reported charter stands again.
func (s *HubServer) handleDeleteHiveCharter(w http.ResponseWriter, r *http.Request) {
	s.handleCharterOverride(w, r, false)
}

func (s *HubServer) handleCharterOverride(w http.ResponseWriter, r *http.Request, set bool) {
	id := strings.TrimSpace(r.PathValue("id"))
	// The real (never impersonated) admin, so an admin impersonating someone
	// is recorded as themselves in UpdatedBy and on the timeline, matching
	// the admin audits (hub_admins.go).
	username := s.getRealAuthUser(r)
	// Hub operator edit right. The route is registered behind requireAdmin,
	// which gates on the REAL (never impersonated) user; the re-check here
	// keeps the same rule if the handler is ever mounted elsewhere.
	if !isHubAdmin(s.getRealAuthUser(r)) {
		http.Error(w, `{"error":"admin access required"}`, http.StatusForbidden)
		return
	}

	override := &RegistryCharterOverride{
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		UpdatedBy: username,
	}
	if set {
		var body struct {
			Charter string `json:"charter"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, `{"error":"invalid request body"}`, http.StatusBadRequest)
			return
		}
		// Same shape rules the spoke's own project.charter must pass, so an
		// override can never inject into the fleet view what a spoke could
		// not report: one line, plain text, no markup or links, at most
		// config.SpokeCharterMaxRunes characters. The reason is JSON-encoded
		// rather than spliced into a literal — it quotes the offending
		// substring, which would break the JSON body.
		if err := config.ValidateSpokeCharter(body.Charter); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		override.Value = strings.TrimSpace(body.Charter)
	}

	s.mu.Lock()
	found := false
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID != id {
			continue
		}
		found = true
		if set {
			s.registry.Hives[i].CharterOverride = override
		} else {
			s.registry.Hives[i].CharterOverride = nil
		}
		s.registry.Hives[i].refreshEffectiveCharter()
		break
	}
	s.mu.Unlock()
	if !found {
		http.Error(w, `{"error":"hive not found in registry"}`, http.StatusNotFound)
		return
	}
	if err := s.saveRegistryNow(); err != nil {
		s.logger.Error("charter override persist failed", "id", id, "error", err)
		s.requestSave()
	}

	var effective, source string
	s.mu.RLock()
	for _, h := range s.registry.Hives {
		if h.ID == id {
			effective, source = h.Charter, h.CharterSource
			break
		}
	}
	s.mu.RUnlock()

	if set {
		s.logger.Info("audit: hive charter override set", "hive_id", id, "charter", effective, "by", username)
		s.recordTimeline(id, TimelineCharterChanged, "charter override set to "+charterTimelineDetail(effective), username)
	} else {
		s.logger.Info("audit: hive charter override removed", "hive_id", id, "by", username)
		s.recordTimeline(id, TimelineCharterChanged, "charter override removed; spoke-reported charter applies", username)
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":            true,
		"charter":       effective,
		"charterSource": source,
	})
}

// charterTimelineDetail keeps a retired (empty) override readable on the
// timeline instead of rendering as a detail that ends mid-sentence.
func charterTimelineDetail(charter string) string {
	if strings.TrimSpace(charter) == "" {
		return "(none — retired)"
	}
	return fmt.Sprintf("%q", charter)
}
