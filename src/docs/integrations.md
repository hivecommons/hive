# Integrations

What Hive works with today, and what is planned. One row per integration.
Each row links the doc that explains it. Planned and In progress rows link the tracking issue, or the page that leads to it.

Status key:

| Status | Meaning |
| --- | --- |
| **Supported** | Wired into a running code path and covered by tests. |
| **Opt-in** | Works, but an operator must turn it on, or it needs a per-backend escape hatch. |
| **Planned** | Not usable today. The linked issue tracks the work. |
| **In progress** | Started, not finished. The linked tracker lists what is left. |
| **Partial** | Usable with gaps. The linked doc lists what works and what does not. |

## Agent backends

Tiers (T1 core, T2 confined, T3 experimental) come from
[backend-support-tiers.md](backend-support-tiers.md). The source list is
`KNOWN_BACKENDS` in `config/backends.conf`. Setup for each CLI is in
[backend-setup.md](../../docs/backend-setup.md). T3 backends run in
container mode by default; local mode needs an explicit opt-in.

<table>
<tr><th>Logo</th><th>Integration</th><th>Status</th><th>Tier</th><th>Docs</th></tr>
<tr><td><img src="assets/logos/claude.svg" height="40" alt="Claude logo"></td><td>Claude Code</td><td>Supported</td><td>T1 / T2</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/githubcopilot.svg" height="40" alt="GitHub Copilot logo"></td><td>GitHub Copilot CLI</td><td>Supported</td><td>T1 / T2</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/codex-badge.svg" height="40" alt="Codex"></td><td>Codex CLI (OpenAI)</td><td>Supported</td><td>T1 / T2</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/goose-badge.svg" height="40" alt="Goose"></td><td>Goose (AAIF)</td><td>Supported</td><td>T1 pod / T3 local</td><td><a href="../../docs/goose-at-scale.md">goose-at-scale.md</a></td></tr>
<tr><td><img src="assets/logos/antigravity-badge.svg" height="40" alt="Antigravity"></td><td>Google Antigravity (<code>agy</code>)</td><td>Opt-in</td><td>T3</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/gemini-badge.svg" height="40" alt="Gemini"></td><td>Gemini CLI (hub-managed only)</td><td>Supported</td><td>Go-only, no local tier</td><td><a href="backend-support-tiers.md#the-three-tiers">backend-support-tiers.md</a></td></tr>
<tr><td><img src="assets/logos/gateway-badge.svg" height="40" alt="OpenAI-compatible"></td><td>OpenAI-compatible gateways: vLLM, llm-d, LiteLLM, watsonx, OpenRouter</td><td>Supported</td><td>Gateway path</td><td><a href="../../docs/inference-backends.md">inference-backends.md</a>, <a href="backend-support-tiers.md#gateway-path-tier">gateway-path tier</a></td></tr>
<tr><td><img src="assets/logos/muse-badge.svg" height="40" alt="Muse"></td><td>Muse Code</td><td>Supported</td><td>T2</td><td><a href="backend-support-tiers.md#retroactive-tier-record-muse-code">backend-support-tiers.md</a></td></tr>
<tr><td><img src="assets/logos/opencode-badge.svg" height="40" alt="OpenCode"></td><td>OpenCode</td><td>Supported</td><td>T2 (deny-list)</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/bob-badge.svg" height="40" alt="Bob"></td><td>IBM Bob</td><td>Opt-in</td><td>T3</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/pi-badge.svg" height="40" alt="Pi"></td><td>Pi</td><td>Opt-in</td><td>T3</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/aider-badge.svg" height="40" alt="Aider"></td><td>Aider</td><td>Opt-in</td><td>T3</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/kilo-badge.svg" height="40" alt="Kilo"></td><td>Kilo Code</td><td>Opt-in</td><td>T3</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/omp-badge.svg" height="40" alt="OMP"></td><td>Oh My Pi (OMP)</td><td>Opt-in</td><td>T3</td><td><a href="agent-configuration.md">agent-configuration.md</a></td></tr>
<tr><td><img src="assets/logos/openhands-badge.svg" height="40" alt="OpenHands"></td><td>OpenHands (legacy CLI)</td><td>Opt-in</td><td>T3</td><td><a href="backend-support-tiers.md#the-three-tiers">backend-support-tiers.md</a></td></tr>
<tr><td><img src="assets/logos/claude.svg" height="40" alt="Claude logo"></td><td>Claude Managed Agents</td><td>Experimental</td><td>Hosted execution; private self_hosted spoke, report-only, USD 25/day ledger cap</td><td><a href="agent-configuration.md#claude-managed-agents-hosted-execution">agent-configuration.md</a>, <a href="backend-support-tiers.md#hosted-execution-tier">backend-support-tiers.md</a></td></tr>
<tr><td><img src="assets/logos/openai-agents-badge.svg" height="40" alt="OpenAI Agents"></td><td>OpenAI Agents API</td><td>Planned</td><td>—</td><td><a href="https://github.com/hivecommons/hive/issues/14093">#14093</a></td></tr>
<tr><td><img src="assets/logos/omnigent-badge.svg" height="40" alt="Omnigent"></td><td>Omnigent</td><td>Opt-in</td><td>T3</td><td><a href="backend-support-tiers.md#the-three-tiers">backend-support-tiers.md</a></td></tr>
<tr><td><img src="assets/logos/qwen-badge.svg" height="40" alt="Qwen Code"></td><td>Qwen Code</td><td>Opt-in</td><td>T3 (headless-only, host)</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
<tr><td><img src="assets/logos/crush-badge.svg" height="40" alt="Crush"></td><td>Crush</td><td>Opt-in</td><td>T3 (headless-only, host)</td><td><a href="../../docs/backend-setup.md">backend-setup.md</a></td></tr>
</table>

## Local contributor inference

| Integration | Status | Execution and limitations | Docs |
| --- | --- | --- | --- |
| Apple MLX / MLX-LM through Pi | **Opt-in** | ClankeR on Apple Silicon macOS 14+, native Python 3.10+, Pi 1.4.0+; user-managed tool-capable models. MLX-LM runs on the Mac; Pi executes tools inside the contributor container with Docker Desktop host networking. No cloud fallback. Live Apple GPU inference remains unverified. | [Install and use with just](contributor-relay.md#apple-mlx-local-inference) |

Apple MLX is a first-class inference-engine choice on `/contribute`, mapped to
the actual `pi` coding backend and `mlx/<model>` provider selection. It is not
a standalone coding CLI, hosted gateway, identity provider, or Apple endorsement.
`KNOWN_BACKENDS` correctly continues to list coding executors, not inference
frameworks.

## Work sources and trackers

The governor reads work through one provider contract. The adapters live in
`src/pkg/worksource/` and are selected by `governor.work_source.type`.

<table>
<tr><th>Logo</th><th>Integration</th><th>Status</th><th>Docs</th></tr>
<tr><td><img src="assets/logos/github.svg" height="40" alt="GitHub logo"></td><td>GitHub Issues</td><td>Supported</td><td><a href="work-sources.md#type-github-default">work-sources.md</a></td></tr>
<tr><td><img src="assets/logos/github.svg" height="40" alt="GitHub logo"></td><td>GitHub Projects (v2)</td><td>Supported</td><td><a href="work-sources.md#type-github_projects--github-projects-projects-v2">work-sources.md</a></td></tr>
<tr><td><img src="assets/logos/linear.svg" height="40" alt="Linear logo"></td><td>Linear</td><td>Supported</td><td><a href="work-sources.md#type-linear">work-sources.md</a></td></tr>
<tr><td><img src="assets/logos/jira.svg" height="40" alt="Jira logo"></td><td>Jira Cloud and Data Center</td><td>Supported</td><td><a href="work-sources.md#type-jira--jira-cloud-or-jira-data-center">work-sources.md</a></td></tr>
</table>

## Forges

GitHub.com and GitHub Enterprise are the only forges a hive can fully run
against. A hive whose repositories are all on GitLab, Gitea or Forgejo boots
without GitHub credentials and finds its work through the adapters in
`src/pkg/forge/`, and a mixed hive lists each non-GitHub repository through its
own forge. How much of the rest of the loop works differs per forge: Forgejo is
furthest along, then Gitea, then GitLab. On every one of them agents still
reach the forge through the `gh` CLI wrapper. The stage engine reconciles issue
stages on GitLab, Gitea and Forgejo and PR stages on Forgejo; the advisory
report and merge gate are GitHub-only. See [Forges](integrations/forges.md)
for the supported-operations matrix and the gaps. Forgejo has its own page:
[Forgejo](integrations/forgejo.md). The remaining work is tracked in
[#22066](https://github.com/hivecommons/hive/issues/22066).

<table>
<tr><th>Logo</th><th>Integration</th><th>Status</th><th>Docs</th></tr>
<tr><td><img src="assets/logos/github.svg" height="40" alt="GitHub logo"></td><td>GitHub.com and GitHub Enterprise</td><td>Supported</td><td><a href="github-app-setup.md">github-app-setup.md</a></td></tr>
<tr><td><img src="assets/logos/gitlab.svg" height="40" alt="GitLab logo"></td><td>GitLab (SaaS or self-managed)</td><td>In progress: work discovery, comments, labels, hold and the merge primitive. Agents cannot file issues, open merge requests, clone or push</td><td><a href="integrations/forges.md">integrations/forges.md</a>, <a href="forge-app-setup.md">forge-app-setup.md</a>, <a href="https://github.com/hivecommons/hive/issues/22066">#22066</a></td></tr>
<tr><td><img src="assets/logos/gitea.svg" height="40" alt="Gitea logo"></td><td>Gitea</td><td>In progress: work discovery, comments, labels, hold, merge, and issue and pull request creation. Sandbox Job kicks clone and push, but there is no clone relay for pod-run agents, no review or CI reads and no sweeps</td><td><a href="integrations/forges.md">integrations/forges.md</a>, <a href="forge-app-setup.md">forge-app-setup.md</a>, <a href="https://github.com/hivecommons/hive/issues/22066">#22066</a></td></tr>
<tr><td><img src="assets/logos/forgejo.svg" height="40" alt="Forgejo logo"></td><td>Forgejo (self-hosted or Codeberg)</td><td>In progress: a Forgejo-only hive finds work, and agents clone, push, open pull requests and read reviews and CI; the automerge sweep merges. Some agent requests are not served yet</td><td><a href="integrations/forgejo.md">integrations/forgejo.md</a>, <a href="https://github.com/hivecommons/hive/issues/22066">#22066</a></td></tr>
</table>

## Isolation

The hub-side agent sandbox is off by default. See
[sandbox-isolation.md](sandbox-isolation.md) for the two launchers and the
per-backend confinement matrix.

<table>
<tr><th>Logo</th><th>Integration</th><th>Status</th><th>Docs</th></tr>
<tr><td><img src="assets/logos/podman.svg" height="40" alt="Podman logo"></td><td>Rootless Podman agent sandbox</td><td>Opt-in</td><td><a href="sandbox-isolation.md#current-wiring">sandbox-isolation.md</a></td></tr>
<tr><td><img src="assets/logos/kubernetes.svg" height="40" alt="Kubernetes logo"></td><td>Kubernetes Job sandbox runtime</td><td>Opt-in</td><td><a href="sandbox-isolation.md#running-sandboxed-kicks-as-kubernetes-jobs">sandbox-isolation.md</a></td></tr>
<tr><td><img src="assets/logos/openshell.svg" height="40" alt="OpenShell logo"></td><td>NVIDIA OpenShell sandbox runtime</td><td>In progress (opt-in, phase 1)</td><td><a href="sandbox-isolation.md#running-sandboxed-kicks-in-an-openshell-sandbox">sandbox-isolation.md</a> · <a href="https://github.com/hivecommons/hive/issues/17642">#17642</a></td></tr>
<tr><td><img src="assets/logos/agent-substrate.png" height="40" alt="Agent Substrate logo"></td><td>Agent Substrate sandbox runtime (CNCF Sandbox)</td><td>In progress (opt-in, phase 2)</td><td><a href="sandbox-isolation.md#running-sandboxed-kicks-in-a-substrate-actor">sandbox-isolation.md</a> · <a href="https://github.com/hivecommons/hive/issues/17695">#17695</a></td></tr>
<tr><td><img src="assets/logos/opensandbox-badge.svg" height="40" alt="OpenSandbox"></td><td>AAIF OpenSandbox (evaluation)</td><td>Planned</td><td><a href="https://github.com/hivecommons/hive/issues/14092">#14092</a></td></tr>
</table>

## Secrets and keys

Spoke secrets on the `/data` volume (API keys, the backup key, the owner's
GitHub token, the Copilot login, `github.token`) sit behind one small keystore
interface so the volume on its own no longer yields them
([security-model.md](security-model.md#5-network-and-credentials),
[#18214](https://github.com/hivecommons/hive/issues/18214)). The default
provider needs no new infrastructure; OpenBao Transit is the opt-in
alternative for operators who already run a key manager.

<table>
<tr><th>Logo</th><th>Integration</th><th>Status</th><th>Docs</th></tr>
<tr><td><img src="assets/logos/keystore-badge.svg" height="40" alt="Keystore"></td><td>Built-in keystore (<code>env</code> provider, AES-256-GCM keyed from the hub-provisioned per-hive key or <code>HIVE_SECRETS_KEY</code>)</td><td>Supported (default)</td><td><a href="env-vars.md#secrets-at-rest-keystore">env-vars.md</a></td></tr>
<tr><td><img src="assets/logos/openbao.svg" height="40" alt="OpenBao logo"></td><td>OpenBao Transit keystore provider (Vault-API compatible)</td><td>Opt-in</td><td><a href="integrations/openbao.md">integrations/openbao.md</a></td></tr>
</table>

## Meetings

| Integration | Status | Notes | Docs |
| --- | --- | --- | --- |
| Quorum (hivecommons/quorum) | **Opt-in** | Meeting MCP server hive runs as a loopback child process, or in its own pod on Kubernetes with `meetings.quorum.mode: pod`; `meetings.enabled`. | [meetings.md](meetings.md), [#18284](https://github.com/hivecommons/hive/issues/18284) |
| Vexa (Google Meet, Microsoft Teams, Zoom bots) | **Opt-in** | Shared meeting-bot gateway Quorum drives; needs `meetings.vexa.url` and a tenant key. | [meetings.md](meetings.md#setup) |
| Discord voice through Quorum | **Opt-in** | Per-hive bot token; transcription through `meetings.transcribe_url`. | [meetings.md](meetings.md#discord) |

## Ecosystem and upstream

<table>
<tr><th>Logo</th><th>Integration</th><th>Status</th><th>Docs</th></tr>
<tr><td><img src="assets/logos/cncf.svg" height="40" alt="CNCF logo"></td><td>CNCF sandbox onboarding</td><td>In progress</td><td><a href="cncf-sandbox-onboarding.md">cncf-sandbox-onboarding.md</a>, <a href="https://github.com/hivecommons/hive/issues/9846">#9846</a></td></tr>
<tr><td><img src="assets/logos/gh-aw-badge.svg" height="40" alt="gh-aw"></td><td>GitHub Agentic Workflows (gh-aw) report-only sample</td><td>Supported (sample)</td><td><a href="../deploy/gh-aw/README.md">deploy/gh-aw</a>, <a href="backend-support-tiers.md#github-agentic-workflows-on-ramp-not-a-cli-backend">tiers note</a></td></tr>
<tr><td><img src="assets/logos/goose-badge.svg" height="40" alt="Goose"></td><td>Goose-at-scale guide upstreamed to AAIF</td><td>Planned</td><td><a href="../../docs/goose-at-scale.md">goose-at-scale.md</a>, <a href="https://github.com/hivecommons/hive/issues/14095">#14095</a></td></tr>
</table>

## See also

- [Landscape and positioning](landscape.md) — how Hive compares to nearby tools.
- [Work-source provider contract](integrations/work-source-providers.md).
- [Forges: GitLab, Gitea and Forgejo](integrations/forges.md).
- [Forgejo](integrations/forgejo.md).
- [Logo sources and licenses](assets/logos/SOURCES.md).

Logos are trademarks of their respective owners. They are used here for
identification only and do not imply endorsement.
