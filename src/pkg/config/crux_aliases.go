package config

import cruxconfig "github.com/hivecommons/hive/crux/config"

type (
	AgentBobConfig               = cruxconfig.AgentBobConfig
	AgentConfig                  = cruxconfig.AgentConfig
	AgentRuntimeConfig           = cruxconfig.AgentRuntimeConfig
	SessionRecycleConfig         = cruxconfig.SessionRecycleConfig
	SkillsConfig                 = cruxconfig.SkillsConfig
	SkillSource                  = cruxconfig.SkillSource
	CLIMemoryConfig              = cruxconfig.CLIMemoryConfig
	AgentRuntimeGovernorConfig   = cruxconfig.AgentRuntimeGovernorConfig
	AgentSandboxConfig           = cruxconfig.AgentSandboxConfig
	AgentSandboxOverride         = cruxconfig.AgentSandboxOverride
	BackendsConfig               = cruxconfig.BackendsConfig
	BobConfig                    = cruxconfig.BobConfig
	ChannelConfig                = cruxconfig.ChannelConfig
	ConnectionAuth               = cruxconfig.ConnectionAuth
	ConnectionConfig             = cruxconfig.ConnectionConfig
	DefinitionSourceConfig       = cruxconfig.DefinitionSourceConfig
	GatewayConfig                = cruxconfig.GatewayConfig
	GatewayModelPrice            = cruxconfig.GatewayModelPrice
	GatewayPrices                = cruxconfig.GatewayPrices
	InferenceAuthConfig          = cruxconfig.InferenceAuthConfig
	KickLimitsConfig             = cruxconfig.KickLimitsConfig
	LiteLLMConfig                = cruxconfig.LiteLLMConfig
	LiteLLMRouteSource           = cruxconfig.LiteLLMRouteSource
	PRFollowUpConfig             = cruxconfig.PRFollowUpConfig
	PromptSourceConfig           = cruxconfig.PromptSourceConfig
	ProviderBudgetConfig         = cruxconfig.ProviderBudgetConfig
	ProviderRotationConfig       = cruxconfig.ProviderRotationConfig
	ProviderStatusConfig         = cruxconfig.ProviderStatusConfig
	ProvidersConfig              = cruxconfig.ProvidersConfig
	ReentrantTurnConfig          = cruxconfig.ReentrantTurnConfig
	RepeatFailureConfig          = cruxconfig.RepeatFailureConfig
	ReviewHead                   = cruxconfig.ReviewHead
	ReviewModelPoolEntry         = cruxconfig.ReviewModelPoolEntry
	ReviewModelsConfig           = cruxconfig.ReviewModelsConfig
	RotationConfig               = cruxconfig.RotationConfig
	RotationFallbackTarget       = cruxconfig.RotationFallbackTarget
	SandboxJobConfig             = cruxconfig.SandboxJobConfig
	SandboxGitHubReadProxy       = cruxconfig.SandboxGitHubReadProxy
	SandboxInferenceProxy        = cruxconfig.SandboxInferenceProxy
	SandboxPublishConfig         = cruxconfig.SandboxPublishConfig
	SandboxJobResources          = cruxconfig.SandboxJobResources
	SandboxJobToleration         = cruxconfig.SandboxJobToleration
	SandboxJobVolume             = cruxconfig.SandboxJobVolume
	SandboxOpenShellConfig       = cruxconfig.SandboxOpenShellConfig
	SandboxSubstrateConfig       = cruxconfig.SandboxSubstrateConfig
	SandboxSubstrateBrokerConfig = cruxconfig.SandboxSubstrateBrokerConfig
	StatsDisplayEntry            = cruxconfig.StatsDisplayEntry
	ToolApprovalConfig           = cruxconfig.ToolApprovalConfig
	ToolApprovalRule             = cruxconfig.ToolApprovalRule
	ToolRule                     = cruxconfig.ToolRule
	ToolsConfig                  = cruxconfig.ToolsConfig
	TrajectoryConfig             = cruxconfig.TrajectoryConfig
	TurnConfig                   = cruxconfig.TurnConfig
	VarDef                       = cruxconfig.VarDef
	WatchdogConfig               = cruxconfig.WatchdogConfig
	WatchdogLivenessConfig       = cruxconfig.WatchdogLivenessConfig
	WatchdogReadinessConfig      = cruxconfig.WatchdogReadinessConfig
	WatchdogRestartConfig        = cruxconfig.WatchdogRestartConfig
)

type (
	SandboxJobAffinity                = cruxconfig.SandboxJobAffinity
	SandboxPreflightConfig            = cruxconfig.SandboxPreflightConfig
	SandboxSetupConfig                = cruxconfig.SandboxSetupConfig
	SandboxJobNodeAffinity            = cruxconfig.SandboxJobNodeAffinity
	SandboxJobNodeSelector            = cruxconfig.SandboxJobNodeSelector
	SandboxJobNodeSelectorTerm        = cruxconfig.SandboxJobNodeSelectorTerm
	SandboxJobNodeSelectorRequirement = cruxconfig.SandboxJobNodeSelectorRequirement
	SandboxJobPreferredSchedulingTerm = cruxconfig.SandboxJobPreferredSchedulingTerm
)

const (
	BobAPIKeyEnvVar                     = cruxconfig.BobAPIKeyEnvVar
	BobApprovalModeFlag                 = cruxconfig.BobApprovalModeFlag
	BobApprovalModeYolo                 = cruxconfig.BobApprovalModeYolo
	BobAuthMethodFlag                   = cruxconfig.BobAuthMethodFlag
	BobAuthTypeAPIKey                   = cruxconfig.BobAuthTypeAPIKey
	BobAuthTypeEnvVar                   = cruxconfig.BobAuthTypeEnvVar
	BobAutoApproveFlag                  = cruxconfig.BobAutoApproveFlag
	BobLegacyDisableAutoUpdateKey       = cruxconfig.BobLegacyDisableAutoUpdateKey
	BobLegacyDisableUpdateNagKey        = cruxconfig.BobLegacyDisableUpdateNagKey
	BobLegacyGeneralKey                 = cruxconfig.BobLegacyGeneralKey
	BobSettingsAuthKey                  = cruxconfig.BobSettingsAuthKey
	BobSettingsDirMode                  = cruxconfig.BobSettingsDirMode
	BobSettingsEnforcedTypeKey          = cruxconfig.BobSettingsEnforcedTypeKey
	BobSettingsFileMode                 = cruxconfig.BobSettingsFileMode
	BobSettingsRelPath                  = cruxconfig.BobSettingsRelPath
	BobSettingsSecurityKey              = cruxconfig.BobSettingsSecurityKey
	BobSettingsSelectedTypeKey          = cruxconfig.BobSettingsSelectedTypeKey
	BobStateDirName                     = cruxconfig.BobStateDirName
	BobTrustFlag                        = cruxconfig.BobTrustFlag
	BobV2APIKeyEnvVar                   = cruxconfig.BobV2APIKeyEnvVar
	BobV2AutoUpdateKey                  = cruxconfig.BobV2AutoUpdateKey
	BobV2ProviderHarness                = cruxconfig.BobV2ProviderHarness
	BobV2ProviderKey                    = cruxconfig.BobV2ProviderKey
	BobV2SettingsRelPath                = cruxconfig.BobV2SettingsRelPath
	BobV2ShellKey                       = cruxconfig.BobV2ShellKey
	CadenceScopeAggregate               = cruxconfig.CadenceScopeAggregate
	CadenceScopePerRepo                 = cruxconfig.CadenceScopePerRepo
	ChannelTypeKick                     = cruxconfig.ChannelTypeKick
	ClaudeBackend                       = cruxconfig.ClaudeBackend
	ClaudeEffortHigh                    = cruxconfig.ClaudeEffortHigh
	ClaudeEffortLow                     = cruxconfig.ClaudeEffortLow
	ClaudeEffortMax                     = cruxconfig.ClaudeEffortMax
	ClaudeEffortMedium                  = cruxconfig.ClaudeEffortMedium
	ClaudeEffortXHigh                   = cruxconfig.ClaudeEffortXHigh
	DefaultAgentsGitHubAPIHourlyCap     = cruxconfig.DefaultAgentsGitHubAPIHourlyCap
	DefaultBobAPIKeyEnv                 = cruxconfig.DefaultBobAPIKeyEnv
	DefaultBobAPIKeyFile                = cruxconfig.DefaultBobAPIKeyFile
	DefaultBusyNoActivityThreshold      = cruxconfig.DefaultBusyNoActivityThreshold
	DefaultContinuousBudgetPct          = cruxconfig.DefaultContinuousBudgetPct
	DefaultContinuousCooldown           = cruxconfig.DefaultContinuousCooldown
	DefaultContinuousTurnCeiling        = cruxconfig.DefaultContinuousTurnCeiling
	DefaultGitHubAgentReserveFloor      = cruxconfig.DefaultGitHubAgentReserveFloor
	DefaultLiteLLMAPIKeyEnv             = cruxconfig.DefaultLiteLLMAPIKeyEnv
	DefaultLiteLLMAPIKeyFile            = cruxconfig.DefaultLiteLLMAPIKeyFile
	DefaultMaxIssuesPerKick             = cruxconfig.DefaultMaxIssuesPerKick
	DefaultMaxPRsPerKick                = cruxconfig.DefaultMaxPRsPerKick
	DefaultProviderBudgetProbeIntervalS = cruxconfig.DefaultProviderBudgetProbeIntervalS
	DefaultRepeatFailureNoDataAfterS    = cruxconfig.DefaultRepeatFailureNoDataAfterS
	DefaultRepeatFailureThreshold       = cruxconfig.DefaultRepeatFailureThreshold
	DefaultRepeatFailureWindowS         = cruxconfig.DefaultRepeatFailureWindowS
	ExplainLinePrefix                   = cruxconfig.ExplainLinePrefix
	ExplainModeBrief                    = cruxconfig.ExplainModeBrief
	ExplainModeEnvVar                   = cruxconfig.ExplainModeEnvVar
	ExplainModeFull                     = cruxconfig.ExplainModeFull
	ExplainModeOff                      = cruxconfig.ExplainModeOff
	FieldOwnerOperator                  = cruxconfig.FieldOwnerOperator
	FieldOwnerPack                      = cruxconfig.FieldOwnerPack
	FieldOwnerSpec                      = cruxconfig.FieldOwnerSpec
	GatewayKindCustom                   = cruxconfig.GatewayKindCustom
	LegacyLiteLLMGatewayName            = cruxconfig.LegacyLiteLLMGatewayName
	GatewayKindGroq                     = cruxconfig.GatewayKindGroq
	GatewayKindVLLM                     = cruxconfig.GatewayKindVLLM
	GatewayKindLLMD                     = cruxconfig.GatewayKindLLMD
	GatewayKindLiteLLM                  = cruxconfig.GatewayKindLiteLLM
	GatewayKindOpenRouter               = cruxconfig.GatewayKindOpenRouter
	GatewayKindWatsonx                  = cruxconfig.GatewayKindWatsonx
	JevModeAssist                       = cruxconfig.JevModeAssist
	JevModeOff                          = cruxconfig.JevModeOff
	KickListUnlimited                   = cruxconfig.KickListUnlimited
	KickLogSourceAuto                   = cruxconfig.KickLogSourceAuto
	KickLogSourceEnvVar                 = cruxconfig.KickLogSourceEnvVar
	KickLogSourceScrollback             = cruxconfig.KickLogSourceScrollback
	KickLogSourceTranscript             = cruxconfig.KickLogSourceTranscript
	LiteLLMEndpointEnv                  = cruxconfig.LiteLLMEndpointEnv
	LiteLLMRouteNone                    = cruxconfig.LiteLLMRouteNone
	LiteLLMRouteGateway                 = cruxconfig.LiteLLMRouteGateway
	LiteLLMRouteLegacyEnv               = cruxconfig.LiteLLMRouteLegacyEnv
	LiteLLMRouteLegacyYAML              = cruxconfig.LiteLLMRouteLegacyYAML
	KickLogSourceOriginEnv              = cruxconfig.KickLogSourceOriginEnv
	KickLogSourceOriginConfig           = cruxconfig.KickLogSourceOriginConfig
	KickLogSourceOriginDefault          = cruxconfig.KickLogSourceOriginDefault
	LocalLiteLLMProxyPort               = cruxconfig.LocalLiteLLMProxyPort
	MinKickListCap                      = cruxconfig.MinKickListCap
	MaxKickListCap                      = cruxconfig.MaxKickListCap
	ProxyInjectGHAuthEnv                = cruxconfig.ProxyInjectGHAuthEnv
	ProxyInjectGHAuthOnValue            = cruxconfig.ProxyInjectGHAuthOnValue
	ReviewModelsFallbackPinned          = cruxconfig.ReviewModelsFallbackPinned
	ReviewModelsFallbackRequiresHuman   = cruxconfig.ReviewModelsFallbackRequiresHuman
	ReviewModelsFallbackSkip            = cruxconfig.ReviewModelsFallbackSkip
	RotationHeadroomSourceBuiltin       = cruxconfig.RotationHeadroomSourceBuiltin
	RotationHeadroomSourceCCLeft        = cruxconfig.RotationHeadroomSourceCCLeft
	MaxJobImagePullSecrets              = cruxconfig.MaxJobImagePullSecrets
	SandboxRuntimeJob                   = cruxconfig.SandboxRuntimeJob
	SandboxRuntimeOpenShell             = cruxconfig.SandboxRuntimeOpenShell
	SandboxRuntimeSubstrate             = cruxconfig.SandboxRuntimeSubstrate
	SandboxRuntimePodman                = cruxconfig.SandboxRuntimePodman
	SelfMergeMinACMMLevel               = cruxconfig.SelfMergeMinACMMLevel
	WritableBobAPIKeyFile               = cruxconfig.WritableBobAPIKeyFile
	WritableLiteLLMAPIKeyFile           = cruxconfig.WritableLiteLLMAPIKeyFile
	WritableSecretsDir                  = cruxconfig.WritableSecretsDir
)

var (
	KickLogSources            = cruxconfig.KickLogSources
	ValidKickLogSource        = cruxconfig.ValidKickLogSource
	KickLogSourceEnvOverride  = cruxconfig.KickLogSourceEnvOverride
	CLIBackends               = cruxconfig.CLIBackends
	InferenceBackends         = cruxconfig.InferenceBackends
	PresetToMode              = cruxconfig.PresetToMode
	ReasoningEffortsByBackend = cruxconfig.ReasoningEffortsByBackend
	ToolPresets               = cruxconfig.ToolPresets
	ValidSandboxRuntimes      = cruxconfig.ValidSandboxRuntimes
	ValidateImagePullSecrets  = cruxconfig.ValidateImagePullSecrets
)

var (
	APIKeySHA256              = cruxconfig.APIKeySHA256
	CanonicalizeClaudeModel   = cruxconfig.CanonicalizeClaudeModel
	CopiedSandboxBlock        = cruxconfig.CopiedSandboxBlock
	AllowSecretFileRoot       = cruxconfig.AllowSecretFileRoot
	DropDanglingModelFlag     = cruxconfig.DropDanglingModelFlag
	IsCLIBackend              = cruxconfig.IsCLIBackend
	IsInferenceBackend        = cruxconfig.IsInferenceBackend
	LiteLLMChatCompletionsURL = cruxconfig.LiteLLMChatCompletionsURL
	LocalLiteLLMProxyURL      = cruxconfig.LocalLiteLLMProxyURL
	OpenAIURL                 = cruxconfig.OpenAIURL
	ModelArgs                 = cruxconfig.ModelArgs
	ModelFlag                 = cruxconfig.ModelFlag
	NormalizeKickLogSource    = cruxconfig.NormalizeKickLogSource
	ProxyInjectGHAuth         = cruxconfig.ProxyInjectGHAuth
	QualifyRepo               = cruxconfig.QualifyRepo
	ReviewHeadKey             = cruxconfig.ReviewHeadKey
	SecretFilePathAllowed     = cruxconfig.SecretFilePathAllowed
	SecretFilePathRejection   = cruxconfig.SecretFilePathRejection
	SecretFileRoots           = cruxconfig.SecretFileRoots
	DescribeKeySource         = cruxconfig.DescribeKeySource
	SetSecretFileRootsForTest = cruxconfig.SetSecretFileRootsForTest
	SupportedBackends         = cruxconfig.SupportedBackends
	ValidEffort               = cruxconfig.ValidEffort
	ValidateReasoningEffort   = cruxconfig.ValidateReasoningEffort
	WildcardMatch             = cruxconfig.WildcardMatch
)

// Model-scoped reasoning effort for litellm agents (hivecommons/hive#21416).
var (
	HasModelReasoningEffort        = cruxconfig.HasModelReasoningEffort
	ValidateModelReasoningEffort   = cruxconfig.ValidateModelReasoningEffort
	LiteLLMDefaultReasoningEfforts = cruxconfig.LiteLLMDefaultReasoningEfforts
)

// Copilot per-model reasoning effort (hivecommons/hive#23087).
const (
	CopilotBackend   = cruxconfig.CopilotBackend
	CopilotAutoModel = cruxconfig.CopilotAutoModel
)

var (
	CopilotReasoningEffortLevels = cruxconfig.CopilotReasoningEffortLevels
	CopilotLaunchEffort          = cruxconfig.CopilotLaunchEffort
)

// origin_labels.go (moved to the leaf with pkg/proxy's migration).
const (
	DefaultReviewBacklogLabel = cruxconfig.DefaultReviewBacklogLabel
	OriginLabelPrefix         = cruxconfig.OriginLabelPrefix
	GitHubLabelDescriptionMax = cruxconfig.GitHubLabelDescriptionMax
	OriginReviewerLabel       = cruxconfig.OriginReviewerLabel
	LegacyOriginReviewLabel   = cruxconfig.LegacyOriginReviewLabel
	LegacyReviewBacklogLabel  = cruxconfig.LegacyReviewBacklogLabel
	OriginSourceReviewer      = cruxconfig.OriginSourceReviewer
	OriginSourceSelfReport    = cruxconfig.OriginSourceSelfReport
	OriginSourceGovernor      = cruxconfig.OriginSourceGovernor
	OriginSourceDashboard     = cruxconfig.OriginSourceDashboard
	OriginSourceForge         = cruxconfig.OriginSourceForge
	OriginSourceConvergence   = cruxconfig.OriginSourceConvergence
	OriginSourceIntake        = cruxconfig.OriginSourceIntake
)

var (
	KnownOriginLanes        = cruxconfig.KnownOriginLanes
	OriginLabelRenames      = cruxconfig.OriginLabelRenames
	CanonicalOriginLabel    = cruxconfig.CanonicalOriginLabel
	OriginLabel             = cruxconfig.OriginLabel
	IsOriginLabel           = cruxconfig.IsOriginLabel
	OriginSourceOf          = cruxconfig.OriginSourceOf
	OriginLaneFromAgent     = cruxconfig.OriginLaneFromAgent
	AgentLaneLabel          = cruxconfig.AgentLaneLabel
	CanonicalAgentLaneLabel = cruxconfig.CanonicalAgentLaneLabel
	OriginLabelForAgent     = cruxconfig.OriginLabelForAgent
	IsKnownOriginLane       = cruxconfig.IsKnownOriginLane
	IsAgentLaneLabel        = cruxconfig.IsAgentLaneLabel
	FirstOriginLabel        = cruxconfig.FirstOriginLabel
	WithOriginLabel         = cruxconfig.WithOriginLabel
	WithIssueOriginLabel    = cruxconfig.WithIssueOriginLabel
	WithAgentLaneLabel      = cruxconfig.WithAgentLaneLabel
	OriginLabelDescription  = cruxconfig.OriginLabelDescription
	KnownOriginSources      = cruxconfig.KnownOriginSources
)

// Per-agent blocks and helpers added on v6 alongside AgentConfig fields that
// live in the leaf: the advisor override, task-MCP options, the standby block,
// the experimenter role and the mention channel.
type (
	AdvisorOverride    = cruxconfig.AdvisorOverride
	AgentTaskMCPConfig = cruxconfig.AgentTaskMCPConfig
	StandbyConfig      = cruxconfig.StandbyConfig
)

const (
	ChannelTypeMention           = cruxconfig.ChannelTypeMention
	DefaultContributorFirstGrace = cruxconfig.DefaultContributorFirstGrace
	DefaultExperimentEngine      = cruxconfig.DefaultExperimentEngine
	ExperimentEngineNous         = cruxconfig.ExperimentEngineNous
	RoleExperimenter             = cruxconfig.RoleExperimenter
	StandbyDefaultFloor          = cruxconfig.StandbyDefaultFloor
	StandbyTierT1                = cruxconfig.StandbyTierT1
	StandbyTierT2                = cruxconfig.StandbyTierT2
	StandbyTierT3                = cruxconfig.StandbyTierT3
	StandbyTierUnknown           = cruxconfig.StandbyTierUnknown
)

var NormalizeStandbyTier = cruxconfig.NormalizeStandbyTier

var DefaultRepeatFailureExclude = cruxconfig.DefaultRepeatFailureExclude

// CanonicalizeModelForBackend is the one mapping between the Claude CLI and
// Copilot CLI spellings of the same Claude model (see crux/config).
var CanonicalizeModelForBackend = cruxconfig.CanonicalizeModelForBackend

// Sandbox preflight and Job scheduling bounds the dashboard's Settings
// controls validate against (hivecommons/hive#19553).
const (
	MaxSandboxPreflightCommands          = cruxconfig.MaxSandboxPreflightCommands
	DefaultSandboxPreflightTimeoutS      = cruxconfig.DefaultSandboxPreflightTimeoutS
	DefaultSandboxPreflightTotalTimeoutS = cruxconfig.DefaultSandboxPreflightTotalTimeoutS
	DefaultSandboxScheduleTimeoutS       = cruxconfig.DefaultSandboxScheduleTimeoutS
	// Sandbox setup step bounds (hivecommons/hive#19574).
	MaxSandboxSetupCommands          = cruxconfig.MaxSandboxSetupCommands
	DefaultSandboxSetupTimeoutS      = cruxconfig.DefaultSandboxSetupTimeoutS
	DefaultSandboxSetupTotalTimeoutS = cruxconfig.DefaultSandboxSetupTotalTimeoutS
)

var (
	ValidateSandboxPreflight = cruxconfig.ValidateSandboxPreflight
	ValidateSandboxSetup     = cruxconfig.ValidateSandboxSetup
	ValidateSandboxTimeoutS  = cruxconfig.ValidateSandboxTimeoutS
	// Sandbox Job pod label/annotation validation the dashboard's Settings
	// controls share with config load (hivecommons/hive#20155).
	ValidateSandboxJobMetadata = cruxconfig.ValidateSandboxJobMetadata
)

// Reserved sandbox Job pod metadata keys (see crux/config).
const (
	SandboxPodJobNameLabel        = cruxconfig.SandboxPodJobNameLabel
	SandboxPodManagedByLabel      = cruxconfig.SandboxPodManagedByLabel
	SandboxPodReservedLabelPrefix = cruxconfig.SandboxPodReservedLabelPrefix
)

// The rest of the leaf's surface, so every exported crux/config symbol is
// reachable through this package (hivecommons/hive#28395).
// TestCruxConfigAliasCompleteness fails when crux/config gains an exported
// symbol that is not re-exported here.
type (
	AuthFailoverConfig        = cruxconfig.AuthFailoverConfig
	AuthFailoverRoute         = cruxconfig.AuthFailoverRoute
	ContinuousCadence         = cruxconfig.ContinuousCadence
	ForgeCredentials          = cruxconfig.ForgeCredentials
	ForgeTokens               = cruxconfig.ForgeTokens
	InferenceResilience       = cruxconfig.InferenceResilience
	InferenceResilienceConfig = cruxconfig.InferenceResilienceConfig
	Mode                      = cruxconfig.Mode
	RuntimeConfig             = cruxconfig.RuntimeConfig
	SandboxVenvCacheConfig    = cruxconfig.SandboxVenvCacheConfig
	SandboxVenvCacheOverride  = cruxconfig.SandboxVenvCacheOverride
	ServeConfig               = cruxconfig.ServeConfig
	Supervision               = cruxconfig.Supervision
	TokenSource               = cruxconfig.TokenSource
)

const (
	AgentSandboxTimeoutEnv                  = cruxconfig.AgentSandboxTimeoutEnv
	AgyDefaultEffort                        = cruxconfig.AgyDefaultEffort
	BackendCrux                             = cruxconfig.BackendCrux
	BackendEnvVar                           = cruxconfig.BackendEnvVar
	BinaryEnvVar                            = cruxconfig.BinaryEnvVar
	CheckoutAllowlistEnvVar                 = cruxconfig.CheckoutAllowlistEnvVar
	CheckoutDirEnvVar                       = cruxconfig.CheckoutDirEnvVar
	CheckoutMaxBytesEnvVar                  = cruxconfig.CheckoutMaxBytesEnvVar
	CheckoutTokenEnvVar                     = cruxconfig.CheckoutTokenEnvVar
	DefaultBinary                           = cruxconfig.DefaultBinary
	DefaultInferenceConnectTimeoutS         = cruxconfig.DefaultInferenceConnectTimeoutS
	DefaultInferenceIdleStreamTimeoutS      = cruxconfig.DefaultInferenceIdleStreamTimeoutS
	DefaultInferenceResponseHeaderTimeoutS  = cruxconfig.DefaultInferenceResponseHeaderTimeoutS
	DefaultInferenceRetryBaseDelayMS        = cruxconfig.DefaultInferenceRetryBaseDelayMS
	DefaultInferenceRetryEnabled            = cruxconfig.DefaultInferenceRetryEnabled
	DefaultInferenceRetryMaxDelayS          = cruxconfig.DefaultInferenceRetryMaxDelayS
	DefaultInferenceRetryMaxRetries         = cruxconfig.DefaultInferenceRetryMaxRetries
	DefaultInferenceToolResultMaxBytes      = cruxconfig.DefaultInferenceToolResultMaxBytes
	DefaultKiroAPIKeyFile                   = cruxconfig.DefaultKiroAPIKeyFile
	DefaultMode                             = cruxconfig.DefaultMode
	DefaultSandboxFailedWorkspaceRetentionS = cruxconfig.DefaultSandboxFailedWorkspaceRetentionS
	DefaultSandboxJobStartGraceS            = cruxconfig.DefaultSandboxJobStartGraceS
	DefaultSandboxMaxConcurrent             = cruxconfig.DefaultSandboxMaxConcurrent
	DefaultSandboxTimeoutS                  = cruxconfig.DefaultSandboxTimeoutS
	DefaultSandboxVerifyTimeoutS            = cruxconfig.DefaultSandboxVerifyTimeoutS
	DefaultSessionRecycleMaxAge             = cruxconfig.DefaultSessionRecycleMaxAge
	DefaultSessionRecycleMaxRSSMB           = cruxconfig.DefaultSessionRecycleMaxRSSMB
	DefaultSessionRecycleMinIdle            = cruxconfig.DefaultSessionRecycleMinIdle
	EnvInferenceConnectTimeoutS             = cruxconfig.EnvInferenceConnectTimeoutS
	EnvInferenceIdleStreamTimeoutS          = cruxconfig.EnvInferenceIdleStreamTimeoutS
	EnvInferenceResponseHeaderTimeoutS      = cruxconfig.EnvInferenceResponseHeaderTimeoutS
	EnvInferenceRetryBaseDelayMS            = cruxconfig.EnvInferenceRetryBaseDelayMS
	EnvInferenceRetryEnabled                = cruxconfig.EnvInferenceRetryEnabled
	EnvInferenceRetryMaxDelayS              = cruxconfig.EnvInferenceRetryMaxDelayS
	EnvInferenceRetryMaxRetries             = cruxconfig.EnvInferenceRetryMaxRetries
	EnvInferenceToolResultMaxBytes          = cruxconfig.EnvInferenceToolResultMaxBytes
	KeySourceEnvPrefix                      = cruxconfig.KeySourceEnvPrefix
	KeySourceFilePrefix                     = cruxconfig.KeySourceFilePrefix
	KiroAPIKeyEnvVar                        = cruxconfig.KiroAPIKeyEnvVar
	KiroAPIKeyFileEnv                       = cruxconfig.KiroAPIKeyFileEnv
	KiroModelPrefix                         = cruxconfig.KiroModelPrefix
	LiteLLMAPIKeyFileField                  = cruxconfig.LiteLLMAPIKeyFileField
	MaxInferenceRetryMaxRetries             = cruxconfig.MaxInferenceRetryMaxRetries
	MaxInferenceTimeoutS                    = cruxconfig.MaxInferenceTimeoutS
	MaxInferenceToolResultMaxBytes          = cruxconfig.MaxInferenceToolResultMaxBytes
	MaxJobAffinityTerms                     = cruxconfig.MaxJobAffinityTerms
	MaxJobAffinityValues                    = cruxconfig.MaxJobAffinityValues
	MaxSandboxPreflightCommandBytes         = cruxconfig.MaxSandboxPreflightCommandBytes
	MaxSandboxSetupCommandBytes             = cruxconfig.MaxSandboxSetupCommandBytes
	MaxSandboxTimeoutS                      = cruxconfig.MaxSandboxTimeoutS
	MinInferenceToolResultMaxBytes          = cruxconfig.MinInferenceToolResultMaxBytes
	MinSandboxTimeoutS                      = cruxconfig.MinSandboxTimeoutS
	ModeEnvVar                              = cruxconfig.ModeEnvVar
	ModeInProcess                           = cruxconfig.ModeInProcess
	ModeSidecar                             = cruxconfig.ModeSidecar
	SandboxJobAdmissionRequire              = cruxconfig.SandboxJobAdmissionRequire
	SandboxJobAdmissionWarn                 = cruxconfig.SandboxJobAdmissionWarn
	SandboxJobRuntimeClassEnv               = cruxconfig.SandboxJobRuntimeClassEnv
	SandboxJobStartGraceEnv                 = cruxconfig.SandboxJobStartGraceEnv
	SandboxJobWorkspaceClaim                = cruxconfig.SandboxJobWorkspaceClaim
	SandboxJobWorkspaceCopy                 = cruxconfig.SandboxJobWorkspaceCopy
	ServeOperatorNameEnvVar                 = cruxconfig.ServeOperatorNameEnvVar
	ServeSocketDirMode                      = cruxconfig.ServeSocketDirMode
	ServeSocketDirName                      = cruxconfig.ServeSocketDirName
	ServeSocketEnvVar                       = cruxconfig.ServeSocketEnvVar
	ServeSocketMode                         = cruxconfig.ServeSocketMode
	ServeSocketName                         = cruxconfig.ServeSocketName
	ServeTokenEnvVar                        = cruxconfig.ServeTokenEnvVar
	ServerEnvVar                            = cruxconfig.ServerEnvVar
	SessionRecycleBackoff                   = cruxconfig.SessionRecycleBackoff
	SuperviseChild                          = cruxconfig.SuperviseChild
	SuperviseEnvVar                         = cruxconfig.SuperviseEnvVar
	SuperviseExternal                       = cruxconfig.SuperviseExternal
)

// Deliberately split into two blocks rather than one: dupl
// (src/.golangci-dupl.yml, threshold 120) reads two alias blocks with the
// same entry count as node-for-node clones, and a single 25-entry block
// here matched the 25-entry block near the top of this file
// (hivecommons/hive#28435). Keep every alias block under 24 entries.
var (
	AddExtraCredentialEnvVars       = cruxconfig.AddExtraCredentialEnvVars
	AgyLaunchEffort                 = cruxconfig.AgyLaunchEffort
	DefaultServeSocket              = cruxconfig.DefaultServeSocket
	DefaultServeSocketDir           = cruxconfig.DefaultServeSocketDir
	ExtraCredentialEnvVars          = cruxconfig.ExtraCredentialEnvVars
	GatewayAPIKeyFileField          = cruxconfig.GatewayAPIKeyFileField
	IsReservedSandboxPodMetadataKey = cruxconfig.IsReservedSandboxPodMetadataKey
	KiroAPIKeyFile                  = cruxconfig.KiroAPIKeyFile
	Modes                           = cruxconfig.Modes
	OpenShellPreflightWarnings      = cruxconfig.OpenShellPreflightWarnings
	ParseMode                       = cruxconfig.ParseMode
	ParseSupervision                = cruxconfig.ParseSupervision
	ReadKiroAPIKey                  = cruxconfig.ReadKiroAPIKey
	ResolveReasoningEffort          = cruxconfig.ResolveReasoningEffort
	RuntimeConfigFromEnv            = cruxconfig.RuntimeConfigFromEnv
	SetOpenShellPreflight           = cruxconfig.SetOpenShellPreflight
	SetSecretFileReader             = cruxconfig.SetSecretFileReader
	SetSubstratePreflight           = cruxconfig.SetSubstratePreflight
	SubstratePreflightWarnings      = cruxconfig.SubstratePreflightWarnings
	UsesKiroAPIKey                  = cruxconfig.UsesKiroAPIKey
)

var (
	ValidateRuntimeClassName          = cruxconfig.ValidateRuntimeClassName
	ValidateSandboxJobAffinity        = cruxconfig.ValidateSandboxJobAffinity
	ValidateSandboxJobNamespace       = cruxconfig.ValidateSandboxJobNamespace
	ValidateSandboxJobScheduleTimeout = cruxconfig.ValidateSandboxJobScheduleTimeout
	ValidateSandboxJobTransport       = cruxconfig.ValidateSandboxJobTransport
	ValidateVenvCacheDir              = cruxconfig.ValidateVenvCacheDir
)
