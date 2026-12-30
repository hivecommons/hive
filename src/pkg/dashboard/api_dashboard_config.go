package dashboard

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// githubSignInNoHubLinkError is the refusal for turning dashboard.github_sign_in
// off on a hive whose login page would then offer no way to sign in.
const githubSignInNoHubLinkError = "GitHub sign-in cannot be turned off: this hive has no hub sign-in link, so the login page would offer no way to sign in and would lock everyone out, the owner included. Set dashboard.hub_sign_in_url (or hub.url / HIVE_HUB_URL) and hive_id first."

type dashboardSettingsPayload struct {
	Port                    int                          `json:"port"`
	AgentPollIntervalS      int                          `json:"agent_poll_interval_s"`
	ExperimentLab           bool                         `json:"experiment_lab"`
	StrategyLab             bool                         `json:"strategy_lab"`
	SubscriptionGaugeHeader bool                         `json:"subscription_gauge_header"`
	ForagerLaunch           bool                         `json:"forager_launch"` // dashboard.forager_launch (#28307), off by default
	AuthTokenConfigured     bool                         `json:"auth_token_configured"`
	AuthorizedUsers         []string                     `json:"authorized_users"`
	AuthorizedUserNames     map[string]string            `json:"authorized_user_names"`
	HubProxied              bool                         `json:"hub_proxied"`
	GitHubSignIn            bool                         `json:"github_sign_in"`   // dashboard.github_sign_in resolved: unset reads as on
	HubSignInLink           string                       `json:"hub_sign_in_link"` // response-only: Config.HubSignInLink, "" when the hive cannot build one
	IssueBands              dashboardIssueBandsPayload   `json:"issue_bands"`
	StageTracker            dashboardStageTrackerPayload `json:"stage_tracker"`
	Sessions                dashboardSessionsPayload     `json:"sessions"`
	// SkinsPolicy is the owner-facing half of dashboard.skins (RFC #22969
	// S-11): viewer choice, allowed sources, tier, channel and auto-update.
	// The saved documents and selections are edited through /api/skins, so a
	// policy save can never disturb a stored look.
	SkinsPolicy dashboardSkinsPolicyPayload `json:"skins_policy"`
	// EffectiveModels is dashboard.effective_models (#21606).
	EffectiveModels dashboardEffectiveModelsPayload `json:"effective_models"`
}

// dashboardSkinsPolicyPayload is dashboard.skins' policy block as the Skins
// tab reads and writes it. The values are the CONFIGURED ones, not the
// ...OrDefault resolutions, so an unset field keeps following its default and
// the tab shows the default beside the empty control.
type dashboardSkinsPolicyPayload struct {
	ViewerChoice   *bool    `json:"viewer_choice"`
	AllowedSources []string `json:"allowed_sources"`
	MinTier        string   `json:"min_tier"`
	Channel        string   `json:"channel"`
	AutoUpdate     string   `json:"auto_update"`
}

type dashboardIssueBandsPayload struct {
	WaitingLabels []string `json:"waiting_labels"`
	DoneLabels    []string `json:"done_labels"`
	StaleDays     int      `json:"stale_days"`
}

// dashboardSessionsPayload is dashboard.sessions as the Settings dialog reads
// and writes it. The limits are the CONFIGURED values (0 = default), not the
// effective ones, so a saved 0 keeps following the default; EnvOverride tells
// the dialog when HIVE_SESSIONS_ENABLED is deciding instead of the toggle.
type dashboardSessionsPayload struct {
	Enabled      *bool `json:"enabled"`
	MaxSessions  *int  `json:"max_sessions"`
	MaxPerUser   *int  `json:"max_per_user"`
	IdleTTLHours *int  `json:"idle_ttl_hours"`
	// Autostart is dashboard.sessions.autostart (the SAVED value; an unset key
	// reads as its default, on). HIVE_SESSIONS_AUTOSTART overrides it.
	Autostart *bool `json:"autostart"`
	// Publish is dashboard.sessions.publish (the SAVED value; an unset key
	// reads as its default, off). Owner-only like every field here.
	// HIVE_SESSIONS_PUBLISH overrides it (#23355).
	Publish *bool `json:"publish"`
	// PublishEffective and PublishSource are response-only: the value the
	// publish routes enforce and what decided it (config.SessionsPublishSource*:
	// "env", "config" or "default"), so neither the dialog nor the admin MCP
	// presents a saved value the variable overrides as the one in effect.
	PublishEffective bool   `json:"publish_effective"`
	PublishSource    string `json:"publish_source,omitempty"`
	// EnvOverride is response-only: true when HIVE_SESSIONS_ENABLED holds a
	// recognised boolean, so the saved toggle is not what decides.
	EnvOverride bool `json:"env_override,omitempty"`
}

func dashboardSessionsResponse(cfg *config.Config) dashboardSessionsPayload {
	s := cfg.Dashboard.Sessions
	enabled, maxSessions, maxPerUser, idle := s.EnabledOrDefault(), s.MaxSessions, s.MaxPerUser, s.IdleTTLHours
	autostart, publish := s.AutostartOrDefault(), s.PublishOrDefault()
	publishEffective, publishSource := cfg.SessionsPublishSetting()
	return dashboardSessionsPayload{
		Autostart:        &autostart,
		Publish:          &publish,
		PublishEffective: publishEffective,
		PublishSource:    publishSource,
		Enabled:          &enabled,
		MaxSessions:      &maxSessions,
		MaxPerUser:       &maxPerUser,
		IdleTTLHours:     &idle,
		// HIVE_SESSIONS_ENABLED is the only thing that can make the effective
		// value differ from the saved one (config.SessionsEnabled).
		EnvOverride: cfg.SessionsEnabled() != enabled,
	}
}

// applyDashboardSessionsSettings copies the fields present in body onto next.
// A limit of 0 resets it to the built-in default; negatives are refused, as
// config validation would.
func applyDashboardSessionsSettings(next *config.DashboardConfig, body *dashboardSessionsPayload) error {
	if body == nil {
		return nil
	}
	for name, v := range map[string]*int{
		"max_sessions":   body.MaxSessions,
		"max_per_user":   body.MaxPerUser,
		"idle_ttl_hours": body.IdleTTLHours,
	} {
		if v != nil && *v < 0 {
			return fmt.Errorf("dashboard.sessions.%s must be zero or greater (0 uses the default)", name)
		}
	}
	if body.Enabled != nil {
		enabled := *body.Enabled
		next.Sessions.Enabled = &enabled
	}
	if body.Autostart != nil {
		autostart := *body.Autostart
		next.Sessions.Autostart = &autostart
	}
	// publish_effective and publish_source are response-only and ignored here.
	// The publish routes read the live config, so a saved change applies to
	// the next publish request without a restart.
	if body.Publish != nil {
		publish := *body.Publish
		next.Sessions.Publish = &publish
	}
	if body.MaxSessions != nil {
		next.Sessions.MaxSessions = *body.MaxSessions
	}
	if body.MaxPerUser != nil {
		next.Sessions.MaxPerUser = *body.MaxPerUser
	}
	if body.IdleTTLHours != nil {
		next.Sessions.IdleTTLHours = *body.IdleTTLHours
	}
	return nil
}

func dashboardSettingsResponse(cfg *config.Config) dashboardSettingsPayload {
	if cfg == nil {
		return dashboardSettingsPayload{AuthorizedUserNames: map[string]string{}}
	}
	d := cfg.Dashboard
	names := map[string]string{}
	for k, v := range d.AuthorizedUserNames {
		names[k] = v
	}
	toastInfo := int(cfg.StageTrackerToastInfo() / time.Second)
	toastError := int(cfg.StageTrackerToastError() / time.Second)
	view := cfg.StageTrackerView()
	return dashboardSettingsPayload{
		Port:                    d.Port,
		AgentPollIntervalS:      d.AgentPollIntervalS,
		ExperimentLab:           d.ExperimentLab,
		StrategyLab:             d.StrategyLab,
		SubscriptionGaugeHeader: d.SubscriptionGaugeHeader,
		ForagerLaunch:           d.ForagerLaunch,
		AuthTokenConfigured:     strings.TrimSpace(d.AuthToken) != "",
		AuthorizedUsers:         append([]string{}, d.AuthorizedUsers...),
		AuthorizedUserNames:     names,
		HubProxied:              d.HubProxied,
		GitHubSignIn:            d.GitHubSignInEnabled(),
		HubSignInLink:           cfg.HubSignInLink(),
		IssueBands: dashboardIssueBandsPayload{
			WaitingLabels: append([]string{}, d.IssueBands.WaitingLabels...),
			DoneLabels:    append([]string{}, d.IssueBands.DoneLabels...),
			StaleDays:     d.IssueBands.StaleDays,
		},
		StageTracker:    dashboardStageTrackerPayload{ToastInfoS: &toastInfo, ToastErrorS: &toastError, View: &view},
		Sessions:        dashboardSessionsResponse(cfg),
		SkinsPolicy:     dashboardSkinsPolicyResponse(cfg),
		EffectiveModels: dashboardEffectiveModelsResponse(cfg),
	}
}

// dashboardSkinsPolicyResponse copies the configured dashboard.skins policy
// fields; nil pointers and empty strings mean "the documented default".
func dashboardSkinsPolicyResponse(cfg *config.Config) dashboardSkinsPolicyPayload {
	if cfg == nil {
		return dashboardSkinsPolicyPayload{}
	}
	s := cfg.Dashboard.Skins
	return dashboardSkinsPolicyPayload{
		ViewerChoice:   s.ViewerChoice,
		AllowedSources: append([]string{}, s.AllowedSources...),
		MinTier:        s.MinTier,
		Channel:        s.Channel,
		AutoUpdate:     s.AutoUpdate,
	}
}

// applyDashboardSkinsPolicySettings copies the fields present in body onto
// next and validates the result the way config.Validate enforces at boot, so
// the dialog cannot save a policy the next start would reject.
func applyDashboardSkinsPolicySettings(next *config.DashboardConfig, body *dashboardSkinsPolicyPayload) error {
	if body == nil {
		return nil
	}
	if body.ViewerChoice != nil {
		viewerChoice := *body.ViewerChoice
		next.Skins.ViewerChoice = &viewerChoice
	}
	if body.AllowedSources != nil {
		next.Skins.AllowedSources = trimNonEmpty(body.AllowedSources)
	}
	next.Skins.MinTier = strings.TrimSpace(body.MinTier)
	next.Skins.Channel = strings.TrimSpace(body.Channel)
	next.Skins.AutoUpdate = strings.TrimSpace(body.AutoUpdate)
	return config.ValidateDashboardSkinsPolicy(next.Skins)
}

func (s *Server) handleDashboardSettingsGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	jsonResponse(w, dashboardSettingsResponse(s.deps.Config))
}

func (s *Server) handleDashboardSettingsPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body struct {
		Port                    *int                             `json:"port"`
		AgentPollIntervalS      *int                             `json:"agent_poll_interval_s"`
		ExperimentLab           *bool                            `json:"experiment_lab"`
		StrategyLab             *bool                            `json:"strategy_lab"`
		SubscriptionGaugeHeader *bool                            `json:"subscription_gauge_header"`
		ForagerLaunch           *bool                            `json:"forager_launch"`
		AuthToken               *string                          `json:"auth_token"`
		AuthorizedUsers         []string                         `json:"authorized_users"`
		AuthorizedUserNames     map[string]string                `json:"authorized_user_names"`
		HubProxied              *bool                            `json:"hub_proxied"`
		GitHubSignIn            *bool                            `json:"github_sign_in"`
		IssueBands              *dashboardIssueBandsPayload      `json:"issue_bands"`
		StageTracker            *dashboardStageTrackerPayload    `json:"stage_tracker"`
		Sessions                *dashboardSessionsPayload        `json:"sessions"`
		SkinsPolicy             *dashboardSkinsPolicyPayload     `json:"skins_policy"`
		EffectiveModels         *dashboardEffectiveModelsPayload `json:"effective_models"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	cfg := s.deps.Config
	if cfg == nil {
		jsonError(w, "config unavailable", http.StatusInternalServerError)
		return
	}
	next := cfg.Dashboard
	if body.Port != nil {
		if *body.Port < 1 || *body.Port > 65535 {
			jsonError(w, "dashboard.port must be between 1 and 65535", http.StatusBadRequest)
			return
		}
		next.Port = *body.Port
	}
	if body.AgentPollIntervalS != nil {
		if *body.AgentPollIntervalS < 1 {
			jsonError(w, "dashboard.agent_poll_interval_s must be positive", http.StatusBadRequest)
			return
		}
		next.AgentPollIntervalS = *body.AgentPollIntervalS
	}
	if body.ExperimentLab != nil {
		next.ExperimentLab = *body.ExperimentLab
	}
	if body.StrategyLab != nil {
		next.StrategyLab = *body.StrategyLab
	}
	if body.SubscriptionGaugeHeader != nil {
		next.SubscriptionGaugeHeader = *body.SubscriptionGaugeHeader
	}
	if body.ForagerLaunch != nil {
		// The contributor page reads the live config, so this applies to the
		// next page load without a restart (#28307).
		next.ForagerLaunch = *body.ForagerLaunch
	}
	if body.AuthToken != nil {
		next.AuthToken = strings.TrimSpace(*body.AuthToken)
	}
	if body.AuthorizedUsers != nil {
		next.AuthorizedUsers = trimNonEmpty(body.AuthorizedUsers)
	}
	if body.AuthorizedUserNames != nil {
		names := map[string]string{}
		for k, v := range body.AuthorizedUserNames {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				names[k] = v
			}
		}
		next.AuthorizedUserNames = names
	}
	if body.HubProxied != nil {
		next.HubProxied = *body.HubProxied
	}
	if body.GitHubSignIn != nil {
		// With GitHub sign-in off the login page offers only the hub link.
		// Without one (no browser hub URL from dashboard.hub_sign_in_url,
		// HIVE_HUB_URL or hub.url, or no hive_id) nobody could sign in, the
		// owner included, so the save is refused (#19721).
		if !*body.GitHubSignIn && cfg.HubSignInLink() == "" {
			jsonError(w, githubSignInNoHubLinkError, http.StatusConflict)
			return
		}
		// Stored explicitly either way; signInPage and the device-flow
		// handlers read the live config, so this applies without a restart.
		githubSignIn := *body.GitHubSignIn
		next.GitHubSignIn = &githubSignIn
	}
	if body.IssueBands != nil {
		next.IssueBands.WaitingLabels = trimNonEmpty(body.IssueBands.WaitingLabels)
		next.IssueBands.DoneLabels = trimNonEmpty(body.IssueBands.DoneLabels)
		if body.IssueBands.StaleDays < 0 {
			jsonError(w, "dashboard.issue_bands.stale_days must be zero or greater", http.StatusBadRequest)
			return
		}
		next.IssueBands.StaleDays = body.IssueBands.StaleDays
	}
	if err := applyStageTrackerSettings(&next, body.StageTracker); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := applyDashboardSessionsSettings(&next, body.Sessions); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := applyDashboardSkinsPolicySettings(&next, body.SkinsPolicy); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := applyDashboardEffectiveModelsSettings(&next, body.EffectiveModels); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The Quorum pod mode's gate (#27251): the save would refuse sessions, but
	// only after they were on in the live config.
	gated := *cfg
	gated.Dashboard = next
	if err := gated.ValidateQuorumPodGate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	publishBefore := cfg.Dashboard.Sessions.PublishOrDefault()
	foragerBefore := cfg.Dashboard.ForagerLaunch
	config.MarkDashboardSave()
	cfg.Dashboard = next
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after dashboard settings update", "error", err)
		jsonError(w, "failed to save config", http.StatusInternalServerError)
		return
	}
	detailKV := []string{"section", "dashboard"}
	if publishAfter := next.Sessions.PublishOrDefault(); publishAfter != publishBefore {
		// Session publishing lets the hive act with its own GitHub credential,
		// so the audit entry names the change rather than only the section.
		detailKV = append(detailKV, "sessions.publish", strconv.FormatBool(publishAfter))
	}
	if next.ForagerLaunch != foragerBefore {
		// The Forager launch section changes what every contributor page
		// shows, so the audit entry names the change too (#28307).
		detailKV = append(detailKV, "forager_launch", strconv.FormatBool(next.ForagerLaunch))
	}
	detail := auditDetail(detailKV...)
	s.auditFromRequest(r, "config_dashboard_settings", detail, "")
	if body.StageTracker != nil {
		// The tracker payload carries the toast knobs; drop the memoised
		// body so the next poll sees the new durations.
		s.invalidateStageTrackerCache()
	}
	jsonResponse(w, dashboardSettingsResponse(cfg))
}
