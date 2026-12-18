# Network and port requirements

This page is derived from the Go code under `src/` and the deployment manifests. Treat it as the operator-facing firewall matrix for standalone Docker Compose, Kubernetes spokes, and hub deployments.

## Inbound listeners

| Port | Where it binds | External? | Purpose |
| ---: | --- | --- | --- |
| 3001 | Docker gateway (`deploy/nginx.conf`); hub mode (`HIVE_MODE=hub`, `HIVE_HUB_PORT` override) | Yes for standalone dashboard or hub | Public dashboard front door, hub UI/API, `/contribute`, `/api/heartbeat`, SSE, and WebSocket proxy paths. |
| 3002 | Go dashboard in Kubernetes examples (`deploy/k8s/configmap.yaml` + Service) | Expose through Ingress/Route only | Dashboard/API process in Kubernetes. The Service targets 3002; TLS should terminate before it. |
| 7681 | `ttyd` and Docker stream proxy | Usually no; expose only to trusted operators | Web terminal for `/terminal`/tmux access. In Docker Compose it is published; in Kubernetes it is a Service port. |
| 18443 | Go process, loopback/agent namespace | No | MITM GitHub proxy used by iptables redirection for agent GitHub egress. Do not expose. |
| 18444 | Go process, loopback/agent namespace | No | Inference translator for OpenAI-compatible gateway backends. Do not expose. |
| 9000 | `cmd/apiproxy` default | Only if you run `apiproxy` separately | Standalone API proxy/debug tool, not part of the default hive container. |

Notes:

- `hive.yaml.example` defaults `dashboard.port` to 3001 for local/source runs. The Kubernetes ConfigMap sets it to 3002 because the cluster Service/Ingress owns the public edge. The Go default is 3002 (`defaultDashboardPort`), and the container deployments assume it: the Compose `hive` healthcheck and the Podman Quadlet unit's `HealthCmd=` both probe 3002 **first**, so a container install that keeps the example's 3001 never reports healthy — see [the Quadlet page](podman-standalone-quadlet.md#traps-measured-not-guessed). Both then probe 3001 as well, because the container serves on two ports and certifying only the Go API let a hive report healthy while the auth proxy on 3001 — the port the gateway dials — was refusing connections ([#4476](https://github.com/hivecommons/hive/issues/4476)). Only the 3002 half is coupled to `dashboard.port`; the 3001 half comes from `HIVE_PROXY_PORT`.
- Docker Compose publishes 3001 and 7681 from the `gateway` container and only `expose`s 3001/3002/7681 on the `hive` container.
- The hub is also a Go HTTP server on 3001 unless `HIVE_HUB_PORT` is set. Contributor relay defaults to `wss://hive.hivecommons.dev:3001/contribute`.

## HTTP/WebSocket paths that must pass through proxies

Reverse proxies, Routes, and Ingresses must preserve HTTP upgrade headers and long read timeouts for:

- `/api/events` — dashboard Server-Sent Events.
- `/api/contribute/ws` and hub `/contribute/ws` — contributor relay WebSocket.
- `/terminal` — ttyd WebSocket terminal.
- `/gh-setup` — GitHub App Setup URL callback.
- `/api/heartbeat` — spoke-to-hub heartbeat POSTs.

## Outbound egress

| Destination | Required by | Notes |
| --- | --- | --- |
| GitHub web/API host (`github.com`/`api.github.com` or configured GHE `base_url`/`api_url`) | Issue/PR enumeration, App token minting, git operations, `/gh-setup` verification | Agents may be routed through the local MITM proxy; the hive process itself also calls GitHub APIs. |
| Hub URL (`hub.url`) | Spokes | Heartbeats and callback polling. Must be reachable from firewalled spokes even when the hub cannot initiate inbound connections. |
| Model backends and CLI auth endpoints | Agents | Claude/Copilot/Codex/Antigravity CLIs and OpenAI-compatible gateways (`vllm`, `llm-d`, `litellm`, OpenRouter, custom). |
| Notification endpoints | Optional | `ntfy`, Slack webhooks, and Discord webhooks/bot API only when configured. |
| `discord.com` / Discord webhook hosts | Optional | Required when `notifications.discord.webhook`, `notifications.discord.factory_webhook`, or the Discord bot integration is configured. |
| Container/image registries | Deployment/auto-update | Pull hive images, watchtower updates, and any inference backend images. |
| `codeload.github.com`, GitHub, npm | Optional | Caveman mode uses a pinned HTTPS archive for the Claude, Copilot, and Gemini installer. Goose, Codex, and Aider use npm's `skills` CLI to fetch a GitHub tag. |
| Kubernetes API | In-cluster spokes/hub | Used for health/provisioning/route discovery when those features are configured. |
| Login provider issuers | Hub with multi-provider login | GitHub OAuth endpoints, plus the OIDC issuer/JWKS hosts for each configured provider (e.g. `accounts.google.com`, `login.microsoftonline.com`, `sso.redhat.com`, or your IBMid/custom issuer). |
| OCI Object Storage (`objectstorage.<region>.oraclecloud.com`) | Hub running DR backups | Only when the opt-in backup CronJob is deployed; see [backup-restore.md](backup-restore.md). |
| `api.deepgram.com:443` | Spokes with Inbox transcription via Deepgram | Only when `inbox.transcription.enabled` is true and the provider is (or `auto` resolves to) `deepgram`. The hive process itself (not an agent) uploads recording audio to Deepgram under the owner's own key, so it does not go through the agent MITM proxy; the hive also downloads the audio from the source's audio host (for Plaud, its presigned CDN link). See [inbox-transcription.md](inbox-transcription.md). |
| `generativelanguage.googleapis.com:443` | Spokes with Inbox transcription via Gemini | Only when `inbox.transcription.enabled` is true and the provider is (or `auto` resolves to) `gemini`. The hive process sends the recording to the Gemini API under the hive's own Gemini key (inline, or through the Files API for large recordings, deleted after the run). See [inbox-transcription.md](inbox-transcription.md). |
| `huggingface.co:443`, `*.hf.co:443` | Spokes with Inbox transcription via the built-in whisper | Only on the first whisper run, to download the pinned ggml model (about 148 MB for `base.en`) into `/data/models/whisper`. Nothing afterwards: decoding and transcription run on the hive with no network. Air-gapped hives pre-seed the model and set `HIVE_WHISPER_MODEL_DOWNLOAD=false`. See [inbox-transcription.md](inbox-transcription.md). |

## Hub outbound hosts

A hub (`HIVE_MODE=hub`) calls these hosts itself. An operator who denies the hub's egress by default can use this list to decide what to allow and what to switch off.

| Destination | Hub feature | Can it be turned off? |
| --- | --- | --- |
| `api.github.com` | Release tracking: the branch-tip SHA poll (every 2 minutes per tracked branch), the repository branch list, commit messages, commit dates and compare counts for the channel rows and "behind" badges, and the stable-promotion workflow runs. | Yes: `HIVE_HUB_RELEASE_TRACKING_DISABLED=true` stops the SHA poll, image-branch discovery, the release-channel resolver (including its commit messages, dates and compare counts) and the stable-promotion status reads. |
| `ghcr.io` | Release tracking: release-channel resolution (`stable`, `candidate`, `edge`), image-branch discovery from the `<branch>-latest` tags, and image checks before an upgrade rollout. | Yes, the release-tracking reads stop with `HIVE_HUB_RELEASE_TRACKING_DISABLED=true`. After a failed channel resolve or image-branch lookup the hub waits about 60 seconds before it asks again ([#19725](https://github.com/hivecommons/hive/issues/19725)). |
| `github.com` | The image-pulls snapshot (the `hivecommons/hive` package page), taken when a release line's SHA advances. GitHub OAuth login when GitHub sign-in is configured. | The snapshot stops with `HIVE_HUB_RELEASE_TRACKING_DISABLED=true`, because it only runs when release tracking finds a new SHA. Login is needed only for GitHub sign-in. |
| `raw.githubusercontent.com` | Release notes shown on the dashboard. | Fetched on demand when the release notes are opened. |
| `api.github.com` (workflow marketplace) | The nightly marketplace refresh and its first-boot seed. | Yes: `HIVE_HUB_MARKETPLACE_DISABLED=true`. |
| `api.github.com` (`hivecommons/benchmarks`) | The hourly commit of spoke benchmark records. | Only runs when spokes send benchmark records. |
| Login provider issuers | OpenID Connect and GitHub sign-in. | Needed for the providers you configure. |
| Kubernetes API, OCI Object Storage, NPS relay | Provisioning, DR backups and the NPS relay pull. | Each only when configured. |

With `HIVE_HUB_RELEASE_TRACKING_DISABLED=true` the dashboard shows "Release tracking is off" in place of the latest-image and channel rows, hides the image-pulls chart, the hub's `auto` upgrade checkbox, the `hub upgrades` kill switch, and the Upgrade buttons and spinners that would otherwise wait for a latest version, and neither the hub nor its spokes get an auto-upgrade target from the hub. Leave it unset if you rely on hub-driven upgrades. The `spoke upgrades` kill switch stays on a hosted hub, where it still refuses branch switches and digest unpins on provisioned hives; it is hidden on a hub with `HIVE_HUB_MODE=self-hosted`, which provisions no hives. A switch that is already paused stays visible either way, so it can be resumed ([#20253](https://github.com/hivecommons/hive/issues/20253)).

## Egress through a corporate forward proxy

Some environments cannot reach a destination directly — the common case is an
enterprise GitHub instance that is only reachable through a corporate HTTP
forward proxy. Hive can chain selected hosts through such a proxy with
`CONNECT`, on every path that carries TLS egress:

- the control-plane GitHub clients (App JWT / installation-token minting, REST
  and GraphQL calls);
- in-process `git` runs (knowledge sources, ad-hoc worktree provisioning),
  expressed as scoped `GIT_CONFIG_*` entries;
- the in-process MITM proxy that all agent `:443` traffic is redirected into.
  Agents keep `HTTPS_PROXY=http://127.0.0.1:<mitm-port>`; the MITM proxy dials
  the upstream proxy for matching hosts and speaks TLS (inspected flows) or
  splices bytes (passthrough flows) over the tunnel. Agents are never handed
  the corporate proxy URL.

Configure it in `hive.yaml`:

```yaml
network:
  upstream_proxy:
    url: http://proxy.corp.example:3128      # userinfo → Proxy-Authorization: Basic
    hosts: ["ghe.corp.example", "*.ghe.corp.example"]
    no_proxy: ["10.0.0.0/8"]
```

or via environment (`HIVE_UPSTREAM_PROXY_URL`, comma-separated
`HIVE_UPSTREAM_PROXY_HOSTS`, `HIVE_NO_PROXY`), which overrides the file block.
When neither is set, standard `HTTPS_PROXY`/`HTTP_PROXY`/`NO_PROXY` apply to
every host. If the proxy re-signs traffic with its own CA (a TLS-bridging
proxy such as rossoctl's cortex), set `ca_file` (or
`HIVE_UPSTREAM_PROXY_CA_FILE`) to a PEM bundle; the MITM proxy then trusts it,
in addition to the system roots, on chained TLS legs. An unreadable bundle is
logged at boot and the whole block is ignored. `hosts` patterns: exact host, `*.domain` (subdomains only),
`.domain` (domain and subdomains), IP literal, CIDR, or `*`; empty means every
host not listed in `no_proxy`. Hosts outside the rules keep the direct path.
Limitation: for `git`, only exact-host patterns can be expressed as per-URL
`http.<url>.proxy` config; wildcard/suffix/CIDR rules apply to API and MITM
traffic but not to in-process `git` unless `hosts` is empty.

Hosted hubs set this per cluster in `/data/saas/clusters.json` so new pool
slots on that cluster are provisioned with the env vars above:

```json
{
  "id": "corp-cluster",
  "upstream_proxy": {
    "url": "http://proxy.corp.example:3128",
    "hosts": ["ghe.corp.example", "*.ghe.corp.example"]
  }
}
```

Existing hive Deployments are not reconciled; patch them once with
`kubectl -n <hive-ns> set env deploy/hive -c hive HIVE_UPSTREAM_PROXY_URL=... HIVE_UPSTREAM_PROXY_HOSTS=...`.

### GitHub Enterprise behind a TLS reverse proxy (hostAliases)

Some networks expose an enterprise GitHub not through a CONNECT forward proxy
but through a **TLS reverse proxy** pinned to a fixed IP: the proxy serves a
certificate valid for the GHE hostnames on :443 and forwards to GHE, while
`CONNECT` is rejected (e.g. openresty answering `405 Not Allowed`) and direct
egress to GHE times out. `upstream_proxy` cannot express that; the fix is a
Pod `hostAliases` entry that resolves the GHE hostnames to the proxy IP so TLS
SNI/verification and every path (API, git smart-HTTP, MITM) keep working.

Hosted hubs declare it per cluster in `/data/saas/clusters.json`:

```json
{
  "id": "corp-cluster",
  "host_aliases": [
    { "ip": "129.34.104.21", "hostnames": ["github.ibm.com", "api.github.ibm.com"] }
  ]
}
```

Entries are validated at load (the IP must parse, every entry needs at least
one hostname; hostnames are lowercased). An invalid `host_aliases` block is
logged and ignored — it never drops the cluster. New pool slots on the cluster
are provisioned with the matching `spec.template.spec.hostAliases`, and a
throttled reconcile sweep (at most 3 patches per 15 minutes, since each one
rolls that hive's pod) converges existing hives on clusters the hub can reach
with kubectl. The hub also sends the aliases on every heartbeat response
(`host_aliases`), and each hosted spoke converges its own Deployment from it
(at most one check per 15 minutes, sooner when the set changes). That is the
only path on a push-reported (`pull_only`) cluster, where the hub never
patches Deployments. Convergence is exact for the hostnames `clusters.json`
lists: each resolves only to its configured IP. Unrelated hand-applied
aliases for other hosts are preserved, and a cluster with no `host_aliases`
is never touched. A spoke that cannot patch itself (missing get/patch on
`deployments/hive`) logs a WARN, as does the hub sweep when it cannot read or
patch a Deployment. Non-hub (standalone) deployments add the same
`hostAliases` block to their own pod spec.

## Restricting tunnelled agent egress (opt-in)

Agent traffic to hosts the proxy does not inspect is tunnelled to any globally
routable address by default. To narrow that, set allow and deny patterns (the
`hosts` grammar above) under `network.tunnel_egress` in `hive.yaml`:

```yaml
network:
  tunnel_egress:
    allow: [".pypi.org", "files.pythonhosted.org"]
    deny: ["203.0.113.0/24"]
```

Unset is today's behaviour. Patterns match the host the agent named or the
address it resolved to; `deny` wins, and a non-empty `allow` refuses every
other tunnelled destination. Refusals are answered `403`, logged, counted and
audited. When `network.upstream_proxy` chains the tunnel, the corporate proxy
resolves the name, so only the host the agent named is matched; an IP or CIDR
`deny` cannot catch a hostname that resolves into it. See [security-model.md](security-model.md#5-network-and-credentials)
("Operator egress policy for uninspected tunnels") for the full semantics.

## Firewall recommendations

- Public edge: expose only the dashboard/hub front door (3001 for Docker/hub, or your HTTPS Ingress/Route for Kubernetes). Keep 3002 and 7681 cluster/private unless you have an explicit operator access path.
- Internal-only: never publish 18443 or 18444 outside the pod/container network.
- Kubernetes: use a `ClusterIP` Service and terminate HTTPS at an Ingress/Route. Open 3002 from the Ingress/Route controller to the Service, and 7681 only if terminal access is required.
- Docker Compose: restrict published 7681 to trusted networks or remove that port mapping if operators do not need web terminal access.
- GitHub App callbacks: configure DNS and HTTPS so GitHub can reach `https://<hive-host>/gh-setup` when using the Setup URL flow.
