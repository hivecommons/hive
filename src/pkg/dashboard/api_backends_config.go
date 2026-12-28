package dashboard

import (
	"encoding/json"
	"net/http"

	"github.com/hivecommons/hive/pkg/config"
)

type backendsPolicyPayload struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

func backendsPolicyResponse(cfg *config.Config) backendsPolicyPayload {
	if cfg == nil {
		return backendsPolicyPayload{}
	}
	return backendsPolicyPayload{
		Allow: append([]string{}, cfg.Backends.Allow...),
		Deny:  append([]string{}, cfg.Backends.Deny...),
	}
}

func (s *Server) handleBackendsPolicyPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	// Held through the save so a chat proposal Apply (#23516) is bound to
	// the policy it was made against and cannot interleave with a save.
	s.agentConfigMu.Lock()
	defer s.agentConfigMu.Unlock()
	var raw json.RawMessage
	var body backendsPolicyPayload
	if err := decodeBody(r, &raw); err != nil || json.Unmarshal(raw, &body) != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	noteUnknownSettingsFields(r, raw, &body)
	cfg := s.deps.Config
	if cfg == nil {
		jsonError(w, "config unavailable", http.StatusInternalServerError)
		return
	}
	// A chat card Apply carries X-Hive-Chat-Proposal and is checked against
	// its stored proposal here; without the header this is a normal save.
	apply, applyOK := s.chatConfigHiveApplyBegin(w, r, "backends", raw)
	if !applyOK {
		return
	}
	var viaProposal *chatConfigProposal
	if apply != nil {
		w = apply.w
		defer apply.finish()
		viaProposal = &apply.p
	}
	next := config.BackendsConfig{
		Allow: trimNonEmpty(body.Allow),
		Deny:  trimNonEmpty(body.Deny),
	}
	for _, backend := range append(append([]string{}, next.Allow...), next.Deny...) {
		if err := cfg.Governor.ValidateBackend(backend); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	cfg.Backends = next
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after backends policy update", "error", err)
		jsonError(w, "failed to save config", http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "config_backends_policy", chatConfigViaDetail(auditDetail("section", "backends"), viaProposal, viaProposal != nil, "", ""), "")
	jsonResponse(w, backendsPolicyResponse(cfg))
}
