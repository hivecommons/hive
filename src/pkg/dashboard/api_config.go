package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/appkey"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Config
	primaryRepo := cfg.Project.PrimaryRepo
	if primaryRepo == "" && len(cfg.Project.Repos) > 0 {
		primaryRepo = cfg.Project.Repos[0]
	}
	if primaryRepo != "" && cfg.Project.Org != "" && !strings.Contains(primaryRepo, "/") {
		primaryRepo = cfg.Project.Org + "/" + primaryRepo
	}
	// ResolvedBaseURL (not the raw BaseURL) so pooled/placeholder GHE hives —
	// which legitimately carry base_url: "" but api_url: https://github.ibm.com/api/v3
	// — report github.ibm.com, not github.com. Reading BaseURL alone made the
	// Repos config show bare org/repo with no GHE hint, so operators mistook a
	// github.ibm.com hive for github.com. ResolvedBaseURL falls back to the api_url
	// host in exactly that case (mirrors HostLabel).
	githubBaseURL := cfg.GitHub.ResolvedBaseURL()
	resp := map[string]interface{}{
		"org":       cfg.Project.Org,
		"repos":     cfg.Project.Repos,
		"ai_author": cfg.Project.AIAuthor,
		// ai_author_effective is who agents actually author PRs/commits as: the
		// configured ai_author, or the GitHub App bot login ("<slug>[bot]") when
		// ai_author is empty and the hive authenticates as an App installation.
		"ai_author_effective": cfg.EffectiveAIAuthor(),
		// app_bot_login is the GitHub App bot login ("<slug>[bot]") or "" when the
		// hive has no usable App; `hivectl ok-to-test-template` reads it so the
		// rendered workflow trusts this hive's own identity.
		"app_bot_login": cfg.GitHub.BotLogin(),
		"agents":        len(cfg.EnabledAgents()),
		// max_agent_replicas is the resolved fleet replica cap (the top-level
		// max_agent_replicas knob, default 5), not the raw setting: the
		// dashboard's agent Replicas clamp and the autoscale Max hints render
		// the ceiling the server actually enforces.
		"max_agent_replicas":    cfg.MaxAgentReplicasCap(),
		"eval_interval_s":       cfg.Governor.EvalIntervalS,
		"primaryRepo":           primaryRepo,
		"hub_url":               cfg.HubView().URL,
		"hive_id":               cfg.HiveID,
		"github_base_url":       githubBaseURL,
		"dashboard_issue_bands": cfg.Dashboard.IssueBands,
		"writing_guide":         cfg.Project.WritingGuide,
		// project.plain_text_agent_footer, so settings_read section=project
		// shows whether agent footers drop the emoji.
		"plain_text_agent_footer": cfg.Project.PlainTextAgentFooter,
		"my_hives_url":            myHivesURL(cfg), // hub My Hives page for the user menu (#9696); "" when standalone
		// ask_enabled tells the page to load the Ask AI help panel (#19184).
		// With Ask off the page loads nothing and asks nothing.
		"ask_enabled": askOn(cfg),
		// ask_needs_hub: a self-hosted hive with no hub link; the Help menus
		// show Ask Hive in a "register with the hub" state.
		"ask_needs_hub": askNeedsHub(cfg),
	}
	// The active project.issue_filter, read-only: which issues agents may
	// initiate work on, by label. Omitted entirely when no filter is
	// configured so the payload (and the UI note keyed off it) stays quiet
	// for the ordinary unfiltered hive.
	if !cfg.Project.IssueFilter.IsZero() {
		resp["issue_filter"] = cfg.Project.IssueFilter
	}
	jsonResponse(w, resp)
}

func (s *Server) handleConfigDownload(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// F9 (CWE-862): the raw hive.yaml carries secrets, so a MISSING X-Hive-Role
	// must NOT default to owner on a spoke that has an auth boundary. Least
	// privilege: only a genuinely open/dev spoke treats an empty role as owner.
	if !s.requestRoleAllowsOwner(r) {
		http.Error(w, "owner access required", http.StatusForbidden)
		return
	}
	configPath := "/etc/hive/hive.yaml"
	if envCfg := os.Getenv("HIVE_CONFIG"); envCfg != "" {
		configPath = envCfg
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		http.Error(w, "config file not found", http.StatusNotFound)
		return
	}
	org := ""
	repo := ""
	if s.deps != nil && s.deps.Config != nil {
		org = s.deps.Config.Project.Org
		if len(s.deps.Config.Project.Repos) > 0 {
			repo = s.deps.Config.Project.Repos[0]
		}
	}
	timestamp := time.Now().Format("2006-01-02_150405")
	safeOrg := sanitizeFilenameComponent(org)
	safeRepo := sanitizeFilenameComponent(repo)
	filename := fmt.Sprintf("hive-%s-%s-%s.yaml", safeOrg, safeRepo, timestamp)
	w.Header().Set("Content-Type", "application/x-yaml")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	_, _ = w.Write(data)
}

func (s *Server) handleGitHubAppInstallClicked(w http.ResponseWriter, r *http.Request) {
	s.SetPendingGitHubAppInstall()
	s.deps.Logger.Info("github app install link clicked, flagging heartbeat")
	okResponse(w, map[string]string{"status": "pending"})
}

type githubConfigUpdate struct {
	AppID                 *int64
	InstallationID        *int64
	KeyFile               string
	PrivateKey            string
	SelfAuthorizationHold *bool
	githubAPISettings
}

// githubAPISettings are the github.* quota, scan and authorship knobs the
// Forge App tab edits. Absent fields leave the config untouched.
type githubAPISettings struct {
	AgentReserveFloor      *int  `json:"agent_reserve_floor"`
	APIReserve             *int  `json:"api_reserve"`
	APICritical            *int  `json:"api_critical"`
	ETagCacheMaxMB         *int  `json:"etag_cache_max_mb"`
	ETagCacheMaxEntries    *int  `json:"etag_cache_max_entries"`
	PRDetailTTLS           *int  `json:"pr_detail_ttl_s"`
	GraphQLPRBatch         *bool `json:"graphql_pr_batch"`
	GraphQLPRBatchPageSize *int  `json:"graphql_pr_batch_page_size"`
	AppAuthoredPRs         *bool `json:"app_authored_prs"`
	AppSignedCommits       *bool `json:"app_signed_commits"`
	// AgentGitHubAPIHourlyCap is agents.github_api_hourly_cap, the proxy's
	// fleet default per-agent cap, edited on the Forge App tab beside
	// agent_reserve_floor: a whole number sets it (0 = no cap), null removes
	// the key so the default applies, absent leaves it alone. Raw so null and
	// absent stay apart; see fleetAgentGitHubCap.
	AgentGitHubAPIHourlyCap json.RawMessage `json:"agent_github_api_hourly_cap"`
}

func (b githubAPISettings) empty() bool {
	return b.AgentReserveFloor == nil && b.APIReserve == nil && b.APICritical == nil && b.PRDetailTTLS == nil &&
		b.ETagCacheMaxMB == nil && b.ETagCacheMaxEntries == nil &&
		b.GraphQLPRBatch == nil && b.GraphQLPRBatchPageSize == nil && b.AppAuthoredPRs == nil && b.AppSignedCommits == nil &&
		len(b.AgentGitHubAPIHourlyCap) == 0
}

// validate checks the request against the current github block with the
// same bounds config.Validate enforces at boot, so the dialog cannot save a
// value the next start would reject.
func (b githubAPISettings) validate(cur config.GitHubConfig) error {
	if _, _, err := b.fleetAgentGitHubCap(); err != nil {
		return err
	}
	for _, f := range []struct {
		v    *int
		name string
	}{
		{b.AgentReserveFloor, "agent_reserve_floor"},
		{b.PRDetailTTLS, "pr_detail_ttl_s"},
		{b.GraphQLPRBatchPageSize, "graphql_pr_batch_page_size"},
	} {
		if f.v != nil && *f.v < 0 {
			return fmt.Errorf("%s must be 0 (default) or greater", f.name)
		}
	}
	if b.GraphQLPRBatchPageSize != nil && *b.GraphQLPRBatchPageSize > 100 {
		return fmt.Errorf("graphql_pr_batch_page_size must be between 1 and 100, or 0 for the default")
	}
	if b.ETagCacheMaxMB != nil || b.ETagCacheMaxEntries != nil {
		mb, entries := cur.ETagCacheMaxMB, cur.ETagCacheMaxEntries
		if b.ETagCacheMaxMB != nil {
			mb = *b.ETagCacheMaxMB
		}
		if b.ETagCacheMaxEntries != nil {
			entries = *b.ETagCacheMaxEntries
		}
		if err := config.ValidateETagCacheLimits(mb, entries); err != nil {
			return fmt.Errorf("%s", strings.TrimPrefix(err.Error(), "github."))
		}
	}
	for _, f := range []struct {
		v    *int
		name string
	}{
		{b.APIReserve, "api_reserve"},
		{b.APICritical, "api_critical"},
	} {
		if f.v != nil && *f.v < 0 {
			return fmt.Errorf("%s must be 0 (default) or greater", f.name)
		}
	}
	// Same bound config.Validate applies at boot: a zero on either side means
	// the default, so the comparison never silently passes on an unset field.
	reserve, critical := cur.APIReserve, cur.APICritical
	if b.APIReserve != nil {
		reserve = *b.APIReserve
	}
	if b.APICritical != nil {
		critical = *b.APICritical
	}
	if reserve == 0 {
		reserve = config.DefaultGitHubAPIReserve
	}
	if critical == 0 {
		critical = config.DefaultGitHubAPICritical
	}
	if (b.APIReserve != nil || b.APICritical != nil) && critical >= reserve {
		return fmt.Errorf("api_critical must be less than api_reserve")
	}
	return nil
}

func (b githubAPISettings) apply(g *config.GitHubConfig) {
	if b.AgentReserveFloor != nil {
		g.AgentReserveFloor = *b.AgentReserveFloor
	}
	// A cleared field restores the default, as applyDefaults does at Load.
	if b.APIReserve != nil {
		g.APIReserve = *b.APIReserve
		if g.APIReserve == 0 {
			g.APIReserve = config.DefaultGitHubAPIReserve
		}
	}
	if b.APICritical != nil {
		g.APICritical = *b.APICritical
		if g.APICritical == 0 {
			g.APICritical = config.DefaultGitHubAPICritical
		}
	}
	if b.ETagCacheMaxMB != nil {
		g.ETagCacheMaxMB = *b.ETagCacheMaxMB
	}
	if b.ETagCacheMaxEntries != nil {
		g.ETagCacheMaxEntries = *b.ETagCacheMaxEntries
	}
	if b.PRDetailTTLS != nil {
		g.PRDetailTTLS = *b.PRDetailTTLS
	}
	if b.GraphQLPRBatch != nil {
		v := *b.GraphQLPRBatch
		g.GraphQLPRBatch = &v
	}
	if b.GraphQLPRBatchPageSize != nil {
		g.GraphQLPRBatchPageSize = *b.GraphQLPRBatchPageSize
	}
	if b.AppAuthoredPRs != nil {
		v := *b.AppAuthoredPRs
		g.AppAuthoredPRs = &v
	}
	if b.AppSignedCommits != nil {
		v := *b.AppSignedCommits
		g.AppSignedCommits = &v
	}
}

type githubConfigUpdateError struct {
	message string
	code    int
}

func (e *githubConfigUpdateError) Error() string { return e.message }

func newGitHubConfigUpdateError(message string, code int) *githubConfigUpdateError {
	return &githubConfigUpdateError{message: message, code: code}
}

func (s *Server) handleConfigGitHub(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		AppID                 *int64 `json:"app_id"`
		InstallationID        *int64 `json:"installation_id"`
		KeyFile               string `json:"key_file"`
		PrivateKey            string `json:"private_key"`
		SelfAuthorizationHold *bool  `json:"self_authorization_hold"`
		githubAPISettings
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	if body.AppID == nil && body.InstallationID == nil && body.KeyFile == "" && body.PrivateKey == "" && body.SelfAuthorizationHold == nil && body.githubAPISettings.empty() {
		jsonError(w, "at least one field required: app_id, installation_id, key_file, private_key, self_authorization_hold, agent_reserve_floor, agent_github_api_hourly_cap, api_reserve, api_critical, etag_cache_max_mb, etag_cache_max_entries, pr_detail_ttl_s, graphql_pr_batch, graphql_pr_batch_page_size, app_authored_prs, app_signed_commits", http.StatusBadRequest)
		return
	}

	result, err := s.applyGitHubConfigUpdate(r, githubConfigUpdate{
		AppID:                 body.AppID,
		InstallationID:        body.InstallationID,
		KeyFile:               body.KeyFile,
		PrivateKey:            body.PrivateKey,
		SelfAuthorizationHold: body.SelfAuthorizationHold,
		githubAPISettings:     body.githubAPISettings,
	})
	if err != nil {
		code := http.StatusInternalServerError
		if updateErr, ok := err.(*githubConfigUpdateError); ok {
			code = updateErr.code
		}
		jsonError(w, err.Error(), code)
		return
	}
	jsonResponse(w, result)
}

func (s *Server) applyGitHubConfigUpdate(r *http.Request, body githubConfigUpdate) (map[string]interface{}, error) {
	if s.deps == nil || s.deps.Config == nil {
		return nil, newGitHubConfigUpdateError("config not available", http.StatusInternalServerError)
	}

	s.githubConfigMu.Lock()
	defer s.githubConfigMu.Unlock()

	cfg := s.deps.Config

	// saveConfig() silently no-ops when the config has no source path, so
	// without this guard the handler would report "status":"updated" for a
	// value that lives only in memory and is lost on the next restart (#2459).
	// Refuse up front, before mutating anything, and name the cause.
	if cfg.SourcePath == "" {
		s.logger.Error("github config update rejected: config has no source path, save would be an in-memory no-op")
		return nil, newGitHubConfigUpdateError("config not persisted: config has no source path, so the change would be lost on restart", http.StatusInternalServerError)
	}
	if err := body.githubAPISettings.validate(cfg.GitHub); err != nil {
		return nil, newGitHubConfigUpdateError(err.Error(), http.StatusBadRequest)
	}

	if body.PrivateKey != "" {
		keyPath := body.KeyFile
		if keyPath == "" {
			keyPath = appkey.DefaultDataKeyPath
		}
		if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
			s.logger.Warn("could not create key directory", "path", keyPath, "error", err)
			return nil, newGitHubConfigUpdateError(fmt.Sprintf("failed to create key directory: %v", err), http.StatusInternalServerError)
		}
		const keyFileMode = 0o600
		if err := os.WriteFile(keyPath, []byte(body.PrivateKey), keyFileMode); err != nil {
			return nil, newGitHubConfigUpdateError(fmt.Sprintf("failed to write key file: %v", err), http.StatusInternalServerError)
		}
		cfg.GitHub.KeyFile = keyPath
		s.logger.Info("github app private key written", "path", keyPath)
	} else if body.KeyFile != "" {
		cfg.GitHub.KeyFile = body.KeyFile
	}

	if body.AppID != nil {
		cfg.GitHub.AppID = *body.AppID
	}
	if body.InstallationID != nil {
		cfg.GitHub.InstallationID = *body.InstallationID
	}
	// GitHub client hooks read these settings live on their own goroutines,
	// so they are written under the config package's github lock (#12279).
	cfg.UpdateGitHubLive(func(g *config.GitHubConfig) {
		if body.SelfAuthorizationHold != nil {
			v := *body.SelfAuthorizationHold
			g.SelfAuthorizationHold = &v
		}
		body.githubAPISettings.apply(g)
	})
	// The ETag cache is process-wide and reads no config of its own, so a
	// resize is pushed to it here; shrinking evicts immediately, growing
	// stops evictions on the next store — no restart either way.
	if body.ETagCacheMaxMB != nil || body.ETagCacheMaxEntries != nil {
		github.SetETagCacheLimits(cfg.GitHub.EffectiveETagCacheMaxBytes(), cfg.GitHub.EffectiveETagCacheMaxEntries())
	}
	// The fleet agent cap is not in the github block, but the proxy reads it
	// from this same live *Config on every request (main.go binds
	// cfg.AgentGitHubAPIHourlyCap), so setting it here is the live apply.
	auditNote := ""
	if fleetCap, present, _ := body.githubAPISettings.fleetAgentGitHubCap(); present {
		auditNote = applyFleetAgentGitHubCap(cfg, fleetCap)
	}

	result, err := s.finishGitHubConfigUpdateLocked(requestAuditUser(r), auditNote)
	if err != nil {
		if strings.Contains(err.Error(), "source path") {
			s.logger.Error("github config update rejected: config has no source path, save would be an in-memory no-op")
			return nil, newGitHubConfigUpdateError("config not persisted: config has no source path, so the change would be lost on restart", http.StatusInternalServerError)
		}
		s.logger.Error("failed to persist github config", "error", err)
		return nil, newGitHubConfigUpdateError("failed to save config", http.StatusInternalServerError)
	}
	result["agent_github_api_hourly_cap"] = cfg.FleetAgentGitHubAPIHourlyCap()
	result["agent_github_api_hourly_cap_set"] = cfg.AgentsGitHubAPIHourlyCapSet
	return result, nil
}

func requestAuditUser(r *http.Request) string {
	user := r.Header.Get("X-Hive-User")
	if user == "" {
		return "local"
	}
	return user
}

// finishGitHubConfigUpdateLocked is the shared tail of the manual
// PUT /api/config/github flow and automatic installation-ID discovery. The
// caller must hold githubConfigMu and must have already mutated s.deps.Config.
func (s *Server) finishGitHubConfigUpdateLocked(auditUser, detail string) (map[string]interface{}, error) {
	cfg := s.deps.Config
	if cfg.SourcePath == "" {
		return nil, fmt.Errorf("config has no source path")
	}
	if err := s.saveConfig(); err != nil {
		return nil, err
	}

	result := map[string]interface{}{
		"status":                  "updated",
		"app_id":                  cfg.GitHub.AppID,
		"installation_id":         cfg.GitHub.InstallationID,
		"key_file":                cfg.GitHub.KeyFile,
		"self_authorization_hold": cfg.GitHub.SelfAuthorizationHoldEnabledAtLevel(cfg.ACMMLevelOrZero()),
	}

	// Resolve the signing key the same way the boot and heartbeat-apply paths
	// do, NOT from the raw config value: on hosted spokes the key is
	// hub-delivered to the per-app-id path with key_file deliberately left
	// empty, and gating reinit on cfg.GitHub.KeyFile alone made Set ID save the
	// installation_id but never rebuild the client — banner never cleared,
	// Re-check dead-ended on a nil client (#2459).
	keyFile := cfg.GitHub.KeyFile
	if s.deps.ResolveAppKeyFileFunc != nil {
		keyFile = s.deps.ResolveAppKeyFileFunc(cfg.GitHub.KeyFile, cfg.GitHub.AppID)
	}

	// HasUsableApp() rejects the placeholder sentinel: reinitializing App auth
	// against it would fail on every save and, before this guard, could not
	// succeed no matter what installation_id the operator supplied.
	if cfg.GitHub.HasUsableApp() && keyFile != "" {
		if s.deps.ReinitGitHubFunc != nil {
			if err := s.deps.ReinitGitHubFunc(cfg.GitHub.AppID, cfg.GitHub.InstallationID, keyFile); err != nil {
				s.logger.Error("github client reinit failed", "error", err)
				result["reinit"] = "failed"
				result["reinit_error"] = err.Error()
			} else {
				result["reinit"] = "ok"
				s.SetGitHubAppRequired(false)
				s.ClearPendingGitHubAppInstall()
			}
		}
	}

	s.AuditLog(auditUser, "config_github", detail, "")
	s.refreshAndPersist()
	return result, nil
}

// AutoDiscoverGitHubInstallationID tries to fill an empty github.installation_id
// from the App-level GitHub API, then persists and reinitializes through the
// same path used by PUT /api/config/github. All failures are soft; callers keep
// showing the manual installation-ID flow.
func (s *Server) AutoDiscoverGitHubInstallationID(ctx context.Context, force bool) (int64, error) {
	if s == nil || s.deps == nil || s.deps.Config == nil || s.deps.GHAppAuth == nil || !s.deps.GHAppAuth.HasKey() {
		return 0, nil
	}
	cfg := s.deps.Config
	if cfg.GitHub.InstallationID != 0 {
		return 0, nil
	}
	org := configuredProjectOrgForGitHubApp(cfg, s.logger)
	if org == "" {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if force {
		s.deps.GHAppAuth.ForgetInstallationDiscovery(org)
	}

	id, err := s.deps.GHAppAuth.DiscoverInstallationID(ctx, org)
	if err != nil {
		s.logger.Warn("github app installation auto-discovery failed; manual installation ID entry remains available",
			"org", org, "error", err)
		return 0, err
	}
	if id == 0 {
		return 0, nil
	}

	s.githubConfigMu.Lock()
	defer s.githubConfigMu.Unlock()
	if cfg.GitHub.InstallationID != 0 {
		return 0, nil
	}
	cfg.GitHub.InstallationID = id
	result, err := s.finishGitHubConfigUpdateLocked("system",
		auditDetail("source", "auto_discovery", "org", org, "installation_id", strconv.FormatInt(id, 10)))
	if err != nil {
		cfg.GitHub.InstallationID = 0
		s.logger.Warn("github app installation auto-discovered but could not be persisted; manual installation ID entry remains available",
			"org", org, "installation_id", id, "error", err)
		return 0, err
	}
	if result["reinit"] == "failed" {
		cfg.GitHub.InstallationID = 0
		if saveErr := s.saveConfig(); saveErr != nil {
			s.logger.Warn("github app installation auto-discovery reinit failed and rollback could not be persisted",
				"org", org, "installation_id", id, "reinit_error", result["reinit_error"], "rollback_error", saveErr)
		}
		return 0, fmt.Errorf("reinitializing github client after auto-discovery: %v", result["reinit_error"])
	}
	s.logger.Info("github app installation auto-discovered", "org", org, "installation_id", id)
	return id, nil
}

func (s *Server) handleGitHubAppSetupCallback(w http.ResponseWriter, r *http.Request) {
	redirect := func(flag string) {
		http.Redirect(w, r, "/?ghSetup="+flag, http.StatusSeeOther)
	}

	action := strings.TrimSpace(r.URL.Query().Get("setup_action"))
	switch action {
	case "request":
		s.logger.Info("github app setup callback recorded pending approval request")
		redirect("requested")
		return
	case "install", "update":
	default:
		s.logger.Warn("github app setup callback rejected: unsupported setup_action", "setup_action", action)
		redirect("error")
		return
	}

	rawID := strings.TrimSpace(r.URL.Query().Get("installation_id"))
	installationID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || installationID <= 0 {
		s.logger.Warn("github app setup callback rejected: invalid installation_id", "installation_id", rawID)
		redirect("error")
		return
	}

	if err := s.verifyGitHubSetupInstallation(r, installationID); err != nil {
		s.logger.Warn("github app setup callback rejected", "installation_id", installationID, "error", err)
		redirect("error")
		return
	}

	if err := s.persistGitHubSetupInstallation(r, installationID); err != nil {
		s.logger.Warn("github app setup callback failed to persist installation", "installation_id", installationID, "error", err)
		redirect("error")
		return
	}

	redirect("ok")
}

func (s *Server) verifyGitHubSetupInstallation(r *http.Request, installationID int64) error {
	if s.deps == nil || s.deps.Config == nil {
		return fmt.Errorf("config not available")
	}
	cfg := s.deps.Config
	if cfg.GitHub.InstallationID != 0 && cfg.GitHub.InstallationID != installationID && !s.requestHasGitHubSetupAdmin(r) {
		return fmt.Errorf("installation_id is already configured; authenticated admin required to replace it")
	}
	if !cfg.GitHub.HasApp() {
		return fmt.Errorf("github app_id is not configured")
	}
	keyFile := cfg.GitHub.KeyFile
	if s.deps.ResolveAppKeyFileFunc != nil {
		keyFile = s.deps.ResolveAppKeyFileFunc(cfg.GitHub.KeyFile, cfg.GitHub.AppID)
	}
	if strings.TrimSpace(keyFile) == "" {
		return fmt.Errorf("github app key file is not configured")
	}
	auth, err := github.NewAppAuth(cfg.GitHub.AppID, installationID, keyFile, s.logger, cfg.GitHub.ResolvedAPIURL())
	if err != nil {
		return err
	}
	ctx := r.Context()
	if s.deps.Ctx != nil {
		ctx = s.deps.Ctx
	}
	// /gh-setup is public because GitHub redirects a fresh browser here without
	// a hive session. We still do not trust the query string: the App JWT call
	// below proves the ID exists for this App and that its account is exactly
	// this hive's configured org, preventing installation hijacking.
	return auth.VerifyInstallationForOrg(ctx, installationID, configuredProjectOrgForGitHubApp(cfg, s.logger))
}

func (s *Server) persistGitHubSetupInstallation(r *http.Request, installationID int64) error {
	s.githubConfigMu.Lock()
	defer s.githubConfigMu.Unlock()

	cfg := s.deps.Config
	if cfg.GitHub.InstallationID != 0 && cfg.GitHub.InstallationID != installationID && !s.requestHasGitHubSetupAdmin(r) {
		return fmt.Errorf("installation_id is already configured; authenticated admin required to replace it")
	}
	cfg.GitHub.InstallationID = installationID
	result, err := s.finishGitHubConfigUpdateLocked(requestAuditUser(r),
		auditDetail("source", "setup_url", "installation_id", strconv.FormatInt(installationID, 10)))
	if err != nil {
		return err
	}
	if result["reinit"] == "failed" {
		return fmt.Errorf("reinitializing github client after setup callback: %v", result["reinit_error"])
	}
	return nil
}

func (s *Server) requestHasGitHubSetupAdmin(r *http.Request) bool {
	if sess := s.sessionFromRequest(r); sess != nil {
		// Authz decision: use the LIVE allowlist role (session_live_role.go),
		// never the role frozen into the session at login — a downgrade or
		// revocation must strip GitHub-setup admin immediately, and a granted
		// owner must gain it without re-login (same class as #4299).
		live, ok := s.liveSessionRole(sess)
		return ok && config.RoleAtLeast(live, config.RoleReadWrite)
	}
	role := r.Header.Get("X-Hive-Role")
	if !config.RoleAtLeast(role, config.RoleReadWrite) {
		return false
	}
	if s.directRouteAuthzEnabled() {
		return false
	}
	proof := r.Header.Get(proxyAuthHeader)
	return s.authToken != "" && proof != "" && secureCompare(proof, s.authToken)
}
