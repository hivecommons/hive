package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/hivecommons/hive/crux/api/callback"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/rossoctl"
	cruxruntime "github.com/hivecommons/hive/crux/runtime"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/github/requestwatch"
)

// bootAgentsDeps carries the effects of bootAgents that outlive the call
// (#7571, step 2): every goroutine the phase starts and the two collaborators
// that touch /data or a signing key. The manager itself is constructed for
// real — in-process construction is pure — so a test can assert on the wiring the
// phase installs on it (resolvers, hooks, App auth, minter) while the loops
// that would otherwise poll tmux, token caches and request directories for
// the rest of the test binary's life are recorded instead of started.
type bootAgentsDeps struct {
	// startAgentLoops starts the per-agent token refresh, the credential
	// watchdog, the Copilot session refresh and the repeat-failure monitor
	// (which only clears row state while the check is off). All are unconditional
	// (see the comments at the call site for why each must not gate on App
	// state at boot), and each runs on a named, panic-attributed goroutine
	// (#28086).
	startAgentLoops func(ctx context.Context, mgr crux.Runtime)
	// prepareRequestDirs creates the agent-facing request queues;
	// startTokenAccessAudit folds the per-UID wrapper events into the audit
	// log. Both run regardless of App state.
	prepareRequestDirs    func(logger *slog.Logger)
	startTokenAccessAudit func(ctx context.Context, logger *slog.Logger)
	// startRequestRelays starts the PR/issue/review/merge request watchers
	// on the App client. Only reached through armRequestRelays, the
	// usable-App gate. The returned channel closes once every watcher loop
	// has exited after ctx is cancelled, so the relay supervisor can hand
	// over to a rebuilt client without two watchers overlapping (#9621).
	startRequestRelays func(ctx context.Context, c *github.Client, r requestRelays) <-chan struct{}
	// startSelfAuthoredSweep is automerge.StartSelfAuthoredAutoMergeSweep;
	// its channel closes once the sweep loop has exited.
	startSelfAuthoredSweep func(ctx context.Context, c *github.Client, maxMerges int, acmmAllowed bool, acmmLevel *int, opts automerge.Options) <-chan struct{}
	// buildMinter is buildAgentMinter; only consulted when mint.enabled.
	buildMinter func(cfg *config.Config, logger *slog.Logger) (crux.AgentMintIssuer, error)
	// startPermissionsWatcher is cruxruntime.StartPermissionsWatcher. The
	// default spawns it under the named panic guard (#28086): the watcher
	// runs for the life of the process (it hands itself a background context
	// that is never cancelled), so a panic in it must be attributed to its
	// name before the process dies.
	startPermissionsWatcher func(logger *slog.Logger)
	// newRuntime is newHostedRuntime: the runtime selected by CRUX_MODE.
	// Fakes keep the real in-process runtime (construction is pure) and
	// substitute only when asserting the unavailable-mode exit.
	newRuntime func(cfg config.RuntimeConfig, opts ...cruxruntime.Option) (hostedRuntime, error)
	// registerRossoctl is registerRossoctl; called only when rossoctl.enabled.
	registerRossoctl func(rossoctl.Endpoints)
	// startHiveCallback serves the hive capabilities to a sidecar runtime
	// over the callback endpoint (crux/api/callback). Only called when
	// CRUX_MODE=sidecar; fakes record the capability set.
	startHiveCallback func(ctx context.Context, caps callback.Capabilities, logger *slog.Logger) error
	// superviseRuntime starts the sidecar's child supervisor and probe
	// loop (agent_runtime_supervise.go; hivecommons/hive#14138 stage 4).
	// Only called when CRUX_MODE=sidecar; fakes record it.
	superviseRuntime func(ctx context.Context, s *cruxRuntimeSupervision)
	// exit terminates the process when no runtime can be built. os.Exit in
	// production; fakes record it.
	exit func(code int)
	// startForgeRequestRelay runs the forge-only hive's request relay
	// (hivecommons/hive#19670). nil starts none, which is what fakes get.
	startForgeRequestRelay func(ctx context.Context, r *forgeRequestRelay) <-chan struct{}
}

// requestRelays is the authorization the five request watchers are started
// with. Kept as a struct so a fake can assert every relay was armed with the
// manager's own gate rather than a permissive stand-in.
type requestRelays struct {
	prOpen    github.PRRequestAuthorizer
	holdLabel func(agentName, repo string) bool
	issueOpen github.IssueRequestAuthorizer
	review    github.ReviewRequestAuthorizer
	merge     github.MergeRequestAuthorizer
	// mergePolicy builds the merge relay's lane-policy gate for the client
	// the relays run on (the auto-merge engine's RelayMergeRefusal). nil
	// installs no gate.
	mergePolicy func(*github.Client) github.MergeRequestPolicyGate
	// nativeQueueOptedIn builds the auto_merge.native_merge_queue opt-in
	// check (repo and base) for that client (the auto-merge engine's
	// NativeQueueOptedIn). nil raises the merge-queue-required banner on
	// every repo.
	nativeQueueOptedIn func(*github.Client) func(repo, base string) bool
	// trainAdmission builds the merge engine's answer to an approval on a base
	// it lands with merge trains (AdmitApprovedToTrain) for that client. nil
	// keeps every approval on the ordinary path.
	trainAdmission func(*github.Client) func(ctx context.Context, repo string, number int) bool
	// mergeTrainLandGate builds the merge train's last tested-tree check and
	// landed note (the auto-merge engine's MergeTrainLastCheck /
	// MergeTrainLanded) for that client, so MergePRVia asks them around its
	// merge call (hivecommons/hive#26341). nil installs no gate and every
	// merge behaves as before.
	mergeTrainLandGate func(*github.Client) (github.MergeTrainLastCheckFunc, github.MergeTrainLandedFunc)
	// forgeMerge routes a relayed merge for a repo on GitLab/Gitea through
	// that forge's merger. nil keeps every repo on the GitHub path.
	forgeMerge github.ForgeMergeSelector
	pushBranch github.PushBranchRequestAuthorizer
	// topic applies a sandboxed kick's spooled topic request to its agent's
	// bead store (hivecommons/hive#18572). nil refuses topic requests.
	topic  github.SandboxTopicHandler
	step   func(path, agent string)
	logger *slog.Logger
}

// defaultBootAgentsDeps takes the daemon's logger so the five crux loops
// startAgentLoops starts and the permissions watcher are named and
// panic-attributed (#26055, extended to every spawn path in #28086): a
// panic in any of them is logged with the loop's name, panic value and
// stack before the process dies as it always did.
func defaultBootAgentsDeps(logger *slog.Logger) bootAgentsDeps {
	return bootAgentsDeps{
		startAgentLoops: func(ctx context.Context, mgr crux.Runtime) {
			spawnBackgroundLoop(logger, "scoped-agent-token-refresh", func() { mgr.StartAgentTokenRefresh(ctx) })
			spawnBackgroundLoop(logger, "credential-watchdog", func() { mgr.StartCredentialWatchdog(ctx) })
			spawnBackgroundLoop(logger, "copilot-session-refresh", func() { mgr.StartCopilotSessionRefresh(ctx) })
			spawnBackgroundLoop(logger, "transcript-activity-refresh", func() { mgr.StartTranscriptActivityRefresh(ctx) })
			spawnBackgroundLoop(logger, "repeat-failure-monitor", func() { mgr.StartRepeatFailureMonitor(ctx) })
		},
		prepareRequestDirs: github.PrepareRequestDirs,
		startTokenAccessAudit: func(ctx context.Context, logger *slog.Logger) {
			github.StartTokenAccessAuditWatcher(ctx, logger)
		},
		startRequestRelays: func(ctx context.Context, c *github.Client, r requestRelays) <-chan struct{} {
			github.ConfigureDestinationMerges(automerge.DefaultDestinationMergeDirectory())
			if r.mergePolicy != nil {
				c.SetMergeRequestPolicyGate(r.mergePolicy(c))
			}
			if r.nativeQueueOptedIn != nil {
				c.SetNativeQueueOptedIn(r.nativeQueueOptedIn(c))
			}
			if r.trainAdmission != nil {
				c.SetTrainAdmission(r.trainAdmission(c))
			}
			if r.mergeTrainLandGate != nil {
				c.SetMergeTrainLandGate(r.mergeTrainLandGate(c))
			}
			if r.forgeMerge != nil {
				c.SetForgeMergeSelector(r.forgeMerge)
			}
			// The sandbox spool's issue and topic kinds (#18572, #18573):
			// the same issue gate the issue relay uses, installed before
			// any watcher reads it.
			c.SetSandboxSpoolRelays(r.issueOpen, r.topic)
			c.SetSandboxStepHandler(r.step)
			return joinDone(
				startRequestWatchers(ctx, requestwatch.New(c, r.prOpen, r.issueOpen, r.holdLabel, nil), r.logger),
				c.StartReviewRequestWatcher(ctx, r.review, nil),
				c.StartMergeRequestWatcher(ctx, r.merge, nil),
				c.StartPushBranchRequestWatcher(ctx, r.pushBranch, nil),
			)
		},
		startSelfAuthoredSweep: func(ctx context.Context, c *github.Client, maxMerges int, acmmAllowed bool, acmmLevel *int, opts automerge.Options) <-chan struct{} {
			return automerge.StartSelfAuthoredAutoMergeSweep(ctx, c, maxMerges, acmmAllowed, acmmLevel, opts)
		},
		buildMinter: func(cfg *config.Config, logger *slog.Logger) (crux.AgentMintIssuer, error) {
			m, err := buildAgentMinter(cfg, logger)
			if err != nil {
				return nil, err
			}
			return m, nil
		},
		startPermissionsWatcher: func(logger *slog.Logger) {
			spawnBackgroundLoop(logger, "permissions-watcher", func() { cruxruntime.StartPermissionsWatcher(logger) })
		},
		newRuntime:             newHostedRuntime,
		registerRossoctl:       registerRossoctl,
		startHiveCallback:      startHiveCallback,
		superviseRuntime:       func(ctx context.Context, s *cruxRuntimeSupervision) { s.start(ctx) },
		exit:                   os.Exit,
		startForgeRequestRelay: startForgeRequestRelay,
	}
}
