package conformance

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CruxDeclarations is Crux's own evidence for the priority requirements, as
// references into the Crux module's source tree (paths relative to src/crux).
// SourceRefVerifier checks that each file still exists and still contains
// the named symbol, so the baseline breaks in CI when the code it cites
// moves rather than silently going stale.
//
// Requirements outside the RFC's priority set are not declared yet and are
// reported as gaps of the suite, not of Crux, until they are.
func CruxDeclarations() map[string]Declaration {
	pass := func(note string, refs ...Ref) Declaration {
		return Declaration{Status: StatusPass, Note: note, Refs: refs}
	}
	return map[string]Declaration{
		"R1": pass("clear_on_kick delivers /clear before the prompt",
			Ref{"agent/manager_kick.go", `tmuxSendLiteralForAgent(agent, "/clear")`},
			Ref{"config/agent_config.go", "ClearOnKick"}),
		"R2": pass("CLI memory drained to draft knowledge, then wiped, before the clear",
			Ref{"agent/manager_kick.go", "m.drainCLIMemoryForKick(agent, backend)"},
			Ref{"agent/cli_memory_drain.go", "func (m *Manager) drainCLIMemoryForKick"},
			Ref{"agent/cli_memory.go", "func (m *Manager) clearCLIMemoryForKick"}),
		"R3": pass("a resume kick consumes resumeSkipClear and skips the clear and drain",
			Ref{"agent/manager_kick.go", "skipClear := agent.resumeSkipClear"},
			Ref{"agent/pr_session_resume.go", "resumeKickTrigger"}),
		"R4": pass("context is read from the project (AGENTS.md, skills); agents restart clean through Lifecycle",
			Ref{"agentsmd/agentsmd.go", "type AgentsConfig"},
			Ref{"runtime.go", "Restart(ctx context.Context, name string) error"}),
		"R10": pass("real CLIs driven in tmux panes, with pane classification",
			Ref{"agent/manager_tmux.go", "func (m *Manager) tmuxSendLiteralForAgent"},
			Ref{"paneclass/paneclass.go", "func PaneShowsBlockingPrompt"}),
		"R11": pass("an exclusive delivery claim refuses a second typist; a restart abandons the rest",
			Ref{"agent/manager_kick.go", "kickDelivering.CompareAndSwap(false, true)"},
			Ref{"kick.go", "ErrAgentBusy"},
			Ref{"agent/kick_delivery_pause.go", "func (m *Manager) kickAbandonedErr"}),
		"R12": pass("each kick's output is archived to its own log",
			Ref{"agent/kick_logs.go", "func (m *Manager) archiveKickLogLocked"}),
		"R13": pass("agents are declared in hive.yaml",
			Ref{"config/agent_config.go", "type AgentConfig struct"}),
		"R14": pass("mode gates at the relays and at the proxy",
			Ref{"agent/manager_modes.go", "func (m *Manager) AuthorizePROpen"},
			Ref{"proxy/rules.go", "func AllowedByMode"}),
		"R16": pass("pinned checkouts; sandbox and Kubernetes Job runs return the real exit code",
			Ref{"checkout/checkout.go", "Commit"},
			Ref{"sandbox/sandbox.go", "res.ExitCode = cmd.ProcessState.ExitCode()"},
			Ref{"kubejob/kubejob.go", "podExitCode"}),
		"R17": pass("credentials stay with the proxy, push broker and tool approval",
			Ref{"pushbroker/pushbroker.go", "pushCredentialHelper"},
			Ref{"proxy/inference_auth.go", ""},
			Ref{"toolapprove/decide.go", "func Decide"}),
		"R18": pass("a failed preflight stops the run",
			Ref{"kubejob/preflight.go", "func (o Options) preflightFailure"},
			Ref{"sandbox/failreason.go", "type FailError"},
			Ref{"sandbox/substrate_preflight.go", "func (p *SubstratePreflighter) Check"}),
		"R43": pass("per-host MITM with SNI and GHE trust; policy per request",
			Ref{"proxy/github_proxy_mitm.go", "func (p *GitHubProxy) proxyHTTPHostFor"},
			Ref{"proxy/github_proxy_sni.go", "func extractSNI"},
			Ref{"proxy/ghe_trust.go", ""}),
		"R44": pass("unknown method and path combinations are denied",
			Ref{"proxy/rules.go", "Unknown operations are"},
			Ref{"proxy/rules_deny.go", "func DeniedMessage"}),
		"R45": pass("GraphQL inspected by top-level mutation, GitHub and Linear",
			Ref{"proxy/rules.go", "func topLevelMutationFields"},
			Ref{"proxy/linear_rules.go", "func IsLinearGraphQLPath"}),
		"R46": pass("connections mapped to agents by uid; scope, pause and auto-merge applied",
			Ref{"proxy/github_proxy_identity.go", "func (p *GitHubProxy) identifyAgentByUID"},
			Ref{"proxy/github_proxy_policy.go", "func (p *GitHubProxy) agentRepoScopeRefusal"},
			Ref{"proxy/github_proxy_policy.go", "func (p *GitHubProxy) repoPauseRefusal"},
			Ref{"proxy/github_proxy_policy.go", "func (p *GitHubProxy) autoMergeRefusal"}),
		"R47": pass("write_surface_enforce, lane_write_guard and write_counters",
			Ref{"proxy/github_proxy_policy.go", "func (p *GitHubProxy) writeSurfaceEnforceRefusal"},
			Ref{"proxy/lane_write_guard.go", ""},
			Ref{"proxy/write_counters.go", "type WriteCounts"}),
		"R48": pass("prose, slash commands, trailers, sign-off and push target checked outbound",
			Ref{"proxy/outbound_prose.go", "restProseKeys"},
			Ref{"proxy/outbound_slash_commands.go", ""},
			Ref{"proxy/outbound_trailer.go", ""},
			Ref{"proxy/push_signoff.go", "type pushCommit"},
			Ref{"proxy/push_person_pr.go", ""}),
		"R49": pass("inference routing, auth injection, budget, context window, refusal, resilience, translation",
			Ref{"proxy/inference_route.go", "type InferenceRoute"},
			Ref{"proxy/inference_auth.go", ""},
			Ref{"proxy/inference_budget.go", ""},
			Ref{"proxy/inference_context_window.go", ""},
			Ref{"proxy/inference_refusal.go", ""},
			Ref{"proxy/inference_resilience.go", ""},
			Ref{"proxy/anthropic_translate.go", ""}),
		"R50": pass("denial_message on every refusal; violations and tunnelled egress audited",
			Ref{"proxy/denial_message.go", "func ProxyDenialBody"},
			Ref{"proxy/github_proxy_violations.go", "func (p *GitHubProxy) recordViolation"},
			Ref{"proxy/tunnel_egress_audit.go", "func (p *GitHubProxy) auditTunnelEgress"}),
		"R51": pass("egress redirected with an exempt mark; plain forwarding guarded",
			Ref{"egressmark/egressmark.go", "func Mark"},
			Ref{"proxy/plain_forward_guard.go", "func plainForwardAllowPrivate"}),
		"R52": pass("forge hosts are registered, not hard-coded",
			Ref{"proxy/forge_hosts.go", "func RegisterForgeHost"}),
	}
}

// SourceRefVerifier returns a VerifyRef that resolves each Ref.Path under
// root and, when Ref.Symbol is set, requires the file to contain it. A path
// that leaves root, or a URL, is refused: this verifier only vouches for
// source it can read.
func SourceRefVerifier(root string) func(Ref) error {
	return func(r Ref) error {
		if r.Path == "" || filepath.IsAbs(r.Path) || strings.Contains(r.Path, "://") {
			return fmt.Errorf("not a path under the source root")
		}
		clean := filepath.Clean(r.Path)
		if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("path leaves the source root")
		}
		data, err := os.ReadFile(filepath.Join(root, clean))
		if err != nil {
			return err
		}
		if r.Symbol != "" && !strings.Contains(string(data), r.Symbol) {
			return fmt.Errorf("symbol %q not found", r.Symbol)
		}
		return nil
	}
}
