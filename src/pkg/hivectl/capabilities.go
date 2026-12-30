package hivectl

import (
	"context"
	"runtime/debug"
	"sort"
)

// What `hivectl capabilities` reports (#24536, #24540): a client that drives
// hivectl — a desktop app, a script, the terminal UI of another release —
// asks which features this binary has instead of guessing from its version
// string. Feature names are only ever added; a removed feature is a major bump
// of CapabilitiesSchema. Readers ignore features and fields they do not know.

const (
	// CapabilitiesSchema names the shape of the capabilities report.
	CapabilitiesSchema = "hive.capabilities/v1"

	// ProfilesSchema is the schema name profiles.yml is reported under; its
	// version is ProfilesVersion.
	ProfilesSchema = "hive.profiles"

	// FeatureProfilesPreserveUnknown means every save of profiles.yml keeps
	// keys this hivectl does not recognise — at the top level, in each
	// profile, relay, repository selection, tracked hub and preset — so a
	// client may share the file with a newer hivectl without losing fields.
	FeatureProfilesPreserveUnknown = "profiles.preserve_unknown"

	// FeatureAILoginClaude means this hivectl has `hivectl ai-login claude`
	// (#24542): the Claude Code browser-link sign-in without a terminal.
	// Whether the host can run it (the claude CLI must be on PATH) is
	// reported separately by `hivectl capabilities` as feature availability.
	FeatureAILoginClaude = "ai_login.claude"

	// FeatureAILoginStatus means this hivectl has `hivectl ai-login status`
	// (#24846 H25): the sign-in state and kind (subscription or API key) of
	// every AI tool on the host, schema hive.ai_login.status/v1.
	FeatureAILoginStatus = "ai_login.status"

	// FeatureBackendsCheck means `hivectl backends check|list` (#24846 H24): a
	// checkout-free backend check that records the backend for relays.
	FeatureBackendsCheck = "backends.check"

	// FeatureRelayStatusTasks means `relay status -o json` lists every task
	// the relay holds under `tasks` (#24846 H13).
	FeatureRelayStatusTasks = "relay.status_tasks"

	// FeatureRelayTaskControl means `hivectl relay task pause|resume|hand-back`
	// (#24846 H13): control of one task by id.
	FeatureRelayTaskControl = "relay.task_control"

	// FeatureRelayTaskPark means `hivectl relay task park|unpark` (#24846 H14):
	// a second concurrent task on a headless relay.
	FeatureRelayTaskPark = "relay.task_park"

	// FeatureHivesRelayBackend means `hives relay edit --backend`.
	FeatureHivesRelayBackend = "hives.relay_backend"

	// FeatureHivesSetAITool means `hives set --backend|--model|--effort|--clear-ai-tool`
	// changes or clears the AI tool saved on a hive's own profile (#28625).
	FeatureHivesSetAITool = "hives.set_ai_tool"

	// FeatureRelayBudgetDeclaration means `hives relay edit --budget-kind
	// --monthly-cap` stores a relay's budget, a local or pay_per_use relay is
	// not held by quota_unmeasurable, a reached cap holds new tasks as
	// "budget_hold", and `relay status` reports a budget block (#25051 H20).
	FeatureRelayBudgetDeclaration = "relay.budget_declaration"

	// FeatureHivesModelServer means `hives relay edit --model-server` stores a
	// loopback or private model server on a relay, the launcher hands the
	// container one endpoint, and audit rows of such a relay are priced as
	// local (#25051 H19).
	FeatureHivesModelServer = "hives.model_server"

	// FeatureGitHubSignInStdin means this hivectl has
	// `hivectl contribute github-sign-in --stdin` (#24539): a GitHub sign-in
	// handed over on stdin and stored 0600, with `github-sign-out` to clear it.
	FeatureGitHubSignInStdin = "github.sign_in_stdin"

	// FeatureResult means every state-changing command prints one
	// hive.result object with --output json, yaml or jsonl (#24536).
	FeatureResult = "output.result"

	// The `hivectl relay` verbs this build has (#24535). Each is listed on
	// its own, so a client can tell which ones a given hivectl supports.
	FeatureRelayStatus = "relay.status"
	FeatureRelayStop   = "relay.stop"
	FeatureRelayDrain  = "relay.drain"
	FeatureRelayResume = "relay.resume"
	// FeatureRelayStart means `relay start` launches a relay under a detached
	// `relay supervise` process, and `relay status` reports that supervisor
	// (#24866).
	FeatureRelayStart = "relay.start"
	// FeatureRelayCopies means `relay start --count` keeps several copies of
	// one saved relay running, and `relay stop --only` stops the relay without
	// stopping its copies.
	FeatureRelayCopies = "relay.copies"
	// FeatureRelayStatusQuota means `relay status` carries the quota reading
	// (quota.source, left_percent, reserve_percent) (#24846 H6).
	FeatureRelayStatusQuota = "relay.status_quota"
	// FeatureRelayStatusQuotaCause means that quota also carries the reading's
	// state and, while there is no percentage, the cause (quota.state,
	// quota.cause).
	FeatureRelayStatusQuotaCause = "relay.status_quota_cause"
	// FeatureRelayStatusImagePull means `relay status` reports the pull of the
	// contributor image as image_pull while a relay is starting, with layer and
	// byte counts when they are known.
	FeatureRelayStatusImagePull = "relay.status_image_pull"
	// relay.pause and relay.hand_back mean this hivectl has the verbs
	// (#24535). The relay acts on them only from the release that added them;
	// an older relay ignores the request, and the verb says so.
	FeatureRelayPause = "relay.pause"

	// FeatureRelayStatusHolds means `relay status` lists each hive's
	// advertised maximum pause hold (#24846 H12).
	FeatureRelayStatusHolds = "relay.status_holds"
	// FeatureRelayIntake means `hivectl relay intake` (#24846 H9): runtime
	// no-new-tasks, relay-wide or per hive, that also refuses rework.
	FeatureRelayIntake   = "relay.intake"
	FeatureRelayHandBack = "relay.hand_back"
	// FeatureRelayPermit means `hivectl relay permit` lets a running relay
	// take one more new task past HIVE_MAX_NEW_TASKS (#24846 H21), and `relay
	// status` carries the cap as batch.
	FeatureRelayPermit = "relay.permit"
	// FeatureRelayLoginHold means `relay status` reports an expired login as
	// state "held", reason "login_expired", with login "ai_tool" or "github"
	// (#24538).
	FeatureRelayLoginHold = "relay.login_hold"
	// FeatureRelayLoginHoldGitHub means the relay also holds on an expired
	// GitHub token (an HTTP 401 from GitHub) and `relay status` then reports
	// login "github"; a client that sees only relay.login_hold must expect
	// "ai_tool" alone.
	FeatureRelayLoginHoldGitHub = "relay.login_hold_github"
	// FeatureRelayQuotaUnmeasurable means `relay status` reports a relay held
	// because no quota reading is available as reason "quota_unmeasurable";
	// the relay holds by default and runs unprotected only with
	// HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit or a pay_per_use or local
	// budget kind (#24538, #28257).
	FeatureRelayQuotaUnmeasurable = "relay.quota_unmeasurable"

	// FeatureHivesShares means a hive profile has a share number
	// (`hivectl hives set --shares`) and `hivectl hives strategy shares`
	// splits a relay's tasks by it (#24846 H7). The relay advertises the same
	// strategy as commons_strategy in its status file.
	FeatureHivesShares = "hives.shares"

	// FeatureHivesJSON means `hives repos` edits, `hives strategy` and
	// `hives set` print one hive.result object with -o json, and
	// `hives list -o json` includes each hive's relays (#24846 H8).
	FeatureHivesJSON = "hives.json"

	// FeatureHivesListModel means each row of `hives list -o json` carries the
	// profile's own saved backend, model and effort, each left out when the
	// profile saves none.
	FeatureHivesListModel = "hives.list_model"

	// FeatureHivesRelayEdit means `hivectl hives relay edit <relay>` changes
	// a saved relay's model and effort (#24846 H11).
	FeatureHivesRelayEdit = "hives.relay_edit"

	// FeatureHivesAuditJSON means `hivectl hives audit --json` prints a
	// versioned object: schema "hive.audit/v1" beside available, path,
	// retention and rows (#24846 H16).
	FeatureHivesAuditJSON = "hives.audit_json"

	// AuditSchema is the schema name of `hivectl hives audit --json`; its
	// version is AuditVersion (AuditSchemaV1 spells both).
	AuditSchema   = "hive.audit"
	AuditVersion  = 1
	AuditSchemaV1 = "hive.audit/v1"

	// FeatureHivesAuditCost means the terminal rows of `hivectl hives audit
	// --json` carry cost_usd, cost_status (priced, estimated or unknown),
	// cost_price_source and, when unknown, cost_reason (#24846 H18).
	FeatureHivesAuditCost = "hives.audit_cost"

	// ResultSchema is the schema name of the result object state-changing
	// commands print; its version is ResultVersion.
	ResultSchema  = "hive.result"
	ResultVersion = 1

	// RelayStatusSchema is the schema name of `hivectl relay status`; its
	// version is RelayStatusVersion (RelayStatusSchemaV1 spells both).
	RelayStatusSchema  = "hive.relay.status"
	RelayStatusVersion = 1
)

// Capabilities is the `hivectl capabilities` report.
type Capabilities struct {
	Schema         string         `json:"schema" yaml:"schema"`
	HivectlVersion string         `json:"hivectl_version" yaml:"hivectl_version"`
	Schemas        map[string]int `json:"schemas" yaml:"schemas"`
	Features       []string       `json:"features" yaml:"features"`
	// ContributorProtocolVersion is read from the live local relay; nil
	// (JSON null) means it is unknown, never a guess.
	ContributorProtocolVersion *string `json:"contributor_protocol_version" yaml:"contributor_protocol_version"`
}

// Features lists the features this hivectl supports, sorted.
func Features() []string {
	features := []string{
		FeatureProfilesPreserveUnknown, FeatureAILoginClaude, FeatureGitHubSignInStdin, FeatureResult,
		FeatureRelayStatus, FeatureRelayStop, FeatureRelayDrain, FeatureRelayResume, FeatureRelayStatusQuota,
		FeatureRelayLoginHold, FeatureRelayLoginHoldGitHub, FeatureRelayQuotaUnmeasurable, FeatureRelayStart,
		FeatureHivesShares, FeatureHivesJSON, FeatureHivesRelayEdit, FeatureHivesAuditJSON, FeatureHivesAuditCost, FeatureHivesStats, FeatureHivesLeaderboardOptOut, FeatureHivesWaiting,
		FeatureRelayPause, FeatureRelayHandBack, FeatureRelayPermit, FeatureAILoginStatus, FeatureBackendsCheck, FeatureHivesRelayBackend, FeatureRelayStatusHolds, FeatureRelayIntake, FeatureRelayStatusTasks, FeatureRelayTaskControl, FeatureRelayBudgetDeclaration, FeatureRelayTaskPark, FeatureHivesModelServer, FeatureHivesSetAITool,
		FeatureHivesListModel, FeatureRelayStatusImagePull, FeatureRelayCopies, FeatureRelayStatusQuotaCause,
	}
	sort.Strings(features)
	return features
}

// CurrentCapabilities reports this binary's version, the versions of the
// schemas it writes, and its features.
func CurrentCapabilities(ctx context.Context) Capabilities {
	return Capabilities{
		Schema:         CapabilitiesSchema,
		HivectlVersion: hivectlVersion(),
		Schemas: map[string]int{
			ProfilesSchema:    ProfilesVersion,
			ResultSchema:      ResultVersion,
			RelayStatusSchema: RelayStatusVersion,
			AuditSchema:       AuditVersion,
		},
		Features: Features(),

		ContributorProtocolVersion: CurrentVersion(ctx).ContributorProtocolVersion,
	}
}

// hivectlVersion is the module version the binary was built from, or
// "(devel)" for a source build.
func hivectlVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}
