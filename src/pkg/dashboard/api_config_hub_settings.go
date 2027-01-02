package dashboard

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// hubSettingsBody carries the scalar hub.* keys PUT /api/config/governor/hub
// accepts alongside its hub connection and contributor filter fields. Every
// field is a pointer so an absent key leaves the config untouched; 0 or ""
// restores the default. The two secrets are write-only: a masked echo is
// ignored and "" clears them. hub.cluster_id and hub.hive_type are identity
// keys written by hub provisioning and are display-only.
type hubSettingsBody struct {
	ContributeWallRetentionDays     *int    `json:"contribute_wall_retention_days"`
	ContributeAlreadyDoneLabel      *string `json:"contribute_already_done_label"`
	ContributeAlreadyDoneHoldDays   *int    `json:"contribute_already_done_hold_days"`
	ContributeRequireExplicitAccept *bool   `json:"contribute_require_explicit_accept"`
	NPSEnabled                      *bool   `json:"nps_enabled"`
	SnapshotIntervalMin             *int    `json:"snapshot_interval_min"`
	TaskStatusPush                  *bool   `json:"task_status_push"`
	UpgradeDrainTimeoutS            *int    `json:"upgrade_drain_timeout_s"`
	DiscordRequestsWebhookURL       *string `json:"notifications_discord_requests_webhook_url"`
	NPSRelayPullSecret              *string `json:"nps_relay_pull_secret"`
	// Eval family (hivecommons/hive#22316): everything default-off.
	ContributeEvalEnabled *bool   `json:"contribute_eval_enabled"`
	EvalJudgeModel        *string `json:"eval_judge_model"`
	EvalJudgeMaxPerDay    *int    `json:"eval_judge_max_per_day"`
	// Lent push key (hivecommons/hive#25022): off by default.
	ContributeFixLentPush        *string `json:"contribute_fix_lent_push"`
	ContributeFixLentPushMinTier *string `json:"contribute_fix_lent_push_min_tier"`
	// ContributeTokenRepoScope is hub.contribute_token_repo_scope: task
	// (default), task_and_fix_repo or all_managed (intersected with the
	// relay's acknowledged repository scope). Resolved through
	// config.HubConfig.TokenRepoScopeMode; unknown values are refused.
	ContributeTokenRepoScope *string `json:"contribute_token_repo_scope"`
	// WorkflowMode is hub.workflow_mode: simple or detailed.
	WorkflowMode *string `json:"workflow_mode"`
	// SimpleParkedFix is hub.simple_parked_fix.
	SimpleParkedFix *bool `json:"simple_parked_fix"`
	// CloseOnVerifiedReport is hub.close_on_verified_report.
	CloseOnVerifiedReport *bool `json:"close_on_verified_report"`
	// Priority items (hivecommons/hive#26224). The two lists are slices, not
	// pointers: a key the request does not carry decodes to nil and leaves
	// the config untouched, and an emptied list restores the default.
	PriorityItemsEnabled          *bool    `json:"priority_items_enabled"`
	PriorityItemsStars            *bool    `json:"priority_items_stars"`
	PriorityItemsStarRoles        []string `json:"priority_items_star_roles"`
	PriorityItemsEndUserIssues    *bool    `json:"priority_items_end_user_issues"`
	PriorityItemsMinLabelPriority *string  `json:"priority_items_min_label_priority"`
	PriorityItemsLabels           []string `json:"priority_items_labels"`
	PriorityItemsOrdinaryAfter    *int     `json:"priority_items_ordinary_after"`
}

// prepare validates the carried keys with config.ValidateHubSettings (and
// the webhook URL with the notification URL rules) and returns the change to
// apply. ann is the announcement the same request carries, validated here so
// a bad expires_at is refused before any field is applied. Only the carried
// keys are validated, so a value already in hive.yaml that this editor would
// reject does not block saving an unrelated field.
func (b hubSettingsBody) prepare(ann *config.ContributeAnnouncement) (func(*config.HubConfig), error) {
	var probe config.HubConfig
	var steps []func(*config.HubConfig)
	if b.ContributeWallRetentionDays != nil {
		v := *b.ContributeWallRetentionDays
		probe.ContributeWallRetentionDays = v
		steps = append(steps, func(h *config.HubConfig) { h.ContributeWallRetentionDays = v })
	}
	if b.ContributeAlreadyDoneLabel != nil {
		v := strings.TrimSpace(*b.ContributeAlreadyDoneLabel)
		probe.ContributeAlreadyDoneLabel = v
		steps = append(steps, func(h *config.HubConfig) { h.ContributeAlreadyDoneLabel = v })
	}
	if b.ContributeAlreadyDoneHoldDays != nil {
		v := *b.ContributeAlreadyDoneHoldDays
		probe.ContributeAlreadyDoneHoldDays = v
		steps = append(steps, func(h *config.HubConfig) { h.ContributeAlreadyDoneHoldDays = v })
	}
	if b.ContributeRequireExplicitAccept != nil {
		v := *b.ContributeRequireExplicitAccept
		steps = append(steps, func(h *config.HubConfig) { h.ContributeRequireExplicitAccept = &v })
	}
	if b.NPSEnabled != nil {
		v := *b.NPSEnabled
		steps = append(steps, func(h *config.HubConfig) { h.NPSEnabled = &v })
	}
	if b.SnapshotIntervalMin != nil {
		v := *b.SnapshotIntervalMin
		probe.SnapshotIntervalMin = v
		steps = append(steps, func(h *config.HubConfig) { h.SnapshotIntervalMin = v })
	}
	if b.TaskStatusPush != nil {
		v := *b.TaskStatusPush
		steps = append(steps, func(h *config.HubConfig) { h.TaskStatusPush = &v })
	}
	if b.UpgradeDrainTimeoutS != nil {
		v := *b.UpgradeDrainTimeoutS
		probe.UpgradeDrainTimeoutS = v
		steps = append(steps, func(h *config.HubConfig) { h.UpgradeDrainTimeoutS = v })
	}
	if b.DiscordRequestsWebhookURL != nil {
		if err := validateNotificationURL(strings.TrimSpace(*b.DiscordRequestsWebhookURL), "notifications_discord_requests_webhook_url"); err != nil {
			return nil, err
		}
		v := b.DiscordRequestsWebhookURL
		steps = append(steps, func(h *config.HubConfig) { applyWriteOnly(&h.Notifications.Discord.RequestsWebhookURL, v) })
	}
	if b.NPSRelayPullSecret != nil {
		v := b.NPSRelayPullSecret
		steps = append(steps, func(h *config.HubConfig) { applyWriteOnly(&h.NPSRelayPullSecret, v) })
	}
	if b.ContributeEvalEnabled != nil {
		v := *b.ContributeEvalEnabled
		steps = append(steps, func(h *config.HubConfig) { h.ContributeEvalEnabled = v })
	}
	if b.EvalJudgeModel != nil {
		v := strings.TrimSpace(*b.EvalJudgeModel)
		probe.EvalJudgeModel = v
		steps = append(steps, func(h *config.HubConfig) { h.EvalJudgeModel = v })
	}
	if b.EvalJudgeMaxPerDay != nil {
		v := *b.EvalJudgeMaxPerDay
		probe.EvalJudgeMaxPerDay = v
		steps = append(steps, func(h *config.HubConfig) { h.EvalJudgeMaxPerDay = v })
	}
	if b.ContributeFixLentPush != nil {
		v := strings.ToLower(strings.TrimSpace(*b.ContributeFixLentPush))
		probe.ContributeFixLentPush = v
		steps = append(steps, func(h *config.HubConfig) { h.ContributeFixLentPush = v })
	}
	if b.ContributeFixLentPushMinTier != nil {
		v := strings.ToLower(strings.TrimSpace(*b.ContributeFixLentPushMinTier))
		probe.ContributeFixLentPushMinTier = v
		steps = append(steps, func(h *config.HubConfig) { h.ContributeFixLentPushMinTier = v })
	}
	if b.ContributeTokenRepoScope != nil {
		v := strings.ToLower(strings.TrimSpace(*b.ContributeTokenRepoScope))
		probe.ContributeTokenRepoScope = v
		steps = append(steps, func(h *config.HubConfig) { h.ContributeTokenRepoScope = v })
	}
	if b.WorkflowMode != nil {
		v := strings.ToLower(strings.TrimSpace(*b.WorkflowMode))
		if v != "" && !slices.Contains(config.WorkflowModes, v) {
			return nil, fmt.Errorf("hub.workflow_mode must be one of %s", strings.Join(config.WorkflowModes, ", "))
		}
		steps = append(steps, func(h *config.HubConfig) { h.WorkflowMode = v })
	}
	if b.SimpleParkedFix != nil {
		v := *b.SimpleParkedFix
		steps = append(steps, func(h *config.HubConfig) { h.SimpleParkedFix = &v })
	}
	if b.CloseOnVerifiedReport != nil {
		v := *b.CloseOnVerifiedReport
		steps = append(steps, func(h *config.HubConfig) { h.CloseOnVerifiedReport = &v })
	}
	priorityItems, priorityErr := b.preparePriorityItems()
	if priorityErr != nil {
		return nil, priorityErr
	}
	if priorityItems != nil {
		steps = append(steps, priorityItems)
	}
	// An announcement with no text clears it, whatever else it carries.
	if ann != nil && sanitizeContributeAnnouncementText(ann.Text) != "" {
		probe.ContributeAnnouncement.ExpiresAt = ann.ExpiresAt
	}
	if err := config.ValidateHubSettings(probe); err != nil {
		return nil, err
	}
	return func(h *config.HubConfig) {
		for _, step := range steps {
			step(h)
		}
	}, nil
}

// hubSettingsResponse is the part of the GET /api/config/governor hub
// section that backs the scalar hub settings. Secrets are reported as set or
// not set, never echoed.
func (s *Server) hubSettingsResponse(cfg *config.Config) map[string]interface{} {
	h := cfg.HubView()
	return map[string]interface{}{
		// Display-only identity keys, written by hub provisioning.
		"cluster_id":  h.ClusterID,
		"hive_type":   h.HiveType,
		"hub_managed": s.FleetReportHubManaged(),

		"contribute_already_done_label":     h.ContributeAlreadyDoneLabel,
		"contribute_already_done_hold_days": h.ContributeAlreadyDoneHoldDays,
		// Display-only deprecated aliases: the unverified hold days fall back
		// into contribute_already_done_hold_days, and close_already_done is no
		// longer read by the close path.
		"contribute_already_done_unverified_hold_days": h.ContributeAlreadyDoneUnverifiedHoldDays,
		"contribute_close_already_done":                h.IsContributeCloseAlreadyDone(),
		"contribute_require_explicit_accept":           h.IsContributeRequireExplicitAccept(),
		// The configured announcement (contribute_announcement is the active
		// one only, nil once it expires) so the editor can show it.
		"contribute_announcement_config": h.ContributeAnnouncement,
		"nps_enabled":                    h.NPSFeedbackEnabled(),
		"task_status_push":               h.TaskStatusPushEnabled(),
		"upgrade_drain_timeout_s":        h.UpgradeDrainTimeoutS,

		"notifications_discord_requests_webhook_set": strings.TrimSpace(h.Notifications.Discord.RequestsWebhookURL) != "",
		"nps_relay_pull_secret_set":                  strings.TrimSpace(h.NPSRelayPullSecret) != "",

		// Eval family (hivecommons/hive#22316): default-off posture and its
		// two judge leaves, echoed so the editor can show them.
		"contribute_eval_enabled": h.ContributeEvalEnabled,
		"eval_judge_model":        strings.TrimSpace(h.EvalJudgeModel),
		"eval_judge_max_per_day":  h.EvalJudgeMaxPerDay,

		// Lent push key (hivecommons/hive#25022), resolved.
		"contribute_fix_lent_push":          h.FixLentPushMode(),
		"contribute_fix_lent_push_min_tier": h.FixLentPushMinTier(),

		// Per-task push-token repository scope (hivecommons/hive#29468
		// follow-on), resolved.
		"contribute_token_repo_scope": h.TokenRepoScopeMode(),

		"workflow_mode": h.EffectiveWorkflowMode(),
		// Resolved: false in detailed mode, whatever is stored.
		"simple_parked_fix": h.SimpleParkedFixEnabled(),
		// hivecommons/hive#27312, resolved.
		"close_on_verified_report": h.CloseOnVerifiedReportEnabled(),

		// Priority items (hivecommons/hive#26224), resolved.
		"priority_items_enabled":            h.PriorityItemsEnabled(),
		"priority_items_stars":              h.PriorityItemsStars(),
		"priority_items_star_roles":         h.PriorityItemsStarRoles(),
		"priority_items_end_user_issues":    h.PriorityItemsEndUserIssues(),
		"priority_items_min_label_priority": h.PriorityItemsMinLabelPriority(),
		"priority_items_labels":             h.PriorityItemsLabels(),
		"priority_items_ordinary_after":     h.PriorityItemsOrdinaryAfter(),

		"defaults": map[string]interface{}{
			"contribute_already_done_label":     config.DefaultContributeAlreadyDoneLabel,
			"contribute_already_done_hold_days": config.DefaultContributeAlreadyDoneHoldDays,
			"contribute_wall_retention_days":    config.DefaultContributeWallRetentionDays,
			"snapshot_interval_min":             config.DefaultSnapshotIntervalMin,
			"upgrade_drain_timeout_s":           config.DefaultUpgradeDrainTimeoutS,
			"contribute_fix_lent_push":          config.DefaultFixLentPushMode,
			"contribute_fix_lent_push_min_tier": config.DefaultFixLentPushMinTier,
			"contribute_token_repo_scope":       config.DefaultTokenRepoScope,
			"workflow_mode":                     config.DefaultWorkflowMode,
			"simple_parked_fix":                 config.DefaultSimpleParkedFix,
			"close_on_verified_report":          config.DefaultCloseOnVerifiedReport,
		},
	}
}

// preparePriorityItems validates the priority-item keys the request carries
// with config.HubConfig.ValidatePriorityItems and returns the change to
// apply, or nil when the request carries none of them. Only the carried keys
// are validated, so a value already in hive.yaml does not block saving
// another key. An emptied list is stored as nil, which means the default; an
// explicit empty list can only be written in hive.yaml.
func (b hubSettingsBody) preparePriorityItems() (func(*config.HubConfig), error) {
	var probe config.PriorityItemsConfig
	var steps []func(*config.PriorityItemsConfig)
	if b.PriorityItemsEnabled != nil {
		v := *b.PriorityItemsEnabled
		steps = append(steps, func(p *config.PriorityItemsConfig) { p.Enabled = &v })
	}
	if b.PriorityItemsStars != nil {
		v := *b.PriorityItemsStars
		steps = append(steps, func(p *config.PriorityItemsConfig) { p.Stars = &v })
	}
	if b.PriorityItemsStarRoles != nil {
		v := cleanPriorityItemsSetting(b.PriorityItemsStarRoles)
		probe.StarRoles = v
		steps = append(steps, func(p *config.PriorityItemsConfig) { p.StarRoles = v })
	}
	if b.PriorityItemsEndUserIssues != nil {
		v := *b.PriorityItemsEndUserIssues
		steps = append(steps, func(p *config.PriorityItemsConfig) { p.EndUserIssues = &v })
	}
	if b.PriorityItemsMinLabelPriority != nil {
		v := strings.ToLower(strings.TrimSpace(*b.PriorityItemsMinLabelPriority))
		probe.MinLabelPriority = v
		steps = append(steps, func(p *config.PriorityItemsConfig) { p.MinLabelPriority = v })
	}
	if b.PriorityItemsLabels != nil {
		v := cleanPriorityItemsSetting(b.PriorityItemsLabels)
		probe.Labels = v
		steps = append(steps, func(p *config.PriorityItemsConfig) { p.Labels = v })
	}
	if b.PriorityItemsOrdinaryAfter != nil {
		v := *b.PriorityItemsOrdinaryAfter
		probe.OrdinaryAfter = &v
		steps = append(steps, func(p *config.PriorityItemsConfig) { p.OrdinaryAfter = &v })
	}
	if len(steps) == 0 {
		return nil, nil
	}
	candidate := config.HubConfig{PriorityItems: &probe}
	if err := candidate.ValidatePriorityItems(); err != nil {
		return nil, err
	}
	return func(h *config.HubConfig) {
		if h.PriorityItems == nil {
			h.PriorityItems = &config.PriorityItemsConfig{}
		}
		for _, step := range steps {
			step(h.PriorityItems)
		}
	}, nil
}

// cleanPriorityItemsSetting lower-cases and trims a list the Settings page
// sent and drops blank entries. An empty result is nil: the default.
func cleanPriorityItemsSetting(in []string) []string {
	var out []string
	for _, v := range in {
		if v = strings.ToLower(strings.TrimSpace(v)); v != "" {
			out = append(out, v)
		}
	}
	return out
}
