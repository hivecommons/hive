package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/timeline"
)

// RegisterAPI registers dashboard routes and attaches their dependencies.
func (s *Server) RegisterAPI(deps *Dependencies) {
	if s.logger == nil {
		s.logger = slog.Default()
	}
	s.deps = deps
	s.surfaceLaunchCmdDegradations()
	s.surfaceModelIDNormalizations()
	s.loadSidebarFromDisk()
	s.mergedLedger()
	s.registerContributeRoutes()
	// Issue claims (hivecommons/hive#8380). Routes register unconditionally;
	// handlers answer "not enabled" when deps.IssueClaims is nil.
	s.registerClaimsRoutes()
	s.registerWorkflowRoutes()
	s.registerTaskWorkflowRoutes()
	// Skin marketplace surface (RFC #22969 S-38): hub proxy, verified
	// install, publish, rollback and pin. Routes register unconditionally;
	// handlers answer "not enabled" when deps.SkinLibrary is nil.
	s.registerSkinMarketplaceRoutes()
	// Approval desk (RFC #4000). Routes register unconditionally; the handlers
	// report "not enabled" when deps.ApprovalInbox is nil, so a disabled desk is
	// an honest 200 the panel can render rather than a 404 that looks broken.
	s.registerApprovalRoutes()
	s.registerSwarmRoutes()
	s.registerLogReadRoutes()
	// Skins look layer (RFC #22969). Routes register unconditionally; with
	// no saved documents they resolve to the built-in theme.
	s.registerSkinRoutes()

	s.mux.HandleFunc("GET /api/version", s.handleVersion)
	s.mux.HandleFunc("GET /api/version/release-notes", s.handleVersionReleaseNotes)
	s.mux.HandleFunc("GET /api/style", s.handleStyle)
	s.mux.HandleFunc("GET /api/themes", s.handleThemesList)
	s.mux.HandleFunc("GET /api/theme.css", s.handleThemeCSS)
	s.mux.HandleFunc("GET /api/skins", s.handleSkinsList)
	s.mux.HandleFunc("GET /api/skin.css", s.handleSkinCSS)
	s.mux.HandleFunc("GET /api/skin/layout", s.handleSkinLayout)
	s.mux.HandleFunc("POST /api/skins/import", s.handleSkinsImport)
	s.mux.HandleFunc("GET /api/skins/{owner}/{slug}/{version}", s.handleSkinManifest)
	s.mux.HandleFunc("DELETE /api/skins/{owner}/{slug}/{version}", s.handleSkinDelete)
	s.mux.HandleFunc("GET /api/config", s.handleConfig)
	s.mux.HandleFunc("GET /api/config/download", s.handleConfigDownload)
	s.mux.HandleFunc("GET /api/config/export", s.handleConfigExport)
	s.mux.HandleFunc("GET /api/config/export.json", s.handleConfigExport)
	s.mux.HandleFunc("GET /api/config/provenance", s.handleConfigProvenance)
	s.mux.HandleFunc("GET /api/config/variables", s.handleVariablesList)
	s.mux.HandleFunc("GET /api/config/triggers", s.handleEventTriggersGet)
	s.mux.HandleFunc("PUT /api/config/triggers", s.handleEventTriggersPut)
	s.mux.HandleFunc("GET /api/config/authorized-users", s.handleAuthorizedUsersList)
	s.mux.HandleFunc("GET /api/config/dashboard/theme", s.handleDashboardThemeGet)
	s.mux.HandleFunc("PUT /api/config/dashboard/theme", s.handleDashboardThemePut)
	s.mux.HandleFunc("GET /api/config/dashboard/skin", s.handleDashboardSkinGet)
	s.mux.HandleFunc("PUT /api/config/dashboard/skin", s.handleDashboardSkinPut)
	s.mux.HandleFunc("PUT /api/config/variables/{name}", s.handleVariableUpsert)
	s.mux.HandleFunc("DELETE /api/config/variables/{name}", s.handleVariableDelete)
	s.mux.HandleFunc("GET /api/audit", s.handleAuditLog)
	s.mux.HandleFunc("GET /api/audit/item", s.handleAuditItemHistory)
	s.mux.HandleFunc("GET /api/advisor/records", s.handleAdvisorRecords)
	s.mux.HandleFunc("GET /api/advisor/spend", s.handleAdvisorSpend)
	s.mux.HandleFunc("GET /api/config/advisor", s.handleAdvisorSettingsGet)
	s.mux.HandleFunc("PUT /api/config/advisor", s.handleAdvisorSettingsPut)
	s.mux.HandleFunc("PUT /api/config/advisor/roles", s.handleAdvisorRolesPut)
	s.mux.HandleFunc("PUT /api/config/advisor/agent/{name}", s.handleAdvisorAgentPut)
	s.mux.HandleFunc("GET /api/providers/headroom", s.handleProvidersHeadroom)
	s.mux.HandleFunc("GET /api/agents/identity", s.handleAgentsIdentity)
	s.mux.HandleFunc("GET /api/presence", s.handlePresenceSnapshot)
	s.mux.HandleFunc("POST /api/presence", s.handlePresence)
	s.mux.HandleFunc("GET /api/prompt-history", s.handlePromptHistory)
	s.mux.HandleFunc("POST /api/self-upgrade", s.handleSelfUpgrade)
	s.mux.HandleFunc("POST /api/upgrade/announce", s.handleUpgradeAnnounce)
	s.mux.HandleFunc("POST /api/release-channel", s.handleReleaseChannelSwitch)
	s.mux.HandleFunc("PUT /api/upgrade-pause", s.handleUpgradePause)
	s.mux.HandleFunc("DELETE /api/upgrade-pause", s.handleUpgradePause)
	// Self-service, owner-only spoke backup (encrypted; includes the bead
	// ledger the fleet-wide hub backup excludes — see issue #2318).
	s.mux.HandleFunc("GET /api/backup/status", s.handleBackupStatus)
	s.mux.HandleFunc("POST /api/backup", s.handleBackupDownload)
	s.mux.HandleFunc("POST /api/banner-dismissed", s.handleBannerDismissed)
	// NPS feedback prompt (#9610): status gates the prompt; submit forwards a
	// response to the hub over the spoke's authenticated hub link. See nps.go.
	s.mux.HandleFunc("GET /api/feedback/nps/status", s.handleNPSStatus)
	s.mux.HandleFunc("POST /api/feedback/nps", s.handleNPSSubmit)
	s.mux.HandleFunc("POST /api/feedback/nps/issue", s.handleNPSIssue)
	// Ask AI help (#19183): 404 unless ask is on and configured.
	s.mux.HandleFunc("GET /api/ask/status", s.handleAskStatus)
	s.mux.HandleFunc("PUT /api/ask/consent", s.handleAskConsent)
	s.mux.HandleFunc("DELETE /api/ask/consent", s.handleAskConsent)
	s.mux.HandleFunc("POST /api/ask", s.handleAsk)
	s.mux.HandleFunc("GET /ask-panel.js", s.handleAskPanelAsset("text/javascript; charset=utf-8", askai.PanelJS))
	s.mux.HandleFunc("GET /ask-panel.css", s.handleAskPanelAsset("text/css; charset=utf-8", askai.PanelCSS))
	s.mux.HandleFunc("GET /api/feedback/status", s.handleFeedbackStatus)
	s.mux.HandleFunc("POST /api/feedback/report", s.handleFeedbackReport)
	s.mux.HandleFunc("GET /api/feedback/mine", s.handleFeedbackMine)
	s.mux.HandleFunc("GET /api/snapshot/frame-ancestors", s.handleSnapshotFrameAncestors)
	s.mux.HandleFunc("GET /api/snapshot", s.handleSnapshotAPI)
	s.mux.HandleFunc("GET /snapshot", s.handleSnapshotPage)
	// Agent-first GUI canvas (hivecommons/hive#23416 phase 1): the /ask
	// front page and its read-only health components. Answers ride the
	// existing POST /api/chat; the classic dashboard at / stays the
	// fallback.
	s.mux.HandleFunc("GET /ask", s.handleAgentCanvasPage)
	s.mux.HandleFunc("GET /api/canvas/health", s.handleCanvasHealth)
	// Generated CI-runs-by-repo view (#23503), from the /api/ci-cost data.
	s.mux.HandleFunc("GET /api/canvas/ci", s.handleCanvasCI)
	s.mux.HandleFunc("GET /api/history", s.handleHistory)
	s.mux.HandleFunc("GET /api/trends", s.handleTrends)
	s.mux.HandleFunc("GET /api/timeline", s.handleTimeline)
	s.mux.HandleFunc("GET /api/lifecycle-timeline", s.handleLifecycleTimeline)
	s.mux.HandleFunc("GET /api/pr-throughput", s.handlePRThroughput)
	s.mux.HandleFunc("GET /api/runs", s.handleRunsList)
	s.mux.HandleFunc("GET /api/runs/audit", s.handleRunAuditIndex)
	s.mux.HandleFunc("POST /api/runs/audit", s.handleRunAudit)
	s.mux.HandleFunc("GET /api/runs/{key}/trace", s.handleRunTrace)
	s.mux.HandleFunc("GET /api/runs/{key}/detail", s.handleRunDetail)
	s.mux.HandleFunc("GET /api/runs/{key}/log", s.handleRunLog)
	s.mux.HandleFunc("GET /api/runs/{key}/checkpoint", s.handleRunCheckpointGet)
	s.mux.HandleFunc("POST /api/runs/{key}/checkpoint", s.handleRunCheckpointDecision)
	s.mux.HandleFunc("GET /api/runs/{key}/interview", s.handleRunInterviewGet)
	s.mux.HandleFunc("POST /api/runs/{key}/interview", s.handleRunInterviewPost)
	s.mux.HandleFunc("GET /api/runs/{key}", s.handleRunGet)
	s.mux.HandleFunc("POST /api/runs/spec", s.handleRunSpecStart)
	s.mux.HandleFunc("POST /api/runs/{key}/reset", s.handleRunReset)
	s.mux.HandleFunc("GET /api/widget", s.handleWidget)
	s.mux.HandleFunc("GET /api/widget/summary", s.handleWidgetSummary)
	s.mux.HandleFunc("GET /api/widget/token", s.handleWidgetTokenStatus)
	s.mux.HandleFunc("POST /api/widget/token", s.handleWidgetTokenMint)
	s.mux.HandleFunc("DELETE /api/widget/token", s.handleWidgetTokenRevoke)
	s.mux.HandleFunc("GET /api/pane/{agent}", s.handlePane)
	// Full retained scrollback of an agent's latest run, as plain text (#3693).
	// Backs the Terminal's "view / download full log" controls.
	s.mux.HandleFunc("GET /api/agents/{name}/log", s.handleAgentFullLog)
	// URLs visible in the agent's pane, joined across terminal wrapping, for
	// the dashboard's click-to-copy control (#5188). The terminal itself
	// cannot deliver a copy, so the copy is done server-side.
	s.mux.HandleFunc("GET /api/agents/{name}/terminal-urls", s.handleAgentTerminalURLs)
	// Durable per-kick run-log history (#4296, #4295): list archived kick
	// logs, fetch one, and a minimal HTML index page linked from agent cards.
	s.mux.HandleFunc("GET /api/agents/{name}/kicks", s.handleAgentKickLogList)
	s.mux.HandleFunc("GET /api/agents/{name}/kicks/{id}", s.handleAgentKickLog)
	s.mux.HandleFunc("GET /agents/{name}/kicks", s.handleAgentKickHistoryPage)

	s.mux.HandleFunc("GET /api/role", s.handleRole)

	s.mux.HandleFunc("POST /api/kick/{agent}", s.handleKick)
	// Outcome of the most recent asynchronous kick (#5325). The POST answers
	// 202 as soon as the kick is queued; delivery success or failure is read
	// from here, off the request path and therefore never proxy-timed-out.
	s.mux.HandleFunc("GET /api/kick/{agent}/status", s.handleKickStatus)
	s.mux.HandleFunc("POST /api/switch/{agent}/{backend}", s.handleSwitch)
	s.mux.HandleFunc("POST /api/model/{agent}/{model}", s.handleModelSet)
	s.mux.HandleFunc("POST /api/effort/{agent}/{effort}", s.handleEffortSet)
	s.mux.HandleFunc("POST /api/pause/{agent}", s.handlePause)
	s.mux.HandleFunc("POST /api/resume/{agent}", s.handleResume)
	s.mux.HandleFunc("GET /api/agent-state/{agent}", s.handleAgentState)
	s.mux.HandleFunc("GET /api/breaker", s.handleBreakerState)
	s.mux.HandleFunc("POST /api/breaker/engage", s.handleBreakerEngage)
	s.mux.HandleFunc("POST /api/breaker/release", s.handleBreakerRelease)
	s.mux.HandleFunc("POST /api/pin/{agent}/{dimension}", s.handlePin)
	s.mux.HandleFunc("POST /api/unpin/{agent}/{dimension}", s.handleUnpin)
	// Write-side twin of the terminal-urls copy control: the dashboard terminal
	// can neither hand an operator a wrapped login URL nor accept the code back.
	s.mux.HandleFunc("POST /api/agents/{name}/login-code", s.handleAgentLoginCode)
	s.mux.HandleFunc("POST /api/restart/{agent}", s.handleRestart)
	s.mux.HandleFunc("POST /api/reset-restarts/{agent}", s.handleResetRestarts)

	s.mux.HandleFunc("GET /api/token-access", s.handleTokenAccess)
	s.mux.HandleFunc("GET /api/tokens", s.handleTokens)
	s.mux.HandleFunc("GET /api/cost", s.handleCost)
	// ADR-0027 phase P4 (#21096): read-only wire-versus-transcript
	// reconciliation report. 404s when the wire ledger knob is off.
	s.mux.HandleFunc("GET /api/cost/reconcile", s.handleCostReconcile)
	s.mux.HandleFunc("GET /api/cost/source-diff", s.handleCostSourceDiff)
	s.mux.HandleFunc("GET /api/repo-activity", s.handleRepoActivity)
	s.mux.HandleFunc("GET /api/repo-cost", s.handleRepoCost)
	// #12128: per-issue/PR/head-SHA launch attribution over the same collector.
	s.mux.HandleFunc("GET /api/launch-cost", s.handleLaunchCost)
	s.mux.HandleFunc("GET /api/launch-cost/history", s.handleLaunchCostHistory)
	s.mux.HandleFunc("GET /api/cost/history", s.handleCostHistory)
	s.mux.HandleFunc("GET /api/cost/agents", s.handleCostAgents)
	// #4298: "for every recent reset, how much of the budget had been used".
	s.mux.HandleFunc("GET /api/budget/history", s.handleBudgetHistory)
	s.mux.HandleFunc("GET /api/trend/history", gzipJSON(s.handleTrendHistory))
	s.mux.HandleFunc("GET /api/overview/history", s.handleOverviewHistory)
	s.mux.HandleFunc("GET /api/timeseries", s.handleTimeSeries)
	s.mux.HandleFunc("GET /api/model-advisor", s.handleModelAdvisor)
	s.mux.HandleFunc("GET /api/governor/pr-models", s.handleGovernorPRModels)
	s.mux.HandleFunc("GET /api/budget-ignore", s.handleBudgetIgnoreGet)
	s.mux.HandleFunc("POST /api/budget-ignore", s.handleBudgetIgnoreSet)

	s.mux.HandleFunc("GET /api/gh-auth", s.handleGHAuth)
	s.mux.HandleFunc("GET /api/gh-rate-limits", s.handleGHRateLimits)
	s.mux.HandleFunc("GET /api/gh-user-auth/status", s.handleGHUserAuthStatus)
	s.mux.HandleFunc("POST /api/gh-user-auth/start", s.handleGHUserAuthStart)
	s.mux.HandleFunc("POST /api/gh-user-auth/poll", s.handleGHUserAuthPoll)
	s.mux.HandleFunc("POST /api/gh-user-auth/logout", s.handleGHUserAuthLogout)
	s.mux.HandleFunc("GET /api/gh-user-auth/session", s.handleGHUserAuthSession)

	s.registerClaudeAuthRoutes()
	s.registerCopilotAuthRoutes()
	s.mux.HandleFunc("GET /api/summaries", s.handleSummaries)
	s.mux.HandleFunc("GET /api/stage-tracker", gzipJSON(s.handleStageTracker))
	s.mux.HandleFunc("GET /api/matrix/lines", s.handleMatrixLines)
	s.mux.HandleFunc("POST /api/prs/{owner}/{repo}/{number}/queue-automerge", s.handleQueuePRAutoMerge)

	s.mux.HandleFunc("GET /api/config/agent/{name}", s.handleAgentConfigGet)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/general", s.handleAgentConfigGeneral)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/cadences", s.handleAgentConfigCadences)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/models", s.handleAgentConfigModels)
	s.mux.HandleFunc("POST /api/config/agents/bulk-models", s.handleAgentConfigBulkModels)
	s.mux.HandleFunc("GET /api/config/agents/bulk-models/last", s.handleBulkModelsLast)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/pipeline", s.handleAgentConfigPipeline)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/hooks", s.handleAgentConfigHooks)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/restrictions", s.handleAgentConfigRestrictions)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/stats", s.handleAgentConfigStats)
	s.mux.HandleFunc("GET /api/config/agent/{name}/prompt", s.handleAgentPrompt)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/prompt", s.handleAgentPromptSave)
	s.mux.HandleFunc("GET /api/config/agent/{name}/export", s.handleAgentExport)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/channels", s.handleAgentConfigChannels)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/tools", s.handleAgentConfigTools)
	s.mux.HandleFunc("PUT /api/config/agent/{name}/connections", s.handleAgentConfigConnections)
	s.mux.HandleFunc("GET /api/config/stat-sources", s.handleStatSources)
	s.mux.HandleFunc("GET /api/config/dashboard/effective-models/preview", s.handleEffectiveModelsSettingsPreview)
	s.mux.HandleFunc("GET /api/config/governor", gzipJSON(s.handleGovernorConfigGet))
	s.mux.HandleFunc("PATCH /api/config/governor", s.handleGovernorMergeTrainPatch)
	s.mux.HandleFunc("GET /api/config/dashboard", s.handleDashboardSettingsGet)
	s.mux.HandleFunc("PUT /api/config/dashboard", s.handleDashboardSettingsPut)
	s.mux.HandleFunc("PUT /api/config/governor/sensing", s.handleGovernorSensing)
	s.mux.HandleFunc("PUT /api/config/governor/thresholds", s.handleGovernorThresholds)
	s.mux.HandleFunc("GET /api/config/governor/cadence-scope", s.handleGovernorCadenceScopeGet)
	s.mux.HandleFunc("PUT /api/config/governor/cadence-scope", s.handleGovernorCadenceScope)
	s.mux.HandleFunc("POST /api/config/governor/cadence-templates", s.handleGovernorCadenceTemplates)
	// Deterministic auto-balancer and Drain mode (hivecommons/hive#22459).
	s.mux.HandleFunc("GET /api/flow-balance", s.handleFlowBalanceGet)
	s.mux.HandleFunc("POST /api/flow-balance/apply", s.handleFlowBalanceApply)
	s.mux.HandleFunc("GET /api/producers/hold", s.handleProducerHoldGet)
	s.mux.HandleFunc("POST /api/producers/hold", s.handleProducerHold)
	s.mux.HandleFunc("GET /api/config/governor/threshold-scaling", s.handleGovernorThresholdScalingGet)
	s.mux.HandleFunc("PUT /api/config/governor/threshold-scaling", s.handleGovernorThresholdScaling)
	s.mux.HandleFunc("PUT /api/config/governor/coverage-target", s.handleGovernorCoverageTarget)
	s.mux.HandleFunc("PUT /api/config/governor/labels", s.handleGovernorLabels)
	// Clanker-requested policy editor helpers (hivecommons/hive#23935).
	s.mux.HandleFunc("POST /api/clanker-requested/accounts/resolve", s.handleClankerAccountResolve)
	s.mux.HandleFunc("POST /api/clanker-requested/notice/preview", s.handleClankerNoticePreview)
	// Clanker-requested backlog close (hivecommons/hive#23935).
	s.mux.HandleFunc("POST /api/clanker-requested/backlog/preview", s.handleClankerBacklogPreview)
	s.mux.HandleFunc("POST /api/clanker-requested/backlog/confirm", s.handleClankerBacklogConfirm)
	s.mux.HandleFunc("PUT /api/config/governor/budget", s.handleGovernorBudget)
	s.mux.HandleFunc("POST /api/config/governor/budget/reset", s.handleGovernorBudgetReset)
	s.mux.HandleFunc("GET /api/governor/notifications", s.handleGovernorNotificationsGet)
	s.mux.HandleFunc("PUT /api/governor/notifications", s.handleGovernorNotifications)
	s.mux.HandleFunc("PUT /api/config/governor/notifications", s.handleGovernorNotifications)
	s.mux.HandleFunc("PUT /api/config/governor/health", s.handleGovernorHealth)
	s.mux.HandleFunc("PUT /api/config/governor/watchdog", s.handleGovernorWatchdog)
	// Escalation breaker is a top-level Config field (not GovernorConfig), but
	// its UI lives on the governor Health tab — see api_escalation.go.
	s.mux.HandleFunc("GET /api/config/escalation", s.handleEscalationGet)
	s.mux.HandleFunc("PUT /api/config/escalation", s.handleEscalationPut)
	// Inbound trigger surfaces (GitHub mentions/Actions, chat bots, escalation
	// sinks) edited on the Settings → Channels tab — see channels_settings.go.
	s.mux.HandleFunc("GET /api/config/channels", s.handleChannelsSettingsGet)
	s.mux.HandleFunc("PUT /api/config/channels", s.handleChannelsSettingsPut)
	// Review-swarm merge gate is a top-level Config field (not GovernorConfig),
	// but its UI lives on the governor Features tab — see api_config_review.go.
	s.mux.HandleFunc("GET /api/config/review", s.handleReviewConfigGet)
	s.mux.HandleFunc("GET /api/review/outcomes", s.handleReviewOutcomes)
	s.mux.HandleFunc("GET /api/reviewer/accuracy", s.handleReviewerAccuracy)
	s.mux.HandleFunc("PUT /api/config/review", s.handleReviewConfigPut)
	s.mux.HandleFunc("PUT /api/config/governor/logging", s.handleGovernorLogging)
	s.mux.HandleFunc("PUT /api/config/governor/attribution", s.handleGovernorAttribution)
	s.mux.HandleFunc("PUT /api/config/governor/hub", s.handleGovernorHub)
	s.mux.HandleFunc("PUT /api/config/governor/litellm", s.handleGovernorLiteLLM)
	s.mux.HandleFunc("PUT /api/config/governor/trajectory", s.handleGovernorTrajectory)
	s.mux.HandleFunc("PUT /api/config/governor/features", s.handleGovernorFeatures)
	s.mux.HandleFunc("GET /api/config/governor/general-advanced", s.handleGovernorGeneralAdvancedGet)
	s.mux.HandleFunc("PUT /api/config/governor/general-advanced", s.handleGovernorGeneralAdvancedPut)

	// auto_merge is a top-level Config field (not GovernorConfig), but its UI
	// lives on the governor Features tab — see api_config_automerge.go.
	s.mux.HandleFunc("GET /api/config/auto-merge", s.handleAutoMergeGet)
	s.mux.HandleFunc("PUT /api/config/auto-merge", s.handleAutoMergePut)
	s.mux.HandleFunc("PATCH /api/config/auto-merge", s.handleAutoMergePut)
	// convergence is a top-level Config field (not GovernorConfig); its UI
	// lives on the governor Features tab — see api_config_convergence.go
	// (#4263 off/shadow/enforce rollout). The soak endpoint is the
	// fixed-commit telemetry read path (convergence_soak.go).
	s.mux.HandleFunc("GET /api/config/convergence", s.handleConvergenceConfigGet)
	s.registerIntegrationRoutes()
	s.mux.HandleFunc("PUT /api/config/convergence", s.handleConvergenceConfigPut)
	s.mux.HandleFunc("GET /api/config/sla", s.handleSLAConfigGet)
	s.mux.HandleFunc("PUT /api/config/sla", s.handleSLAConfigPut)
	s.mux.HandleFunc("GET /api/convergence/soak", s.handleConvergenceSoak)
	s.mux.HandleFunc("GET /api/config/governor/advisory", s.handleGovernorAdvisoryGet)
	s.mux.HandleFunc("PUT /api/config/governor/advisory", s.handleGovernorAdvisoryPut)
	s.mux.HandleFunc("GET /api/config/governor/replan", s.handleGovernorReplanGet)
	s.mux.HandleFunc("PUT /api/config/governor/replan", s.handleGovernorReplanPut)
	// Question auto-close (#9584 dashboard follow-up): settings toggle +
	// hours, plus a read-only live-schedule view backed by
	// Dependencies.QuestionAutoclose — see api_governor_question_autoclose.go.
	s.mux.HandleFunc("GET /api/config/governor/question-autoclose", s.handleGovernorQuestionAutocloseGet)
	s.mux.HandleFunc("PUT /api/config/governor/question-autoclose", s.handleGovernorQuestionAutocloseSet)
	s.mux.HandleFunc("GET /api/config/governor/question-autoclose/schedule", s.handleGovernorQuestionAutocloseSchedule)
	s.mux.HandleFunc("GET /api/selfreport/outbox", s.handleSelfReportOutboxGet)
	s.mux.HandleFunc("GET /api/config/governor/fleet-report", s.handleGovernorFleetReportGet)
	s.mux.HandleFunc("PUT /api/config/governor/fleet-report", s.handleGovernorFleetReportSet)
	s.mux.HandleFunc("PUT /api/config/governor/release-sentinel", s.handleGovernorReleaseSentinelPut)
	s.mux.HandleFunc("GET /api/config/governor/work-source", s.handleGovernorWorkSourceGet)
	s.mux.HandleFunc("PUT /api/config/governor/work-source", s.handleGovernorWorkSourcePut)
	s.mux.HandleFunc("PUT /api/config/governor/security", s.handleGovernorSecurity)
	s.mux.HandleFunc("PUT /api/config/governor/classifier", s.handleGovernorClassifier)
	s.mux.HandleFunc("GET /api/config/governor/project-observability", s.handleGovernorProjectObservabilityGet)
	s.mux.HandleFunc("PUT /api/config/governor/project-observability", s.handleGovernorProjectObservabilityPut)
	// Backup encryption key: presence-only status, set, and clear. The key
	// value is never returned by any of these (#4129).
	s.mux.HandleFunc("GET /api/config/governor/backup", s.handleBackupKeyStatus)
	s.mux.HandleFunc("PUT /api/config/governor/backup", s.handleBackupKeySet)
	s.mux.HandleFunc("DELETE /api/config/governor/backup", s.handleBackupKeyClear)
	// bob API key: PUT sets/replaces, DELETE revokes. Both are non-GET, so the
	// roleEnforcement middleware already 403s a read-only role — no separate
	// authorization rule is needed or wanted here.
	s.mux.HandleFunc("GET /api/config/governor/bob", s.handleGovernorBobStatus)
	s.mux.HandleFunc("PUT /api/config/governor/bob", s.handleGovernorBobKey)
	s.mux.HandleFunc("DELETE /api/config/governor/bob", s.handleGovernorBobKeyClear)
	// Live key validation (pasted or saved key) — see bob_key_probe.go.
	s.mux.HandleFunc("POST /api/config/governor/bob/test", s.handleGovernorBobKeyTest)
	s.mux.HandleFunc("POST /api/config/governor/litellm/test", s.handleGovernorLiteLLMTest)
	s.mux.HandleFunc("GET /api/config/governor/inference-auth", s.handleGovernorInferenceAuthGet)
	s.mux.HandleFunc("PUT /api/config/governor/inference-auth", s.handleGovernorInferenceAuthPut)
	s.mux.HandleFunc("GET /api/config/governor/gateways", s.handleGovernorGatewaysList)
	s.mux.HandleFunc("PUT /api/config/governor/gateways", s.handleGovernorGatewaysUpsert)
	s.mux.HandleFunc("DELETE /api/config/governor/gateways/{name}", s.handleGovernorGatewaysDelete)
	s.mux.HandleFunc("POST /api/config/governor/gateways/{name}/test", s.handleGovernorGatewaysTest)
	s.mux.HandleFunc("POST /api/config/governor/gateways/discover", s.handleGovernorGatewaysDiscover)
	s.registerOpenRouterRoutes()
	s.registerLinearAgentRoutes()
	s.registerSessionRoutes()
	s.mux.HandleFunc("GET /api/upstream-watch", s.handleUpstreamWatch)
	s.mux.HandleFunc("PUT /api/config/upstream-watch", s.handleUpstreamWatchConfigPut)
	s.mux.HandleFunc("POST /api/config/governor/agents", s.handleGovernorAddAgent)
	s.mux.HandleFunc("DELETE /api/config/governor/agents/{name}", s.handleGovernorRemoveAgent)
	s.mux.HandleFunc("PUT /api/config/governor/repos", s.handleGovernorRepos)
	// Access probe run when the Repos tab adds a new repo: verifies the hive's
	// GitHub App is installed on the new repo's org before the repo is accepted,
	// and hands back the correct per-forge install URL when it is not.
	s.mux.HandleFunc("POST /api/config/governor/repos/check-access", s.handleGovernorRepoCheckAccess)
	s.mux.HandleFunc("PUT /api/config/github", s.handleConfigGitHub)
	// Read-only inventory for the Forge App tab: every App credential this
	// spoke holds (active config + per-app-id PVC keys), fingerprints only.
	s.mux.HandleFunc("GET /api/config/github/forge-apps", s.handleConfigGitHubForgeApps)
	// Owner-facing webhook setup for the same tab: payload URL, events,
	// secret generation and App-side hook creation (hivecommons/hive#18017).
	s.registerGitHubWebhookSetupRoutes()
	// GitLab and Gitea webhook receivers and sign-in (hivecommons/hive#22087):
	// the receivers are public but secret-verified (api_forge_webhook.go),
	// the sign-in legs are public but state-verified (api_forge_oauth.go).
	s.registerForgeWebhookRoutes()
	s.registerForgeOAuthRoutes()

	s.mux.HandleFunc("GET /api/agents", s.handleAgentsList)
	s.mux.HandleFunc("POST /api/agents", s.handleAgentCreate)
	s.mux.HandleFunc("POST /api/agents/import", s.handleAgentImport)
	s.mux.HandleFunc("DELETE /api/agents/{name}", s.handleAgentDelete)

	s.mux.HandleFunc("GET /api/packs", s.handlePacksList)
	s.mux.HandleFunc("POST /api/packs/{level}/apply", s.handlePackApply)
	s.mux.HandleFunc("PUT /api/packs/level", s.handlePackSetLevel)

	// Operator-initiated refresh of the REPOSITORIES cards: re-enumerate
	// every watched repo's open issues/PRs now instead of waiting out the
	// governor's eval interval. Read-only — see handleReposRescan.
	s.mux.HandleFunc("POST /api/repos/rescan", s.handleReposRescan)
	s.mux.HandleFunc("GET /api/repos/rescan", s.handleReposRescanStatus)

	// Per-repo agent pause (#6203): quiet one repo without stopping the hive.
	// The repo travels in the request body, not the path, because a repos entry
	// may be an explicit cross-org reference ("laredo/cuga-agent") whose slash
	// cannot live in a single {repo} path value.
	s.mux.HandleFunc("POST /api/repos/pause", s.handleRepoPause)
	s.mux.HandleFunc("POST /api/repos/resume", s.handleRepoResume)
	s.mux.HandleFunc("POST /api/repos/auto-merge", s.handleRepoAutoMerge)
	s.mux.HandleFunc("POST /api/repos/open-prs", s.handleRepoOpenPRs)
	s.mux.HandleFunc("GET /api/repos/pauses", s.handleRepoPauses)
	s.mux.HandleFunc("GET /api/repos/merge-strategy", s.handleRepoMergeStrategyGet)
	s.mux.HandleFunc("POST /api/repos/merge-strategy", s.handleRepoMergeStrategySet)
	s.mux.HandleFunc("GET /api/repos/merge-lane", s.handleRepoMergeLaneGet)
	s.mux.HandleFunc("GET /api/repos/{owner}/{repo}/hold-permission", s.handleRepoHoldPermission)
	// Owner row actions are wrapped so the ledger behind the activity
	// monitor's ✓ badge remembers them (operator_actions.go).
	s.mux.HandleFunc("GET /api/repos/{owner}/{repo}/items/{number}", s.handleRepoItemDetail)
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/hold", s.recordOperatorAction(s.handleRepoItemHold))
	// Operator PR notifications (#25216): the owner's hive-wide switch and
	// tuning, each operator's own event preferences, and per-viewer follows.
	// The follow write goes through recordOperatorAction so Watch / Unwatch
	// land in the same activity ledger as the other row actions.
	s.mux.HandleFunc("GET /api/notifications/pr-events", s.handlePRNotificationEventsGet)
	s.mux.HandleFunc("PUT /api/notifications/pr-events", s.handlePRNotificationEventsPut)
	s.mux.HandleFunc("GET /api/notifications/pr-prefs", s.handlePRNotificationPrefsGet)
	s.mux.HandleFunc("PUT /api/notifications/pr-prefs", s.handlePRNotificationPrefsPut)
	s.mux.HandleFunc("GET /api/pr-follow", s.handlePRFollowGet)
	s.mux.HandleFunc("POST /api/pr-follow", s.recordOperatorAction(s.handlePRFollowPost))
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/sha-waiver", s.handleRepoItemSHAWaiver)
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/decision", s.recordOperatorAction(s.handleRepoItemDecision))
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/sentinel-confirm", s.recordOperatorAction(s.handleRepoItemSentinelConfirm))
	// Per-item maintainer notes shared across the hive's maintainers
	// (api_maintainer_notes.go); never written to GitHub.
	s.mux.HandleFunc("GET /api/notes", s.handleMaintainerNotesList)
	s.mux.HandleFunc("POST /api/notes", s.handleMaintainerNotesAdd)
	s.mux.HandleFunc("DELETE /api/notes/{id}", s.handleMaintainerNotesDelete)
	// Per-user Activity Monitor stars (api_stars.go); never written to GitHub.
	s.mux.HandleFunc("GET /api/stars", s.handleStarsList)
	s.mux.HandleFunc("PUT /api/stars", s.handleStarsSet)
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/decide-delegated", s.recordOperatorAction(s.handleRepoItemDecideDelegated))
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/issues/{number}/release", s.recordOperatorAction(s.handleRepoIssueRelease))
	s.mux.HandleFunc("GET /api/repos/{owner}/{repo}/items/{number}/decide-delegated", s.handleRepoItemDecideDelegatedStatus)
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/decide-delegated/plan", s.handleRepoItemDecideDelegatedPlan)
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/blocker/recheck", s.handleRepoItemBlockerRecheck)
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/blocker/handoff", s.handleRepoItemBlockerHandoff)
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/blocker/close-partial", s.handleRepoItemBlockerClosePartial)

	s.mux.HandleFunc("GET /api/acmm/evaluation", s.handleACMMEvaluation)
	s.mux.HandleFunc("POST /api/acmm/issue", s.handleACMMCreateIssue)
	s.mux.HandleFunc("GET /api/acmm/issues", s.handleACMMIssuePreview)
	s.mux.HandleFunc("POST /api/acmm/issues", s.handleACMMIssueBatch)
	s.mux.HandleFunc("GET /api/acmm-recommendation", s.handleACMMRecommendation)
	s.mux.HandleFunc("PUT /api/acmm-recommendation/repo-pin", s.handleACMMRepoPin)
	s.mux.HandleFunc("GET /api/hive-advice", s.handleHiveAdvice)
	s.mux.HandleFunc("GET /api/compliance/status", s.handleComplianceStatus)
	s.mux.HandleFunc("GET /api/compliance/posture", s.handleCompliancePosture)
	s.mux.HandleFunc("POST /api/compliance/posture/run", s.handleCompliancePostureRun)
	s.mux.HandleFunc("GET /api/compliance/posture/history", s.handleCompliancePostureHistory)
	s.mux.HandleFunc("GET /api/compliance/export", s.handleComplianceExport)
	s.mux.HandleFunc("GET /api/compliance/attestations", s.handleComplianceAttestations)
	s.mux.HandleFunc("POST /api/compliance/attestations", s.handleComplianceAttestationCreate)

	s.mux.HandleFunc("GET /api/config/sidebar", s.handleSidebarGet)
	s.mux.HandleFunc("PUT /api/config/sidebar", s.handleSidebarSet)
	s.mux.HandleFunc("GET /api/config/backends", s.handleBackends)
	s.mux.HandleFunc("PUT /api/config/backends", s.handleBackendsPolicyPut)
	s.mux.HandleFunc("PUT /api/config/classifier", s.handleClassifierSettingsPut)
	s.mux.HandleFunc("GET /api/inference/models/{backend}", s.handleInferenceModels)

	s.mux.HandleFunc("GET /api/knowledge", s.handleKnowledgeList)
	s.mux.HandleFunc("GET /api/knowledge/export", s.handleKnowledgeExport)
	s.mux.HandleFunc("GET /api/knowledge/search", s.handleKnowledgeSearch)
	s.mux.HandleFunc("GET /api/knowledge/toc", s.handleKnowledgeTOC)
	s.mux.HandleFunc("GET /api/knowledge/advisor/summary", s.handleKnowledgeAdvisorSummary)
	s.mux.HandleFunc("GET /api/knowledge/effective", s.handleKnowledgeEffective)
	s.mux.HandleFunc("GET /api/knowledge/entry/{id}", s.handleKnowledgeEntry)
	s.mux.HandleFunc("PUT /api/knowledge/entry/{id}/state", s.handleKnowledgeEntryState)
	s.mux.HandleFunc("POST /api/knowledge/cli-memory/drain-legacy", s.handleKnowledgeDrainLegacyMemory)
	// Anonymous, owner-switched, read-only MCP surface (#10615). POST only, no SSE stream; the handler answers a GET 405.
	s.mux.HandleFunc("GET /mcp/knowledge", s.handlePublicKnowledgeMCP)
	s.mux.HandleFunc("POST /mcp/knowledge", s.handlePublicKnowledgeMCP) // path == publicKnowledgeMCPPath
	s.mux.HandleFunc("GET /api/knowledge/public", s.handlePublicKnowledgeGet)
	s.mux.HandleFunc("PUT /api/knowledge/public", s.handlePublicKnowledgePut)
	s.mux.HandleFunc("GET /api/knowledge/health", s.handleKnowledgeHealth)
	s.mux.HandleFunc("GET /api/knowledge/stats", s.handleKnowledgeStats)
	s.mux.HandleFunc("GET /api/knowledge/graph", s.handleKnowledgeGraph)
	s.mux.HandleFunc("GET /api/knowledge/fact-history", s.handleFactHistory)
	s.mux.HandleFunc("POST /api/knowledge/create", s.handleKnowledgeCreate)
	s.mux.HandleFunc("POST /api/knowledge/import", s.handleKnowledgeImport)
	// Channels (user-writable local vaults). Registered under /channels rather
	// than /vaults so they don't collide with the GET /api/knowledge/{layer}
	// wildcard below. This is the import-target surface fixed in #3581.
	s.mux.HandleFunc("GET /api/knowledge/channels", s.handleKnowledgeChannelsList)
	s.mux.HandleFunc("POST /api/knowledge/channels", s.handleKnowledgeChannelCreate)
	s.mux.HandleFunc("POST /api/knowledge/promote", s.handleKnowledgePromote)
	s.mux.HandleFunc("GET /api/knowledge/subscriptions", s.handleKnowledgeSubsList)
	s.mux.HandleFunc("POST /api/knowledge/subscriptions", s.handleKnowledgeSubsAdd)
	s.mux.HandleFunc("DELETE /api/knowledge/subscriptions", s.handleKnowledgeSubsRemove)
	s.mux.HandleFunc("PUT /api/knowledge/{layer}/{slug}", s.handleKnowledgeUpdate)
	s.mux.HandleFunc("DELETE /api/knowledge/{layer}/{slug}", s.handleKnowledgeDelete)
	s.mux.HandleFunc("GET /api/knowledge/{layer}", s.handleKnowledgeLayer)
	s.mux.HandleFunc("GET /api/knowledge/{layer}/{slug}", s.handleKnowledgeFact)
	s.mux.HandleFunc("PUT /api/knowledge/enabled", s.handleKnowledgeToggle)
	s.mux.HandleFunc("GET /api/knowledge/bead-synthesizer", s.handleBeadSynthStatus)
	s.mux.HandleFunc("PUT /api/knowledge/bead-synthesizer/enabled", s.handleBeadSynthToggle)
	s.mux.HandleFunc("GET /api/knowledge/vaults", s.handleVaultsList)
	s.mux.HandleFunc("POST /api/knowledge/vaults", s.handleVaultsConnect)
	s.mux.HandleFunc("DELETE /api/knowledge/vaults", s.handleVaultsDisconnect)
	s.mux.HandleFunc("POST /api/knowledge/vaults/reindex", s.handleVaultsReindex)
	s.mux.HandleFunc("GET /api/knowledge/vaults/{name}/facts", s.handleVaultFacts)
	s.mux.HandleFunc("GET /api/config/knowledge/connectors", s.handleKnowledgeConnectorsGet)
	s.mux.HandleFunc("PUT /api/config/knowledge/connectors", s.handleKnowledgeConnectorsPut)
	s.mux.HandleFunc("GET /api/config/knowledge/connectors/status", s.handleKnowledgeConnectorsStatus)
	s.mux.HandleFunc("POST /api/config/knowledge/connectors/validate", s.handleKnowledgeConnectorsValidate)
	s.mux.HandleFunc("POST /api/config/knowledge/connectors/{name}/sync", s.handleKnowledgeConnectorsSync)
	s.mux.HandleFunc("GET /api/config/knowledge/agent-scopes", s.handleKnowledgeAgentScopesGet)
	s.mux.HandleFunc("PUT /api/config/knowledge/agent-scopes", s.handleKnowledgeAgentScopesPut)
	s.mux.HandleFunc("GET /api/config/knowledge/pipeline", s.handleKnowledgePipelineGet)
	s.mux.HandleFunc("PUT /api/config/knowledge/pipeline", s.handleKnowledgePipelinePut)
	s.mux.HandleFunc("GET /api/knowledge/git-sources", s.handleGitSourcesList)
	s.mux.HandleFunc("POST /api/knowledge/git-sources", s.handleGitSourcesConnect)
	s.mux.HandleFunc("DELETE /api/knowledge/git-sources", s.handleGitSourcesDisconnect)
	s.mux.HandleFunc("PUT /api/knowledge/git-sources", s.handleGitSourcesUpdate)
	s.mux.HandleFunc("POST /api/knowledge/obsidian/sync", s.handleObsidianSync)
	s.mux.HandleFunc("GET /api/knowledge/documents", s.handleDocumentsList)
	s.mux.HandleFunc("POST /api/knowledge/documents", s.handleDocumentsImport)
	s.mux.HandleFunc("GET /api/knowledge/documents/{slug}", s.handleDocumentGet)
	s.mux.HandleFunc("DELETE /api/knowledge/documents/{slug}", s.handleDocumentDelete)
	s.mux.HandleFunc("POST /api/knowledge/documents/{slug}/reimport", s.handleDocumentReimport)
	s.mux.HandleFunc("GET /api/knowledge/context7/search", s.handleContext7Search)
	s.mux.HandleFunc("POST /api/knowledge/cleanup-orphans", s.handleCleanupOrphans)

	s.mux.HandleFunc("GET /api/hive-id", s.handleHiveIDGet)
	s.mux.HandleFunc("PUT /api/hive-id", s.handleHiveIDSet)

	// The inception API was retired in favour of Inception (spek) sessions;
	// every former route answers 410 Gone for one release (inception_gone.go).
	s.mux.HandleFunc("POST /api/inception/start", s.handleInceptionGone)
	s.mux.HandleFunc("POST /api/inception/scan", s.handleInceptionGone)
	s.mux.HandleFunc("GET /api/inception/state", s.handleInceptionGone)
	s.mux.HandleFunc("POST /api/inception/questions", s.handleInceptionGone)
	s.mux.HandleFunc("POST /api/inception/answer", s.handleInceptionGone)
	s.mux.HandleFunc("POST /api/inception/facts", s.handleInceptionGone)
	s.mux.HandleFunc("GET /api/inception/scaffold", s.handleInceptionGone)
	s.mux.HandleFunc("POST /api/inception/approve", s.handleInceptionGone)
	s.mux.HandleFunc("POST /api/inception/reset", s.handleInceptionGone)
	s.mux.HandleFunc("GET /api/inception/ideation-facts", s.handleInceptionGone)
	s.mux.HandleFunc("GET /api/inception/download", s.handleInceptionGone)
	s.mux.HandleFunc("GET /api/inception/has-files", s.handleInceptionGone)
	s.mux.HandleFunc("PUT /api/inception/wiki-name", s.handleInceptionGone)
	s.mux.HandleFunc("POST /api/inception/import", s.handleInceptionGone)

	// Plan-review gate (Phase 2 planning intelligence). Mirrors /api/inception/*.
	// Phase 4 adds the issue entry point: mint an epic from a GitHub issue and
	// request its decomposition (the "Plan this issue" dashboard action).
	s.mux.HandleFunc("POST /api/plan/from-issue", s.handlePlanFromIssue)
	s.mux.HandleFunc("POST /api/plan/from-issue/design", s.handleDesignFromIssue)
	s.mux.HandleFunc("GET /api/plans", s.handlePlanList)
	s.mux.HandleFunc("GET /api/plan/{epicID}", s.handlePlanTree)
	s.mux.HandleFunc("POST /api/plan/{epicID}/approve", s.handlePlanApprove)
	s.mux.HandleFunc("POST /api/plan/{epicID}/design/approve", s.handlePlanDesignApprove)
	s.mux.HandleFunc("POST /api/plan/{epicID}/reject", s.handlePlanReject)
	s.mux.HandleFunc("POST /api/plan/{epicID}/child/{childID}", s.handlePlanChild)

	s.mux.HandleFunc("POST /api/chat", s.handleChat)
	s.mux.HandleFunc("GET /api/chat/messages", s.handleChatMessages)

	s.mux.HandleFunc("GET /api/nous/status", s.handleNousStatus)
	s.mux.HandleFunc("GET /api/nous/ledger", s.handleNousLedger)
	s.mux.HandleFunc("GET /api/nous/principles", s.handleNousPrinciples)
	s.mux.HandleFunc("POST /api/nous/approve", s.handleNousApprove)
	s.mux.HandleFunc("POST /api/nous/abort", s.handleNousAbort)
	s.mux.HandleFunc("POST /api/nous/promote", s.handleNousPromote)
	s.mux.HandleFunc("PUT /api/nous/mode", s.handleNousMode)
	s.mux.HandleFunc("PUT /api/nous/scope", s.handleNousScope)
	s.mux.HandleFunc("GET /api/nous/phase", s.handleNousPhase)
	s.mux.HandleFunc("PUT /api/nous/gate-decision", s.handleNousGateDecision)
	s.mux.HandleFunc("GET /api/nous/gate-pending", s.handleNousGatePending)
	s.mux.HandleFunc("POST /api/nous/gate-respond", s.handleNousGateRespond)
	s.mux.HandleFunc("GET /api/nous/gate-response", s.handleNousGateResponse)
	s.mux.HandleFunc("GET /api/nous/config", s.handleNousConfigGet)
	s.mux.HandleFunc("PUT /api/nous/config/goals", s.handleNousConfigGoals)
	s.mux.HandleFunc("PUT /api/nous/config/repos", s.handleNousConfigRepos)
	s.mux.HandleFunc("PUT /api/nous/config/output", s.handleNousConfigOutput)
	s.mux.HandleFunc("PUT /api/nous/config/fast-fail", s.handleNousConfigFastFail)
	s.mux.HandleFunc("PUT /api/nous/config/schedule", s.handleNousConfigSchedule)
	s.mux.HandleFunc("PUT /api/nous/config/controllables", s.handleNousConfigControllables)
	s.mux.HandleFunc("PUT /api/nous/config/principles", s.handleNousConfigPrinciples)
	s.mux.HandleFunc("DELETE /api/nous/principles/{id}", s.handleNousDeletePrinciple)
	s.mux.HandleFunc("POST /api/nous/artifacts/sync", s.handleNousArtifactSync)
	s.mux.HandleFunc("POST /api/nous/reset", s.handleNousReset)
	s.mux.HandleFunc("POST /api/nous/campaign/start", s.handleNousCampaignStart)
	s.mux.HandleFunc("GET /api/nous/campaigns", s.handleNousCampaignsList)
	s.mux.HandleFunc("POST /api/nous/campaigns", s.handleNousCampaignsCreate)
	s.mux.HandleFunc("PATCH /api/nous/campaigns/{id}", s.handleNousCampaignPatch)

	s.mux.HandleFunc("GET /api/beads", s.handleBeadsList)
	s.mux.HandleFunc("GET /api/beads/{agent}", s.handleBeadsList)
	s.mux.HandleFunc("POST /api/beads/{agent}", s.handleBeadsCreate)
	s.mux.HandleFunc("POST /api/beads/reset", s.handleBeadsReset)
	s.mux.HandleFunc("POST /api/beads/reset/{agent}", s.handleBeadsResetAgent)

	s.mux.HandleFunc("GET /api/auth/token", s.handleAuthToken)
	s.mux.HandleFunc("POST /api/auth/github-link/revoke", s.handleGitHubLinkRevoke)

	// Watchdog activity readout for the Health tab (#7254): the watchdog-*
	// audit actions in a trailing window, bucketed per day, plus per-agent
	// liveness — the data an Observe → Heal decision rests on.
	s.mux.HandleFunc("GET /api/watchdog/activity", s.handleWatchdogActivity)

	// PR review queue (#9590): every open PR in the governed repos, agent-
	// or contributor-authored, in one ranked order with the reasons for each
	// position. Read-only; paged like /api/v1/queue (#6537).
	s.mux.HandleFunc("GET /api/review/queue", s.handleReviewQueue)
	// Superseded PRs in the grace window (#11430): confirm the close now, or
	// keep the PR open so the supersession sweep never auto-closes it.
	s.mux.HandleFunc("POST /api/review/queue/{owner}/{repo}/{number}/superseded/close", s.handleReviewQueueSupersededClose)
	s.mux.HandleFunc("POST /api/review/queue/{owner}/{repo}/{number}/superseded/keep-open", s.handleReviewQueueSupersededKeepOpen)
	// Review pipeline (#11086): the same queue, one card per PR placed in its
	// review stage (unreviewed … approved) with reviewers, severity counts,
	// loop counter and next action. Read-only; paged like /api/review/queue.
	s.mux.HandleFunc("GET /api/review/pipeline", s.handleReviewPipeline)
	s.mux.HandleFunc("POST /api/review/pipeline/{owner}/{repo}/{number}/send-to-human", s.recordOperatorAction(s.handleReviewPipelineSendToHuman))
	// Review evidence (#11061): the per-PR evidence bundle as sealed on disk,
	// or zipped with the artifacts it references; owner/merger only.
	s.mux.HandleFunc("GET /api/review/evidence", s.handleReviewEvidence)
	s.mux.HandleFunc("GET /api/review/evidence/list", s.handleReviewEvidenceList)
	// Portfolio search (#14637): the spoke-local search index; owner or
	// maintainer only, 404 while the search index is disabled.
	s.mux.HandleFunc("GET /api/search", s.handleSearch)
	// Durable attempted-vs-blocked agent write counters (#12069); owner/merger only.
	s.mux.HandleFunc("GET /api/evidence/write-counters", s.handleWriteCounters)
	// Evidence summary (#12063): read-only aggregate over the bundles; never
	// consulted by any merge decision.
	s.mux.HandleFunc("GET /api/evidence/summary", s.handleEvidenceSummary)
	s.mux.HandleFunc("GET /api/repos/{owner}/{repo}/health", s.handleRepoHealth)
	s.mux.HandleFunc("GET /api/benchmarks/export", s.handleBenchmarksExport)
	// write_surface is a top-level Config field; the lane write allowlist
	// editor lives on the governor Security tab (#9587, api_config_write_surface.go).
	s.mux.HandleFunc("GET /api/config/write-surface", s.handleWriteSurfaceGet)
	s.mux.HandleFunc("PUT /api/config/write-surface", s.handleWriteSurfacePut)
	s.mux.HandleFunc("POST /api/runs/{key}/abandon", s.handleRunAbandon)
	// Settings → Compliance framework picker (#11080, api_compliance_settings.go).
	s.mux.HandleFunc("PUT /api/config/governor/compliance", s.handleComplianceFrameworksPut)
	// Settings → Features → Chat → Config assist toggle (#19979, api_chat_config_assist.go).
	s.mux.HandleFunc("GET /api/config/chat/config-assist", s.handleChatConfigAssistGet)
	s.mux.HandleFunc("PUT /api/config/chat/config-assist", s.handleChatConfigAssistPut)
	// Chat config assist card Dismiss (#19978, api_chat_config_proposal.go).
	s.mux.HandleFunc("POST /api/chat/config-proposals/{id}/decline", s.handleChatConfigProposalDecline)
	// Chat config assist card Undo (#19985, api_chat_config_apply.go): returns
	// the reverse proposal the card then applies like any other.
	s.mux.HandleFunc("POST /api/chat/config-proposals/{id}/undo", s.handleChatConfigProposalUndo)
	// Write-back containment (api_writeback.go): suppressed-write drill-down
	// and the sentinel findings held internally, written or not.
	s.mux.HandleFunc("GET /api/writeback/suppressed", s.handleWritebackSuppressed)
	s.mux.HandleFunc("GET /api/sentinel", s.handleSentinel)
	// Issues close-on-merge closed on a PR that left them open
	// (api_close_on_merge_audit.go): a read-only list to reopen by hand.
	s.mux.HandleFunc("GET /api/close-on-merge/wrong-closes", s.handleCloseOnMergeWrongCloses)
	// Sentinel release feedback (api_sentinel_refinements.go): the Security
	// tab's proposed rule refinements from recorded maintainer releases
	// (#22246, #22247). The confirm and revert mutations write
	// `sentinel.refinements` in hive.yaml; dismiss remembers the decision
	// next to the recorded releases.
	s.mux.HandleFunc("GET /api/sentinel/refinements", s.handleSentinelRefinementsGet)
	s.mux.HandleFunc("POST /api/sentinel/refinements/confirm", s.handleSentinelRefinementsConfirm)
	s.mux.HandleFunc("POST /api/sentinel/refinements/revert", s.handleSentinelRefinementsRevert)
	s.mux.HandleFunc("POST /api/sentinel/refinements/dismiss", s.handleSentinelRefinementsDismiss)
	// Merge-hotspot advisor (api_hotspots.go): files repeatedly touched by
	// concurrent PRs and the modularize issues filed for them.
	s.mux.HandleFunc("GET /api/hotspots", s.handleHotspots)
	// Knowledge connector status + manual sync (#11069, api_knowledge_connectors.go).
	s.registerKnowledgeConnectorRoutes()
	s.registerKnowledgeConnectorAuthRoutes()
	s.registerInboxRoutes()
	s.registerInboxRecordingRoutes()
	s.registerMeetingsRoutes()
	s.registerCompanionRoutes()
	s.registerCompanionTokenRoutes()
	s.registerMeetingsScheduleRoutes()
	s.registerCustomersRoutes()
	s.registerMeetingsPersonaRoutes()
	s.registerMeetingsModelRoutes()
	s.registerMeetingsEmailRoutes()
	s.mux.HandleFunc("POST /api/system-alerts/dismiss", s.handleSystemAlertDismiss)
	// Per-agent Variables tab (#11458, api_variables.go).
	s.registerAgentVariableRoutes()
	// Admin MCP diagnostic reads (#11943, api_diag.go).
	s.registerDiagRoutes()
	// Activity monitor row menu: Accept triage (api_repo_item_accept_triage.go).
	s.mux.HandleFunc("POST /api/repos/{owner}/{repo}/items/{number}/accept-triage", s.recordOperatorAction(s.handleRepoItemAcceptTriage))
	// "Let hive decide" settings, decisions.delegate (api_config_decisions_delegate.go).
	s.registerDecisionsDelegateRoutes()
	// Code scanning sweep settings, code_scanning (api_config_code_scanning.go).
	s.registerCodeScanningRoutes()
	// project.reference_repos editor on the Repos tab (#18136, api_config_reference_repos.go).
	s.mux.HandleFunc("GET /api/config/reference-repos", s.handleReferenceReposGet)
	s.mux.HandleFunc("PUT /api/config/reference-repos", s.handleReferenceReposPut)
	// repos.<repo>.parent_autoclose editor on the Repos tab (#19070, api_config_parent_autoclose.go).
	s.mux.HandleFunc("GET /api/config/repos/parent-autoclose", s.handleParentAutoCloseGet)
	s.mux.HandleFunc("PUT /api/config/repos/parent-autoclose", s.handleParentAutoClosePut)
	// review_feedback.rules.* editor on the Features tab (#19135, api_config_review_rules.go).
	s.mux.HandleFunc("GET /api/config/review-feedback/rules", s.handleReviewRulesGet)
	s.mux.HandleFunc("PUT /api/config/review-feedback/rules", s.handleReviewRulesPut)
	s.mux.HandleFunc("GET /api/config/review-feedback/retry", s.handleReviewRetryGet)
	s.mux.HandleFunc("PUT /api/config/review-feedback/retry", s.handleReviewRetryPut)
	// project.remote_write_identity on the same Settings section (#18516, api_config_remote_write_identity.go).
	s.mux.HandleFunc("PUT /api/config/reference-repos/write-identity", s.handleRemoteWriteIdentityPut)
	// The hive owner's GitHub identity for remote repos (#18197,
	// api_github_owner_identity.go): consent, status and disconnect.
	s.mux.HandleFunc("GET /api/github-owner-identity", s.handleOwnerIdentityGet)
	s.mux.HandleFunc("POST /api/github-owner-identity/start", s.handleOwnerIdentityStart)
	s.mux.HandleFunc("POST /api/github-owner-identity/poll", s.handleOwnerIdentityPoll)
	s.mux.HandleFunc("DELETE /api/github-owner-identity", s.handleOwnerIdentityDelete)
	// Write-only PAT rotation for PAT-mode hives (#19633,
	// api_github_token.go): status and replace, never read back.
	s.mux.HandleFunc("GET /api/github-token", s.handleGitHubTokenGet)
	s.mux.HandleFunc("PUT /api/github-token", s.handleGitHubTokenPut)
	// Owner-approved prompt/definition source repos (#18490,
	// api_config_prompt_sources.go).
	s.mux.HandleFunc("GET /api/config/prompt-sources", s.handlePromptSourcesGet)
	s.mux.HandleFunc("PUT /api/config/prompt-sources/owner-repos", s.handlePromptSourcesOwnerRepoPut)
	// Agents discovered in managed repos' .hive/agents/ (#18491,
	// api_repo_agents.go): list, approve, reject, rescan.
	s.registerRepoAgentRoutes()
	s.registerVersionContainsRoute()
	// Per-kick outcome record (#18916, api_kick_outcomes.go).
	s.registerKickOutcomeRoutes()
	// The merged ledger over a window (merged_prs_api.go).
	s.registerMergedPRsRoute()
	// What a pack level needs before applying it (#20520, api_packs.go).
	s.mux.HandleFunc("GET /api/packs/{level}/preflight", s.handlePackPreflight)
	// Input classifier outcome counts for the Input Defense card (#20765,
	// api_ioscan_classifier_outcomes.go).
	s.registerIoscanClassifierOutcomeRoutes()
	// Read-only session taint view (#20799, api_session_taint.go).
	s.registerSessionTaintRoutes()
	// Scanner config is a top-level Config field (Config.Scanner); its Settings
	// control sits beside the reviewer autoscale control on the Features tab.
	// Registered last so the api-reference citations below this block stay put.
	// See api_config_scanner.go (hivecommons/hive#21296).
	s.mux.HandleFunc("GET /api/config/scanner", s.handleScannerConfigGet)
	s.mux.HandleFunc("GET /api/config/model-preference", s.handleModelPreferenceGet)
	s.mux.HandleFunc("PUT /api/config/scanner", s.handleScannerConfigPut)
	// Restart the hive on its current image through the host bridge (#21686,
	// deployment_restart.go). Registered last for the same reason.
	s.registerHiveRestartRoutes()
	// Timed governor boost: start, stop and read (#21675,
	// api_governor_boost.go). Registered last for the same reason.
	s.registerGovernorBoostRoutes()
	// Per-repo path ignore list (#21574, api_repo_ignore_paths.go).
	// Registered last so the api-reference citations stay put.
	s.mux.HandleFunc("POST /api/repos/ignore-paths", s.handleRepoIgnorePaths)
	// CI cost per repo (#22642, api_ci_cost.go). Registered last for the
	// same reason.
	s.mux.HandleFunc("GET /api/ci-cost", s.handleCICost)
	s.mux.HandleFunc("GET /api/buzzsaw/panel", s.handleBuzzsawPanel)
	// Settings → Skills: the server-side /data/skills registry browser and
	// editor, because a hosted user has no PVC access to the directory
	// (#22797, api_config_skills.go). Registered last so the api-reference
	// citations stay put.
	s.registerSkillsRoutes()
	// Widget surface (RFC #22969 S-51) and the PWA manifest (S-19).
	// Registered last so the api-reference citations stay put.
	s.mux.HandleFunc("GET /api/widget/skin", s.handleWidgetSkin)
	// Each shipped widget's own source, for its in-place self-update. Read-only
	// and widget-token admitted like the panels below; the name is a closed
	// allowlist (ubersichtwidget.Known), so it never reaches the filesystem.
	s.mux.HandleFunc("GET /api/widget/source/{name}", s.handleWidgetSource)
	s.mux.HandleFunc("GET /api/widget/export", s.handleWidgetExport)
	// Focused desktop widgets (RFC #22969 S-51 follow-up): one aggregate panel
	// each, read-only and token-authenticated like the summary and the skin.
	s.mux.HandleFunc("GET "+widgetActivityPath, s.handleWidgetActivity)
	s.mux.HandleFunc("GET "+widgetCostPath, s.handleWidgetCost)
	s.mux.HandleFunc("GET "+widgetGovernorPath, s.handleWidgetGovernor)
	s.mux.HandleFunc("GET "+widgetContributorsPath, s.handleWidgetContributors)
	// The customers panel answers only to the customers role gate (owner,
	// merger, read-write); every other role gets its empty fallback.
	s.mux.HandleFunc("GET "+widgetCustomersPath, s.handleWidgetCustomersRoleGated)
	s.mux.HandleFunc("GET "+widgetActivityDetailPath, s.handleWidgetActivityDetail)
	// The manifest is served with the display member resolved from
	// dashboard.pwa_display; the exact path wins over the static "GET /"
	// file server, and it is not an /api/ path, so the OpenAPI parity scan
	// ignores it like the other page routes.
	s.mux.HandleFunc("GET /manifest.webmanifest", s.handleManifestWebmanifest)
	// Linux widget keys (#23679): owner-only list and revoke of the named,
	// per-widget keys the Linux widget export creates. Registered last so the
	// api-reference citations stay put.
	s.mux.HandleFunc("GET /api/widget/keys", s.handleWidgetKeysList)
	s.mux.HandleFunc("DELETE /api/widget/keys/{id}", s.handleWidgetKeyRevoke)
	// Security advisory counts for the account menu (#24076): counts by
	// state only, cached 15 minutes in the GitHub client.
	s.mux.HandleFunc("GET /api/security-advisories", s.handleSecurityAdvisories)
	// Reviewer headroom and throttle state (#24895): read-only, aggregates only.
	s.mux.HandleFunc("GET /api/review/capacity", s.handleReviewCapacity)
	// External review verdict (a ClankeR on an operator's laptop): a
	// server-verified GitHub identity under a review.external_verdicts grant
	// records one perspective verdict for one PR head, through the same
	// recording path and counter a resident verdict uses. Under
	// /api/contribute so the middleware admits the bearer-token caller; the
	// handler authenticates and fails closed. Registered last so the
	// api-reference citations stay put.
	s.mux.HandleFunc("POST /api/contribute/review-verdict", s.workerRoute(s.handleContributeReviewVerdict))
	// Budget pace and the pace offload recommendation (#24945,
	// api_governor_budget_pace.go). Registered last so the api-reference
	// citations stay put.
	s.registerGovernorBudgetPaceRoutes()
	// Single-PR read for an off-pod Clanker reviewer: the PR's metadata,
	// changed files with their patch hunks and the head's check summary,
	// served through the hive's own App credential so a review turn does not
	// spend the shared GitHub budget on `gh pr view`, `gh pr diff` and
	// `gh pr checks` (api_contribute_pr_read.go). Same Clanker reviewer gate
	// as the review queue, plus the repo-scoped reviewer grant. Registered at
	// the tail so the api-reference citations stay put.
	s.mux.HandleFunc("GET /api/contribute/pr-read", s.handleContributePRRead)
	// External worker presence: a Clanker running any
	// agent role WITHOUT a relay socket announces its instance and active
	// items so "All agents" can list it. Same server-resolved identity and
	// localClankerGate as role-work; DISPLAY ONLY, never a relay or a claim.
	// GET is the read-only view of live workers and granted roles with no
	// runner. Registered last so the api-reference citations stay put.
	s.mux.HandleFunc("POST /api/contribute/worker-presence", s.workerRoute(s.handleExternalWorkerPresence))
	s.mux.HandleFunc("GET /api/contribute/worker-presence", s.workerRoute(s.handleExternalWorkerPresenceList))
	// The All agents inspector's owner actions on a not-authorized Clanker
	// row (Authorize / Block): writes hub.clanker_agent_grants through the
	// same config path the governor hub settings use, and refuses the live
	// runner on a block. Owner-only (requireOwnerRole inside).
	s.mux.HandleFunc("POST /api/contribute/clanker-grant", s.handleContributeClankerGrant)
	// GET on the verdict path is the capability probe the off-pod reviewer
	// client (bin/hive-review-verdict.sh) sends before it delivers
	// perspectives one at a time: it names the protocol options the route
	// honours (post_comment) and reads nothing, so a client facing an older
	// hive falls back to its single combined submission instead of learning
	// the gap by posting one comment per perspective. Registered last so the
	// api-reference citations stay put.
	s.mux.HandleFunc("GET /api/contribute/review-verdict", s.handleContributeReviewVerdictCapabilities)
	// Token-metering source settings, tokens.source (api_config_tokens_source.go).
	s.registerTokensSourceRoutes()
	s.mux.HandleFunc("GET /api/repos/{owner}/{repo}/items/{number}/provenance", s.handleRepoItemProvenance)
	// Prepares a feedback report and stores nothing. Kept at the end so the
	// api.go line numbers cited in src/docs/api-reference do not shift.
	s.mux.HandleFunc("POST /api/feedback/prepare", s.handleFeedbackPrepare)
	s.registerWorkFlowRoutes()
	// Flow worker health (hivecommons/hive#28746): one line for the Flow
	// panel's Details — live workers by role from the roster, the CI queue
	// from governor.ci_pressure, and the worker autoscaler's
	// wanted/ready/eviction report. The GET is display-only; the POST under
	// /api/contribute is the autoscaler's report, authenticated and gated
	// per role like a worker presence heartbeat, plus the hive owner.
	// Registered last so the api-reference citations stay put.
	s.mux.HandleFunc("GET /api/flow-worker-health", s.handleFlowWorkerHealth)
	s.mux.HandleFunc("POST /api/contribute/worker-fleet-report", s.workerRoute(s.handleWorkerFleetReport))
	// The widget export's POST spelling (#28844): minting a widget token
	// rotates the hive's single token, so the account-menu export dialog
	// sends a POST, not a read. The GET route above stays registered for
	// API clients. Registered last so the api-reference citations stay put.
	s.mux.HandleFunc("POST /api/widget/export", s.handleWidgetExport)
	// How producers are spread over the repositories (hivecommons/hive#28991).
	// Registered last so the api-reference citations stay put.
	s.mux.HandleFunc("GET /api/producers/repo-weights", s.handleProducerRepoWeights)
	// Hive News (#28901). Registered last so the api-reference citations stay put.
	registerHiveNewsRoutes(s)
	s.mux.HandleFunc("PUT /api/config/governor/producer-repo-weighting", s.handleProducerRepoWeightingPut)
	// Standing rules the owner can accept (hivecommons/hive#28824). The
	// listing is the owner's page for proposals, accepted rules and what
	// observe mode would propose; the three mutations are the owner's
	// accept, decline and one-click remove. Registered last so the
	// api-reference citations stay put.
	s.mux.HandleFunc("GET /api/adjudicator/standing-rules", s.handleStandingRulesList)
	s.mux.HandleFunc("POST /api/adjudicator/standing-rules/{id}/accept", s.handleStandingRuleAccept)
	s.mux.HandleFunc("POST /api/adjudicator/standing-rules/{id}/decline", s.handleStandingRuleDecline)
	s.mux.HandleFunc("POST /api/adjudicator/standing-rules/{id}/remove", s.handleStandingRuleRemove)
}

var (
	versionHash  = "unknown"
	versionShort = "unknown"
	// versionBranch is the branch this binary was built from (ldflags via
	// cmd/hive). The self-version check compares against the tip of THIS
	// branch — a spoke running v3 must not be told it is "behind" v2.
	versionBranch = "unknown"
	// versionChannel is the release channel the Deployment image tracks, ""
	// when not channel-delivered (see SetReleaseChannel).
	versionChannel = ""
	// versionImageSource uses the existing cached Deployment lookup on each
	// poll, allowing a failed initial read to recover after its cache expires.
	versionImageSource func() string
	// versionPendingChannel is the channel the owner most recently selected via
	// POST /api/release-channel; cleared once the observed image tag matches.
	versionPendingChannelMu sync.Mutex
	versionPendingChannel   = ""
	// selfDeploymentImageForDashboard reads the Deployment image through the
	// injected source (SetDeploymentImageSource) so pkg/dashboard stays free of
	// pkg/hub. A var so tests can substitute a fixed image ref.
	selfDeploymentImageForDashboard = func() string {
		if versionImageSource == nil {
			return ""
		}
		return versionImageSource()
	}
	selfDeploymentImageSourceForDashboard = func() string {
		return spoke.SelfDeploymentImageSource()
	}
)

// defaultUpstreamBranch is the fallback branch for the self-version check
// when the build did not inject a branch (e.g. local `go run`), and for the
// clone command on the contribute onboarding page.
//
// v4, not v2: v2 is no longer maintained, so a build with no injected branch
// was comparing itself against — and telling contributors to clone — a branch
// that no longer receives the code this binary is built from. This is the same
// stale-constant defect upgradeBranchOrDefault documents in pkg/hub, where a
// hardcoded "v2" default resolved upgrade targets against a foreign branch.
const defaultUpstreamBranch = "v4"

func SetGitVersion(hash, short string) {
	versionHash = hash
	versionShort = short
}

// BuildInfo returns the hive version and full commit the dashboard version
// endpoint reports, for other packages that need to stamp them (kick logs).
func BuildInfo() (version, commit string) {
	version, _ = fleetReportBuildInfo()
	return version, versionHash
}

// SetGitBranch records the branch the running binary was built from so the
// version check and Upgrade affordance compare against the right upstream.
func SetGitBranch(branch string) {
	versionBranch = branch
}

// SetReleaseChannel records the release channel this spoke's Deployment image
// tracks ("stable"/"candidate"/"edge"), or "" when it tracks a branch tag or
// SHA pin. Display-only: the navbar badge shows "stable (v4)" instead of the
// bare built-from branch. The upstream comparison logic is untouched — the
// binary is still a build of versionBranch.
func SetReleaseChannel(channel string) {
	versionChannel = channel
}

func setPendingReleaseChannel(channel string) {
	versionPendingChannelMu.Lock()
	versionPendingChannel = channel
	versionPendingChannelMu.Unlock()
}

func pendingReleaseChannel(observed string) string {
	versionPendingChannelMu.Lock()
	defer versionPendingChannelMu.Unlock()
	if versionPendingChannel != "" && versionPendingChannel == observed {
		versionPendingChannel = ""
	}
	return versionPendingChannel
}

// upstreamBranch returns the branch to compare against for the self-version
// check: the build's own branch when known, else defaultUpstreamBranch.
func upstreamBranch() string {
	if versionBranch != "" && versionBranch != "unknown" {
		return versionBranch
	}
	return defaultUpstreamBranch
}

func jsonResponse(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(data); err != nil {
		logEncodeFailure("jsonResponse encode failed", err)
	}
}

// isClientDisconnect reports a write error caused by the client going away
// (broken pipe, reset, cancelled request, handler timeout): an expected
// condition on a dashboard behind probes and restarts, not a hive defect.
func isClientDisconnect(err error) bool {
	return errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) ||
		errors.Is(err, http.ErrHandlerTimeout) || errors.Is(err, io.ErrClosedPipe)
}

// logEncodeFailure logs client disconnects at DEBUG and genuine encode
// failures at WARN.
func logEncodeFailure(msg string, err error) {
	if isClientDisconnect(err) {
		slog.Debug(msg+" (client disconnected)", "error", err)
		return
	}
	slog.Warn(msg, "error", err)
}

func jsonError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "error": msg}); err != nil {
		logEncodeFailure("jsonError encode failed", err)
	}
}

// jsonStatusResponse writes a JSON body under an explicit status code.
//
// The Content-Type MUST be set before WriteHeader — writing the status first
// freezes the header map, and a JSON body served without its content type is
// exactly what the dashboard's postJSON guard (#5301/#5306) treats as an
// intermediary's HTML error page. Getting this backwards on the kick endpoint
// would turn a healthy 202 into a reported failure, which is the whole class
// of bug #5325 is about.
func jsonStatusResponse(w http.ResponseWriter, code int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		logEncodeFailure("jsonStatusResponse encode failed", err)
	}
}

func okResponse(w http.ResponseWriter, extra map[string]string) {
	result := map[string]interface{}{"ok": true}
	for k, v := range extra {
		result[k] = v
	}
	jsonResponse(w, result)
}

// resolveAgentParam resolves an agent path parameter (name or ID) to the
// canonical YAML key (name). Returns the resolved name.
func (s *Server) resolveAgentParam(nameOrID string) string {
	if s.deps != nil && s.deps.AgentMgr != nil {
		return s.deps.AgentMgr.ResolveAgent(nameOrID)
	}
	return nameOrID
}

func (s *Server) refreshAfterMutation() {
	s.refreshAfterMutationSeq()
}

// refreshAfterMutationSeq bumps the mutation epoch (so any in-flight snapshot
// rebuild that started before this mutation is dropped at publish, #4348),
// kicks an async rebuild, and returns the minimum StatusSeq of snapshots
// guaranteed to reflect the mutation. Handlers whose UI patches the DOM
// optimistically should return that floor to the frontend.
func (s *Server) refreshAfterMutationSeq() uint64 {
	floor := s.noteStatusMutation()
	if s.deps != nil && s.deps.RefreshFunc != nil {
		go s.deps.RefreshFunc()
	}
	return floor
}

func (s *Server) persistAfterMutation() {
	if s.deps != nil && s.deps.PersistFunc != nil {
		go s.deps.PersistFunc()
	}
}

func (s *Server) refreshAndPersist() {
	s.refreshAndPersistSeq()
}

// refreshAndPersistSeq is refreshAndPersist returning the post-mutation
// StatusSeq floor (see refreshAfterMutationSeq).
func (s *Server) refreshAndPersistSeq() uint64 {
	floor := s.refreshAfterMutationSeq()
	s.persistAfterMutation()
	return floor
}

// saveConfig persists the in-memory config to disk, skipping the next
// watcher reload to prevent the watcher from overwriting concurrent
// in-memory mutations with a stale file read.
func (s *Server) saveConfig() error {
	if s.deps == nil || s.deps.Config == nil || s.deps.Config.SourcePath == "" {
		return nil
	}
	return s.saveConfigWith(s.deps.Config.Save)
}

// errNoConfigSource is what saveConfigStrict reports for a hive whose config
// has no source path: saveConfig would silently skip the write and the change
// would live only in memory until the next restart or reload (#19847).
var errNoConfigSource = errors.New("this hive has no writable config source, so the change would be lost on restart")

// saveConfigStrict is saveConfig for handlers that report the save to the
// caller. Unlike saveConfig it refuses a config with no source path instead
// of reporting success, and it returns the HTTP status for the failure: 409
// when there is nothing writable to save to, 500 when the write failed. The
// caller rolls back its in-memory change on any error.
func (s *Server) saveConfigStrict() (int, error) {
	if s.deps == nil || s.deps.Config == nil || s.deps.Config.SourcePath == "" {
		return http.StatusConflict, errNoConfigSource
	}
	if err := s.saveConfigWith(s.deps.Config.Save); err != nil {
		return http.StatusInternalServerError, err
	}
	return http.StatusOK, nil
}

func (s *Server) saveConfigWith(save func() error) error {
	if s.deps.SkipReloadFunc != nil {
		s.deps.SkipReloadFunc()
	}
	if err := s.noteSettingsSave(save()); err != nil { // settings_write_guard.go (#27678)
		return err
	}
	if s.deps.Governor != nil {
		s.deps.Governor.UpdateConfig(s.deps.Config.Governor)
		// The dashboard can add or remove repos, which moves every scaled
		// default threshold (#3498). Without this, a repo change would not
		// reach the governor until the next process restart.
		s.deps.Governor.SetRepoCount(s.deps.Config.Project.RepoCount())
	}
	return nil
}

func (s *Server) persistOnly() {
	if s.deps != nil && s.deps.PersistFunc != nil {
		s.deps.PersistFunc()
	}
}

func (s *Server) refreshAsync() {
	if s.deps != nil && s.deps.RefreshFunc != nil {
		s.deps.RefreshFunc()
	}
}

const maxDecodeBodyBytes = 1 << 20

func decodeBody(r *http.Request, v interface{}) error {
	defer closeHTTPBody(r.Body)
	r.Body = http.MaxBytesReader(nil, r.Body, maxDecodeBodyBytes)
	return decodeSettingsBody(r, v, json.NewDecoder(r.Body)) // notes unknown fields of a settings write (#27678)
}

// htmlTagPattern matches HTML/XML tags for sanitization.
var htmlTagPattern = regexp.MustCompile(`<[^>]*>`)

// sanitizeString strips HTML tags and env var placeholders from user input
// to prevent stored XSS and environment variable injection on config reload.
func sanitizeString(s string) string {
	s = strings.TrimSpace(htmlTagPattern.ReplaceAllString(s, ""))
	s = envVarEscapePattern.ReplaceAllString(s, "")
	return s
}

// stringField extracts a string value from a decoded JSON object, returning ""
// when the key is missing or not a string.
func stringField(m map[string]interface{}, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

var envVarEscapePattern = regexp.MustCompile(`\$\{[^}]*\}`)

var tokenRedactor = regexp.MustCompile(`(ghp_|gho_|ghs_|ghu_|ghr_|github_pat_)[A-Za-z0-9_]{10,}`)

func redactTokensInLine(s string) string {
	return tokenRedactor.ReplaceAllStringFunc(s, func(m string) string {
		if len(m) > 7 {
			return m[:7] + "***REDACTED***"
		}
		return "***REDACTED***"
	})
}

func sanitizeFilenameComponent(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, s)
}

func (s *Server) handleRole(w http.ResponseWriter, r *http.Request) {
	role := r.Header.Get("X-Hive-Role")
	user := r.Header.Get("X-Hive-User")
	var linkedLogin string
	if sess := s.sessionFromRequest(r); sess != nil {
		// Live allowlist role, never the role frozen into the session at login
		// (session_live_role.go): this endpoint drives what the UI believes the
		// user may do, so a Manage Access grant/downgrade must show up here the
		// moment the heartbeat delivers it — the same rule authenticate applies
		// to every gated request. A revoked session reports no identity.
		if live, ok := s.liveSessionRole(sess); ok {
			user = sess.Username
			role = live
			linkedLogin = sess.activeGitHubLogin(time.Now())
		}
	}
	if role == "" {
		role = "owner"
	}
	resp := map[string]string{
		"role": role,
		"user": user,
		// The queue label is server-configured, so the dashboard must be told
		// it rather than hard-coding a name that a hive may have changed.
		"automerge_label": s.autoMergeLabel(),
		// The sentinel alert label is configurable (sentinel.label); every
		// role needs it so Projects cards can draw flagged PRs red.
		"sentinel_label": s.sentinelLabel(),
	}
	// Keep the viewer's GitHub identity off the shared Activity monitor payload.
	if linkedLogin != "" {
		w.Header().Set("Cache-Control", "private, no-store")
		resp["github_login"] = linkedLogin
	}
	// display_name is the human name for an opaque OIDC identity key
	// ("ibmid:5500…"), delivered by the hub heartbeat (AuthorizedUserNames).
	// Purely cosmetic — the header chip shows it; every auth decision stays on
	// the raw user key. Absent when unknown; the UI falls back to the key.
	if dn := s.authorizedDisplayName(user); dn != "" && dn != user {
		resp["display_name"] = dn
	}
	jsonResponse(w, resp)
}

// authorizedDisplayName looks up the hub-delivered cosmetic display name for
// an identity key. Nil-safe: /api/role is served before deps are required.
func (s *Server) authorizedDisplayName(user string) string {
	if s == nil || s.deps == nil || s.deps.Config == nil || user == "" {
		return ""
	}
	return strings.TrimSpace(s.deps.Config.Dashboard.AuthorizedUserNames[user])
}

// autoMergeLabel reports the configured queue label. /api/role is served
// before GitHub credentials are required, so deps and the client may both be
// nil here even though handleQueuePRAutoMerge rejects that state outright.
func (s *Server) autoMergeLabel() string {
	if s == nil || s.deps == nil {
		return github.AutoMergeQueuedLabel
	}
	return s.deps.GHClient.AutoMergeLabel()
}

func (s *Server) sentinelLabel() string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.DefaultSentinelLabel
	}
	return s.deps.Config.Sentinel.LabelOrDefault()
}

// hiveSupersedingAutoMerge is the live hive-superseding auto-merge switch
// (config.HiveSupersedingAutoMergeConfig; nil config = on).
func (s *Server) hiveSupersedingAutoMerge() bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return true
	}
	return s.deps.Config.AutoMerge.HiveSuperseding.AutoMergeEnabled()
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	evalHistoryResponse(w, r, s.historyPayload())
}

// historyPayload is the /api/history body: the live eval history, prefixed by
// the seeded sparkline history when one exists. Shared with the read-only
// widget summary so both report the same series.
func (s *Server) historyPayload() any {
	history := s.deps.Governor.EvalHistory()

	seedData, err := os.ReadFile("/data/sparkline-history.json")
	if err == nil {
		var seed []json.RawMessage
		if json.Unmarshal(seedData, &seed) == nil && len(seed) > 0 {
			liveData, err := json.Marshal(history)
			if err != nil {
				return history
			}
			var liveEntries []json.RawMessage
			if json.Unmarshal(liveData, &liveEntries) != nil {
				return history
			}
			return append(seed, liveEntries...)
		}
	}

	return history
}

func (s *Server) handleTrends(w http.ResponseWriter, r *http.Request) {
	const hoursPerDay = 24
	const hoursPerWeek = 168

	rangeParam := r.URL.Query().Get("range")
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))

	const maxTrendHours = 720 // 30 days
	switch rangeParam {
	case "week":
		hours = hoursPerWeek
	case "day":
		hours = hoursPerDay
	default:
		if hours <= 0 {
			hours = hoursPerDay
		} else if hours > maxTrendHours {
			hours = maxTrendHours
		}
	}

	cutoff := time.Now().Add(-time.Duration(hours) * time.Hour)

	evals := s.deps.Governor.EvalHistory()
	filtered := make([]interface{}, 0)
	for _, e := range evals {
		if e.Timestamp > cutoff.UnixMilli() {
			filtered = append(filtered, e)
		}
	}

	// Include token sparkline history within the requested time range
	allTokenHistory := s.TokenSparklineHistory()
	tokenFiltered := make([]TokenSparklineEntry, 0)
	cutoffMs := cutoff.UnixMilli()
	for _, entry := range allTokenHistory {
		if entry.Timestamp > cutoffMs {
			tokenFiltered = append(tokenFiltered, entry)
		}
	}

	jsonResponse(w, map[string]interface{}{
		"evals":        filtered,
		"tokenHistory": tokenFiltered,
	})
}

func (s *Server) handleTimeline(w http.ResponseWriter, r *http.Request) {
	kicks := s.deps.Governor.KickHistory()

	evals := s.deps.Governor.EvalHistory()
	type timelineMode struct {
		T    int64  `json:"t"`
		Mode string `json:"mode"`
	}
	modes := make([]timelineMode, 0, len(evals))
	for _, e := range evals {
		modes = append(modes, timelineMode{
			T:    e.Timestamp,
			Mode: strings.ToLower(string(e.Mode)),
		})
	}

	seedData, err := os.ReadFile("/data/sparkline-history.json")
	if err == nil {
		var seed []json.RawMessage
		if json.Unmarshal(seedData, &seed) == nil && len(seed) > 0 {
			var seedModes []timelineMode
			for _, raw := range seed {
				var entry struct {
					T       int64  `json:"t"`
					GovMode string `json:"govMode"`
				}
				if json.Unmarshal(raw, &entry) == nil && entry.T > 0 {
					m := strings.ToLower(entry.GovMode)
					if m == "" {
						m = "idle"
					}
					seedModes = append(seedModes, timelineMode{T: entry.T, Mode: m})
				}
			}
			modes = append(seedModes, modes...)
		}
	}

	// If eval-based modes are empty, fall back to explicit mode history
	// so the timeline always shows at least the startup mode.
	if len(modes) == 0 {
		modeChanges := s.deps.Governor.ModeHistory()
		for _, mc := range modeChanges {
			modes = append(modes, timelineMode{
				T:    mc.Timestamp.UnixMilli(),
				Mode: strings.ToLower(string(mc.To)),
			})
		}
	}

	jsonResponse(w, map[string]interface{}{
		"kicks": kicks,
		"modes": modes,
	})
}

// lifecycleTimelineOnce/lifecycleStore back the lazily-constructed lifecycle
// timeline Store. Lazy construction keeps the zero-value Server valid (no
// constructor change) and keeps memory bounded via timeline.MaxJourneys.
//
// The store is fed by real producers now (#5656): the governor eval loop
// (enumerated, kicked), the scheduler's classifier (classified), the
// attribution audit sink + PR-opened hook (pr_opened, merged) and the
// escalation sweep (blocked) — see cmd/hive/lifecyclewire.go.
var (
	lifecycleTimelineOnce sync.Once
	lifecycleStore        *timeline.Store
)

// LifecycleTimeline returns the process-wide lifecycle timeline Store,
// constructing it on first use. Never returns nil.
func (s *Server) LifecycleTimeline() *timeline.Store {
	lifecycleTimelineOnce.Do(func() {
		lifecycleStore = timeline.NewStore()
	})
	return lifecycleStore
}

// EnableLifecyclePersistence loads previously persisted lifecycle journeys
// from path and turns on atomic re-persistence, so a pod restart no longer
// zeroes the panel's merged/blocked history (#5656). Call once at startup,
// before the governor starts recording; mirrors EnableSessionPersistence.
func (s *Server) EnableLifecyclePersistence(path string) {
	if err := s.LifecycleTimeline().EnablePersistence(path, s.logger); err != nil && s.logger != nil {
		s.logger.Warn("lifecycle timeline persistence unavailable — journeys reset on restart",
			"path", path, "error", err)
	}
}

// lifecycleTimelineDefaultLimit bounds how many journeys the
// /api/lifecycle-timeline endpoint returns by default when the caller does not
// pass ?limit=.
const lifecycleTimelineDefaultLimit = 200

// handleLifecycleTimeline serves the issue→PR lifecycle journeys plus derived
// fleet health as JSON. It is additive and read-only; an empty store yields
// empty arrays (never null), so the dashboard can render unconditionally.
//
// Query params:
//
//	limit  — max journeys to return (default lifecycleTimelineDefaultLimit)
//	window — fleet-health look-back, in minutes (default timeline.DefaultFleetWindow)
func (s *Server) handleLifecycleTimeline(w http.ResponseWriter, r *http.Request) {
	limit := lifecycleTimelineDefaultLimit
	if v := strings.TrimSpace(r.URL.Query().Get("limit")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}

	var window time.Duration // zero → timeline.DefaultFleetWindow
	if v := strings.TrimSpace(r.URL.Query().Get("window")); v != "" {
		if mins, err := strconv.Atoi(v); err == nil && mins > 0 {
			window = time.Duration(mins) * time.Minute
		}
	}

	store := s.LifecycleTimeline()
	dto := store.Snapshot(limit, window)
	if level := s.lifecycleACMMLevel(); level > 0 {
		dto.Journeys = filterJourneysByACMMLevel(dto.Journeys, level)
		// Re-derive fleet counts over the FULL filtered journey set (not the
		// limit-truncated one) so the counters match what the level may see.
		dto.Fleet = timeline.DeriveFleetHealth(filterJourneysByACMMLevel(store.Journeys(0), level), window)
	}
	// Defensive nil-guard: Snapshot already guarantees a non-nil slice, but
	// keep the endpoint's array-always contract explicit.
	if dto.Journeys == nil {
		dto.Journeys = []timeline.Journey{}
	}
	jsonResponse(w, dto)
}

func (s *Server) lifecycleACMMLevel() int {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return 0
	}
	return detectACMMLevel(s.deps.Config)
}

// filterJourneysByACMMLevel drops journeys whose most recent agent is not
// available at the given maturity level (the operability agents below L5).
// Journeys with no agent yet (enumerated/classified only) always pass.
func filterJourneysByACMMLevel(journeys []timeline.Journey, level int) []timeline.Journey {
	filtered := make([]timeline.Journey, 0, len(journeys))
	for _, j := range journeys {
		if crux.AgentAvailableAtACMMLevel(j.Agent, level) {
			filtered = append(filtered, j)
		}
	}
	return filtered
}

func (s *Server) handleWidget(w http.ResponseWriter, r *http.Request) {
	state := s.deps.Governor.GetState()

	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()

	agents := []map[string]any{}
	running := 0
	paused := 0
	busy := 0
	frontendAgents := []FrontendAgent(nil)
	if status != nil {
		frontendAgents = status.Agents
	} else {
		frontendAgents = buildAgents(s.deps.AgentMgr.AllStatuses(), s.deps.Config, state)
	}
	for _, a := range frontendAgents {
		if a.State == "running" {
			running++
		}
		if a.Paused || a.State == "paused" {
			paused++
		}
		if strings.TrimSpace(a.Busy) != "" {
			busy++
		}
		agents = append(agents, map[string]any{
			"name":       a.Name,
			"display":    nonEmpty(a.DisplayName, a.Name),
			"state":      a.State,
			"paused":     a.Paused || a.State == "paused",
			"busy":       a.Busy,
			"next_kick":  a.NextKick,
			"nextKick":   a.NextKick,
			"nextKickAt": a.NextKickAt,
			"nextKickIn": a.NextKickIn,
		})
	}

	openIssues, openPRs := state.QueueIssues, state.QueuePRs
	acmmLevel := 0
	if s.deps != nil && s.deps.Config != nil {
		acmmLevel = s.deps.Config.ACMMLevelOrZero()
	}
	if status != nil {
		openIssues, openPRs = 0, 0
		acmmLevel = status.ACMMLevel
		for _, repo := range status.Repos {
			openIssues += len(repo.ActionableIssues)
			openPRs += len(repo.OpenPrs)
		}
	}
	governorSummary := map[string]any{"mode": state.Mode}
	if status != nil {
		governorSummary["nextKick"] = status.Governor.NextKick
		governorSummary["nextKickAt"] = status.Governor.NextKickAt
		governorSummary["nextKickIn"] = status.Governor.NextKickIn
	}

	throughput := PRThroughput{Hours: 168, Source: "audit"}
	if s.audit != nil {
		throughput = buildPRThroughputWindow(qualifyPRThroughputEntries(prThroughputEntries(s.audit), s.mergedRepoQualifier()), time.Now().UTC(), 168, "", prThroughputRoleMerged)
	}

	breakerEngaged := false
	breakerAgents := []string{}
	if s.deps != nil && s.deps.AgentMgr != nil {
		breakerEngaged, breakerAgents = s.deps.AgentMgr.BreakerState()
	}

	upgradeAvailable := false
	s.versionMu.RLock()
	if s.cachedLatestHash != "" && versionHash != "" {
		upgradeAvailable = !sameCommitDashboard(versionHash, s.cachedLatestHash)
	}
	s.versionMu.RUnlock()

	jsonResponse(w, map[string]interface{}{
		"mode":       state.Mode,
		"issues":     openIssues,
		"prs":        openPRs,
		"running":    running,
		"paused":     paused,
		"busy":       busy,
		"last_eval":  state.LastEval,
		"agents":     agents,
		"governor":   governorSummary,
		"acmmLevel":  acmmLevel,
		"openPRs":    openPRs,
		"openIssues": openIssues,
		"prThroughput7d": map[string]any{
			"opened": throughput.Opened,
			"merged": throughput.Merged,
			"closed": throughput.Closed,
			"hours":  throughput.Hours,
		},
		"spoke": map[string]any{
			"version":          nonEmpty(versionShort, versionHash),
			"upgradeAvailable": upgradeAvailable,
		},
		"fleetBreaker": map[string]any{
			"engaged": breakerEngaged,
			"agents":  breakerAgents,
		},
	})
}

func (s *Server) handlePane(w http.ResponseWriter, r *http.Request) {
	name := s.resolveAgentParam(r.PathValue("agent"))
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	const maxPaneLines = 1000
	if lines <= 0 {
		lines = 100
	} else if lines > maxPaneLines {
		lines = maxPaneLines
	}
	source := r.URL.Query().Get("source")

	var output []string
	var err error

	if source == "buffer" {
		output, err = s.deps.AgentMgr.GetBufferOutput(name, lines)
	} else {
		output, err = s.deps.AgentMgr.GetOutput(name, lines)
	}
	if err != nil {
		jsonError(w, err.Error(), http.StatusNotFound)
		return
	}

	for i, line := range output {
		output[i] = redactTokensInLine(line)
	}

	jsonResponse(w, map[string]interface{}{
		"agent": name,
		"lines": output,
		"count": len(output),
	})
}

const (
	tokenAccessMaxEntries = 100
)

// tokenAccessLogPath is github.TokenAccessLogPath. The file is written ONLY
// by the hive process (pkg/github's token-access ingester) and is hive-owned
// 0600: the agents whose gh calls it records cannot append to, truncate, or
// read it (#6287). The wrappers drop per-call events into a spool the hive
// ingests, attributing each to the uid that owns the event file.
// A var (not const) so tests can stage a log; production is pkg/github's
// constant, so the writer and this reader share one path (#28606).
var tokenAccessLogPath = github.TokenAccessLogPath

func (s *Server) handleTokenAccess(w http.ResponseWriter, r *http.Request) {
	// SECURITY (#3936, CWE-284): the token-access log records every gh CLI
	// command an agent issued, including full arguments (--repo, --title,
	// --body ...). Without a role gate any authenticated user — including
	// read-only contributors — could enumerate the hive's full GitHub operation
	// history. Gate at owner-role, consistent with handleConfigDownload and
	// handleSelfUpgrade which protect equivalent operator-only data. The
	// write side is protected too: see tokenAccessLogPath.
	if !requireOwnerRole(w, r) {
		return
	}
	data, err := os.ReadFile(tokenAccessLogPath)
	if err != nil {
		jsonResponse(w, map[string]interface{}{"entries": []interface{}{}, "error": "no audit log"})
		return
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	start := 0
	if len(lines) > tokenAccessMaxEntries {
		start = len(lines) - tokenAccessMaxEntries
	}
	entries := make([]json.RawMessage, 0, len(lines)-start)
	skipped := 0
	for _, line := range lines[start:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// The log is appended concurrently by the gh-wrapper audit path, so a
		// reader can observe a torn (partially written) final line. Skip and
		// count any line that isn't valid JSON instead of letting it corrupt
		// the whole response (#6407).
		if !json.Valid([]byte(line)) {
			skipped++
			continue
		}
		entries = append(entries, json.RawMessage(line))
	}
	jsonResponse(w, map[string]interface{}{"entries": entries, "skipped": skipped})
}

func (s *Server) handleTokens(w http.ResponseWriter, r *http.Request) {
	if s.deps.Tokens == nil {
		jsonResponse(w, map[string]string{"status": "no_collector"})
		return
	}
	summary := s.deps.Tokens.Summary()
	if summary == nil {
		jsonResponse(w, map[string]interface{}{"total_tokens": 0, "sessions": []interface{}{}})
		return
	}
	jsonResponse(w, summary)
}

func (s *Server) handleModelAdvisor(w http.ResponseWriter, r *http.Request) {
	budget := s.deps.Governor.GetBudget()
	jsonResponse(w, map[string]interface{}{
		"budget":         budget,
		"recommendation": "Use haiku for simple tasks, sonnet for default, opus for complex refactors",
	})
}

func (s *Server) handleSummaries(w http.ResponseWriter, r *http.Request) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()

	if status == nil {
		jsonResponse(w, map[string]interface{}{"issues": []interface{}{}, "prs": []interface{}{}})
		return
	}

	allIssues := make([]any, 0)
	allPRs := make([]any, 0)
	for _, repo := range status.Repos {
		allIssues = append(allIssues, repo.ActionableIssues...)
		allPRs = append(allPRs, repo.OpenPrs...)
	}

	jsonResponse(w, map[string]interface{}{
		"issues": allIssues,
		"prs":    allPRs,
		"hold":   status.Hold.Items,
	})
}

func (s *Server) handleQueuePRAutoMerge(w http.ResponseWriter, r *http.Request) {
	user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	if !requireMergerOrOwnerRole(w, r) {
		return
	}
	if user == "" {
		jsonError(w, "authenticated GitHub user required", http.StatusForbidden)
		return
	}
	if s.deps == nil || s.deps.GHClient == nil {
		jsonError(w, "GitHub client not configured", http.StatusServiceUnavailable)
		return
	}
	// Match the merge sweep's automerge.NewMergerAuthorizer against the
	// identity that QueuePRAutoMerge will record, rather than trusting the
	// request role.
	if s.deps.Config == nil || len(s.deps.Config.Dashboard.AuthorizedUsers) == 0 {
		jsonError(w, "dashboard.authorized_users is empty: no queued PR can merge until an owner or merger is listed", http.StatusForbidden)
		return
	}
	role, authorized := s.deps.Config.Dashboard.AuthorizedRole(user)
	if !authorized || !config.RoleAtLeast(role, config.RoleMerger) {
		jsonError(w, "@"+user+" cannot merge: queue from a signed-in owner/merger account listed in dashboard.authorized_users", http.StatusForbidden)
		return
	}

	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number <= 0 {
		jsonError(w, "invalid pull request number", http.StatusBadRequest)
		return
	}
	owner := strings.TrimSpace(r.PathValue("owner"))
	repoName := strings.TrimSpace(r.PathValue("repo"))
	if owner == "" || repoName == "" || strings.Contains(owner, "/") || strings.Contains(repoName, "/") {
		jsonError(w, "invalid repository", http.StatusBadRequest)
		return
	}
	repo := owner + "/" + repoName
	if !s.prQueueRepoAllowed(repo) {
		jsonError(w, "repository is not managed by this hive", http.StatusForbidden)
		return
	}
	author, err := s.deps.GHClient.GetPRAuthor(r.Context(), repo, number)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	if strings.EqualFold(author, user) {
		jsonError(w, "users cannot queue their own pull requests", http.StatusForbidden)
		return
	}
	// QueuePRAutoMerge submits the App's APPROVE review: on a PR wearing the
	// sentinel label that is an approval past a person's gate (#20605), so
	// it is refused like merge-now and queue-merge.
	if refusal, err := s.pullRequestMergeLabelRefusal(r.Context(), repo, number); err != nil {
		jsonError(w, "reading the pull request labels: "+err.Error(), http.StatusBadGateway)
		return
	} else if refusal != "" {
		jsonError(w, refusal, http.StatusConflict)
		return
	}
	queued, err := s.deps.GHClient.QueuePRAutoMergeWithNoteResult(r.Context(), repo, number, user, "")
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	// The label and the review stand even when Prow's binding did not, so the
	// audit line and the response name the unbound status instead of dropping
	// it: a queue action that Prow cannot see must never read as a clean queue
	// (hivecommons/hive#24356).
	detail := auditDetail("repo", repo, "pr", strconv.Itoa(number), "author", author)
	if queued.ReportingError != "" {
		detail = auditDetail("repo", repo, "pr", strconv.Itoa(number), "author", author,
			"prow_lgtm", queueProwBindingUnbound)
	}
	s.auditFromRequest(r, "queue-pr-automerge", detail, "")
	out := prQueueResponse(queued, s.deps.GHClient.AutoMergeLabel())
	out["repo"] = repo
	out["number"] = number
	jsonResponse(w, out)
}

// queueProwBindingUnbound is the audit value for a queue action whose
// `prow/lgtm` commit status could not be written. The approval is recorded in
// hive either way; the value says Prow did not get the binding it needs.
const queueProwBindingUnbound = "unbound"

// prQueueResponse words the queue action's answer to the dashboard. A failed
// Prow binding is not a lost approval, so the status stays "queued", but it
// must not read as one either: the reason rides the response and the warning
// names the step a person still owes, since Prow reads `/approve` and a
// review only from an OWNERS approver (hivecommons/hive#24356).
func prQueueResponse(queued github.PRAutoMergeQueueResult, label string) map[string]any {
	out := map[string]any{
		"status":           "queued",
		"label":            label,
		"head":             queued.HeadSHA,
		"review_submitted": queued.ReviewSubmitted,
	}
	if queued.LandsWithTrain {
		out["status"] = repoItemStatusLandsWithTrain
		out["lands_with_train"] = true
		out["message"] = repoItemOutcomeLandsWithTrain + " " + repoItemNextLandsWithTrain
		return out
	}
	if queued.ReportingError != "" {
		out["prow_reporting_error"] = queued.ReportingError
		out["warning"] = "Queued in hive, but the Prow binding failed: " + queued.ReportingError +
			" Prow approval still needs an OWNERS reviewer."
	}
	return out
}

func (s *Server) prQueueRepoAllowed(repo string) bool {
	if s.deps == nil || s.deps.Config == nil {
		return false
	}
	for _, configured := range s.deps.Config.Project.Repos {
		full := configured
		if s.deps.Config.Project.Org != "" && !strings.Contains(full, "/") {
			full = s.deps.Config.Project.Org + "/" + full
		}
		if strings.EqualFold(full, repo) {
			return true
		}
	}
	return false
}

func (s *Server) handleFactHistory(w http.ResponseWriter, r *http.Request) {
	historyResponse(w, r, s.FactHistory(), func(e FactHistoryEntry) int64 { return e.Timestamp })
}

func (s *Server) handleCostHistory(w http.ResponseWriter, r *http.Request) {
	historyResponse(w, r, s.CostHistory(), func(e CostHistoryEntry) int64 { return e.Timestamp })
}

func (s *Server) handleTrendHistory(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, s.TrendHistory())
}

func (s *Server) handleOverviewHistory(w http.ResponseWriter, r *http.Request) {
	var since int64
	if raw := r.URL.Query().Get("since"); raw != "" {
		since, _ = strconv.ParseInt(raw, 10, 64)
	}
	jsonResponse(w, s.OverviewKPIHistory(since))
}

// handleTimeSeries is the unified read endpoint over the sparkline histories.
// GET /api/timeseries?series=<name> returns the same JSON the dedicated
// endpoint returns (token → /api/tokens history, fact → /api/knowledge/
// fact-history, cost → /api/cost/history), so it's an additive alias rather
// than a replacement — the existing endpoints stay for back-compat.
func (s *Server) handleTimeSeries(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("series") {
	case "token", "tokens":
		jsonResponse(w, s.TokenSparklineHistory())
	case "fact", "facts":
		historyResponse(w, r, s.FactHistory(), func(e FactHistoryEntry) int64 { return e.Timestamp })
	case "cost":
		historyResponse(w, r, s.CostHistory(), func(e CostHistoryEntry) int64 { return e.Timestamp })
	default:
		http.Error(w, `{"error":"unknown series; valid: token, fact, cost"}`, http.StatusBadRequest)
	}
}

// SetDeploymentImageSource installs the cached Deployment image lookup before
// the server starts. Channel and tracking are derived from the same snapshot.
// Invalid refs are omitted from the API and reported as unknown tracking.
func SetDeploymentImageSource(source func() string) {
	versionImageSource = source
}
