package dashboard

import (
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// api_skin_config.go — GET/PUT /api/config/dashboard/skin (RFC #22969
// S-05): the owner-only, audited view of the default skin, the dashboard
// .skins policy and the dashboard.onboarding gate policy, mirroring
// /api/config/dashboard/theme.

type dashboardSkinRequest struct {
	// Skin is the default skin ref: empty (derive from the theme keys),
	// local/overrides, a built-in hive/<id>[@1.0.0] or an installed
	// <owner>/<slug>[@version].
	Skin string `json:"skin"`
	// Skins replaces the dashboard.skins policy when present.
	Skins *config.DashboardSkinsConfig `json:"skins"`
	// Onboarding replaces the dashboard.onboarding policy when present.
	Onboarding *config.DashboardOnboardingConfig `json:"onboarding"`
}

func (s *Server) handleDashboardSkinGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	cfg := config.DashboardConfig{}
	if s.deps != nil && s.deps.Config != nil {
		cfg = s.deps.Config.Dashboard
	}
	jsonResponse(w, map[string]any{
		"skin":       config.DashboardSkinRef(cfg),
		"theme":      defaultDashboardThemeID(cfg.Theme),
		"skins":      cfg.Skins,
		"onboarding": cfg.Onboarding,
		"catalog":    skinCatalogForPolicy(),
	})
}

// skinCatalogForPolicy lists the skin ids the config API accepts, so the
// settings UI can offer exactly what validates.
func skinCatalogForPolicy() []string {
	builtins, err := skin.Builtins()
	if err != nil {
		return nil
	}
	ids := make([]string, 0, len(builtins)+1)
	ids = append(ids, config.DashboardSkinOverridesRef)
	for _, sk := range builtins {
		ids = append(ids, sk.Metadata.ID)
	}
	return ids
}

func (s *Server) handleDashboardSkinPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body dashboardSkinRequest
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusInternalServerError)
		return
	}
	skinRef := strings.TrimSpace(body.Skin)
	if err := s.validateDashboardSkinRef(skinRef); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	next := s.deps.Config.Dashboard
	next.Skin = skinRef
	if body.Skins != nil {
		// The policy PUT replaces the policy fields only; the look layer
		// (saved documents and the hive, per-person and per-device
		// selections) lives in the same block and is preserved.
		look := next.Skins
		next.Skins = *body.Skins
		next.Skins.Selection = look.Selection
		next.Skins.ByUser = look.ByUser
		next.Skins.ByDevice = look.ByDevice
		next.Skins.Documents = look.Documents
	}
	if body.Onboarding != nil {
		next.Onboarding = *body.Onboarding
	}
	if err := config.ValidateDashboardSkinsPolicy(next.Skins); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := next.Skins.Validate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := config.ValidateDashboardOnboarding(next.Onboarding); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := config.DashboardThemeEffective(next); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	before := s.deps.Config.Dashboard
	config.MarkDashboardSave()
	s.deps.Config.Dashboard = next
	s.syncThemeWithSkin(skinRef)
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after dashboard skin update", "error", err)
		s.deps.Config.Dashboard = before
		jsonError(w, "failed to save config", http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "config_dashboard_skin", auditDetail(
		"section", "appearance", "skin", s.deps.Config.Dashboard.Skin), "")
	jsonResponse(w, map[string]any{
		"ok":         true,
		"skin":       config.DashboardSkinRef(s.deps.Config.Dashboard),
		"skins":      s.deps.Config.Dashboard.Skins,
		"onboarding": s.deps.Config.Dashboard.Onboarding,
	})
}

// validateDashboardSkinRef accepts the refs the config API can resolve: the
// derived default, the operator palette, a built-in, or a skin actually in
// the library.
func (s *Server) validateDashboardSkinRef(ref string) error {
	if err := config.ValidateDashboardSkinRef(ref); err != nil {
		return err
	}
	if _, ok := config.DashboardSkinBuiltinThemeID(ref); ok || ref == "" {
		return nil
	}
	if _, ok, err := s.skins().Get(ref); err != nil {
		return err
	} else if !ok {
		return errUnknownSkin{ref: ref}
	}
	return nil
}

// syncThemeWithSkin keeps dashboard.theme (the back-compat alias) describing
// the same look as dashboard.skin when the skin is one the theme keys can
// name: hive/<id> folds to the theme id, local/overrides to the custom
// palette. An installed skin leaves the theme selection alone; the theme
// APIs remain a valid description of the fallback look.
func (s *Server) syncThemeWithSkin(ref string) {
	if id, ok := config.DashboardSkinBuiltinThemeID(ref); ok && ref != "" {
		s.deps.Config.Dashboard.Theme = id
	}
}
