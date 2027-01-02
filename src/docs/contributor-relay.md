# ClankeR contributor relay

ClankeR lets you lend your AI coding tool to a hive. A **CLI** is a command-line program; its **backend** is the tool selected for the relay to drive. A **hive** assigns tasks from a project's work queue. The **relay** runs on your machine, receives a task, drives your chosen tool/model, and reports the result, including any **PR** (pull request), over a WebSocket connection. Your **registration token** identifies you to that hive; it is separate from your coding-provider login and the task's forge credential.

For labels that make work eligible or ineligible for contributors, see [Hive Labels and Control Signals](labels-and-control-signals.md). For help getting to your first PR, [Join our Discord](https://hivecommons.dev/discord).

The hive operator chooses eligible repositories, labels, and models. You choose the coding tool, model, and machine. Your provider credentials stay local; Hive supplies short-lived forge access for each assigned task.

Contributor assignments support GitHub and Forgejo repositories. GitHub tasks use a GitHub App; Forgejo tasks require an HTTPS forge and an operator-configured integration scoped to the individual repository, acting as a dedicated Forgejo user (`contributor_login`) that is never the hive's own user. A contributor the operator maps in `forgejo.integration.contributor_identities` gets their own Forgejo user and per-repository integration audience; everyone else keeps the shared user. A mapped user's assignment or `/claim` counts in the claim gate, because it names one person; the shared user's is still ignored, and neither login is trusted for automerge or close-on-merge. Before a Forgejo credential is handed out, the hub checks that it acts as the expected user and does not act as the hive or write to the hive's other repositories; a credential that fails any check is never sent. A Forgejo task's PR must come from the branch `hive-task/<task id>`, which the relay names in the prompt, and is credited to the `forge_login` the assignment carries. See [Forgejo contributor task credentials](forge-app-setup.md#contributor-task-credentials). GitLab and Gitea repositories remain excluded from the catalog and issue selection.

When actionable issues on unsupported forges are skipped, `task_unavailable.filtered` includes `unsupported_forge` with the number skipped. An unrestricted relay receives `no_matching_work`; a relay with a selected repository scope receives `no_selected_work` and only counts matching repositories. Forgejo repositories also match existing `gitea` scope IDs on the same host. The ready queue identifies unsupported repositories as `unsupported_forge` in withheld diagnostics.

Forgejo repositories without a valid per-repository audience or HTTPS forge
configuration are omitted from the catalog and withheld as
`missing_forgejo_credential`. Relays must advertise `forgejo_contributor_v1`;
otherwise selection reports `forgejo_capability_required`. Only contributor,
trusted and merger tiers can receive Forgejo task credentials; other tiers are
filtered as `forgejo_tier_ineligible`. External execution is not supported for
Forgejo tasks (`forgejo_external_execution_unsupported`).
Forgejo assignments also require the claims ledger and its live admission
checks to be enabled. If admission cannot be verified, the task is not
assigned and no task credential is delivered.
On GitHub, with the claims ledger enabled, an assignment whose contributor
claim is refused or cannot be checked (for example while GitHub is
rate-limiting the hive) is rolled back the same way: the relay receives
`task_unavailable` with `filtered: {claimed_by_pr: 1}`, and no lease or
claim is left behind ([#22749](https://github.com/hivecommons/hive/issues/22749)).

## Pick your route

| You want to… | Read |
| --- | --- |
| Complete your first contributed task | [Basic setup](#basic-setup) → [Choosing a model](#choosing-a-model) → [Check your quota protection](#check-your-quota-protection) → [What happens on a task](#what-happens-on-a-task) |
| Use a Linux desktop app instead of a terminal | [Forager](https://github.com/hivecommons/forager) runs the relay for you. It has no releases yet and is not ready for general use; to try a test build and report what does not work, follow [Testing Forager](https://github.com/hivecommons/forager/blob/main/docs/testing.md) |
| Work for two Hives simultaneously with different models (v6) | [Concurrent isolated relays](#concurrent-isolated-relays) |
| Run the same relay several times at once (v6) | [Run several copies of one relay](#run-several-copies-of-one-relay) |
| Know what your trust tier allows and how to move up | [Contributor trust tiers](contributor-trust-and-roles.md#contributor-trust-tiers) |
| Configure or troubleshoot a running contributor | [Operator reference](#operator-reference), [CLI backends](#choosing-a-cli-backend), or [repository scope](#contributor-repository-scope) |
| Decide what a hive offers contributors | [Admin: configuring the queue](#admin-configuring-the-queue-governor-config--hub) and [claim behavior](#how-the-hub-picks-work-for-contributors) |
| Implement or debug a relay | [Protocol and implementation reference](#protocol-and-implementation-reference), [DECLARE](#capability-declaration-declare), and [compatibility](#protocol-compatibility) |

You do not need the operator or wire-protocol sections to start one relay. In those sections, a **lease** is temporary task ownership; a **claim** reserves an issue; a **fence** rejects stale results from an old assignment; **mint** means issue a short-lived token; and **admission** means checking whether work is allowed. A runtime **incarnation** identifies one lifetime of a process. “Pane chrome” means terminal status decorations, not task output. Stage `072` means returning an existing PR to its contributor for repair, not starting a new issue.

### What your agent can see

The hub grants task context only for the task it assigned. When `task_mcp.remote_enabled` is on, `task_assign` includes a lease-scoped MCP server (`mcp.url`, `mcp.token`, `mcp.expires_at`). The relay writes it as a standard `mcpServers.hive_task` config for the launched CLI and omits the token from the debug task file. `mcp.url` is always the assigning hive's own public address: its `dashboard.public_url`, or its `hub.dashboard_url` when the hive is linked to a hosted hub. A hive with neither sends no `mcp` block, and your agent works the task without the task MCP.

That MCP lease is read-only and bound to the task id, contributor session identity, repo, issue/PR number, and the hub's task lease. It keeps working for as long as the hub keeps that lease alive, which every progress report from your relay does, up to `mcp.expires_at`, a hard cap 24 hours after assignment. It can call `task_context`, `related_work`, `ci_health`, and `context_bundle` for that task's repo and related issue/PR set only. Asking for another repo or task returns a typed refusal in the tool's `data` field and is audited by the hub. Releasing, completing, failing, yanking, or expiring the task revokes the MCP token with the task lease.

## Basic setup

For a homelab service with accounts independent of the host, use the
[published-image Compose example](../examples/contributor-isolated/README.md).
It keeps GitHub, Codex, Hive configuration and work in a named volume and
requires no host GitHub or provider CLI installation.

### From source

Use this route to run the relay from a **`hivecommons/hive` checkout**, not from the documentation-site repository. The `justfile` is at the Hive repository root.

Before registering, have:

- Git and [`just`](https://just.systems/) installed, plus GitHub CLI (`gh`) and a GitHub account you can sign in to.
- Your selected [coding backend](#choosing-a-cli-backend) and its provider authentication ready. The host preflight checks the host CLI/login; container mode runs the image's copy, so also check that the image supports that backend.
- A running Docker or Podman for the recommended container route. Native `local` mode instead needs host tools including Node and, for interactive sessions, tmux 3.2 or newer for relay credential masking. It also needs the backend-specific confinement/consent requirements below and is not equivalent to a container. If an existing tmux server was started with relay-only credentials in its process environment, restart it without those credentials to remove the original environment values. The launcher masks the new pane and removes those names from the server-global environment.
- A hive chosen from the [Hive Hub](https://hive.hivecommons.dev). Open **that hive's `/contribute` page** for its current address and backend-specific setup instructions.

If you do not already have a Hive checkout, use the standard single-relay
setup below. For concurrent named instances, use the
[v6 setup instructions](#concurrent-isolated-relays) instead.

```bash
git clone --branch v5 https://github.com/hivecommons/hive.git
cd hive
```

From that checkout's root, replace `hive.example.com` with the host from the chosen hive's `/contribute` page. It is only a placeholder. This example uses Claude; choose your backend before running setup:

```bash
export HIVE_HUB=wss://hive.example.com/contribute
just contribute-check claude
just contribute-setup claude
just contribute-hive
```

`compose-contributor.yaml`, `Dockerfile.contributor`, and the `just contribute-hive` recipe are the reference container path. Native mode is available through `just contribute-hive <backend> local` when a container runtime is not desired.

`contribute-setup` is one-time per hive: it registers you (your GitHub identity plus a registration token stored in `${HOME}/.config/hive/contributor.env`), authenticates `gh`, and verifies the CLI backend you chose. Every hive also serves a landing page at **`https://<hive-dashboard>/contribute`** with live queue stats and copy-paste setup commands tailored to the CLI you pick.

Without `gh`, a client that ran GitHub's sign-in itself can pipe the token to `hivectl contribute github-sign-in --stdin`, then register with `hivectl hives add`. The container launch then mounts a read-only copy of that sign-in as the container's `~/.config/gh` instead of the host's; see [GitHub sign-in without the gh CLI](hivectl.md#github-sign-in-without-the-gh-cli).

`contribute-hive` starts the relay in one of two modes:

```bash
just contribute-hive               # containerized (recommended) — relay + CLI in docker or podman
just contribute-hive claude local  # host mode — relay + CLI directly on your machine, in a tmux session
```

Containerized mode auto-detects the runtime — docker first, then podman — and can be forced with `export HIVE_CONTAINER_RUNTIME=podman`.

**Rootless Docker.** `just contribute-hive` detects rootless Docker (`docker info` lists `name=rootless` under security options). In that mode the host user is container root and the image's `dev` user is an unmapped sub-uid, so the 0600 `contributor.env` bind mount would be unreadable (`contributor.env: Permission denied`). The recipe instead copies `~/.config/hive` and `~/.config/gh` into 0700 staging directories, chowns them to uid 1000 through the user namespace (file modes are unchanged, so `contributor.env` stays 0600), mounts the copies, and removes them on exit. Files the relay writes in the container (`relay-status.json`, `hubs-seen.json`, the pid file) therefore land in the staged copy, not in `~/.config/hive`. If an auto-detected docker still fails at startup with `Permission denied` and podman is installed, the recipe retries once with podman and prints a one-line reason. An explicit `HIVE_CONTAINER_RUNTIME` is never overridden. Rootful Docker and Podman launch exactly as before.
The resolved runtime is passed into the container, so the "attach to the CLI" hints printed from inside it (the status line, and the banner shown when the CLI needs a login) name the engine that actually launched it ([#5145](https://github.com/hivecommons/hive/issues/5145)). In host mode there is no container, and those hints are a plain `tmux attach -t <session>`.

The `just contribute-hive` container defaults to the same workload ceiling as
`contribute-k8s`: 4 GiB of memory and 2 CPUs. Its combined memory-and-swap cap
is also 4 GiB, so the container cannot consume another 4 GiB from host swap
after reaching the RAM limit. Tune the local container for a larger or smaller
machine with `HIVE_CONTAINER_MEMORY` and `HIVE_CONTAINER_CPUS`:

```bash
HIVE_CONTAINER_MEMORY=6g HIVE_CONTAINER_CPUS=3 just contribute-hive claude
```

Set either override to `none` to omit that limit on a host that cannot enforce
the corresponding cgroup controller.

These overrides affect containers started on your machine, including each copy
started by [`just contribute-relays`](#run-several-copies-of-one-relay); Kubernetes
keeps the resource requests and limits rendered in its generated manifest.

Use `just contribute-check <backend>` before registering to catch missing CLIs or obvious auth gaps.

## Standby mode

Standby mode is additive to the contributor protocol. A relay started with
`HIVE_STANDBY=1` still authenticates normally, then sends `standby_declare`
after `auth_ok` when the hub advertises `standby_v1`. The declaration reuses the
same configuration fields the relay already reports (`cli_backend`, `model`,
`reasoning_effort`, and optional advisor fields) and may narrow the lanes with
`HIVE_STANDBY_LANES=quality,ci-maintainer`.

```bash
HIVE_STANDBY=1 HIVE_STANDBY_LANES=quality just contribute-hive claude
# or
just contribute-standby claude
```

While S3 is live, standby is connection state only: the hub records the live
declaration and acknowledges it, but nothing dispatches. Closing the socket
releases standby implicitly; `standby_release` can release lanes without closing
the ordinary contributor connection.

## Bounded batches

A relay normally keeps asking for work for as long as it runs. To spend a
fixed slice of a quota window, start it with a cap on new tasks:

```bash
HIVE_MAX_NEW_TASKS=2 just contribute-hive claude
```

- The relay takes at most `N` new tasks. Once task `N` is assigned it stops
  asking for new work; the task already running is not interrupted.
- It stays connected, so the hub can still push `fix-pr` rework for the PRs
  it opened (and any other PR the hub returns to you). Rework is never
  counted against the cap, and a new task the hub pushes anyway is declined.
- A hub that advertises `fix_only_ready_v1` is still asked, with a `ready`
  that sets `fix_only: true`: it answers with a queued fix, including rework
  queued while the relay was offline, or `task_unavailable` with reason
  `fix_only_no_fix`, never a new issue. (A relay whose role produces work on
  its own cadence and has no work lane is answered `agent_role_no_work_lane`
  instead, with a "nothing due" message; it is handed no fix either,
  [#26207](https://github.com/hivecommons/hive/issues/26207).) The relay then
  asks again at the poll interval, or sooner when the answer carries
  `retry_after_s` (the hive shares rework in turn across contributors and has
  an item reserved, or another contributor is waiting). An older hub is not
  asked at all and only pushes rework.
- While idle, it re-reads the PRs this run opened or reworked every five
  minutes (`HIVE_BATCH_POLL_INTERVAL`) with your own `gh` login. Once each one
  is merged, closed, or labelled `stage/085-needs-decision`,
  `stage/090-ready-for-human-merge` or `stage/100-merge-queue`, the relay
  exits cleanly and the container stops. A capped run whose tasks opened no
  PR exits at the next poll once it is idle.
- A tracked PR that your `gh` login cannot read is logged at every poll and
  dropped after three unreadable polls in a row, so the run cannot wait on it
  forever.
- A bounded run (either variable set) declines every eval task, before and
  after the cap: evals are not counted against `HIVE_MAX_NEW_TASKS`, they are
  simply not taken.

To come back later and clear returned PRs without taking new work:

```bash
HIVE_FIX_ONLY=1 just contribute-hive claude
```

A fix-only run tracks the PRs whose rework it receives and exits once they
clear, or after it has sat idle for `HIVE_BATCH_IDLE_TIMEOUT` (default `60m`
for a fix-only run; unset for a capped run). The timeout takes `90m`, `6h`,
`3600s` or a bare number of minutes; `0` disables it.

The relay only sees a PR's URL when the agent reports one, so a PR it cannot
attribute to a task is not waited on. Unset, none of these options changes
the relay's behaviour.

## Hardened mode: the contributor container in a krun microVM

Container mode can optionally run the contributor container inside a
[libkrun](https://github.com/libkrun/libkrun) microVM, so the agent gets its
own guest kernel instead of sharing yours. It is **opt-in only**; without it
nothing changes, and a plain container remains a fully supported way to
contribute.

```bash
export HIVE_CONTAINER_OCI_RUNTIME=krun   # or put it in ~/.config/hive/contributor.env
CONTRIBUTOR_MODE=headless just contribute-hive claude
just contribute-hive omp                 # interactive, through the VM console
just contribute-hive omp krun            # same as HIVE_CONTAINER_OCI_RUNTIME=krun, for one launch
```

`HIVE_CONTAINER_OCI_RUNTIME` is honoured from the environment or from
`contributor.env`; `krun` as the recipe's mode argument is equivalent and
goes through the same preflight. The accepted modes are `docker` (the
default), `local` and `krun`; an unknown mode or backend is refused before
the image is pulled (#13249). Once it is set, the launch never falls back to a plain
container, to docker or to local mode: it either starts the contributor under
krun or refuses with the reason. `krun` is the only accepted value; Kata
Containers is not supported here because it does not run under podman.

**What it protects, and what it does not.** The microVM puts a second kernel
between the agent and your **host kernel**, so a kernel or container-escape
bug inside the guest no longer lands directly on your machine. It does **not**
protect:

- **credentials** — `GH_TOKEN`, the read-only `~/.config/gh` mount,
  `contributor.env`, provider logins and the staged CLI config are inside the
  guest, and an injected prompt can still read them;
- **network egress** — the guest still reaches the hub, GitHub, model backends
  and your LAN;
- **mounted paths** — `~/.config/hive` and the staging directory are still
  mounted read-write.

libkrun's own security model is that the guest and the VMM *"pertain to the
same security context"*: host resources the VMM can reach can potentially be
reached by the guest through it. Container hardening flags (seccomp,
capabilities, SELinux labels) therefore apply to the **VMM process**, not to
the workload inside the guest (libkrun#913). Known open upstream issues
include a virtio-fs escape report (libkrun#329), stop signals not reaching
the guest (crun#2158, libkrun#10) and `claude` hanging as non-root
(libkrun#804); keep crun current (CVE-2025-24965 was fixed in crun 1.20).
Rootless-only mode avoids CVE-2026-84042, which affects rootful krun with
`krun.use_passt`.

**Requirements and refusals.** The launch refuses, before anything starts:

- any engine other than **rootless podman** — `HIVE_CONTAINER_RUNTIME=docker`,
  no podman installed, or podman running rootful. With
  `HIVE_CONTAINER_RUNTIME` unset, krun mode uses podman even when docker is
  installed (the docker-first detection is unchanged for everyone else);
- **local mode** — krun mode is container mode;
- the **`pi`** backend, which needs host networking to find a local model
  server; the **`omp`** backend for the same reason, but only when you opted
  in with `HIVE_OMP_HOST_NETWORK=1` and a working model (the primary model or,
  when prewalk is enabled, its `prewalk.into` target, or a subagent model in
  `task.agentModelOverrides`) is served on this host
  (without the opt-in, or when both working models are hosted, omp runs in
  krun); and, with
  `CONTRIBUTOR_MODE=headless`, any backend with no headless entry in the relay
  (for example `omp`, which runs interactively instead);
- **macOS**, where podman's containers already run inside a Linux VM. Other
  hosts without usable hardware virtualisation (such as WSL2 without nested
  virtualisation) fail the preflight below.

**Preflight.** Before the contributor starts, the recipe checks that
`podman --runtime=krun info` resolves the runtime, that you can open
`/dev/kvm` for reading and writing (group membership alone is not always
enough, crun#1894), and that a throwaway run of the contributor image under
krun (1 GiB memory, 1 vCPU, 768 MiB guest RAM) reports a kernel release
different from the host's and has the krun marker `/.krun_config.json`. Any
failure names the check and exits without starting the contributor.

**Install.** On Fedora: `sudo dnf install crun-krun` (it pulls in `libkrun`
and registers the `krun` runtime). On Fedora Atomic / bootc hosts, layer it:
`sudo rpm-ostree install crun-krun` (or add it to your bootc image) and
reboot. Then make sure your user can open `/dev/kvm`, typically by joining
the `kvm` group and logging in again: `sudo usermod -aG kvm "$USER"`.

**Sizing.** `HIVE_CONTAINER_MEMORY` stays the container's memory limit and
the guest gets 75% of it, rounded down to whole MiB (3072 MiB at the `4g`
default); the rest is headroom for the VMM, because a guest given the whole
limit was OOM-killed by the host once its page cache filled.
`HIVE_CONTAINER_CPUS` also sets the vCPU count, rounded up and kept between 1
and 16. With `none`/`0`, krun's defaults apply (1 GiB guest; vCPUs follow the
host's CPU count, at most 16) and the banner says so. A CPU value that is not
`none`, `0` or a positive number is refused.

**What you see.** The startup banner adds an `Isolation: microVM (krun)` line
with the guest kernel, memory and vCPUs. On a host that is itself a virtual
machine the banner warns that **nested krun is untested and may be
unstable**. An exit the runtime reports as OOM-killed names the VM memory as
the cause; an exit 137 without that report is a stop (every krun stop ends
in SIGKILL, because the stop signal does not reach the guest).
The relay also declares the capability `isolation_class: microvm-krun` to the
hub, which shows it on the Operations tab as `isolation:microvm-krun` and never
routes or admits on it. The recipe sets it with `HIVE_ISOLATION_CLASS`, and also
passes your host's kernel release as `HIVE_TEAM_KERNEL_RELEASE`, so opt-in team
metadata reports the host's kernel, not the guest's (#12200).
`just contribute-stop` removes contributor containers that podman reports
ran under krun, which also ends the VMM and deletes the relay's token cache
with the container, and deletes the relay PID record. `hivectl`'s relay
controls report that they are not supported under krun.

**Interactive sessions.** Without `CONTRIBUTOR_MODE=headless`, krun mode runs
the backend interactively, which is how interactive-only backends such as
`omp` run (#12202). The krun handler refuses `podman exec`, so the session is
reached through the microVM's **console** rather than `exec ... tmux attach`:
the recipe starts the container with `--interactive --tty`, the entrypoint
keeps a tmux client on the console, and the recipe prints the attach command
and the detach keys instead of an `exec` command or a tmux hint:

```bash
podman attach hive-contributor-omp-<id>   # reach the session
# Ctrl-P Ctrl-Q                           # detach; the contributor keeps running
```

Attach from another terminal while the recipe waits for the container (it
does not stream the console as relay logs, because the console is the
session's screen). Leave with **Ctrl-P Ctrl-Q**: Ctrl-C and Ctrl-D go to the
session. Attach again to return. Ctrl-C in the recipe's own terminal, or
`just contribute-stop`, stops and removes the contributor. Relay log lines
are also written to the console and can overlap the session's screen;
tmux's `Ctrl-B r` redraws it.

**Costs and caveats.**

- Small-file I/O is slower through virtio-fs: a `git clone` plus one test
  suite measured about **1.8×** a plain container.
- Listeners on port 0 inside the guest fail (libkrun#818).
- `bwrap` and the codex sandbox work in the guest, unlike in a plain rootless
  container.
- `podman compose` with the docker-compose provider silently ignores
  `runtime: krun`; use `just contribute-hive` for krun mode.

### Homebrew

Homebrew is an additional way to install the relay without cloning this
repository:

```bash
brew install hivecommons/hive/contribute
```

The formula installs `hive-contribute`, a wrapper around a pinned contributor
image. Linux uses Apptainer; macOS requires a configured Docker, Podman, or
Lima runtime. See the [tap README's platform notes](https://github.com/hivecommons/homebrew-hive#platform-reality)
and [credential inputs](https://github.com/hivecommons/homebrew-hive#runtime-inputs-passed-through)
for runtime prerequisites and authentication for your chosen CLI backend.
Installing the formula does not register you with a hive.

For a new registration, choose a hive from the [Hive Hub](https://hive.hivecommons.dev)
and open its `/contribute` page to identify its dashboard URL. Replace
`hive.example.com` with that dashboard's host and `YOUR_GITHUB_USERNAME` with
your GitHub username:

```bash
curl --fail --show-error --silent --max-time 15 \
  -X POST https://hive.example.com/api/contribute/register \
  -H 'Content-Type: application/json' \
  -d '{"github_username":"YOUR_GITHUB_USERNAME"}'
```

This is the same registration endpoint used by `just contribute-setup`; it
does not need a GitHub token or an Authorization header. Save the returned
`registration_token` privately: it is shown only once. If the response says
"Already registered", it will not contain a token. Reuse your existing
`contributor.env` from that hive, or follow
[Moving the relay to another machine](#moving-the-relay-to-another-machine)
to recover access.

Create a private config file (these commands preserve an existing file):

```bash
mkdir -p "$HOME/.config/hive"
(umask 077; touch "$HOME/.config/hive/contributor.env")
chmod 600 "$HOME/.config/hive/contributor.env"
```

Edit `~/.config/hive/contributor.env` to contain the following, replacing the
host and token with the values for the **same hive** and choosing an
authenticated backend. If you already use multiple hive profiles, keep
their existing hub/token pairs instead of replacing them with this single-hive
example.

```sh
HIVE_HUB=wss://hive.example.com/contribute
HIVE_REGISTRATION_TOKEN=YOUR_REGISTRATION_TOKEN
AGENT_BACKEND=claude
```

The wrapper mounts this directory and the image entrypoint reads the file.
Start the relay from the directory you want to use as its workspace:

```bash
hive-contribute
```

## Choosing a model

Set the model before starting the relay:

```bash
export AGENT_MODEL=claude-sonnet-4-6   # or gpt-4o, gemini-2.5-pro, …
just contribute-hive
```

(For goose, the container passes `AGENT_MODEL` on as `GOOSE_MODEL`; a `GOOSE_MODEL` of your own is used only when `AGENT_MODEL` is unset.) The model is declared to the hive when the relay connects. If the hive's Model Filter rejects it, the relay prints the hive's accepted patterns and exits — switch models and reconnect:

```text
This hive accepts the following models:
  - claude-opus*
  - claude-sonnet*
Set your model: export AGENT_MODEL=<model>
```

For model detection and OMP advisor details, see [Model reporting details](#model-reporting-details).

## Check your quota protection

The quota guard checks your provider's remaining allowance **before accepting new work**. Its default reserve is 20%; it is not a guarantee that a task cannot exhaust a window or spend paid credits. Protection requires a usable reading for the correct provider/account.

| Backend/source | Protection you can rely on |
| --- | --- |
| Automatic-reader candidates `claude`, `codex`, `agy`, `gemini`, `kiro`, and `copilot` (only with `HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE` set to a positive integer) | A working publisher, installed provider CLI, matching credentials/account, and usable reading are required. This is the guard's reader set, **not** a promise that every candidate is a contributor backend (Gemini, for example, has no relay launch wiring). |
| `pi` | **No built-in compatible reader**, including `openai-codex`, `openrouter`, and `anthropic` models. Supply an explicit reading for the selected Pi provider/account; Claude/Codex credential stores are not substitutes. |
| Other backend or custom reader | Supply `HIVE_CONTRIBUTOR_QUOTA_READING_FILE` or `_JSON` as documented in [Provider adapter sources](#provider-adapter-sources). A provider adapter existing elsewhere does not mean the relay automatically reads it. |

Read the relay's startup/hold diagnostics, not only its connected status:

- `unprovisioned` means there is no usable route to a reading. **Work is held**, whatever the tool, with reason `quota_unmeasurable` (in `relay-status.json` as `quota_hold_reason`, in `hivectl relay status` as `reason`, and in the `quota_hold` frame). That includes a tool the hive has no quota reader for (`pi`, and every tool not in the first row above): without a reading the relay cannot tell included allowance from paid credits, so taking work is a choice, not the default ([#28257](https://github.com/hivecommons/hive/issues/28257)). To run without quota protection on purpose, set `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit`; the startup warning stays. For one relay, `hivectl hives relay edit <name> --budget-kind local|pay_per_use` takes work with no reading, as `admit` does, without the process-wide variable (the relay reads `HIVE_CONTRIBUTOR_BUDGET_KIND`), and `--monthly-cap <usd>` holds new tasks with reason `budget_hold` once the month's estimated spend, recorded by hivectl in `budget-state.json`, reaches it (`HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD`; #25051 H20). A `codex` API-key login reported as `available` with no windows is unaffected. A standalone `copilot` relay gets a built-in reading only when `HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE` is set to the plan's included premium requests per month. The publisher then reads `GET /users/{login}/settings/billing/premium_request/usage` with the relay's `gh` login, which needs billing read access. A 403 holds the relay as `unknown`. Without a configured reading, the existing budget and admit options apply.
- A relay with a local model server (`hivectl hives relay edit <name> --model-server <url>`, [hivectl](hivectl.md)) gets `HIVE_LOCAL_MODEL_URL` and `HIVE_LOCAL_MODEL_KEY_ENV` from its projected env. The key variable is optional, except on a Linux host where the server listens only on loopback: the gateway forwarder authenticates every connection with that key, so without one the launch fails closed (see [hivectl](hivectl.md)). The launcher passes the container `HIVE_LOCAL_MODEL_ENDPOINT` (loopback rewritten to the host alias, and on a Linux host bridged by a gateway forwarder the launcher owns when the server is bound only to loopback, #25178 — both launchers do this, the Justfile recipe and hivectl's built-in one) and, when a key variable is named, `HIVE_LOCAL_MODEL_KEY` by name only; the entrypoint maps them to `ANTHROPIC_BASE_URL`/`ANTHROPIC_API_KEY` (claude) or `OPENAI_BASE_URL`/`OPENAI_API_KEY` (codex, opencode). Its tasks carry `local_model: true` on the activity record.
- A configured reading that is missing, malformed, `unknown`, or `stale` **holds** work. A fresh publisher marker can also make a missing automatic reading hold. In the derived default pool dir, a `stale` reading with no fresh publisher marker is a dead publisher's leftover that nothing will refresh, so it counts as `unprovisioned`, handled as above, and logs a one-time warning ([#22729](https://github.com/hivecommons/hive/issues/22729)).
- A `codex` API-key login has no subscription windows. When `auth.json` contains an API key, or sets Codex's own `auth_mode: "apikey"` alongside an `OPENAI_API_KEY` or `CODEX_API_KEY` environment variable, the publisher writes an `available` reading with `auth_mode: "api_key"` and no windows. The relay **admits** work with a one-time warning that each task spends metered API credits. A ChatGPT login always wins; an environment key alone does not prove the login mode, so an ambiguous failed probe still holds ([#19932](https://github.com/hivecommons/hive/issues/19932), [#19943](https://github.com/hivecommons/hive/issues/19943)).
- A low reading names the window/reserve; a held relay retries automatically. An explicit contributor pause still wins when headroom returns.

With an explicitly configured shared pool, `just contribute-quota status` inspects its scoped controls; use the **same pool/account/backend configuration** as the running relay. It is not proof of provider headroom by itself. Do not select `continue-*` or turn the guard `off` just to make setup look successful. See [shared-pool setup](#sharing-one-quota-reserve-across-those-relays), [guard policy](#the-contributor-quota-guard-holds-before-the-provider-refuses), and [publisher mechanics](#how-the-reading-reaches-the-guard-kubestellarhive6967) for reserves, consent, markers, and mixed-version rules.

## What happens on a task

1. A successful connection logs `Connected to …`, followed by `Authenticated with … as … (tier: …)`, plus `[hive: <name>]` when the hive states its display name on `auth_ok` (`hive_name`; the relay shows it lowercased with dashes, so "hivecommons hive" reads `hivecommons-hive`). A hub that sends no name leaves the relay on the short name derived from the hostname. Authentication is not yet a task assignment.
2. The hive assigns an issue that fits your [trust tier](contributor-trust-and-roles.md#contributor-trust-tiers) and its filters. When it assigns you nothing, the relay prints one plain sentence instead of a raw reason code. The hive's `no_matching_work` reason covers both an empty queue and a queue whose every issue was dropped for you by a filter the hive does not name on the wire (cooldown, a disabled or denied repository, an open or recently merged PR already claiming the issue, your own work, your CLI, trust tier or quota), so the relay never claims the queue is empty from it. It says `No work was assigned to you on <hive> right now. The hive may have nothing queued, or nothing that matches your setup (CLI, trust tier, repo, quota).`, then asks the hive's public `/api/contribute/status` for `actionable_items` and follows up once with either `<hive> has N actionable items, but none was assigned to you` or `<hive> reports 0 actionable items, so nothing is queued there right now`. `The queue for <hive> is empty` is printed only when the hive explicitly answers `queue_empty` (sent when no actionable item was seen at all, [#19052](https://github.com/hivecommons/hive/issues/19052)). A `no_matching_work` answer may also carry an optional `filtered` object mapping each filter that dropped candidates (`disabled_repo`, `unsupported_forge`, `missing_forgejo_credential`, `forgejo_capability_required`, `forgejo_tier_ineligible`, `forgejo_external_execution_unsupported`, `operator_hold`, `cooldown`, `no_work_verdict`, `failure_cooldown`, `reclaim_cooldown`, `in_flight`, `claimed_by_pr`, `excluded`, `role_mismatch`, `denied_by_filter`, `assigned_to_others`, `live_gate`, `close_permission`, `archived_repo`, `ci_pressure`, `repo_unmintable`, `repo_out_of_scope`, `repo_push_hold`, `fork_archived`, `fix_repo_unavailable`, and for PR rework the role-work lane lists `rework_claimed`, `rework_cannot_push`, `rework_author_first`, `rework_other_author`, `rework_cooldown`, `rework_handouts_spent`, `rework_operator_hold`, `rework_repo_out_of_scope`, `rework_disabled_repo`, `rework_no_stage_record`, `rework_no_longer_offered`, `rework_not_checked_yet`, `rework_only_trust_gate`, `rework_queued_cannot_push`) to a count; relays that do not know a key may print it as is. Every repository-level drop is counted: an item the hive will not offer you appears in the counts — an eligible issue in a repository the App cannot mint a token for reads `repo_unmintable`, one outside your acknowledged repo scope reads `repo_out_of_scope`, one in a repository your fork-push hold books reads `repo_push_hold`, one in a repository whose fork of yours is archived (every push to it is refused) reads `fork_archived`, and one whose issue-body declaration names a fix repository the hive cannot start a task session for reads `fix_repo_unavailable` — so the "N listed items were not offered to you" arithmetic never silently omits an item. A `no_selected_work` answer may also carry `filtered.unsupported_forge`, or one of the Forgejo keys above, when selected repositories cannot be served for that reason. The relay stays connected, says each state once, repeats only a short `Still no work assigned` line every ten minutes, backs off from checking every 30 seconds to every 5 minutes while the answer stays the same (with more than one hive the 30 second poll rotation is kept), and prints `Work available on <hive>, claiming <repo>#<n>` when work appears. Refusals that do name their filter are worded differently: `capability_mismatch` (`filter: capability`), `no_selected_work` (`filter: repo`), `tier_disabled` (`filter: level`) and `hourly_limit` / `daily_limit` / `concurrency_limit` (`filter: quota`). With several hives on one relay every line names its hive by a short public name (the name the hive states on `auth_ok`, or else the hostname with `hosted-` and the 4-character suffix stripped, for example `hosted-<name>-ab12.<domain>` shows as `<name>`), and when every enabled hive is idle one line says so (`All 3 queues are empty, nothing to do right now.` only when each is confirmed empty, otherwise `No work was assigned to you on any of the 3 hives right now`). The state is also written to the relay status file as `queue_state` (`no-match`, `queue-empty`, `filtered:<filter>`, `working`, `waiting-on-cli`), per hive as `queue_state` and `actionable_items` on each `subscriptions` entry, and shown when you attach as one compact tmux status row, for example `alpha: idle: no match | beta: empty | gamma: working #123`. The per-retry `Requesting work ...` and `Cancelled ready retry ...` bookkeeping lines are internal and only printed with `HIVE_RELAY_DEBUG=1`. Other reasons may require the hive operator, not another registration. When new work is shared in turn across contributors ([#26265](https://github.com/hivecommons/hive/issues/26265)) the counts may name `contributor_turn` (kept for another contributor whose turn it is) or `contributor_continuity` (PR rework kept for the contributor who opened it or last worked it), and the answer may carry `retry_after_s`: the relay then asks again after that many seconds (bounded to 5s..5m) instead of backing off, so a turn the hive keeps for you is not lost while you wait.
3. The relay prepares the checkout, injects a short-lived GitHub token, and drives your coding CLI. In interactive mode, use the **attach command printed by your launch** to watch the tmux session. Container mode prints the Docker/Podman form; native mode prints `tmux attach`. Headless backends have no interactive pane.
4. Progress is reported every 2 minutes; completion/PR metadata is reported when the CLI finishes. Check the linked PR and its checks, not just a local “success” line. PRs retain the task's base branch, required hold gates, and DCO sign-off (`git commit -s`).
5. To stop your foreground relay, press **Ctrl-C** in the terminal running it; detaching from tmux is not stopping the relay. The relay cleans up its connection. If work is in flight, it is not thereby completed: inspect the PR/worktree and the hive's recorded task state before deleting local work or starting another relay.

Completed tasks that open a PR count toward automatic [trust-tier promotion](contributor-trust-and-roles.md#contributor-trust-tiers) (`newcomer` to `contributor` after 5) and the public `/leaderboard`. Once your PRs merge or close, the leaderboard also shows your MTTR (the median time from the hive assigning you an issue to your PR merging) and your rework (pushes after a red CI or a review kickback), all-time and for the last 30 days. The Rankings table on the public `/contribute/leaderboard` tab shows the 30-day values in its MTTR and Rework columns, with all-time and the sample size in the tooltip; see [Clanker MTTR and rework](operator-reference.md#clanker-mttr-and-rework). Contributors receive short-lived task credentials, not long-lived repository credentials. [Task execution reference](#task-execution-reference) explains checkout, base-branch, and recovery safeguards.

## Operator reference

The first-task route ends above. The following sections cover custom launch settings, multiple sessions/hives, queue administration, and failure recovery; the wire protocol is separated below.

Operators can publish a short **Help & community** list with `contribute.help_links` (Governor → Hub and `/contribute` Management). Onboarding and Operations show it, and `auth_ok` sends it for the relay to print once. Use joinable community links: Discord `https://discord.com/channels/<server>/<channel>` URLs require existing server membership; `https://hivecommons.dev/discord` lets newcomers join.

### ClankeR-run hive agents

A contributor's ClankeR can run a hive agent role itself, so the hive reports that role as running in the ClankeR, as its own row naming the role and the person, rather than relabelling the hive's own agent of that role. This is a separate, stricter path than `hub.contribute_delegatable_roles`: a role being delegatable to a contributor relay never makes it runnable by a ClankeR, and neither list inherits from the other. Two settings in the contributor relay section of the Settings dialog control it, and both ship empty, so nothing is permitted until an operator writes it down:

- `hub.clanker_agent_roles` lists the roles a ClankeR may run at all. `supervisor` is never runnable and is dropped if listed.
- `hub.clanker_agent_grants` lists explicit grants, each one contributor `login` and one `role`. A grant for one role does not admit another, and one login's grant says nothing about another's. A grant for a role that `hub.clanker_agent_roles` does not list is refused at load, because it could never take effect.

A contributor may run a role only when the role is listed and they hold a grant for that same role; the hive's ordinary identity, trust-tier and agent-enabled checks still apply. `scanner`, `quality` and `outreach` need the `contributor` tier; every other role, including `reviewer` and `ci-maintainer`, needs `trusted`, and an unknown role never resolves below `trusted`. Removing a role or a grant closes any live ClankeR connection it no longer allows at the next config save and, for changes made outside the dashboard, within one heartbeat window; task requests re-check the grant too. No restart is needed.

A granted role also needs a work lane before a ClankeR can take anything for it. A runner checks `GET /api/contribute/role-trust?role=<role>` before starting, reads the lane with `GET /api/contribute/role-work?role=<role>`, and claims items with the `role-work` claim, renew and release routes. The reviewer can run several workers from `bin/reviewer-farm.sh` and deliver each verdict through `POST /api/contribute/review-verdict`; a granted `scanner` runs the same farm with `start --role scanner`, working the scanner lane instead of the review queue. A granted `hive-doctor` files through `hive-doctor-file`. The lane table, claim lifecycle, farm settings, verdict grants and doctor volume limits are in [Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md).

#### Pointing a ClankeR at CI work

CI work is per pull request (a failing check on a specific head), not per issue, so the `ci-maintainer` role has its own lane, `ci_queue`. To point a ClankeR at it:

1. Enable the `ci-maintainer` agent on the hive, list it in `hub.clanker_agent_roles`, and add one `hub.clanker_agent_grants` entry per identity, exactly as for any other role. Nothing about the CI lane widens the gate.
2. Give the grant to a login that can push. The ClankeR pushes the fix to the PR's head branch with its own login; the claim issues no task credential and no key is lent on this path, so the grantee needs `write` or `admin` on the repository or must be the PR's author (the push-rights table under [Rework queue](#rework-queue) says who can push to which head branch). A grantee who cannot push ends the turn with a `not_writable` report and the hive withholds that head from the lane, so it is not re-offered every claim window.
3. Run the ClankeR with `bin/clanker-run.sh --role ci-maintainer`, or `HIVE_SCANNER_ROLE=ci-maintainer bin/scanner-worker.sh run` — the lane worker, not a relay (the websocket refuses a `ci-maintainer` relay issue work). It reads the lane from `GET /api/contribute/role-work?role=ci-maintainer`, the same surface every other role uses, so there is no second queue to wire, and claims with the same `POST /api/contribute/role-work/*` calls as the reviewer lane (one holder per PR; the claim TTL defaults to 60 seconds with a 15 second floor, and every response carries the live `claim_ttl_s`).

What each item carries, what the lane withholds and why (unpushable fork heads, reds the hive has triaged as not fixable by a push, PRs the hive's own fixer holds), the `held` and `fixer_queue_*` markers, and the `snapshot_stale` signal are described once, in [Point Clankers at CI work](clanker-hive-agent-roles.md#point-clankers-at-ci-work). The two points an operator should know before granting: the lane is rebuilt from the hive's last stored enumeration, not a fresh forge read, so a PR that went green since that cycle is still listed until the next enumeration lands and the ClankeR must re-check `head_sha` and the checks before pushing; and a fork PR only its author and the fork's owner can push (maintainer edits off) is never listed, since no grantee's login could push the fix.

How many CI ClankeRs can run at once: the safe ceiling is **one ClankeR per distinct red or unstable PR**, never more. Two workers on one PR cannot both hold it (the second claim is refused by name), so parallelism comes only from how many separate PRs are red at the same time. Practically, start with two or three and watch the lane depth: each worker must call renew well inside the claim TTL (read `claim_ttl_s` from the claim response; the default is only 60 seconds, so renew every ten to twenty seconds, not every few minutes) or its claim expires and the PR is re-offered to someone else, and a hive restart does not free them: claims live in a durable ledger in the contributors data directory, so a held PR stays held until its TTL lapses. A worker that finishes early should release explicitly so the item returns to the lane at once instead of waiting out the TTL.

#### External worker presence

An external runner does not open a contributor relay socket, so the dashboard cannot see it from its connection table alone. `POST /api/contribute/worker-presence` is the small presence channel that makes such a worker visible in the left menu's **All agents** list. It is role-agnostic: any configured agent role a caller is granted (`scanner`, `reviewer`, `quality`, `ci-maintainer`, `architect`, and the rest) can announce itself.

The body names the role, one instance, the items the worker is working on, and a heartbeat lifetime:

```
curl -sS -X POST "$HIVE_URL/api/contribute/worker-presence" \
  -H "Authorization: Bearer $HIVE_REVIEWER_TOKEN" -H "Content-Type: application/json" \
  -d '{"role":"reviewer","instance":"worker-3","items":[{"repo":"owner/name","number":42,"kind":"review","state":"working"}],"ttl_s":120}'
```

The response reports `ok`, `display_only`, `login`, `role`, `instance`, `since`, `expires_at`, `ttl_s` and the stored `items`. Authentication and authorization are the same as `role-work`: a server-verified identity (`resolveVerifiedContributorIdentity`) plus `localClankerGate` (`hub.clanker_agent_roles`, `hub.clanker_agent_grants` and the role's trust tier). A heartbeat is idempotent per `(login, role, instance)`; a second instance of the same login and role is a separate roster entry, which the dashboard sidebar shows as a child row under one ×N row for that person and role. `ttl_s` defaults to 120 seconds and is clamped to a 30 to 900 second floor and ceiling. A record disappears when its TTL lapses, and an empty `items` array clears the instance's active work while keeping the row until then. A worker that is stopping signs off with `{"role":..., "instance":..., "leaving":true}` on the same route, under the same authentication and gate: the hive removes that one `(login, role, instance)` row at once and answers `{ok, display_only, login, role, instance, left, removed}` (`removed:false` when the row was already gone). The TTL is then only the backstop for a worker that could not sign off, so a client should keep it to a few missed heartbeats. **Omitting** `items` is different: it only refreshes the lease and leaves the reported work untouched, so a heartbeat from another tool on the same instance cannot wipe a claimed PR. One announcement carries at most 16 items, each `repo` is at most 140 characters, and the roster payload renders at most 2048 items in total, so the display stays bounded.

A stored record is not evidence that the grant still exists. The hive re-runs the live `localClankerGate` for every presence row on every render, the same check it applies to a relay connection, so a revoked role, grant or trust downgrade takes effect on the roster immediately instead of when the TTL lapses: the row STAYS (the worker is still heartbeating, and "connected but will be refused" is a state the operator must see, not one the roster hides) but is marked `notAuthorized` with the hub's own refusal as the reason, and it stops covering its role, which is reported unregistered again. An owner can act on that row from All agents — Authorize writes the missing grant, Block revokes it and refuses the runner — while a plain reader sees the state with no actions. A worker refused from its first heartbeat (its role is not in `hub.clanker_agent_roles` yet, or its login has no grant) is listed the same way: the POST still answers 403, and the row lasts as long as the worker keeps heartbeating. That row carries no items, keeps no lane claim alive, is given only to a login with a contributor profile, and is bounded at 32 per login and 256 in total.

Presence is **display only** — with one exception. A presence record is never a relay connection and never satisfies contributor-first coverage, keeps a fix task alive, holds a fix-queue dispatch (that sweep reads relay presence), or counts toward `max_runners` (the runner counts and the governor's `clanker_agent_runners` read relay rows only). The exception is role-work lane-claim liveness (hivecommons/hive#25724): once a lane claim's last renewal is older than the presence window, the claim stays in flight only while its holder has live presence - for a `login#instance` holder that instance's own unexpired worker-presence row (an empty `items` list is enough) or a row of the same login and role naming the item in a non-terminal state, for a bare login a relay heartbeat or any row of the login for the role - and is otherwise released on the next lane listing or cleanup tick with reason `holder_not_live`. A worker that keeps renewing its claim is never released this way, with or without a heartbeat, and with the default claim TTL (shorter than the presence window) the TTL alone ends a dead holder's claim. A hive that has just restarted judges no holder absent until the process has been up for the longer of `hub.clanker_lane_holder_boot_grace_s` seconds (default 300) and a whole presence window (15 minutes at the defaults), because presence is empty after a restart while claims are read back from the ledger, and a holder that heartbeats at its normal cadence must have had time to be seen. Only the relay rows in the roster come from real connections; presence rows carry `"transport":"external"` so the UI can tell them apart. `GET /api/contribute/worker-presence` returns the live external workers plus an `unregistered` list: every role a contributor holds a Clanker grant for that has neither a live relay nor a fresh presence heartbeat **and** has a reason to want a runner — runnable work waiting in its lane, a configured replica floor, or a grant that caps `max_runners`. That list is how an operator sees that something a Clanker may run SHOULD be running and is not; a granted role whose lane is empty and whose runners are deliberately at zero stays quiet. Because it names worker logins and the PRs they hold, the GET requires the same server-verified identity as the POST; it is not anonymous.

### The live roster and what a row shows

The **All agents** rows are read from `GET /api/clankers/roster`, which the dashboard polls every 5 seconds on its own, apart from the status payload. The answer is built at request time from the live records: the websocket hub's connections and the tasks dispatched to each (relay rows), the presence table (external rows), the lane claim ledger, and the role turn ledger. It reads no status snapshot and calls no forge, so it stays fast while `/api/status` is slow. An instance leaves the roster when it signs off, when its heartbeat lifetime lapses, or as soon as its socket closes, and a group's `xN` is the number of rows under it. Work no connection or heartbeat shows is a row too, read from the hive's own ledgers: an open scheduled turn (one item, `kind` `turn`, `source` `turn`, no number, and as `repo` the repository the turn focuses on when its worker names one) and a lane claim whose worker sends no heartbeat, listed under the claim's own instance while its holder keeps renewing it. Those rows leave when the turn finishes or the claim stops being renewed, not on a sign-off or a socket close; a turn that never reports its end stops showing after 50 minutes, or 10 for one the worker never confirmed.

A relay that connects without a role is task-driven: it takes whatever task the hive offers. Such a session holds no lane claim, so the hub's own dispatch record says what it holds. The same answer lists these sessions apart from the role rows, as `task_agents` with `task_count`, and the left menu draws them under **ClankeRs with tasks**, one heading per person. A session is listed while it is signed in and its heartbeat is current, the same rule as a role row.

Each instance row shows a state (`working`, `producing`, `remediating`, `reviewing`, `delivering`, `claiming`, `idle`, `connecting`; `producing` is a role's own scheduled turn, and a role whose queue effect is not `produces` reads `working` through it), the item with its head when the worker reported one, how long the instance has had the item, when the instance was last heard from, and the claim behind the item with the time it has left.

Between the contributor id and the `×N` count, each agent row has a small sparkline of the past 24 hours. The line is how many workers the agent had, in steps and scaled to the agent's own maximum; the shade under it is how many of them were busy (neither idle nor connecting). Its tooltip gives the count now, the lowest and highest, and the time and size of the last change. The hive samples the roster about once a minute into five-minute buckets, kept in `/data/agent-scale-history.json`, so the line survives a restart or an upgrade; the first three minutes after a start are left out, because workers are still reconnecting then. An agent with no history yet has an empty space there, and in a narrow menu the sparkline shrinks, then the contributor id is shortened, then the sparkline goes, so that the agent name and the count stay whole. The page reads it from `GET /api/clankers/scale-history` once a minute.

For an external worker the claim ledger decides what the row holds, not the worker's last heartbeat:

| The heartbeat says | The ledger says | The row shows |
|---|---|---|
| item A | this instance holds A | A, `claim … left` |
| item A | this instance holds B | B, flagged **mismatch** |
| nothing (idle) | this instance holds B | B, flagged **mismatch** (not flagged while the worker says it is `claiming`) |
| item A | another holder has A | A marked `claimed by another`, flagged **mismatch** |
| item A, and the worker names a `claim_instance` | no live claim on A | A marked `no live claim`, flagged **mismatch** (the claim lapsed or was released) |
| item A, no `claim_instance` | no live claim on A | A marked `no live claim`, not flagged (the worker may not use the lane at all) |

The **mismatch** chip's hover carries the hub's own sentence. A claim is paired with a row by the `claim_instance` the heartbeat names; for a worker that names none, by the farm's naming (the claim instance ends in the presence instance) and then by a claim of the same login and role on the item the heartbeat reports. A relay row is never rewritten: its items are the hub's own dispatch record.

The section prints its own freshness: `updated Ns ago`, counted from the newest poll answer or agent-status frame, whichever came last. After 30 seconds without either, the line reads `ClankeR status last updated 3m ago; the rows show that moment`, and its hover says why the last poll failed. The rows are not dimmed and their ages stand still, because old news on the page says nothing about the workers. A hub that does not serve the route (404) leaves the rows to the status payload, as before.

A heartbeat may carry three optional, display-only fields for this: `phase` (`idle`, `claiming`, `reviewing`, `delivering`, `working` for a scanner turn), `claim_instance` (the instance sent on lane claims) and a per-item `head_sha`. A worker that sends none of them is listed as before.

`bin/reviewer-farm.sh` uses the endpoint for every worker: it announces the claimed PR when the review turn starts, refreshes every 30 seconds for the worker's whole life with a lifetime of three missed beats (90 seconds), sends its `phase` (`claiming` during a claim pass, `reviewing` during the turn, `delivering` while `bin/hive-review-verdict.sh` posts a verdict, `working` for a whole scanner turn, `idle` otherwise), the head under review and its `claim_instance` with every beat, clears the item when the turn finishes or the claim is released, and signs off with `leaving:true` when the worker exits or is stopped (SIGTERM or SIGINT), inside `HIVE_REVIEWER_FARM_SIGNOFF_TIMEOUT_SEC`. A failed heartbeat is logged once and never stops the farm. Any other external runner (a CI Clanker, a quality Clanker) should call the same endpoint from the same choke point; `bin/hive-review-verdict.sh` also refreshes presence after a recorded verdict unless `HIVE_WORKER_PRESENCE=0` is set, and it omits `items` so that refresh does not clear the farm's claimed PR.

## Optional local spend and egress view

Because the relay runs outside any hive's proxy, a contributor who wants their own per-request spend and egress view on that machine can follow [Cortex alongside a ClankeR](integrations/clanker-cortex.md), a third-party tool Hive does not ship or require and that changes nothing about admission, task credentials or completion reporting.

## Apple MLX local inference

This optional **local contributor** route uses the existing **Pi coding agent**
with a custom `mlx` provider. MLX is the inference framework; **MLX-LM is not a
coding agent**. Pi owns file edits, shell/test tools, streamed tool execution
and conversation history; ClankeR retains assignment, GitHub credentials,
cancellation, progress and PR-result reporting. There is no hosted-provider
fallback, no new hub backend, and no change to other Pi providers.
The bundled `mlx-pi-extension.js` delegates to Pi's existing OpenAI-compatible
stream implementation with a loopback-only, redirect-rejecting fetch transport.
The private `hive-mlx` API name intentionally cannot run without this extension,
so a missing/failed extension cannot silently bypass the transport boundary.

### Supported machines and boundaries

- **Apple Silicon Macs only**, macOS **14+**, native arm64 Node and **Python
  3.10+**. Intel Macs, Rosetta processes and Linux inference hosts are not
  supported by this integration. See the [MLX installation requirements](https://ml-explore.github.io/mlx/build/html/install.html).
- The protocol was checked against **MLX-LM v0.32.2**'s
  [server implementation](https://github.com/ml-explore/mlx-lm/blob/v0.32.2/mlx_lm/server.py)
  and Pi's [custom model configuration](https://github.com/badlogic/pi-mono/blob/main/packages/coding-agent/docs/models.md).
  The contributor image pins Pi 1.4.0; this route requires **Pi 1.4.0+** for its
  guarded inference transport. Other MLX-LM versions must pass the same
  streaming tool-call/result check; older text-only servers will fail it.
- MLX-LM runs **natively on the Mac**, outside the Linux relay container.
  The container does not install MLX or access the Apple GPU. Use **Docker
  Desktop 4.34+** with **Settings → Resources → Network → Enable host
  networking** enabled by you. See [Docker's host networking limitations](https://docs.docker.com/engine/network/drivers/host/#docker-desktop),
  including incompatibility with Enhanced Container Isolation. This reuses Pi's
  existing `--network host` exception and exposes host-local services to the
  agent container; filesystem/config staging isolation remains unchanged.
- **Podman machine and Kubernetes are not supported** for this Mac loopback
  route: their `localhost` is not the Mac. Do not solve that by making MLX-LM
  listen on `0.0.0.0`. Only literal loopback HTTP URLs ending in `/v1` are
  accepted; endpoint redirects, credentials in URLs and hosted URLs are refused.
- Host execution (`just contribute-hive pi local`) retains Pi's existing
  refusal without `HIVE_PI_DANGEROUSLY_RUN_UNCONFINED=1`. Pi has **no host
  sandbox** on that path; the container is the recommended coding boundary.

### Explicit setup (source checkout)

On your chosen hive's `/contribute` page, select **Apple MLX**, macOS and
Containerized mode, then enter your already-downloaded model's exact ID or
absolute path. The page generates these actual `just` commands; the public
hub's `/contribute#apple-mlx` section links here too.

Install `just`, `gh`, native Node **22.19+**, and Pi using
[its official instructions](https://pi.dev), and prepare a **separate native
Python virtualenv** yourself. These are instructions, not automatic setup:
ClankeR never installs packages, downloads weights, automatically starts a
server, or adjusts system memory limits.

```bash
npm install -g @earendil-works/pi-coding-agent@1.4.0
python3 -m venv .venv-mlx
.venv-mlx/bin/python -m pip install 'mlx-lm==0.32.2'
export HIVE_MLX_PYTHON="$PWD/.venv-mlx/bin/python"
export HIVE_MLX_ENDPOINT=http://127.0.0.1:8080/v1
```

Choose and download your model **yourself**, within your available RAM budget.
Use a model whose tokenizer/chat template and MLX-LM parser support structured
function calling and tool-result messages. **Not every MLX model can do coding
tasks**, and passing the small protocol probe is not a coding-quality benchmark.
Weights, KV cache, long prompts and generation all consume the Mac's **shared
RAM**. The relay container's 4-GiB limit does **not** cap MLX on the host. Leave
headroom for macOS and other workloads; do not increase wired-memory limits.
The [MLX-LM README](https://github.com/ml-explore/mlx-lm#long-prompts-and-generations)
discusses prompt/cache memory trade-offs.

In a separate terminal, from the checkout, start the server explicitly with
an **already downloaded** model directory (or fully cached Hub ID).
`contribute-mlx-serve` validates the native runtime, forces Hugging Face
offline, and runs MLX-LM in the foreground on the configured loopback endpoint:

```bash
HIVE_MLX_PYTHON="$PWD/.venv-mlx/bin/python" \
  just contribute-mlx-serve /Users/YOU/models/tool-coder
```

Stop it with Ctrl-C when finished; stopping the relay does not unload this
separately managed host server. A missing cached model fails rather than
downloading. The equivalent direct command is
`HF_HUB_OFFLINE=1 "$HIVE_MLX_PYTHON" -m mlx_lm.server --model /Users/YOU/models/tool-coder --host 127.0.0.1 --port 8080`.

Use the **exact ID** returned by
`curl --fail http://127.0.0.1:8080/v1/models`: for a local directory this is its
resolved absolute path; a cached Hub model may instead be listed as
`mlx-community/<model>`. Paths containing whitespace are not supported by Pi's
contributor model-token contract. Do not select MLX-LM's `default_model` alias:
ClankeR must declare the actual chosen model to the hive's Model Filter.

The following command **explicitly opts in to two bounded inference requests**
(up to 256 output tokens and two minutes each). It checks a streamed function
call and a tool-result round trip; its dummy tool never edits files or runs a
shell command. Run it only when you have chosen to load the model:

```bash
just contribute-mlx-setup /Users/YOU/models/tool-coder --verify-tools
export AGENT_MODEL=mlx//Users/YOU/models/tool-coder
# Use the URL of the public hive you chose, not the hub directory itself.
export HIVE_HUB=https://YOUR-CHOSEN-HIVE
just contribute-check pi
just contribute-setup pi
just contribute-mlx
```

`just contribute-mlx` is the MLX-specific launch entrypoint. It requires an
`mlx/...` selection and delegates to the existing `just contribute-hive pi`
coding workflow using Docker; it cannot silently launch another Pi provider.
An explicitly exported `AGENT_MODEL=mlx/...` wins over a saved model for this
MLX launch only; otherwise the saved selection must already be `mlx/...`.
Other Pi launch commands retain their existing profile precedence.
`just contribute-mlx local` preserves the existing native Pi unconfined
opt-in gate; it does not set that dangerous flag for you.

For a Hub model ID, the corresponding selection is
`AGENT_MODEL=mlx/mlx-community/<model>`. Setup preserves unrelated providers
but replaces Pi's `mlx` provider in `~/.pi/agent/models.json`, and writes a
matching `hive-mlx.json` receipt there. No provider credentials are needed:
Pi's `mlx-local` key is an inert availability marker, not a cloud key.
`PI_CODING_AGENT_DIR` is supported for native/direct invocation; the Justfile
container staging path uses the standard `~/.pi/agent` directory, so leave
that override unset for the commands above.

To persist the selection, add your `AGENT_MODEL=mlx/...` line to the existing
private `~/.config/hive/contributor.env` **after** registration; do not replace
its hub/token profiles. Keep `HIVE_MLX_PYTHON` pointing to the server's
virtualenv on subsequent host launches. Optional setup variables
`HIVE_MLX_CONTEXT_WINDOW` (default `8192`) and `HIVE_MLX_MAX_TOKENS` (default
`2048`) set Pi's model metadata; choose limits your model/runtime actually
supports, with output tokens smaller than context. They are not host RAM caps.
The endpoint and budgets persist in Pi's provider configuration, not the hub.
Use a contributor image containing this integration; an older pinned image
does not acquire it just because the host checkout was updated.

In the onboarding UI, choose **Apple MLX** and enter only the model ID/path;
the generated commands add the `mlx/` provider prefix. Advanced users can
still select **Pi** and supply the full `mlx/...` selection themselves.
Registration reports backend `pi`, provider `mlx` and that exact model through
the existing protocol. The hive may still reject it under its Model Filter or
trust policy; MLX setup never changes those policies. Both existing interactive
and headless Pi execution paths are retained.

### Troubleshooting and verification limits

Startup and task launches perform bounded **model-list checks only**, not
inference probes. Missing runtime, unsupported platforms, missing models,
changed provider configuration and unreachable endpoints fail explicitly;
reconfigure with `--verify-tools` after changing the endpoint, model, tokenizer
or runtime. A receipt records a successful probe, not proof that future weights
or responses are unchanged. If it works on the host but not in the container,
verify Docker Desktop host networking, not a bridge-container `localhost`.
If Pi reports tool/parser errors or context exhaustion, use a supported
tool-capable model, check its chat template and lower your chosen budgets.
Task errors and cancellation use the normal Pi failure/revocation paths;
ClankeR never substitutes a hosted model.

CI exercises mocked streaming HTTP, model/config persistence, platform failures
and the Pi task lifecycle without a GPU or weights. Actual Apple Silicon model
inference and Docker Desktop connectivity were **not exercised** while
implementing this integration; validate your chosen model on your own Mac
before lending it to a hive.

## Docker Compose workflow

<details>
<summary>Direct Compose, environment variables, and launch-boundary reference</summary>

The containerized path is `src/compose-contributor.yaml` plus `src/Dockerfile.contributor`; the `just contribute-hive` recipe wraps it. From the repository root you can also run Compose directly after `just contribute-setup` has written `${HOME}/.config/hive/contributor.env`:

```bash
export AGENT_BACKEND=claude
docker compose -f src/compose-contributor.yaml up --build
```

The compose file mounts local contributor state read-only into the container:

- `${HOME}/.config/hive` for Hive registration/config.
- `${HOME}/.claude` and `${HOME}/.config/claude-code` for Claude-family CLI auth.

`just contribute-hive claude` (the recommended path) does not mount `${HOME}/.claude`
at all. It copies only `${HOME}/.claude/.credentials.json` and
`${HOME}/.claude/settings.json` into a per-run staging directory, mounts that at
`/home/dev/.claude`, and deletes it when the recipe exits. The rest of
`${HOME}/.claude` — every Claude Code transcript on the machine, the prompt
history, paste cache, per-project memory and your private `CLAUDE.md` — never
leaves the host, because the agent in that container runs third-party
repositories' test suites for real
([#7836](https://github.com/hivecommons/hive/issues/7836)).

**Who owns the Claude login in container mode ([#22403](https://github.com/hivecommons/hive/issues/22403)).** Claude's OAuth refresh token rotates: every refresh spends it and mints a new one. The host's `${HOME}/.claude/.credentials.json` is the one owner of your Claude login, and the host's own Claude Code is its only refresh holder. The container gets a borrowed copy:

- The staged `.credentials.json` holds the `claudeAiOauth` block with the access token and its expiry. The refresh token (`refreshToken`, `refreshTokenExpiresAt`) and every other entry in the file, such as MCP server logins, stay on the host. This is the rule hive-server user sessions follow ([#18728](https://github.com/hivecommons/hive/pull/18728)).
- The container therefore never refreshes and never rotates your login. A refresh on the host cannot log a running container out by spending a token the container also held, a container cannot leave your own Claude Code on the host at a login prompt, and two `claude` contributor instances started from one host login cannot invalidate each other. Before this change the container received the full file, and whichever side refreshed first logged the other out.
- The borrowed access token lasts until its recorded expiry. When it runs out, the CLI in the container shows `Login expired · Please run /login`, and the relay reports `the staged claude access token expired` with the fix: restart the contributor instance on the host (`just contribute-hive claude`, or `just contribute-hive-instance <profile> claude`), which stages the host's current login. The launcher passes `HIVE_CLAUDE_LOGIN_STAGING=access-only` so the relay can name this cause. A `/login` inside the container still works, but only for that run.
- At launch, the `#5088` gate checks the staged copy. An expired access token is not usable in the container even when the host could refresh it, so an interactive run warns and a headless run refuses. When the host's login carries a refresh token, the message says to start `claude` on the host once (it refreshes by itself, no `/login` needed) and re-run the launch.
- Staging needs `jq` to remove the refresh token. Without `jq`, or for a file with no access token, no credential is staged (the `Staged:` line says so) rather than a full copy. No token material is printed.
- Long tasks ([#22412](https://github.com/hivecommons/hive/issues/22412)): while the container runs, the launcher checks the host's `.credentials.json` every 60 seconds (`HIVE_CLAUDE_RESTAGE_SECONDS`; `0` turns it off). When the host holds a newer, unexpired access token, because the host's Claude Code refreshed the login, the launcher rewrites the staged copy in the same refresh-less form: a temporary file at mode `0600` renamed over the old one. The container can write to the staged `~/.claude`, so the launcher creates the temporary file one level up, in its own staging directory, which is mode `0700` and not mounted into the container. The container therefore never sees a temporary file it could replace with a symlink. If `.credentials.json` itself is a symlink or a directory, the launcher does not write through it. It skips the re-stage and prints `could not re-stage`. The staged `~/.claude` is a directory bind mount, so the new file is visible in the container, and Claude Code there rereads `.credentials.json` when its modification time changes. A task that runs past the first access token's expiry therefore continues without a login wall, and the container still never holds a refresh token. Each re-stage prints one line, `Re-staged the host's Claude login into the container: access token only, valid until <time>`, with no token material. A token the container got from its own `/login` is not overwritten by an older host token. The launcher sources the helpers from `bin/claude-login-restage.sh`.
- Auto-update ([#26601](https://github.com/hivecommons/hive/issues/26601), [#28142](https://github.com/hivecommons/hive/issues/28142)): opt-in. For a saved relay, turn it on once with `hivectl relay start <name> --auto-update` (an AI client passes the same choice to `relay_start`); the choice is saved with the relay in profiles.yml, survives restarts, reaches its copies, and applies however the relay is started — with a checkout's launcher and with hivectl's built-in launcher alike. A relay with no saved choice keeps reading `HIVE_RELAY_AUTO_UPDATE` from the environment it is started in, so setting it by hand before `just contribute-hive` still works; a saved choice (on or off) wins over the environment. `hivectl relay status` reports the saved choice as `auto_update`. A container relay runs the relay and the agent CLI from the contributor image, so the launcher keeps it current. Every 15 minutes (`HIVE_RELAY_AUTO_UPDATE_INTERVAL_MS`, at least 60 seconds) it pulls the image. When the pulled image is not the one the container runs, it asks the relay to drain, with the same `relay-control.json` request `hivectl relay drain` writes: the current task runs to completion and no new one is taken. When the relay reports that it is drained and holds no task, the launcher checks once more that the pulled image is newer (the status and control files are writable from inside the container, so they alone never cause a restart), then stops the container, fast-forwards the hive checkout if it has no local changes to tracked files, and starts itself again, which runs the new image. The restart runs the updated checkout's launcher in place of the old one, so launcher processes and temporary folders do not pile up across updates ([#28226](https://github.com/hivecommons/hive/issues/28226)). If the newer image is gone again before the restart, the launcher withdraws its drain request and the relay takes work again. A task is never interrupted, and a drain, pause or hand-back an operator placed is left alone and never turned into a restart. It is off in krun mode, under rootless Docker, with `HIVE_SKIP_PULL=true`, without `jq` (the built-in launcher needs no `jq`; its watcher is in `pkg/hivectl`), and when `bin/relay-image-update.sh` cannot be loaded; the launch then prints `Auto-update: off` and the reason. The checkout launcher's helpers are in `bin/relay-image-update.sh`.
- The launcher never refreshes the host's login itself, because only the host's Claude Code may spend the refresh token. When the staged token is within 10 minutes of expiry (`HIVE_CLAUDE_RESTAGE_WARN_SECONDS`) and the host has nothing newer, the launcher prints one warning that names the fix. If the host's login has expired but still holds a refresh token, the fix is to start `claude` on the host once. If it has no refresh token, the fix is to run `claude` and `/login` on the host. The next check re-stages the new token. If nobody acts, the task stops at the login wall and is handed back as described above. A contributor with no terminal at all can sign in the same way through a browser link driven by hivectl instead: `hivectl ai-login claude -o json` streams the link to open and reads the pasted code from stdin, writing the login to the same host file the launcher stages from ([hivectl docs](hivectl.md#ai-login--sign-claude-code-in-through-a-browser-link-without-a-terminal), [#24542](https://github.com/hivecommons/hive/issues/24542)).
- Under rootless Docker the staged tree belongs to the daemon's user namespace and the host user cannot write into it, so re-staging is off and the launch says so. Restart the instance to re-stage.

**Claude's Bypass Permissions consent ([#19049](https://github.com/hivecommons/hive/issues/19049)).** The container launches `claude` with `--dangerously-skip-permissions --permission-mode bypassPermissions`, inside the sandboxed container only. Claude Code asks you to confirm that mode once per user config, and the dialog's default selection is `No, exit`, so a bare Enter makes Claude exit to the shell. Claude Code's documented switch for this is the user-scope setting `skipDangerousModePermissionPrompt` in `~/.claude/settings.json` ([permission modes](https://code.claude.com/docs/en/permission-modes)). The container entrypoint now merges `"skipDangerousModePermissionPrompt": true` into the staged `settings.json` (your other keys are kept; an unparsable file is left alone) and only when the launch is already in bypass mode, so it answers a prompt for a posture the relay already requested and grants nothing new. Your host `~/.claude/settings.json` is never modified: only the per-run staged copy is. If the dialog still appears, the relay selects `Yes, I accept` (Down, a short pause, a check that the cursor moved, then Enter) and never presses Enter while `No, exit` is selected. If Claude exits to the shell at that prompt, the relay relaunches it up to three times and reports `Claude exited at the permissions prompt` in its log and as `cli_reason` in the relay status instead of waiting silently. Workaround on an older relay: add `"skipDangerousModePermissionPrompt": true` to `~/.claude/settings.json` on the host before `just contribute-hive claude` (it is staged into the container), or run `claude --dangerously-skip-permissions` once on the host and accept the dialog. The recipe prints a
`Staged:` line naming exactly what it copied.

**Claude's attribution keys, on every launch ([#26730](https://github.com/hivecommons/hive/issues/26730)).** The container seeds `"attribution": {"commit": "", "pr": ""}` and `"includeCoAuthoredBy": false` in the staged `~/.claude/settings.json` only when those keys are absent. By default, interactive and headless `claude` and `litellm` contributor launches also pass those values through `--settings`, which takes precedence over staged attribution values. Set `HIVE_AGENT_STRIP_AI_COAUTHORS` to `false`, `0`, `off` or `no` to omit the launch-time attribution override. The staged settings still apply.

The container installs a `commit-msg` hook in new clones. The [worker git hooks](outbound-prose.md#worker-git-hooks) also cover existing clones and local mode. They filter the commit message at both `prepare-commit-msg` and `commit-msg`, including when the commit uses `--no-verify`. The worker hooks and the lent fix push still enforce the tool sign-off rule when the attribution override is off.

Important environment variables:

| Variable | Default | Meaning |
| --- | --- | --- |
| `HIVE_HUB` | value from `contributor.env`, else public hub default | WebSocket hub(s) to subscribe to. Use comma-separated URLs for multi-hub mode. Direct Compose reads the registered value from the mounted config file. |
| `HIVE_REGISTRATION_TOKEN` | value from `contributor.env` | Registration token(s), positional with `HIVE_HUB` when multiple hubs are listed. Required; run `just contribute-setup` first. |
| `HIVE_CONTRIBUTOR_CONFIG_DIR` | `$HOME/.config/hive` | Config and relay-state directory. `just contribute-hive-instance <profile>` sets this to the profile's isolated directory; management commands honor it to keep instance status, activity, and Hive selection separate. |
| `HIVE_REPO_SCOPE` | value from `contributor.env` (written by `hivectl`), else unset | Per-hub repository scope, positional with `HIVE_HUB` (`,` between hubs, `;` between repositories within one hub; `*` = unrestricted legacy profile). Written single-quoted by `hivectl`; the relay strips the quotes when it reads the file. |
| `HIVE_REPO_SCOPE_VERSION` | value from `contributor.env` | Counter bumped by `hivectl` on every profile commit so the relay can tell the scope changed. |
| `HIVE_COMMONS_STRATEGY` | `ranked` | Multi-hive routing strategy for The Commons. `ranked` solicits the first subscribed hive and falls through only when it has no work; `spread` rotates with rank weights and periodic mixing; `shares` splits tasks in proportion to each hive's share number (`HIVE_HUB_SHARES`, one whole number from 1 to 1000 per `HIVE_HUB` entry, default 1 each); `neediest` scores each hub's `/api/contribute/status` by `actionable_items` with a small boost for idle contributor capacity (`total_registered - active_contributors`) when those fields are present. The relay evaluates this only when it is ready for another task, never while a lease is in flight. |
| `HIVE_COMMONS_SPREAD_MIX_EVERY` | `7` | In `spread`, every N completed/failed tasks the next hive is chosen randomly from the weighted rank cycle instead of by cursor. Set `0` to disable mixing. |
| `HIVE_COMMONS_NEEDIEST_REFRESH_MS` | `60000` | In `neediest`, how often to refresh each subscribed hub's `/api/contribute/status` cache. Set `0` to rely on auth-time/manual refreshes only. |
| `HIVE_MAX_PARALLEL_FIXES` | `1` (clamped to 0–16) | Maximum fix-pr sessions beside the interactive agent; `0` disables parallel fixes and forces preempt mode. Set in `contributor.env` or the launcher environment; the environment wins. Restart the relay after changing it. See [fix-pr dispatch](#fix-pr-tasks). |
| `HIVE_FIX_PR_TIMEOUT_MS` | `7200000` (2h) | Milliseconds before a headless fix-pr child is killed and the task reported failed. Same precedence as `HIVE_MAX_PARALLEL_FIXES`. |
| `AGENT_BACKEND` | `claude` | CLI/backend to run (`claude`, `copilot`, `goose`, `bob`, `codex`, `pi`, `aider`, `litellm`, `agy`, `opencode`, `kilo`, `muse`, `omp`, `openhands`, `omnigent`, `cline`, `qwen`, `crush`, `droid`, `codewhale`, `kiro`, `grok`, `hermes`, `openclaw`, depending on image support and credentials). `omp` is interactive-only: Hive starts normal `omp --model <id>` in the prepared tmux cwd and passes no fabricated permission flags. It has no verified local confinement mechanism, so local mode refuses it without `HIVE_OMP_DANGEROUSLY_RUN_UNCONFINED=1`; container mode is the supported boundary. `agy` and `omnigent` have the same confinement limit; `omnigent` is launched as `omnigent run --server local [--model <id>]` (`run` opens the agent REPL — bare `omnigent` only starts a background server — and `--server local` keeps the session off any remote server configured by `omnigent login`). `cline`, `opencode`, `kilo`, `muse`, `openhands`, `qwen`, `crush`, `droid`, `codewhale`, `kiro`, `grok`, `hermes`, and `openclaw` only run headless (`CONTRIBUTOR_MODE=headless`) — hive has no interactive-tmux wiring for them. `cline` dispatches each task as one bounded turn through the `cline-turn` runner (`HIVE_CLINE_RUNNER`, default `crux`) with the model required as `provider/model` and a dedicated API-key provider configured by `cline auth`; see [Cline coding workers](integrations/cline.md). |
| `AGENT_MODEL` | unset (backend default) | Optional model override passed to the contributor agent (e.g. `claude-sonnet-4-6`, `gpt-4o`, `gemini-2.5-pro`). Declared to the hive when the relay connects. |
| `AGENT_MODEL_ROTATION` | unset | Optional comma-separated list of concrete models for gateway/combo backends (9Router, OmniRouter, OpenRouter, FreeLLMAPI, …). The relay launches with the next model in the list per headless dispatch (picked once at startup for interactive launches, seeded by container/session name so a fleet spreads without coordination) and reports that concrete model instead of a static router alias. Ignored when `AGENT_MODEL` is set. Each listed model must be defined in the backend's provider configuration. The relay moves to the next entry before it asks for the next task, so the model named on that `ready` is the one the task runs on; an entry a hive answers with `model_not_accepted` is skipped for that hive (logged), and when it refuses every entry the relay stops asking it for work and says so. The first entry is still the one checked at connect. |
| `AGENT_MODEL_DIFFICULTY` | unset | Optional level-to-model map for routing a task by its difficulty instead of only by rotation: `simple=<model>,medium=<model>,complex=<model>`, any subset of the three levels. At each headless dispatch the task is rated from the hub's complexity tier, the `complexity/*` labels, the `auto-qa`, `architecture` and `epic` labels (`bin/issue-classifier.sh`'s defaults) and title keywords; **a titled task with no stronger signal rates `medium`**, so mapping `medium` routes every otherwise unclassified task to that model — leave it unmapped to keep those on the current model. Labels and titles are written by whoever files the issue, so an author can steer a task onto any model in your map. Before a mapped model runs, the relay asks the hive's `GET /api/contribute/check` whether it accepts it (the Model Filter and your exception). The mapped model runs the task and the level and model are reported on the run's `task_progress`/`task_complete`/`task_failed` frames (`difficulty_level`, `difficulty_model`) so a reviewer sees why. A task with nothing to rate from, a level with no entry, and a model the hive refuses or cannot confirm all fall back to the current model — the rotation entry when `AGENT_MODEL_ROTATION` is set, else the backend default — which is restored before the next `ready`. Ignored when `AGENT_MODEL` is set (an explicit model pins the session) and in interactive mode (the launch line pins the session model; headless dispatch is the only place each task is a fresh CLI invocation). |
| `AGENT_REASONING_EFFORT` | unset | Reasoning effort override. Consumed by `codex` (`-c model_reasoning_effort`), by `agy` (`--effort low\|medium\|high`, required whenever a model is set, else agy ignores the model), by `muse` (`--reasoning-effort none\|minimal\|low\|medium\|high\|xhigh\|max\|ultra`, applied with or without a model; a value outside that set is dropped rather than passed, because muse exits 2 on it), by `copilot` (`--reasoning-effort none\|minimal\|low\|medium\|high\|xhigh\|max`, passed only with a concrete `AGENT_MODEL`, not when it is unset or `auto`; any other value is dropped), by `cline` (`--thinking none\|low\|medium\|high\|xhigh`, passed to the `cline-turn` runner; any other value is dropped, because the runner ends the task on it), by `omp` (`--thinking off\|minimal\|low\|medium\|high\|xhigh\|max\|auto`; any other value is dropped), and by `claude` (`--effort low\|medium\|high\|xhigh\|max`, applied with or without a model; a value outside that set is dropped the same way, and unset leaves Claude Code at its own default - [#8377](https://github.com/hivecommons/hive/issues/8377)). Ignored by other backends, including inference routes such as `litellm` that drive the claude binary. When unset, the relay reports the effort the CLI records instead, or `default` when it records none; see [Model reporting details](#model-reporting-details) ([#21723](https://github.com/hivecommons/hive/issues/21723)). |
| `HIVE_CONTRIBUTOR_KNOWLEDGE_EXPORT_MAX_FACTS` | `80` | Maximum entries in the `/api/knowledge/export` response when it is fetched with a contributor registration token. Owner/API-token exports remain full; contributor startup context receives a bounded summary with a truncation marker and should fetch more specific entries on demand with `hive knowledge` or the Hive MCP knowledge tool. |
| `HIVE_CONTRIBUTOR_KNOWLEDGE_TOKEN_BUDGET` | `12000` | Estimated startup-token budget for the Hive knowledge file linked into backends that need a smaller context. Pi uses this budget for its auto-loaded `AGENTS.md`/`CLAUDE.md`: Hive keeps the full export at `~/agent.md`, writes a budgeted `agent.pi-context.md` next to the links in `HIVE_AGENT_CWD`, orders repo/task-matching entries first when those task env vars are present, appends a truncation marker when entries are omitted, and points the model at `hive knowledge` / the Hive MCP knowledge tool for on-demand lookup. |
| `CONTRIBUTOR_MODE` | `interactive` | `interactive` keeps a tmux/TTY session. `headless` is for one-shot/no-TTY task delivery. |
| `HIVE_AGENT_SESSION` | `contributor` | tmux session name for interactive mode. |
| `HIVE_SESSION` | backend name (`AGENT_BACKEND`) | Optional session label for running multiple relays under one GitHub account (see [Running multiple backends under one account](#running-multiple-backends-under-one-account)). Relays with distinct labels get independent session-scoped identities (`ContributorID#session`) on the hub, so their task leases, assignment cooldowns, failure streaks, and ownership fences do not collide. Auth, trust tier, model admission, and rate-limit accounting stay per-account: at most the tier's `max_concurrent` relays under one account hold a task at once, and the rest queue until a slot frees. Sanitized on the hub: only `[A-Za-z0-9._-]` survive, capped at 32 bytes; a label that sanitizes to empty counts as unset. Set it to the **empty string** to opt out — the relay then declares no session and keeps the bare per-account identity (the historical single-session behavior). |
| `HIVE_CONTRIBUTOR_INSTANCE` | unset (default instance) | Names this relay's isolated instance. It keys the local PID record: the default instance keeps `contributor-relay.pid`, and an instance `X` uses `contributor-relay.<X>.pid`. Two relays with the same instance share one record and the second is refused; distinct instances run side by side. `just contribute-hive-instance <profile>` sets it to the profile name. See [Concurrent isolated relays](#concurrent-isolated-relays). |
| `HIVE_RELAY_PID_FILE` | per instance (see above) | Explicit path of this relay's PID/state record. The local launcher sets it to the record the start guard just checked, so both halves always agree; leave it unset to use the per-instance default. |
| `HIVE_LOCAL_RELAY_MAX_INSTANCES` | `32` | Upper bound on live isolated local relays in one contributor config dir. Past it, the local start guard refuses loudly and names this variable. A value that is not a positive integer falls back to the default rather than disabling the bound. |
| `HIVE_CONTRIBUTOR_TEAM_METADATA` | unset | Opt in to the lightweight team-structure metadata used by `/api/leaderboard/teams` and the Leaderboard tab's team leagues. When set to `1`, `true`, `yes`, or `on`, the relay sends only distro/OS family (`/etc/os-release` ID, NAME, VERSION_ID, ID_LIKE on Linux), kernel release (`uname -r`), and agent backend. It never sends hostnames, local usernames, IPs, or hardware IDs. |
| `HIVE_TEAM_OS_FAMILY` / `HIVE_TEAM_OS_ID` / `HIVE_TEAM_OS_NAME` / `HIVE_TEAM_OS_VERSION_ID` / `HIVE_TEAM_OS_ID_LIKE` / `HIVE_TEAM_KERNEL_RELEASE` / `HIVE_TEAM_AGENT_BACKEND` | auto-detected when team metadata is enabled | Optional overrides for the opt-in team declaration. Use these when a container should represent the host distro, a WSL relay should declare Windows/WSL, or an operator wants to join a cultural team without exposing exact release text. |
| `HIVE_CONTRIBUTOR_QUOTA_GUARD` | `ask` | `ask` and `pause` hold new work at or below the effective reserve **when a reading source exists**. `off` is explicit session opt-out, not protection. For one start, `hivectl relay start --quota-guard off` sets the same value and wins over this variable. With no source at all (`unprovisioned`), `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED` decides. See the [reader support table](#check-your-quota-protection) and [publisher mechanics](#how-the-reading-reaches-the-guard-kubestellarhive6967); Pi needs an explicit reading. |
| `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED` | `hold` | What to do when there is no route to a quota reading: `hold` (also unset, or any other value) holds work as `quota_unmeasurable` on every tool, and `admit` takes work without quota protection, which may spend paid credits. The saved per-relay form is the budget kind: `hivectl hives relay edit <name> --budget-kind pay_per_use` or `local`. |
| `HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT` | `20` | Default remaining-percentage reserve for every quota window, **including kinds this build does not recognize** — an exhausted unfamiliar window holds work rather than being skipped, because providers add window kinds over time (`weekly_scoped` was one). A *healthy* unrecognized window still admits. Valid range is `0`–`100`; invalid values fail relay startup with a message naming the bad variable. The reserve reduces the chance of consuming paid/extra usage but cannot guarantee a task will finish within a provider window. |
| `HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT` | unset | Optional short-window reserve override for normalized `session`/`five_hour` quota windows; inherits `HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT` when unset. |
| `HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT` | unset | Optional weekly reserve override for normalized `weekly` and `weekly_scoped` quota windows; inherits `HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT` when unset. |
| `HIVE_CODEX_AUTO_USE_BANKED_RESET` | off | Contributor-local opt-in ([#10597](https://github.com/hivecommons/hive/issues/10597), [#10598](https://github.com/hivecommons/hive/issues/10598), ADR-0022) for the Codex backend. **Consent:** only the contributor's own environment can enable it (`1`/`true`/`yes`/`on`; an invalid value fails relay startup); hub prompts and assignments cannot. **Exhaustion-only trigger:** `hive-quota-publisher` redeems one already-earned reset only when a fresh reading shows the weekly window at 0% and a reset is banked — never for the reserve or a short-term window. The guard may therefore still pause at the weekly reserve before the trigger; with the opt-in and an available reset, work continues below the weekly reserve (above 0%). **Account-wide effects:** a reset applies to the whole Codex account, so every host, pool and session sharing it sees the refreshed quota. **Retry/coordination boundary:** redemption is idempotent (a persisted key reused across retries and restarts) and serialized per pool directory; separate pool directories or hosts sharing one account are protected only by the provider-side idempotency key. **Unsupported versions:** if the Codex app-server does not support redemption or returns an unrecognized reply, nothing is redeemed and the normal hold plus backoff applies. **No purchases:** it never buys credits, upgrades a plan or enables overage. Tasks can still fail if quota is exhausted mid-run. Pass it at launch (`just` and Docker/Podman launches forward it when set); the isolated Compose example sets it to `"false"` explicitly. See [env-vars.md](env-vars.md). |
| `HIVE_CONTRIBUTOR_QUOTA_SIMPLE_MIN_REMAINING_PCT` / `HIVE_CONTRIBUTOR_QUOTA_MEDIUM_MIN_REMAINING_PCT` / `HIVE_CONTRIBUTOR_QUOTA_COMPLEX_MIN_REMAINING_PCT` / `HIVE_CONTRIBUTOR_QUOTA_UNKNOWN_MIN_REMAINING_PCT` | unset | Optional v5 complexity reserves. For each offered task and quota window, Hive requires the maximum of the effective window reserve and the task's configured complexity reserve; unset complexity tiers inherit the base percentage. These apply to an **offered task**, which has a complexity. Whether the relay advertises readiness at all is judged against the effective *window* reserve only — there is no task in that question, so no tier applies. |
| `HIVE_CONTRIBUTOR_QUOTA_READING_FILE` | unset | Path to a JSON quota reading the guard evaluates: `{"state": …, "limits": [{"id": …, "kind": …, "pct_remaining": …, "resets_at": …, "scope": {"model": …}}]}`. `scope` is optional: set it only on a limit for one model, and a `claude` or `codex` relay running another model leaves that limit out. Re-read on each decision, so a writer refreshing the file is what lifts a hold. A missing, torn or malformed file is treated as `unknown` and **holds** work rather than crashing the relay or admitting blind — so the writer should rename atomically, since a hold is still a hold. |
| `HIVE_CONTRIBUTOR_QUOTA_READING_JSON` | unset | The same reading supplied inline, taking precedence over `HIVE_CONTRIBUTOR_QUOTA_READING_FILE`. Intended for tests and for supervisors that already hold the reading in memory. Being a fixed launch-time value it never changes, so a hold against it cannot lift by itself — prefer the file for long-running relays. |
| `HIVE_CONTRIBUTOR_QUOTA_RETRY_MS` | `60000` | How often a guarded relay re-reads the quota and re-advertises `ready` once every effective reserve is clear. Must be a positive integer of milliseconds. An explicit contributor pause outranks a recovered reading. |
| `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` | derived per-install | Directory for the cross-process quota-pool store (kubestellar/hive#6953) **and** the automatically-published quota reading (kubestellar/hive#6967). When set, relays that resolve to the same pool key share one guard state through atomically-written files: a peer relay holding an in-flight task reserves the pool so a second relay on the same account cannot independently oversubscribe the reserve, and this is the directory the out-of-band `just contribute-quota …` controls write overrides into. It is also where the Go rotation probers publish a normalized reading (`<poolKey>.reading.json`, written temp-file-plus-rename so a reader never sees a torn file): a **supported** subscription backend then reads its guard reading from here without any hand-configuration. **Publishing is default-on (kubestellar/hive#6987):** when this is unset, the publisher and relay derive the same per-install directory (`$XDG_CONFIG_HOME` or the platform user-config dir, joined with `hive/contributor-quota`), so a default install of a supported backend gets a reading with no env var — setting this only overrides the location, or points a shared pool at a common path. With an **explicit** dir, a not-yet-landed or torn reading **holds** (the operator declared a publisher for the pool); with the **derived default** dir, a *present* reading is evaluated (a torn/`unknown` one still holds — fail-closed; a `stale` one holds only while a fresh publisher marker declares a live publisher, otherwise it is a dead publisher's leftover and counts as `unprovisioned`, hivecommons/hive#22729), a *missing* one holds when a fresh `<poolKey>.publisher.json` presence marker declares a live publisher for the pool (kubestellar/hive#6987 condition (b)), and only a missing reading with no fresh marker falls through to `unprovisioned`. The relay then **holds** as `quota_unmeasurable` until a reading lands or `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit` is set. The cross-process store proper stays opt-in on an explicit dir. |
| `HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT` | unset | Account component of the pool key. It is **hashed** into an opaque 16-hex key and never logged raw (privacy). Two relays with the same value share one pool; unset keys the pool off the backend name alone (same-backend relays on one host share, which can only under-subscribe the true account pool, never over-subscribe). |
| `HIVE_CONTRIBUTOR_QUOTA_PUBLISH` | on | Opt-out for the standalone contributor quota publisher (hivecommons/hive#10299). The contributor image entrypoint and `just contribute-hive <cli> local` start `hive-quota-publisher` beside the relay, so a standalone contributor feeds its own guard with no custom reading program and no local `hive` server. `0`, `false`, `off` or `no` launches without it; anything else (including unset) publishes. The publisher also stands down by itself with the guard `off`, with an explicitly configured `HIVE_CONTRIBUTOR_QUOTA_READING_FILE`/`_JSON` (it never competes with an operator-declared source), and on a backend the guard does not support — see "How the reading reaches the guard". |
| `HIVE_CONTRIBUTOR_QUOTA_SESSION_ID` | `HIVE_SESSION` then `pid-<pid>` | Stable id for this relay session. A `disable-session` override targets it, and a session opt-out expires when the process exits (a new process gets a new id, so a stale opt-out never authorizes a later run). Never an account identifier. |
| `HIVE_CODEX_SANDBOX_MODE` | probed (see note) | Codex `--sandbox` value. Left unset, hive resolves it at launch instead of hard-coding one: `workspace-write` everywhere it can work, and `danger-full-access` **only** inside the contributor container when that container blocks the unprivileged user namespace `workspace-write`'s bubblewrap needs (#6653). Setting this pins one value and skips the probe. |
| `HIVE_CODEX_APPROVALS_REVIEWER` | `auto_review` | Codex reviewer for boundary requests. The default prevents Hive-delivered work from waiting on an interactive operator while retaining `workspace-write`; set `user` only for an intentionally attended contributor. Set it to the **empty string** to omit the `-c approvals_reviewer=` key entirely — the escape hatch if a Codex release rejects that config key at startup. Doing so keeps the sandbox posture; it is not the same as the dangerous bypass. |
| `HIVE_CLAUDE_DANGEROUSLY_ALLOW_HOST_STATE` | unset | Drops the defense-in-depth Claude command denylist. In local mode the native filesystem sandbox still applies, so this does not grant host writes. |
| `HIVE_CLAUDE_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX` | unset | Restores the pre-#4918 unconfined Claude/LiteLLM local posture. Use only on a disposable or externally sandboxed host. |
| `HIVE_COPILOT_DANGEROUSLY_BYPASS_SANDBOX` | unset | Restores the unconfined Copilot local posture. Also the automatic fallback (with a warning) when the installed `copilot` CLI predates `--sandbox` (copilot-cli < 1.0.60). |
| `HIVE_OPENCODE_DANGEROUSLY_ALLOW_HOST_STATE` | unset | Drops opencode's host-state command deny-list (`permission.bash`). opencode has no filesystem sandbox to fall back to either way — this only removes the command-name floor. |
| `HIVE_GOOSE_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive goose local` to launch at all. goose has no sandbox, filesystem allowlist, or command deny-list hive can wire; local mode refuses to launch without this. |
| `HIVE_AGY_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive agy local` to launch at all. Same reasoning as goose above — agy's execution modes govern approval only, not filesystem confinement. Container mode (the default) needs no such flag: it now ships the `agy` binary and runs it inside the container boundary. |
| `HIVE_CLINE_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive cline local` to launch at all. Cline has no OS sandbox, filesystem allowlist, or command deny-list hive can wire; the bounded `cline-turn` runner is a turn interface, not a boundary. Hub-side cline agents are instead confined by an isolated per-UID worker or a sandbox runtime ([Cline coding workers](integrations/cline.md)). |
| `HIVE_BOB_DANGEROUSLY_ALLOW_HOST_STATE` | unset | `1` skips Bob's host-state command deny-list on `just contribute-hive bob local` and in the Bob container. By default Hive writes `deniedCommands` and a `PreToolUse` guard hook (`hive-bob-guard`) into the workspace `.bob/settings.json`, and refuses to launch if that cannot be done. Provisional, pending live validation: see [Bob guard validation](bob-guard-validation.md). |
| `HIVE_PI_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive pi local` to launch at all. pi ships with no sandbox by default; directory confinement exists only via a third-party extension hive does not depend on. |
| `HIVE_AIDER_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive aider local` to launch at all. aider has no sandbox or OS isolation option of any kind. |
| `HIVE_KILO_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive kilo local` to launch at all. kilo's `--auto` is an unattended auto-approve flag, not a boundary; kilo has no verified sandbox, filesystem allowlist, or command deny-list hive can wire. |
| `HIVE_OPENHANDS_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive openhands local` to launch at all. The bare `openhands` CLI runs the agent on the host with no sandbox; `--always-approve` is approval, not a boundary, and its Docker sandbox is reachable only through `openhands serve`, not the headless one-shot path. |
| `HIVE_OMP_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive omp local` to launch at all. OMP has no sandbox, filesystem allowlist, or command deny-list Hive can wire; local mode refuses to launch without this. |
| `HIVE_OMNIGENT_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive omnigent local` to launch at all. Omnigent has no OS sandbox wired by Hive on the local CLI path; local mode refuses to launch without this. |
| `HIVE_QWEN_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive qwen local` to launch at all. Qwen Code's `--approval-mode yolo` is approval only, and its `--sandbox` flag is not wired as a control because an invalid sandbox value still exits 0 in 0.30.0. |
| `HIVE_CRUSH_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive crush local` to launch at all. `crush run -y` skips permission prompts and blocks dangerous commands by vendor deny patterns hive cannot verify; local mode refuses to launch without this. |
| `HIVE_DROID_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive droid local` to launch at all. `droid exec --auto high` is an autonomy level, not a sandbox; `--skip-permissions-unsafe` is never wired. |
| `HIVE_CODEWHALE_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive codewhale local` to launch at all. `codewhale exec --auto` grants Full Access with no shell sandbox. |
| `HIVE_KIRO_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive kiro local` to launch at all. `--trust-all-tools` removes confirmation, it is not a boundary. |
| `HIVE_GROK_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive grok local` to launch at all. `--permission-mode bypassPermissions` turns approval off; org policy can still refuse headless runs. |
| `HIVE_HERMES_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive hermes local` to launch at all. `hermes -z` auto-bypasses approvals by design; `--yolo` is the explicit form of the same posture. |
| `HIVE_OPENCLAW_DANGEROUSLY_RUN_UNCONFINED` | unset | **Required** for `just contribute-hive openclaw local` to launch at all. The `--config-override '{"tools":{"exec":{"mode":"full"}}}'` overlay is per-run approval policy, not a sandbox; host approvals in `~/.openclaw/state/openclaw.sqlite` can narrow, never widen, it. |

### Where each backend reads its instructions

The relay downloads the hive's knowledge export to a single `agent.md` and then
symlinks it under whatever filename the chosen CLI actually looks for
(`bin/contributor-agent.sh`). Getting this wrong is silent: the export is
fetched and refreshed on schedule, but the model never sees it — the failure
mode fixed for Goose in [#2393](https://github.com/hivecommons/hive/issues/2393).

Both the container and `just contribute-hive local` fetch the export into
`${HIVE_AGENT_MD:-$HOME/agent.md}` before starting the CLI and refresh it
every 10 minutes (shared code in `bin/lib/knowledge-export.sh`). It is then
symlinked under the backend's context filenames (`CLAUDE.md`, `AGENTS.md`,
`.goosehints`, ...) in `HIVE_AGENT_CWD`
(`~/.local/state/hive/agent-cwd`), the directory the interactive CLI is
launched from. If the hub cannot serve it, the file stays absent and the relay
reports a `~`-relative `knowledge_error`.

The links have to be in the launch directory. Codex reads `AGENTS.md` only
from the git root down to its working directory, plus its own
`$CODEX_HOME/AGENTS.md`, and `HIVE_AGENT_CWD` is not a git repository. The
container used to link into `$HOME` instead, so a Codex contributor never saw
the hive's knowledge (Claude did, because it also reads `CLAUDE.md` from parent
directories). On start the container now removes those old `$HOME` links, but
only the ones that point at the export, so a CLI that reads parent directories
does not load it twice. Hive never writes `$CODEX_HOME/AGENTS.md`: inside the
container it is a staged copy of your own file.

A few backends also have global files outside the launch directory. The
container writes them into its own `$HOME`; local mode leaves your home alone
and writes none of them:

- `bob`: `~/.bob/AGENTS.md`, Bob's global context file.
- `goose`: a provider/model seed at `~/.config/goose/config.yaml`, only when
  the image has none.
- `copilot`: creates `~/.copilot`.

In headless mode (always used by `cline`) the relay starts the CLI in
`HIVE_WORKSPACE_DIR`, not `HIVE_AGENT_CWD`, so the container keeps the links
in `$HOME` there.

| Backend | Filenames linked in `HIVE_AGENT_CWD` |
| --- | --- |
| `claude`, `litellm` | `CLAUDE.md` |
| `copilot` | `copilot-instructions.md`, `COPILOT.md`, `CLAUDE.md` |
| `goose` | `AGENTS.md`, `.goosehints`, `.goose-instructions.md`, `CLAUDE.md` |
| `codex` | `AGENTS.md`, `CLAUDE.md` |
| `pi` | `AGENTS.md`, `CLAUDE.md` (linked to a budgeted `agent.pi-context.md` next to them; the full export stays at `agent.md`) |
| `bob` | `CLAUDE.md` (compatibility), plus `.bob/AGENTS.md` in the container's `$HOME` (in `HIVE_AGENT_CWD` in local mode) |
| `agy` | `CLAUDE.md` |
| `cline` | `CLAUDE.md` only — the `*` fallback; cline has no explicit case, and whether the official CLI reads `CLAUDE.md` from its working directory is unverified |
| `opencode` | `AGENTS.md`, `CLAUDE.md` |
| `kilo` | `AGENTS.md`, `CLAUDE.md` |
| `openhands` | `AGENTS.md`, `CLAUDE.md` |
| `muse` | `AGENTS.md`, `CLAUDE.md` |
| `omp` | `AGENTS.md`, `CLAUDE.md` |
| `omnigent` | `AGENTS.md`, `CLAUDE.md` |
| `qwen` | `AGENTS.md`, `CLAUDE.md` |
| `crush` | `AGENTS.md`, `CLAUDE.md` |
| `droid` | `AGENTS.md`, `CLAUDE.md` |
| `codewhale` | `AGENTS.md`, `CLAUDE.md` |
| `kiro` | `AGENTS.md`, `CLAUDE.md` |
| `grok` | `AGENTS.md`, `CLAUDE.md` |
| `hermes` | `AGENTS.md`, `CLAUDE.md` |
| `openclaw` | `AGENTS.md`, `CLAUDE.md` |
| anything else | `CLAUDE.md` only — the `*` fallback |

A backend that reads neither `CLAUDE.md` nor one of the names above falls into
the `*` branch and runs with no hive knowledge at all. When adding a backend,
confirm the filename its CLI reads and give it an explicit case.

For Codex, Hive also passes `--add-dir "$HIVE_WORKSPACE_DIR"`. The CLI itself
starts in the stable, credential-free `HIVE_AGENT_CWD`, while assigned checkouts
live below the separately bounded writable workspace. Automatic-review denial
or timeout remains a failure; headless mode reports the redacted terminal
diagnostic to Hive and returns the contributor to the ready pool.

`HIVE_WORKSPACE_DIR` must not contain whitespace. `backend_perm_flag` returns a
whitespace-separated flag string that the launcher word-splits, so a path with a
space cannot be expressed as a single argument — `--add-dir /work space` would
reach Codex as three separate words and grant the wrong directory. Hive detects
this, omits `--add-dir`, and warns on stderr rather than corrupting the argv;
the sandbox posture still applies, but the workspace is not granted. Move the
workspace to a path without spaces.

Claude-family local confinement: `claude` and `litellm` use Claude Code's
native OS sandbox in host mode. Hive enables it through command-line settings,
requires startup to fail when the sandbox is unavailable, disables unsandboxed
command retry, and runs in `dontAsk` mode so a request outside the declared
roots is denied instead of hanging an unattended pane. Bash subprocesses and
file edits may write only to `HIVE_AGENT_CWD` and `HIVE_WORKSPACE_DIR`.
Network domains are unrestricted because assigned third-party repositories
must be able to fetch arbitrary test/build dependencies; this is write
confinement, not a claim that the process can read or exfiltrate nothing.
The local launcher exports the resolved `AGENT_LAUNCH_CMD`, and the relay reuses
that exact command for post-task, revoke, and recovery relaunches so the
stricter host-mode sandbox flags cannot drift back to container defaults.
That line carries `AGENT_MODEL` and `AGENT_REASONING_EFFORT` as the same
`--model` and effort flags the relay's own builder adds
(`backend_selection_flags_shell` in `config/backends.conf`). The relay reports a
model or effort to the hub only when the line carries its flag, so a launch
line without them is never advertised as running them (#16222).

On Linux/WSL2 the native sandbox requires `bubblewrap` and `socat`; macOS uses
Seatbelt. Missing dependencies are a hard launch failure, never a silent
fallback. The existing privilege-escalation and boot/deployment command
denials remain as defense in depth. `HIVE_CLAUDE_DANGEROUSLY_ALLOW_HOST_STATE=1`
drops only that command list; it does not cross the OS boundary. The distinct,
loudly named `HIVE_CLAUDE_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX=1` restores
the old unconfined local posture for an externally isolated/disposable host.

`just contribute-hive` still defaults to **container** mode, the stronger
backend-independent boundary. In local mode: Claude/LiteLLM and Codex use
their own OS-enforced sandboxes; Copilot now uses its own `--sandbox` (also
OS-enforced — Seatbelt/bubblewrap/ProcessContainer depending on platform),
gated on the installed CLI actually supporting the flag; opencode gets a
command-name deny-list via its own `permission.bash` config (a floor, not a
filesystem boundary — opencode has no OS sandbox); goose, agy, bob, pi, aider,
kilo, omp, openhands, and omnigent have no confinement mechanism this repo can wire at all, and local
mode for them **refuses to launch** unless the operator sets that backend's own
`HIVE_<BACKEND>_DANGEROUSLY_RUN_UNCONFINED=1`. See
[sandbox-isolation.md](sandbox-isolation.md)'s per-backend confinement matrix
for the authoritative, up-to-date state. The `agent_sandbox` Podman path
documented there remains **hub-side only** — nothing on the contributor path
reads it.

Codex sandbox mode is probed, not fixed (#6653). `--sandbox workspace-write` is
implemented with bubblewrap, and bubblewrap's first act is to create an
unprivileged user namespace. The contributor container denies that syscall under
the runtime's default seccomp profile, so asking for it there made **every**
model-generated command fail — including both of Codex's patch-application
paths, leaving the agent to rediscover a working edit mechanism by trial and
error on each task — with a `bwrap:` error that misleadingly names a *host*
sysctl. Hive therefore checks two things at launch: whether an outer boundary
exists (the root-owned `/etc/hive/contributor-mode` marker baked into the
contributor image) and whether user namespaces actually work. Only when both say
"container, and no namespaces" does it fall back to `danger-full-access`, and it
prints a one-line note saying so. Local mode is never downgraded — there is no
outer boundary there, so `workspace-write` stands regardless of the probe.
Relaxing the runtime instead (`--security-opt seccomp=unconfined`) restores
`workspace-write` automatically, with no variable to set; the contributor image
also ships a real `bubblewrap` so that path uses a distro-maintained binary
rather than Codex's bundled fallback.

Codex config-key compatibility: `approvals_reviewer` is passed with `-c`, so it
depends on the installed Codex release accepting that key. If a version rejects
it at startup, set `HIVE_CODEX_APPROVALS_REVIEWER=` (empty) to drop the key
while keeping `--ask-for-approval`/`--sandbox` — prefer that over
`HIVE_CODEX_DANGEROUSLY_BYPASS_APPROVALS_AND_SANDBOX=1`, which removes the
sandbox altogether.

To change hubs for direct Compose, run `hivectl hives use <name>` (see [Named profiles](#named-profiles-instead-of-hand-edited-lists-hivectl-hives)), re-run the registration/setup flow for the target hub, or edit `${HOME}/.config/hive/contributor.env` so `HIVE_HUB` and `HIVE_REGISTRATION_TOKEN` stay matched.

Backend credentials stay local to the contributor container. For example, `AGENT_BACKEND=bob` needs `BOBSHELL_API_KEY` in the container environment, while LiteLLM-style backends use `HIVE_LITELLM_ENDPOINT` and the CLI's `ANTHROPIC_API_KEY` for inference.

</details>

## Choosing a CLI backend

The relay speaks to whatever backend you set up — pass it to `contribute-setup` and (in host mode) to `contribute-hive`:

| Backend | Notes |
| --- | --- |
| `claude` | Claude Code (`npm i -g @anthropic-ai/claude-code`) |
| `copilot` | GitHub Copilot CLI |
| `goose` | Goose, defaulting to a local model via Ollama — fully local inference (`export GOOSE_PROVIDER=ollama GOOSE_MODEL=phi4`) |
| `codex` | Codex CLI |
| `pi` | Pi |
| `aider` | Aider |
| `bob` | Bob shell (needs `BOBSHELL_API_KEY`) |
| `litellm` | Claude Code pointed at **your own LiteLLM proxy**: set `HIVE_LITELLM_ENDPOINT` and, if inference requires authentication, a separate inference key in `ANTHROPIC_API_KEY`, or in `ANTHROPIC_AUTH_TOKEN` for a server that takes a bearer token only (vLLM with `--api-key`). `HIVE_LITELLM_API_KEY` is optional and used only by the relay for `/model/info`. |
| `agy` | Antigravity — no OS-level sandbox of its own, so container mode (default) is its only mode with any host boundary; local mode refuses without `HIVE_AGY_DANGEROUSLY_RUN_UNCONFINED=1`. Signs in through an interactive Google OAuth flow with no API-key mode: sign in inside the container when the relay banner appears. `just contribute-hive agy` never reads or stages the host agy home (#23818): a file-backed host credential is not reused, and a keyring-backed host login (no credential file; agy logs `authenticated via keyring` / `keyringAuth: loaded token`) could not transfer anyway because the host keyring/socket is never mounted (#23921). An in-container sign-in lives only in that run's disposable staged home unless `HIVE_AGY_PERSIST_AUTH=1`, which saves it to the container-only store at `${XDG_DATA_HOME:-~/.local/share}/hive/agy-auth` (or `.../instances/<name>/agy-auth` for a named instance) and reuses it across bounded container runs. Without the opt-in, re-authentication on the next run is expected. For `agy` each needs-authentication wait expires at the 10-minute readiness timeout (failing any assigned task) and the relay then waits again, so the relay itself keeps waiting across cycles and a sign-in completed later still brings it up; every other backend's needs-login wait keeps polling while the operator logs in, however long that takes |
| `opencode` | Provider-agnostic (75+ providers); `opencode auth login` writes a credential to `~/.local/share/opencode/auth.json`. Headless-only: `opencode run "<prompt>"` is its one-shot entry point; there is no interactive-tmux launch path for it, so the relay, the container entrypoint and `just contribute-hive opencode local` all run it headless whatever `CONTRIBUTOR_MODE` says (local mode exports its `OPENCODE_PERMISSION` deny-list into the relay's environment for each `opencode run`) |
| `kilo` | Headless-only: `kilo run "<prompt>" --auto`; set `KILO_AUTH_CONTENT` / `KILO_CONFIG_CONTENT` or `KILO_API_KEY` (optional `KILO_ORG_ID`). Hive forwards only those values and never mounts a Kilo home/config directory. `--auto` is approval, not a sandbox. |
| `qwen` | Qwen Code (npm `@qwen-code/qwen-code`, host-installed). Headless-only: positional prompt is one-shot in 0.30.0, dispatched as `qwen --approval-mode yolo --model MODEL prompt`. Authenticate with `OPENAI_API_KEY`, `DASHSCOPE_API_KEY`, or `QWEN_API_KEY`, or `~/.qwen/settings.json`; an OpenAI-compatible gateway works via `--openai-base-url`/`--openai-api-key`. Approval is not a boundary and `--sandbox` is not claimed (an invalid value exits 0). Not in the contributor image: local mode only. |
| `crush` | Crush (GitHub release binary, host-installed). Headless-only: `crush run -y --model provider/model prompt`. Configure a provider in `~/.config/crush/crush.json` (see `crush dirs`) or set a provider key. `-y` blocks dangerous commands by vendor patterns hive cannot verify, so no boundary is claimed. Not in the contributor image: local mode only. |
| `droid` | Factory Droid (npm `@factory/cli`, host-installed). Headless-only: `droid exec --auto high --model MODEL prompt`. Authenticate with `FACTORY_API_KEY` or a host browser `/login`. `--skip-permissions-unsafe` is never wired. Not in the contributor image: local mode only. |
| `codewhale` | CodeWhale (npm `codewhale`, formerly deepseek-tui; host-installed, first run downloads the Rust binary). Headless-only: `codewhale exec --auto --model provider/model prompt`. Authenticate with the active provider key (default deepseek: `DEEPSEEK_API_KEY`) or `codewhale auth set`. Not in the contributor image: local mode only. |
| `kiro` | Kiro CLI (host-installed). Headless-only: `kiro-cli chat --no-interactive --agent-engine v3 --trust-all-tools --model MODEL prompt` (engine pinned in the spec). Authenticate with `KIRO_API_KEY` or `kiro-cli login`. Not in the contributor image: local mode only. |
| `grok` | Grok Build CLI (host-installed). Headless-only: `grok --permission-mode bypassPermissions --model MODEL -p prompt`. Authenticate with `XAI_API_KEY` or `grok login` (device-code flow). Not in the contributor image: local mode only. |
| `hermes` | Hermes Agent (PyPI `hermes-agent`, host-installed). Headless-only: `hermes --yolo --model MODEL -z prompt`. Configure a provider once or set a provider key (`OPENROUTER_API_KEY`, `OPENAI_API_KEY`, and others). Not in the contributor image: local mode only. |
| `openclaw` | OpenClaw (npm `openclaw`, host-installed). Headless-only: `openclaw agent exec --config-override '{"tools":{"exec":{"mode":"full"}}}' --model MODEL prompt` (isolated headless turn, prompt positional, stdin closed). Credentials are ambient — a provider env key or auth stored by OpenClaw — because the overlay cannot be combined with `--auth-env-only` (the CLI rejects the pair). Host approvals in `~/.openclaw/state/openclaw.sqlite` intersect the requested policy: narrow-only. Not in the contributor image: local mode only. |
| `muse` | Muse Code (`curl -fsSL https://dev.meta.ai/install.sh | bash`). Headless-only: `muse exec "<prompt>"` is its documented non-interactive sub-command. Auth is `META_API_KEY` (which muse says always takes priority) or `~/.config/muse/auth.json` written by `muse login` / `muse auth set --api-key-stdin`. Set `AGENT_MODEL` to a catalog id from `GET https://api.meta.ai/v1/models`, queried **from the machine that will run muse** — the catalog is caller-dependent (a workstation and an AWS container saw different model sets for the same key on 2026-09-08), and an id the caller cannot see fails at task time. **muse brings its own OS sandbox** (bubblewrap/seccomp on Linux, seatbelt on macOS), on by default — hive narrows it rather than refusing local launch. Installed in both images, pinned by version and per-arch SHA-256 from muse's release manifest. |
| `omp` | Oh My Pi — **interactive-only**: Hive starts ordinary `omp --model <id>` in the prepared tmux cwd, with no fabricated permission flags; there is no headless wiring for it. Sign in once on the host (run `omp`, complete its provider setup, quit): container mode stages an allowlist of `~/.omp/agent` — only the selected provider's credential rows — into the container ([#7678](https://github.com/hivecommons/hive/issues/7678)). The container is on bridge networking, like every backend's. Host networking is **opt-in**: it needs both `HIVE_OMP_HOST_NETWORK=1` (in the environment or `contributor.env`) and a primary model (`AGENT_MODEL`, else `modelRoles.default`) served on this host: a local model provider (`ollama`, `llama.cpp`, `lm-studio`, `vllm`, `lemonade`) or a `models.yml` provider whose `baseUrl` is loopback (`localhost`, `127.0.0.0/8`, `::1`) or `0.0.0.0`. With both, the container gets pi's host-networking exception so omp can reach that server, the launch prints one line saying so, and krun mode refuses (a microVM cannot share the host network). A local primary without the flag stays on bridge networking (omp then falls back to another model) and the launch prints one line saying how to opt in; a hosted primary ignores the flag. Sharing the host's network namespace exposes every service on the host's loopback to the container (the model server's own unauthenticated API included) and host abstract UNIX sockets (X11, ICE), lets it listen on any host interface, LAN-facing ones too, and squat loopback ports, and sends its traffic from the host's address past bridge-level firewall rules; the staged throwaway `~/.omp` copy and its narrowed credentials are unchanged. On macOS under podman machine, whose host network is its Linux VM, the container keeps bridge networking and the launch says so. A hosted primary keeps bridge networking even with a local advisor. The contributor image ships a pinned, checksummed `omp` ([#7661](https://github.com/hivecommons/hive/issues/7661)) so `just contribute-hive omp` runs without an `omp` on the host. No verified local confinement mechanism, so local mode refuses without `HIVE_OMP_DANGEROUSLY_RUN_UNCONFINED=1`; container mode is the supported boundary. Full setup notes: [docs/backend-setup.md](../../docs/backend-setup.md) |
| `openhands` | OpenHands CLI (`uv tool install openhands --python 3.12`; PyPI `openhands`, MIT). Headless-only: `openhands --headless -t "<prompt>" --always-approve --override-with-envs`. Auth is `LLM_API_KEY` (plus `LLM_BASE_URL` for an OpenAI-compatible gateway) or the `~/.openhands/agent_settings.json` an interactive first run writes; `AGENT_MODEL=provider/model` (any litellm id) is forwarded as `LLM_MODEL` — the CLI has no `--model` flag and ignores `LLM_*` without `--override-with-envs`. No sandbox on this path, so local mode refuses without `HIVE_OPENHANDS_DANGEROUSLY_RUN_UNCONFINED=1`; the contributor image ships the CLI's self-contained release build, and container mode always runs it headless. Upstream has marked the CLI repo as no longer actively maintained in favour of Agent Canvas — T3 experimental. Full setup notes: [docs/backend-setup.md](../../docs/backend-setup.md) |
| `omnigent` | Omnigent CLI ([github.com/omnigent-ai/omnigent](https://github.com/omnigent-ai/omnigent), Apache-2.0). Meta-harness over Claude Code, Codex, Cursor, Pi, and custom agents. Auth uses ambient provider API keys (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`), Databricks profiles (`~/.databrickscfg`), or session tokens in `~/.omnigent/auth_tokens.json` / `~/.omnigent/config.yaml`. Launched as `omnigent run --server local`; remote-server mode is unsupported. No OS sandbox wired by Hive on the local CLI path, so local mode refuses without `HIVE_OMNIGENT_DANGEROUSLY_RUN_UNCONFINED=1`; container mode is the recommended boundary and stages only `auth_tokens.json` and `config.yaml` from `~/.omnigent`. Omnigent's internal policy engine and sandboxing compose additively, while Hive egress/API proxy remains strictly authoritative on all GitHub writes — T3 experimental. See [backend-omnigent-cli-contract.md](backend-omnigent-cli-contract.md). |

## Running multiple backends under one account

One GitHub account maps to one contributor profile per hub — one `ContributorID`, one auth token, one trust tier. The hub keys assignment cooldowns, failure streaks, quota holds, and ownership fences on that identity, so without a distinguisher two relays under the same account collide on a single active-task slot. (Task leases are the exception: since [#7774](https://github.com/hivecommons/hive/issues/7774) the hub keeps one lease per task an identity holds, so an identity whose tier allows `max_concurrent > 1` can hold several tasks across its connections and a reconnect on any one of them resumes that task rather than being answered `task_revoke` because a later task had replaced its lease.)

The optional `HIVE_SESSION` session label removes that limit. When a relay declares a session, the hub keys the per-identity state above on `ContributorID#session` instead, so each labeled relay holds its own task independently. The relays still share the account's tier limits, though: at most `max_concurrent` of them hold a task at the same time (1 for a newcomer, 2 for a contributor, and 5 for a trusted contributor by default), and the rest queue until a slot frees. So the example below runs three relays at once only when the account's tier allows that many concurrent tasks. Because `HIVE_SESSION` **defaults to the backend name**, the common case needs no configuration at all — this runs three concurrent relays under one account, with sessions `claude`, `agy`, and `pi`:

```bash
just contribute-hive claude   # terminal 1 — session "claude"
just contribute-hive agy      # terminal 2 — session "agy"
just contribute-hive pi       # terminal 3 — session "pi"
```

Set `HIVE_SESSION` explicitly when you want two relays of the *same* backend:

```bash
HIVE_SESSION=claude-a just contribute-hive claude   # terminal 1
HIVE_SESSION=claude-b just contribute-hive claude   # terminal 2
```

The labels must be distinct: two same-backend relays with identical labels (including the identical *default* label) share one session identity and collide on a single active-task slot, exactly as if no label were set.

With named profiles, use `hivectl hives session <name> --label <label>` to make the second session explicit in `profiles.yml` instead of exporting `HIVE_SESSION` by hand. The command copies the selected hive profile under a new name (default `<name>-<label>`) and stores the session label there; `hivectl hives use <session-profile>` projects that label as `HIVE_SESSION` for the active relay.

What the session label does **not** scope: auth, trust tier, model admission, and rate-limit accounting all stay per-account. Extra sessions share your account's rate limits — this is a way to run several backends concurrently, not a way to get more throughput headroom.

Notes:

- Both launch modes honor `HIVE_SESSION` from your shell environment: local mode inherits it directly, and `just contribute-hive` / `src/compose-contributor.yaml` forward it into the container.
- The hub sanitizes the label before use: only `[A-Za-z0-9._-]` survive, capped at 32 bytes. `HIVE_SESSION="my session!"` becomes `mysession` — you will not get the label you typed. A label that sanitizes to empty counts as unset.
- `HIVE_SESSION=""` (explicit empty string) opts out entirely: the relay declares no session and the hub uses the bare per-account identity — byte-for-byte the pre-session single-relay behavior.
- The feature is additive and backward-compatible: an older hub ignores the unknown field and treats the relay as a single session, and an existing single relay that never sets `HIVE_SESSION` still defaults to its backend name, which only matters once a second relay connects.

### Sharing one quota reserve across those relays

Extra sessions share your provider account's quota, so two relays under one account can each hold their own reserve against the *same* pool and, between them, spend past it. The cross-process quota-pool store closes that gap. Set `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` (and, when two relays authenticate to the same account, an identical `HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT`) on every relay that shares a provider account:

```bash
HIVE_CONTRIBUTOR_QUOTA_POOL_DIR=~/.config/hive/quota-pool \
HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT=my-anthropic-account \
  just contribute-hive claude
```

Relays that resolve to the same opaque pool key then share one guard state through atomically-written files. While one relay runs a task it reserves the pool; a second relay on the same pool holds rather than admitting alongside it, so the two cannot independently oversubscribe the reserve. The reservation is a lease refreshed while the task runs and swept if a relay dies, so a crash cannot wedge the pool. The account value is hashed into the key and never logged raw. The store is opt-in — with `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` unset the guard is purely in-process, exactly as before.

> Note (safe subset, kubestellar/hive#6953): nothing derives the provider account identity automatically yet — that prober is a separate issue — so the pool is opt-in and keyed by what you configure. A default install with no reading source still admits (it has nothing to guard), unchanged.

### How the reading reaches the guard (kubestellar/hive#6967)

The guard evaluates a reading; something has to produce it. The Go rotation probers normalize provider usage into windows (`kind`, `pct_remaining`, `resets_at`). The hive process publishes readings into the pool directory as `<poolKey>.reading.json`, written atomically (temporary file + rename). The relay's automatic-reader set is `claude`, `codex`, `agy`, `gemini`, `kiro`, and `copilot` (only when `HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE` is a positive integer); with no explicit `HIVE_CONTRIBUTOR_QUOTA_READING_FILE` / `_JSON`, those candidates use the pool-keyed path. A reader candidate is not necessarily a launchable relay backend. **Pi is excluded**: it needs an explicit source for its actual provider/account, as described in [Provider adapter sources](#provider-adapter-sources).

**Publishing is default-on for supported backends (kubestellar/hive#6987, satisfying #6967 criterion 1).** The pool directory no longer has to be hand-configured. When `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` is unset, both the Go publisher (`rotation.DefaultContributorPoolDir`) and the JS relay (`defaultContributorPoolDir`) derive the same per-install directory: `$XDG_CONFIG_HOME` (honoured explicitly first, exactly as the hivectl session cache does, because Go's `os.UserConfigDir` ignores it on darwin) or the platform user-config dir, joined with `hive/contributor-quota`. The two derivations must stay byte-for-byte identical or the publisher writes where the relay never reads — the same parity the shared pool-key vectors pin (`TestDefaultContributorPoolDir_XDGParity` on the Go side, `#6987 defaultContributorPoolDir matches Go under XDG_CONFIG_HOME` on the JS side). An explicit `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` still overrides the location.

**A standalone contributor publishes its own readings (hivecommons/hive#10299).** The paragraphs above describe a host running `hive`. The standard standalone contributor launch paths run no `hive` process, so until #10299 they had no publisher at all: the guard reported that it was not guarding anything and admitted work unless the contributor maintained a custom reading program. They now start `hive-quota-publisher`, a small publish-only command that probes the contributor's **own** backend with the contributor's **own** credentials and writes the same pool-keyed `<poolKey>.reading.json` and `<poolKey>.publisher.json` the server-mode publisher writes — the same `pkg/rotation` provider readers, the same normalization, the same atomic write, the same bounded five-minute poll with provider-error backoff. While agy is signed out, the publisher looks again every 30 seconds for the first hour, so a new sign-in is picked up quickly; it does not where `xdg-open` is installed, because a signed-out agy opens a browser on every start. No hub deployment, no local Hive server and no custom schema conversion are involved.

| Launch path | What starts the publisher |
| --- | --- |
| `just contribute-hive <cli>` (container, the default) | `bin/contributor-agent.sh`, the image entrypoint, next to the relay |
| The isolated Compose example (`src/compose-contributor.yaml`) | the same entrypoint — it runs the same image |
| `just contribute-hive <cli> local` | the recipe itself: an installed `hive-quota-publisher` if there is one, otherwise a build from this checkout when a Go toolchain is present |

The publisher **starts and stops with the contributor**, so a stopped contributor leaves no process refreshing its pool's presence marker. It stands down, says why on stderr and exits 0 — never blocking the launch — in these cases:

- `HIVE_CONTRIBUTOR_QUOTA_PUBLISH` is `0`/`false`/`off`/`no`: the explicit opt-out. Anything else (including unset) publishes.
- `HIVE_CONTRIBUTOR_QUOTA_GUARD=off`: nothing would read the reading, so nothing is probed.
- `HIVE_CONTRIBUTOR_QUOTA_READING_FILE` or `_JSON` is set: the operator has declared where readings come from, and a second publisher would compete with it for the same pool.
- The backend is not one of the guard-supported automatic-reader candidates (`claude`, `codex`, `agy`, `gemini`, `kiro`, `copilot`): it is named as unsupported at startup rather than left waiting for a reading that can never be produced. This includes Pi.
- The backend is `copilot` and `HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE` is unset or invalid. Set it to a positive integer matching the plan's included premium requests per calendar month to enable the built-in reader.

**Checking that readings land.** The startup line says the publisher started, not that its writes succeed. After each publish it updates `<poolKey>.publisher-health.json` in the pool directory with `last_success_at`, `last_error_at`, `last_error`, `success_count` and `error_count` for the current process. A success means the reading and the presence marker were both written, even when the reading itself is `unknown`. If the whole directory is unwritable this file cannot be updated either, so an `updated_at` more than a few `interval_ms` old also means nothing is landing. A failed write is logged on the publisher's stderr as a JSON `WARN` line, `contributor quota publish failed`, naming the backend, operation, path and error; it repeats on every five-minute poll until the fault is fixed. The relay does not read the health file.

In local mode a host with neither an installed binary nor a Go toolchain keeps the previous no-publisher behaviour and prints a note pointing here; nothing about the guard's own semantics changes in that case.

Two safety properties are deliberate:
- **A failed probe never publishes a healthy reading.** A probe error is published as `state: unknown`, which the guard *holds* on — it is never turned into "plenty of headroom". Publishing an admit off a measurement that failed would be exactly the fail-open this guard exists to prevent. One deliberate exception in the publish-only manager (below): a probe that failed because the CLI is **not installed** publishes *nothing* — nothing is written, so the relay evaluates exactly what it would with no publisher: `unprovisioned`, which `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED` decides (unset, it holds). That is not a fail-open: an absent CLI cannot spend quota on that host, while a published `unknown` would hold the pool even where the contributor chose `admit`. Under operator-configured rotation, `not_installed` keeps publishing as `unknown` — there the provider was named explicitly, so it is real signal.
- **A missing reading counts as `unknown` rather than `unprovisioned` only on POSITIVE evidence of a publisher (kubestellar/hive#6987, condition (b)).** `unknown` always holds. `unprovisioned` admitted on every backend when #6987 landed; since hivecommons/hive#24538 it holds on every backend unless `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit` is set (hivecommons/hive#27409 exempted backends without a quota reader for a short time; hivecommons/hive#28257 ended that). The rest of this item gives the original reasoning. #6987's title paired "make publishing default-on" with "flip `unprovisioned` to a hold". The flip is gated on the guard being able to distinguish "a publisher is expected here but has not written yet" from "nothing will ever write here" — flipping blind would strand every host with no route, the exact fleet-wide stop #6951's ruling avoided. Both previously-recorded conditions are now implemented. **Condition (a)**: the publisher no longer depends on `governor.rotation.enabled` — when rotation is disabled, `src/cmd/hive/main.go` starts a publish-only manager (`rotation.NewContributorReadingPublisher`) that probes the guard-supported providers and publishes readings without enabling failover. **Condition (b)**: the publisher writes a per-pool **presence marker** (`<poolKey>.publisher.json`, `rotation.ContributorPublisherMarkerPath`) when its probe loop starts and refreshes it atomically with every published reading; the relay judges it purely by mtime (a torn or unparsable marker can never strand a host) against the same TTL as reading staleness. A probe that fails because the CLI is **not installed** publishes nothing and *removes* the marker — an absent CLI cannot spend quota, and either a published `unknown` or a leftover marker would strand that pool on a hold. Under operator-configured rotation, `not_installed` keeps publishing `unknown` and keeps its marker — there the provider was named explicitly, so it is real signal. So the two dirs now behave like this:
  - With an **explicit** `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR`, the operator has declared a publisher feeds this pool, so "no reading yet" (or a torn file) is `unknown` and **holds** while the publisher catches up — the opt-in flip #6967 already shipped for the configured case.
  - With the **derived default** dir (no env var), a *present* reading is evaluated normally (a torn or `state: unknown` file still **holds** — fail-closed). The exception is a `stale` reading with no fresh marker: no live publisher will refresh it (for example one an earlier container run left behind), so it counts as `unprovisioned`, with a one-time warning ([#22729](https://github.com/hivecommons/hive/issues/22729)). A **missing** reading with a **fresh marker** is "publisher expected, not written yet" and **holds** — this is the #6987 flip, taken exactly where it is safe. A missing reading with **no fresh marker** — a relay-only host running no `hive` process, a dead publisher whose marker went stale, or an uninstalled CLI — falls through to `unprovisioned`. By default the relay then **holds** as `quota_unmeasurable`; `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit` takes work instead.
- **An unsupported backend — one with no adapter — keeps reporting the guard unavailable and holds by default**, like any other backend without a reading. The startup warning names the settings that release it: a reading of your own, the relay's budget kind, or `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit`.


### Scoped controls when the guard holds (`ask` mode)

In the default `ask` mode, when the guard holds it prints the four scoped controls #6833 specifies. Because the relay usually runs detached, these reach it through the pool directory rather than its stdin, so they work against a container or a background process. Run them from the repo (they honour the same `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` / account as the relay):

```bash
just contribute-quota continue-once          # admit one task, then re-evaluate the guard
just contribute-quota continue-until-reset   # admit until the guarded window resets
just contribute-quota disable-session        # turn the guard off for the running relay session
just contribute-quota pause-until-reset      # stay paused even if quota recovers, until the window resets
just contribute-quota resume                 # clear any active override
just contribute-quota status                 # show the relay's current hold and any override
```

In container and krun mode, `just contribute-hive` mounts your `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` into the container (at `/home/dev/.hive-quota-pool`) and points the relay there, so these commands reach a container relay too. It also passes `HIVE_CONTRIBUTOR_QUOTA_GUARD`, `HIVE_CONTRIBUTOR_QUOTA_POOL_ACCOUNT`, `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED`, `HIVE_CONTRIBUTOR_BUDGET_KIND` and `HIVE_CONTRIBUTOR_BUDGET_MONTHLY_CAP_USD` through when set. Set them before the launch, either exported in the shell or in `contributor.env`; a relay that is already running keeps what it started with. `just contribute-quota` reads `contributor.env` too, so a value set there works on both sides. The pool key includes the backend, so if you launched with a backend argument that differs from `AGENT_BACKEND` in `contributor.env`, run the controls as `AGENT_BACKEND=<backend> just contribute-quota …`.

Every override is narrowly scoped and expires mechanically, so none silently becomes a standing authorization to spend: `continue-once` is consumed after exactly one admitted assignment; `continue-until-reset` and `pause-until-reset` expire the moment that exact window reports a new reset epoch; `disable-session` expires when the session process exits. A reset epoch within five minutes of the pinned one counts as the same reset, because providers restate a window's reset time with a little jitter between readings (a weekly reset reported as 07:00:00.373Z, then as 06:59:59.634Z five minutes later). A real roll moves the reset by a whole window, and the shortest window any adapter publishes is an hour, so it still ends the override.

When the hold lifts, the relay logs `Contributor quota guard released` and says why: a fresh reading that clears every reserve, or the override that released it (`continue-once`, `continue-until-reset` or `disable-session`) together with the window that is still below its reserve. An override only ever authorizes spending below *your own* configured reserve — it never bypasses an unknown/unreadable quota (that still holds), and it never enables paid credits or changes any provider billing setting. `pause` mode holds the same way but offers no override path; `off` disables the guard for the session.

### Model reporting details

When `AGENT_MODEL` is unset, the relay reports the model the CLI is actually running where the CLI records one locally — claude, copilot and bob from their session transcripts, codex from its newest `$CODEX_HOME/sessions/**/rollout-*.jsonl` (falling back to the top-level `model` in `$CODEX_HOME/config.toml`) ([#4117](https://github.com/hivecommons/hive/issues/4117)), and omp from its own config and session records ([#7760](https://github.com/hivecommons/hive/issues/7760)). omp chooses its models in `~/.omp/agent/config.yml` rather than from a flag, so an omp contributor rarely sets `AGENT_MODEL` at all; the relay reads `modelRoles.default` (and the newest session's `model_change` record, so a mid-task `/model` switch is reflected on the next progress tick), splits the `:level` suffix off into the reasoning effort, and reports the primary as `provider/model`. When omp's `--advisor` is on — `advisor.enabled: true`, or an `__advisor.jsonl` sidecar beside the session — the advisor's `modelRoles.advisor` selection is reported too, as `advisor_model` / `advisor_reasoning_effort`, so a contributor whose work is done by one model and reviewed by another shows both: `openai-codex/gpt-5.6-terra (medium) + advisor anthropic/claude-opus-5 (high)` in the fleet view, the activity rail, the run rows, and the `-- hive:` trailer on the PRs it opens (`… model=openai-codex/gpt-5.6-terra effort=medium advisor=anthropic/claude-opus-5 advisor_effort=high`). `AGENT_MODEL` / `AGENT_REASONING_EFFORT` still win for the primary when set; the advisor has no env var and is always what omp records. A bare omp with no advisor, or any other single-model backend, reports exactly what it did before — the advisor fields are omitted, not empty. One caveat ([#7922](https://github.com/hivecommons/hive/issues/7922)): omp writes no session until its first turn, so until then `modelRoles.default` is the only source, and it says what omp is *set* to run, not what it resolved — an omp whose stored credential for that provider has been disabled (a revoked OAuth refresh token) quietly resolves some other provider's model instead. The relay therefore checks the credential store omp runs against: when the configured provider's credential is disabled, no model is reported and the relay withholds `ready` (logging the cause omp recorded and the fix — sign in again on the host and restart) rather than advertise `claude-sonnet-5` for a container that would work tasks on a local fallback model. A mid-task `Error: No API key found for <provider>. Use /login …` in the pane is classified as blocked on a human, the same as claude's `Please run /login`. When omp cannot use its configured default at all (the model is not in its catalogue, for example a local Ollama it cannot reach, or the provider has no usable credential), it says so on its pane at startup, `Warning: Default model <x> not found. Using <y>` (or `… is unavailable (…). Using <y>`), and works on `<y>`. The relay reads that warning only while omp starts, before the first task prompt reaches the pane (a line of agent output could imitate it after that), keeps the first sighting, and from then on reports `<y>`, logging that omp fell back from `<x>`; the fallback alone does not withhold `ready`, since running on `<y>` may be acceptable (the disabled-credential check above still can). A session transcript, once omp writes one, still wins.

agy keeps no local record of its selected model, so the relay reads it from the footer agy draws under its input box (`Gemini 3.7 Flash · high`) at auth and on every progress tick ([#23090](https://github.com/hivecommons/hive/issues/23090)). The display name becomes the catalog stem (`gemini-3.7-flash`), and the effort is reported separately with source `observed`. Only a Gemini name on the pane's last non-blank line, directly under the box's rule, counts; anything else leaves the model unknown. The footer is a live reading, so once two captures in a row find no model, the first of them at least a minute old (half the two-minute progress interval), the relay sends `model_state: unknown` (on `task_progress`, and on the other frames that carry its model) and the hub drops the model it last received: the fleet card and the run records then say `unknown`, not the last footer model. A single miss, such as a picker drawn over the footer for a moment or a failed pane capture, keeps the last footer's model and effort, and so do several misses seconds apart: the relay also reads the footer at auth, task start and standby, so those reads can land inside one short-lived picker. No other backend sends `model_state`, and a frame that only omits the model keeps the last one.

The reasoning effort follows the same rule ([#21723](https://github.com/hivecommons/hive/issues/21723)), with its provenance reported alongside it ([#22390](https://github.com/hivecommons/hive/issues/22390)): `reasoning_effort_source` on `auth_response` and `task_progress` says where the value came from: `explicit_override` (the operator's `AGENT_REASONING_EFFORT`), `observed` (the effort the CLI's own session records show), `inferred_default` (a config the CLI itself reads), or `unknown`. The precedence is exactly that order; the value and the source always agree, so an observed `medium` is never labelled inferred or vice versa. `AGENT_REASONING_EFFORT` wins when set (for agy, cline, muse and claude, only a value the CLI accepts; for copilot, only a value the CLI accepts *and* only with a concrete `AGENT_MODEL` — when that is unset or `auto` the flag is dropped entirely, because auto picks a model per task, and the reported effort falls through to the rules below rather than the override; agy with a model runs at `low` when none is given). When it is unset, the relay first reports the OBSERVED effort where the CLI records one: claude from the `effort` / `perTurnEffort` fields on assistant transcript entries, copilot from `session.usage_record` events in `events.jsonl`, codex from the newest rollout's `turn_context.effort` (else its `thread_settings_applied.reasoning_effort`), and omp from `thinking_level_change` records in its session. Each value is validated against the backend's effort vocabulary; an unrecognized string is never reported. Next, as a reliable inferred default: omp from the `:level` suffix described above, and codex from the top-level `model_reasoning_effort` in `$CODEX_HOME/config.toml`, the key the relay's own `-c model_reasoning_effort` flag overrides (a `[profiles.*]` table is not read, and a value outside `minimal`, `low`, `medium`, `high`, `xhigh` is ignored). When nothing is known, the relay reports `default` with source `unknown`: the backend runs at its own default. The hub then records `default` rather than a blank, and a legacy `default` with no source is displayed as `default-legacy`, never as an observed value, in the fleet, run history and per-effort stats, where a measured ranking counts `observed` and `explicit_override` records only (`?effort_source=measured|all|<provenance>` on `/api/governor/pr-models`). `default` is a report only: it never reaches the CLI as an effort flag, and against an effort floor with `contribute_reject_unknown_effort` it is treated as no effort.

The relay reports `AGENT_REASONING_EFFORT` only for a backend that gets it. Every backend that the row for that variable does not name, `litellm` and `pi` among them, runs at its own effort, so its relay reports `default` whatever the variable says. A hive with a minimum effort and `contribute_reject_unknown_effort` then refuses that relay.

#### Which sources count as evidence of the served model

The model is reported with its provenance, the same way the effort is ([#23358](https://github.com/hivecommons/hive/issues/23358), part of [#23356](https://github.com/hivecommons/hive/issues/23356)): `model_source` on `auth_response` and `task_progress` is one of `observed`, `configured`, `router_alias` or `unknown`. Both new fields are additive and optional; an older hub ignores them.

- **Session records written by the CLI** are evidence of the served model, and are reported as `observed`: the Claude Code transcript's `message.model`, Copilot's `events.jsonl`, the Codex rollout's `turn_context.model`, and omp's session `model_change` and assistant records (also omp's own startup fallback warning, the prewalk handoff omp records, and agy's model footer, each the CLI's own report of the model it runs). `observed` applies only when that model is served by a provider the CLI ships with.
- **Config and env** (`AGENT_MODEL`, omp's `modelRoles`, Codex's `config.toml`) are reported as `configured`. They say what the CLI is set to run, not what served the request, so they are not evidence of the served model.
- **Router aliases** are reported as `router_alias`: the selection resolves through a user-defined provider or endpoint, such as an omp `models.yml` or pi `models.json` custom provider with its own `baseUrl`, or the `litellm` inference route. An alias such as `9router/hive-free` names the route. The relay sends `resolved_model` when response metadata names an upstream distinct from the alias, or when an enabled router request-log adapter identifies the upstream for the task.
- **LiteLLM proxy configuration** can also resolve an alias. The relay checks `GET /model/info` at `HIVE_LITELLM_ENDPOINT` on connect and before each ready request, with a one-minute cache. It uses `HIVE_LITELLM_API_KEY` for the proxy request when set. If every deployment listed for the exact alias has the same `litellm_params.model`, the relay reports that upstream with `resolved_model_source: "proxy_config"`. The key and the rest of the proxy response stay with the relay. Recorded upstream evidence takes precedence. Aliases load-balanced across different models stay unresolved when the relay has no recorded upstream, as do missing aliases and failed or timed-out lookups. When the lookup does not resolve the alias, the relay reports why beside `model_source` as `resolved_model_status` (on `auth_response`, `ready`, `task_progress` and the terminal frames), stores it on the contributor profile and run records, and the dashboard keeps it as a tooltip that names the cause and the contributor's fix ([#25034](https://github.com/hivecommons/hive/issues/25034), [#25789](https://github.com/hivecommons/hive/issues/25789)). The line itself shows the model name spelled in the alias, the final path segment kept as written, followed by a muted "from alias" note: `rits/zai-org/glm-5-3` whose lookup was refused reads "glm-5-3 · from alias rits/zai-org/glm-5-3", and an alias that is already a bare name reads "glm-5-3 · from alias" ([#25990](https://github.com/hivecommons/hive/issues/25990)). That name is display only. The hub does not store it as `resolved_model`, model rankings still count the run under the unresolved-alias row, and model admission keeps matching the declared `model` exactly as before. Two cases keep the older red wording, "real model unknown (why)": an alias the proxy spreads over several models (`alias_ambiguous`), because no single name is honest there, and an alias with no final segment to read (empty, or ending in `/`). The statuses are: `ok` (the proxy configuration named one upstream), `not_litellm` (the backend is not the litellm route, so no proxy lookup exists), `no_endpoint` (`HIVE_LITELLM_ENDPOINT` is not set), `bad_endpoint` (the endpoint is not a plain http(s) URL), `no_key` (no `HIVE_LITELLM_API_KEY` is set and the proxy answered 401), `http_<code>` (the proxy refused the lookup, e.g. `http_403`), `timeout`, `bad_json` (the answer was over the size cap or not JSON), `error` (the request itself failed), `alias_missing` (the answer lists no deployment for the alias), `alias_ambiguous` (the alias's deployments name more than one upstream) and `alias_invalid_upstream` (the upstream is missing, malformed or longer than the hub's 64-character model limit). The outcome is also logged once per change at normal level with the alias, the status and the number of deployments seen; the key and the response body are never logged. Because the relay passes its environment on to the agents it starts, a contributor who wants the lookup should use a separate LiteLLM key that can only read model info, or one limited to that model with a small budget — never their main or admin key ([#25110](https://github.com/hivecommons/hive/issues/25110)). `/model/info` lists only the alias's own deployments, not LiteLLM's `fallbacks`, `context_window_fallbacks` or `content_policy_fallbacks`, which send a failed request to a different model group. When the proxy configuration is the only source, a task that a fallback model served is still credited to the alias's primary upstream; recorded response metadata or a router request log, when present, takes precedence and can name the model that actually answered. Verified PRs with a resolved model count under that upstream in the rankings, with LiteLLM recorded as the setup. [LiteLLM proxy API reference](https://docs.litellm.ai/api-reference)
- **Unknown sources** are reported as `unknown` when the relay cannot classify the selection. The relay uses the provider definition to identify router aliases and requires upstream evidence before resolving them.

When a router alias stays unresolved, such as an omp gateway that records the alias in both its `model_change` and assistant records, set `AGENT_MODEL_ROTATION` to a comma-separated list of concrete models instead of naming the alias/route in `AGENT_MODEL`. The relay then launches the backend with the next concrete model per headless dispatch (interactive launches pick once at startup, seeded by container/session name so a fleet of relays spreads across the list with no shared state), and that concrete model is what `auth_response`, `task_progress`, the completion receipt and the PR trailer report. An explicit `AGENT_MODEL` still wins and disables rotation. This reports the model the relay asked the gateway for; a gateway that itself rotates behind that model name still applies, invisibly, exactly as a router alias does today.

Rotation spreads load but never looks at the work: a one-line label fix and a cross-package refactor run on the same entry. `AGENT_MODEL_DIFFICULTY` routes by difficulty instead ([#27901](https://github.com/hivecommons/hive/issues/27901)): a level-to-model map such as `simple=haiku,medium=sonnet,complex=opus` where each headless task is rated simple, medium or complex from the hub's complexity tier, the issue's labels and its title (`medium` when a titled task has no stronger signal), and the mapped model runs it. The rating is a deterministic label/keyword pass (`bin/lib/task-difficulty.js`), not a model call, so it cannot time out or spend budget. The hive's Model Filter is not applied to a model swapped in after assignment, so the relay first confirms the mapped model with `GET /api/contribute/check`. Every miss — a task with nothing to rate from, a level with no entry, a model the hive refuses or cannot confirm — falls back to the current model (the rotation entry, or the backend default without `AGENT_MODEL_ROTATION`), which is also restored before the next `ready` so the model the hive checks is one the next task can run on. An explicit `AGENT_MODEL` pins one model and disables the map, and interactive sessions are never rerouted (the launch line governs there); the level and model travel on the run's frames as `difficulty_level` and `difficulty_model`.

The relay reads only the model fields and the provider's `baseUrl` key: no prompts, completions, credentials or request bodies are read or sent.

## Task execution reference

Run-stage work uses per-stage git worktrees instead of sharing a dirty checkout between concurrent stages. The hub keeps a shared source clone and creates worktrees under the workspace root as `runs/<run-key>/<stage>-<generation>`, starting each from the target branch. The default live-worktree cap is eight (`runs.max_worktrees`); a ninth concurrent run-stage kick is refused and audited rather than reusing another stage's tree. Reclaiming or completing a stage removes its worktree.

### The pull request open asks the hive claim, not only GitHub

Immediately before your agent's `gh pr create` into its task's repository, the gh wrapper asks the hive for permission for that issue ([#26375](https://github.com/hivecommons/hive/issues/26375)). The wrapper drops one request file in the relay's ask directory and your relay asks the hub over its WebSocket (`pr_open_ask`); the hub answers from the claim it holds — yes only while this worker's claim is live, and once per issue, so two workers whose checks raced cannot both create. A grant does not outlive its holder's claim: when the ledger names a new worker the live claimant, its ask supersedes the permission left by an earlier holder whose task was released, failed or revoked, so a crashed session cannot refuse every later worker until the claim TTL expires. A claim that lapsed while the worker still holds the task is recorded for it again, unless another holder took the issue or the claim was released on purpose, so finished work is not refused ([#27695](https://github.com/hivecommons/hive/issues/27695)). A refused create stops the agent on that task with `HIVE_VERDICT: no_work_needed`. The hub does not read that report as "nothing left to do": the issue goes back on offer, and nothing offers to close it. When the worker had pushed a branch whose name carries the issue's number to the repository, the hive opens the pull request from it, provided the worker is a known contributor, the issue is open, nobody else holds it, no pull request covers it, and the branch is unprotected, never had a pull request and was pushed to by one account only. It opens none when the repository is paused, when its `open_prs` mode refuses it, or when the claim was taken from the worker on purpose (someone released it, an operator requeued the task, another claim took it over); a claim the hive itself cleared up after a lapsed lease or a lost connection does not count as that. At a hold-gated ACMM level (L3-L5) the pull request carries the ready-for-review label, like one opened through the pull request relay; where the repository's `writeback` settings forbid that label, no pull request is opened. Every relay pushes under the hive App's one login, so a push under that login counts only for the session the hive last gave the issue to, and only when every push to the branch came after that. Otherwise only pushes under the worker's own account count; that also applies to a lane worker, and to a refused worker after a hub restart. A branch in the contributor's own fork is not visible to the hive this way. GitHub cannot see a lapsed claim or a pull request opening at the same moment, which is why the cover check that reads GitHub is no longer the only gate. An unreachable hive is not permission either: once the hub has been unreachable long enough that its lease on the task must have expired (15 minutes without progress), the relay refuses the create itself; a brief outage within that window does not block it. The ask is negotiated as the `pr_open_ask_v1` capability: against a hub that does not advertise it the relay does not wait for an answer that cannot come, and the create goes ahead (fail open, within the lease window). It is also fail open when the relay itself is dead or silent: the wrapper waits `HIVE_PR_CLAIM_ASK_TIMEOUT` (15s), then opens the pull request with a notice on stderr. And a hub whose transport is alive but never answers the ask is allowed while its last pong is under 15 minutes old. The ask is a coordination gate for honest racing workers, not an authorization boundary. `HIVE_PR_CLAIM_ASK=off` in the agent's environment switches the ask off.

The ask directory itself is validated on both ends: the `/tmp` name is predictable, so the relay only marks (and the wrapper only trusts) a directory that is a real directory — not a symlink — owned by the relay's user with mode 700, and answers are written exclusive-create so a pre-created directory cannot be used to forge or deny an answer; anything else fails open exactly as a relay without the ask channel does. The ask is a coordination gate for honest racing workers, not an authorization boundary: the agent runs as the same user as the relay and could switch the ask off, so it must not be relied on for more than it is.


### The checkout path reaches the agent as a literal, not as `$HIVE_WORKSPACE_DIR`

The hub writes the checkout as `$HIVE_WORKSPACE_DIR/<owner>/<repo>` because it cannot know the path — it differs per contributor (`contributor-agent.sh` defaults it to `~/workspace`; local mode differs again). That is fine inside the shell commands the prompt quotes, but the agent reads it as *the path of the repo* and hands the same string to its CLI's non-shell file tools, which do not expand shell variables: omp opened 3 of 5 sessions in one night with `Path not found: $HIVE_WORKSPACE_DIR/...`, and the advisor spent a `⟦concern⟧` explaining it — per task, since every task is a fresh CLI session ([#7908](https://github.com/hivecommons/hive/issues/7908)). The relay is the process that types the prompt and the one that knows the answer, so `resolveTaskPrompt()` substitutes the literal `TASK_WORKSPACE_DIR` for every `$HIVE_WORKSPACE_DIR` / `${HIVE_WORKSPACE_DIR}` before the prompt is typed into the pane or passed on the headless command line. The quoted shell commands work identically with a literal path; the hub's wording is unchanged.

### The base branch comes from the assignment, not from the checkout

Your relay works one issue at a time out of a single **persistent** checkout under `$HIVE_WORKSPACE_DIR`, and nothing resets it between tasks. The branch you find on disk therefore answers the *previous* task, not the current one.

So the assignment prompt names the branch each task's work belongs on, asks the agent to verify that remote branch after fetching, starts the work branch from it (`git checkout -b <your-branch> upstream/<base>`), and opens the PR against it (`gh pr create --base <base>`). A release-line prefix such as `[v6]` or an issue-body declaration such as `**Target: v6.**` wins over the hive build/default branch; the title wins if both declarations conflict. A server-validated `wrong_base` correction wins on the next offer. Without a declaration, Hive uses its own build branch only for `hivecommons/hive`; foreign repositories defer to their own contribution instructions and then their default branch.

If the named branch is absent, or the referenced code exists only on another release line, the agent reports `HIVE_VERDICT: wrong_base — <correct-branch>` instead of calling the issue already done. The prompt offers this outcome only when the task has a declared `vN` base: a repository whose branches are `main` / `testing` / `stable` has no release line to re-dispatch to, so there the agent follows the repository's own target rules and, if it cannot tell where the work belongs, asks with the `no_work_needed — decision: …` form. The relay carries that branch separately on `task_complete`; the hub accepts only a `vN` release line and verifies it through GitHub. A real branch is persisted as routing memory, receives only the ordinary short completion cooldown, and the issue is offered again with that branch in its prompt. A missing, malformed, or unverifiable branch is submitted to the central stage engine as a `Parked` fact, which derives `stage/045-needs-decision`, and gets one bounded note per task naming the proposed branch and quoting the agent's own reason (sanitized, capped, never used as a branch). That note is the park's question, so the generic needs-decision question is not posted beside it, and the recorded verdict reason carries the agent's words too. No `hive/already-done` label or completed-close path runs.

Before this, the prompt mentioned a branch exactly once ("push your branch to your fork") and never said which one to target, so one branch-specific issue redirected every later PR of a session: on 2026-09-02 five consecutive PRs landed on `v5`, only the first correctly, and three of the rest were fixes for defects live on the deployed `v4` ([#5729](https://github.com/hivecommons/hive/issues/5729)). Nobody in the loop could see it — the agent had nothing to check against, the contributor saw PRs opening and merging normally, and a maintainer saw correctly-formed PRs on a plausible branch.

Watching the pane, the base is the thing worth a glance: it is stated in the prompt, and the agent is asked to confirm it on the opened PR before reporting done.

### An issue may route its fix to another managed repository

Some managed repositories have issues turned off, so findings about them are filed in the hive's own repository. An issue-body declaration such as `Fix repository: hivecommons/vexa` (also `fix-repo:`, `**Fix repo:**`, or the short `Fix:`) names the managed repository the fix belongs to, in the same line-anchored shape as the `**Target: vN**` base declaration. The short `Fix:` spelling only routes when its value is a well-formed `owner/repo` slug — a cross-reference like `Fix: hivecommons/vexa#141` or a path like `Fix: cmd/foo/bar.go` is ordinary prose and leaves the issue an ordinary task — while the explicit spellings refuse a malformed value loudly (see below). The worker that takes the issue gets its credential scoped to that repository — still one repository, still at its trust tier — and the prompt's checkout, base-branch and PR instructions name it, while `Repo`/`Number` on `task_assign` keep naming the issue itself and `fix_repo`/`fix_forge` carry the target. The assignment's forge identity (`forge`, `host`, `forge_url`, `forge_login`) describes the target repository too, so the relay engages the right token cache, clone route and PR route. The heartbeat refresh and a post-reconnect resume re-mint for the same target, so a flap cannot quietly swap the credential back to the issue's repository.

On the relay side everything that follows the work follows the target: the broker's write allowlist carries the fix repository (remote-task mode), the pre-task fork sync syncs your fork of the fix repository when the hub marked the task push-to-fork, the remote-task prompt's push bullet names that same fork of the fix repository, the checkout sweep and the work-answer commit lookup key on the fix repository's checkout, and `gh pr create` into the fix repository is asked about like a create into the issue's own repository (the ask names the issue, whose claim is what the hive holds). A PR the agent opens in its own fork is judged against the fix repository too: the one-follow-up nudge that asks for it to be re-opened upstream names the fix repository, never the issue's. Claims, completions and the cover check keep naming the issue's repository.

Text in an issue alone never widens a credential: the declared repository must already be one of the hive's managed repositories (`project.repos`) on a forge the hive can start a task session for, and on the same forge as the issue itself — a GitHub issue cannot route its fix to a Forgejo repository, because the session would then run as a GitHub task holding a Forgejo credential, the same undeliverable dead end the declaration exists to remove. When the declaration cannot be honoured — an unmanaged repository, a malformed slug behind an explicit spelling, a different forge, or a target sitting in a mint-failure cooldown — the issue is withheld from every selection pass rather than handed to a worker that could prepare the fix but never deliver it, and the hive posts one comment on the issue naming the missing access ([#28829](https://github.com/hivecommons/hive/issues/28829): two sessions in a row stopped at the same 403 on such an issue). Adding the repository to the managed set, or dropping the declaration, offers the issue again. A declaration routes the work, never the gates: the target repository must also pass every repository-level gate the issue's own repository passes — enabled, not archived, not CI-paused, inside your acknowledged repo scope, and for a Forgejo target your declared capability and tier — and an item dropped by one of those gates counts under the same `filtered` key it would count under for an issue in that repository. That includes the fork-push target: a contributor who cannot push to the repository pushes to their fork of the *fix* repository, so an archived fork of it withholds the item for that account under `fork_archived` exactly as an archived fork of the issue's own repository does ([#28935](https://github.com/hivecommons/hive/issues/28935)).

### The assigning hive's writing guide travels with the task

If the hive that handed you the task sets [`project.writing_guide`](agent-configuration.md#writing-guide-how-issues-and-prs-should-read-projectwriting_guide), the assignment prompt carries it, immediately before the instruction to open the PR ([#8124](https://github.com/hivecommons/hive/issues/8124)). It is the repo owner's instruction for how the PR body should *read* — length, structure, register — and it never overrides what the repository's own `AGENTS.md` and `CONTRIBUTING` require, or what the prompt asks the body to contain.

The guide belongs to the hive that owns the task, not to your relay, because `task_assign` is built by that hub. A relay subscribed to two hives therefore gets each hive's guide on that hive's tasks, which is the right shape: the owner of the repository the PR lands in is who decides how PRs there read. A hive that sets no guide ships the prompt it always has.

### A decomposed root is claimed as its work package

When a decomposed root's open children edit overlapping files, the hive's implementing lanes offer the family as one [work package](labels-and-control-signals/glossary-and-operations.md#non-label-equivalents) on the root ([#22364](https://github.com/hivecommons/hive/issues/22364)). A contributor relay claiming that root gets the same package ([#22408](https://github.com/hivecommons/hive/issues/22408)). Selection groups the admissible candidates with the lanes' rule (`scheduler.BundleWorkPackages`), so a root held for its open sub-issues is offered when its children bundle, and only then. `task_assign` names the root and lists the bundled children in `bundle_issues`. The prompt says the root claim covers every child, gives the dependency order and requires ONE PR carrying a `Fixes #N` keyword for every child. The task's one lease on the root holds the children too (`bundle_keys` in the lease registry, restored on resume and after a restart), so no other contributor is offered a child while the package is in flight. A bundled child is offered only through its package. A root whose children split into two file groups anchors its first package, and the other group's children are offered singly. An unbundled issue is assigned exactly as before.

### An interrupted task's uncommitted edits are stashed, not inherited

The same persistent checkout has a second thing to inherit besides its branch: its **working tree**. A task that is revoked or aborted mid-edit — the hub restarted, an operator yanked it, the CLI crashed — is stopped by the relay with an interrupt, and until [#7790](https://github.com/hivecommons/hive/issues/7790) nothing then touched the tree. Its half-done edits stayed on its branch, and because every later task on that repo is told to reuse the checkout, each of them started from another task's uncommitted changes. Observed on projectbluefin/utah: one task revoked in a hub-restart cascade left three modified files behind, and the next four tasks on that repo all began from them. `git checkout -b` carries a dirty tree onto the new branch silently, so a literal `git add -A` would have shipped someone else's half-finished change under this contributor's name; the PRs that followed leaked nothing only because that agent happened to choose `git worktree add` each time.

Two things now hold, from either side of the pane:

- **The relay stops the agent's whole process tree on every task exit** — completion, failure, revoke, timeout, hand-back, drop, headless or interactive. Until [#29402](https://github.com/hivecommons/hive/issues/29402) a headless exit killed only the direct child PID, and since `SIGKILL` gives the agent no chance to stop its own subprocesses, every descendant was reparented to PID 1 (`podman-init`) and kept running — observed as a revoked task's two background shells still holding ~1.7 GB of RSS while the relay sat idle in `waiting`, ready to starve the next task in a memory-capped container. The child's tree is now frozen (`SIGSTOP`), snapshotted while the PPID links are intact, and signalled leaves-first: cline keeps its graceful `SIGTERM` with a `HIVE_CHILD_TERM_GRACE_MS` (default 1.5 s) pause before the `SIGKILL` that catches whatever ignored it; every other backend is `SIGKILL`ed outright.
- **The relay sweeps the checkout on every task exit** — completion, failure, revoke, shutdown, headless or interactive — *after* the agent is stopped. If `$HIVE_WORKSPACE_DIR/<owner>/<repo>` is a repository with uncommitted changes (untracked files included), they are set aside with `git stash push --include-untracked -m "hive leftover <task_id> (<repo>#<n>, <exit>)"`, never reset or cleaned: the leftovers are somebody's work, and `git -C <checkout> stash list` shows which task they came from. The sweep is best-effort and never fatal — a git still holding the index lock makes it log and move on — and it runs only against a directory the relay can prove is the task's checkout: `HIVE_WORKSPACE_DIR` must be set explicitly (the relay's own cwd in local mode is *your* hive checkout, and is never swept), and the per-repo directory must itself be a repository.
- **The assignment prompt tells the agent to look before branching**: run `git status`, stash anything it did not write with `git stash push -u -m "hive leftover"` rather than discard or commit it, confirm the tree is clean, and prefer `git worktree add` for its task branch so the shared checkout is never its working tree. This half covers a contributor whose relay never sees the checkout.

### Retired checkouts hold nothing that is not pushed

The persistent checkout has a cost: nothing ever deleted one, so a relay that serves many repositories — a relay scanner working a whole lane — keeps one checkout per repository it ever touched, and the machine's disk fills with them ([#29083](https://github.com/hivecommons/hive/issues/29083), the same growth that evicted the review fleet). `HIVE_RELAY_RETIRE_CHECKOUTS=1` (off by default; the generated task-pod ConfigMap of `bin/clanker-relay-brokered-k8s.sh` sets it) makes the relay remove the checkouts it can prove it no longer needs, after each task exit — the moment the agent is stopped and the leftovers are stashed. The retirement's `git` reads run off the relay's event loop, so a workspace of hundreds of checkouts neither stalls the relay's heartbeat nor holds back the task's terminal report.

In the brokered deployment the same setting, on the **task pod's** ConfigMap, does the work there: the relay container runs remote-task mode, spawns no CLI and never clones, so every checkout of that fleet lives in a task pod — a long-lived Deployment whose runner (`bin/clanker-relay-task.js`) owns the workspace. The runner retires after each task exit too, right after its own leftovers stash, under the same rule (shared with the relay in `bin/lib/checkout-retirement.js`), keeping the checkout of the task that just left and of whatever run the pod claimed while the sweep was reading. The setting on the relay container would be inert: it has no checkout to retire.

The workspace can hold work that is not pushed yet, so the rule for what is safe to delete is the checkout's own. A checkout goes only when it holds **nothing that is not on a remote already**:

- it is exactly `$HIVE_WORKSPACE_DIR/<owner>/<repo>` under the workspace root (the relay's explicitly set `HIVE_WORKSPACE_DIR`, never the local-mode cwd fallback; a task pod's workspace), a real directory, not a symlink, and a full repository — `.git` is a directory, because a `.git` file is a linked worktree of a repository elsewhere;
- it has no initialized submodules (`.git/modules`) and no gitlink in its index (`git ls-files -s`): both are repositories of their own whose unpushed work the other checks cannot see — a nested repository added with a plain `git add` keeps its own `<dir>/.git`, which the submodule probe misses and `git rev-list` does not recurse into, so any gitlink keeps the checkout ([#29118](https://github.com/hivecommons/hive/pull/29118) review);
- its tree is clean, it has no ignored file (`git status --porcelain --ignored --untracked-files=all` is empty — an ignored file is invisible to the clean-tree read and is on no remote; the read forces `--untracked-files=all` because `git status` otherwise honors a `status.showUntrackedFiles=no` set in the checkout's own config or inherited from the operator's `~/.gitconfig`, which would hide the ignored listing, [#29118](https://github.com/hivecommons/hive/pull/29118) review), no file hidden by the index itself (a skip-worktree or assume-unchanged mark makes a tracked file's edits invisible to both status reads and to the leftovers stash, so a checkout using either keeps its edits) and no stash — the stash is where the sweep above puts uncommitted work, and a stash is by definition work nobody pushed;
- no commit on any local ref is missing from every remote-tracking ref (`git rev-list --all --not --remotes` is empty), so a repository with no remotes at all never qualifies — the claim covers ref-reachable work: a commit no ref reaches any more (orphaned by a `reset --hard` or an amend, held only by the reflog) is git's own gc's to prune, not work this rule can lose;
- it has no linked worktree, whose tree the status read cannot see;
- and it is not the leaving task's checkout, nor the current task's, nor a parked task's, nor a live parallel fix session's, nor a fix preempting the primary's (that fix runs in the primary's own pane, and the sweep an earlier exit started can still be reading when the preempt begins) — the persistent checkout the next task on the same repo is told to reuse survives its own task's exit, a fix child that is still running works one of these shared checkouts, and hidden top-level entries (parked-task slots, fix worktrees) are never entered. In a task pod the keep set is the leaving task's checkout plus whatever run the pod claimed while the sweep was reading — both keyed on the repository the task works, which the relay carries in the bundle as `work_repo` (a [#28829](https://github.com/hivecommons/hive/issues/28829) fix-repo task's fix repository, not the issue's: the prompt's every work instruction names that one, so the pre-task clone, the leftovers stash and the keep set follow it) — so the claimed run's checkout is kept from the claim itself, and it is spared even when the runner's own clone failed and the task's prompt-driven fallback clone built the directory mid-run; parallel fixes and parked tasks do not exist there.

Anything else stays, and so does a checkout whose `git` fails (a held index lock, a broken repository): the retirement is best-effort and fail-closed, like the leftover sweep. What it removes is byte-for-byte re-creatable from the remotes, so a later task on the repo pays a re-clone and nothing else. A leftover that cannot be deleted (a read-only tree the agent left behind) is logged and never fails a task exit.

## Contributor repository scope

The generated `contributor.env` may narrow each Hive subscription with
`HIVE_REPO_SCOPE`. Its comma-separated entries align with `HIVE_HUB` and the
registration tokens. An absent key or `*` entry preserves legacy unrestricted
behavior. Otherwise an entry contains semicolon-separated canonical repository
IDs (`<forge>/<host>/<owner>/<name>`, lower case); an empty entry selects nothing.
`HIVE_REPO_SCOPE_VERSION` is the projection's nonnegative monotonic integer.
For example, `HIVE_REPO_SCOPE=*,github/github.com/org/a;github/github.com/org/b`
leaves the first Hive unrestricted and selects two repositories on the second.
A blank `HIVE_REPO_SCOPE=` for one Hive selects no repositories.

A scoped subscription requires `repo_scope_v1` in `auth_ok.server_capabilities`.
The relay sends `repo_scope` with `scope_version`, `mode: "selected"`, and
`repositories`, and withholds every `ready` until a matching
`repo_scope_ack` has `accepted: true`. Subsequent `ready` frames carry that
version. A legacy Hive without the capability is marked `unsupported`, logged
once, and skipped by Commons rotation. Scope status is recorded per contributor
in `hubs-seen.json` and displayed by `hivectl hives list`; legacy timestamp
entries remain readable by the updated CLI. Update the CLI with the relay when
using scoped profiles, since older CLIs only understand timestamp entries.

`SIGUSR1` reloads the saved projection synchronously and renegotiates changed
scopes. Moving back to legacy scope on an existing connection sends `mode: "all"`
and waits for its acknowledgement. Invalid projections withhold all new work.
An already executing task retains its original Hive lease and credentials.
Every new assignment, including a `fix-pr` interrupt, is checked against that
Hive's latest local selection before credentials, CLI execution or local quota
allowances can change. Scoped assignments need recognizable forge, host and
repository identity (explicit `forge`/`host` fields, or the existing GitHub task
URL); unknown or unselected identities are declined with
`reason: "out_of_contributor_scope"`. The scope-capable hub releases that lease
and rolls back its assignment allowance without recording a task failure.

Empty or disabled selections everywhere log
`no repositories selected on any hive — idle`. No strategy falls back to the
default Hive or to all repositories. Contributor scope only narrows work;
operator admission, task credentials, trust rules and quotas still apply.

## Multi-hub subscription

A single relay can subscribe to multiple hives. Register with each hive first, then provide matching comma-separated lists:

```bash
export HIVE_HUB='wss://hive-a.example.com/contribute,wss://hive-b.example.com/contribute'
export HIVE_REGISTRATION_TOKEN='token-from-hive-a,token-from-hive-b'
just contribute-hive
```

The lists are positional: the first token belongs to the first hub, the second token belongs to the second hub, and so on. If the counts differ, the relay refuses to start rather than sending a token to the wrong hub.

The relay keeps a WebSocket and heartbeat for each subscribed hub, but shares one CLI/tmux session and works on only one task at a time. It rotates to another hub when the active hub has no assignable work. A task that is blocked on human action stays with its owning hub; the relay does not mix task state across hubs.

Only the hub the relay is polling may hand it ordinary work; an assignment from any other hub is refused with `Hub is not the active polling slot`. A `fix-pr` task is the exception. It is rework on one of your own PRs, pushed by the hive that owns the PR, so the relay takes it from any subscribed hub, makes that hub its active one, and tells the other hives it is busy elsewhere (`busy_elsewhere_v1`). This also covers a fix the relay accepted and deferred behind a headless task: it starts when that task ends, wherever the polling slot is (projectbluefin/utah-packages#972). A hub that gets `Hub is not the active polling slot` for a fix from an older relay puts the fix back in the queue without counting a failed attempt, so such refusals never hand the PR to adoption.

### Named profiles instead of hand-edited lists (`hivectl hives`)

Positional lists have no names, and one hand-edit that drops a field transposes every hub/token pair after it. `hivectl hives` ([#8097](https://github.com/hivecommons/hive/issues/8097)) saves the same set as named profiles in `~/.config/hive/profiles.yml` (mode 0600) and **generates** `contributor.env` from them, so the lists are aligned by construction and the relay keeps reading exactly the variables documented above:

```bash
hivectl hives list                                        # which hives, and which one is active
hivectl hives add hive-b --hub wss://hive-b.example.com/contribute
hivectl hives reissue hive-b                              # rotate hive-b's contributor token
hivectl hives use hive-b                                  # make it the hub the relay starts on
hivectl hives rename hive-b staging
hivectl hives remove staging                              # asks you to type the name
```

The active profile is written first in each list, which is the hub the relay solicits from when it starts. When a relay is **already running**, `hivectl hives use <name>` writes the projection and signals that relay to reload it, so the next solicitation goes to the new active hive without a restart. Work already in flight stays with the hub that assigned it and completes there.

The relay writes three non-secret control files beside the profiles (plus the activity history below): `contributor-relay.pid`, so `hivectl hives use` can signal the native process or recorded docker/podman container; `hubs-seen.json`, so `hivectl hives list` can show when each hub last authenticated or heartbeated successfully without probing every hub; and `relay-status.json`, an owner-only (`0600`) atomic snapshot of adopted scope, subscription readiness, and current work. `HIVE_RELAY_STATUS_FILE` overrides its path.

The status file's `pid`, `started_at`, and per-start `session` match the PID record. `adopted_scope_version` and `adopted_at` change only after the relay successfully reads `contributor.env` on reload. Each `subscriptions` entry identifies its Hive by canonical HTTP origin and records `readiness` (`connected`, `scope-pending`, `scope-unsupported`, `quota-held`, `disabled`, or `discovery-unavailable`), `acknowledged_scope_version`, and `observed_at`. `current_task` has the Hive, canonical repository, issue and task identifiers, start time, and a `draining` flag when its target leaves the adopted scope; the existing lease can finish, but that target receives no new lease. `idle_reason` distinguishes an all-disabled set from a set with no selected repositories. `cli_reason` is a short string while the CLI is not ready for a known cause (for example `Claude exited at the permissions prompt; relaunching (1/3)`) and `null` otherwise, and `queue_state` is the contributor-facing queue state described under *What happens on a task*; both are additive and consumers that do not know them ignore them.

`hivectl` treats a missing, malformed, dead-process, or mismatched-session status as unknown. A saved generation remains pending until its subscription acknowledges at least that version. The snapshot contains no prompt, task payload, token, credential, or log text.

#### `profiles.yml` schema policy

Several tools can save `profiles.yml` in turn: the CLI, the terminal UI and a desktop client may each drive a different hivectl release. The file's `version` key and these rules keep an older one from erasing what a newer one wrote ([#24540](https://github.com/hivecommons/hive/issues/24540)):

1. **Additive changes keep the version.** A new optional field whose absence means the old behaviour (as `relays`, `selection` and `audit_level` were) does not change `version`.
2. **Writers preserve unknown keys.** Every hivectl save keeps keys it does not recognise: at the top level, in each profile, relay, repository `selection`, tracked hub and preset. Their values are written back unchanged, including scalar quoting, so `'007'` stays a string. Unknown keys move after the known keys of their mapping. No `hivectl` listing prints them, and `Profile.Redacted` drops them, since a newer release may have added a secret.
3. **Everything else bumps the version**: a renamed or removed field, a changed meaning, or a field whose absence an older reader would misread. A hivectl that finds a higher `version` than it understands refuses to load the file and asks you to upgrade instead of rewriting it.

A client can check that the hivectl it drives follows rule 2 before sharing the file with another release: `hivectl capabilities -o json` lists `profiles.preserve_unknown` among its `features` and reports the profiles schema version as `schemas["hive.profiles"]`. A hivectl without that feature drops unknown keys on save.

### Concurrent isolated relays

**v6 only.** Use this when one machine should work for two Hives at the same
time, or for the SAME Hive with several models or efforts at once, each with a
different backend, model or effort. A multi-hub subscription shares one worker
and runs tasks serially; a named instance starts a separate relay for **one
saved profile**. The existing unnamed relay and multi-hub workflow remain
available.

Two instances of ONE Hive are two sessions of the same contributor identity: the
hub already accepts several relays from one contributor (25 lanes on one
contributor is an observed, supported shape), keyed per session, so no second
GitHub account is needed. The account's trust-tier concurrency limits still
apply across all of them, and they all share your provider quota.

#### Several instances of one Hive (same contributor, different model or effort)

Create a second profile that targets the same hub. `hivectl hives add` accepts
the same `--hub` again under a new name, and each profile records its own
`backend`, `model` and `effort`, which the instance launcher projects as
`AGENT_BACKEND`, `AGENT_MODEL` and `AGENT_REASONING_EFFORT`:

```bash
just contribute-hives add opus --hub wss://hive.example/contribute --backend claude --model opus --effort high
just contribute-hives add sonnet --hub wss://hive.example/contribute --backend claude --model sonnet --effort medium
just contribute-hive-instance opus
just contribute-hive-instance sonnet
```

`hivectl hives session <name> --label <label>` copies an existing profile under a
new name and stores the `HIVE_SESSION` label; `--backend`, `--model` and
`--effort` override the copied values. Two profiles on one Hive are no longer
reported as ambiguous by `hivectl hives hub` discovery, adoption review or
refresh: those read the active (else first-by-name) instance, and an explicit
`--hive` still targets one profile where a command needs an identity.

#### One record per instance

Each instance owns its local state record, so starting a second one never trips
over the first:

- The PID record is `contributor-relay.pid` for the default instance and
  `contributor-relay.<instance>.pid` for a named one, under the contributor
  config dir (or the instance's own dir). `hivectl` reads the default record plus
  every per-instance record.
- The local start guard keys on that record, not on "any relay is running": a
  second relay for a DIFFERENT instance starts freely, while a second process on
  the SAME record is refused (`A local relay is already running on this instance
  record ...`). The relay repeats the check atomically at startup (`O_EXCL` on
  the record), so two processes can never overwrite each other's only record
  (hivecommons/hive#14833).
- `just contribute-stop` with no name stops every recorded instance in the
  config dir; `just contribute-stop <instance>` stops that instance's sessions.
- Capacity stays explicit: one config dir runs at most
  `HIVE_LOCAL_RELAY_MAX_INSTANCES` live isolated relays (default 32), and the
  guard refuses loudly past it.
- Only the PID record is keyed per instance. The remaining local state —
  `relay-status.json`, `hubs-seen.json`, the relay activity history and the
  GitHub token cache — stays per config dir, so two instances started inside
  ONE config dir (setting `HIVE_CONTRIBUTOR_INSTANCE` by hand rather than
  through `just contribute-hive-instance`) overwrite each other's status
  snapshot: the last writer's `relay-status.json` wins, and `hivectl` pairs it
  with whichever PID record matches its PID, so the other instance's
  acknowledgement reads as `unknown`. Run each instance from its own config
  dir — which the named-instance recipes above already do — when per-instance
  status matters.

#### Prepare your checkout and profiles

Use a `v6` checkout and a matching v6 `hivectl`. For a new checkout:

```bash
git clone --branch v6 https://github.com/hivecommons/hive.git hive-v6
cd hive-v6
```

Run all `just` commands from that checkout's root. Complete the
[basic setup](#basic-setup) there if you have not already registered and created
`~/.config/hive/gh-auth.env`. Authenticate each backend you intend to use;
adding a profile registers with a Hive but does not log in to your AI provider.
The `just contribute-hives` wrapper resolves `hivectl` through the usual
[bootstrap](hivectl.md#getting-the-binary). Do not point `HIVECTL` at an older v5 binary
or override the contributor image with a v5 image for this feature.

First inspect existing names:

```bash
just contribute-hives list
```

Reuse a saved profile if the Hive is already registered. Only add profiles that
are missing. The hosts below are placeholders: replace them with addresses
from each Hive's `/contribute` page, and select models your provider and the
Hive accept.

```bash
just contribute-hives add bluefin --hub wss://bluefin.example/contribute --backend claude --model opus
just contribute-hives add hive --hub wss://hive.example/contribute --backend copilot --model claude-sonnet-4-6
```

For an existing profile, set its `backend` and `model` fields in the source
`~/.config/hive/profiles.yml`, preserving its name, hub, token, contributor ID,
and repository selection. Do not remove and re-register it just to choose a
model. Stop that named instance before editing or regenerating its config.

#### Start one instance per terminal

In terminal 1:

```bash
just contribute-hive-instance bluefin
```

In terminal 2:

```bash
just contribute-hive-instance hive
```

Each launcher stays in the foreground, showing its relay output. Run only one
relay per profile name, and stop it before launching that name again.

The full syntax is `just contribute-hive-instance <profile> [backend] [mode]`.
Omitting the backend uses the profile's backend; an explicit backend overrides
that choice, **not the saved model**. Choose a compatible backend/model pair.
If the profile has no model, the normal launcher environment/backend defaults
apply. Mode defaults to `docker` (Docker or Podman); `local` and `krun` retain
their usual prerequisites. To keep the saved backend while selecting local
execution with a separate workspace:

```bash
HIVE_WORKSPACE_DIR="$HOME/workspace/bluefin" just contribute-hive-instance bluefin "" local
```

#### Run several copies of one relay

To run the same tool and model more than once, save one relay and give a number:

    just contribute-relays bluefin 3    # keep 3 copies running
    just contribute-relays bluefin 1    # scale down to 1
    just contribute-relays bluefin 0    # stop them all
    just contribute-logs bluefin        # follow the logs of all copies as one stream
    just contribute-list                # list every running relay and what it is doing

Each copy is a separate container with its own hive session, so one that dies
does not stop the others. The copies are named `bluefin`, `bluefin.2` and
`bluefin.3`, and every command that takes an instance name takes those names.
They run in the background and use the saved settings of `bluefin` when they
start. Scaling down stops idle copies first and lets a busy one finish its task;
run the command again later to stop that one. `just contribute-stop bluefin`
stops only the first copy and names the others that still run. Without a checkout, use
`hivectl relay start bluefin --count 3`.

All copies share your trust-tier limit and your provider quota: copies above the
limit connect and wait for a free slot.

Each copy may use up to 4 GiB of memory, so three copies can need 12 GiB. If your
tasks need more, set the limit on the command:

    HIVE_CONTAINER_MEMORY=7g just contribute-relays bluefin 3

Without a checkout, use `hivectl relay start bluefin --count 3 --memory 7g`.

On Linux, the command starts only as many copies as fit in the free memory at
that limit, and says so when some do not fit. Set the variable every time you
change the number: copies that already run keep the limit they started with, and
new ones use the current value.

#### Watch, stop, and update one instance

Use another terminal for management. These examples target only `bluefin`:

| Task | Command |
| --- | --- |
| Watch the CLI session and relay log | `just contribute-watch bluefin` |
| Query its configured Hive and contributor profile | `just contribute-status bluefin` |
| Read retained task activity | `just contribute-hive-instance-command bluefin activity` |
| Read recent audit events | `just contribute-hive-instance-command bluefin audit --since 24h` |
| Stop its container or local relay | `just contribute-stop bluefin` |

Quitting the viewer does not stop the relay. Stop can interrupt current work;
wait for it to finish first if you want to avoid that. Instance names are
case-insensitive, like profile names: `<profile>` here is the lowercased
profile name, so `Acme` and `acme` address the same instance. Container
instances are named `hive-contributor-<profile>`, and local instances use tmux
session `hive-<profile>` with `_` encoded as `_5f` and `.` as `_2e` to avoid
tmux target separators and name collisions. Hive addresses that session by its
exact name, so stopping `acme` never reaches `hive-acme-2`. Use the profile
name, in any case, in management commands. The names `.` and `..` cannot be
used for instances; rename those source profiles first.

**Always include the profile name when stopping one instance.** The legacy
`just contribute-stop` without a name stops all contributor containers,
including named ones, and every recorded local relay (default and per-instance).
It is not a scoped stop.
Unnamed watch/status commands inspect the default config, not every instance.

To change an instance's model, backend, effort, credentials, or repository selection:
stop that instance, update its source profile in `~/.config/hive/profiles.yml`
(using the normal `hives` commands for supported profile operations), then run
`just contribute-hive-instance <profile>` again. The launcher refreshes its
private projection, provider configuration, and GitHub auth copy. Other
instances keep running.
Stop an old profile name before renaming or removing it.

Changing the active profile with ordinary `hivectl hives use` affects the
default relay's projection, not the running named instances. Source-profile
changes are not automatically synchronized into them. Do not edit an
instance's generated `contributor.env` to save a model choice: the next
instance launch replaces it. Changes made through
`contribute-hive-instance-command` affect the instance copy, not its source,
and are likewise replaced on its next launch.

#### Several relays on one Hive

A profile can carry named **relays**, each with its own backend, model and
reasoning effort, to run (or compare) several models against one Hive. A relay
reuses its Hive's registration token and repository selection, so adding one
never registers again. Its name is an instance name: unique across all profiles
and relays, case-insensitively, using letters, digits, `-`, `_` and `.`.

From the Hives overlay (`just contribute-tui`), select a Hive and press `n`.
The form takes a name, a backend, a model (optional for `bob`, which picks its
own) and an optional effort (`none|minimal|low|medium|high|xhigh|max|ultra`).
It accepts only backends
this machine has passed `just contribute-check <backend>` for, including the
one `contribute-setup` configured. Before saving, it asks the Hive's
`/api/contribute/check` whether its model allow-list
(`hub.contribute_allow_models`) and effort floor
(`hub.contribute_min_reasoning_effort`) admit the choice, and shows the
accepted models and floor when they do not. On a relay line, `o` starts a
stopped relay (`just contribute-hive-instance <relay>` in the background, its
output in the instance's `relay-launch.log`) or stops a running one
(`just contribute-stop <relay>`), `w` opens its watch view, `m` edits its
backend, model and effort, and `d` removes it after you type its name. Edit and
remove are refused while the relay runs. Removing a relay deletes the
credential copies in its instance directory and keeps its logs.

From a shell:

```bash
hivectl hives add acme --relay acme-opus --backend claude --model claude-opus-4-6 --effort high
just contribute-hive-instance acme-opus
hivectl hives remove acme-opus
```

Each relay projects its own `AGENT_BACKEND`, `AGENT_MODEL` and
`AGENT_REASONING_EFFORT` into `instances/<relay>/contributor.env`, and uses its
name as `HIVE_SESSION`, so two relays under one account hold separate task
slots on the Hive. `contribute-hive-instance` gives these projected values
precedence over an `AGENT_MODEL` or `AGENT_REASONING_EFFORT` exported in your
shell, for profiles and relays alike. A `bob` relay with no saved model ignores
an exported `AGENT_MODEL` too, because Bob picks its own. Two relays on one
Hive pull from the same queue; the Hive schedules them as it schedules any two relays.

#### Files, limits, and troubleshooting

The source profiles stay in `~/.config/hive/profiles.yml`. Each instance gets
`~/.config/hive/instances/<profile>/` (lowercased) containing its one-profile `profiles.yml`,
generated `contributor.env`, and a copy of `gh-auth.env`. The projection also
carries the base `HIVE_LITELLM_ENDPOINT` and, when present, `claude-config.json`
saved by setup. Restarting refreshes these settings and removes stale copies
if they have been removed from the base config. Other profiles' Hive tokens
and unrelated environment keys are not projected. Its PID, status, activity,
audit, MCP, task, and task-token files use instance-specific paths. The directory is private
(`0700`), and the credential files are `0600`; they are not encrypted.
Stopping an instance keeps its config and retained history. Never paste these
credential files into an issue or attach them to a support request.

Instance isolation is not a new filesystem sandbox or a separate provider
account. Local backends still share the host user, provider configuration, and
default workspace. Prefer containers for separate working files; if using
local mode, choose a distinct `HIVE_WORKSPACE_DIR` for each instance. Account
quotas still apply across all your relays.

**Rootless Docker limitation:** its existing credential-staging path also
stages the instance directory. Relay state is written to that temporary copy,
not the host instance directory, and is removed when the launcher cleans up.
Host watch/activity controls can therefore show unavailable state. For
persistent host-visible instance state with a rootless runtime, use
`HIVE_CONTAINER_RUNTIME=podman just contribute-hive-instance <profile>`.
Scoped container stop still uses the stable container name.

| Symptom | What to check |
| --- | --- |
| `unknown command "instance"` or missing recipe | Use the v6 checkout and matching `hivectl`; check any `HIVECTL` override. |
| `Not set up yet` | Complete `just contribute-setup <backend>` in the v6 checkout; the launcher needs the base `gh-auth.env`. |
| Unknown profile | Run `just contribute-hives list` and use the exact saved name. Add only a missing registration. |
| Wrong model after a change | Update the source profile's `model`, then stop/restart that instance. A backend argument does not replace the model. |
| Viewer finds no relay or activity is unavailable | Check that the named instance is running, use the same profile name, and check the rootless-Docker limitation above. No retained attempts can also mean activity is unavailable. |

### Local activity history (`hivectl hives activity`)

The relay also keeps `relay-activity.jsonl` beside the profiles ([#13293](https://github.com/hivecommons/hive/issues/13293)): one JSON line per **terminal** task attempt, so `hivectl hives activity` can show what this machine has done. Override the path with `HIVE_RELAY_ACTIVITY_FILE`.

- **Outcomes.** `success` (the relay reported `task_complete`), `failure` (`task_failed` after the task started), `cancelled` (the hive revoked the task) and `scope-refused` (an offer outside your repository selection). Only `success` counts as completed, and it means the local task finished — not that a PR was approved or merged. Assignments rejected before work began (busy, disabled, quota or login hold) are not recorded.
- **No double counting.** Each record is keyed by the subscription (hive URL plus contributor ID) and the hive's task ID and task generation; a replayed completion or a reconnect never adds a second record. Renaming a profile does not orphan history because records are keyed by hive URL, not profile name. `hivectl hives activity` rolls up by canonical repository, so a repository shared by several hives is one row.
- **What is recorded.** Hive URL, contributor ID, canonical repository, issue number, task kind, task ID and generation, outcome, `started_at`/`ended_at`, and the executing backend and model (plus the leveled rows described [below](#local-audit-levels-hivectl-hives-audit)). Token or compute figures are not recorded because the relay has no measured value for them. Prompts, task payloads, titles, summaries, pane or log text, GitHub tokens, MCP config and registration tokens are **never** written.
- **Retention.** The file is mode 0600 in a 0700 directory, rewritten atomically, and pruned on every append to the newest `HIVE_RELAY_ACTIVITY_MAX_ENTRIES` (default 1000) terminal records whose `ended_at` is within `HIVE_RELAY_ACTIVITY_RETENTION_DAYS` (default 90). Counts are therefore retained history, not lifetime totals. A missing file is shown as `unavailable (retention: …)`, not as zero activity; unreadable lines are skipped.
- **Clearing.** `hivectl hives activity --clear` deletes the file. It does not touch `profiles.yml`, consent or repository selection. Nothing in it is uploaded or shared with any hive.

### Local audit levels (`hivectl hives audit`)

The same file also carries a **leveled local audit stream** ([#13456](https://github.com/hivecommons/hive/issues/13456), design [#13441](https://github.com/hivecommons/hive/issues/13441) §3) so you can answer "what did my machine do for this task, and why?" without screen-scraping the pane. It is capture only: nothing is uploaded, attested or shared with any hive. The terminal-outcome rows above keep their shape, so `hivectl hives activity` counts are unchanged; the new rows carry `event`, `level` and `ts` and are ignored by `activity`.

Each level includes everything below it. Set it per hive with `hivectl hives set <name> --audit-level <level>`, which projects `HIVE_RELAY_AUDIT_LEVEL` into `contributor.env` as a comma list aligned with `HIVE_HUB`; a single value applies to every hive. A running relay picks the change up on its next reload and applies it from the next task — a task keeps the level it started with.

| Level | Adds |
| --- | --- |
| `off` | Nothing beyond the terminal-outcome rows. |
| `lifecycle` (default) | One row per lifecycle event: `assigned` (with backend), `declined`, `token_received`, `token_renewed` (with a `token_gen` counter, never the token), `mcp_configured`, `pr_opened` (URL), `blocked_on_human`, `stash_leftover` (stash message and path count) and `revoked` (redacted reason). |
| `commands` | One `command` row per GitHub-touching `gh` command and `git push`: `op`, redacted `cmd`, `cwd` relative to the checkout, `exit`, `duration_ms`, `pid`, `remote`/`refspec` for pushes and `capture: "shim"`. |
| `reasoning` | Also `git fetch`/`clone`/`ls-remote`/`pull`, and binds each command row to the nearest preceding assistant turn of the CLI transcript: `reason` (one turn, at most 2 KiB, cut with ` …[truncated]`), `reason_source` (`transcript`, `tool_description`, `hook` or `unavailable`) and `tool_call_id` when the transcript has one. |

- **How commands are captured.** At `commands` and above the relay writes small `gh` and `git` wrappers to `$HIVE_RELAY_AUDIT_DIR/bin` (default `~/.config/hive/relay-audit/bin`, mode 0700) and prepends that directory to `PATH` **only** in the environment it builds for the CLI it launches (the tmux pane command or the headless child) — never in a shell rc file or the image. The wrapper runs the real binary with the same arguments, stdin, stdout and exit status, appends one row to a 0600 spool and never blocks or rewrites a command; the relay folds the spool into `relay-activity.jsonl` while the task runs and when it ends. The entrypoint's first interactive launch predates the relay, so the `assigned` row says `capture: "shim"` or `capture: "none"` and an absence of command rows is never ambiguous.
- **Redaction.** Every free-text field is redacted before the row is built, at every level: `--token` values, `Authorization:` headers, `GH_TOKEN=`/`GITHUB_TOKEN=` assignments, `x-access-token:` and other credentialed URLs, `gh secret set --body` values and the relay's secret patterns become `[redacted]`. Prompts, task payloads, pane text, tokens, MCP config and registration tokens are never written at any level.
- **Caps.** Each row class is pruned separately so a chatty task cannot evict lifecycle history: terminal rows keep `HIVE_RELAY_ACTIVITY_MAX_ENTRIES` (default 1000), lifecycle rows `HIVE_RELAY_AUDIT_LIFECYCLE_MAX_ENTRIES` (default 10000) and command rows at most `HIVE_RELAY_AUDIT_COMMANDS_MAX_BYTES` (default 4 MiB), all within `HIVE_RELAY_ACTIVITY_RETENTION_DAYS`.
- **Reading and clearing.** `hivectl hives audit [--since 24h|7d|<RFC 3339>] [--task <id>] [--level <level>] [--json]` prints the stream in file order; `--task` gives the per-task story (lifecycle, then each command with its exit and reason). `hivectl hives audit --clear --level reasoning` removes only the `reason`/`reason_source` column and keeps every row; `hivectl hives activity --clear` still deletes the whole file.

- **Cost.** A terminal row also carries the `model` and the per-role token counts (`usage`) from the task's closing frame; never a price. `hivectl hives audit` prices them when it reads the row, with the same list-price table the hub uses, so each terminal row shows `cost_usd` with `cost_status` `priced` (exact model price) or `estimated` (a coarse tier price for a model the table lacks) and `cost_price_source`; or `cost_status: "unknown"` with `cost_reason`: `no_usage` (the backend has no usage reader, or reported no counts), `no_model`, `model_unpriced` or `multi_role_usage` (prewalk or advisor tokens, which may run another model the row does not name). These are list prices, not billed amounts: subscription plans and local models differ ([#24846](https://github.com/hivecommons/hive/issues/24846) H18).
- **What is waiting on you.** `hivectl hives waiting [<name>] [-o json]` asks each saved hive (or just `<name>`) for the questions and review requests waiting on you, via `GET /api/v1/contributor/me/waiting` with that hive's registration token, and prints one list per hive: the stable wait `id`, `kind` (`question` or `review`), repository, number, link and `started_at`. JSON is `{"schema": "hive.waiting/v1", "hives": [{name, hub, status, items}]}`. A hub without the endpoint has `status: "unsupported"`, which is not an error when several hives are queried; naming a single unsupported hive exits non-zero. `hivectl capabilities` advertises `hives.waiting` ([#25003](https://github.com/hivecommons/hive/issues/25003), [#24846](https://github.com/hivecommons/hive/issues/24846) H17).

The first `hivectl hives` command on a machine that still has a positional `contributor.env` migrates it in place — entries named after their hub host, the first hub still active — and leaves `contributor.env` untouched until a later command actually changes your hives. A legacy file whose three lists disagree in length is refused rather than guessed at.

### Sharing console diagnostics with a hive (`HIVE_CONSOLE_DIAGNOSTICS`)

The launcher's and relay's console messages can be sent, sanitized, to a hive you choose, so its operators can read them through the admin MCP and the dashboard. It is off by default, set per hive with `HIVE_CONSOLE_DIAGNOSTICS` in `contributor.env`, and separate from the audit levels above. See [Contributor console diagnostics](contributor-console-diagnostics.md) for what is captured, the redaction limits, which hive sees what, retention and the offline limitation.

### Watching a running contributor

Run `just contribute-watch` from this checkout (or `hivectl tui --watch`) in
another terminal. Unlike `just contribute-tui`, which configures **where** your
contributor works, this is a viewer for **what it is doing**. It needs no dashboard
API credentials and discovers the running relay from `contributor-relay.pid`.
It never launches a contributor. Restart an older relay to publish its session
and log location; old records show an explicit unknown-session message.

The upper pane mirrors the agent with `tmux capture-pane` once a second; it is
not a tmux client and does not defer automatic retry recovery. The lower pane
follows the relay log. In local mode this is a private `0600` live-tail buffer
capped at 10 MiB with one previous file and reset each launch:
`~/.config/hive/contributor-relay.log` for the default instance,
`contributor-relay.<instance>.log` for a named one (the same per-instance
shape as the pid record), and whatever a launcher's explicit
`HIVE_RELAY_LOG_FILE` names when it runs several relays. Output still appears
in the launch terminal. Container
mode follows the recorded Docker or Podman runtime's logs instead. Headless
contributors explicitly show that no session is available.

krun (`just contribute-hive … krun`) refuses `exec`, so the viewer never runs
`tmux` or `exec` inside it. An interactive krun contributor (PID record
`mode: "krun"`) shows "console only" in the session pane and says explicitly
that there is no relay log today (no `logs -f` is started); `a` runs
`podman attach <container>`, and `Ctrl-P Ctrl-Q` detaches (`Ctrl-C`/`Ctrl-D` go
to the session). A headless krun contributor is recorded as `headless` (with
`isolation_class: "microvm-krun"`, so Stop still removes it like `contribute-stop`)
and its log pane follows `podman logs -f`.

Keys: `a` suspends the viewer for interactive attach; detach with `Ctrl-B D`
(`Ctrl-P Ctrl-Q` for krun) to return. While attached, the relay intentionally defers automatic retries.
`c` opens the six existing quota actions (including status); results can be
scrolled with arrows and dismissed with `esc`. Quota actions reuse
`just contribute-quota`, including its `contributor.env` environment, so run
from the Hive checkout. `s` asks for confirmation before stopping the recorded
contributor exactly as `just contribute-stop` does: a container is stopped with
its recorded runtime; a krun container is also removed and its PID record
dropped. `contribute-stop` leaves a local relay running (#13357), so after
confirmation Stop sends no signal and reports `Not running.` with a hint to
press `Ctrl-C` in the launch terminal. `tab`/`f` gives the log
more space; `?` shows help. `q`/`Ctrl-C` quits **only the viewer**; it never
stops or removes the contributor. The original `contribute-hive` terminal
retains its existing stop-and-cleanup-on-exit behavior.

`--watch` and `--hives` are mutually exclusive. Profile/placement controls stay
in `just contribute-tui`; there are no configuration controls in the watch view.

### Hives configuration screen

The profile list is available in the terminal UI: `just contribute-tui` (or `hivectl tui --hives` directly) opens the [Hives overlay](hivectl.md#hives-switching-the-hive-you-contribute-to) — the same rows in the same order, with `enter` to switch and `a`/`d`/`r` to add, remove and rename. It calls the same functions the commands above do, so either surface leaves `profiles.yml` and the generated `contributor.env` in the same state.

From a fresh checkout, `just contribute-tui`, `just contribute-watch` and `just contribute-hives` share `bin/hivectl-bootstrap.sh`: they first honor `HIVECTL`, then `./bin/hivectl`, user/system installs, and `PATH`; when none is present, they extract `hivectl` from the Hive image into `./bin/hivectl`. The checkout records the image digest beside the binary and refreshes when the digest changes, refusing to run an unverifiable stale copy if Podman cannot inspect or pull the image.

See [hivectl.md](hivectl.md#hives--named-profiles-for-the-hives-you-contribute-to) for the full command reference, including adding a hive whose token you already hold (`--token-stdin`) and reissuing a contributor token through the profile store (`hivectl hives reissue <name> --hub <url>`).

### Onboarding a whole hub's Hives (`hivectl hives hub`)

A hub that publishes a federation registry can be tracked as a discovery collection, so you do not run `hives add` once per Hive. Tracking stores only the hub's name and URL in `profiles.yml` — never a credential — and each Hive is still registered through the same per-Hive registration and identity flow as `hives add`:

```bash
hivectl hives hub add commons --url https://hub.example             # track it, store no credential
hivectl hives hub show commons                                      # read-only: which Hives it advertises
hivectl hives hub adopt commons                                     # review the list, confirm, enroll missing Hives
hivectl hives hub follow commons --mode current-and-future-repos    # policy for Hives it advertises later
hivectl hives hub refresh commons                                   # apply the policy: additions and removals, shown separately
```

`adopt` prompts before any registration (`--yes` skips the prompt for scripted setups). `follow` only records the hub's `follow` policy (`off`, `current`, `current-and-future-repos`); it is applied by `refresh`, not by a background poller. `refresh` enrolls newly advertised Hives within that policy, lists Hives the hub no longer advertises as `no longer advertised`, and never removes a profile for you. See [hivectl.md](hivectl.md#hives--named-profiles-for-the-hives-you-contribute-to) for the `hubs:` schema and the exact confirmation rules.

## Moving the relay to another machine

Nothing binds a contributor identity to a machine. Authentication is a plain token-hash lookup — no device binding, no IP pinning, no session affinity — so the same `contributor.env` authenticates from anywhere. Only one relay should run at a time per identity, but *which* machine it runs on is yours to choose: a desktop today, a VM or a sandbox tomorrow, and back again.

What you cannot do is re-run `contribute-setup` on the new machine. `POST /api/contribute/register` is unauthenticated and identifies you by a self-asserted GitHub username, so it will never hand back an existing contributor's token — otherwise POSTing someone else's username would be an account takeover. It answers "already registered" and stops. That is correct; the two supported ways round it are below.

### Option 1 — export/import one named profile (keeps the old machine working)

Export the named hive profile on the old machine and import it on the new one:

```bash
hivectl hives export acme --out acme.hive-profile
# copy acme.hive-profile by your normal file-transfer path
hivectl hives import acme.hive-profile --name acme-laptop
```

The bundle is passphrase-encrypted and contains one profile: hub URL, contributor id, optional session label and the registration token. The token is never printed in any `hivectl` output. You still need the backend and GitHub credentials on the new machine (`gh auth login`, backend CLI login, or your usual dotfile/bootstrap path); the profile bundle replaces hand-copying `contributor.env`.

**Export/import is the only way to *reuse* a registration token without copying raw files.** The hive stores only a SHA-256 hash of the token and clears the plaintext after the first read, so no endpoint can print it again — not the dashboard, not the API, not the hive administrator.

Use this when you want to switch back and forth, or to try the VM before committing to it. The cost is that the credential now exists in two places: remove the imported profile or the old profile once you no longer want both machines able to connect as the same contributor id.

### Option 2 — reissue the credential

If this machine uses named profiles (`~/.config/hive/profiles.yml` exists),
reissue through `hivectl` so the profile store remains the source of truth:

```bash
hivectl hives reissue acme --hub wss://hive.example.com/contribute
# if acme already exists locally with its hub saved:
hivectl hives reissue acme
```

`hivectl hives reissue` calls `POST /api/contribute/reissue-token` with your
GitHub token from `gh auth token`, updates the registration token for the
contributor's local profiles on that hive in `profiles.yml`, and regenerates
`contributor.env`. If the hub says the GitHub account is not registered, run
`hivectl hives add <name> --hub <url>` instead.

The legacy `just contribute-move` path is for positional `contributor.env`
setups without profiles:

```bash
export HIVE_HUB=wss://hive.example.com/contribute
just contribute-move claude
```

`contribute-move` does everything `contribute-setup` does — backend preflight, `gh auth`, `gh-auth.env`, CLI config staging — except that instead of registering it calls `POST /api/contribute/reissue-token`, which authenticates with your GitHub token and therefore *can* prove you own the identity. It then writes `contributor.env` for you.

When `profiles.yml` exists, `contribute-move` aborts unless
`HIVE_FORCE_MOVE=1` is set. Forcing it is unsafe with profiles because it
rewrites `contributor.env` behind `profiles.yml`; the next `hivectl hives`
mutation regenerates `contributor.env` from `profiles.yml` and can restore the
old token.

**This rotates the credential.** Reissuing overwrites the stored hash, so a relay still running on the old machine stops authenticating the moment this succeeds. That is the point when you are moving off a machine you no longer want holding the token — but it means this is not the way to switch back and forth.

Three things it does that a hand-rolled rotation makes easy to get wrong:

- **It preserves every hub, in order.** For more than one hive, list them comma-separated and it reissues against each, writing the positional `HIVE_HUB` / `HIVE_REGISTRATION_TOKEN` / `CONTRIBUTOR_ID` lists aligned in the same order. Doing this by hand means rotating per hub and rebuilding three lists without transposing them; the relay refuses to start when the lengths disagree, and sends the wrong token to the wrong hive when the order is wrong.

  ```bash
  export HIVE_HUB='wss://hive-a.example.com/contribute,wss://hive-b.example.com/contribute'
  just contribute-move claude
  ```

  Re-run it later with `HIVE_HUB` unset and it reuses the hub list already in `contributor.env`.

- **A partial failure keeps what it got.** If the second hive is unreachable, the first one's rotation has already happened on that hive and its new token can never be reprinted — so every token it did receive is written, the failures are named, and the exit status is non-zero. Re-run to retry the rest.

- **It asks before sending your GitHub token.** It prints every host that will receive it and requires confirmation, and it refuses any non-loopback `http://` hub outright. (`contribute-setup` deliberately never sends your GitHub token, because it derives the hub URL from a public registry entry that a poisoned registry would control. `contribute-move` takes the URL from *you* and reissue-token authenticates by GitHub token by design — hence the prompt.) Set `HIVE_MOVE_ASSUME_YES=1` for scripted runs.

Keys `contribute-move` does not manage — `HIVE_LITELLM_ENDPOINT`, for instance — are carried across from the previous file rather than dropped, and the previous file is kept at `contributor.env.bak`.

### Adding another hive to an existing setup

That is not a move: run `contribute-setup` against the new hive with `HIVE_HUB` pointing at it. It appends to the hub, token, and id lists already in `contributor.env` rather than replacing them, so a working multi-hive setup survives. The previous file is kept at `contributor.env.bak`.

`hivectl hives add <name> --hub <url>` does the same append with a name attached, once the machine is already set up — it performs only the registration POST, not the `gh` login or the backend CLI preflight. See [Named profiles](#named-profiles-instead-of-hand-edited-lists-hivectl-hives).

## Acting as a spoke agent role

Set `HIVE_AGENT_ROLE` to request an agent role, or use the **Acting as** control in `/contribute` where available:

```bash
export HIVE_AGENT_ROLE=quality
just contribute-hive
```

`HIVE_AGENT_ROLE` works in container, krun and local mode, either exported in the shell or set in `contributor.env`.

Since [#26319](https://github.com/hivecommons/hive/issues/26319) every role named in `HIVE_AGENT_ROLE` runs on the ClanKeR path on a configured hub: the hive must list the role in `hub.clanker_agent_roles` and your login must hold a grant for that same role in `hub.clanker_agent_grants`, whatever the role is; without the grant the hive refuses the connection with a reason naming the missing setting. `HIVE_AGENT_ROLE=reviewer` puts the relay on the review queue, and posting reviews also needs a `review.external_verdicts` grant for the repository. To run one relay as a scanner and another as a reviewer under one login, give each relay its own `HIVE_AGENT_ROLE` and leave the login without an owner-assigned role. The owner's steps, the commands for each way of starting a relay, and the refusals you may see are in [Run two or more ClankeRs with different roles under one login](clanker-hive-agent-roles.md#run-two-or-more-clankers-with-different-roles-under-one-login).

The hive may override the request with an owner-assigned role. Owner-assigned delegated roles keep the requirements in [Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md); a role the relay asks for itself always needs the ClanKeR grant.

### What a Copilot relay needs to act as reviewer

A reviewer relay reviews each pull request it is handed in a sandbox that gets **no GitHub credential**: `GH_TOKEN` and `GITHUB_TOKEN` are removed from the review agent's environment on purpose, because the pull request's author controls the text the agent reads ([#28572](https://github.com/hivecommons/hive/issues/28572)). A `copilot` backend signs in to its model with a GitHub login, so a relay whose only sign-in is the `GH_TOKEN` the launcher passes in cannot run a single review: every one exits with code 1. Such a relay reports the failure once with a reason that names the fix, declines every further review, and the hub stops handing it reviews and tells it why, until the sign-in is fixed:

> review backend cannot sign in: the review sandbox gets no GitHub token (GH_TOKEN and GITHUB_TOKEN are removed from it on purpose, because the PR author controls the text it reads). Give the relay a sign-in its review sandbox can read - run the CLI's login command once as the relay user so a saved sign-in exists (in a container relay this only works if the sign-in is a file, not in the system keyring), or set COPILOT_GITHUB_TOKEN in the environment of the command that starts the relay (`hivectl relay start` or `just contribute-hive`; a line in contributor.env works with both - each launcher reads the file into the environment it forwards the name from) to a fine-grained GitHub token with only the Copilot Requests permission - then restart the relay.

`COPILOT_GITHUB_TOKEN` is the one GitHub variable the review sandbox keeps (the reviewer farm's review turns keep it too, for the same reason): it authenticates the model, not GitHub writes, and it should be a fine-grained token limited to the Copilot Requests permission. A saved sign-in under the relay user's home works the same way on a host relay. For a container relay, export `COPILOT_GITHUB_TOKEN` in the shell that runs `hivectl relay start` or `just contribute-hive`: both launchers forward it, by name only so its value never appears in the container command line, to every copy of a `copilot` relay and to no other backend. A `contributor.env` line reaches the container the same way (each launcher reads the file into the environment it forwards the name from), and a desktop login kept in the system keyring cannot be read from inside it. While a review runs, the relay keeps its websocket and answers `hivectl relay pause`, `drain` and `hand-back` — the review checkout is prepared without blocking the relay — and the dashboard shows the relay as **reviewing**, with the pull request it is on, in the Connected contributor agents card and the work list.

## Admin: configuring the queue (Governor Config → Hub)

Everything an admin controls lives on one tab: **Governor Config → Hub**, below the hub registration settings. A queue-count badge shows how many issues currently qualify. These settings persist on the hub configuration (`PUT /api/config/governor/hub`).

### Kill switch

| Control | Config key | Effect |
|---|---|---|
| **Suspend Contributions** | `contribute_suspended` | Stops assigning tasks immediately. Connected contributors stay online but idle. Use this instead of revoking people when you need a pause (release freeze, incident). |

### What gets queued

Only issues that pass **all** of these filters are offered to contributors:

| Control | Config key | Behavior |
|---|---|---|
| **Repos for Contribute** | `disabled_repos` | Per-repo toggle. A monitored repo serves work unless it is listed in `disabled_repos`; newly added repos default to **on**. |
| **Repo Filters** | `contribute_repo_filters` | Optional full `owner/repo` overrides edited from each Repos-for-Contribute row. Each override has the same title, author, and label lists plus `deny`/`allow` modes. Hive-wide skip labels and hive-wide filters run first, so a repo can never re-admit work they denied; repo deny mode extends the hive-wide deny list and repo allow mode narrows only that repo. |
| **Label filter** | `contribute_labels_mode` + `contribute_deny_labels` | Set `contribute_labels_mode` to `deny` (default) so listed labels exclude an issue (e.g. `hold`, `wontfix`, `duplicate`), or to `allow` so an issue must carry one of the listed labels to queue (e.g. `good-first-issue`, `help-wanted`). |
| **Contribute skip labels** | `contribute_skip_labels` / `HIVE_CONTRIBUTE_SKIP_LABELS` | Hive-wide “not contributor work” labels that are never offered even before normal filters run. Default: `blocked,tracking,epic,discussion,question,needs-decision,needs-triage`; `blocked` is always added as a floor. `needs-triage` skips only an untrusted or unknown author's issue: an issue filed by one of this hive's own accounts, or by an author the reporter-trust predicate trusts (`project.issue_filter.reporter_trust.trusted_associations` / `trusted_logins`, applied whether or not the gate is on; another bot only through `trusted_logins`), is not withheld for `needs-triage` alone, because a triage bot such as Prow puts it on every new issue. Any other skip label still withholds it. Comma-separated entries are case-insensitive and use `path.Match`-style `*` globs, so projectbluefin can set `wayfinder:map,wayfinder:grilling,wayfinder:research` (or `wayfinder:*`) to keep decision briefs out of the relay. |
| **Title filter** | `contribute_titles_mode` + `contribute_deny_titles` | Title patterns. With `contribute_titles_mode` set to `deny` (default) a matching title excludes the issue; set it to `allow` so only issues whose title matches one of the patterns queue. Supports `*`-wildcards (`*dashboard*`, `epic:*`) and slash-delimited regex (`/renovate/`, always case-insensitive). |
| **Author filter** | `contribute_authors_mode` + `contribute_deny_authors` | Author patterns (e.g. `dependabot*`, `renovate[bot]`). Same `deny` (default) / `allow` mode semantics as the title filter, and the same wildcard/regex syntax. |
| **Skip Assigned to Others** | `contribute_skip_assigned_to_others` | When on, an issue already assigned to someone other than the requesting contributor is skipped. Unassigned issues, and issues assigned to the contributor themselves, stay eligible. Default off, so issues are offered regardless of assignment. |

The legacy `contribute_allow_labels` field is retained only for one-time migration into `contribute_deny_labels` + `contribute_labels_mode`; configure the label filter through those two keys.

The list keys keep their `deny_*` names in every mode for backward compatibility with existing on-disk config; the `*_mode` key decides whether the list is a denylist or an allowlist. An empty list in `allow` mode is treated as "filter off" rather than "nothing passes", so a half-configured filter never silently empties the queue.

Per-repo filter entries are keyed by full repo name:

```yaml
hub:
  contribute_repo_filters:
    projectbluefin/common:
      labels_mode: deny
      deny_labels: ["2-discussing"]
    projectbluefin/docs:
      labels_mode: allow
      deny_labels: ["good-first-issue"]
```

The Operations policy panel and withheld-work diagnostics show the effective repo filter when it is what kept an issue out of the queue.

### Cooldown

After a contributor completes an issue, the hub keeps that issue out of the queue for a while so the same work is not handed straight back out:

| Control | Config key | Behavior |
|---|---|---|
| **Cooldown** | `contribute_cooldown_enabled` | Toggles the post-completion cooldown. Absent (older config) or `true` means enabled; an explicit `false` disables it, so no completed issue is ever excluded for cooldown. Failure quarantine is separate and stays on either way. |
| **Cooldown Hours** | `contribute_cooldown_hours` | Length of the with-PR completion cooldown in hours. `0` or unset means the default of `168` (one week); any positive value is clamped to `1`-`8760`. The short no-PR cooldown is fixed and not tuned here; it ends early when the issue's author answers a question the contributor asked during that task (see [The issue author's answer ends the no-PR cooldown](#the-issue-authors-answer-ends-the-no-pr-cooldown)). |
| **Already-done label** | `contribute_already_done_label` | Label applied when a `no_work_needed` verdict is marked `verdict_reason_kind: "already_done"` (or legacy text such as `merged PR #123 already resolves this`) and the cited PR verifies as merged. A verdict with no cited PR/commit, or one that fails verification, never gets this label: the relay does not apply it when the reason cites no PR, PR URL or commit, and when verification fails the hub removes one the hive added since the task was dispatched (a label a person added stays). Neither does an issue that has open sub-issues: the relay reads the issue's `sub_issues_summary` with the task credential before it labels and skips the label when a sub-issue is open or the read fails, and the hub checks again before it labels or closes. If GitHub fails the hub's removal of an unverified label, the hub retries it every five minutes for up to a day, and stops early when the label is gone, a person has added it, or a verified merged claim now covers the issue. A 403, 404, 410 or 422 ends the retry at once (logged as given up for a maintainer to check); a pacing or timeout error, a rate limit or a 5xx is retried. The pending retries are kept in `unverified-already-done-cleanups.json` beside the no-PR streak ledger, so a restart does not drop them. Default `hive/already-done`, which remains in the default contribute skip labels; verified close-terminal items remove that one skip for dispatch and are offered only after the connected worker's effective repository issue-close permission is verified. |
| **Close already done** | `contribute_close_already_done` | Deprecated compatibility key; verified already-done PR evidence now runs the normal issue close path without this toggle. Human-filed bug-family issues close by default; add `hive: needs-confirmation` or enable `issues.reporter_confirmation` only when reporter verification is required. |
| **Already-done hold** | `contribute_already_done_hold_days` | Days to suppress re-offer when an already-done verdict cites no PR/commit or evidence the hub cannot verify (the hold is the only suppression then; newer issue activity lifts it sooner). Default `30`; valid non-zero values are clamped to `1`-`365`. |

### Queue hold and priority

The **Operations** tab also includes a public-safe, collapsible **Most effective models** panel, collapsed by default so the work, runs, decisions and queue cards sit near the top; its header still shows the ranked-count summary once the panel has been opened. It reads the same aggregate PR rework data as the Governor PRs-by-model view plus the contributor task-run log, then ranks model + CLI pairs for `7d`, `30d`, or `all` by visible measures: merged PRs, first-pass merge rate, average review rounds, average fix attempts, verified-PR run rate, failure rate, and completed-without-PR (“nothing to ship”) rate. Rows below the minimum merged PRs (`dashboard.effective_models.min_merged_prs`, else `HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_PRS`, default `5`) or the optional minimum runs (`dashboard.effective_models.min_runs`, else `HIVE_CONTRIBUTE_EFFECTIVE_MODELS_MIN_RUNS`, default `0`) are shown under “Not enough data yet” instead of being ranked. Both this endpoint and `/api/governor/pr-models` also accept `?min_sample=N&sample_basis=runs|merged_prs` (`min_merged_prs` stays an alias for the `merged_prs` basis); when the active filter has no run data, as for hive agents, the `runs` basis falls back to `merged_prs`, and the response reports `min_sample`, `sample_basis`, `sample_fallback` and `hidden_rows`; the failure and nothing-to-ship factors of the rank score use the upper Wilson bound, so a few clean runs count for less than many. Runs the contributor's own AI account refused (quota, login), recorded with failure kind `environment`, are left out of the run counts, the failure rate and the score and are reported as `environment_failed_runs`; the response is aggregate-only: no contributor usernames, pane output, tokens, or per-contributor breakdowns. The panel only requests `/api/contribute/effective-models` once it is expanded, and the choice is remembered in browser localStorage in both directions (`1` collapsed, `0` expanded; no stored value means the collapsed default). Run-derived rates show `—` for rows with no recorded runs (they come from the contributor task-run log only), and the runtime label reflects where inference runs: a Pi row is `local` only for a local provider such as `lemonade/` or `ollama`, `hosted` for a hosted provider prefix such as `openai-codex/`, and `unknown` otherwise. Closed PRs come from the hive's attributed PR history (`/data/attributed-pr-history.json`), which keeps every attributed PR the enumeration has seen after the bounded live scan (`HIVE_ATTRIBUTED_CLOSED_PR_LOOKBACK`, default 14 days) stops listing it, and which a one-time backfill fills back to `HIVE_ATTRIBUTED_PR_BACKFILL_LOOKBACK` (default 30 days). The response's `coverage` object states how far back that history is complete (`closed_prs_since` and `closed_pr_lookback_days`) and the oldest retained run (live log plus its rotated `.1` file), and flags windows that start before retained history as partial: `30d` until the backfill finishes, `all` unless the history reaches back to a repo's first PR. The panel shows that coverage under the table.

The panel also exposes the composite ranking formulas (#22335) and the optional
recency half-life (#22346): `rank_by=success` (default), `quality` (the score
times one minus the Wilson upper bounds of the maintainer-edit and 14-day revert
rates) or `cost` (the score divided by relay-reported tokens per merged PR,
with unknown usage kept unranked), and `half_life=7d|14d|30d` or `0` (off).
Both choices ride the request and the page URL, and every formula is documented
in [Model rankings](model-rankings.md). A **Prewalk and advisor by executor**
section compares each executor model's configurations side by side with the
delta against its solo configuration (#22356), and the **split** grouping shows
one row per model, reasoning effort and run configuration (#22318), with
records that carry no configuration metadata in an explicit
"configuration unknown" bucket rather than solo.

Run and PR statistics are also split by **run configuration** (#21933). Each run is counted once under the versioned `run_config` its task recorded (backend, executor model and effort, prewalk planner, advisor, each with its own state and effort), and each PR once under the configuration of the verified run that produced it, or, without one, what its attribution trailer names. Solo, prewalk, advisor and prewalk+advisor runs of one executor are separate rows, and records or trailers without that metadata are `legacy`/unknown rather than solo. A role the relay did not report is `unreported`, not unknown: only the Oh My Pi relay reports prewalk/advisor states, so a Claude, Codex, Copilot, Agy or Pi run reads `roles: not reported` with mode `unreported`, never solo (#22873). `/api/contribute/run-stats` and `/api/contribute/run-stats/models` add `configurations`, `/api/contribute/effective-models` adds `configurations.ranked` and `configurations.insufficient` (same score and sample rule as the model rows), `/api/governor/pr-models` adds a `configurations` split to every bucket and `config_id`/`configuration`/`mode` to each PR of the `model=` drill-down, and each row carries a readable `configuration` line such as `omp | executor: ollama/qwen (high) | prewalk: openai-codex/luna (max) | advisor: off`. The existing per-model rows are kept and labelled `model_rollup: "model_only"`: they mix every configuration of a model and are not an unassisted-model comparison. The admin MCP reads `contributor_model_stats_read`, `effective_models_read` and `pr_models_read` return the same fields.

The dashboard **Governor** card's **PRs by model** section uses that same model-effectiveness aggregation for the same `7d`, `30d`, and `all` windows. It keeps the merged/open/closed bar for PR volume, adds compact columns for merged count, first-pass merge rate, verified-PR run rate, failure rate, and “nothing to ship” rate, and badges ranked models that clear the merged-PR threshold. Operators can toggle the row order between effectiveness rank (default) and raw PR count. Clicking a column header sorts by that column instead (highest first, Model A to Z; click again to reverse).

The `/contribute/operations` card layout is also a per-viewer browser preference. Each card header has a grip that can be dragged with pointer/touch input or focused and moved with arrow keys; cards can move between the narrow, main, and full-width regions. On wide screens the Live Activity rail stays fixed on the right; drag its left edge (or focus it and use the left and right arrow keys) to change its width, which is stored under `hive.ops.rail-width`, and double-click the edge to go back to the default width. The left column, which holds the Connected contributor agents card, has the same handle on its right edge. Its width is stored separately under `hive.ops.left-width`, and it is limited so that the middle column stays usable. On screens 900px wide or less neither handle is shown, and Live Activity has its own grip and moves like a card, and its position is stored separately under `hive.ops.rail-slot`. The layout is stored in `localStorage` under `hive.ops.layout`, tolerates cards being added or removed between releases, and the **Reset layout** control restores the template order, puts Live Activity back at the bottom and restores the default width of Live Activity and of the left column. Every card without its own collapse toggle also has a collapse button at the right of its header. A collapsed card keeps its header and hides the rest. The folded cards are stored in localStorage under `hive.ops.folded` as a list of card ids, and **Reset layout** leaves them as they are.

The **Operations** tab lets an operator reorder and park individual issues in the ready-work queue. Both controls persist on the hub configuration alongside the filters above, but they are edited only through two authenticated endpoints (owner or read-write role; a read-only or anonymous caller gets `403`):

| Endpoint | Config key | Behavior |
|---|---|---|
| `PUT /api/contribute/queue/order` | `contribute_queue_order` | Body `{"order":["owner/repo#number", ...]}`. Listed issues are offered first, in exactly this order; everything else follows in the default order. This only reorders offer priority: a listed issue that fails admission, cooldown, disabled-repo, or in-flight checks is still excluded, and a stale key is skipped. |
| `POST /api/contribute/queue/hold` | `contribute_queue_hold` + `contribute_queue_hold_reasons` | Body `{"key":"owner/repo#number","held":true,"reason":"optional note"}`. A held issue is never offered until it is resumed (`"held":false`), unlike cooldown, which clears itself. Held rows stay visible on the Operations tab, greyed with an "on hold" badge; the optional reason is shown in the badge tooltip and pruned automatically when the hold is lifted. |
| `POST /api/contribute/queue/hold/clear` | `contribute_queue_hold` | Resumes every held issue in one call. Same role gate and persistence as the single-issue endpoint. |

`GET /api/contribute/queue?controls=1` adds `controls`: the stored `order` (`contribute_queue_order` as saved, including keys that are not in the queue now), `hold`, and `hold_reasons` as a list of `{"key","reason"}`. It answers owner and read-write only, like the three endpoints above. Without the parameter the GET is unchanged and public.

For a signed-in contributor, `GET /api/contribute/queue` and the event stream's `hello` frame also mark each row the assigner would refuse that contributor for a hold of their own: a failure streak, a hold after a failed push to their fork, an archived fork of the item's repository (`fork_archived`), a reclaim cooldown, a contributor cool-off or a yank self-exclusion. The row carries `not_offered_reason` (the code), `not_offered_detail` (plain words) and, when known, `not_offered_until` (RFC 3339). The Operations tab shows it as `Not offered to you: <detail> (until <time>)`, sorts such rows behind the rows the contributor can be given, and never marks one of them NEXT UP. An anonymous viewer gets the shared queue unchanged.

The admin MCP has the same controls and uses these same endpoints, so their role gate, audit entries and persistence apply unchanged. The `contributor_queue` read tool returns the card's rows in the card's order. The `contributor_queue.order` (the whole list, `pin` with a `position`, or `unpin`), `contributor_queue.hold` and `contributor_queue.hold_clear` write operations show the change before and after in their preview. See [Contributor queue](admin-mcp.md#contributor-queue).

### Why an issue is not queued (Withheld)

The Contributor Queue is not every open issue, and the reason a candidate is missing used to be invisible: each exclusion was a bare skip inside the admission pass, so the only symptom was an absent row. Since [#6902](https://github.com/hivecommons/hive/issues/6902) the Operations tab groups the queue into three, and the third one explains itself:

| Group | What it is |
|---|---|
| **Ready** | The offerable queue, in offer order. Unchanged. |
| **On hold** | Issues an operator parked (see above), greyed with the "on hold" badge and a Resume control. A manual hold is the operator's own decision and is never merged into Withheld. |
| **Withheld** | Candidates Hive knows about — they are in the actionable set — but is not currently willing to offer, each with the reason the admission pass recorded when it refused. Collapsed by default. |

Withheld rows carry a stable reason code and, where the refusing gate had one, the evidence behind it:

| Reason | Meaning | Evidence |
|---|---|---|
| `open_pr_claim` | An open pull request already claims the issue. | Claiming PR URL and author |
| `merged_pr_claim` | The claim ledger holds a claim from a pull request that has merged: a merged fix the scan found, or a verified `no_work_needed` verdict citing a merged PR or a commit on the default branch. A claim older than a standing owner direction on the issue (the pull request was opened, or the verdict recorded, before the direction) does not withhold it. The detail reads like "Fixed by merged PR #N 1 day ago; waiting for the issue to be closed", and for a settled claim it adds that a maintainer is asked after 7 days, when the reason becomes `merged_claim_stale`. An external author's merged PR is not settled, never reaches `merged_claim_stale`, and is held only as long as its ledger record lasts. | Merged PR (or, for a verdict citing a commit, the commit) URL and author; the age |
| `issue_claim` | Someone has claimed the issue on the issue itself - a `hive:claim` marker comment posted by the hive's own App bot, or an assignee the claim ledger backs - and the claim has not expired ([#8380](https://github.com/hivecommons/hive/issues/8380)). An assignee the ledger holds no claim for is ignored, not a hold ([#24141](https://github.com/hivecommons/hive/issues/24141)). Only while `governor.claims.enabled` is on. | `claimed_by` and `claim_expires_at` |
| `merged_claim_stale` | A merged pull request (or a verified `no_work_needed` verdict citing a merged PR or a commit on the default branch) has claimed to fix the issue for 7+ days and the issue is still open; the next step is a maintainer's — close it, or say what remains ([#8003](https://github.com/hivecommons/hive/issues/8003)). | Fixing PR URL and author; the age in days |
| `covering_pr_stalled` | An open pull request by another author covers the issue (from the claim ledger or the live link guard), and that PR has been flagged abandoned: it sat at `071-needs-author` or at an `adoption-stalled:` `085` with no outside activity past `governor.labels.stage.abandon_after`. The issue stays locked exactly as under `open_pr_claim` / `open_pr_linked`; the hive does not release it or re-implement it, because whether to close or take over another author's PR is the owner's call ([#9691](https://github.com/hivecommons/hive/issues/9691), [#17292](https://github.com/hivecommons/hive/issues/17292)). The row says what the lock waits on: "Open PR #N stalled Nd — close it or take it over; the owner decides". Never shown while `abandon_after` is off. | Covering PR URL and author, idle age and the PR's original blocker |
| `issue_churn` | The issue has already absorbed several merged or abandoned pull requests without settling, so what is left is a maintainer's call ([#7995](https://github.com/hivecommons/hive/issues/7995)). With a standing owner direction on the issue, only the pull requests opened after the direction count. In the simple workflow the merged pull requests of an issue labelled `hive/partially-addressed` are progress and are not counted: each puts the rest back on offer once, and the worker who finds nothing left says so. | Merged / closed-unmerged counts and the PR numbers |
| `workflow_blocked` | The issue carries the `blocked` workflow label. | Matched label |
| `label_skipped` | The issue carries a label from `contribute_skip_labels` / `HIVE_CONTRIBUTE_SKIP_LABELS` (for example `wayfinder:grilling`). | Matched label |
| `dependency_blocked` | A declared dependency is established as unsatisfied. | Blocker keys, observed record/generation |
| `dependency_unknown` | A declared dependency could not be resolved, so satisfaction cannot be asserted. | Blocker keys, observed record/generation |
| `disabled_repo` | The repository is switched off for contribution (`disabled_repos`). | — |
| `tracker` | A tracker/umbrella issue; its children carry the work and queue independently. A tracker the owner gave a standing direction on is offered with that direction instead, unless it has open sub-issues. Recognised by an `epic`/`tracker`/`tracking`/`meta-tracker` label (including prefixed spellings such as `kind/epic`), an `[Epic]`/`[Tracker]` title prefix, a title that ends by calling the issue "the tracker", or a body listing three or more child issues. `hive/partially-addressed` does not make an issue a tracker (`partially_addressed` below). An issue with open sub-issues is held the same way, whatever its labels, title and body say: GitHub's native sub-issues, or children the hive split from it (the [decomposed-parent](labels-and-control-signals/stage-labels.md#decomposed-parents--closed-by-their-children-never-stalled) relation the issue stage sweep reads). It is on offer again only when none of them is open. | For open sub-issues the detail reads `Tracker / umbrella issue: has N open sub-issues` |
| `partially_addressed` | A merged pull request did part of the issue (`hive/partially-addressed`). In the [simple workflow](simple-workflow.md#the-rest-of-a-partly-done-issue) the rest is on offer, and this reason is used only while `hive/likely-done`, `hive/already-done`, `hive/covered-by-pr` or `hive/verify-close` says the issue is finished. In the detailed workflow it holds until a person gives a direction, takes the label off or closes the issue. | Why it is held |
| `unsupported_forge` | The repository is on an unsupported forge, such as GitLab or Gitea. | — |
| `missing_forgejo_credential` | The Forgejo repository lacks a valid per-repository integration audience or HTTPS forge configuration. | — |
| `umbrella` | An umbrella, epic, tracker or decomposed parent under the `hub.contribute_umbrella` rules: a label (default `umbrella`, `tracker`, `epic`, `meta-tracker`), the `<!-- hive:umbrella -->` body marker, a title prefix (default `[Tracking]`, `[Epic]`, `[Umbrella]`, `[Tracker]`), a task list of two or more issue or PR references, or sub-issues. It stays actionable for the owner and the hive and is never offered to a contributor ([#19078](https://github.com/hivecommons/hive/issues/19078)). | Matched rule |
| `human_only` | The issue waits on a person: label `needs-human`, `human-only` or `human-only:*`, or the `<!-- hive:human-only -->` body marker. Never offered to a contributor. | Matched rule |
| `cooldown` | The issue completed recently and is inside its post-completion cooldown. | Expiry timestamp; when that completion ended with no pull request and no verdict, the reason the last relay gave (`Completion cooldown until 15:04 UTC — last relay: <reason>`, see [A relay that drops an issue says why](#a-relay-that-drops-an-issue-says-why)) |
| `failure_cooldown` | In the detailed workflow, the issue failed recently and is inside its failure cooldown or quarantine window. In the [simple workflow](simple-workflow.md), the issue has used up its worker turns. | Expiry timestamp in the detailed workflow. In the simple workflow, `cooldown_until` is omitted and the detail reads `Worker turns are spent: no worker is offered this until something changes or a person decides`. |
| `no_work_needed` | A live `no_work_needed` verdict is suppressing the issue until it changes again. A verdict recorded before a standing owner direction does not withhold the issue; one recorded after it does. | — |
| `in_flight` | A contributor is working the issue right now: a relay's task or lease, a claim in the ledger, or a farm worker's live claim on the role-work lane ([One issue, one worker](clanker-hive-agent-roles.md#one-issue-one-worker)). | The hold, for example `lane claim held by alice#farm-w1 (scanner lane)` |
| `human_claim` | A person holds the issue by a claim in the ledger: the dashboard, `hivectl claim`, or a forge signal the claim gate recorded (an assignment, a `/claim` comment, a hand-applied `hive/claimed-by-human`). No agent lane is offered it, an agent session under the person's own login included, until the claim is released or expires ([#25982](https://github.com/hivecommons/hive/issues/25982)). Counted under `in_flight` in a relay's `filtered` map. | Who holds it, and how the claim was made |
| `contributor_filter` | A title, author, or label filter above rejected the candidate. | Which filter matched |
| `assigned_to_other` | The issue is assigned to someone else and **Skip Assigned to Others** is on. | Assignee logins |
| `owner_grace` | An owner, maintainer or this hive filed the issue inside `governor.claims.contributor_grace_s` and no person has added `help wanted` ([#18898](https://github.com/hivecommons/hive/issues/18898)). | The forge's sentence: who filed it and how long ago |
| `worker_verdict` | With `decisions.worker_verdict: evaluate`, the one verdict hands the issue to nobody or to another worker (a bound workflow's own agent), so it is not offered to a contributor ([#28659](https://github.com/hivecommons/hive/issues/28659)). The dispatcher, the Ready queue, the role-work lanes and the claim check all withhold it. Counted under `excluded` in a relay's `filtered` map. | Who the verdict hands it to, or why it hands it to nobody |

#### Owner directions and the Withheld list

A maintainer's recorded direction on an issue (`/hive approve`,
`/hive decision <text>`, or the dashboard's direction) is an instruction to
do work, so while it stands the gates that only restate what the maintainer
already knew step aside ([#25980](https://github.com/hivecommons/hive/issues/25980)):
a flagged `tracker` is offered, a `no_work_needed` verdict or a
`merged_pr_claim` / `merged_claim_stale` claim older than the direction no
longer withholds the issue, and `issue_churn` counts only the pull requests
opened after the direction. The offered task carries the direction in its
prompt. Everything else in the table still applies: an open pull request, a
live claim, a hold, `umbrella` / `human_only`, an open sub-issue, the
cooldowns and the dependency gates. The direction is spent once a pull
request opened after it (or a verdict recorded after it) covers the issue,
and the ordinary rows apply again from then on. See
[A direction makes the issue work](maintainer-commands.md#a-direction-makes-the-issue-work).


Two properties are worth relying on:

- **The reason is the real one.** It is retained from the same admission pass that produces the Ready queue, not recomputed by a second rule set — so a Withheld row cannot tell you something the assignment path disagrees with.
- **Showing a row changes nothing.** Withheld is an explanation, never a control: the rows are not in the offer order, they carry no reorder or drag affordance, and nothing becomes assignable because it is displayed.

Per-contributor exclusions are deliberately absent from this list. Agent-role matching, tier concurrency and rate limits, and restored-lease exclusion depend on *who* is asking rather than on the issue, so they are not properties a shared queue view can report.

Candidates dropped *before* they reach the actionable set — the governor `hold` label (which has its own list on the status payload), governor exempt labels, `project.issue_filter` require-labels, and standing meta issues — are out of scope here and are not explained by this section.

**API.** `GET /api/contribute/queue?withheld=1` returns the same queue plus `withheld` (the rows) and `withheld_total`. The parameter is an explicit opt-in: without it the response is byte-identical to what it has always been, so existing clients are unaffected. The list is bounded by the same limit as the queue, computed per request, and never cached or persisted. It carries only public issue metadata, reason codes, and public evidence — no credentials, prompts, or contributor execution data — with one kind of exception: a row's `detail` can end with the short reason a relay reported for the completion behind it (a `blocked` or maintainer-decision verdict's reason, or the last relay's reason on a `cooldown` row). That is the `verdict_reason` the public `GET /api/contribute/runs` already serves for the same task; here it is one line, token-redacted and capped at 200 bytes.

### Held back on the lifecycle card

The **Issue lifecycle** card further down the Operations tab sorts this hive's contribute issues into six columns: **Held back**, **Ready to implement**, **Implementing**, **Reviewing**, **Rework** and **Closed**. Rework holds the issues whose open pull request was sent back for a fix or is being fixed by the hive (see [Rework queue](#rework-queue) below), so a PR that failed CI and waits on its author is no longer counted under Reviewing. Held back used to be labelled "Triaging", but it lists every issue the queue is not offering to agents right now, and only a few of those are waiting for triage. Most are held back for another reason: an epic or tracker, a recent attempt, an open pull request that already covers it, an issue whose pull requests have merged but which is still open, a skip label, an assignee the claim ledger backs, or an operator hold. Admitted issues past the Contributor Queue's 150-row list are still offered to agents, so they count under Ready to implement.

Each Held back row carries a short tag saying why. Hover the tag for the full sentence: for a reason the Withheld list carries, the same `detail` it shows; for the card's own codes (`operator_hold`, `issue_closed` and `unrecorded`), a sentence saying what happened. The tag comes from the same admission pass that builds the queue, so it is the real reason and showing it changes nothing about what is offered.

| Code in `withheld_reason`                  | Tag                                                                                                      |
| ------------------------------------------ | -------------------------------------------------------------------------------------------------------- |
| `open_pr_claim`, `open_pr_linked`          | Open PR covers it                                                                                        |
| `merged_pr_claim`                          | Merged PR covers it                                                                                      |
| `covering_pr_stalled`                      | Stalled PR covers it                                                                                     |
| `issue_claim`                              | Claimed by someone                                                                                       |
| `merged_claim_stale`                       | Fixed, still open                                                                                        |
| `issue_churn`                              | Several PRs merged                                                                                       |
| `label_skipped`, `workflow_blocked`        | The label in words (below)                                                                               |
| `WaitingForDependency`                     | Waiting on another issue                                                                                 |
| `DependencyUnknown`, `ObserverUnavailable` | Dependency unclear                                                                                       |
| Any other dependency code                  | From the row's `ready` condition: False reads Waiting on another issue, Unknown reads Dependency unclear |
| `owner_grace`                              | Owner's first pick                                                                                       |
| `disabled_repo`                            | Repo switched off                                                                                        |
| `repo_unmintable`                          | Repo access failed                                                                                       |
| `tracker`                                  | Epic or tracker                                                                                          |
| `cooldown`                                 | Worked recently                                                                                          |
| `failure_cooldown`                         | Failed recently                                                                                          |
| `no_work_needed`                           | Nothing to do                                                                                            |
| `needs_decision`                           | Needs a decision                                                                                         |
| `in_flight`                                | Agent working                                                                                            |
| `human_claim`                              | Person claimed it                                                                                        |
| `contributor_filter`                       | Filtered out                                                                                             |
| `assigned_to_other`                        | Assigned to someone                                                                                      |
| `operator_hold`                            | On hold                                                                                                  |
| `issue_closed`                             | Issue closed                                                                                             |
| `unrecorded`                               | Reason not recorded                                                                                      |
| Any other code                             | `Other: <code>`                                                                                          |

A skip-label row names the label: Needs triage, Marked already done (this hive's `contribute_already_done_label`), Needs a decision, Blocked, Epic or tracker, Discussion and Question for the default skip labels, and `Label: <name>` for any other. The Needs triage hover adds that the label holds back only issues from outside authors, because an issue a trusted author filed is offered even with `needs-triage` on it. A dependency refusal's `withheld_reason` is the convergence code the Withheld list shows (`WaitingForDependency`, `DependencyUnknown` or `ObserverUnavailable`), never `dependency_blocked` or `dependency_unknown`. A Withheld row with an empty reason code reads Reason not recorded, with no `withheld_reason` or `withheld_detail`. `operator_hold` is an operator's own decision, never a withheld reason, and its hover carries the operator's note. `unrecorded` means the withheld list had already stopped at the queue's 150-row limit.

`GET /api/contribute/triage` returns the column under its unchanged level key `triaging`, with the label `Held back`. Each Held back row adds `withheld_reason`, `withheld_tag` and `withheld_detail`. The Rework column has the level key `rework`; each of its rows adds `rework_group`, the Rework queue group its pull request sits in (`operator`, `waiting`, `reworking` or `hive`), shown as the row's tag. Rows in the other columns are unchanged.

### Rework queue

The **Rework queue** card on the Operations tab, below the Ready-work queue, lists every open pull request at a rework stage: `stage/070-fixing`, `stage/071-needs-author`, `stage/072-returned-to-contributor` and `stage/074-adopted-by-hive`. A PR returned to its author is listed as soon as it is returned, whether or not anyone is working on it yet. Fleet work's **Reworking PRs** filter, by contrast, shows only the repairs an agent is running right now.

The PRs are grouped four ways:

| Group | What is in it |
| --- | --- |
| **Waiting on operator** | 071 and 072 PRs where automatic adoption is blocked and the tracker has a decision for the operator (`author-is-person`, a `maintainer_policy=ask` hold, or a fork the hive cannot push to), with nobody running a fix yet; a row the person rule would have refused but a hive owner's own worker opened (a clanker author kind) records `released-to-workers` instead of `author-is-person` and leaves this group while the worker lane carries it |
| **Waiting on author** | 071 and 072 PRs with no commit pushed since the return and no fix session running |
| **Reworking** | 071 and 072 PRs with a commit pushed since the return, or a fix-pr or rework session running on the PR |
| **Hive fixing** | 070 (a hive PR the hive is fixing) and 074 (a contributor PR the hive adopted) |

Before the hive hands a PR's rework to a relay as a `fix-pr` task, it checks that the relay's contributor can push to the PR's head branch — a run that ends in GitHub refusing the push is wasted and used to consume one of the PR's few hand-outs. Where the head branch lives decides who can push:

| The PR's head branch is in | Who can push to it |
| --- | --- |
| The PR's own repository (not a fork) | Anyone with `write` or `admin` on that repository, the author included |
| A fork | The PR's author and the fork's owner |
| A fork with "Allow edits by maintainers" on | Also anyone with `write` or `admin` on the PR's own repository |
| A fork that was deleted | Nobody |

A relay whose contributor cannot push is skipped, and it is offered the rework it *can* push even when a PR it cannot is first in the queue. A hand-out is spent only on a relay that can push, and one contributor's refused push no longer takes the repository's fixes away from every other relay. A PR nobody connected can push to keeps its hand-outs and waits for someone who can, and the hive says so: the relay card reads "every queued fix is on a branch this contributor cannot push to", and the Activity monitor's waiting-on row reads "nobody can push". A PR an operator rerouted to a relay is offered to that relay regardless. When GitHub cannot be read, only the PR's author is offered it. A fix-pr for a PR another contributor opened names the author in its prompt, says the relay can push to the branch, and asks it to sign off only the commits it adds.

#### Lending a push key ([#25022](https://github.com/hivecommons/hive/issues/25022))

On a hive with few writers, the rule above leaves a PR waiting for its author. **Governor → Hub → Contributor queue → Lend a push key for rework** (`hub.contribute_fix_lent_push`) lets the hive give such a PR to a relay above newcomer and lend that one task a short-lived key for the PR's repository: the same one-repository installation key a new issue's task gets, minted for the relay's own trust tier.

| Value | Behavior |
|---|---|
| `off` (default) | Never lend. A PR waits for a relay that can push with its own login, as above. |
| `fallback` | Lend only when nobody connected can push to the PR, the PR has been at its rework stage for an hour, or a connected relay without a GitHub credential of its own could be lent the key at once. |
| `always` | Lend whenever the relay could not otherwise take the PR. |

`hub.contribute_fix_lent_push_min_tier` (`contributor`, `trusted` or `merger`; default `trusted`) is the lowest tier lent a key. The default is `trusted` because an installation key cannot be limited to one branch: while it lives it can push anywhere in the repository, and only the relay's push command keeps it to the PR's branch. A newcomer or advisor is never lent one. The hive also lends only when it can mint a key (the repository is on GitHub and the hive has its GitHub App), the relay advertises `fix_lent_push_v1`, its contributor can read the repository, the PR's head branch still exists and, for a fork, allows maintainer edits, and a lent push was not already refused at the PR's current head. A relay is always offered the rework it can push with its own login first; a lent PR is handed out alone, never coalesced with another.

A relay that holds no GitHub credential of its own — started without `GH_TOKEN`, a supported state whose git credential helper answers an empty password — advertises `no_own_github_credential_v1` (hivecommons/hive#26397). The hub never hands such a relay a non-lent `fix-pr`, a rerouted PR included: whatever its login's permissions, the relay cannot authenticate the push. It is lent a key under the same rules as above, and otherwise the PR stays queued for a relay that can push; the relay itself still takes ordinary issue work, whose scoped credential is delivered with the task. In `fallback` mode such a relay does not wait out the hour for a pusher when its own login already has push access: the key grants nothing the login lacks, and the relay can never be that pusher. While such a relay is connected, no other relay waits out the hour for that PR either: the PR would go to the first relay at once, so the wait would only keep it from an idle relay on a model the hive prefers. The hub log line `fix-pr task lent a push key` lists in `not_lent` every other connected contributor that could not be lent the key, and why. A relay that declares nothing (every relay before #26397, and a local-mode relay that cannot tell what the host's credential store holds) is assumed to hold a credential.

The key never rides in `task_assign`. The task's PR carries `lent_push: true` with `head_repo` and `head_ref`, and its prompt tells the agent to commit and run `$HIVE_FIX_PUSH --pr <repo>#<n>` instead of `git push`. After `task_accepted` the hub sends a `fix_push_credential` frame (`task_id`, `task_gen`, `repo`, `number`, `github_token`, `token_expires_at`), renews it with the heartbeat like any task token, and revokes every key it minted when the task completes, fails, is declined or revoked, or its lease ends. A dropped socket does not end it. When the key cannot be minted the task is withdrawn with a `task_revoke` and the PR goes back without an attempt counted. The relay reports the push on its `task_complete` or `task_failed` as `lent_push_result` (`pushed`, `refused` or `unusable`) with an optional `lent_push_detail`. A relay that cannot use the key it was sent logs the name of the rejected field, never its value, and hands the task back as `unusable` without working on it; the PR returns to the queue with no attempt counted. A refused lent push returns the PR without counting an attempt, books no push hold on the contributor, and is not lent again until the PR's head changes. A PR that conflicts with its base is not lent at all while the base has changed files under `.github/workflows/` since the branch left it, because the merge would bring those files in and the push would be refused ([#28060](https://github.com/hivecommons/hive/issues/28060)); it waits for a relay that can push with its own login. The same holds for a PR returned to its contributor with the reason `fork-workflow-update`, conflict or not, because that rework is the base merge itself ([#28230](https://github.com/hivecommons/hive/issues/28230)). A lent worker that finds its fix needs a change under `.github/workflows/` reports it with a reason beginning `needs-workflow-files:` (a push the command refuses as `workflow-files` counts too). The worker turn is given back, no attempt is counted, and no key is lent for that head again; the PR is offered only to a relay whose own login can push workflow files. On a simple-workflow hive, when none is connected, the owner is asked with that reason. A new head or a person's decision on the PR lifts it ([#28151](https://github.com/hivecommons/hive/issues/28151)). The rework run record carries `fix_lent_push`, and the Rework queue's in-progress tip says the push uses a key lent by the hive.

**Commits that credit an AI tool ([#28004](https://github.com/hivecommons/hive/issues/28004)).** When the failing check is "Sign-off survives the squash", or "ai-credit / No AI credit lines in commits" in a repository that runs the shared workflow of `hivecommons/infra` ([#28766](https://github.com/hivecommons/hive/issues/28766)), no added commit can clear it: the commit messages have to change. Such a `fix-pr` task is offered to the PR author's relay. On a PR the hive's App opened it is offered to the contributors `contribute.hive_pr_rewrite_logins` names; the list is empty by default, and then only the hive's own agents repair those. A rerouted PR still goes where a person sent it. The PR carries `message_rewrite: true` with `base_ref`, `head_repo` and `head_ref`, and the prompt tells the agent to run `$HIVE_FIX_PUSH --pr <repo>#<n> --drop-ai-credit`. The command is the same for a relay that pushes with its own login and for one with a lent key, and it needs a relay that advertises `fix_message_rewrite_v1`; an older relay is told to push nothing. It is the only history rewrite the hive's command makes. It works on the PR's head as GitHub has it, not on the checkout, and before pushing it reads both histories back: every commit must keep its tree, author, committer, dates and parents, and its message may lose only the lines crediting a tool. The push uses `--force-with-lease` with the head the task was assigned, so a branch that moved is refused. A commit written under a tool's own address cannot be repaired this way; its owner re-authors it. On any other contributor's branch the relay rewrites nothing.

Relays advertise `fix_lent_push_v1` with Git 2.31 or newer. A relay in remote-task mode (`HIVE_CONTRIBUTOR_REMOTE_TASKS=1`, the brokered split of [clanker-isolation.md](clanker-isolation.md)) does not advertise it — the key file and the fix-push record live beside a CLI in the relay's own pod, and in that mode the CLI runs in a task pod — so a PR needing a lent key is never dispatched to one and stays queued for a relay that can push with its own login. The relay substitutes the push command in the prompt and keeps the key in a private, per-task file separate from the primary task's credential. The command pushes new commits to the PR's head branch over HTTPS without force (except for the repair above), using the checkout's Git objects but not its Git configuration or hooks. It refuses changes to `.github/workflows/` and asks the contributor to fetch and merge if the remote branch has advanced. This guard covers workflow files only; code invoked by workflows (including composite actions and scripts) can still change, so it does not protect workflow secrets. The lent credential and result file are readable or writable by the agent’s own UID; use lending only for contributors trusted with the repository-scoped key, and treat the reported result as advisory. It reports `refused` to the hub only when GitHub itself refused the push (`[remote rejected]`, a 403, a permission denial or a protected branch); any other failure, such as a DNS or TLS error, a dropped connection, the timeout, an expired key or missing objects in a shallow checkout, writes no result and asks the agent to run the command again. Before relying on lending for fork PRs, verify in a test repository that your GitHub App's repository-scoped token can push to a fork that allows maintainer edits.

Each row shows:

- the PR and the issues it closes;
- who owes the fix: the author's clanker, the author themselves, or the hive;
- who is reworking it now, which can be someone else: the session listed under Fleet work (contributor login, hive, backend and model, with a **Fleet work** button that opens that row), a relay that took the fix task, or one of the hive's own agents. A PR nobody is working on reads **nobody yet**;
- why it came back: CI failed (with the failing checks), merge conflicts, needs rebase, changes requested, commit sign-off missing, or the lane's own reason;
- how long it has waited and how many nudges went out;
- when the hive takes it over, or why the hive won't take over (and, when the tracker still asks, what the operator can decide instead: `Adopt now / Reroute / Hold`), and whether the author is online or offline;
- the rework state the Activity monitor tracks (`requested`, `acknowledged`, `in_progress` or `pushed`).

The card's **All contributors** / **Mine** chips are the same scope as Fleet work's, so choosing one sets both cards. Mine lists only the pull requests you authored. Owners and read-write operators get **Adopt now** on the rows where the Activity monitor offers it. It sends the same decision the monitor's row menu sends.

`GET /api/contribute/rework` serves the card. It is read-only and is built from the stage tracker's cached payload, the fleet snapshot and the busy agents in the status payload, so it makes no GitHub call. The response has `available` (false until the hive has published its stage tracker), `total`, and `groups`. Each group has `group`, `label`, `count` and `rows`, and lists at most 60 rows. A row carries `repo`, `number`, `title`, `url`, `author`, `issues`, `stage`, `group`, `owed_by`, `reworker` (absent when nobody is reworking), `why`, `why_text`, `checks_failing`, `since`, `nudges`, `takeover_at`, `takeover_due`, `adoption_blocked`, `adoption_blocked_text`, `decision_question`, `decision_options`, `presence`, `rework_state` and `adopt_now`. Like the other `/api/contribute` reads it is public, but a caller without a dashboard role sees only the hive's public repositories.

### Explicit acceptance

| Control | Config key | Behavior |
|---|---|---|
| **Require Explicit Accept** | `contribute_require_explicit_accept` | Chooses who accepts a task before the scoped GitHub credential is delivered (kubestellar/hive#2537). Absent or `false` (default) auto-accepts any task that already passed admission, so an unattended fleet keeps running. `true` withholds the credential until the relay sends `task_accepted`; a task that is declined, times out, or is lost to a reconnect never receives one. |

Delegated agent roles (`contribute_delegatable_roles`) are covered in [Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md).

### Which models are acceptable

Contributors declare their CLI backend and model when the relay connects. The **Model Filter** decides whether that connection is accepted:

| Control | Config key | Behavior |
|---|---|---|
| **Allowed Models** | `contribute_allow_models` | Patterns for acceptable models — presets (`claude-opus*`, `claude-sonnet*`, `gpt-*`, `gemini*`, `deepseek*`) or custom wildcards/regex. A provider-prefixed name such as `anthropic/claude-opus-5-5` is checked both as reported and without its prefix, so `claude-opus*` admits it. **Empty list = all models accepted.** |
| **Reject Unknown Models** | `contribute_reject_unknown_models` | When on (and the allowlist is non-empty), a contributor whose model matches nothing on the list is rejected **at connect time**. The rejection message shows the same model guidance as the contributor page, including the request link. A relay that connects before it has detected its model is admitted as pending instead: it is assigned no work until a later `ready` names a model, that name is checked against the list the same way, and a relay that names none within 5 minutes is rejected with a message saying how to set one. The 5-minute limit is checked when the relay next sends `ready` or declares standby, so a pending relay that sends neither keeps its connection, still with no work, until it disconnects. The check is not only at connect: every `ready` or standby declaration that names a model is filtered the same way (a contributor's model exception included), so a relay that changes model on the same connection, through `AGENT_MODEL_ROTATION` or a model switch inside its CLI, gets no work while it names a model the hive refuses. It is answered `task_unavailable` with reason `model_not_accepted` and model guidance, and stays connected; the next `ready` that names an accepted model gets work again. |
| **Accepted models shown to contributors** | `contribute_accepted_model_names` | Readable names, such as `Claude Opus 5`, shown in place of the patterns. Display only: admission still follows `contribute_allow_models`. With no names, the patterns are listed instead, and a regular expression is spelled out as the names it accepts: `/claude-(opus\|sonnet)-5/` shows as `claude-opus-5, claude-sonnet-5`. The expression itself is never shown to contributors. A version the hive does not know as an existing model, such as one a pattern admits ahead of its release, is accepted but not listed — but only on a model line the hive keeps a list for (the Claude, GPT and Gemini lines it knows); on any other line the hive cannot tell whether the version exists, and the name is shown as the owner wrote it. Where it also accepts models that cannot be listed, such as any point version, contributors are told to ask a maintainer. The Model Filter settings and the Operations tab warn owners about that, and the settings warn when the configured names and patterns do not match. Owners and read-write users can open the stored patterns under **Show patterns** on the Operations tab. |
| **Model request link** | `contribute_model_request_url` | Where "Want to use a different model? Put in a request with a maintainer." points. Empty = a new issue on the hive's primary repository. Must be an absolute `http`/`https` URL. |

The /contribute page shows an **accepted models** notice on its Onboarding tab, before the setup steps, and on its Operations tab. The notice is built from the live settings on each page load. It lists the models only while the allowlist is enforced, meaning `contribute_reject_unknown_models` is on **and** the allowlist is not empty, because otherwise every model is admitted. The effort floor below is enforced on its own and is shown whenever it is set.

**Forager launch button (alpha, off by default).** With `dashboard.forager_launch` on, the Onboarding tab shows a section **Use Forager in your browser**, marked *Alpha*, between the accepted-models notice and the setup steps, whose heading then reads **Or use a terminal** instead of **How it works**. On Linux it has a **Launch in browser** button, a `forager://hive/<the hive's address, percent-encoded>` link that opens an installed [Forager](https://github.com/hivecommons/forager) at this hive, and **Get Forager**, which shows the install command with a Copy button, the step to come back and press the button again, and that Forager also needs Podman or Docker. Because the page cannot know whether Forager is installed, pressing **Launch in browser** also shows those steps under "Did Forager not open? Then it is not installed on this computer yet." On a Mac or Windows the section says Forager runs on Linux for now and points to the terminal commands. The link names only the hive: it carries no token, registration code or name, and it joins, agrees to and starts nothing. With the setting off (the default, also for hives that update) the page is exactly as before. Only an owner changes it, in Settings → Dashboard or with the admin MCP operation `dashboard.forager_launch`; see [Settings](settings.md#dashboard). **Do not turn it on yet.** Forager's install command, `curl -fsSL https://raw.githubusercontent.com/hivecommons/forager/main/scripts/install.sh | bash`, uses the latest full Forager release and skips pre-releases. Forager pre-releases now carry `forager-web`, but the installer cannot install it until a full release with `forager-web` is published.

Hive maintainers track the cutover in [hivecommons/hive#29325](https://github.com/hivecommons/hive/issues/29325). Once the first full release with `forager-web` is published ([Forager release work](https://github.com/hivecommons/forager/issues/798)), verify that the documented installer can install it and that **Launch in browser** opens Forager at the hive. Record the decision on the default, owner opt-in and alpha status in the tracker, then update the dashboard Settings help, admin MCP description and preview, config comment, and operator docs together.

**Copilot Fusion.** A `copilot` relay on Copilot Fusion reports the model `auto`, because the CLI picks the concrete model for each task. For such a relay the Model Filter also checks the name `copilot-fusion-<tier>`, where `<tier>` is the Fusion tier the relay declared (`AGENT_COPILOT_FUSION_TIER`, for example `high` or `max`), or `unknown` when it declared none. Add `copilot-fusion-high` to accept Fusion at the High tier only, or `copilot-fusion-*` to accept it at any tier, declared or not. The reported name `auto` is still checked first, so a hive that already lists `auto` accepts what it accepted before; `auto` from any other backend is checked only as `auto`. A refused Fusion relay is told the name that was checked, for example `Model "copilot-fusion-max" is not accepted by this hive`. The preview takes the tier as the optional `fusion_tier` query parameter of `GET /api/contribute/check`; without it the tier is `unknown`. The relay's reported model stays `auto` everywhere else (signature, statistics, logs).

The launchers ask the hive the same question before they start anything, through `GET /api/contribute/check`. If every configured hive refuses the model or effort, nothing is started and the terminal shows the accepted models and the request link. A hive that cannot answer, or a relay with no model set yet, gets a note and starts as usual; the check at connect time still applies. The relay sends each hive its own registration token with the question, so a contributor with a model exception is not stopped. `just contribute-setup` only warns, because an exception can be granted only to someone who has registered.

This is the admin's quality floor: a hive doing subtle refactors can require `claude-opus*`/`claude-sonnet*`, while a hive full of `good-first-issue` label work can accept anything, including local Ollama models.

### Model preference

`hub.contribute_model_preference` puts contributors on some models ahead of others for tasks and rework:

```yaml
hub:
  contribute_model_preference:
    - claude-opus-5* claude-fable-5*
    - claude-sonnet-5* gpt-6*-sol*
```

- When a worker asks for an item and a worker on a more preferred model is idle, the item is kept for that worker, at most `contribute.round_robin_turn_pass_after` (90 seconds by default). The asker goes on to the next item. If the preferred worker does not take it, anyone may, and it is not kept for a preferred model again for 10 minutes.
- Only one item is kept per idle worker, so with more work than idle workers everybody still gets some.
- For an issue, idle workers of every role that can take it are compared: a relay with no role, and each role whose lane holds the issue. For a pull request's rework, it is every idle relay that could push the fix, in a role whose lane is issues or, once the fix is queued, with no role. A draft that an ended hive task left is also compared with relays that have no role while its issue is on offer, because they are handed the draft that way.
- Among equally preferred models nothing changes: the contributor round-robin decides when it is on, and the first to ask wins when it is off.
- It works in both workflows. The simple workflow switches the round-robin off but keeps this preference. In the detailed workflow a pull request's own contributor still has its window first.
- Priority items are never kept back, and reviews are not affected.
- A role-work (REST) worker sends its model as `model` on the lane listing and on the claim. Without it, the worker counts as not listed.

While a preference is set, the hive log has one line per hand-out, `work handed out by model preference`, with the item, the login, the model and its `rank` (0 is the first group). **Settings → Hub → Model preference → Show who got work** lists the waiting workers, the items kept for one of them and the last 50 hand-outs since the hive started. Group 1 is the most preferred; group 0 is outside the preference, which is where a reviewer-lane worker reads, since it reports no model and reviews are not kept by the preference. The admin MCP reads the same list with `settings_read` section `model_preference` and changes the setting with `contribute.admission`.

### Minimum reasoning effort

Relays also report their reasoning effort (`reasoning_effort` on `auth_response`). The **Effort floor** control, next to the Model Filter in **Governor → Hub**, sets a minimum:

| Control | Config key | Behavior |
|---|---|---|
| **Effort floor** | `contribute_min_reasoning_effort` | Minimum reasoning effort on the ladder `minimal < low < medium < high < xhigh < max`. **Empty = no floor.** A relay whose effort ranks below the floor is rejected **at connect time** with an `auth_failed` message that echoes the floor (`min_reasoning_effort`). The comparison is per backend, not a raw string compare: a floor above a backend's highest level is met by that backend's highest level (e.g. a `max` floor is met by codex at `xhigh` and agy at `high`). Invalid values are rejected by `PUT /api/config/governor/hub` and ignored (with a warning) when loaded from YAML. |
| **Reject Unknown Effort** | `contribute_reject_unknown_effort` | Only applies when a floor is set. When on, a relay whose effort is empty, `default` (no effort set, the backend's own default, [#21723](https://github.com/hivecommons/hive/issues/21723)), unrecognised, or not valid for its backend is rejected; when off (default) it is admitted. |

A single ordered floor was chosen over a per-backend allow-list because effort vocabularies differ per backend (codex `model_reasoning_effort`, claude `--effort`, …): one floor on a shared ladder says "at least this much reasoning" once for every backend. Both keys are returned by `GET /api/config/governor` (alongside `contribute_reasoning_effort_ladder`) and on the contribute admission policy (`min_reasoning_effort`, `reject_unknown_effort`) so relays can pre-check before connecting.

```yaml
hub:
  contribute_min_reasoning_effort: high
  contribute_reject_unknown_effort: true
```

### Relay version floor

The hub now holds issue, standby, Clanker review, and PR fix work by default when a relay reports a release older than v6.473.0.
That release includes the commit hook from v6.470.0 and adds repair for affected PRs.
The relay can still connect and gets an update message.
Update your Hive checkout or pull a newer contributor image, then restart the relay using the same launch command.
Once updated, the relay can repair an affected PR it owns through the normal fix queue.

Set `hub.contribute_min_relay_version: warn-only` to keep the warning and allow work.
A clean release value such as `v6.475.0` or `6.475.0` requires a reported release and raises the floor if it exceeds the built-in minimum.
Malformed floor values leave the default in place.
With the default, unversioned builds remain eligible.
The hub uses the relay's self-reported version at authentication for work eligibility and displays later ready reports in the fleet view.
The commit hooks and PR check still enforce the attribution rules.

### Trust tiers and individual controls

Each trust tier can be toggled on/off and given its own rate limits (`0` = unlimited); tiers promote automatically as contributors complete tasks that open PRs. Admins can also promote, demote, or revoke individual contributors from the dashboard's contributor list (`GET /api/contributors`, with `PUT /api/contributors/{id}/trust` and `POST /api/contributors/{id}/revoke`); revoked contributors cannot reconnect. Completed-task counts and standings are public on the hive's `/leaderboard`. Tier names, promotion thresholds, and delegated roles are documented in [Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md).

### Filter timing

- **Queue-time vs. connect-time.** Repo, label, title, author, and assignment filters, cooldown, and the hold/priority sets apply when the queue is next built, so tightening them affects the *next* queue build. The Model Filter and the effort floor apply at connect time, so tightening them affects the *next* connection, not agents already mid-task.
- **Suspending vs. revoking.** Suspension idles everyone and is instant to undo; revocation is per-contributor and blocks reconnection.

### Audit rows and the `sensitive_24h` badge

The hub writes the relay's lifecycle — connect, reject, disconnect, assign,
accept, decline, token mint, complete, fail, revoke, abandon — to
`/data/audit.jsonl` as `relay_*` rows attributed to the contributor's GitHub
login; the row format and detail keys are in
[audit-log.md](audit-log.md#contributor-relay-rows). Two of them,
`relay_token_minted` and `relay_task_revoked`, are **sensitive** actions, so on
a hive with active contributors the Audit Log's `sensitive_24h` risk badge rises
with relay traffic: one count per installation token handed to a relay (including
each mid-task refresh) and per task the hub takes back. That is the hub
accounting for delegated credentials, not an incident; filter on `relay_` in the
Audit Log to separate it from operator actions. No token value is ever written.

### Sharing your audit record with a hive (`--share-audit`)

Uploading audit rows is a separate, explicit, per-hive opt-in
([#13458](https://github.com/hivecommons/hive/issues/13458), design
[#13441](https://github.com/hivecommons/hive/issues/13441) §3 "No upload by
default"). The relay's leveled local audit stream
([#13456](https://github.com/hivecommons/hive/issues/13456)) records what your
machine did for a task, and that record stays on your machine. Nothing in it
reaches a hive until you opt in for that hive:

```bash
hivectl hives set <name> --share-audit <lifecycle|commands|reasoning>
```

> **Availability.** The hub side described here (the `relay_task_attested`
> row, the per-task store, the `audit_share_requested` advertisement) is in
> place. The relay-side `--share-audit` flag lands with the v6 follow-up to
> [#13458](https://github.com/hivecommons/hive/issues/13458); until it ships
> no relay sends `audit_share`, and the hub simply stands ready for it.

- **Never above capture.** The share level can never exceed the local capture
  level (`--audit-level`). The relay applies this rule, and the hub also
  enforces it: it clamps a share above the advertised `capture_level` and
  records `clamped=true`.
- **What is sent.** Your local rows for the task, up to the shared level, are
  attached to the terminal `task_complete` / `task_failed` frame as
  `audit_share`: `{"level", "capture_level", "local_ref", "rows": [...]}`.
  `local_ref` is the key of your local record for the task. The rows are the
  ones already redacted on your machine. The frame stays within the hub's
  64 KiB frame limit (`max_message_bytes`), and the hub ignores rows above the
  shared level.
- **What the hub keeps.** One `relay_task_attested` row in the audit log,
  which cross-references your local record. At `commands` or `reasoning`,
  the hub also keeps the shared command rows in
  `/data/contrib-audit/<login>/<task>.jsonl` (0600, in a 0700 directory) so
  they don't fill the 500-entry audit ring. `reason`/`reason_source` are kept
  only at `reasoning`. See
  [audit-log.md](audit-log.md#contributor-relay-rows) for the row and the
  retention rules.
- **What the hive asks for.** A hive can *request* a level with
  `hub.contribute_audit_share_request` (`lifecycle`, `commands` or
  `reasoning`; empty, the default, requests nothing). The hub advertises it on
  `auth_ok` as `audit_share_requested`, and on `/contribute` (and
  `GET /api/contribute/status`) before setup, so you can see that a hive is
  asking for `reasoning` before you decide. It is only a request: you are
  admitted the same whether or not you share. Whether a hive may require a
  minimum share level is an open governance question and is not implemented.
- **Compatibility.** `audit_share` and `audit_share_requested` are additive
  JSON fields. A relay without the consent flag never sends `audit_share`, and
  an older hub ignores it.

```yaml
hub:
  contribute_audit_share_request: commands   # default: "" (request nothing)
```

## Steering outside PRs to the relay (`clanker_requested`)

Hives that take outside contributions only through ClankeR can turn on the opt-in `clanker_requested` policy. It acts on pull requests opened directly on GitHub by authors the hive has not approved, and steers them to file an issue or contribute through the relay. It is off by default and changes nothing until an operator turns it on. Nothing is ever closed or reported until an operator chooses the `close` or `report` action.

Set it in `hive.yaml`, or in the dashboard under **Settings → Labels → Reporter trust** (hive-wide) and **Settings → Repos** (per repository); see [Dashboard](dashboard.md#settings--labels--reporter-trust-clanker-requested).

### Settings and defaults

```yaml
project:
  issue_filter:
    reporter_trust:
      clanker_requested: true                       # default: false (the hive-wide switch)
      clanker_requested_label: clanker-requested    # default: clanker-requested; must not be blank
      clanker_requested_addendum: ""                # optional free text appended to every notice; max 1000 bytes
      clanker_requested_action: park                # park (default) | close | report
      clanker_requested_approved_tiers:             # default when omitted: [trusted, merger, advisor]
        - trusted
        - merger
        - advisor
      clanker_requested_approved_users:             # optional; matched on the account ID
        - id: 1234567                               # stays matched after a GitHub rename
          login: someone                            # shown in the dashboard and audit entries
      clanker_requested_close_message: ""           # optional; empty uses the built-in wording; max 4000 bytes
      clanker_requested_park_message: ""            # optional; empty uses the built-in wording; max 4000 bytes
```

Any repository can override the hive-wide settings under `repo_policies`. Every key is optional; an omitted key inherits:

```yaml
project:
  repo_policies:
    - repo: owner/name
      clanker_requested_action: close               # off | park | close | report; omit to inherit
      clanker_requested_approved_tiers: [trusted]   # replaces the hive-wide set; [] means no tier approves here
      clanker_requested_approved_users:             # adds to the hive-wide list; never removes from it
        - id: 7654321
          login: maintainer
      clanker_requested_close_message: ""           # optional per-repository notice
      clanker_requested_park_message: ""            # optional per-repository notice
```

Settings are validated when the configuration loads and when it is saved: an unknown action or tier, a notice over 4,000 bytes, an account entry without a positive ID or a login, and a duplicate account ID are refused. The dashboard and its account lookup refuse a login GitHub does not know.

### The three actions

- **`park`** (the default). Hive labels the PR, treats it as held, and posts one park notice saying it is parked until it is resubmitted through the relay or a maintainer removes the label. The PR stays open.
- **`close`**. Hive posts one close notice, labels the PR and closes it. The close goes through the gated write-back path, and a notice that fails to post rolls the close back, so nothing is closed without its notice.
- **`report`**. Hive changes nothing on GitHub: no label, comment or close. For each PR opened or reopened since the repository entered `report` that `close` would have closed, it writes one `clanker_requested_would_close` audit entry with the recorded reasons.

Per repository there is a fourth value, **`off`**: the policy never labels, closes or reports a PR in that repository. There is no hive-wide `off`; the `clanker_requested` switch already means off.

### Which action applies to a repository

A repository's **effective action** is its own `clanker_requested_action` if set, otherwise the hive-wide action while the `clanker_requested` switch is on, otherwise `off`. So while the hive-wide switch is off, a repository that inherits does nothing, and a repository with its own `park`, `close` or `report` runs that action anyway: one repository can opt in alone. The policy's label joins the hive's hold labels as soon as any repository opts in.

A repository **enters** `close` or `report` whenever its effective action changes to that value, through its own setting, the hive-wide action or the hive-wide switch. Hive records the moment in `clanker-mode-entries.json` in its data directory, outside the saved configuration. Each new entry restarts the "already open" boundary:

- In `close`, only PRs opened (or reopened) after the entry are closed. An unapproved author's PR that was already open gets the park treatment instead, so switching to `close` never sweeps the open backlog shut.
- In `report`, PRs already open at the entry get no "would close" entry, matching what `close` would do to them.

### Who is approved

An author is approved for a repository when **any one** source says so. There is no setting that requires several sources, and no deny list. The same rules apply in `park`, `close` and `report`.

- **Association or trusted reporter.** The author's GitHub association with that repository is in `reporter_trust.trusted_associations` (owner, member and collaborator by default), or the login is in `reporter_trust.trusted_logins`. Everyone the policy never parked before stays approved.
- **Contributor trust tier.** The author has a [contributor profile](contributor-trust-and-roles.md#contributor-trust-tiers) in one of the approved tiers and has proven they own the GitHub login. The default tiers are the operator-granted ones, `trusted`, `merger` and `advisor`; `contributor` and `newcomer` approve nobody unless an operator adds them. A revoked contributor never matches. A repository's own tier set replaces the hive-wide set there, so it can narrow or widen tier approval; an empty set means no tier approves anyone in that repository, which differs from inheriting.
- **Account list.** The account is on the hive-wide `clanker_requested_approved_users` list or on the repository's own list. Entries are matched on the GitHub account ID, so a renamed account stays approved; the stored login is only for display. Add accounts by login in the dashboard, which looks up the account ID and refuses a login GitHub does not know. A repository list only adds accounts.

Approval for PRs is separate from reporter trust: these tiers and accounts do not admit issues and do not lift the reporter-trust merge hold.

Approval is decided at the moment Hive acts, with the current settings. Gaining approval applies from the author's next PR: a closed PR stays closed, and a parked PR stays parked until a person removes the label. Losing approval (a revoked contributor, a tier dropped from the set, an account removed from a list, a lost association) never closes an open PR: on its next evaluation such a PR is parked in a `park` or `close` repository and left alone in a `report` or `off` repository. Nothing already closed is reopened.

When the policy parks, closes or reports a PR, the audit entry records why each source failed: `no_association`, `no_profile`, `login_unverified`, `tier_not_approved`, `contributor_revoked`, `not_on_account_list`.

### Always exempt

No repository setting removes these:

- **Automation.** PRs from the hive's own App and identities and from any GitHub bot account (for example a dependency updater) are never parked, closed or reported. A human-type account driven by an LLM is not exempt.
- **Relay work.** A PR that came through the contributor relay is never parked, closed or reported, including after the relay task that produced it has ended.
- **Association approval.** A repository's tier set and account list cannot remove the association source.

### Close, reopen and release

- **Speed, and a poll backstop.** Hive evaluates a new or reopened PR on GitHub's `pull_request` `opened` and `reopened` deliveries, so with webhook delivery a close lands within minutes. The regular poll is the backstop: a hive that receives no webhooks, or one whose deliveries stop, still closes within 15 minutes. The webhook worker is a single, bounded, de-duplicating queue, so a burst of deliveries for one PR costs one evaluation.
- **Drafts, forks and linked issues.** Draft PRs, fork PRs and branch PRs are treated alike. When the PR links issues, the notice names them, and the built-in notice wording switches to the shared-pool wording below.
- **Review waits for the decision.** In a `close` repository, Hive starts no review, approval or merge-queue work on an unapproved author's PR until the policy has decided on it, including a PR a limit or a failed check deferred. A released or approved PR, and every PR in a `park`, `report` or `off` repository, is reviewed as usual.
- **No action without certainty.** When the approval check or the relay check cannot complete (a GitHub or registry error), Hive takes no action on that PR and tries again later.
- **A person's release is permanent.** A PR is released when a person other than the hive and the author reopens it after the policy closed it, or removes the policy's label after the policy parked or closed it. Hive never parks or closes a released PR again, removes its own label if still present, and the PR goes through review like any other. A maintainer reopening a PR the policy did not close is not a release: that reopen is handled as a new PR.
- **The author's reopen follows the current action.** When an unapproved author reopens a PR the policy closed: in `close` it is closed again without a second close notice; in `park` it is parked with the park notice; in `report` it gets a "would close" entry; in `off` nothing happens. If the author has since been approved, the label is removed and the PR proceeds normally. Hive never reopens a PR itself.

### Hourly safety limit

A repository's policy closes at most 60 new or reopened PRs in any rolling hour. Beyond that, each further PR that would be closed is parked with the park notice instead, and Hive writes a `clanker_requested_safety_deferred` audit entry. The window is seeded from the audit log on restart. Silent re-closes of an author's reopen and operator-confirmed backlog closes do not count toward the limit and are never parked because of it.

### Notices

Both notices can be edited for the whole hive and overridden per repository. An empty notice uses the built-in wording. Two placeholders are filled in:

- `{linked_issues}` becomes the PR's linked issues, joined as `#1, #2`. When the PR links none, the line that holds the placeholder is dropped.
- `{relay_setup_url}` becomes a link to the relay's [Basic setup](#basic-setup) for the hive's current release line.

The built-in wording comes in two cases, chosen by whether the PR links an issue through a closing reference such as `Fixes #N` in its title or body. When it links none, the notice asks the author to submit the problem or idea as an issue instead. When it links one or more, the author has nothing to submit, so the notice says there is no need to open a new one and points at the shared pool of contributors that work on existing issues, without saying the linked issue is accepted or promising it to the author; with more than one linked issue the wording pluralises. A custom notice is one text for both cases: only its `{linked_issues}` line drops when the PR links none.

A notice is limited to 4,000 bytes. The `clanker_requested_addendum` is appended after the notice, custom or default. The dashboard previews a notice for both cases, with an example linked issue and with none, without posting anything, and resets it to the built-in wording.

Hive marks each notice with a hidden marker of its kind, so no PR ever receives a second park notice or a second close notice, however often the wording changes or the PR is evaluated again.

While the policy is on, the one-shot reporter-trust wait comment on an untrusted reporter's issue also gains a paragraph that links [Basic setup](#basic-setup) and says the issue will be offered to their relay once connected.

### Clearing the parked backlog

For a repository whose effective action is `park` or `close`, an operator can close the PRs this policy has parked. The owner-only endpoints are `POST /api/clanker-requested/backlog/preview` with `{"repo": "owner/name"}`, which returns the eligible PRs and a fingerprint, and `POST /api/clanker-requested/backlog/confirm` with the repository and that fingerprint.

- The list excludes released PRs, relay and automation PRs, and PRs whose author is now approved.
- A confirmation whose fingerprint no longer matches is refused with `409` and the new list; nothing is closed.
- Hive closes the queued PRs at most 10 per poll, after any new PRs waiting to be handled, and re-checks each one at the moment it closes it: a PR whose author became approved, that was released, or that was closed in the meantime is skipped.
- Each closed PR receives the close notice, so its author learns why. Backlog closes do not count toward the hourly safety limit.
- The run is recorded as the operator's action (`clanker_requested_backlog_run`).

The backlog is not offered for a repository in `report` or `off`.

### Seeing the policy work

Every action is in the [audit log](audit-log.md), with the repository, the PR, the author's login and account ID, the recorded reasons and the actor: `clanker_requested_parked`, `clanker_requested_closed`, `clanker_requested_reclosed`, `clanker_requested_would_close`, `clanker_requested_safety_deferred`, `clanker_requested_released` and `clanker_requested_backlog_run`. Changes to the action, tiers, account lists and notices are audited with the values before and after. Filter the dashboard's Audit Log section, or the admin MCP `audit_log` tool, with `action: clanker_requested_*` and a `repo`.

### Rolling it out: report first

1. Leave the hive-wide action at `park`, or the switch off, and set one repository's `clanker_requested_action` to `report`.
2. Watch the `clanker_requested_would_close` entries for that repository for a while. Each one names the PR and why the author was not approved. Add missing maintainers to the approved accounts or tiers until only the PRs you would close appear.
3. Switch that repository to `close`. Only PRs opened after this switch are closed; PRs already open are parked.
4. Optionally clear the parked backlog for the repository, then repeat for the next repository or set the hive-wide action.

### Hub-managed hives: upgrade the hub first

On a hive managed by a hub, upgrade the hub before you set any of these keys. The hub's configuration sync replaces the hive's whole issue filter with the hub's copy, and a hub built before this policy does not know the new `reporter_trust` fields, so its next re-save drops them and the hive falls back to the defaults. Per-repository `repo_policies` entries are not part of the hub sync.

See [Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md#clanker-requested-policy-for-outside-prs) for how this relates to trust tiers, and [Admin MCP](admin-mcp.md#clanker-requested-policy) for what the admin MCP reads and writes.

## Kubernetes contributor workload

`just contribute-k8s` emits a complete Kubernetes workload for a long-lived contributor relay: Namespace, ConfigMap, Secret, and Deployment. It prints YAML to stdout by default, or writes a file when an output path is supplied:

```bash
just contribute-setup claude
just contribute-k8s                          # default namespace hive-contributor
just contribute-k8s my-namespace relay.yaml  # write a manifest
just contribute-k8s my-namespace relay.yaml v6.480.4  # pin image tag (default: candidate)
kubectl apply -f relay.yaml
kubectl -n my-namespace rollout status deploy/hive-contributor
```

To run the contributor pod under a sandbox runtime, set `HIVE_K8S_RUNTIME_CLASS` when generating the manifest:

```bash
HIVE_K8S_RUNTIME_CLASS=kata-qemu just contribute-k8s my-namespace relay.yaml
```

The value becomes `runtimeClassName` on the pod; unset or empty emits no field. The cluster must already provide the RuntimeClass — `just contribute-k8s` does not create it, and a pod that names a missing class stays unschedulable. Use the class names your cluster installs: Kata Containers installs names such as `kata-qemu` and `kata-clh`, and gVisor's is typically `gvisor`. A value that is not a valid Kubernetes object name (a DNS-1123 subdomain: lowercase letters, digits, `-` and `.`, starting and ending alphanumeric, at most 253 characters), such as `Kata_QEMU`, is refused with a non-zero exit and no YAML on stdout.

The runtime class is one part of an opt-in isolation option. `HIVE_K8S_ISOLATION=hardened` also makes the pod non-root with no service-account token, no capabilities and a read-only root filesystem, and emits a default-deny NetworkPolicy; `just contribute-k8s-brokered` goes further for the reviewer farm worker and keeps the credentials in a separate pod. `just contribute-k8s-brokered-relay` splits the relay itself the same way ([#26330](https://github.com/hivecommons/hive/issues/26330)): the relay keeps the websocket and every credential in a broker pod, and each task's coding CLI runs in a task pod that holds none. All are off by default and described in [clanker-isolation.md](clanker-isolation.md).

The generated pod sets `CONTRIBUTOR_MODE=headless` because Kubernetes pods have no TTY; interactive tmux mode would stall. Headless mode is currently verified for `claude`, `litellm`, `copilot`, `codex`, `goose`, `cline`, and `agy` (`agy -p`, verified on 1.1.13) — but **`agy` stays out of `just contribute-k8s`'s `HEADLESS_BACKENDS` allowlist regardless**: it signs in through an interactive Google OAuth flow with no API-key mode, and a pod has no way to complete that sign-in even once (unlike the contributor container path, where an operator can attach and run `agy` interactively; with `HIVE_AGY_PERSIST_AUTH=1` that in-container sign-in is kept in a container-only store, while the host agy home is never staged). Headless `agy` is verified only on a host that has already signed in. `opencode` has a verified one-shot invocation (`opencode run "<prompt>"`, [#4970](https://github.com/hivecommons/hive/issues/4970)) but is **not yet** in `just contribute-k8s`'s `HEADLESS_BACKENDS` allowlist: whether `opencode auth login`'s credential file supports non-interactive, unattended use in a fresh pod is unverified, so it currently runs headless on a host that has already signed in, the same posture as `agy`. The Deployment has one replica per registered contributor identity and uses readiness/liveness probes that read the relay's headless status file (`waiting`, `working`, `done` pass; missing/failed state fails).

**If you need `agy`, `opencode`, or `kilo` on the K8s path**, the allowlist is
`HEADLESS_BACKENDS="claude litellm copilot codex goose cline"` (defined in the
`contribute-k8s` recipe in `Justfile`) and
`just contribute-k8s` refuses anything outside it. `cline` is in the allowlist
with its own credential path: the pod receives only the narrowed provider
config as `HIVE_CLINE_PROVIDERS_B64`, never an ambient provider key
([Cline coding workers](integrations/cline.md)). Two workarounds: pick a
supported headless backend, or run the backend attended on the container/local
path (`just contribute-hive <backend>`), where an operator can complete an
interactive sign-in. Tracking issue:
[#5406](https://github.com/hivecommons/hive/issues/5406). Whether these backends
can run unattended at all is still an open question — some may require an
interactive login that a pod cannot satisfy — so treat the allowlist as a
deliberate gate, not an oversight.

The generated Secret contains the registration token and `GH_TOKEN` as Kubernetes Secret data. Treat it as sensitive cluster-readable material and prefer a pinned image tag/digest for repeatable operation.

## Operations messages

Owners and read-write operators can use the Operations page's **Message** action on a contributor card (or after a run-history lookup) to send a short note to exactly that contributor ([#8461](https://github.com/hivecommons/hive/issues/8461)). The hub stores the note on the recipient's contributor profile until the contributor acknowledges it, shows it as a banner on their signed-in `/contribute` Operations/Profile pages, and pushes it to every live relay connection for that same contributor identity. The relay prints the note as "Message from the hive operator" (reverse video on a TTY unless `NO_COLOR` is set) and strips terminal control characters before output; the text is never passed to the agent CLI as input. Acknowledgement, and an optional short reply, are recorded back on the profile so operators can see whether the message was delivered and read.

## Protocol and implementation reference

This section is for operators diagnosing admission and authors maintaining a compatible relay. It is not a second setup procedure. Practical [repository selection](#contributor-repository-scope) is above; the later [repository-scope wire reference](#contributor-repository-scope-1) describes messages and compatibility.

## How it fits together

```mermaid
sequenceDiagram
    participant H as Hive<br/>(Governor Config → Hub tab<br/>curates the work queue)
    participant R as Contributor machine<br/>(contributor relay + your CLI/model,<br/>tmux session)

    R->>H: connect wss://<hive>/api/contribute/ws<br/>(registration token, CLI backend, model)
    H-->>R: accept — or reject if the model<br/>fails the Model Filter
    H->>R: task assign (queued issue + short-lived GitHub token)
    loop while task runs
        R->>H: progress (every 2 min) + heartbeat (30 s)
    end
    R->>H: result (PR opened / success / failure)
```

- The **work queue** includes monitored-repository candidates that pass disabled-repository, hold, cooldown, in-flight, dependency, assignment, and title/author/label gates. `GET /api/contribute/status` reports the offerable total as `actionable_items` and the contributor-workable scanner population as `candidate_items`; umbrella and owner-only issues are counted separately as `umbrella_items` and `human_only_items` and are never offered, and the raw scanner population stays available as `candidate_items_raw` ([#19078](https://github.com/hivecommons/hive/issues/19078)). The contributor page shows "N workable" and one line, "M umbrella and owner-only items are not offered to contributors". `GET /api/contribute/queue` returns bounded ordered rows, uncapped `queue_total`, and separate `held_total`, `umbrella_total` and `human_only_total`.
- The **relay** authenticates with its registration token and renews heartbeats every 30 s, reconnecting with exponential backoff. No forward progress for 30 minutes abandons a task; an absolute 4-hour backstop also applies. A task GitHub token lasts 55 minutes and is re-minted before expiry, so the task may outlive one token; see [token renewal](#the-github-token-outlives-the-task-because-the-hub-re-mints-it).
- A **trust tier** controls per-tier rate limits; see [trust tiers and delegated roles](contributor-trust-and-roles.md).
- Hives advertise small, well-specified issues with `good first issue` and `help wanted` labels and a welcome link (`/contribute?issue=<owner>/<repo>%23<n>`). A label is not a reservation: claim before starting, sign the PR with DCO, and use `Fixes #n`. See [Hive-curated good first issues](good-first-issue.md).

## How the hub picks work for contributors

A claim means Hive has evidence that an issue is already being worked on or may already be fixed. **PR-evidence claims** and **worker ownership claims** are separate ledgers, with different lifetimes.

### Current PR-evidence behavior (v5)

The contributor queue and resident-agent enumeration use the evidence differently. Do not treat “visible to a resident agent for verification” as “available to a contributor for another implementation.”

| Evidence class | Contributor queue | Resident-agent enumeration | End/recovery |
| --- | --- | --- | --- |
| Open hive-authored closing PR | Withheld while the ledger reports coverage | Suppressed unless the required-check red+stale release applies | An authoritative scan removes a PR that closes unmerged; a maintainer should inspect the linked PR rather than start another fix. |
| Open external PR | Withheld while the ledger reports coverage; the live open-PR-link guard can also catch links newer than the ledger | Suppressed unless red+stale | A still-open PR refreshed by scans is **not guaranteed to release after 72h**. Resolve the linked PR or ask a maintainer what remains. With `governor.labels.stage.abandon_after` set, a covering PR flagged abandoned shows as `covering_pr_stalled`; the issue stays locked. |
| Open hive-authored non-closing reference (`Refs #N`) | A retained ledger record still withholds the contributor item | Kept visible with linked-PR context for verification | It is not a trusted assertion that the whole issue is finished. Closing/removing the live evidence lets authoritative reconciliation drop it. |
| Strong merged claim or verified `no_work_needed` settlement (a merged PR or a commit on the default branch) | Retained and withheld while the issue keeps being enumerated open; the reason is `merged_pr_claim` for the first 7 days after the merge, then `merged_claim_stale` | Merged evidence stays visible as verification context rather than a blanket suppression | Ask a maintainer to close the issue or identify remaining work. Retention is 30 days **since last seen open**, not 72h since merge. A reopen after the merge voids that merged claim. |
| Weak merged claim (reference-only or external-author evidence) | Reference-only: offered again (the queue does not count it). External-author closing claim: withheld as `merged_pr_claim` while its ledger record remains | Kept visible with context | No indefinite settled-claim carry-forward: the recent-merge scan covers 72h, and ordinary unrefreshed ledger records have a 72h TTL. This is a scan/record bound, not a promise of an exact release instant during scan failures. |

“Strong” here means the ledger's settled predicate: a merged claim that is neither reference-only nor external-author, or a verified verdict citing a merged PR or a commit on the default branch. A verdict citing an open PR is not settled; it is an open external PR claim (see that row). Text alone never establishes a verified settlement.

**Why older 72h guidance differs:** the current contributor hook is `ClaimLedger.Lookup`; it does not apply the historical weak-deferral timer. The current `FilterClaimedIssues` path also distinguishes merged evidence and weak hive references from suppressed open coverage. The legacy `weakDeferExpired` helper is not called by either dispatch path. Do not bypass these gates by assuming a timer elapsed. This is a description of the current implementation, not a new policy or behavior change.

### Worker ownership and other admission gates

Worker claims instead expire on their configured per-kind TTL, renew with task ownership, and release on completion, abandonment, revocation, or lease expiry. They are described below with ranking and fencing. Other gates (holds, dependencies, repository access, churn, scope, trust, and model limits) still apply after PR evidence clears.

<details>
<summary>PR-claim migration history and evidence-validation details</summary>

The notes below record the evolution of claim scanning, verified verdicts, prose parsing, and settled retention. Their earlier “72h deferral/expiry” descriptions are historical, **not the current dispatch rules**; use the table above for today's operator decision.

- **Issues already claimed by an open PR — or settled by a recently-merged one — are skipped.** The hub's claim ledger records every open PR that references an issue with a closing keyword (`fixes #N`, `closes owner/repo#N`, …) — including PRs from external authors, not just hive agents ([#3792](https://github.com/hivecommons/hive/pull/3792)). Since [#6867](https://github.com/hivecommons/hive/issues/6867) the same scan also covers **recently-merged** PRs: a fix that merged *without* a closing keyword leaves its issue open, and its claim used to vanish the moment the PR left the open set, so the settled issue went straight back to contributors (and agent dispatch) whose only possible verdict was "already resolved on `main`" — measured downstream at ~34% of contributor sessions. Merged claims are graded by the same evidence tiers as open ones and suppress identically; across tiers, evidence wins, so a merged `Fixes #N` outranks an open `Refs #N`. A merged `Refs #N` (or `Part of #N`) is the exception: it never said the issue was done, so the contribute queue does not count it and the issue goes back to contributors for the rest of the work, as it already does for agents ([#7061](https://github.com/hivecommons/hive/issues/7061)). It also ranks below every open PR, so it never hides someone's open PR on the same issue. A claimed issue is silently dropped from the contribute candidate set; if nothing else is admissible the relay receives `task_unavailable` with reason `no_matching_work` (there is no per-issue "claimed by PR #N" message). External claims — like the weaker non-closing `Refs #N` references — once deferred the hive's own agents for a bounded 72h window and then released the issue even while the PR stayed open ([#4929](https://github.com/hivecommons/hive/issues/4929)); before that they never suppressed agent work at all, which let an agent that cannot check for existing PRs re-implement an issue a live PR already covered. That 72h window is gone. Since [#9693](https://github.com/hivecommons/hive/pull/9693) an open external PR suppresses its issue for as long as it stays open; since [#8901](https://github.com/hivecommons/hive/pull/8901) ([#8876](https://github.com/hivecommons/hive/issues/8876)) a non-closing hive `Refs #N` keeps the issue visible with linked-PR context instead, and the weak-deferral timer is no longer called (see the table above). A merged `Refs #N` still releases an epic's remainder, and a red+stale claiming PR the hive has given up repairing (escalated to a human, re-engagement budget spent, or red for the whole re-engagement window — [#16522](https://github.com/hivecommons/hive/issues/16522)) defers nothing; while the reaper is still re-engaging it, the issue stays covered. A claim whose PR can never merge — a draft, or one carrying a `do-not-merge` label — withholds nothing either ([#25907](https://github.com/hivecommons/hive/issues/25907)): the issue is offered again, and a ready open PR on the same issue still wins the ledger slot over such a draft. When the claim came from a worker's `no_work_needed` report that names such a pull request, the report itself is kept and holds the issue back as any other such report does, unless the pull request is a hive task's own unfinished draft in the issue's repository ([#27892](https://github.com/hivecommons/hive/issues/27892)): a draft under a built-in hold label, or under a `do-not-merge` label other than `do-not-merge/work-in-progress`, is not one, so its report stands (hold labels an operator configured are not consulted here), as does the report on a draft that cannot be read. One kind of draft is not offered as fresh work ([#26549](https://github.com/hivecommons/hive/issues/26549)): a draft that a hive task opened on a branch of the managed repository is unfinished work. It is recognised by the hive's identity footer or attribution trailer in its body, on a pull request with no draft-first marker, no hold label and no `do-not-merge` label other than `do-not-merge/work-in-progress`. Once such a draft has gone 30 minutes without an update, the issue is assigned to a relay that can push to the repository, and the task prompt names the draft and its branch and tells the worker to finish that pull request and mark it ready, not to open a second one. The `gh` wrapper lets a relay mark ready only a draft its own login opened; on a draft opened under another login the worker does the missing work, posts the results and what is owed in a comment, and reports `blocked` for a person to mark it ready. Until then nobody is assigned the issue, and a relay that cannot push there is never assigned it. A draft on a contributor's fork is never handed out this way, but it withholds its issue in two cases ([#27620](https://github.com/hivecommons/hive/issues/27620)): while a worker finishes the draft from the fix queue, whoever opened it (a ready pull request parked under a `do-not-merge` label withholds its issue the same way), and, for a hive task's draft that is not labelled `needs-human`, while the hive may still take the draft over. That second hold lasts for the longest adoption wait, with the offline wait counted twice because a heartbeat can extend it once, plus 30 minutes after the draft's last update, and ends at the latest 24 hours after the draft was opened (later only when the adoption waits are set longer than that), however often its author updates it. The worker that was told to finish the draft is credited with that pull request, whoever opened it, once it is no longer a draft. An open external PR that has gone quiet is surfaced, not released: with `governor.labels.stage.abandon_after` set, an issue whose covering PR is flagged abandoned is withheld as `covering_pr_stalled` until a person closes or takes over the PR.
- **A `no_work_needed` verdict's citation becomes a verified claim.** The merged-PR scan above only sees PRs that *reference* the issue; a fix that landed without mentioning it is invisible, and on one hosted spoke 5 of 7 tasks on a contributor ended `no_work_needed` re-discovering settlements the previous agent had already found ([#7871](https://github.com/hivecommons/hive/issues/7871)). The agent does name what settled the issue in its `verdict_reason` ("already merged via #532", "covered by merged PR #867", "already in upstream/main (e6d3de3)"), so the hub now parses that reason for `#N`, `owner/repo#N`, pull URLs and 7–40 hex SHAs (the task's own issue number excluded, at most six candidates), checks each against GitHub, and records the **first that holds up** in the same claim ledger, exactly as the scan would have: a PR merged into the task repo *before the task was dispatched* — or a commit reachable from the default branch — is a strong merged claim; an open PR in the task repo by someone else is a weak external claim — *someone else* is enforced: the hub compares the PR's author to the reporting contributor's GitHub login (case-insensitively) and drops a self-authored open PR, so the least-trusted write path cannot defer an issue by citing its own unrelated PR ([#7890](https://github.com/hivecommons/hive/issues/7890)); a merged PR is a fact whoever authored it. The text alone is never trusted: a reference the API cannot confirm (wrong repo, closed-unmerged, not on `main`, merged after dispatch, or simply fabricated) records nothing and today's cooldown applies. What the API check does *not* establish is relevance: a real but unrelated ref passes, since a settling PR by definition never referenced the issue. For a merged PR or commit that residual is bounded by the settled-claim rules in the next point; for an open PR the claim lives only while the cited PR is open, like any external PR claim ([#9693](https://github.com/hivecommons/hive/pull/9693)), and is released when that PR closes or merges. Verdict-recovered claims carry `source: "verdict"`. One citing a merged PR or a commit is settled evidence and is kept like a merged claim (see the next point). One citing an **open** PR is not settled, because nothing has landed: it is a weak external claim that withholds the issue while that PR stays open, as any open external PR does. The PR never referenced the issue, so the scan cannot re-find the claim; instead each scan checks the PR number against the open-PR listing it already pages through (no extra API call), keeps the claim while the PR is listed open, and releases it on the first complete listing without it. If the PR closed unmerged, the issue is back up for work. If it merged, the open-PR claim is released all the same and is never turned into a merged claim, because a PR that merged after the task was dispatched does not qualify as a settling PR. When the merged PR references the issue, the scan's own merged claim covers the issue; when it does not, the issue is released and the next verdict decides, citing the now-merged PR. A repo whose listing failed or hit the page cap leaves the claim on the 72h TTL from its last confirmation ([#7871](https://github.com/hivecommons/hive/issues/7871)). Before this, an open-PR verdict claim counted as settled: it outlived its PR closing unmerged and, after 7 days, was withheld as `merged_claim_stale` with "citing merged PR". Stored claims of that shape are re-checked on the next scan with no migration. Stronger live evidence for the issue still replaces any verdict claim. The check runs on its own goroutine, detached by the task-completion handler (itself on the connection's per-connection worker, not the read goroutine, since [#26207](https://github.com/hivecommons/hive/issues/26207)), and requires a wired claim ledger and GitHub client; a hive without either behaves as before.
- **A closing keyword written as prose counts.** The claim parser used to require GitHub's own trailer shape, `keyword #N` (optionally with a colon), so a merged PR whose body read *"Resolves architect issue #1232 (first incremental step)"* produced **no claim at all** ([#7995](https://github.com/hivecommons/hive/issues/7995)). Since that issue the closing tier accepts the same bounded run of prose the non-closing reference tier already did — at most 40 characters, no `.`, newline or `#` — so `Resolves architect issue #1232` and `Fixes the bug in #12` are closing claims. GitHub will still not auto-close on those, and hive does not pretend it will: a claim here is about whether the **work landed**, and a merged PR that says it resolves an issue is the strongest evidence the hub gets, so it suppresses rather than being released for re-verification after every merge. The prose gap must begin with a space or tab, which is what keeps a Conventional Commits type prefix (`fix:`, `fix(scope):`) from claiming the first issue number in a title. The closing tier remains single-issue, matching GitHub's one-keyword-per-number rule; only the reference tier reads lists. One shape never reaches that tier ([#29126](https://github.com/hivecommons/hive/issues/29126)): a closing keyword that names a close only as a condition or a rejected option — "to choose option A …, close #N", "Option A: close #N", "if …, this would close #N" — is stripped (with a full stop planted in its place, so no earlier keyword can bridge the prose gap to the reference it keeps) and arms no claim at all, while GitHub still closes on the words, so the merge gates refuse such a body with `closing-contradiction:#N` instead of letting it close an issue the PR means to leave open.
- **A merged fix does not expire on a clock.** A strong claim from a merged PR — or a verified `no_work_needed` verdict — used to leave the ledger 72 hours after the merge, because the settle scan looks back 72h and the ledger TTL matched it. The PR was still merged; only the clock had moved. So the issue went straight back into the offer pool, an agent re-verified "already fixed on main", and the verdict claim it left sat on the same 72h clock — one wasted task cycle every three days for as long as nobody closed the issue ([#8003](https://github.com/hivecommons/hive/issues/8003): projectbluefin/chairlift#55, fixed by #133, re-offered three times with two "please close" agent comments on it). Settled claims are now carried forward across scans for as long as the issue stays open — the 30-day retention bound counts from the last enumeration pass that listed the issue as open, not from the merge, so it only prunes claims whose issue has since closed ([#11580](https://github.com/hivecommons/hive/issues/11580)); a merged *weak* claim (a `Refs #N`, or an external author's PR) is not — it never asserted it finished the issue, and is still released with context as before. And because the hold has by then outlasted every automatic bound, for the first 7 days the contribute queue withholds it as `merged_pr_claim` ("Fixed by merged PR #N ...; waiting for the issue to be closed"), and after **7 days** under `merged_claim_stale`, whose prose is the question a maintainer has to answer: *Fixed by merged PR #133 4 days ago; the issue is still open — close it or say what remains.*

</details>

- **An issue that keeps consuming pull requests is withheld for a maintainer.** The claim ledger answers "is somebody on this right now?"; it could not answer "has this issue already cost seven pull requests?" ([#7995](https://github.com/hivecommons/hive/issues/7995)). projectbluefin/documentation#1232 — an incremental architecture issue — went three merged and four closed PRs deep and was still NEXT UP: every cycle an agent found remaining work, shipped the next slice, and the issue came back after the merge, because only a human can decide that an incremental issue is *done*. So the same two PR listings the claim scan already pages through now also feed a cumulative **churn history**: which pull requests have been observed against each issue, and how each one ended. A closed-without-merge PR still claims nothing — the issue stays released for work — it only counts. Once an issue reaches **2 merged** or **2 closed-unmerged** pull requests, the contribute queue stops offering it and withholds it with reason `issue_churn`, on the same operator-visible Withheld surface as an open-PR claim, carrying the counts and the PR numbers a maintainer needs in order to answer the question. Nothing is closed, commented on, or relabelled by the guard. It lapses on its own: records age out 14 days after a pull request was last seen (deliberately longer than the 72h settle scan, because the pattern plays out over a week or more), and a maintainer who has triaged the issue can clear the guard immediately by adding the label `hive: churn-triaged`.
- **An issue somebody has *claimed* is not offered — and a clanker already on it is pulled off when a higher rank claims it.** The PR-claim ledger above only knows about work that has reached a pull request. Since [#8380](https://github.com/hivecommons/hive/issues/8380) the hub also keeps a **worker-claim ledger**: who is on an issue *right now*, ranked **human > agent > contributor > external**. A person claims from the terminal (`hivectl claim owner/repo#N`) or the API (`POST /api/claims/{owner}/{repo}/{number}`); a governor kick *lists* each issue it hands one of the hive's own agents — no GitHub comment, no claim, and no hold on your session: the issue stays on offer to every worker, and only other agents' kicks leave it out for up to 30 minutes — and the hub records the **agent** claim on the agent's first start signal on that issue (its own comment, label or claim request through `hive-open-issue`, or a `hive-open-pr` request naming it; [#10527](https://github.com/hivecommons/hive/issues/10527) — a comment that is an explicit *deferral* (see the [recognized forms](hive-open-issue.md#comment)) is posted but records no claim, so a parked issue is not shown in progress for two hours after its blocker lands; [#12387](https://github.com/hivecommons/hive/issues/12387)); and the relay records a **contributor** claim for your session the moment it leases you a task, releasing it when the task completes, is abandoned, is yanked or its lease expires. `selectTask` excludes every issue any holder claims — the asking contributor's own included ([#29114](https://github.com/hivecommons/hive/issues/29114)) — exactly as it excludes leased items, and the scheduler withholds them from kicks under *In Flight*. Precedence is enforced on write: a higher rank **takes over** and the displaced holder is told to stop — for a relay session that means the hub yanks that one task (`task_revoke`, generation bumped so a late completion is fenced) and hands the session its next admissible item in the same call, leaving your other sessions alone; for an agent or an external bot it means a `🔁` comment addressed to it plus a `preempted:<login>` label on the issue. Same rank warns unless forced; a lower rank is refused. Claims lapse on a per-kind TTL (`claims.human_ttl_s` 4h, `agent_ttl_s` 2h, `contributor_ttl_s` 15m — the relay lease length — capped by `max_ttl_s` 24h) and `claims.enabled: false` turns the whole mechanism off. Every transition is mirrored onto the issue as a comment carrying a `<!-- hive:claim who=… kind=… until=… -->` marker (or `<!-- hive:preempt target=… by=… -->` on takeover) and a `claimed` label, so a relay that only reads GitHub can still see it was preempted.
- **A claim on a failing PR is a rework call with a deadline.** When the PR covering a claimed issue has failed CI or had changes requested at its current head (stage 071 or 072), the hub offers the rework back to the claim holder and gives it `hub.rework_accept_window_s` seconds to take it. The default is `60`. The accepted range is `15` to `600`: a value outside it, or a negative one, is refused when the config loads, and a value that slips past is clamped at runtime. `0` turns the rule off, and leaving the key unset keeps the default. The same value is the grace after which an unleased fix-queue dispatch stops holding the takeover gates (Adopt now, Reroute, Release to the fix queue), so `0` also moves that grace from 60s to the 15-minute lease TTL. A holder accepts by renewing or re-claiming the item (a person's `POST /api/claims/{owner}/{repo}/{number}`, or a relay or agent claim for it). The hub's own upkeep does not count: the lease renewal that rides each progress, park and pause message, and the PR-held re-hold, are ignored, so staying connected is not acceptance. When the window ends with no acceptance the hub releases that exact claim revision, whether or not the holder is online, and the item goes back to the ready pool. A renewal that lands first wins. A conflicting head, a DCO repair, a pending check or a healthy head is not a rework call. The rule covers people, agents and contributors, not external bots. `GET /api/claims` lists each open call with the time left, and `rework_unclaimed_total` counts the releases.
- **Do not use one expiry rule for all claims.** The current table distinguishes PR evidence, settled retention, and worker TTLs. The resident-agent red+stale valve applies to open PRs, never merged ones; it is not an unconditional contributor-queue override.
- **A repository the App cannot mint a token for is excluded, not fatal.** Since C4 the `task_assign` token is scoped to the chosen item's repository — the declared fix repository when the issue routes its fix to another managed repository ([#28829](https://github.com/hivecommons/hive/issues/28829), still exactly one repository) — so GitHub's `422 There is at least one repository that does not exist or is not accessible to the parent installation` means *that repo* — renamed, deleted, or removed from the installation — and nothing about the tier or the App key. It used to fail the whole selection with `token_mint_failed`, and because selection is deterministic the same doomed item was chosen on every 30 s retry: one stale entry in the project repo list (a renamed repo) wedged a hive for every contributor while `actionable_items` sat at 19 ([#7869](https://github.com/hivecommons/hive/issues/7869)). Now the claim is rolled back, the repo is excluded from selection for `mintFailureRepoCooldown` (10 min, so the fleet is not re-discovering it every retry, but the operator's fix takes effect without a restart), and the *same* call selects again from the remaining candidates (bounded at three such skips). If nothing else is admissible the reason is `repo_unmintable` rather than `no_matching_work` or `token_mint_failed`, and the hub log names the repo with a pointer at the repo list. Non-repo mint failures (5xx, bad key, an unaccepted permission) keep the `token_mint_failed` contract and exclude nothing — they would recur for any candidate.
- **An App with no installation says so.** When `github.installation_id` is `0` — the App is not installed on the hive's org, or discovery never found it — no token can be minted for any repository. The hub answers `task_unavailable` with reason `app_not_installed` and a `message` naming the org and the App install link, without calling GitHub and without excluding any repo ([#14002](https://github.com/hivecommons/hive/issues/14002)). Before this, GitHub's 404 for installation `0` was read as a repo-scope failure and contributors saw `repo_unmintable`, which points at the repo list rather than the missing installation. The relay prints the message under the reason line; the fix is the operator's (install the App on the org), never the contributor's.

## Contributor repository scope

**Wire protocol reference for relay implementers.** For choosing repositories as a contributor, use the earlier [repository-scope setup](#contributor-repository-scope); the frames below are not commands to paste into a shell.

A contributor can narrow which of a hive's repositories it is offered work from ([#12805](https://github.com/hivecommons/hive/issues/12805), part of RFC [#12570](https://github.com/hivecommons/hive/issues/12570) §4). The scope can only **narrow**: disabled repos, holds, cooldowns, claims, trust tiers, model filters, quotas and task-token scoping all still run unchanged, so eligible work is the intersection of operator admission and the contributor's scope.

- **Discovery.** `GET /api/contribute/repositories` (public, unauthenticated, like `/api/contribute/status`) lists the contribution-eligible repositories — the hive's monitored GitHub repos, and Forgejo repos with a per-repository contributor audience and an HTTPS `forge_url`, minus `hub.disabled_repos`, with the same matching rule selection uses. GitLab and Gitea repositories, and Forgejo repositories without that credential, are excluded:

  ```json
  {"repositories":[{"id":"github/github.com/org/name","forge":"github","host":"github.com","full_name":"org/name"}],"generated_at":"2026-10-17T19:00:00Z"}
  ```

  `id` is the canonical, lower-cased `{forge}/{host}/{owner}/{name}`. For a GitHub repository the forge is `github` and the host is the hive's configured GitHub host (`github.com` by default); for a Forgejo repository the forge is `forgejo` and the host is that repository's `forge_url` host (for example `forgejo/code.example/org/name`).
- **Scope.** After `auth_ok`, the relay sends `{"type":"repo_scope","scope_version":N,"mode":"selected","repositories":["github/github.com/org/a", …]}`. `scope_version` is a positive integer the relay increments on every change. `mode:"all"` — or never sending `repo_scope` — keeps today's unrestricted behaviour.
- **Acknowledgement.** The hub answers `{"type":"repo_scope_ack","scope_version":N,"accepted":true,"mode":"selected","unknown":[…]}`. `unknown` lists well-formed ids this hive does not offer; they are kept but never match. A malformed scope (non-positive version, unknown mode, more than 1000 ids, or an id that is not four non-empty `/`-separated segments) is answered with `accepted:false` and a `reason` (`invalid_scope_version`, `invalid_mode`, `too_many_repositories`, `invalid_repository_id`). The hub then **fails closed**: the connection is served nothing — `task_unavailable` with reason `repo_scope_invalid` — until a valid scope is acknowledged.
- **Version fencing.** `ready` may carry `scope_version`. The hub selects only when it equals the acknowledged version; otherwise it answers `task_unavailable` with reason `no_selected_work` and the relay waits for its `repo_scope_ack`. This closes the race where a relay reloads its scope while a `ready` is in flight.
- **Filtering.** Repositories outside an acknowledged `selected` scope are skipped while candidates are collected — before any lease is taken or task token minted — so an out-of-scope item is never leased for this connection and stays available to other contributors. A restricted contributor is therefore served its selected lower-priority work instead of being offered the hive's top out-of-scope item. When nothing admissible remains inside the scope, the reason is `no_selected_work` rather than `no_matching_work`. Queued fix-pr tasks for the contributor's own red PRs are not scope-filtered. The hub owns offering fix-pr for the contributor's own PRs regardless of scope; the relay owns applying the contributor's current selection, and declines an out-of-scope fix-pr with `out_of_contributor_scope`, which the hub treats like any other scope decline.
- **Assignment identity.** Every `task_assign` (issue and fix-pr) carries `forge` and `host` beside `repo`, taken from the same source as the advertised ids (`github` with the hive's configured GitHub host, or `forgejo` with the repository's `forge_url` host), so a relay can build the full `forge/host/owner/name` id without inferring it from the URL. Forgejo assignments also carry `forge_url` (the HTTPS forge root) and `forge_login` (the Forgejo user the task credential acts as: the shared `contributor_login`, or the contributor's own login from `forgejo.integration.contributor_identities`; the relay credits a PR to the task only when that user opened it from `hive-task/<task id>`). All are optional and omitted by older hubs.
- **Decline.** If an out-of-scope offer still arrives (for example a scope change racing an assignment), the relay sends `task_declined` with `reason: "out_of_contributor_scope"` before the credential is delivered. The hub revokes the lease, clears the release cooldown and hands back the hourly/daily rate-window slot, so the decline books no failure, streak or cooldown and consumes no allowance. Like the quota-preflight decline, it is honoured only while the credential is still withheld, i.e. when the relay also advertises `quota_preflight_v1` or the hive requires explicit acceptance.

### Protocol compatibility

Repository scope is negotiated on the capability token `repo_scope_v1`, which the hub advertises in `auth_ok.server_capabilities`. The protocol version is **not** bumped: every field is optional, so a relay should send `repo_scope` only to a hub that advertises the token. An old relay never sends one and is served exactly as before; an old hub ignores the unknown `repo_scope` frame and the `ready.scope_version` field, so a new relay that sees no `repo_scope_v1` must assume an unrestricted hub.

## Capability declaration (DECLARE)

Since protocol 1.2 the relay self-reports coarse client facts on connect — container runtime (docker/podman/none), OS/arch, agent CLI version, relay protocol version, and credential *type* (app/pat/oauth; never the credential itself). A krun launch also declares the isolation class (`isolation_class: microvm-krun`), which the launcher passes in as `HIVE_ISOLATION_CLASS`; the relay never detects it, and without it nothing is declared (#12200). The hub records these and shows them on the Operations tab as a `declares: …` line inside the card's collapsed **Relay details**. The relay also declares `can_update_workflows` when it can read its token's scopes at start: `false` for a classic token without the `workflow` scope, shown as `workflow scope: missing` on that line and as "Token lacks the workflow scope" on the Contributors card (`can_update_workflows` on `GET /api/contributors`). It plays no part in which issues a relay is offered ([#23930](https://github.com/hivecommons/hive/issues/23930)). It does route one kind of fix: once a lent worker has reported that the fix for a PR's head changes a workflow file (see the lent push keys above), a relay that declared `false` is not offered that fix to push with its own login and does not count as a connected worker that could, so on a simple-workflow hive with no other such worker the fix leaves the queue and the owner is asked ([#28151](https://github.com/hivecommons/hive/issues/28151)). A relay that does not declare the field, for example one with a fine-grained token, is not ruled out by it.

Declarations are **untrusted hints, not authorization**: server-side policy still governs everything a contributor may do. The container runtime, OS, architecture, credential type and CLI backend do steer task selection — a task that requires one of them is skipped for a client whose declaration contradicts it (`ContributorCanRunTask`), while an undeclared field always fits. Unlike those, the isolation class is **display-only**: task selection and admission never read it. Empty declarations render nothing, and older relays that don't declare behave exactly as before.

**How each fact is obtained.** All of it is probed once at relay startup, before the first hub connection, and cached for the life of the process — nothing here runs during the handshake. The container runtime is a `command -v docker || command -v podman` presence check. The agent CLI version comes from running the resolved backend binary with `--version` (the same binary `backends.conf` maps your `AGENT_BACKEND` to, so `litellm` reports the `claude` CLI's version), with stdin closed and a short timeout. Every probe is best-effort: if the binary is missing, the flag is unsupported, or the call times out, that one field is simply **omitted**, which reads as unknown. Declaring nothing is always a valid answer and never costs you work.

**Both sides bound it.** The relay reduces a CLI's output to one short printable line — CLIs append update nudges and colour escapes — and the hub independently truncates every declared field to 64 characters and strips control characters when it stores them. A declaration is unverified client text, so the hub does not rely on the client having limited it. Sanitizing never rejects: an over-long or messy declaration still authenticates and still receives work, it just cannot spill past its field on the Operations row.

### Failure attribution

The same DECLARE rule applies to failures. A `task_failed` may carry an optional `failure_kind`:

| `failure_kind` | Meaning |
|---|---|
| `environment` | This client's own runtime could not run the work — the agent CLI never started or crashed, the backend has no headless mode. The work item itself is unjudged. |
| `task` | The work was attempted and failed on its merits. |
| *(absent)* | Normalized to `unspecified`. This is what every relay written before protocol 1.2 sends, and it is treated exactly as it is today. |

The hub records the reason and kind on the connection and shows the most recent one on the Operations tab, so an operator can tell "this client cannot run the work" from "the agent got the work wrong" instead of inferring it from a tmux tail.

The shipped relay declares `environment` only where the cause is unambiguous (CLI never became ready, CLI process died, backend has no headless mode) and omits the field everywhere else — an honest `unspecified` is better than a guess, because operators read this to attribute failures.

**The kind changes nothing about dispatch.** It is self-reported, so acting on it would be routing on a value the client controls. The work item's failure cooldown and quarantine weight (#2435) are never computed from the declared kind. That separation is pinned by tests (`TestSelectionPathsDoNotReadFailureKind`, `TestRecordTaskFailure_IgnoresFailureKind`).

The failure *reason* is acted on in exactly two cases, and both are bounded because they can only cost the relay that sent the reason. A fork push failure holds that contributor out of one repository, at once when the reason carries workflow-scope evidence and on the second report within 24 hours when it does not (see [Held: that repository, for that contributor](#a-blocked-verdict-is-held-for-the-full-cooldown-and-marked-on-the-issue)); the report that books the hold gives the issue the ten-minute release cooldown instead of a counted failure, and a report that books none leaves the issue's cooldown booked as usual. A provider-quota refusal holds that contributor out of all work for at least fifteen minutes, and the issue gets the ten-minute release cooldown instead of a counted failure (see [The hub holds a contributor whose provider is out of quota](#the-hub-holds-a-contributor-whose-provider-is-out-of-quota)). The old worry, that a relay could keep an issue permanently hot by labelling its failures, does not apply to either: wording a failure as quota takes the sender out of the queue and wording it as a refused push takes the sender out of the repository, the issue still waits its ten minutes before anyone is offered it, and what the sender avoids is only the quarantine count, at the price of doing no work at all.

Whether the hub should ever *act* on client declarations — the ROUTE half of [#2547](https://github.com/hivecommons/hive/issues/2547) — remains an open maintainer decision, and needs task-side requirements metadata that does not exist yet.

### Token usage

The terminal `task_complete` / `task_failed` frames may carry an optional `usage` object with the per-role token counts of the run ([#22331](https://github.com/hivecommons/hive/issues/22331), [#22349](https://github.com/hivecommons/hive/issues/22349)):

```json
"usage": {
  "executor":  {"input_tokens": 1000, "output_tokens": 100, "cache_read_tokens": 20, "cache_write_tokens": 10},
  "prewalk":   {"input_tokens": 200},
  "advisor":   {"input_tokens": 50}
}
```

Each role is omitted when the backend's transcript exposed no token fields for it, and the whole object is omitted for backends with no usage reader and for runs whose start time is unknown. The shipped relay reads the counts from the same local session transcripts model auto-detection uses (the claude projects tree, omp's sessions and its `__advisor.jsonl` sidecar), summing only the turns written since the task was assigned, and sends nothing but the token-count fields - never prompt text, never cost, which the hub derives from its own price tables where it renders it.

The hub bounds the object on receipt: only the three role keys are kept, and a field survives only as a non-negative integer within a fixed ceiling. Unknown roles, negative, fractional, non-numeric or absurd values are dropped without failing the frame. A run that reports no usage is stored without the field and reads as *unknown* everywhere it is shown, never as a measured zero, so the effective-models token columns (`median_tokens_per_run`, `cost_per_merged_pr_usd`, each split by role, with `usage_known_runs` and `usage_coverage`) can say how much of a row's history actually reported usage. The hub also derives the per-role totals (`token_usage`) from the detailed report at the record boundary, which feeds `tokens_per_merged_pr` and the `rank_by=cost` composite.

### Models used

The task frames (`task_progress` and the terminal `task_complete` / `task_failed`) may also carry an optional `models_used` array with every model the task's own session records show the run used ([#25038](https://github.com/hivecommons/hive/issues/25038)):

```json
"models_used": [
  {"model": "anthropic/claude-opus-5", "turns": 42, "tokens": 51000},
  {"model": "anthropic/claude-haiku-5", "turns": 14, "tokens": 9000, "subagent_turns": 14}
]
```

Each row names one model with its assistant-turn count, the output tokens those turns recorded, and — when the turns ran in a subagent transcript — the subagent turn count. For the `claude` and `litellm` backends the relay reads the task's own Claude Code session (the same session binding as the model, usage and effort reads, [#25107](https://github.com/hivecommons/hive/issues/25107)) plus the subagent transcripts under that session's `subagents/` directory, counting only turns written since the task began. The reported `model` itself stays the main thread's model; `models_used` only says what else worked on the task, so a run that launches subagents on other models is credited to its main model and shows the breakdown beside it. Backends whose local records expose no per-turn models, and runs whose start time is unknown, omit the field.

The hub bounds the array on receipt: model names are bounded like every capability field, a row survives only with a model and a positive turn count, and at most eight rows are kept, most turns first. It stores the breakdown on each run record (so the run history shows it) and aggregates the turn counts per ranked model row, marking a row whose runs spent a large share of their recorded turns on other models; the score and every rate keep crediting the row's model alone.

### A PR the agent researched is not a PR it opened

`pr_url` on `task_complete` tells the hub whether work shipped, which picks the issue's cooldown. It comes from a regex over the agent's recent pane output — and a regex cannot tell a PR the agent **opened** from one it merely **read about**. `gh pr list` and `gh issue view --comments` both render full URLs, so an agent researching prior art prints plenty of the latter.

When that happened, two things went wrong at once ([#6662](https://github.com/hivecommons/hive/issues/6662)): the contributor was credited with somebody else's PR, and — the serious half — the `prURL ? null : verdict` precedence **discarded a correct `no_work_needed` verdict**.

That precedence was justified as "a visible PR contradicts 'nothing shippable'". True of a PR this task opened; exactly inverted for a PR a maintainer merged a month ago, where the PR is the evidence that makes the verdict *correct*. And that is [#3987](https://github.com/hivecommons/hive/issues/3987)'s target population by construction — its own step 1 is "an issue's shippable parts land across several PRs referencing it; those PRs merge" — so the very evidence that makes `no_work_needed` right was what discarded it. The issue was then booked as shipped and re-entered the offer pool when no merge materialised: the [#2547](https://github.com/hivecommons/hive/issues/2547) loop #3987 exists to close.

Measured over one 45-minute container session: **3 of 10 completions** attributed a third party's already-merged PR to the contributor and lost a correct verdict. Which tasks landed in that 3 came down to whether the agent happened to print a bare `#1103` — which the regex does not match, so the verdict survived — or a full URL.

A scraped URL is now a **candidate**, not a conclusion. It is checked against GitHub (`gh pr view --json author,createdAt,mergedAt`) and the answer is three-way:

- **Refuted** — merged or created before the task started, or authored by somebody else. Not our work: dropped from `pr_url`, and the verdict stands. The merged-before-start check alone catches all three observed cases, and it needs no identity, so a relay whose `HIVE_CONTRIBUTOR_USERNAME` is unset is still protected. Timestamp comparisons carry a few minutes of slack, because `taskAssignedAt` is the contributor's clock and GitHub's timestamps are GitHub's; the misattributions are off by weeks. A candidate GitHub says does not exist is refuted too; see *A pull request that does not exist* below.
- **Confirmed** — opened by this contributor during this task. Reported, and it suppresses a `no_work_needed` claim exactly as before.
- **Unverified** — the lookup could not be made: `gh` missing, offline, rate-limited, not signed in, or timed out. Still reported as a best-effort audit trail, because dropping it would start losing real PRs ([#6667](https://github.com/hivecommons/hive/issues/6667) is that failure read in the opposite direction) — but it no longer silently outranks the agent's own sentinel. A regex hit on scrollback prose is much weaker evidence than a line the agent deliberately printed.

The cross-repo fallback is also gone. It returned the first PR URL in *any* repo when nothing matched the task's repo, reasoning that an approximate audit trail beats none. For a value the hub books cooldowns on, an approximate one is a wrong one, and a PR in a different repository cannot be the PR for this task's issue.

**A refutation is a verdict on one URL, not on the pane** ([#7789](https://github.com/hivecommons/hive/issues/7789)). The check above originally ran on the *first* PR URL found top-down and stopped at a refutation — so an agent that read an older PR before opening its own (the task prompt tells it to look for prior PRs first) had the researched PR examined, refuted, and the walk ended there; the PR it actually shipped, lower on the pane, was never looked at, and the task was booked `verdict=idle` with no `pr_url`. Observed live when utah#131 shipped utah#205 with utah#133 cited above it — and [#7759](https://github.com/hivecommons/hive/issues/7759) makes the shape routine, since a `no_work_needed` verdict cites prior PRs by construction and the advisor can turn it into a shipped PR in the same pane. The relay now collects every distinct PR URL for the task's repo (`detectPRURLs()`), ranked by how likely each is to be the agent's own — a URL on a `HIVE_VERDICT` line first, newest verdict first, then everything else newest-printed first — and verifies them in that order until one is not refuted. Each refuted candidate is still logged as before. An *unverified* answer ends the walk (if `gh` could not answer for one it cannot answer for the next, and each attempt is a blocking call), so an offline `gh` still costs one lookup and reports the top-ranked candidate. At most `PR_ATTRIBUTION_MAX_LOOKUPS` (8) candidates are queried per completion; the ranking puts the agent's own PR at the front, so the cap is a backstop against a pane that rendered `gh pr view` for a dozen prior PRs, and it warns when it leaves candidates unchecked.

**A pull request that does not exist.** The relay turns `PR #N` on a verdict line into `https://github.com/<task repo>/pull/N` ([#7862](https://github.com/hivecommons/hive/issues/7862)). When the agent was citing a pull request in *another* repository by its number, that URL names nothing. The relay used to discard `gh`'s error output and treat every failed lookup as *unverified*, so it reported the URL anyway. Observed on four tasks: a task in `org/repo-a` reported `org/repo-a/pull/1739` where 1739 was a pull request in `org/common`, and the next task, in `org/repo-b`, reported `org/repo-b/pull/1739` off the same number. The hub's own lookup answered 404 each time and booked the completion idle as `relay reported a pull request the hub could not verify: github lookup failed`. A completion that reports a pull request sends no idle reason, so that was all the record said, and what the agent had printed (that its push was rejected) was not on the hub at all.

The relay now reads `gh`'s error output and tells the two kinds of failure apart (`prLookupSaysNotFound()` in `bin/contributor-relay.js`):

- **GitHub says there is no such pull request.** The candidate is refuted with the reason `no such pull request in <repo>`, and the walk moves on to the next candidate. If none survives, no `pr_url` is sent and the agent's verdict and reason reach the hub as it printed them. A `complete` that claimed a pull request then gets the one follow-up described under *A `complete` with no PR behind it* below.
- **Anything else.** Still *unverified*, and reported as before.

What counts as "no such pull request" is kept narrow, because refuting a real pull request costs the contributor its credit, while leaving a missing one unverified only keeps the old behaviour:

| `gh` printed | Read as |
|---|---|
| `GraphQL: Could not resolve to a PullRequest with the number of N. (repository.pullRequest)` (what `gh pr view <url>` prints, checked with gh 2.106.0) | no such pull request |
| `GraphQL: Could not resolve to a Repository ...`, or any `HTTP 404` (the pull request's own API path included) | unverified: GitHub gives the same answer for a repository the token cannot see |
| `no pull requests found ...` | unverified: `gh` prints it for a lookup by branch, not by URL |
| Rate limit, `HTTP 401` / `HTTP 403`, a network error, a timeout, `gh: command not found` | unverified |

The lookup is still one `gh pr view` with a 20-second limit, and a failure never fails the task. The error text is only logged, on one line, with tokens masked, and cut at 200 characters.

A hub cannot repair this for an older relay. It keeps whatever reason the relay sent (see *A relay that drops an issue says why*), but an older relay that reports a pull request for a `complete` sends none. Upgrading the relay is the fix.

### The completion contract: a verdict is a claim; the ledger books what the evidence supports

The sections that follow each closed one hole in the same place — a `HIVE_VERDICT` line is free-text prose from the agent, and the hub used to book ledger outcomes from it as if it were fact. [#7864](https://github.com/hivecommons/hive/issues/7864) names the cross-cutting rule those fixes share, so the next weak-model failure mode (a fabricated PR URL, a hallucinated `no_work_needed`) is judged against a stated contract rather than patched in isolation:

**A `complete` verdict is a claim. The ledger books what the evidence supports — never the sentence.**

Evidence, strongest first, and what each buys:

| Evidence | Where it is checked | What the ledger books |
|---|---|---|
| A PR URL for the task's repo that GitHub confirms exists and is not refuted (`resolveTaskPR()` → hub `verifyReportedPRDetail`) | relay + hub | Full completion: `TasksCompleted++`, `TasksWithPR++`, with-PR cooldown. The only evidence that is not self-reported. A candidate GitHub says does not exist is refuted on the relay and never sent. If the hub's own GitHub lookup fails, the completion is booked without the PR; see *When the hub cannot look the PR up* below the table. |
| A `no_work_needed` verdict whose reason cites a settling PR or commit that GitHub confirms ([#7871](https://github.com/hivecommons/hive/issues/7871), [#8477](https://github.com/hivecommons/hive/issues/8477)) | hub, async after booking | `no_work_needed` completion plus a **verified** claim-ledger entry on the issue — the citation becomes a real claim, not prose. If the relay marks it `verdict_reason_kind: "already_done"` with `evidence: {"pr": 123}` (or old relay text conservatively matches "merged PR #123" / "already fixed"), the hub comments, applies `contribute_already_done_label` (default `hive/already-done`), and closes as completed when the PR is verified merged on the default branch. Human-filed bugs close by default unless `hive: needs-confirmation` or `issues.reporter_confirmation` opted into reporter verification. **An issue with an open sub-issue is the exception:** a parent is not done because a merged PR is cited for it, so the hub records no claim, applies neither `hive/likely-done` nor `contribute_already_done_label`, posts no comment and does not close it; it logs `parent has open sub-issues; not marking done` once, and the `no_work_needed` offer hold stays in force. The enumeration's sub-issue count decides when it shows an open one; otherwise the hub re-reads the issue from GitHub first, and a failed re-read also writes nothing. |
| A `no_work_needed` verdict with no verifiable citation ([#3987](https://github.com/hivecommons/hive/issues/3987)) | hub | `no_work_needed` completion; offer-pool suppression until newer activity or the window ends. If it was marked already-done but cited nothing or verification failed, the issue gets a comment saying the contributor *reports* it may already be resolved with no verifiable PR or commit (retried on a later pass, like the label removal, when GitHub fails it, but only while the hold it announces is still in force), no `contribute_already_done_label` is applied, the run is marked `already-done-unverified`, and the longer `contribute_already_done_hold_days` window is used. A retried removal or comment does not count as the newer activity that lifts the hold, but activity by anyone else before the retry still does. |
| A `blocked` verdict — nothing in the repo can move until something outside it lands ([#7924](https://github.com/hivecommons/hive/issues/7924)) | hub + relay | `blocked` completion: the **full with-PR cooldown** at once (not the 4h ladder), a marked ledger row carrying the reason, no settle attempt from it. The relay, with the task credential, applies the repo's `blocked` label so the admission gate holds the issue while the item the verdict names is still open ([#29179](https://github.com/hivecommons/hive/issues/29179)): the hub records the named blocker and the gate reads whether it is still open from GitHub before every claim, so the hold lifts by itself when that item closes. A closed, missing, self-related, own-fix or cyclic blocker is refused instead, and the standing blocked verdict is cleared on the websocket path; a reason that also names a person's or owner's action keeps the owner-question route. A verdict naming nothing resolvable holds nothing — to keep workers off an issue outright, use `hold`. |
| A `wrong_base` verdict naming a `vN` branch that GitHub confirms exists ([#13146](https://github.com/hivecommons/hive/issues/13146)) | hub | Short cooldown plus durable routing memory; the issue remains offerable and its next prompt bases and targets the validated branch. No settlement scan, `hive/already-done`, or close path. A missing/unverifiable branch becomes a central-stage-engine `Parked` fact and a one-line `stage/045-needs-decision` note quoting the agent's reason. Offered only to tasks with a declared `vN` base. |
| A PR-less `complete` from a relay that said how it decided (`completion_signal` = `verdict` or `chrome_idle`; [#6723](https://github.com/hivecommons/hive/issues/6723), [#7862](https://github.com/hivecommons/hive/issues/7862)) | hub `isEvidenceLessCompletion` | **Evidence-less**: no escalation, no `TasksCompleted++`. From a known contributor it is booked like `task_failed`: the 10-minute hold, one step toward quarantine, and that contributor's reclaim cooldown (see *One contributor's idle drop holds the issue from that contributor* below). Otherwise the flat `completedNoPRCooldownHours` cooldown. |
| A PR-less `complete` with `completion_signal` = `unknown` (a relay predating [#5376](https://github.com/hivecommons/hive/issues/5376), or the headless path) | hub | Booked as a completion — the deliberate compatibility exception: the hub changes behaviour only for a relay that has told it how the task ended. Upgrading the relay closes it. |

**When the hub cannot look the PR up.** The hub's check is one REST read of the reported pull request (`VerifyReportedPR`). When that read fails, the completion is booked as if no PR had been reported: `pr_verified` is false, there is no PR credit, the run stays open, and nothing checks again later. That is deliberate for a pull request the hive cannot see, a GitHub server error, a network failure and a secondary (abuse) rate limit.

One failure is different, because it says nothing about the pull request: the hive's hourly REST budget is spent. GitHub then answers 403 with the budget at zero, and until the reset the client library refuses REST requests itself (`not making remote request`). In that case the hub reads the same pull request once through GraphQL, which GitHub meters in a separate bucket, and applies the same checks: it exists, its base repository is the task's, and its author is the contributor. A PR confirmed this way is booked exactly like one confirmed over REST, and a PR refuted this way gets the same reason text. The standby ledger's settle pass uses the same lookup and gets the same result.

What the GraphQL read does not cover:

- It helps only while the GraphQL budget has room. If that read fails too, or returns no pull request, the result is the REST lookup failure, unchanged.
- A pull request authored by a bot or App account is not confirmed this way. GraphQL reports such a login without the `[bot]` suffix REST uses, and the hub does not guess the REST form. It stays unverified, as before.
- A refusal the hub can recognise as a secondary (abuse) rate limit is not answered with a second request. One case cannot be recognised: when a secondary refusal also reported the hourly budget at zero, the client library records that zero and afterwards refuses REST reads itself, in the same words as for the hourly limit. A later lookup inside that window therefore does make the one GraphQL read.
- On a GitHub Enterprise host whose API base ends in `/api/v3`, the GraphQL endpoint is `/api/graphql`. The client library keeps a separate local budget only for the exact path `/graphql`, so there its refusal covers the GraphQL read as well and the result is the lookup failure, as before.
- The GraphQL read is given ten seconds, so a completion is not held on the contributor's message loop while the rate-limit pacer is queueing requests.

The hub logs `PR verification: REST read was rate limited; pull request read through GraphQL instead` (info) when the GraphQL read settled the lookup, and `PR verification: REST read was rate limited and the GraphQL fallback did not settle it; result is the REST failure` (warning, with both errors) when it did not. `/api/gh-rate-limits` lists the read under caller `hive:pullrequest_verify` on endpoint `/graphql`.

The relay's side of the contract is to make the claim *checkable* before it is sent, which is what the fixes below do: it holds a `complete` that claims a PR none can be attributed to and asks for the PR or a `no_work_needed` ([#7862](https://github.com/hivecommons/hive/issues/7862)); when the agent opened its PR in its own fork instead of the task repo (`<login>/<same-name>`, or such a URL on the verdict line), it never books that PR as the task's but tells the agent once to reopen it with `gh pr create --repo <upstream>`, both as the task would finalize and before the stall backstop gives up on a pane frozen after it (projectbluefin/chairlift#798); the task prompt itself names `--repo <upstream>` for the PR, and `--head <login>:<branch>` from a fork; it treats `no_work_needed` as authoritative when both sentinels appear ([#7861](https://github.com/hivecommons/hive/issues/7861)); the prompt fixes the sentinel's *timing* — opening the PR is finishing, do not wait on CI ([#7858](https://github.com/hivecommons/hive/issues/7858)); and review notes the advisor leaves under the final verdict are recorded on the PR and in the summary rather than lost ([#7759](https://github.com/hivecommons/hive/issues/7759), [#7879](https://github.com/hivecommons/hive/issues/7879)). Whether verdict handling joins the `src/formal/contribute-lease/` model's scope is an open architect/maintainer decision tracked on #7864; the table above is the informal spec such a model would have to agree with.

### A wrong base is routing evidence, not already-done evidence

`HIVE_VERDICT: wrong_base — v6` means the issue remains actionable but not on the branch named by the dispatch. The relay parses it through the same anchored, echo-guarded sentinel scanner, sends `verdict: "wrong_base"` plus `verdict_target_branch: "v6"`, and never runs the already-done label path. The hub validates the branch against the task repository before storing it; a verified PR still outranks the verdict.

The stored correction is part of the existing persisted verdict ledger, but it is not an offer suppression. After the short no-PR cooldown, selection reads the branch override and renders the same explicit fetch, checkout, `gh pr create --base`, and final-base confirmation instructions as a declared target. Newer issue activity or expiry removes stale routing memory.

### A `complete` with no PR behind it is a sentence, not a result

The prompt defines `HIVE_VERDICT: complete` as "the PR is open". Observed live ([#7862](https://github.com/hivecommons/hive/issues/7862)): one model printed `complete — PR opened` after thirty read-only tool calls — no branch, no commit, no push, no PR — and did it three times in nine tasks. `resolveTaskPR()` correctly found nothing, but the verdict text and the PR scan were never compared, and the hub treated a `complete` that arrived *with* a verdict as a normal completion: `TasksCompleted++` and the escalating no-PR cooldown on the issue.

Two changes, one on each side:

- **Relay.** When an issue task's `complete` verdict *claims* a PR (`PR`, `pull request`, `opened`) and `resolveTaskPR()` attributes none to the task, the relay types one follow-up — *open it now, or print `HIVE_VERDICT: no_work_needed — <reason>`* — and holds the finalization until a second `HIVE_VERDICT` appears (or the pane goes idle), exactly as the #7759 review follow-up does. One per task; the second verdict is final whatever it says. A PR cited only by number on the verdict line (`complete — PR #198 delivers …`) is synthesized as `https://github.com/<task repo>/pull/198` and verified like a pasted URL, so a real PR referenced that way never triggers the follow-up. A number that names no pull request in the task repo (the agent was citing another repository's) is refuted, so a `complete` with nothing else behind it does get the follow-up. Review tasks (`complete — no PR comments to address`) are exempt: their `complete` never implies a new PR.
- **Hub.** `isEvidenceLessCompletion` now returns true for any PR-less completion that is not `no_work_needed` and whose `completion_signal` is `verdict` **or** `chrome_idle` — i.e. from any relay that has said how it decided the task was over. Such a completion books only the flat short cooldown, never escalates, and no longer increments the contributor's `TasksCompleted`. The `unknown` signal (relays predating #5376, the headless path) keeps its pre-#7862 behaviour.

### A relay that drops an issue says why

A task that ends with no pull request and no `no_work_needed` / `blocked` / `wrong_base` verdict is booked `idle`. Until now that was all the hub knew: the log line read `verdict=idle verdict_reason=""`, the issue showed "Completion cooldown until …" in the Withheld list, was offered again when the cooldown lapsed, and was dropped again. The agent's own sentence after `HIVE_VERDICT: complete —` had been parsed by the relay and thrown away, and a chrome-idle exit had no sentence at all, so the only way to learn why was to read the relay's pane.

- **Relay.** Every issue task's `task_complete` without a PR attributed to the task now carries a `verdict_reason` and still **no** `verdict` (`idleReasonWireFields` in `bin/contributor-relay.js`), so the hub keeps booking it idle. A fix-pr or review task, which ends with no new PR by design, is sent as before:
  - `complete` with no PR: `agent reported complete without a pull request: <the agent's sentence>`, or `… and gave no reason` when it printed none;
  - no verdict at all (the chrome-idle fallback, or a headless run that exited 0): `agent exited without a conclusion`;
  - a `no_work_needed`, `blocked` or `wrong_base` verdict is sent exactly as before, and a completion with a PR sends no idle reason.

  The reason is read from a pane capture `redactTokens()` already scrubbed, and `verdict_reason` is one of the fields the frame clamp may shorten. An older hub sees the shape a tooling-failure `blocked` verdict already sends (a reason with no verdict): it logs and records the reason and books the completion idle as it always did.
- **Hub.** A no-PR idle is never recorded without a reason. When the relay sent none the hub fills in what the completion signal says: `agent exited without a conclusion` (`chrome_idle`), `agent reported complete without a pull request; the relay passed no reason along` (`verdict`; the hub cannot tell whether the agent gave one, because an older relay discards it), or `no reason given` (a relay that sends no signal). A `blocked` verdict that says nothing at all (no reason, or only the relay's footer) is demoted to idle by the hub and recorded as `agent reported blocked without saying what it waits on`; one whose reason names nothing the hive can check is demoted the same way but keeps the reason the relay sent, so the record shows what the agent reported (see **Not blocked: a report that names nothing the hive can check** below). When the relay sent no reason but did report a pull request, and the hub booked the completion without it, the reason says that instead: `relay reported a pull request the hub could not verify: <the verifier's reason>` (for example `github lookup failed` while the hive's GitHub budget is spent, or when GitHub answers 404 because the pull request does not exist). The log line and the run record carry it. A reason the relay did send is kept as it is in that case too; the reported URL and the verifier's reason are in the run record beside it (`reported_pr_url`, `pr_verify_reason`). The latest reason per issue, with when and which contributor, is kept in `idle-completions.json` beside the no-PR streak ledger (`contribute_idle_completions.go`): one line, token-redacted, capped at 200 bytes, dropped after 14 days, and replaced by the next completion — a verified PR or a no-work verdict removes it, and so does a later task on the issue that fails or is let go.
- **Where it shows.** The Withheld list ends a `cooldown` row with `— last relay: <reason>`. The Activity monitor's issue row carries the same clause as `last_idle` (`text`, `reason`, `contributor`, `at`) while that completion cooldown is still running and no pull request covers the issue: the dashboard shows it in the row's tooltip, and `stage_tracker_read` returns it in both views. Once the cooldown lapses the note leaves the row, so it never describes an old completion; with the completion cooldown switched off (`contribute_cooldown_enabled: false`) neither surface shows it, and the reason is still in the hub log and the run record.

The reason is explanation only. It does not change the cooldown, the no-PR streak or what [#6723](https://github.com/hivecommons/hive/issues/6723) decided: an evidence-less completion still books the flat short cooldown and never escalates.

### One contributor's idle drop holds the issue from that contributor

The no-PR completion cooldown (`completedNoPRCooldownHours`, 4h, doubling up to the with-PR cooldown) is there so the contributor who dropped an issue is not handed it straight back. It used to hold the issue from **every** contributor, so one relay exiting a minute after its claim withheld a freshly filed issue from the whole fleet for four hours, while idle relays answered `no matching work` ([#23906](https://github.com/hivecommons/hive/issues/23906)). An idle no-PR completion that the relay itself reported, with no pull request reported at all, now books (`markIdleNoPRCompletionFor`):

- the **reclaim cooldown** for the contributor that dropped it (`governor.claims.reclaim_cooldown_s`, default 6h), the same per-contributor hold a failure, abandon or lease revoke books. Other contributors are unaffected;
- a **10-minute** hold (`failedTaskCooldownMinutes`) for everyone else;
- the escalating hold only once **different** contributors have dropped the issue: the second distinct account books 4h, each further one doubles it, capped at the with-PR cooldown. The no-PR streak records which accounts dropped it, and repeat drops by one account do not climb it;
- for an exit with no conclusion (an evidence-less completion, above): no ladder step, but one step toward consecutive-failure quarantine, as `task_failed` takes.

A verdict the hub demoted to idle (a tooling `blocked`, a gate park), a completion whose reported PR did not verify, and a hub with `reclaim_cooldown_s` negative (off) keep the global no-PR cooldown, because they have no per-contributor hold to lean on or need the longer hold to avoid a duplicate PR. A report that books a push hold still releases the issue as described under the push hold.

### The issue author's answer ends the no-PR cooldown

A task often ends with no pull request because the agent asked the issue's author something and cannot go on without the answer. The answer used to wake nothing. On projectbluefin/gutenprint-printer-app#238 a contributor asked for the exact heading wording at 3:39 PM EST, the task ended with no PR, the issue's author replied with the wording at 3:40 PM, and the issue stayed withheld for the full four-hour no-PR cooldown.

The hub now ends that cooldown early (`contribute_author_reply.go`) when all of these hold:

- **The cooldown is a no-PR one.** The issue's latest completion is a no-PR idle (it has a reason in `idle-completions.json`) and its cooldown, including an escalated no-PR rung, is still running. A with-PR cooldown, a `no_work_needed` / `blocked` / `needs_decision` / `wrong_base` verdict, a failure cooldown or a quarantine is never touched.
- **The contributor asked during that task.** A comment carrying a hive marker (the `— hive:` attribution trailer or the `🐝 **Hive Agent**` footer, read by `HiveMarkerAgent` in `pkg/github`) was created between the task's start and the completion. The newest such comment is the question. The task's start is recorded with the idle reason; for a completion booked before it was, any earlier hive-marked comment counts.
- **The issue's author answered after it.** A later comment by the issue's own login, not a bot account and not itself hive-marked. A reply by anyone else, the contributor included, ends nothing.

One question earns one release. The question's comment ID is kept in `author-reply-releases.json` beside the no-PR streak ledger (dropped after 14 days), so a hub restart, a second reply or a chatty thread cannot release the issue again. A later task that asks a new question and ends with no PR again may earn one more.

The check is cheap. A sweep runs once a minute and looks only at issues under such a cooldown whose `updated_at` in the queue snapshot is newer than the completion and newer than its own last read. Each such issue costs one comments read (normally one page) with the hub's GitHub client; a read that fails waits ten minutes before it is tried again. A hive with an `issue_comment` webhook gets a fresher `updated_at` through it; there is no separate webhook path. When `updated_at` is unknown, nothing is read and the cooldown runs as before.

A release logs one INFO line, `no-PR cooldown released: the issue's author answered the contributor's question`, with the repo, issue, question comment ID, reply author and reply time. The `cooldown` row leaves the Withheld list and the Activity monitor's `last_idle` note goes with it; the issue is offered on the next selection. Nothing is added to the next task's prompt: the prompt already tells the agent to read the issue with its comments (`gh issue view <n> --comments`, [#11443](https://github.com/hivecommons/hive/issues/11443)), and the answer is one of them. With `contribute_cooldown_enabled: false` there is no cooldown to end and the sweep does nothing.

### A `blocked` verdict is held for the full cooldown and marked on the issue

`no_work_needed` covers two different situations, and the hub used to treat them the same. "Already covered by merged work" or "waiting on a maintainer's answer" is settled by activity *on the issue* — the merged PR is a claim, the maintainer's reply bumps `updated_at` and voids the verdict. But an issue can also be correct and unmovable because of something *outside its repository*: projectbluefin/utah#100 ("nautilus missing from image") reached, after ten minutes of research, "the packages now have recipes on utah-packages `main`, but no factory build has published an image with them since" ([#7924](https://github.com/hivecommons/hive/issues/7924)). Nothing on the issue will change until another repo's build lands; when it does, the fix is a one-line pin bump. Booked as an ordinary `no_work_needed`, that finding bought the issue the 4h no-PR rung, and every retry re-ran the same ten minutes to re-discover "still no factory build" — the hub learned nothing from the reason string it was handed. The hub already had the right primitive — an issue carrying the `blocked` label is withheld as "not contributor work until its dependency is cleared" (`workflow_blocked` above) — but nothing connected the agent's finding to the label.

The agent can now say it explicitly, the same way it says `no_work_needed`:

- **Sentinel.** `HIVE_VERDICT: blocked — <what it is waiting on>`, parsed by the same anchored, echo-guarded scanner as the other two (`HIVE_VERDICT_TOKENS` in `bin/contributor-relay.js`). The older spelling `HIVE_VERDICT: no_work_needed — blocked: <reason>` is read as the same verdict with the marker stripped; a reason that merely *mentions* being blocked mid-sentence is still `no_work_needed`, verbatim. The #7861 preference applies: a `blocked` followed by a narrated PR-less `complete` keeps `blocked`, and a ready or merged PR this task opened still overrides it (see the carve-out below).
- **A blocked report stands beside unfinished or earlier work** ([#27924](https://github.com/hivecommons/hive/issues/27924)). On an issue task, `blocked` is not overridden by an unmerged draft, or by an unmerged PR opened before the task started. The relay sends the verdict with the PR URL, and the hub books `blocked`. A draft stays the issue's pull request and still counts as a verified PR; an earlier PR is not credited to the task. `complete` and `no_work_needed` reports and fix tasks are unchanged.
- **Wire.** The relay sends `verdict: "no_work_needed"` plus `verdict_blocked: true` — the marker, not a new token — so a hub older than #7924 sees exactly the `no_work_needed` it already books (long offer-suppression) instead of an unknown verdict it would normalize to a bare `idle` and re-offer on the short cooldown. A hub that knows the marker (it advertises `blocked_verdict` in `server_capabilities`) normalizes the pair to `blocked`; `verdict: "blocked"` outright is accepted too.
- **Hub.** A `blocked` completion books the **full with-PR cooldown** from the first completion — one wasted cycle per cooldown period at worst — rather than the 4h→8h→… ladder, and records the ledger row with `blocked: true` and the reason, so an operator can see what the issue is waiting on. It is affirmative evidence like `no_work_needed` (never evidence-less; `TasksCompleted++`, no PR credit), and its reason is deliberately **not** fed to the #7871 settle path: it names what the issue is waiting on, not what settled it, and a merged PR in *another* repo must not be recorded as a claim on this one.
- **Relay: the label.** When the hub's `auth_ok` `permissions` include `issues:write` (every tier from `newcomer` up) and the task is a GitHub issue, the relay labels the issue with the task credential *before* dropping it at task exit — the same ordering as the #7879 PR comment. Since [#29179](https://github.com/hivecommons/hive/issues/29179) the label follows what the report waits on. A wait no open issue or pull request can settle — a person's action, an outside event, a date or a missing file — is a **hold, written at once**: the plain `hold` label (created with the hold's own colour and description if the repository does not define it) plus one held-wait note (`<!-- hive:held-wait -->`, `postHeldWaitNote`) that names the wait in the worker's words, says it is a hold and what ends it; the hub records the wait's kind, reason and recheck in its hold-source ledger when the verdict reaches it (`recordVerdictWaitHold` → `HoldIssueOnWait` in `pkg/github/blocked_wait_hold.go`), so the row says what the item waits for and the hive looks again on the date. Four reports keep the `blocked` label exactly as before: one standing beside a pull request ([#27874](https://github.com/hivecommons/hive/issues/27874)), one asking for one of the hive's own automatic steps ([#27719](https://github.com/hivecommons/hive/issues/27719) — the sweep takes the step), one naming an issue or pull request (a named item is a block, [#15023](https://github.com/hivecommons/hive/issues/15023)), and one a follow-up in a managed sibling repository can answer ([#22573](https://github.com/hivecommons/hive/issues/22573) — the relay files the follow-up there and posts an `issue=` marker whose target closing lifts the block). A label the repository does not define is created once and retried once; any further failure costs a log line, never the completion. Without `issues:write` (an `advisor`-tier credential, an older hub that sends no `permissions`), the cooldown above is the whole hold. **The relay never removes a label**, but nobody has to any more ([#29179](https://github.com/hivecommons/hive/issues/29179)): the admission gate reads whether the item the verdict names is still open from GitHub before every claim, so the block lifts by itself when that item closes and the blocked sweep takes the label off, and a held wait is lifted by its recheck date, its file's arrival or a person as the sweep's own holds are.
- **Relay: a person, not an item.** A `blocked` whose reason says a *person* must act — an org admin must restore an app installation, a maintainer has to apply a change, only an owner can grant access, a manual step — is not waiting on another item ([#12376](https://github.com/hivecommons/hive/issues/12376)). The relay (`isPersonBlockedReason`) labels it `needs-human` instead of `blocked`, so the issue is that person's turn on the dashboard and the un-park sweep posts its "What to reply" notice. A reason that also names another issue or PR (`owner/repo#N`, `#N`), an upstream, a release or a publish keeps `blocked`: it waits on that item. Tooling failures are classified first and never reach this check, and so does a reason that asks for one of the hive's own automatic steps ([#27719](https://github.com/hivecommons/hive/issues/27719), `isHiveStepBlockedReason`): the step must be the whole reason, since one that only mentions a step still waits on a person. "A maintainer must rerun ci" is exactly the phrasing a step ask uses, and it stays on the `blocked` + owner-action path so the hive's blocked sweep can take the step itself, not the needs-human one a person would have to answer.
- **Prompt: the comment.** The assignment prompt now asks the agent, before printing either `no_work_needed` or `blocked`, to leave one comment on the issue naming exactly what covers or blocks it — the open or merged PR, the commit, or the external dependency — signed with the same `-- hive: …` attribution line as a PR body. That comment is what puts the finding on GitHub rather than only in this hub's ledger: it creates the PR→issue cross-reference nobody had made (fsdk-containers#299 was correctly `no_work_needed` for open PR #289 with no text ref, no sidebar link and an empty cross-reference timeline, so the merge could not close it and the next cycle had to re-verify), and it tells a human why the `blocked` label appeared. The prompt also fixes a boundary: the agent must never edit someone else's PR body to add `Fixes #N` — if that PR's merge should close the issue, it says so in a comment on the PR, noting that only a maintainer editing the body makes the merge close it.
- **Prompt: the marker.** When the agent prints `blocked` and what it waits on is a GitHub issue, the prompt asks it to put `<!-- hive:blocked-on issue=<owner>/<repo>#<number> -->` (or `pr=` for an open PR) on the first line of that comment. The blocked sweep reads the newest such marker from the comments, keeps `blocked` while the named issue is open and lifts it with one `<!-- hive:unblocked -->` note once it closes. An issue's own parent or child holds nothing; the relay still never removes the label itself. Without a marker, a `blocked` the hive's own identity applied is left alone ([#29179](https://github.com/hivecommons/hive/issues/29179)): it names nothing the hive can check, so it blocks nothing and the issue stays on offer — the marker-less lift that once sent projectbluefin/utah#10 and #855 back to triage, where contributor after contributor re-verified "still blocked" and re-applied it, is gone. When the wait is not a GitHub item at all but an outside event nobody in the project can bring about (a first usage report, an upstream change, a date), the prompt asks for `<!-- hive:blocked-on kind=outside-event reason="<one line>" recheck="<RFC3339>" -->` instead (`recheck` omitted when no date applies): the row reads *Waiting on an outside event*, is nobody's turn, and the sweep re-triages the issue on the recheck date. The relay keeps such a marker and does not post its own owner-action marker over it ([#26504](https://github.com/hivecommons/hive/issues/26504)). A relay predating that change still posts its own marker within minutes, and the blocked sweep takes one posted within ten minutes after the worker's outside-event marker for a repeat of the same wait: it keeps the worker's marker, so the recheck date still lifts the block ([#27305](https://github.com/hivecommons/hive/issues/27305)). The hive's own "blocked on this pull request" comment, for a PR the report names, is skipped the same way within the same ten minutes ([#28211](https://github.com/hivecommons/hive/issues/28211)). When what the agent cannot do is not a wait at all but one of the hive's own automatic steps — re-running a failed, cancelled or timed-out CI job its tooling is refused the re-run write for, updating the branch from its base, opening the pull request for a branch it pushed, handing the issue to a worker that has the permission it lacks — the prompt asks for `<!-- hive:request step=rerun-ci|rebase|open-pr-from-branch|redispatch -->` on the first line of the comment. `branch=<branch>` is added only for `open-pr-from-branch`, while a close-only redispatch uses `permission=close-issue`; the agent still prints `blocked` with the reason ([#27719](https://github.com/hivecommons/hive/issues/27719)). The relay records the owner-action marker as usual, and the blocked sweep reads the step from the reason or the worker's marker and takes it itself on the issue's covering pull request. The step lifts `blocked` with one note and puts the issue back on offer; close-only redispatches use the ordinary queue's verified close-permission gate, so a worker without that permission is never assigned the terminal-close task. Only what a person must physically do — a secret, a certificate, a real call, a submission to an outside service — keeps the owner-action block.
- **Not blocked: a report that names nothing the hive can check.** A `blocked` whose reason names nothing to wait on — no issue or pull request, no person's action, no outside event, no date, no ask; "cannot proceed", "too complex", "out of scope", a bare giving-up — used to become the `blocked` label plus an owner-action marker anyway: an issue parked behind a wait nothing named, lifted only by a human ([#29179](https://github.com/hivecommons/hive/issues/29179), rule 3). It is now refused. The relay classifies the reason beside the #11775 tooling failure, which is checked first (`isNothingCheckableBlockedReason`; deliberately one-sided: every pattern names something checkable — an item, a person, a date, a wait, an ask including the owner-action vocabulary of grants and permissions, an outside event, a hive step, CI — so only a bare giving-up is refused, and a report that names anything keeps today's behaviour): no label, no marker, and the wire carries the `verdict_reason` but no verdict, so the hub books an idle completion on the short cooldown and re-offers the issue. The completion summary tells the worker the report was refused and what a blocked report must name, and the assignment prompt says so before the worker prints one (`blockedReportMustNamePrompt` in `contribute_task_prompt.go`). Two exceptions keep a report standing: before refusing, the relay reads the issue's comments and keeps an outside-event marker it finds, whoever left it ([#26504](https://github.com/hivecommons/hive/issues/26504) — a marker names the event), and a report that stands beside unfinished or earlier work (above, [#27924](https://github.com/hivecommons/hive/issues/27924)) is not refused either, because that pull request is itself something the hive can check. The hub applies the same classifier to what it receives (`reclassifyToolingBlockedVerdict`'s nothing-checkable ground, for relays older than the relay-side refusal): the verdict is demoted to idle, the `blocked` label the relay applied is removed with a single `<!-- hive:blocked-released kind=nothing-checkable -->` comment saying why, and the contributor is not blamed — no credential problem is recorded for a refused report, exactly as for a reasonless one. A lane worker's blocked report (`recordLaneIssueOutcome` → `recordLaneIssueBlockedOutcome` in `worker_finding_blocked_on.go`) is booked idle the same way, with the refusal and its reason in the release answer, instead of being withheld behind an owner question; its tooling failures are classified before the refusal there too, booked idle with the tooling note and the credential-problem signal the ws path records. The JS and Go copies of the classifier are kept in sync like the #11775 tooling patterns; the hive-step ask is `isHiveStepBlockedReason` in the relay and `blocker.HiveStepFor` (`pkg/blocker/step_request.go`) on the hub, and a tooling-failure reason is classified before the nothing-checkable ground on both sides and on the lane path, so a push refusal keeps its tooling handling (including the credential-problem signal and the `kind=tooling` release marker).
- **Not blocked: the contributor's own tooling.** A `blocked` whose reason describes the *contributor's* environment failing — the push to the fork rejected, a token without the `workflow` scope, a credential or permission error, the `gh`/`git` wrappers, a stale fork — is not blocked on anything outside the repository ([#11775](https://github.com/hivecommons/hive/issues/11775), [#11776](https://github.com/hivecommons/hive/issues/11776): two issues sat `blocked` fleet-wide with no PR after exactly that). The relay demotes it (`isToolingFailureBlockedReason`): no label, and the wire carries the `verdict_reason` but no verdict, so the hub books an idle completion on the short cooldown and re-offers the issue (when the reason also books a push hold for that contributor, the issue gets the ten-minute release cooldown instead; see **The report that books the hold releases its issue** below). The hub applies the same classifier to what it receives (`reclassifyToolingBlockedVerdict`, for relays older than this), and when it demotes one it removes the `blocked` label the relay applied and leaves a single `<!-- hive:blocked-released kind=tooling -->` comment saying why. The prompt also tells the agent outright that its own environment failing is never a `blocked` issue. The contributor's own GitHub credential refused by policy counts too ([#24385](https://github.com/hivecommons/hive/issues/24385)): a reason that names `GH_TOKEN`, a PAT, a fine-grained or personal access token, or "my token" together with a lifetime, expiry, rejection or policy ("GH_TOKEN fine-grained token lifetime exceeds 366 days"), an organization that rejects or forbids PATs, or a pull request that could not be opened because of the contributor's token. A reason about a repository secret (`NPM_TOKEN`, `CODECOV_TOKEN`), the Actions `GITHUB_TOKEN` or a repository setting is the issue's and keeps its owner-action block. The hub then also records the report against the contributor: it shows on their row of the dashboard's Contributors card ("Token or tooling problem", the reported reason in the tooltip) and as `credential_problem` on `GET /api/contributors`, for 72 hours or until that contributor's next verified pull request.
- **Held: that repository, for that contributor.** The reclassification above protects the *issue*. It does nothing for the contributor, who would be handed the next issue in the same repository and fail the same way: a fork far behind upstream plus a token without the `workflow` scope means GitHub rejects every push of a branch based on current upstream, whatever the issue. So when a task ends with a reason that says the push to the contributor's fork was refused, the hub books a **push hold** for that contributor and that repository (`contribute_repo_push_hold.go`). It reads the reason on both ways such a task ends: a `task_failed` (the relay's `failure_kind: environment` report), and a `task_complete` booked idle with no pull request. How fast the hold is booked depends on what the reason shows. **At once:** a failed push together with workflow-scope evidence (the `workflow` scope named, or GitHub's own "create or update workflow" refusal), which is the fault this hold exists for; and a refusal whose stated cause is the fork being **archived** ([#28935](https://github.com/hivecommons/hive/issues/28935): "push failed (fork archived, 403)"), which carries its own handling beyond the hold — see **An archived fork refuses the delivery, not the work** below. **On the second report within 24 hours:** one clause saying a push to the fork was refused or could not be made ("push to fork owner/repo rejected", "could not push to my fork") with no scope evidence. Text alone cannot tell GitHub's refusal from "I ran out of time before pushing", so the first such report is only remembered (an Info log line says no hold was booked yet) and the contributor keeps getting that repository; a second for the same contributor and repository inside 24 hours books the hold, and a later one starts over. **Never:** the scope merely being mentioned ("the token already has the workflow scope"), a failed push and the word fork in different parts of the text ("pushed to my fork, but `gh pr create` failed"), a stale fork alone, or a push the upstream repository's branch protection refused. When the reason names a fork as `owner/repo`, the repository name must be the task's; the fork of some other repository the agent tried to patch books nothing (a git ref such as `origin/main` is not read as a fork name). While the hold stands, `selectTask` skips that repository for that contributor (log line `skip: contributor-repo-push-hold`, once per hold) and standby dispatch does not pick them for an item there. Other contributors are still offered its issues, the held contributor is still offered every other repository, and nothing is booked against the issues the hold withholds. The hold belongs to the contributor account, not to one relay session: a stale fork is the account's, so every session of that contributor shares the hold and a renamed session does not escape it. The first hold lasts 6 hours, the second 24, every later one 72. When it ends the contributor is offered the repository once more: a pull request the hub verifies there clears the hold, its count and any remembered first report, another failed push books the next one. A count with no new failure for 14 days after its hold ended is forgotten. Holds are kept in `contributor-repo-push-holds.json` beside the no-PR streak ledger, so a hub restart keeps them. There is no setting and no operator action that lifts one early.

  **The report that books the hold releases its issue.** That agent usually made the fix and lost it at the push, so nothing is wrong with the issue, and the hold already keeps the contributor off the whole repository. The issue therefore gets the ten-minute release cooldown, the same stamp a provider-quota failure or a dropped socket books, and is offered to another contributor once those ten minutes have passed. On a `task_complete` booked idle this replaces the no-PR completion cooldown (four hours): no completion cooldown and no step on the no-PR streak are booked, the issue's failure history is left as it was, and the idle reason is still recorded. On a `task_failed` it replaces the failure: no failure count, no step toward quarantine (a permanent failure included) and no reclaim cooldown for that contributor. Everything else about the report is recorded as before: the run log, the Live Activity entry, the contributor's counters and "last failure", and the failure streak. The hub log line for the booked hold carries `issue_released=true`, and the decision ring entry ends "the issue was released for other contributors". A report that arrives while the account's hold on that repository already stands (a task that was in flight on another session when the hold was booked) releases its issue the same way, without extending or escalating the hold and without a second notice; an Info log line says the issue was released inside a standing hold. A report that books no hold (no evidence, or a first report with no scope evidence) leaves its issue booked exactly as before, so a first report's issue keeps its completion or failure cooldown even after a later report confirms the hold. Before this, one contributor's refused pushes left five issues in the four-hour completion cooldown each, with nobody else able to pick them up. With the completion cooldown switched off (`contribute_cooldown_enabled: false`) a released issue still waits its ten minutes, as a quota failure's does, because the release cooldown is the failure ledger's stamp, not a completion cooldown. Nothing new is persisted: the release cooldown is kept in the failure ledger and the idle reason in its own ledger, as before, so a hub restart keeps both.

  **An archived fork refuses the delivery, not the work** ([#28935](https://github.com/hivecommons/hive/issues/28935)). Twice in one evening on hivecommons/homebrew-hive (#567, #581) a worker finished a fix, committed it, and could not deliver it: the fork its account already has was archived, GitHub refuses every push to an archived repository with a 403, and the worker reported "complete without a pull request" — after which the next worker from the same account was handed the same issue and hit the same wall. The pre-dispatch half keeps such a hand-out from happening at all (the fork-push target check above); this half is what happens when the fork was archived after the check, or its read failed: the refusal's report books the hold **at once** (it names what broke, so it is not a strike), the issue is released rather than failed, and the hub does three more things the scope hold does not. It writes the archived answer into the push-target cache, so the selection scan withholds the repository from that account under `fork_archived` and the `no_matching_work` message names the fork and the fix — no second worker from that account is offered the same wall. It swaps the relay's notice for one that names the archived fork and its repair, where the workflow-scope notice would send the contributor fixing a scope their token already has. And it posts ONE comment on the issue, in plain words, naming the cause ("the fork is archived"), the fork, and the one step that fixes it — unarchive it, or delete it so the next task forks afresh — so a person reading the issue sees where the finished fix went and the issue is not silently handed on; the comment is deduplicated per issue and retried if its post fails. The finished commit itself stays in the worker's checkout: the hub cannot deliver a push the forge refused, so the comment and the notice are what ask for the one repair that makes the account deliverable again. For a task that routes its fix to another managed repository, the cached answer and the hold's skip follow the fix repository (the push target), while the comment sits on the issue itself.

  **The relay syncs the fork before each task, so a hold is rarely needed** ([#23930](https://github.com/hivecommons/hive/issues/23930)). A `task_assign` for a GitHub issue the contributor cannot push to upstream carries `push_to_fork: true` and the task's `base_branch` (empty means the upstream default branch). Before the agent starts, the relay compares its fork's copy of that branch with upstream and, when the fork is only behind, calls GitHub's sync API (`POST /repos/{fork}/merge-upstream`), the same fast-forward as the **Sync fork** button. A fork branch with commits of its own is left alone and reported in the log; a missing fork, a network error or any other failure is logged and the task goes ahead as before. When GitHub refuses the sync because the token lacks the `workflow` scope, the agent never starts: the relay ends the task as a `failure_kind: environment` failure whose reason names the fork, the scope and GitHub's own message, so the hub books the push hold at once and re-offers the issue to someone else, instead of spending a whole agent run on a branch that cannot be pushed. At start the relay probes the token's scopes and logs a warning with the fix (`gh auth refresh -h github.com -s workflow`) when a classic token lacks `workflow`; `just contribute-setup` asks for the scope on a new login and prints the same warning for an existing one. The scope stays optional: a contributor who keeps their fork in sync can work without it.

  The contributor is told when the hold is booked, in a `notice` frame (a type every relay already prints): which repository, until when, whether it took one report or two, and the two fixes. A first report that books nothing sends no notice. Bring the fork up to date (the **Sync fork** button on the fork's GitHub page), or give the token the `workflow` scope (`gh auth refresh -h github.com -s workflow`). A relay whose every queued repository is held is answered `no_matching_work` as usual, with the same explanation in the answer's `message`, and after two minutes of that it stops counting as covering its lane. Operators see active holds on the dashboard's Contributors card ("Push hold: owner/repo until ...", the reported reason in the tooltip) and in `repo_push_holds` on `GET /api/contributors` (`repo`, `reason`, `count`, `held_at`, `until`, and `pr_number` on a per-PR hold, below), which is what the admin MCP's `contributors_list` returns.

  **A fix-pr run refused for the missing `workflow` scope books the same hold, and the hold stops fix-pr work on that repository** ([#23927](https://github.com/hivecommons/hive/issues/23927)). A `fix-pr` task pushes to the contributor's own PR branch, which fails the same way. Its terminal reports are read the same way: the verdict reason of a fix run as the primary task, and the failure reason of a preempted fix (`HIVE_FIX_PR_FAILED <task> <reason>`). GitHub's own refusal (`refusing to allow ... to create or update workflow ...`) is enough on its own, even as git prints it after `! [remote rejected]` with no sentence of the agent's around it. While the hold stands, the contributor gets no `fix-pr` task for a PR in that repository. The stage-072 nudge queues nothing and says so on the PR. A fix queued before the hold leaves the queue. Lost rework is not requeued there. The stage engine treats the author as unable to act on the PR (`PushHeld`), so it adopts the PR on the sweep that nudges its head (adoption reason `contributor-push-held`), or hands it to a maintainer where the hive will not adopt it. It does not wait out the two-hour online grace, which each pushable side commit used to restart. The `fix-pr` prompt also says what to do when a push is refused: stop and report GitHub's refusal word for word. It must never revert, drop or keep at an older version any file the base branch changed, workflow files included, to get a push through. The tracker's adopt-at projection still reads presence by login and does not show the hold. The sweep acts on it all the same.

  **A fix-pr run GitHub refused outright holds only that PR, for that contributor** ([#24966](https://github.com/hivecommons/hive/issues/24966)). A direct write denial on the rework branch (`Permission to owner/repo.git denied to ...`, `Write access to repository not granted`, or, on a second report, a bare `403` on the push; a denial printed under the PR's fork head counts for that PR) is evidence against the PR, not against the contributor's access to the repository, so it takes a different path from the scope refusal above. The run is recorded with `outcome: "blocked"` and `fix_push: "refused"`, is left out of the push rate, the model and run-configuration stats, and is returned to the queue without counting an attempt. The hold is keyed per contributor and per PR (`repo_push_holds` shows it with `pr_number`): the refused contributor is not offered rework on that PR until the hold lapses. Other relays can still take the PR and the contributor's other PRs in the repository stay offerable. Verifying an issue PR clears only the repository-wide fork hold. The PR stays queued, so the stage-072 nudge still queues it and only the dispatch to the author's own relays is skipped. A denial that names no repository is attributed only when every PR in the task lives in one repository; fix tasks coalesce on check and signature, so a task spanning two repositories books nothing from such a denial.

- **Not complete: the agent's environment is broken.** A verdict under any token except `wrong_base` whose reason says the agent's own runtime cannot run commands — "environment failure", "Bash tool broken", "every command fails", `apply-seccomp`, `/proc/self/setgroups` (`ENVIRONMENT_FAILURE_REASON_PATTERNS`) — is classified `blocked` with `environmentFailure` set, labels nothing, and is reported as `task_failed` with `failure_kind: environment` instead of `task_complete` ([#14832](https://github.com/hivecommons/hive/issues/14832): on Ubuntu's AppArmor user-namespace restriction every sandboxed command failed and the agent's `HIVE_VERDICT: complete — environment failure: …` was booked as a finished task). A PR this task opened still overrides the verdict, except the draft or earlier PR a `blocked` verdict stands beside ([#27924](https://github.com/hivecommons/hive/issues/27924)).

### A maintainer-decision verdict is labelled until a human answers

When the agent determines that nothing is shippable until a maintainer makes a design, policy, or approval decision, it prints `HIVE_VERDICT: no_work_needed — decision: <the question>; recommended: <the option, because why>` ([#8470](https://github.com/hivecommons/hive/issues/8470)). The relay keeps the backward-compatible `no_work_needed` wire verdict and adds `verdict_needs_decision: true`; a verified PR still wins and suppresses the verdict. The relay applies the decision label; when nobody has commented on the issue since the task was assigned, the hub posts the reported question (and the recommendation, when the reason names one) as a marked `<!-- hive:contribute-park task=… -->` comment, so the 045 park never sits without a question. If GitHub refuses that post for a rate limit, the hub tries again after the limit lifts (the reset time or `Retry-After` GitHub names, or a minute when it names none), up to three more times. Each retry first checks that the issue is still open and still parked (it carries the configured decision label or `stage/045-needs-decision`), and posts nothing if someone explained the park in the meantime. When the retries run out the hub logs one warning that the question was not posted. Any other error is not retried. The wait is kept in memory, so a hub restart drops a pending retry.

The hub books the issue for the full with-PR cooldown immediately and records a `needs_decision` ledger/run-log marker. The relay applies the label advertised by the hub in `auth_ok` (`hub.contribute_needs_decision_label`, default `needs-decision`) using the same task credential path as the `blocked` label. Empty config disables relay labelling, but the cooldown still applies. The relay posts no extra comment: the contributor's assessment comment is the human-readable record. The label is never cleared automatically; removing it is the maintainer signal that the decision has been made. The configured label is also treated as a contributor skip label, so a custom label such as `2-discussing` keeps the issue out of the offer queue until a human removes it. When a maintainer answers with a `/hive` command or on the dashboard, the hub also ends that cooldown, so the issue is offered again on the next selection.

### A prompt that was pasted is not a prompt that was submitted

The relay delivers a task prompt by storing it in a uniquely named tmux buffer (`tmux load-buffer -b … -`, prompt piped on stdin) and pasting it with bracketed paste (`tmux paste-buffer -p -d …`) before sending Enter. Backends other than codex keep `tmux send-keys -l` for small prompts, but any prompt over 8192 bytes takes this buffer path too, because tmux rejects a single over-long command (#16423). If every delivery attempt fails the relay reports `task_failed` to the hub rather than leaving the task accepted but never started. The older `tmux send-keys -l` path sent a task-sized prompt as one raw keystroke burst, and a TUI that implements bracketed-paste handling could classify a burst that fast as **pasted content**. codex collapsed it to `[Pasted Content 1024 chars]` in its input widget and took the Enters that followed as newlines *inside* the paste rather than as submit. The prompt sat in the widget, and the agent was never told anything.

Observed live ([#6717](https://github.com/hivecommons/hive/issues/6717), codex-cli 0.154.0): the pane showed the launch banner, the collapsed prompt on the input line, no spinner, no tool rows and no assistant output at all, byte-identical across two consecutive five-minute checks. The relay logged `Task prompt sent to CLI` and, eight minutes later, `completed — signal=chrome_idle`. The hub booked the issue **done** with no commit, no branch and no PR, and it left `/api/contribute/queue`.

`ENTER_COUNT = 3` is not the lever: the problem is not a dropped keystroke but a widget consuming newlines as content, and three are consumed exactly as one is. Three things changed instead.

1. **Use bracketed paste for the prompt.** The prompt text is piped on stdin to `tmux load-buffer` via `execFileSync()`, never shell-interpolated and never subject to the per-argument length limit, and `paste-buffer -p -d` deletes the tmux buffer after delivery (with a best-effort cleanup fallback).
2. **Settle before submitting.** The send path still waits for the widget to finish ingesting the paste before the Enter goes out, so the Enter is a keypress and not pasted text.
3. **Verify that a turn started.** It then re-reads the pane and looks for positive evidence that the CLI accepted the prompt: working chrome, a tool row, an echoed prompt, or another non-idle change from the pre-delivery pane. A blank input widget with no activity is `submission unknown`, not success. If `[Pasted Content …]` appears after the first check, the relay re-sends Enter up to the existing small budget; it never re-pastes the prompt.
4. **`chrome_idle` may not complete a task that never started.** The fallback infers "the agent finished" from a pane that stopped changing, and that inference had one premise it never checked: that the agent *started*. When prompt submission is unconfirmed or visibly unsubmitted **and** the pane has not changed by a single byte since delivery, the task is reported `task_failed` with `failure_kind: environment` — so the hub re-offers the issue — instead of `task_complete`, which parks it as finished.

Both signals in (4) are required together, in both directions. Some CLIs echo a submitted paste back into their transcript with the same placeholder, so the placeholder alone would fail every task on such a backend; and a pane byte-identical to its pre-work state cannot belong to an agent that did anything. An agent that genuinely finished without printing `HIVE_VERDICT` still completes on the fallback exactly as it did before, which is the whole reason the fallback exists ([#5376](https://github.com/hivecommons/hive/issues/5376)).

The placeholder rendering is recorded **per backend, and only where a real capture has shown it** — codex today, in `bin/lib/pane-classifier.js` and the shared golden fixture `bin/testdata/pane-fixtures/codex_unsubmitted_paste.pane.txt`. A backend whose widget nobody has captured makes no claim either way, and gets neither the extra Enters nor the veto. This detector can fail a task, so a pattern guessed from another CLI's documentation would be a claim about a pane nobody has looked at, in the direction that costs the most.

Finally, a `chrome_idle` completion carrying **neither** a verdict **nor** a PR is now logged as a warning. It is not always wrong — an agent that found nothing to do but never printed the sentinel lands there too — but it is the shape this bug takes, and nothing in the pane shows what such a task produced.

For a real tmux transport smoke test outside CI, run `bin/relay-paste-smoke.sh` on a host with tmux installed. It starts a disposable tmux session running `cat -A`, sends both a short and task-sized prompt via the same `load-buffer`/`paste-buffer -p -d` sequence, and verifies the pane received the bytes intact.

That checks the tmux half only — the bytes land in a pane. Whether a CLI *consumes* them as one submitted turn is what [#9078](https://github.com/hivecommons/hive/issues/9078) actually broke, and a stubbed `child_process` cannot show it either way, so `bin/test_backend_smoke.sh` carries two delivery scenarios through the **real relay**:

- **S4** (keyless, in CI's "Backend smoke (keyless subset)"): the relay, a fake hub, a real `tmux new-session -x 200 -y 50` pane, and a raw-mode codex-shaped stub that enables bracketed paste (`ESC[?2004h`), draws the real idle/working chrome, echoes the expanded prompt on submit the way codex's history cell does, reproduces the captured 0.157.1 raw-burst behaviour (nothing rendered, Enter swallowed, `[Pasted Content 4096 chars]` late), and records every submitted turn as JSONL. A 6,868-character prompt and a short control must each complete via verdict and arrive byte-for-byte as **exactly one** turn, with no `Task prompt delivery unconfirmed` in the relay log. On the pre-#9079 relay the long prompt starts zero turns, which is the incident.
- **B3** (credential-gated, on the scheduled `backend-smoke.yml` lane after the short B2 control): the same task-sized prompt against the **real** codex CLI on a 200×50 pane. Exactly-once, byte-for-byte delivery is read from the user message codex itself records in its session rollout under the throwaway `CODEX_HOME` (`event_msg/user_message` or the `response_item` user shape); when neither is found the check reports a skip naming the rollout directory rather than a false pass. B2 and B3 share `interactive_round()`.

### Review notes that land after the verdict get one more turn

omp's `--advisor` runtime reviews every turn passively and injects its notes after the turn ends, so its review of the agent's *final* turn is drawn on the pane **under** `HIVE_VERDICT`. The sentinel being final — which [#5376](https://github.com/hivecommons/hive/issues/5376), [#7662](https://github.com/hivecommons/hive/issues/7662) and [#7733](https://github.com/hivecommons/hive/issues/7733) established, and which is what makes omp bookable at all — meant the relay finalized on the line and killed the CLI with every note on the closing turn unread. Two live tasks on 2026-09-19 each ended under a stack of `⟦concern⟧`/`⟦nit⟧` notes; one was a real, cheap fix the agent would have made if it had seen it ([#7759](https://github.com/hivecommons/hive/issues/7759)).

The relay now gives the agent **one** more turn, and only when a backend declares that its CLI posts review output after the agent's last line (`POST_VERDICT_REVIEW_MARKERS` in `bin/contributor-relay.js`; omp today, keyed by backend so the next CLI with a reviewer feature is a table entry rather than a tick-loop special case). When a verdict that would otherwise complete the task is read with `⟦concern⟧` notes below it that were not on the pane at the previous tick, the relay types one follow-up — *"Advisor notes were posted after your verdict — these ones, not any note you already handled earlier in this turn: (1) "…" | (2) "…". Address the ones that apply to your change, skip nits and anything already handled, then print the HIVE_VERDICT line again on its own line."* — reports `working` to the hub with the concern count, and resumes the normal verdict wait. The task prompt tells the agent this may happen, so the second `HIVE_VERDICT` is expected behaviour rather than a breach of "print it exactly once".

**The follow-up quotes the notes, not just the event** ([#7935](https://github.com/hivecommons/hive/issues/7935)). It originally named only the event — *"Advisor notes were posted after your verdict."* — which is unambiguous only when the pane holds exactly the notes the relay means. It usually does not: an advisor that reviews every turn has already posted one to three mid-turn notes the agent read and acted on, so the sentence reads just as well as *"the ones you already handled"*. On projectbluefin/utah#24 the agent made exactly that reading — it matched the nudge to two mid-turn `⟦blocker⟧`s it had resolved, searched the hub and the PR for anything newer, found nothing, and re-printed the verdict — and the wrong file citation the advisor had actually flagged shipped in utah#225, with the one turn #7759 grants spent searching the wrong places. The relay has the note text in hand when it types the nudge (`postVerdictQuotableNotes()` intersects the `postVerdictConcerns()` lines that earned the turn with the `⟦▎⟧`-joined blocks `postVerdictNoteBlockEntries()` parses), so it quotes them. Three constraints shape the rendering:

- **One line, joined with ` | `.** The nudge path (`tmuxSendNudge`) types a literal keystroke burst with none of the bracketed-paste settle the task-prompt path has, so an embedded newline risks submitting the first line alone and typing the rest into a working agent.
- **`POST_VERDICT_REVIEW_ANCHOR` stays a verbatim prefix**, so `postVerdictReviewAnswered()`'s echo matching and `paneHoldsUnsubmittedPrompt()` are unchanged. With nothing quotable the message degrades to the original event-only wording rather than to a truncated sentence.
- **Quoted text is sanitized.** A long echo wraps, so any fragment of the nudge can land at the start of a pane row, and `hiveVerdictLineRe()` anchors there — a note quoting the agent's own `HIVE_VERDICT: complete` line would be read back as the second verdict the follow-up is waiting for. The colon is dropped from any sentinel in quoted text, control characters collapse to spaces, each note is capped at 400 characters and at most four are quoted (the rest are counted, not silently dropped). The second, blocker-only round quotes its blockers the same way.

The bound is explicit, because an advisor that reviews every turn will always have something new to say:

- **One follow-up per task, ever.** The second verdict is final whatever appears under it. The budget is spent before the message is typed, so a send that fails is not retried — the task finalizes on the verdict as it would have.
- **Only `⟦concern⟧` triggers it, never `⟦nit⟧`.** Nits are emitted freely and are cheap to ignore.
- **Only notes below the verdict, and only new ones.** Transcript order is the evidence — a note above the sentinel was posted about an earlier turn — and a note already on the pane at the previous tick is not news. Nothing new under the verdict means the task finalizes on that very tick, exactly as before.
- **The progress lease and the absolute deadline are untouched.** The follow-up neither extends nor resets either; if the agent burns the remaining budget on the concern, the stall and lease paths book it exactly as today, and lease expiry — which reads the pane itself — completes on whichever verdict it finds.

Two verdict lines can be byte-identical (an agent that re-prints its conclusion verbatim), so the relay does not tell them apart by text. It looks for the CLI's echo of the follow-up message: a verdict *below* that echo is the second one; the first, still sitting above it while the agent works, is treated as no verdict yet. While that is so, idle chrome accrues toward the ordinary chrome-idle completion, so an agent that addresses the notes but never re-prints the sentinel still ends the same way as one that never printed it — with the verdict it did print (a `no_work_needed`, say) still carried to the hub.

**Notes left under the final verdict are recorded, not dropped** ([#7879](https://github.com/hivecommons/hive/issues/7879)). The bound above meant a `⟦concern⟧` the advisor posted under the *second* verdict vanished with the CLI — nobody but the relay ever saw it. The relay now, on the tick that finalizes a verdict, collects every `⟦concern⟧`/`⟦blocker⟧` note block below it (`postVerdictNoteBlocks()`; a note's indented `▎` continuation lines are joined into one entry, nits are skipped) and appends them under an **"Advisor notes not addressed before completion"** heading in the task summary the hub books. When the task has an attributed PR, the same list is posted as a PR comment (`gh pr comment`, with the task's credential, best-effort) *before* the CLI is stopped, so a human reviewer sees the unaddressed review where the work lives. This buys no turn: a concern under the second verdict still finalizes on that tick.

The one exception is a **new `⟦blocker⟧`**. A blocker under the second verdict — one not on the pane at the previous tick — earns exactly one more follow-up (`POST_VERDICT_REVIEW_MAX_FOLLOWUPS`, 2), with a distinct progress note ("second and final time"). A concern never earns the second turn, and a blocker under the third verdict is recorded like any other note; nothing under any verdict earns a third.

### Acting on the verdict within seconds, not at the next tick

The tick loop that credits `HIVE_VERDICT` runs every `PROGRESS_REPORT_INTERVAL_MS` (120 s). A verdict printed just after a tick therefore sat on the pane, seen by nobody, for up to two minutes — and the agent did not necessarily stop. Claude Code re-enters the agent when a background shell it started exits (the output is delivered as a task notification and the model takes another turn), so an agent that printed its verdict with `3 shells still running` was mid-turn again twenty seconds later, pushing to and commenting on a task the relay was about to credit ([#7841](https://github.com/hivecommons/hive/issues/7841)). omp's todo reminder ([#7733](https://github.com/hivecommons/hive/issues/7733)) is the same shape from a different runtime feature.

Two changes close the window from both ends:

- **The task prompt forbids it.** Right after "print it exactly once": *stop or wait for every background shell or job you started — nothing you launched may still be running when the verdict line appears*. That makes the CLI's own "N shells still running" chrome on the verdict line a prompt violation rather than a race.
- **The relay glances for the verdict every `VERDICT_WATCH_INTERVAL_MS` (5 s).** `verdictWatchTick()` is a pure pane read — the same `detectCompletionVerdict()` and the same [#5650](https://github.com/hivecommons/hive/issues/5650) dispatch-baseline exclusion the tick loop applies — and when it sees a verdict it has not acted on, it runs the *same* `progressTick()` early and re-phases the regular interval. It duplicates none of the tick's judgement: a pending [#7759](https://github.com/hivecommons/hive/issues/7759) review follow-up, an API-error pane or the task grace period refuse the completion exactly as they would on a scheduled tick. The verdict *line* is remembered rather than a flag, so the second verdict after a review follow-up gets the fast path too; the watch arms with the tick loop and disarms itself when it finds the tick loop gone.

**The judging capture is not the discovering one** ([#7907](https://github.com/hivecommons/hive/issues/7907)). The glance made the fast path fast enough to see the verdict *while the agent's final message was still streaming*. omp queues the advisor notes it generates mid-turn and appends them at the end of the turn — in the session log, the same millisecond as the final message — and renders them under the verdict about a second later. A finalizing tick captured inside that second saw the verdict alone, so the [#7879](https://github.com/hivecommons/hive/issues/7879) recording and the [#7759](https://github.com/hivecommons/hive/issues/7759) follow-up both read a pane with no notes on it; whether a task's late notes survived depended on the phase of the 5 s timer (utah#218 lost four `⟦concern⟧`s that chairlift#187 kept, on the same relay, twelve minutes apart). The first tick to see a given verdict *line* now records the sighting and defers — reporting progress, judging nothing, and leaving the concern snapshot where it was so the notes still read as new — and the line is judged by a later capture taken at least `VERDICT_SETTLE_MS` (2 s) after it. The glance re-fires once the settle has elapsed and consumes the fast path only on the run that judges, so the cost is one extra glance interval and no new turns. A second verdict after a follow-up is a different line and settles on its own. What this does not cover is the advisor's review of the *final* turn itself, which is generated after the verdict and can take 30–100 s; a note from that review has nowhere to go, and bounding a wait on it is a separate decision.

The prompt also says, in the same breath, that **opening the PR *is* finishing**: do not wait for CI, checks, or review bots before the verdict ([#7858](https://github.com/hivecommons/hive/issues/7858)). A careful agent's instinct — or a contributor's standing instructions — is to verify before declaring done, so it parked on gate results and review bots for minutes with a PR URL on the pane and no verdict; the relay cannot tell that from a stall, and hive's periodic PR review cycle already owns post-PR follow-up, so the wait was pure cost (6 of 12 tasks in one run).

### When the agent prints both verdict lines

The prompt forbids printing `no_work_needed` *and* `complete` for one task, but a model that narrates a closing "complete" after its real verdict keeps doing it. The scanner reads newest-first, so the narrated `complete` won; with no PR behind it the hub's ledger degraded that to a bare `idle`, while the informative verdict — blocked on a maintainer decision, with the reason — sat one line above ([#7861](https://github.com/hivecommons/hive/issues/7861)). `detectCompletionVerdict()` now keeps the `no_work_needed` when a `complete` follows it *within the same task* (both newer than the [#5650](https://github.com/hivecommons/hive/issues/5650) delivery baseline; a `no_work_needed` at or above the baseline is a previous task's and is never preferred). A `complete` that revises a `no_work_needed` *upward* — the other order — still wins as the newest line, and a PR this task opened still overrides `no_work_needed` where the verdict is acted on (`resolveTaskPR`'s confirmed-PR suppression), so the preference can never demote a real shipment. The delivery baseline itself is still the newest sentinel of any kind, or a previous task's trailing `complete` would complete the next task on its first tick.

### fix-pr tasks

The one place a declaration DOES shape dispatch is the stage-072 contributor nudge ([labels-and-control-signals.md](labels-and-control-signals/stage-labels.md#off-the-happy-path-072--nudge--074--takeover)), and only in the client's favour: the hub never grants more than the relay asked for. When one of a contributor's earlier PRs goes red (failing checks, `changes_requested`, conflicts) and the contributor is online — a heartbeat within `governor.labels.stage.presence_window`, default 15m — the hub pushes the diagnosis to their relay as a `task_assign` the relay may receive **while a task is already running**:

```json
{ "type": "task_assign", "task_id": "…", "task_gen": 7,
  "kind": "fix-pr", "priority": "interrupt", "mode": "spawn",
  "repo": "owner/repo", "number": 99, "url": "https://github.com/owner/repo/pull/99",
  "fix_prs": [ { "repo": "owner/repo", "number": 99, "url": "…", "head_sha": "abc…",
                 "title": "…", "failing_checks": ["build"], "review_asks": ["…"], "reason": "check-failing:build" } ],
  "prompt": "…work on the EXISTING PR branch, push a new head, same sign-off…" }
```

| Field | Meaning |
|---|---|
| `kind: fix-pr` | Not a fresh issue: rework an existing PR of this author on its own branch (push a new head; same DCO sign-off; never open a second PR). |
| `priority` | `interrupt` when sent mid-task; `queued` when handed out at a task boundary (the relay's `ready`). |
| `mode` | What the hub expects the relay to do, chosen from its DECLARE: `spawn` (parallel sub-session) or `preempt` (park the primary task, fix, resume). |
| `fix_prs[]` | One entry per PR. Several of the author's PRs failing for the same cause (same check + error signature) arrive coalesced in ONE task. |

**What the relay advertises.** `relay_capabilities` carries `fix_pr_interrupt_v1` (understands the kind — without it the hub never interrupts, the PR gets the GitHub comment only, and queued fixes are still served at `ready` as ordinary tasks) and, when it can run a one-shot headless child beside the interactive pane, `parallel_sessions` with `max_parallel_fixes: N` — the relay's `HIVE_MAX_PARALLEL_FIXES` (default 1; `0` disables parallel fixes and forces preempt mode). The hub clamps `N` to `contribute.max_parallel_fixes` (default 2) and keeps at most that many fix tasks in flight per relay connection — a contributor running several relays can hold that many on each (hivecommons/hive#25905); the rest wait server-side, oldest PR first, human changes-requested before CI-red. The relay also advertises `fix_lent_push_v1` with Git 2.31 or newer outside `--check-admission` mode — but not in remote-task mode (`HIVE_CONTRIBUTOR_REMOTE_TASKS=1`), where the lent key has nowhere to live (see "Lending a push key" above). It then accepts the `fix_push_credential` frame for a lent rework task and can run `$HIVE_FIX_PUSH`. A relay whose git credential helper provably holds no token (a container started without `GH_TOKEN`) advertises `no_own_github_credential_v1` instead of silently accepting `fix-pr` rework it could never push (hivecommons/hive#26397).

Set `HIVE_MAX_PARALLEL_FIXES=0` in `~/.config/hive/contributor.env` and restart the relay to disable parallel fixes. `HIVE_FIX_PR_TIMEOUT_MS` can be set in the same file. Values already supplied in the launcher environment take precedence over the file.

**What the shipped relay does.**

- `mode=spawn` with a free slot: `task_accepted`, then a headless child (`buildHeadlessArgv` for the configured backend, cwd `.hive-fix-<task_id>` under the workspace) runs the fix; exit 0 → `task_complete`, anything else → `task_failed` with the exit code, after `HIVE_FIX_PR_TIMEOUT_MS` (2h) the child is killed. `currentTask` is never touched: the primary lease keeps being renewed.
- `mode=preempt`, interactive pane: `task_accepted`, then the pane receives an `INTERRUPT (hive fix-pr, preempt mode)` prompt telling the agent to park the current issue (commit/stash WIP; the claim stays alive), fix the PR, print exactly `HIVE_FIX_PR_DONE <task_id>` (or `HIVE_FIX_PR_FAILED <task_id> <reason>`), then resume. The progress tick reads the marker off the pane and reports `task_complete`/`task_failed` for the fix's `task_id`. While the fix runs, the relay also sends `task_progress` for that `task_id` on every progress interval, and again when it reconnects to the hub that dispatched the fix: the primary's reports name only the primary's task, and the hub takes back a fix it has not heard about for one lease (15 minutes) ([#27941](https://github.com/hivecommons/hive/issues/27941)). Only one fix preempts at a time; more are queued locally.
- `mode=preempt`, headless primary: there is no pane to interrupt, so the fix is deferred (`task_accepted` immediately) and runs before the relay's next `ready` — "fix what you broke before taking new work" holds on the client too.
- With no task running, a `fix-pr` is just the next task.
- A `fix-pr` is new work, so the relay does not start one beside or in place of a running task while it is at its quota reserve, out of provider quota, or its login has expired: it answers `task_declined` with `local_capacity_guard`, and the running task goes on. The hub puts the PR back in the queue without counting an attempt, for a relay that can take it. A fix handed out at a task boundary and declined this way leaves the queue instead: the boundary would hand it straight out again.
- Before starting a held or deferred GitHub fix, the relay checks its queued head against the live PR. It returns `task_declined` instead of starting an agent if the PR closed, the head moved, a CI-only fix has no failing checks, or it cannot verify the PR. Green CI does not cancel a review ask. The decline names the affected PR so the hub can keep other fixes in the same assignment.
- One `fix-pr` task runs in one place. A second `task_assign` with a `task_id` the relay is already running — as its primary task, in a parallel session, as the preempting fix, or deferred — is ignored, and the log says where it is already running.

The hub records the mode it used in the nudge comment's marker (`mode=spawn|preempt|queued|comment`) and exposes queue depth / in-flight as `fix_queue` on the contributor profile API.

**Only open PRs are dispatched.** Right before a queued fix is handed out, the hub checks that its PR is still open: from the state cache when it holds the repo (free while the cached copy is inside its freshness bound, otherwise one re-read), else with one PR read tagged `hive:contribute_fix_dispatch`. A PR that has merged or closed leaves the queue with a `fix queue: dropped a PR that is no longer open` log line, and no relay is sent to rework it. When the state cannot be read, the fix is not dispatched that tick: it stays queued and the next one asks again, and a relay asking for its next task gets ordinary work meanwhile instead of waiting idle. Queued fixes carry the repo as `owner/name` even on a hive that lists its repos without the org, so the fix task's `repo` and the PR leaving stage 072 both match the queued entry.

**A PR a lane worker is fixing is not dispatched.** A scanner farm worker can take the same pull request through the REST role-work lane (`POST /api/contribute/role-work/claim`). While such a fixing claim is live (unexpired), the fix queue leaves the PR queued and hands the relay the next queued fix it can take, or ordinary work when there is none; the hub logs `fix queue: skipped a PR a lane worker is fixing` with the holder at debug level. A review-lane claim on the PR does not count: a reviewer is not a fixer. The reverse holds too: a lane claim on a PR a relay is already fixing from this queue is refused `held`, naming the relay. The read is of the live claim ledger at dispatch time, and the booking is serialized with the lane's own claim, so the two cannot be granted in the same instant. See [One pull request, one fixer](clanker-hive-agent-roles.md#one-pull-request-one-fixer) ([#25978](https://github.com/hivecommons/hive/issues/25978)).

**A PR another relay still holds a fix task for is not dispatched.** A push can move a PR out of stage 072 while the relay that pushed is still working it. While that relay is connected, the fix stays queued and goes to no other relay until it reports, or for at most one hour after the hand-out; the hub logs `fix queue: skipped a PR another relay still holds a fix task for` with the holder at debug level ([#27945](https://github.com/hivecommons/hive/issues/27945)).

**A fix the one verdict gives another worker is not dispatched.** With `decisions.worker_verdict: evaluate`, a queued fix whose pull request the board's one verdict gives to a worker the fix queue does not serve (a bound workflow's own agent profile, the reviewer, the rebase, the person who wrote it) or to nobody is left out of the relay's takeable fixes. It stays queued and goes out as soon as a later board build's verdict agrees; the relay is handed the next fix it can take, or ordinary work when there is none. Under `report` the fix is dispatched as before and the disagreement is logged once per change as `worker verdict disagrees with the admission ladder` with the item `fix-queue <repo>#<number>`. The queue's answer stands in every mode when the verdict is no answer (no board row, a build older than 15 minutes or older than the item's entry into the queue) and for a fix carrying the author's recorded direction or a person's reroute. `legacy`, the default, changes nothing. See [The fix queue](one-decision-rule.md#the-fix-queue) ([#28659](https://github.com/hivecommons/hive/issues/28659)).

**A waiting train member's fix is not dispatched either.** The fix selection follows [outside merge trains first](hive-merge.md#outside-merge-trains-first) ([#26263](https://github.com/hivecommons/hive/issues/26263)): of the queued fixes a relay could take, one whose pull request is a merge-train member that is not the front and whose only problem is its base is left out — the front's merge is about to move that base — and the train members that come after the pull requests outside trains are left out while any other takeable fix remains. The rule is the same one the role-work lanes read, so a relay and a lane worker are never sent the same waiting member. The withhold is bounded by `train_member_max_wait_minutes` (default 240), and never applies to a fix with changes requested or a failing check of its own: those are defects of the PR, not its base. The relay is handed the next fix it can take, or ordinary work when there is none.

For a CI failure or review finding pinned to a head, the hub uses a live PR read rather than the cached open state. If the head no longer matches, the hub drops that nudge, including when it was recovered from stage 072 after a restart.

**A direction recorded while the relay was away.** When a person's or owner's PR is parked at `stage/085-needs-decision` and a delegated decision (`/hive decision <text>`) records a direction for it, or a changes-requested review is recorded in the review store, that direction is keyed by head. That is not a fix-queue stage, so before `hivecommons/hive#24343` a relay that was offline when the direction was recorded came back to an empty queue and the row stayed parked with nobody assigned. A person's or owner's PR has no contributor hive to carry the direction to (the hive does not adopt it, `hivecommons/hive#15202`), so the delegated decision now keeps the direction on the stage record (only once the stage pass has recorded the row). On the author's relay's `ready`, the hub reads the author's open `085` PRs, and when the current head carries a non-approval direction it puts that PR back in the author's fix queue as a `fix-pr` carrying the direction text. A park with no recorded direction or review is not offered. One head gets at most three deliveries, spaced 15 minutes apart, and a direction older than 24 hours is left to the human path; the budget lives on the stage record, so it survives a hub restart. The direction is re-read from its source right before the fix-pr is sent: a queued item whose row left `085`, or whose direction was cleared, replaced or expired, is dropped or refreshed there instead of the relay being sent a fix for a direction that was already settled, and when the head moves the queued item is dropped like any other stale head.

**When the relay fails the task.** `task_failed` for a fix's `task_id` does not settle it as done: its PRs go back in the hub's queue (same place by age) and are not interrupted back in for 5 minutes, though the relay's next `ready` serves them at once. After three failed dispatches a PR leaves the fix queue and the stage engine's re-nudge / adoption path takes over. A dispatch the relay fails within one second of the nudge is not reported as delivered: the nudge comment reads `mode=queued`, says the relay could not take the task (quoting the relay's `message`/`reason`), and the stage log carries `relay_failed=true` (hivecommons/hive#14668).

**When the relay finds nothing to push.** A one-PR fix task handed out at a task boundary, and a fix-pr running as the primary task, tell the worker how to say the head needs no commit from it: print `HIVE_VERDICT: no_work_needed - <reason>` instead of pushing. A parallel or preempting sub-session is not told how to answer. A parallel sub-session settles on its exit code, and a `HIVE_VERDICT` line it does print is read from its captured output and forwarded to the hub as its completion verdict, which books the head the same way; a preempting sub-session settles on its own marker, and a `HIVE_VERDICT` line there could end the parked primary task. A `no_work_needed` or `blocked` on a one-PR task is kept: a needs-decision report means something else, a `blocked` report about the contributor's own tooling or without a reason says nothing about the pull request, and a coalesced task's answer cannot be tied to one of its pull requests. A `no_work_needed` on a fix sent for a conflict alone is not kept either once GitHub shows the conflict gone, unless another defect is known or checks on that head were cut off: the head is not withheld and nobody is asked ([#28105](https://github.com/hivecommons/hive/issues/28105)). A fix task that was told not to open a new pull request is credited only with its own pull requests, so one that another session of the same login opens while it runs does not replace its report. A `blocked` report stands until the head moves or, in the simple workflow, a person decides; the rest of this paragraph is about `no_work_needed`. The hub books the verdict against the head in the same ledger a lane worker's release with that outcome writes ([#27166](https://github.com/hivecommons/hive/issues/27166)), so the conclusion a relay reached at the cost of a task is not thrown away and the same head is not handed to the next worker: until its head moves, or something new is known about it (a newer review asks for changes, it conflicts with its base, or a check settles differently — a re-run that ends the same way is not new), the head stays out of the fix queue's offers, the role lanes and the lost-delivery requeue, and while it stands with red CI a hive with `auto_merge.ci_rerun` on re-runs the red runs itself. While the pull request still needs work the record also ends on its own, after `governor.labels.stage.contributor_grace_online` (default 2h) — each further report on the same head doubles that, up to 24 hours. See [clanker-hive-agent-roles.md](clanker-hive-agent-roles.md).

In the simple workflow one relay is an exception: when the base branch moves after the report, the pull request author's own relay is offered the head again for a base merge, while every other relay and the role lanes still find it withheld ([#27998](https://github.com/hivecommons/hive/issues/27998), [rules and limits](simple-workflow.md#a-red-head-nobody-could-change-is-offered-again-when-its-base-moves)).

**When the relay hands a fix back unstarted.** An older relay answers a fix with `Hub is not the active polling slot` when it is idle and polling another hive. A relay whose intake is stopped (`hivectl relay intake <name> --stop`) answers `contributor relay is taking no new tasks from this hive`, and one that is ending answers `contributor relay is shutting down`. In all three cases the fix goes back in the queue without counting an attempt and waits out the same 5-minute backoff. When the backoff ends the hub offers it to the relay again as an interrupt, and the relay's next `ready` here still serves it at once. A fix declined with `local_capacity_guard` beside a running task waits out the same backoff, but the hub sets no timer to offer it again: the relay may still be at its reserve, so the fix goes out at the next `ready` or the next dispatch after the backoff. Before the timed offer, nothing offered a handed-back fix again until the relay asked this hub for work or the stage engine re-nudged the PR, and a PR whose head does not change is re-nudged only after `auto_merge.nudge_repeat_after` (72 hours by default).

**Why a fix left the queue.** Every removal is logged as `[contribute-ws] fix queue remove` with a `reason` field. The same field is on the `dequeue` line when the removal empties a dispatch, and on the `requeue`, `return`, `release` and `overflow` lines:

- `left-stage-072`: the stage engine moved the PR out of 072. A PR that left only because a check is running again on the same commit — or because the check's reporting could not be read (`ci-reporting-unverified`) — keeps a fix that a relay is working on, with its push key, until the check is done: the move on from review-pending — or a stay there waiting only on review, a newer head, or a confirmed reporting stall (`ci-reporting-stalled`) — then ends the task and revokes the key, and a return to 072 keeps them. A fix for a failed check on the PR's own head also outlives the reviewers approving that head while its other checks still run (`stage/060-reviewed`), because the failed check is still there, and it stays if that approval is then withdrawn (back to `stage/050-review-pending`): each later stage pass judges it again, and a newer head, checks that have all finished, a move to `stage/071`, or a confirmed reporting stall then ends the task and revokes the key. The relay may still be working a task that ended this way, so while it is connected and still holds the task no other relay is handed that pull request, for up to an hour from the hand-out.
- `pr-closed`: the dispatch check read the PR merged or closed. The `fix queue: dropped a PR that is no longer open` line follows.
- `relay-gave-up`: the relay failed the fix three times.
- `reroute-cancelled`: an operator's reroute lapsed or went elsewhere.
- `only-a-trust-gate`: the only ask left on the queued fix was a trust gate, a recorded reason that waits for a person to trust who is behind the pull request — its author (`author-permission-missing` and the rest of that class), or whoever queued its merge (`untrusted-merger`) — and the head shows nothing to fix, so there is no work to hand a relay (hivecommons/hive#28149). The `fix queue: dropped a PR with only a trust gate and no defect on its head` line follows. A reroute or release a person recorded is work of its own and never leaves for this reason, and the base merge the author's relay may still be offered (above) survives the drop.
- `held-as-duplicate`: the PR is held as a duplicate of another open PR that fixes the same issue, and no push lifts that — the winner merging or closing is what settles the pair, or the loser being kept open after the sweep's notice (a person reopening it, or the `hive/keep-open` label, which ends the recorded hold on the next stage pass, hivecommons/hive#29460) — so there is no work to hand a relay either (hivecommons/hive#29023). The `fix queue: dropped a PR held as a duplicate` line follows, naming the winner.
- `fleet-card-not-open:<check>`: building the Operations card found the PR no longer open for the contributor. `<check>` is `adopted-by-hive` (074), `not-in-open-listing` (the status snapshot's complete open-PR list does not carry it), `forge-cache-closed`, `superseded` or `stage-record-unseen` (no stage pass saw it within the 072 dwell).
- `relay-failed`, `relay-not-free`, `relay-never-reported`, `fix-finished` and `overflow-grace-elapsed` are the scheduler's own reasons for putting a fix back or settling it.
- `holder-not-live`: the stale-in-flight sweep released a dispatch whose holder had no live presence — no relay heartbeat, no live connection holding the task, and nothing still inside the acceptance window (hivecommons/hive#25724). A dispatch nobody ever leased goes back with no attempt counted and no backoff: no worker started it, so the item is offerable at once; so does one whose holder is still present and only lost the relay connection that owned it. A dispatch whose worker took the lease and then lost its presence altogether is counted like an expired lease - one attempt and the retry backoff - and a PR that loses its worker three times leaves the queue with `relay-gave-up` for the stage engine's re-nudge and adoption path, so a PR that takes its worker down every time is not handed out again forever.

**Requeue and hand-out limits are settings.** A PR head that lost its delivery is put back at most `contribute.rework_requeue_max` (3) times, and any two hand-outs of one head are at least `contribute.rework_requeue_interval` (15m) apart; both were constants ([#26249](https://github.com/hivecommons/hive/issues/26249)). An idle relay with a role lane is also handed the lane's `rework_author_owned` rows, up to `contribute.relay_rework_max_handouts` (6) hand-outs per head in all; see [clanker-hive-agent-roles.md](clanker-hive-agent-roles.md). When none of that rework can be handed to the relay, its `task_unavailable` answer counts it in `filtered` under the `rework_*` names, which the relay prints in plain words. A returned PR whose every failing check the hive triaged as transient (`hive-ci-transient`) on its current head is not put back: it needs a re-run, not a commit. A `fork-workflow-update` ask is owed by the commit it was recorded on alone: once the PR has moved past it, the ask is neither put back nor handed out from the queue, and the stage pass nudges the new head if the branch update is still owed ([#28237](https://github.com/hivecommons/hive/issues/28237)). Nor is a head put back that a worker already reported needs no push: while that record stands — written by a lane worker's release or, since [#27166](https://github.com/hivecommons/hive/issues/27166), by a relay's `no_work_needed` or `blocked` on a one-PR fix task, as the previous paragraph describes — the requeue, the fix queue's offers and the role lanes all withhold it (except the base merge offered to the author's own relay, above), and a lane row withheld for it counts in `filtered` under `no_work_verdict`.

**The hive's own pull requests are among those rows** ([#26253](https://github.com/hivecommons/hive/issues/26253)). With `contribute.hive_authored_rework` on (the default), a PR the hive opened itself that waits in rework at `stage/070-fixing` or `stage/072-returned-to-contributor` is handed to any contributor's relay that holds the role and can deliver the fix, whoever opened it. So is the hive's own draft that nothing has moved for `hub.pr_wait_own_draft_idle` (in either workflow), as a finish-draft task — bring it up to date, finish it and mark it ready for review, or close it with a comment naming the merged pull request that already did its work — and only when your own login can push the branch, since a lent key can neither mark a draft ready nor close it. The credential is the one every `fix-pr` task uses: your own login when it can push the PR's branch (write access to the repository), or a key the hive lends that one task where the owner has turned `hub.contribute_fix_lent_push` on. A relay that has neither is not handed the row and counts it under `rework_cannot_push`. A PR the hive's own fixer is working on its current head is not handed out either (`rework_resident_fixer`), and the fixer leaves alone a PR your relay holds. Add commits on top of the branch; the push refuses anything that does not build on the PR's head.

#### What the operator sees (Operations → Connected contributor agents)

The top of the card counts the people, relays and busy relays connected — the summary line ends with the busy total, where busy is any relay that is not idle — and lists each person with a `busy/total` count of their relays on the button (`10/37` means 10 of that person's 37 relays are busy; the button's hover wording spells it out). Click a person, or one of the working / reviewing / idle counts, to see only those relays; click again to clear it. The search box matches name, role, model, repository, `#number` and title, and **Sort** changes the order. These controls change only what you see, and a reload shows every relay again.

Each row of the "Connected contributor agents (ClankeR)" list on `/contribute/operations` reads the same declaration back (hivecommons/hive#12502), so an operator can check whether the rework the stage labels promise is actually reaching the agent. The row is fed by `/api/contribute/fleet`; each `clankers[]` entry carries:

| Field | Meaning |
|---|---|
| `parallel_capacity` | Total sessions the hub will use for this relay: `max_parallel_fixes + 1` once `parallel_sessions` is advertised (clamped by `contribute.max_parallel_fixes`); `1` for a relay that advertises `fix_pr_interrupt_v1` without parallel sessions (preempt); `0` when neither is advertised — the card's setup line reads **max parallel: not advertised**. |
| `fix_mode` | `spawn` or `preempt`, the interrupt mode that capacity implies. |
| `in_flight[]` | One entry per work item on the connection — the primary task plus every `fix-pr` sub-session — each with `kind` (`new` or `rework`), `task_kind`, `repo`, `number`, `title`, `url`, `stage` (the item's `stage/NNN-*` label as the hive last observed it), `mode` and `started_at`. The card's "Now" block shows one item per entry: a **NEW** / **REWORK** badge, the link and the full title (wrapping to two lines), then a muted line with the stage in words (`returned to contributor`; the label slug is in its tooltip), the mode and when it started. A relay running only a boundary-dispatched fix therefore shows as *working*, not *idle*. |
| `review_round`, `review_round_started_at` | Present while the relay reports that it is running its own PR review round ([`review_round_v1`](#a-relay-in-its-own-review-round-tells-the-hub-review_round_v1)). The card shows and counts the relay as *reviewing*, and the "Now" block says when the round started. The round is not in `in_flight[]`, because the hive never assigned it. |
| `fix_queue_depth` | Red PRs waiting in the contributor's server-side fix queue (not dispatched). |
| `pending_rework`, `pending_rework_prs[]` | The contributor's **open** PRs in `stage/072-returned-to-contributor` that have **not** been dispatched to them. Merged and closed PRs, PRs the hive adopted (074) and stage-store records no stage pass has seen within the `072` dwell are never listed or counted. The card's "Now" block prints one line, **⚠ N pull requests waiting for fixes → Rework queue**, whose **Rework queue** button scrolls to the Rework queue card. The PRs are not listed on the card: the list is shared between relays, so the same PR used to show under several contributors, and the Rework queue card lists each PR once. Under that line is one muted line saying why the hub has not dispatched it, and an idle relay with rework waiting renders no separate idle-reason line — the status pill already reads idle, and the rework line carries the count. |
| `pending_rework_blocked` | Why the pending rework is not on its way to the relay right now, in the dispatcher's own order: relay offline, no `fix_pr_interrupt_v1` capability, repository scope not acknowledged, not in this hub's fix queue, an earlier fix dispatch still booked on a dropped connection, retry backoff, focus window, slots busy, or simply waiting for the relay's next `ready`. A relay held by its quota guard (its own `quota_hold` report or the hub's quota hold) is named too. The card shows it under **Relay details**, with the fix queue depth. Empty when nothing pends. |
| `pending_rework_blocked_actionable` | True when the contributor or an operator can act on `pending_rework_blocked`: relay offline, relay too old for fix-pr, repository scope unconfirmed, quota-held, or rework given up after repeated failed deliveries. Reasons that clear themselves (orphaned dispatch, backoff, focus window, busy slots, waiting for `ready`, lost delivery) are false. |
| `pending_rework_notice`, `pending_rework_notice_at` | The plain-language text the card shows as *Not dispatched: …* under the rework headline, only when the reason is actionable. `{at}` in the notice stands for `pending_rework_notice_at` (RFC 3339), written in the viewer's time zone. |

`kind: rework` means the item repairs one of the contributor's own PRs: any `fix-pr` task, or a task whose target the stage store has in a repair stage (`070-fixing`, `071-needs-author`, `072-returned-to-contributor`, `074-adopted-by-hive`). Everything else is `new`. `pending_rework` is derived without a GitHub call: the stage-label store (which remembers each PR's author) ∪ the fix queue, minus the fix tasks in flight on any of the contributor's connections, minus any PR the status snapshot shows as merged or closed. A stage record can outlive its PR when the stage sweep never saw it close, so a PR is dropped when its repo's open-PR list is complete (enumerated, not paused, not incomplete, stale or carrying unlisted PRs) and does not include it. That list is only as new as the enumeration it was built from, so it cannot overrule newer evidence that the PR is open. A PR stays when its fix was queued after that enumeration ran, or when its stage record is at `071` or `072` and a stage pass saw it after that enumeration ran. A brand-new PR that is returned to its author before the next enumeration lists it is therefore kept. A PR that really closed stops being seen by the stage pass, so the next enumeration drops it. Until that listing is complete (for example in the first minutes after a hub restart) a stage record counts only if a stage pass saw its PR within the last 24 hours (the `072` stalled dwell). The stage pass sees every open PR on each sweep, so a freshly returned PR still shows, while a PR a person closed or merged days ago does not. A record the store marks superseded (the hive's copy merged, or the original was closed in favour of its copy) never counts. Where the snapshot cannot vouch for a repo, the forge cache the hive already holds decides when it knows the PR. A PR in `074-adopted-by-hive` is the hive's and never counts. A non-zero `pending_rework` on an idle row is the signal to look at — `pending_rework_blocked` names the cause (typically a relay that did not advertise `fix_pr_interrupt_v1`, a preempt-mode relay inside its `contribute.min_focus_window`, a fix dispatched to a socket that dropped before the relay reported on it, or a contributor who is offline). A queued fix whose PR turns out merged or closed leaves the fix queue instead of being handed to the relay, and a fix booked in flight that no live connection holds is released at the relay's next `ready`.

#### Fleet work card: contributor and hive rows

The **Fleet work** card on the Operations tab lists work in flight from two sources ([#23606](https://github.com/hivecommons/hive/issues/23606)). Each row's who column says **Contributor** (with the GitHub login) or **Hive**.

- **Contributor rows** are the relay-connected contributor agents' tasks and dispatched `fix-pr` repairs, as before.
- **Hive rows** are the hive's own agents, shown only while an agent holds a specific issue or PR: a review the review planner dispatched to it, a fix dispatched after a changes-requested verdict, or a working agent whose current round acted on one item (claimed it, opened its PR, commented, labelled, reviewed). An idle or paused agent, an agent whose last item is from an earlier round, and roles that sweep a whole repo (supervisor, strategist, telemetry, operations and similar) are not shown, as rows or as a count. A dispatched fix stops showing once the PR has a newer commit than the one the fix was sent for, or two hours after it was sent.

A hive row is a sanitized projection on the public `/api/contribute/fleet` `work[]` array: `who: "hive"`, `agent_name`, `agent_role`, `repo`, `number`, `url`, `activity` (`fixing`, `reviewing`, `rework` or `ci_repair`), `started_at`, `cli_backend` and `model`. It never carries prompts, kick logs, pane output, summaries or tokens; those stay on the operator-only APIs. A hive row for a repository outside the hive's public repositories is shown only to callers holding a dashboard role; anonymous callers see hive rows for public repositories only. Contributor rows carry `who: "contributor"`, and `role` when the contributor's relay is acting as one of the hive's agent roles (the same value as `clankers[].role`, for example `scanner`). A relay doing ordinary contributor work has no `role`.

Scope chips: **Everyone** (the default, formerly *All contributors*; still `data-scope="all"`) shows both kinds of row, **Hive** shows only hive rows, **Contributor** shows only the contributor rows that have no `role` (every status filter applies, including **Done**), **Acting as agent** shows only the contributor rows that have a `role`, each marked "acting as" with the role name ([#26590](https://github.com/hivecommons/hive/issues/26590)), and **Mine** is unchanged: it shows the viewer's own rows whatever their role and never matches a hive row. The status filters include hive work: **Active** includes every hive row, **New work** shows only fresh work running now (a contributor's issue task, or a hive agent fixing an item that is not at a repair stage; no PR repairs, reviews or CI repairs), **Reworking PRs** includes hive rework and CI repair and a hive agent fixing a PR at `stage/070-fixing` or `stage/074-adopted-by-hive`, and **Review requests** includes hive reviewer work. **Done** still lists contributor completions only.

Each status button and each scope button shows a number: how many items the list holds if you click that button and leave the other group as it is ([#28148](https://github.com/hivecommons/hive/issues/28148)). With **Acting as agent** selected, the number on **Reworking PRs** counts only repairs by relays acting as a hive agent. The number on a selected button equals the item count in the card header. The types overlap (**Active** includes new work and repairs), so the numbers do not add up to **All**, and **Done** counts at most the newest 30 completions. The numbers update as work starts and finishes.

A search box between the card's title and the filter buttons filters the list as you type ([#28672](https://github.com/hivecommons/hive/issues/28672)). It ignores upper and lower case and matches the repo, the number (with or without `#`, so `#123`, `123` and `owner/repo#123` all work), the title, and who works on the item: a contributor's login and the role its relay acts as, or a hive agent's name and role. It works together with both groups of buttons, **Done** included, and the numbers on the buttons and in the card header count only the rows that match. **Done** still searches only the newest 30 completions, whose rows have the repo and number but no real title. The box keeps its text and cursor when the card is redrawn every few seconds, the clear button or Escape empties it, and when nothing matches the card names the search text instead of saying there is no work. The search is a view only: it changes nothing on the hive, not the order of the rows and not which rows a viewer may see, and it is not kept after a reload.

### eval tasks

An eval task is the same issue run by two or more relay configurations so their results can be compared ([#22316](https://github.com/hivecommons/hive/issues/22316)). An operator queues issues with `POST /api/contribute/eval/tasks`, each pinned to a `base_sha` ([#22339](https://github.com/hivecommons/hive/issues/22339)).

**Opt-in.** A relay opts in on `auth_response` with `capabilities.eval: {"opt_in": true, "max_per_day": N}`. Without it the hub never offers an eval task. `max_per_day` defaults to 1 and is capped at 100. The hub also counts eval tasks it handed each relay identity over a rolling 24 hours, and that count survives reconnects and restarts.

**Lowest priority.** The hub considers the eval queue only after production selection found nothing for the relay (`no_matching_work` or `queue_empty`). A fix task, an issue, or any other refusal wins. Role-mode, standby, quota-held and busy-elsewhere relays are never offered one.

**Distinct configurations.** The configuration is `backend/model/effort` from the relay's handshake. Each entry goes to `wanted_configurations` (default 2) different configurations, never twice to the same one, and retires once that many results are recorded.

**The frame.** An eval dispatch is an `eval_assign` frame, not `task_assign`, carrying `eval_id`, `repo`, `number` and `base_sha`. It holds no claim, lease or scoped token. The hub never claims, assigns, labels or comments on the GitHub issue for it, and the relay must not push, open a PR or comment while it runs.

## Reconnecting without losing in-flight work

The relay heartbeats every 30 s and reconnects with exponential backoff (1 s to 60 s). A drop inside that window is meant to be invisible to the agent: the relay keeps its task locally, re-asserts it on the new socket, and carries on typing into the same tmux pane.

**A slow answer is not a dead connection.** The hub closes a socket with `1001 heartbeat timeout: no pong within the heartbeat window` when it has seen no pong for 90 s. It reads `ping` and `pong` on the socket's own goroutine and handles every other frame on a per-connection worker, one at a time and in the order they arrived, so a `ready` whose task selection is waiting behind other relays never holds up liveness ([#26207](https://github.com/hivecommons/hive/issues/26207)). Before that change selection ran on the reading goroutine, and a hive with enough relays closed every one of them every 90 s while they waited for an answer. Three consequences a relay author can rely on: a relay that re-sends `ready` before its first is answered has at most one waiting per kind (`fix_only` or not), the newer replacing the older; a `ready` that has not started when the socket closes is dropped; and frames already received (a `task_complete` sent just before a drop) are still handled before the hub tears the connection down. A connection with more than 256 frames waiting is closed with `1008 too many unprocessed frames`.

Three things have to line up for that to work.

**The hub keeps the lease across a disconnect.** Every release path — `task_complete`, `task_failed`, a `ready` that abandons, an operator requeue or yank, the wedged-task backstop — revokes the server-issued lease, and a revoked lease is terminal. A plain socket drop deliberately does not, which is what leaves something for the returning relay to re-adopt.

**The relay proves it owns the task.** On reconnect it sends `task_accepted` followed by a `task_progress` carrying the `task_gen` the hub issued in `task_assign`. The hub honours the resume only when that claim matches the lease it recorded, exactly, on identity, task id, repo, number and generation, and only while the lease is unexpired. Ownership is never rebuilt from the relay's own fields, so a client cannot assert a task it was never given. A relay too old to echo a generation sends `0` and is asked to `ready` for fresh work instead. A fix that preempted the primary task is re-asserted too, with a `task_progress` under its own task id sent before the primary's ([#27941](https://github.com/hivecommons/hive/issues/27941)). No `task_accepted` goes with it: the hub acts on that message only for a task the new connection already holds, and it adopts the fix from the `task_progress` alone.

**The lease has to still be alive.** The window is `leaseTTL` (15 minutes, the same as the wedged-task timeout) measured from the last accepted `task_progress` — not from assignment. This is the part [#4260](https://github.com/hivecommons/hive/issues/4260) fixed: the expiry used to be stamped once at assignment and never moved, so a task that had been reporting progress for more than 30 minutes was correctly never reclaimed as wedged, yet its lease had quietly expired. The next drop, however brief, produced this:

```
Reconnected while working on kubestellar/hive#4203 — resuming
Task revoked: ct-hivecommons/hive-4203-… — no active lease for this task
Task assigned: issue kubestellar/hive#4203 — …
Task prompt sent to CLI
```

That last line types a fresh prompt into a pane whose CLI is still mid-turn, interrupting it. Renewing the lease on every progress report keeps the two clocks together: a task the hub still considers alive is a task the relay can still resume.

**A blip is not an abandonment until the grace window says so.** The re-adoption check above is zero-width for a `1006`: the hub processes the dead socket the instant its read fails, while the relay does not even start redialing for `BASE_RECONNECT_DELAY_MS` (1 s). So on a real network blip the release always won the race, and every blip wrote an `abandoned_disconnect` run row plus a "released: connection lost" activity row for a task that resumed one second later — 11 phantom rows across 17 completed tasks in one 3.5-hour run ([#7838](https://github.com/hivecommons/hive/issues/7838)). The visible booking now waits `HIVE_CONTRIBUTE_DISCONNECT_GRACE` (default 5 s); at the deadline the hub re-runs the re-adoption check and also asks whether a completion/failure row has since been written for the task id, and writes nothing if either is true. The short release cooldown — the double-assign hedge — is still booked immediately and still withdrawn by the resume, so the window is covered either way.

**Who wrote the PR does not change the stand-in rule.** Clanker PRs are adoptable on disconnect regardless of the owner's repo role: once the nudge window passes with the contributor's clanker gone, the hub's hive adopts a maintainer's `author/clanker` PR exactly as it adopts anyone else's (`governor.labels.stage.adoption.maintainer_policy`, default `adopt`; `ask` asks an owner first and adopts when the question goes unanswered, `never` opts out).

**The lease has to outlive the hub process.** Leases used to live only in the hub's memory, so a restart — which self-upgrade rolls ([#5391](https://github.com/hivecommons/hive/issues/5391)) make routine rather than rare — emptied the registry while every relay carried on working. After the roll *no* in-flight resume could match, and each one produced the same four lines above, this time for a reason the relay could do nothing about ([#5681](https://github.com/hivecommons/hive/issues/5681)). Observed 2026-09-02: revoked at 14:24:40, the same issue reassigned to the same relay at 14:24:44, discarding two and a half minutes of a turn that was progressing normally. The registry is now written to `/data/contributors/task-leases.json` (owner-only) on every assignment, renewal and release, and read back at startup, so a restart is just a longer-than-usual disconnect.

This does not loosen who may claim what. The restored record is one the *hub itself* wrote, and a resume is matched against it exactly as before; a lease whose window has already passed is dropped at startup rather than restored.

The lease also keeps the time the task was first assigned (`assigned_at` in the registry). A resumed task is a new connection that never saw the assignment, so the run log measures the run's `duration_s` from that stored time, across a socket flap or a restart. A lease written before the field existed has no start time, and its run is booked without `duration_s` rather than with a guess.

**An owner can move a run back a stage without revoking it** ([#8350](https://github.com/hivecommons/hive/issues/8350)). A staged lease normally only moves forward, one stage at a time; when the work has to step back, for example a plan the owner rejected after the run had already moved on to implement, `POST /api/runs/{key}/reset` with `{"to": "plan", "reason": "..."}` moves the lease to the earlier stage instead of deleting it. The move is owner-only, refuses the same or a later stage, mints a new generation so the relay still working under the old one is fenced exactly as it would be by an advance, persists before answering, and records the reason on the agent audit sink, the lifecycle timeline, and the `stage_completed` hook payload, so `/api/runs/{key}` shows the earlier stage, the new generation, and why.

**A lease that can be resumed is a hold** ([#7773](https://github.com/hivecommons/hive/issues/7773), extended to the holder's own ask by [#29086](https://github.com/hivecommons/hive/issues/29086)). While a relay is disconnected, the hub excludes the issue its unexpired lease names from every other contributor's `ready`, for exactly as long as that lease is re-adoptable — until the task is released or the lease expires. Since #29086 the hold names the holder identity's own `ready` too: one contributor identity can run several relay connections ([concurrent isolated relays](#concurrent-isolated-relays)), and one connection asking for work says nothing about a task another connection of the same identity is still running, so a live lease no longer lets the holder's other connection be handed the same item — the duplicate-PR pairs #29086 was filed for. A holder that wants its task back gets it the one way that always worked, resuming through `task_progress`, never through a fresh `ready`. Before this, the only things keeping a disconnected relay's issue out of `selectTask` were the live-connection scan (which no longer saw it) and the ten-minute release cooldown the disconnect books, while the lease stayed re-adoptable for the lease length (then thirty minutes, now fifteen) from the last progress report. Between the two, an outage of ten to thirty minutes — a laptop sleeping, a VPN dropping — left the issue offerable *and* resumable: a second contributor was handed it, the first relay came back and resumed it with a fresh credential, and both opened PRs. #5681 had applied the hold to restored leases during a two-minute post-restart grace; it is now the rule for every lease. The cost is real for a relay that never returns — its issue stays parked for the length of the lease rather than the ten-minute hedge — and it is the price of the invariant that the same issue is never offerable to any contributor — its holder's own identity included — while resumable by its holder.

A resume that is genuinely refused — an operator yanked the task, or the relay stopped reporting for longer than the lease window — still ends in `task_revoke`, and that is correct. The relay clears its task and asks for new work.

**A hold on contributors is not a hold on the hive's own agents** ([#13579](https://github.com/hivecommons/hive/issues/13579)). The lease hold above keeps *other contributors* off a disconnected relay's issue. The issue *claim* that travels with the lease is a different thing: it is what the governor's live-claim filter reads, and while it is live the scanner and coder log `withholding issue: live issue claim` and leave the issue alone. Before this, a disconnect released the lease's short cooldown and nothing else — the ranked-ledger claim stayed, and because the hub narrated only operator releases on GitHub, even a claim the ledger *had* released kept reading as live on the forge until its `until=` lapsed (the 🔒 marker is never edited; only a `<!-- hive:release -->` marker naming it ends it early). A relay in a reconnect loop — connect, be handed the issue, drop the socket a minute later, redial, resume the same lease, renew the claim — therefore kept one issue claimed indefinitely: #13579 sat unclaimed by anything that would work it for 15 hours behind 18 such drops. These rules now hold:

- **A disconnect release releases the claim.** Once the [#7838](https://github.com/hivecommons/hive/issues/7838) grace window has passed without the task being re-adopted or finished, the hub releases the ledger claim (reason `released on disconnect`), clears the lease's mirror of it, and — like every release that ends a claim before its `until=`, including `lease revoked` and a lease that aged out unresumed (`lease expired`) — posts the release marker and removes the claim labels, so the issue is claimable by hive agents on their next eval cycle. The lease itself stays resumable; a relay that does come back re-asserts the claim on resume, and if a hive agent took the issue meanwhile the ledger keeps the higher claim and the relay is preempted the usual way. A forge marker this hive wrote is in any case believed only while its own ledger still holds the claim, so a budget-suppressed release comment cannot leave a phantom hold.
- **A claim whose holder vanished is reaped.** The disconnect release above needs the connection it is tearing down. A relay process that is killed, a spoke or hub that restarts, leaves the ledger claim with no connection and no lease release, so the issue kept rendering `Claimed · @x's clanker` while no socket for that holder existed. The hub's claim liveness reaper now releases a contributor claim whose holder has had **no live contributor connection at all** for `governor.claims.liveness_grace_s` (default `300` = 5m; negative turns it off), through the same `releaseClaimForLease` path the disconnect release ends at: release marker posted, claim labels removed, `ClaimReleased` stage fact emitted, lease kept resumable but its claim mirror cleared. A claim is released when its holder is absent past the liveness grace, or connected but not working that item past the shorter 2-minute idle grace; human claims and PR-held claims (a covering PR keeps those alive on purpose) are never candidates (the rework call above is the one other rule that releases an online holder's claim), a claim renewed inside the window restarts the window, and a claim re-asserted during it is not released. An **unattributed** claim — no holder session: a legacy write, or one rebuilt from the forge marker or an assignment — is judged on the item alone ([#26272](https://github.com/hivecommons/hive/issues/26272)): it is released after the same liveness grace once no relay connection's current task is the item and no live role-work lane claim covers it, through the ledger's revision release (the terminal step the `releaseClaimForLease` path ends at; there is no lease to clear), and an open PR by its holder that covers the issue keeps it. "Working the item" reads the role-work lane claim store as well as relay connections, because a lane worker holds a lane claim, not a relay task. The same grace applies to a hive agent's claim: it has no socket behind it, so the reaper asks the agent runtime for the agent's state. An agent the runtime reports **stopped or failed**, or no longer defines at all (a materialized replica scaled in or killed, like `scanner-3` on hive's own hive, [#25097](https://github.com/hivecommons/hive/issues/25097)), has its claim released after the window — the `liveness_grace_s` minutes, not the 2h `agent_ttl_s` an agent claim otherwise waits out. "Still there" means running, idle between kicks (a sandboxed agent has no process while it waits) or paused (an operator parked it): those keep the claim. A state verdict — stopped, failed, not defined — is an answer; a lookup that cannot reply (a busy manager lock) is unknown, and unknown is never a verdict. On a hive with no agent runtime wired, agent claims are left to their own TTL. The freed issue is withheld from no producer on the next cycle, so the scanner/coder and adoption see it as free; an already-running relay that redials after the release re-asserts the claim on resume exactly as it does after a disconnect release.
- **A claim kept alive by presence alone is bounded by evidence** ([#26491](https://github.com/hivecommons/hive/issues/26491)). Every other release rule asks whether the holder is *there*; none asks whether the holder is *doing anything*. A relay whose connection is live, whose current task is the item and whose lease keeps renewing on `task_progress` renews its issue claim with every ping — a scanner worker's claim on an automated alert issue was renewed that way for 20 hours with no branch, no pull request and no comment, keeping every other producer off the issue. `governor.claims.no_evidence_release_s` (default `1800` = 30m; negative turns the rule off) bounds that: a contributor claim whose holder is working the item is released once that long has passed since the claim was taken with **no sign of work on the item behind it** — no pull-request evidence on the claim, no open pull request by the holder that the duplicate-PR ledger records as covering the issue, no pull request under the hive's own login that cross-references the issue within the window, no change in the relay session's captured output or session-transcript write while its heartbeat and lease stayed fresh, no comment, referencing commit or pull request by the holder on the issue within the window ([#26654](https://github.com/hivecommons/hive/issues/26654)), and no push by the holder, within the window, to a branch of the repository whose name carries the issue's number ([#27695](https://github.com/hivecommons/hive/issues/27695)). The clock runs from the claim's `ClaimedAt`, which a renewal does not move, so pinging cannot reset it; a comment or commit restarts the window and a pull request lifts the rule for good. Changing session output — a pane or captured-output change, or the task_state/last_write_unix piggyback of [#29473](https://github.com/hivecommons/hive/issues/29473) — is the relay's own report about itself, so it counts for at most 3 hours past the claim was taken; past that bound the claim is judged like any quiet one, and only the work question — whose answers carry their own bound — can still hold it. A relay pushes with a token of the hive's App, so a commit that names the issue counts under the App's login too. The release mirrors the wedged-task backstop rather than the reaper, because the relay is live and its task must not outlive the claim: the task slot is cleared and the assignment generation bumped (the worker is fenced), the lease is revoked (a later `task_progress` cannot re-adopt the task), the claim is released through the revision-guarded path with the reason `claim held past the no-evidence window with no sign of work on the item`, the short release cooldown closes the double-assign window, and the reclaim cooldown (`reclaim_cooldown_s`) keeps that holder off the item while every other contributor may take it at once. The relay is told with `task_revoke` and re-readies for other work. A paused or parked task is out of scope (the pause and park clocks hold and release those), and so is a PR-held claim. A person's claim has the same window: it is released, with one plain comment and no question to the owner, once the claimant has shown no comment, commit, pull request or pushed branch for the issue for that long; an open pull request of theirs keeps it, a draft only until it has been idle for `governor.claims.idle_draft_release_s` (default 60m) ([Claimed is a short state](simple-workflow.md#claimed-is-a-short-state)). A hive agent's claim has the same window; for it a claim, a start comment, a pull request or a commit that names the issue counts, and other comments do not. A relay that declares `work_question_v1` is asked before the release, and a proven answer can hold the claim for a bounded time; see [The hive asks a quiet worker before it takes the task away](#the-hive-asks-a-quiet-worker-before-it-takes-the-task-away-work_question_v1).
- **Repeated drops put the issue in contributor cool-off.** The hub counts disconnect releases per issue; at `governor.claims.contributor_flap_threshold` drops (default 3) inside `contributor_flap_window_s` (default 2h) the issue is withheld from *every* contributor — `selectTask` skips it and a `task_progress` resume of its lease is refused with `task_revoke` — for `contributor_flap_cooloff_s` (default 6h). Hive agents are not withheld; the work detail says `contributor cool-off: 3 drops in 2h0m0s; hive agents may claim it`, and one INFO line names the issue and the cool-off deadline when it trips. In-memory: a hub restart forgets the drops (the claim release is the durable half). A negative threshold turns the cool-off off.
- **Contributor claims cannot starve hive agents.** An issue continuously withheld from hive agents by contributor claims for `contributor_starvation_s` (default 4h; negative turns it off) with no PR evidence on the claim stops being withheld: the claim becomes advisory, the issue stays actionable with the reason `Contributor claim by <login> is advisory: contributor claims have withheld this issue from hive agents for 4h0m with no PR`, and a hive agent may claim it (the ledger's takeover hook then stops the relay). Agent, human and external claims are never overridden.
- **An issue the owner filed moments ago is the owner's to claim first.** An issue whose author is an owner or maintainer (author association `OWNER`, `MEMBER` or `COLLABORATOR`) or this hive's own App/bot is withheld from the contributor lane for `governor.claims.contributor_grace_s` (default 900 = 15m; negative turns it off) after it is filed ([#18898](https://github.com/hivecommons/hive/issues/18898), child of [#18890](https://github.com/hivecommons/hive/issues/18890): #18866 and #18880 each grew a contributor PR because the lane claimed the issue seconds after filing, before the owner or the owner's dispatcher could). Inside the window `selectTask` and the Ready queue skip the issue (Withheld reason `owner_grace`), and a contributor's fresh ledger claim is refused with `owner grace: filed by <login> 3m ago; contributor claims wait 15m unless a person adds `help wanted``. A person adding the `help wanted` label after filing (a timeline `labeled` event whose actor is not a bot) waives the grace within a minute, because that is the owner opening the issue to outside help. The hive remembers a refusal for one minute and an admission for the rest of the window, so scanning the queue does not read GitHub again for every new issue. Only a *fresh* claim waits: a lease already live is not touched, hive agents are never held off, and an issue filed by an outside reporter is not delayed.
- **A person's claim outside the ledger releases the contributor and yanks the task.** An owner or maintainer who assigns the issue (the operator's dispatcher runs `gh issue edit --add-assignee` plus a plain "Claimed; fix in progress." comment), comments `/claim`, or applies `hive/claimed-by-human` by hand outranks a live contributor lease even though none of it is made through the ledger ([#18899](https://github.com/hivecommons/hive/issues/18899), child of #18890: the owner claimed #18866 at 03:21Z and the contributor opened #18870 at 03:32Z). The contributor claim's admission check reads those signals: a renewal meeting one releases the claim at once and the five-minute release tick catches the rest, with release reason `human claim: assigned by <login>`; the relay task is yanked like a takeover (or a disconnected relay's lease is revoked so a reconnect cannot resume it), the lane is handed other work, and the person is recorded as the ledger holder. While the claim stands a fresh contributor claim is refused and the hive does not adopt a contributor PR for the issue (stage tracker: "an owner or maintainer has claimed the issue"). The contributor's own comment never counts against it, and neither does an assignment someone else made of them (a maintainer handing the issue over); their own self-assignment does — the owner's sessions and the owner's relays share one login, so it holds a relay under that login for 24 hours; after that the issue is work for a relay under that login again, while every other worker is still held by the assignment until the person unassigns ([#26367](https://github.com/hivecommons/hive/issues/26367)). The one exception: an author's self-assignment made within a minute of filing the issue is not a claim — filing is not claiming ([#26654](https://github.com/hivecommons/hive/issues/26654)) — and because the assignment stays on the issue it never counts later either; a self-assignment made after that first minute does count. Unassigning stops the assignment signal but does not release a claim the ledger already recorded, which runs to its TTL or a release; commenting `/unclaim` (the holder, or a hive owner) releases the claim; and removing a hand-applied `hive/claimed-by-human` releases the claim that label made (the holder's removal, or a hive owner's as an audited override; anyone else's is ignored, like their `/unclaim`). A hand-applied label is a person's claim on every hive ([#25982](https://github.com/hivecommons/hive/issues/25982)): with claims on, the stage sweep records it as the labeler's claim in the ledger, dated by the label — one application is one claim of `governor.claims.human_ttl_s` from when it was applied, released sooner at the no-evidence limit like any person's claim — instead of removing it, and it holds agent sessions running under the labeler's own login too ([when your agents run under your own login](maintainer-commands.md#when-your-agents-run-under-your-own-login)). Only the hive's own label writes are the ledger speaking, never a claim; telling the two apart needs the hive to run as a GitHub App, and on a personal-token hive the label behaves as before that change. See [maintainer commands](maintainer-commands.md#claiming-an-issue).

**Not every task has a lease, and one of them is the relay's own.** After every fifth completion the relay runs a *PR review cycle*: it stops taking new issues and asks its agent to look over the open PRs it has filed, so review comments get answered. That task is built locally — a `pr-review-…` id, `number: 0`, no `task_assign`, no lease — and for a long time the reconnect path above did not know the difference. It re-asserted the review to a hub that had never heard of it, the hub refused under exactly the server-issued-lease rule described above, and the relay treated the resulting revoke as terminal: stop the agent, relaunch the CLI, ask for fresh work ([#5715](https://github.com/hivecommons/hive/issues/5715)). The tell was in the log line itself — `Reconnected while working on kubestellar/hive#0 — resuming`, naming an issue number that does not exist. On a hive where 1006 closes are routine (29 in under four hours in the report) a review that takes a couple of minutes almost never survived to finish, so PR review coverage silently did not happen.

Locally-created tasks are now marked as such, and two things follow. The relay never sends a hub *ownership* frame — `task_accepted` or `task_progress` — for one, because there is no lease for the hub to confirm and the request can only ever be answered with a revoke. And a revoke that names one is ignored rather than acted on: a revoke is terminal because the work now belongs to someone else, and for a task no hub ever owned there is nobody for it to belong to, so the agent's turn is still valid. The two are independent — the first stops the relay provoking a revoke, the second makes the review survive one arriving for any other reason. Everything else is unchanged: the review still runs, still ticks locally, and still reports `task_complete` followed by `ready` when it ends, which is what puts the contributor back in the rotation. Nothing about a hub-assigned task's resume changes.

**What the review cycle reviews, and when it runs.** It used to review the repo of the single task that had just finished, and it fired on completions rather than on PRs shipped. Both are wrong, and together they meant it routinely reviewed nothing ([#6664](https://github.com/hivecommons/hive/issues/6664)): a contributor working across eleven repos had PRs in ten of them permanently unreachable, because the cadence is per-five-completions rather than per-repo and so coverage never catches up; and a task that correctly concludes `no_work_needed` still advanced the counter while guaranteeing that repo had no new PR. Observed: a cycle whose five triggering completions were *all* `no_work_needed` ran `gh pr list --repo projectbluefin/utah --author @me --state open` against a repo with zero PRs, while twenty open PRs across eleven repos went unreviewed.

The cycle is now scoped to **every repository a hub in this session has assigned work for** — one `gh pr list --repo <repo> --author <you> --state open` per authorized repo. The repos work landed in since the last cycle are named first as an ordering hint, but every authorized repo is listed; narrowing to one of them is the [#6664](https://github.com/hivecommons/hive/issues/6664) bug.

That scope replaced an account-wide `gh search prs --author @me --state open` ([#6908](https://github.com/hivecommons/hive/issues/6908)). Spanning the account fixed the coverage half but skipped the correct scope in between, and the next sentence of the prompt is *address the feedback, push fixes, and respond* — so an account-wide sweep ends with an agent pushing commits to whatever the token's owner happens to have open, including PRs they wrote by hand in repositories no hub manages. Observed: a session configured against two hubs enumerated 26 open PRs across five unrelated repositories before the operator stopped it. Two mechanics made that more than a scoping preference: `gh search prs` was not covered by the wrapper's `--author` identity check (which gated on `list`), and `--author @me` resolves server-side to the **token's user** — the human operator — because contributor mode deliberately keeps that resolution while [#4044](https://github.com/hivecommons/hive/issues/4044) rewrites to a bot identity only for staff agents. The prompt now names `HIVE_CONTRIBUTOR_USERNAME` instead of `@me`, the per-repo listings sit back on the wrapper's author-checked path, and `gh search prs|issues --author` is identity-checked there too. If no hub has assigned work yet, the cycle does not run at all: an empty scope means review nothing, never fall back to the account.

Authorization accrues from `task_assign` and is never reset. The relay checks for a review every fifth completion if it has opened at least one PR since the last round. A PR opened on completion 3 can trigger the round on completion 5. If a hold prevents the round, the relay keeps the count for the next multiple of five. Fix tasks and review tasks advance the completion count, but their PRs never trigger a round.

Several relays can share a GitHub account. Each interactive relay records the URLs returned by successful `gh pr create` commands for its assigned repository ([#27812](https://github.com/hivecommons/hive/issues/27812)). A URL mentioned in the pane can still appear in the task report to the hub. Only the relay that recorded the create includes the PR in its review prompt. The agent checks those PRs against the open list and moves on after a push without waiting for CI.

The relay keeps earlier PRs in scope across rounds and removes ones GitHub reports as closed or merged. An incomplete or failed lookup leaves the remaining URLs in place. The relay skips the round if none remain. A restart starts a new list, and the hive can still dispatch rework on earlier PRs.

The prompt also asks for `HIVE_VERDICT: complete` now. The review cycle was the one task type that never got [#5376](https://github.com/hivecommons/hive/issues/5376)'s completion sentinel — purely because its prompt is assembled in the relay rather than by the hub — so it could only ever finish through the terminal-chrome inference that [#5353](https://github.com/hivecommons/hive/issues/5353) documents as having produced thirteen separate issues.

**A dropped socket is not a failed issue.** The disconnect books a short cooldown on the issue so a second session cannot pick it up during the reconnect window and file a duplicate PR ([#2356](https://github.com/hivecommons/hive/issues/2356)). That cooldown no longer counts toward the consecutive-failure quarantine: three drops on a flaky connection used to park a perfectly workable issue for six hours with nothing having actually failed. Real failures — `task_failed`, the relay's own progress watchdog giving up, the wedged-task backstop — still count, and still quarantine. The one `task_failed` that does not is a provider-quota refusal, which says nothing about the issue; see [The hub holds a contributor whose provider is out of quota](#the-hub-holds-a-contributor-whose-provider-is-out-of-quota).

### The relay's max-duration ceiling is a progress lease

[#5321](https://github.com/hivecommons/hive/issues/5321). `MAX_TASK_DURATION_MS` (30 minutes) bounds how long a task may go **without observed forward progress**, not how long it may take. Every progress tick that sees new pane output re-arms it from now, so an agent that is working keeps its lease indefinitely. `ABSOLUTE_TASK_DEADLINE_MS` (4 hours, `HIVE_ABSOLUTE_TASK_DEADLINE_MS`) is the backstop that nothing re-arms, for the pathological case of a process that prints forever without finishing.

It was previously a flat wall-clock kill, armed once at task start and never re-armed. That made any task whose honest duration exceeded 30 minutes impossible rather than merely slow. Observed live on 2026-08-31 it killed an agent that had already committed and pushed and was blocked on a full `go test` run; the hub booked the task `failed` 57 seconds before that task's own PR was opened, and returned the issue to the failure cooldown. The work survived only because the agent chose, unprompted, to finish and file the PR anyway.

This aligns the relay with the hub, which has been progress-driven since [#4260](https://github.com/hivecommons/hive/issues/4260): `leaseTTL` is re-stamped on every accepted `task_progress`, and `reclaimExpiredLeases` never reclaims a task that keeps reporting. The relay's blind timer was the only remaining wall-clock kill.

Crossing either ceiling is reported with `failure_kind: environment`. It is a statement about this runtime — the relay could not see the work finish — not a judgement that the agent failed its task. The old path passed no options at all, so an infrastructure ceiling was recorded as a plain task failure.

**The lease looks before it fails** ([#7662](https://github.com/hivecommons/hive/issues/7662)). A pane that has not changed for the whole window is silent either because the agent hung or because it *finished* and nothing credited it. Observed live on OMP: the agent printed `HIVE_VERDICT: complete` and opened a PR, but OMP draws its Advisor notes, a clipboard toast and the input box under the agent's last line, so the sentinel was 17 rows up — outside the 15-row window the tick loop then scanned — and the chrome-idle counter never accrued because that chrome repaints every check. The lease expired and a finished task was handed back as an environment failure. Three things changed: the verdict is now scanned over the same deep window as the PR URL (`PR_SCAN_LINES`, 400 rows; the [#5650](https://github.com/hivecommons/hive/issues/5650) dispatch baseline reads the same window, so a previous task's line deeper in scrollback is still recognised as stale); an idle-grace restart logs the rows that differed between the two frames, so a repainting meter is one look to diagnose; and lease expiry itself checks the pane first — a fresh verdict completes the task as `verdict`, a PR `resolveTaskPR()` confirms as this task's own completes it as `chrome_idle` with `pr_url` set for the hub to verify and link, and only then is the silence reported as an environment failure (naming any PR URL it saw but could not attribute).

The hang case these ceilings nominally guard is covered better and sooner by the pane-stall detector above: 20 minutes of byte-identical output, confirmed over `PANE_STALL_CONFIRM_TICKS` ticks. The headless path has no pane to scrape, but its progress frames carry a redacted tail of changing captured output for the hub's quiet-claim check; its one-shot child is still bounded by the absolute backstop directly (`HIVE_HEADLESS_TASK_TIMEOUT_MS`). Its captured output is bounded too ([#7739](https://github.com/hivecommons/hive/issues/7739)): the relay keeps only the last `HIVE_RELAY_MAX_OUTPUT_BYTES` (16 MiB by default) of the child's combined stdout/stderr, prefixing a truncation notice when the cap trips, so a CLI that prints forever cannot grow the relay's memory without bound while it waits for that backstop.

Every periodic `task_progress` heartbeat carries the session-status piggyback of [#29473](https://github.com/hivecommons/hive/issues/29473): `task_state` (the runner's coarse state, `working` while the task runs) and `last_write_unix` (the newest write to the CLI's own session transcript, whole seconds — the same read-only file set the model detection reads, scoped to the sessions this relay itself launched in its launch directory, best-effort and 0 when the backend has no known transcripts). One-shot frames — a reconnect resume, a pause re-state, a fix session's own frame — omit it; the first value a task's heartbeats report only seeds the hub's baseline, so a frame without the piggyback claims nothing. The hub treats a working state whose transcript write keeps advancing as in-flight session activity — the same keep-alive #29480 gave a changing pane snapshot, with the same 3-hour bound — and a relay that keeps heartbeating while its transcript stops advancing reads `Claimed · quiet` past `governor.claims.quiet_after_fraction` (default one third) of the no-evidence window, never plain `Claimed`; past the full window with no sign of work, the claim is taken back. The relay's clock is not trusted for it: only a `last_write_unix` that advances past a value the hub already saw moves the hub-side timestamp — the first value a task's heartbeats report only seeds the baseline, so a transcript untouched since before the claim reads as nothing — and clock skew can neither fake freshness nor lose it.

One pane state deliberately counts as busy even though the CLI looks idle:
Claude Code's silent API retry
([#5654](https://github.com/hivecommons/hive/issues/5654)). When the API
connection drops mid-turn, Claude Code does not print its `● API Error:`
chrome — it retries internally and renders a spinner countdown (`✻ Waiting for
API response · will retry in 1m 57s · check your network`) while the persistent
`⏵⏵` footer and the *previous* turn's `✻ Worked for …` summary are still on
screen. The retry countdown is a busy marker: the pane classifies as working,
the relay never types over a retry the CLI is recovering from on its own, and
the task is not booked idle-complete mid-turn. A retry loop that never resolves
is still bounded by the pane-stall detector and the absolute duration ceiling
above; genuine idle completion — the same chrome with no retry line — is
detected exactly as before.

### A frame the hub cannot read is a task that gets done twice

[#7932](https://github.com/hivecommons/hive/issues/7932). The hub reads contributor frames under a hard 64 KiB limit — `wsMaxMessageSize`, installed with `conn.SetReadLimit` (`pkg/dashboard/contribute_ws.go`). gorilla/websocket does not truncate an oversized message: it closes the connection with `1009 message too big` and the frame is **lost**. For a `task_complete` that is not a dropped log line, it is a reconnect loop — the completion never lands, the hub's lease outlives the close, the same task is handed back, and the agent redoes work it already shipped. Observed live on the Bluefin spoke: four `(exit 0)` completions against the same two issues, one of which had already opened a real PR, each followed by `closed (code=1009 message too big). Reconnecting in 1000ms…`.

It is a headless-mode failure in practice. The interactive path sends `TMUX_TAIL_LINES` of *terminal rows*, which cannot be large. A JSON-streaming backend such as pi (`--mode json`) puts a whole `tool_execution_end` event — embedded diff and all — on one **line**, so the same fifteen lines is routinely hundreds of KiB. The bound therefore belongs on bytes, not on a line count:

- **The relay trims at the choke point.** `sendTo()` — the one function every frame passes through — clamps each frame before it is written. `tmux_output` is held to `OUTPUT_TAIL_MAX_BYTES` (8 KiB) on every frame, because it is an audit *tail* for a human to read, not a transcript; the whole serialized frame is then held to the hub's budget, shrinking only the payload fields (`tmux_output`, `prompt`, `summary`, `title`, `reason`, `verdict_reason`) and never the protocol ones. `task_id`, `task_gen`, `result`, `pr_url` and `verdict` survive a clamp intact: a trimmed frame says less, never something different. A trim is logged, and a truncated tail carries a visible marker line rather than being silently shortened.
- **A single line can be larger than the whole budget**, which is exactly the pi case, so the trim keeps that line's tail rather than dropping the only line there is.
- **The hub states its limit instead of enforcing it silently.** `auth_ok` now carries `max_message_bytes`, and the relay clamps to whatever the hub advertises (less a small headroom), falling back to 64 KiB for any hub that says nothing — which is every hub released before this. Raise the two together: a hub that raises its ceiling now carries its relays up with it, and the number cannot drift between the halves.
- **Tripping the limit is logged on the hub too.** `ErrReadLimit` is not a `*CloseError`, so `IsUnexpectedCloseError` never matched it and the hub used to drop the connection with nothing in its log while the relay logged the 1009 at the other end of the same socket. It now names the bound that was exceeded.

### Provider quota parks the relay instead of burning a task per window

An exhausted provider quota and an authorization refusal are both unretryable — repeating the request changes nothing either way — and the relay treated them identically: fail the task, advertise `ready`, take the next one. For a 403 that is right. For quota it is a loop, because quota is a property of the provider **account**, not of the task: it applies to every task this contributor could be given, and it **expires**.

[#6541](https://github.com/hivecommons/hive/issues/6541) is what that cost. An agy contributor hit its quota and the relay kept asking for work; each assignment was refused seconds later with its own provider error ID — two rejections 45 seconds apart, confirmed as genuinely separate calls — so every cycle spent a provider round-trip, a hub assignment slot, and a hive issue marked failed, for a window agy itself stated as `Resets in 4h42m28s`. The relay had the reset time on screen and did not use it.

A quota refusal now parks the loop:

- **`ready` is withheld** for the duration, at the single point every frame passes through rather than at each of the eight call sites that send one. Frames about work already in flight — progress, completion, failure — still go out; only the request for *more* work stops.
- **A pushed assignment is declined**, immediately and with the reason, so the hub can offer it to a contributor who can actually run it. Withholding `ready` stops the relay asking; it does not stop a hub offering.
- **The window comes from the provider.** `Resets in 4h42m28s` is parsed off the banner, plus a small grace so the first re-ask is not one second early. A banner with no stated expiry — most backends print none — gets a bounded fallback instead, and the hold re-arms if the quota is genuinely still out. Each re-arm with no task finished in between doubles that fallback, from 15 minutes up to the same six-hour cap, so a quota that stays out does not cost a failed task every 15 minutes. A parsed window is capped, because the duration is provider text the relay cannot validate and a malformed `Resets in 999h` must not wedge a contributor out of the fleet. A dated reset has its own, longer ceiling: see [A hold can last days](#a-hold-can-last-days).
- **The operator is told once, clearly.** The banner previously lived only inside the agy pane while the relay log said `[environment]`; nobody reading the log could learn their quota was gone for four hours, or that switching model or backend was the remedy.
- **The failure says what happened.** `[environment] … the agent CLI is not visibly working` reads as a broken contributor host. The CLI was working perfectly and the provider said no, so the reason now says so.

Codex's `■ You’ve hit your usage limit` banner also enters this hold, including
when it is followed by the optional model-switch menu ([#9247](https://github.com/hivecommons/hive/issues/9247)).
The relay preserves the displayed reset information in its failure reason and
operator log. A clock time such as `10:21 PM` has no established timezone, so
this hold does **not** expire on a guessed deadline or the generic fallback.
It survives CLI relaunches and hub reconnects, even if the new pane looks idle.
A fresh quota reading captured after the refusal, with every window that counts
for the configured model above its reserve, releases it — a window scoped to
another model does not keep the hold armed
([#26660](https://github.com/hivecommons/hive/issues/26660)). Without a quota
reader, verify that the configured model
can run again, then restart the contributor relay explicitly. The relay never
selects the suggested model or purchases credits.

Only quota takes this path. An authorization refusal is not time-bounded, an operator has to change something, and parking the relay would hide it — a 403 still fails fast and stays available.

The `failure_kind` on the wire is still `environment`: the hub's kinds are `environment` / `task` / `unspecified`, and the field is advisory — the hub records and displays it and does not route or change a work item's failure cooldown on it. There is still no dedicated quota kind. The cooldown exemption [#6541](https://github.com/hivecommons/hive/issues/6541) asks for now exists on the hub, keyed on the failure reason: see [The hub holds a contributor whose provider is out of quota](#the-hub-holds-a-contributor-whose-provider-is-out-of-quota).

#### Headless mode reads the CLI's last line

A headless run has no pane to classify. When the one-shot CLI exits non-zero,
the relay looks at the **last non-empty line** it printed, and only that line,
matched from its first character, so the same sentence quoted earlier in task
output or inside a shell command cannot park the relay
(`headlessQuotaExhaustion` in `bin/lib/pane-classifier.js`). Each backend has
its own rule and the rules are never mixed:

| Backend  | Line                                                     | Release                                                                 |
| -------- | -------------------------------------------------------- | ----------------------------------------------------------------------- |
| `codex`  | `ERROR: You've hit your usage limit. ...`                | Only on confirmed recovery; its clock time has no timezone              |
| `claude` | `You've hit your weekly limit · resets Dec 1, 3pm (UTC)` | At the stated time; after a short bounded wait if no reset can be read  |

The Claude rule exists because of one contributor on a production hive. Their
Claude Code plan ran out of its weekly allowance, every task exited within two
seconds with the line above, and the relay, not recognising it, reported an
ordinary failure and asked for more. The hub gave it twelve assignments in
thirty hours. Each one put a ten-minute failure cooldown on an issue nothing
was wrong with, and three in a row park an issue for six hours.

That line is the only one seen live. The rule also accepts the other wordings
the CLI's own message builder has for the same refusal:

| Sentence                                        | When                                              |
| ----------------------------------------------- | ------------------------------------------------- |
| `You've hit your weekly limit`                  | A named limit: one or two words before `limit`    |
| `You've hit your limit`                         | No name: the fallthrough when overage is rejected |
| `You've hit your org's monthly spend limit`     | An organization spend cap (also `usage limit`)     |
| `You've hit your channel's monthly spend limit` | A channel spend cap (also `usage limit`)           |
| `You're out of usage credits`                   | Usage credits are spent                           |

The apostrophe may be straight or curly. After the sentence the line must end,
or continue only with a full stop or the `·` that introduces the reset, so
prose that merely starts the same way is not matched. `rate limit` is not
matched either: that is a short throttle and stays an ordinary failure.

The reset is read in the forms the CLI prints:

| Printed                         | Meaning                                                       |
| ------------------------------- | ------------------------------------------------------------- |
| `resets 3pm (UTC)`              | At most 24 hours away, including a reset that has just passed |
| `resets 3:30pm (UTC)`           | Any form, with minutes                                        |
| `resets Dec 1, 3pm (UTC)`       | Further off, in the current year                              |
| `resets Jan 2, 2027, 3pm (UTC)` | The year is printed when it is not the current one            |

- **The zone is the CLI's own.** In a contributor container started by `just
  contribute-hive` it is the host's zone — the recipe, and the built-in
  launcher, pass it as `TZ`
  ([#25504](https://github.com/hivecommons/hive/issues/25504),
  [#28648](https://github.com/hivecommons/hive/issues/28648)) and leave the
  container on `UTC` when they cannot derive one. A container started any other
  way is `UTC`; on a workstation it is a named zone such as `America/New_York`.
  The relay resolves whatever
  zone is printed, so it does not matter whether the relay and the CLI agree on
  a timezone. A wall time that a clock change skips or repeats may land an hour
  to either side, which is close enough for a hold.
- **A time-only reset that has just passed is not "tomorrow".** A task refused
  at 14:59:59 for a 15:00 reset is read at 15:00:01. Within ten minutes after
  the stated time the relay treats the reset as unread instead of parking for a
  day over a limit that has just lifted. The price is the other direction: a
  reset that really is 23 hours 50 minutes to 24 hours away reads the same, so
  the relay takes one fallback hold and reads it correctly on the next refusal.
- **A reset the relay cannot read gets the bounded fallback.** No reset on the
  line, no zone, a zone the runtime does not know, a date more than eight days
  away (a monthly spend limit can be), or the just-passed case above: the relay
  parks for the fallback window (15 minutes) and then asks for work again. It
  is never an open-ended hold that only a restart ends; that is kept for Codex,
  whose clock time has no zone at all.
- **The fallback backs off.** If the limit is still in force when the window
  ends, that one task fails and the relay parks again, for twice as long: 15
  minutes, 30, then 1, 2 and 4 hours, up to the six-hour ceiling. Any task that
  finishes for a reason other than a quota refusal puts the window back to 15
  minutes. The count is kept in the relay process, so a restart also starts
  over. This applies to every backend whose refusal states no usable reset
  time, not only Claude. The relay log states the wait each time and says that
  it grows while the provider keeps refusing.

The task the limit was first seen on is still handed back once, as an
`environment` failure with the CLI's line in the reason. Nothing after it is
attempted until the hold ends.

#### A hold can last days

A countdown such as `Resets in 4h42m28s` is capped at six hours. A dated reset
is not a countdown, and a weekly limit is routinely several days from its
reset; capped at six hours the relay would come back four times a day, and
every one of those returns is a real assignment that fails. So a calendar
reset the relay could read is held to its own ceiling of eight days instead,
and the relay resumes by itself at the stated time plus the usual small grace.

The relay log says so in plain words when the hold starts:

```text
┌─ PROVIDER QUOTA EXHAUSTED ─────────────────────────────────
│ You've hit your weekly limit · resets Dec 1, 3pm (UTC)
│ This is the provider refusing claude, not a fault of this machine.
│ The claude account limit is reached. Not asking the hub for work until 2026-12-01 15:00 UTC (in 3d6h0m), the reset the provider stated.
│ The relay stays connected and resumes by itself then. Nothing needs doing until that time.
│ To work sooner: switch AGENT_MODEL/AGENT_BACKEND, or upgrade the plan. If the limit lifts early, restart the relay.
└────────────────────────────────────────────────────────────
```

Three things to know about a long hold:

- **It lives in the relay process.** Restarting the relay forgets it. The relay
  then asks for work, and if the limit is still in force the first task fails
  once and the hold starts again with the same reset. That is also how to
  resume early when the provider lifts the limit before the stated time.
- **It follows the wall clock.** The relay re-checks the time every five
  minutes instead of trusting one long timer, because a timer can stop counting
  while a machine is suspended. A laptop that sleeps overnight still resumes at
  the stated time (or within five minutes of waking, if it was asleep then),
  not a night late.
- **The hub hears about it once per connection.** The `quota_hold` report
  below carries no duration, so a hold of days needs nothing new from the hub.

The interactive (tmux) path does not recognise this Claude sentence. How the
Claude Code TUI draws the limit is not recorded in this repository's tests or
fixtures, and a pane rule written from a guess could park a healthy relay.

### The contributor quota guard holds *before* the provider refuses

The section above is the reaction to a provider that has already said no. The
contributor quota guard ([#6833](https://github.com/hivecommons/hive/issues/6833))
is the reserve meant to make that refusal unnecessary: it reads a normalized
quota reading and declines new work while any window sits at or below the
configured reserve, so a contributor can leave a session running without it
spending the last of a subscription allowance.

The guard lives in one place — `evaluateContributorQuota` in
`bin/contributor-relay.js`, reached from the `task_assign` handler and from
`sendTo`. It was briefly implemented twice, and the copy that did **not** run is
where a fail-open fix landed while the defect stayed live in the copy that
gates work ([#6951](https://github.com/hivecommons/hive/issues/6951)). A test
now fails if a second unwired implementation reappears.

Six behaviours are worth knowing:

- **An unfamiliar window kind is still a limit.** The guard knows `session`,
  `short`, `five_hour`, `weekly` and `weekly_scoped`. A window of any *other*
  kind used to be skipped outright, so an exhausted window this build had not
  been taught admitted work — the exact fail-open the guard exists to prevent,
  and `weekly_scoped` is proof that providers add kinds. Every window is now
  measured, and an unrecognized one against the base reserve, since the
  short/weekly overrides key off the kind.

- **The hold says which of those two it is.** A hold on a known kind reports
  `guarded`; on an unrecognized kind, `guarded_unknown_window`, and the banner
  names the kind. The refusal is identical — the distinction is so an operator
  can read "your weekly quota is low" apart from "your provider reported
  something new", the second being also the signal that any short/weekly
  override did not apply to that window.

- **Copilot's `monthly` window is deliberately such a kind.** GitHub Copilot
  meters premium requests per calendar month
  ([#6980](https://github.com/hivecommons/hive/issues/6980)) — there is no
  rolling five-hour or weekly window to map it onto. Rather than growing the
  documented kind set (and its reserve-override surface) for one provider, the
  recorded decision is that the `monthly` window the Copilot adapter emits is
  governed by the **base reserve** (`HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT`)
  through the unrecognized-kind path above: enforced, held as
  `guarded_unknown_window`, with the kind named in the banner. The
  short/weekly overrides do not apply to it. Note also what the adapter can
  and cannot read: the documented usage endpoint reports **consumption only**,
  so the window (and its percentage) exists only when the operator states the
  plan's included allowance in `rotation.providers.<name>.monthly_allowance` (or,
  for a standalone contributor, `HIVE_CONTRIBUTOR_COPILOT_MONTHLY_ALLOWANCE`);
  without it the adapter reports an explicit unknown carrying the consumed
  count, never a guessed percentage.

- **A hold can lift by itself.** Every other `ready` in this relay is
  event-driven — a task completing, a CLI recovering — and the guard suppresses
  `ready` precisely when there is no task to complete. Without a re-arm, one
  suppressed `ready` between tasks meant the relay never asked for work again
  for the life of the process. A held relay now re-reads its source every
  `HIVE_CONTRIBUTOR_QUOTA_RETRY_MS` and re-advertises on the first reading that
  clears every effective window reserve. An explicit contributor pause outranks
  that: headroom coming back is not consent to undo a deliberate "stay paused".

- **An unreadable reading is `unknown`, not headroom, and never fatal.** A
  reading file caught mid-write used to raise `SyntaxError` out of the hub
  message handler and take the relay with it. A missing, malformed, or torn
  file now reads as `unknown` and **holds** — the retry above is what bounds
  that hold, so a transient torn read costs one retry interval rather than a
  wedged relay.

- **With no reading source at all, the relay holds work and says so.** The guard
  defaults to `ask`. On a supported backend with the reading publisher running,
  a reading now reaches the guard by default (kubestellar/hive#6987 — see "How
  the reading reaches the guard"), but where no reading has a route — an
  unsupported backend, or a supported backend whose derived default reading file
  has not been written — the guard has nothing to enforce against. That is a
  distinct state, `unprovisioned` rather than `unknown`, and the relay **holds** work,
  on every backend, because tasks it cannot measure may spend paid credits. It
  logs once that it holds, names the two variables that would give the guard
  something to read, and names the settings that take work anyway. The state is
  separate from `unknown` because the owner can release it with one setting,
  while an `unknown` reading always holds. It is no longer reported as
  a healthy `available` reading, which was the actual misreporting. A missing
  reading is `unknown`, and always holds, on POSITIVE evidence (kubestellar/hive#6987
  condition (b)): a fresh `<poolKey>.publisher.json` presence marker in the
  derived default dir, because a live publisher has declared that a reading is
  coming. Where no fresh marker exists —
  a relay-only contributor machine with the standalone publisher opted out or
  unavailable (hivecommons/hive#10299) and so no publisher, an
  unsupported backend, an uninstalled CLI (the publisher removes the marker on a
  `not_installed` probe), or a dead publisher whose marker went stale — the
  state is `unprovisioned`, and the relay holds as `quota_unmeasurable`
  (hivecommons/hive#24538); a host that knowingly runs unprotected sets
  `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit`.
  See "How the reading reaches the guard" for the marker mechanics.

### A held relay tells the hub (`quota_hold_v1`)

While the quota guard or the provider quota hold is holding, the relay stays
connected and keeps answering heartbeats; it just stops sending `ready` and
declines anything pushed to it. Before this, the hub could not tell such a relay
from one that was working, so a relay acting as a role still counted as
[contributor-first](agent-configuration.md#contributor-first-lanes-contributor_first)
cover and the resident agent's kicks were withheld for a lane nobody was
working.

A hub that advertises `quota_hold_v1` in `auth_ok.server_capabilities` now hears
about it:

```jsonc
{ "type": "quota_hold", "seq": 51, "state": "held", "reason": "quota_guard" }   // or "provider_quota"
{ "type": "quota_hold", "seq": 52, "state": "released" }
```

- The relay sends `held` when either hold starts and `released` when both have
  ended, before the `ready` that follows a release. It sends each transition
  once per connection, and restates a live hold right after `auth_ok`, because
  a new connection starts out not held on the hub.
- The hub records it on the connection and uses it for contributor-first
  coverage. It changes no lease, assignment or standby state. A `released`
  also ends the hub's own quota hold for that relay when the hub only guessed
  how long it should last (next section).
- A hub that does not advertise the token never receives the frame. A relay
  that never sends it is read as not held. Either way the behaviour is exactly
  what it was before.

### An expired login tells the hub (`login_hold_v1`)

The expired-CLI-login hold (the CLI shows "Login expired · Please run /login") withholds `ready` the same way, so a hub that advertises `login_hold_v1` hears about it with the same rules as `quota_hold`: once per transition per connection, restated after `auth_ok`, and `released` before the `ready` that follows.

```jsonc
{ "type": "login_hold", "seq": 12, "state": "held", "login": "ai_tool", "backend": "claude" }
{ "type": "login_hold", "seq": 13, "state": "released" }
```

The hub records it on the connection and does not count a held relay as contributor-first cover. It changes no lease or assignment. `login` is `ai_tool` or `github`.

An expired GitHub token is the same hold with `"login": "github"`. The relay's own GitHub credential (the personal token that owns the fork) is checked with `gh api /user` every `HIVE_GITHUB_LOGIN_CHECK_MS` (default 10 minutes, `0` turns the periodic check off), and any HTTP 401 on the `gh api` calls the relay already makes, such as the fork sync, starts the hold too. Only an HTTP 401 counts; a network error, a 403 (rate limit, SSO, scope) or a missing login does not. A successful answer from GitHub, for example after `gh auth login`, releases the hold by itself. While held the relay asks for no work and declines pushed work with `failure_reason: auth_required`; a task already running is not touched. If both the AI tool and GitHub logins are expired the frame names `ai_tool`, and restates as `github` once the AI tool login is back. `relay-status.json` carries `login_hold` (`reason: "login_expired"`, `login`, `backend`, `since`) while held, and `hivectl relay status` shows `state: "held"`, `reason: "login_expired"` and `login`. A hub without the token never receives the frame.

### The hub holds a contributor whose provider is out of quota

The relay's own quota hold only helps on a relay that recognises the provider's refusal. A relay that does not keeps asking for work, and every task it is handed fails in seconds with a reason like:

```text
headless CLI exited with error: code 1: You've hit your weekly limit · resets Dec 1, 3pm (UTC)
```

On a production hive one contributor failed twelve tasks this way in thirty hours. Each failure booked the ten-minute failure cooldown on the *issue* and counted toward its six-hour quarantine, although nothing was wrong with the issue, and because the contributor's failure-streak pause is ten minutes too, the same contributor took the same issue again.

The hub now reads the reason of every `task_failed` (`contribute_quota_hold.go`, `isProviderQuotaExhaustion`):

- **What counts.** The refusals the CLIs print: Claude Code's `You've hit your limit`, the same with one or two names from its own set (`weekly`, `5-hour`, `session`, `daily`, `monthly`, `usage`, `spend`, `credit`, a model name, or a pair such as `Opus weekly`, `monthly spend` or `usage credit`), `You've hit your org's monthly spend limit` (or `channel's`, or `usage`), `You're out of usage credits`, Codex's `You've hit your usage limit.`, and the muse CLI's `API error 429 [request_id=...]: Subscription quota exhausted` ([#26778](https://github.com/hivecommons/hive/issues/26778)). Any other limit (rate, context window, max-turns) is not quota. Also the wordings the relay's own classifier lists (`QUOTA_EXHAUSTION_PATTERNS` in `bin/lib/pane-classifier.js`) at the start of the line or under `API Error:` or agy's `⚠` banner, and the reason a relay that parked itself reports (`provider quota exhausted for <backend> ...`). The wording must stand where the relay puts a CLI's own last line: after `headless CLI exited with error: code N: `, or at the start of the reason; the muse CLI's 429 is the one wording that also counts behind the framing its agent loop puts in front of it (`agent loop failed: `, `model failed: `, one or both, as the [#26778](https://github.com/hivecommons/hive/issues/26778) refusal prints them). The same words inside a longer sentence an agent wrote do not count. An authorization refusal (`API Error: 403`, "not allowed to access model") is never quota: it does not expire. Only failures are read, never completions.
- **The contributor is held, out of every repository.** With a reset time the hub can read, the hold ends then. The shapes are the ones Claude Code prints, `resets 3pm (UTC)`, `resets Dec 1, 3pm (UTC)` and, when the reset is in another calendar year, `resets Jan 2, 2027, 9am (UTC)` (minutes optional), plus `Resets in 4h42m28s` (units `d`, `h`, `m`, `s` only) and `resets at 2026-12-28T00:00:00Z`. The zone in parentheses is the CLI's own: an IANA name such as `America/New_York` on a workstation, and in a contributor container the host's zone when `just contribute-hive` or the built-in launcher derived it ([#25504](https://github.com/hivecommons/hive/issues/25504), [#28648](https://github.com/hivecommons/hive/issues/28648)), otherwise `UTC`. The hub resolves it from its embedded zone database; a name it does not know is unreadable. A clock-only time is the next such time, unless it passed within the last ten minutes, in which case it is the reset the provider meant and is unreadable rather than read as tomorrow's. A past stated year and a time more than eight days away are unreadable too. Without a readable time the hold lasts 30 minutes, then 1 hour, 2 hours and 6 hours as quota failures repeat; a day with none after a hold ended starts the ladder again. Whatever the reason states, a hold lasts at least fifteen minutes: the issue's ten-minute release cooldown plus five. While held, `selectTask` hands that contributor nothing (log line `refusing task: contributor-quota-hold`, once per hold), standby dispatch does not pick them, and the relay does not count as covering its lane. The hold is per relay session (the contributor plus the session label, which defaults to the backend name), because a quota belongs to one provider account: the same contributor's relay on another backend stays usable.
- **The issue is let go, not failed.** It gets the ten-minute release cooldown, the same stamp a dropped socket books, with no step toward quarantine and no reclaim cooldown. So it is offered to another contributor once ten minutes have passed, however many contributors ran out of quota on it; three such failures never park it for six hours. The ten minutes are kept on purpose: with none, a queue of relays that are all out of quota would pass one issue around on every scan. The contributor's hold always lasts at least five minutes longer than that window, so the two never end together and other contributors are offered the issue first. The run log, the Live Activity entry, the contributor's failed-task count and the "last failure" shown on the Operations tab are still written, so the failure stays visible.
- **The failure streak is not advanced.** The quota hold replaces the ten-minute pause for this kind of failure, and the streak is cleared so the two never stack.
- **What lifts it.** The stated reset (or the ladder rung) passing, or a task of that session completing with evidence behind it: a verified pull request, a `no_work_needed` or `blocked` verdict, or a completion from a relay that does not say how it decided, which includes the headless path's exit code 0. A no-PR completion the relay inferred from an idle prompt (`chrome_idle`), or a bare `HIVE_VERDICT: complete` with nothing behind it, does not: a CLI that printed its quota refusal and returned to its prompt looks exactly like that. No operator action lifts one early.
- **The relay's own report.** While either the relay (`quota_hold` `held`) or the hub says held, the contributor is treated as held. A relay `released` ends a hub hold whose length the hub only guessed, keeping its count, but never inside the hold's first fifteen minutes; it does not end one that carries the provider's stated reset.
- **The contributor is told once per hold**, in a `notice` frame every relay already prints: the provider reports the account out of quota, until when no work will be offered, and what changes that (run the relay on a backend that still has quota, or wait). The same text rides on each `no_matching_work` answer while the hold stands, so an existing relay backs off and repeats it at its slow cadence instead of printing a raw reason code every 30 seconds.
- **Operators see it** on the dashboard's Contributors card ("Out of provider quota until ...", the reported reason in the tooltip) and in `quota_holds` on `GET /api/contributors` (`reason`, `count`, `held_at`, `until`, `reset_stated`, and `session` when the relay named one), which is what the admin MCP's `contributors_list` returns.

Holds are kept in `contributor-quota-holds.json` beside the push holds, so a hub restart keeps them. There is no setting. Fix-pr tasks settle on the fix queue's own path (`contribute_fixqueue.go`): a fix-pr `task_failed` whose reason is one of these refusals books the same hold, and the PRs return to the queue without counting a relay-delivery attempt, so one exhausted plan cannot burn a PR's three attempts in seconds.

### The hive asks a quiet worker before it takes the task away (`work_question_v1`)

When `governor.claims.no_evidence_release_s` runs out with no sign of work on an
issue — the item's own window, `governor.claims.no_evidence_release_large_s`,
where its assigned task wears a large size label (`size/l`, `size/xl`,
`size/xxl`) — the hive first asks the relay that holds it, if the relay declares
`work_question_v1`:

```jsonc
{ "type": "work_question", "seq": 90, "task_id": "t-1", "task_gen": 7, "repo": "owner/repo", "number": 12 }
{ "type": "work_answer", "seq": 90, "task_id": "t-1", "task_gen": 7,
  "work_answer": { "idle_s": 40, "commit": "<40 hex digits>", "run_url": "https://github.com/owner/repo/actions/runs/1", "note": "tests run, then the results" } }
```

The relay answers at once and does not interrupt the agent. `note` is the line
the agent wrote to its work note file, `.hive-work-note-<id>.txt` in the task's
workspace, where a sandboxed agent can write. `<id>` is per relay, so relays that
share a workspace keep separate notes. The relay reads only a regular file there,
never a link. The hive checks the answer:

| Answer | Result |
|---|---|
| A test run of this worker that GitHub shows as still going, or a new commit by the worker on GitHub | 30 more minutes, then it asks again |
| The agent's screen changed in the last 10 minutes | 15 more minutes, once per claim |
| Nothing new, or no answer in 5 minutes | the claim is released, as without the question |

After 3 hours without a public sign of work the claim is released whatever the
relay answers. A comment, commit or pull request on the issue ends the questions.
The last note is given to the next worker on the issue for 24 hours, quoted as
information. A relay that does not declare the capability is never asked.

### A relay busy on another hive tells the hub (`busy_elsewhere_v1`)

A relay subscribed to several hives works one task at a time. While that task
belongs to hive B, hive A still sees a connected relay that answers heartbeats,
holds its "Acting as" role and has been refused nothing. Before this, a relay
acting as a role on A kept counting as
[contributor-first](agent-configuration.md#contributor-first-lanes-contributor_first)
cover there for as long as it worked B's tasks, so A's resident agent was held
back while nobody worked A's lane.

Every other hub that advertises `busy_elsewhere_v1` in
`auth_ok.server_capabilities` now hears about it:

```jsonc
{ "type": "busy_elsewhere", "seq": 61, "state": "busy", "since": "2026-11-09T14:25:03Z" }
{ "type": "busy_elsewhere", "seq": 62, "state": "clear" }
```

- The relay sends `busy` when it starts a task from another hive and `clear`
  when that task completes, fails or is revoked. It sends each transition once
  per connection, and restates a running task right after `auth_ok`, because a
  new connection starts out not busy on the hub. The hive that owns the task
  is never sent the frame.
- The frame says only when the other task started. It never names the other
  hive, repository or issue.
- The hub records it on the connection and uses it only for contributor-first
  coverage. It changes no lease, assignment or standby state. A relay this hub
  has also handed a task or a fix-pr task still counts.
- There is no timer on the hub. The flag goes away with the connection (a
  socket close or a relay restart), and the relay's next `ready` to this hub
  clears it, since a relay asks for work only when it holds none. A timer
  would start counting a relay that is still busy on a long task again; a flag
  left set by mistake only means the resident agent works the lane, which is
  what happens without `contributor_first`.
- A hub that does not advertise the token never receives the frame. A relay
  that never sends it is read as not busy elsewhere. Either way the behaviour
  is exactly what it was before.

The local PR-review cycle belongs to no hive and is not reported in this frame;
see the next section.

### A relay in its own review round tells the hub (`review_round_v1`)

The relay starts its [PR review cycle](#reconnecting-without-losing-in-flight-work) by
itself, so no hub has a task or a lease for it, and the Operations card showed
a relay that was reviewing for most of an hour as idle
([#28138](https://github.com/hivecommons/hive/issues/28138)). Every hub that
advertises `review_round_v1` in `auth_ok.server_capabilities` now hears about it:

```jsonc
{ "type": "review_round", "seq": 71, "state": "active", "since": "2026-12-29T14:31:33Z" }
{ "type": "review_round", "seq": 72, "state": "clear" }
```

- The relay sends `active` when a round starts and `clear` when it ends for any
  reason, once per connection, and restates a running round right after
  `auth_ok`.
- The frame names no task, repository or pull request. It is not a claim: the
  hub still refuses a task it never leased.
- The hub only displays it. Contributor-first coverage, offers, leases and
  claims do not change.
- The flag goes away with the connection, and the relay's next `ready` clears
  it.
- A hub that does not advertise the token never receives the frame. A relay
  that never sends it is shown as before.

### Pausing a task and handing it back (`task_pause_v1`, `task_release_v1`)

A contributor who steps away can freeze their agent without losing the task,
and one who stops can give the task back at once instead of stranding the issue
until the lease runs out
([#24537](https://github.com/hivecommons/hive/issues/24537)). Both are
negotiated: a relay or a hub without them behaves exactly as before.

`auth_ok` advertises the tokens and the hive's maximum hold:

```jsonc
{ "server_capabilities": [..., "task_release_v1", "task_pause_v1"], "task_pause_max_hold_s": 3600 }
```

**Pause.** The relay reports a frozen task, and that it is running again:

```jsonc
{ "type": "task_paused",  "task_id": "ct-...", "task_gen": 7 }
{ "type": "task_resumed", "task_id": "ct-...", "task_gen": 7 }
```

- While paused the hub keeps the lease, the issue claim and the issue hold,
  and the wedged-task backstop leaves the task alone. The lease runs to
  `paused_at + task_pause_max_hold_s` instead of the progress-renewed 30
  minutes, and the hub renews the issue claim itself every ten minutes in place
  of the `task_progress` renewals a frozen agent no longer sends.
- `task_resumed` puts the task back on the ordinary progress lease, renewed
  from that moment.
- When the hold passes the hub releases the task as a hand-back (below, no
  failure booked) and sends `task_revoke` with reason `pause_hold_expired`.
- `paused_at` is stored on the lease, so a pause survives a reconnect and a hub
  restart without its clock restarting: the relay re-states `task_paused`
  after it re-adopts the task, and the hold still ends at the first pause's
  deadline.
- A frame for a task the connection does not hold, or under a stale
  `task_gen`, is ignored, as is any pause on a hive that refuses them.
- The maximum is `contribute.pause_max_hold_s` (seconds; default 3600, capped
  at 14400, i.e. 4 hours). `0` refuses pauses: the hub then omits `task_pause_v1` and
  `task_pause_max_hold_s`.
- The relay is expected to stop its own progress watchdog while paused and
  restart it on resume, send no `ready`, and decline pushed assignments.

**Hand-back.** The relay gives a running task back on purpose:

```jsonc
// relay -> hub
{ "type": "task_release", "task_id": "ct-...", "task_gen": 7,
  "reason": "contributor_paused_too_long | contributor_quit | contributor_hand_back" }
// hub -> relay
{ "type": "task_released", "task_id": "ct-..." }
```

- The hub revokes the lease, releases the issue claim (with the forge release
  marker, as for every other release; a claim kept for a covering PR stays) and
  the issue hold, bumps the generation, and books no failure, no quarantine
  step and no reclaim cooldown. The issue can go to another contributor on the
  next selection.
- Any other `reason` reads as `contributor_hand_back`.
- The hub always answers `task_released`, also for a task it no longer holds
  against that connection, so a stopping relay is never left waiting.
- The run log records the task as `abandoned` with scenario
  `abandoned_release`, and the Operations tab's decisions as `handed_back`;
  neither counts as a failure.

**Parking** (`task_park_v1`, #24846 H14). A relay that froze its task may park it, so the same relay is handed new work while the parked agent stays frozen on the contributor's machine:

```jsonc
// relay -> hub
{ "type": "task_park", "task_id": "ct-...", "task_gen": 7 }
// hub -> relay
{ "type": "task_parked", "task_id": "ct-..." }
{ "type": "task_park_refused", "task_id": "ct-...", "reason": "not_held | unsupported" }
// later, when the relay has no task
{ "type": "task_unpark", "task_id": "ct-...", "task_gen": 7 }
{ "type": "task_unparked", "task_id": "ct-..." }
{ "type": "task_unpark_refused", "task_id": "ct-...", "reason": "busy | not_parked" }
```

- The hub advertises `task_park_v1` exactly when it advertises `task_pause_v1`. A relay never sends `task_park` to a hub that does not, and an older hub is never sent one.
- A parked task leaves the connection's one task slot but keeps its lease on the pause clock and its issue claim renewed, to `contribute.pause_max_hold_s`; the same item is never offered twice. It reports no progress. Past the hold the hub releases it as a hand-back (no failure, no cooldown) and sends `task_revoke` with `pause_hold_expired`.
- `task_unpark` puts the task back in the slot when it is free, takes its lease off the pause clock and re-mints its credential on the next heartbeat. `task_release` on a parked task hands it back.
- A parked task does not survive its connection: the hub forgets the slot on a reconnect (the lease runs out at the hold), and the relay drops its frozen agent then.
- An operator smoke test of park, unpark and a relay restart with a parked task against a live hive, with its recorded result, is in [Task park and unpark: operator smoke test](task-park-smoke.md).

Compare an unsolicited `ready` while holding a task, which the hub still books
as `abandoned_handback` with a failure cooldown, and `task_failed`, which counts
toward the issue's quarantine.

### Provider adapter sources

The `src/pkg/rotation` probers normalize each provider's usage into the reading
shape above. Two of the three read a different source than #6833's original
adapter table named, and the divergence is recorded here so a later reader does
not "fix" an adapter back to a source that was deliberately rejected:

- **Pi** — no built-in Pi-compatible quota reader is currently available,
  including for `openai-codex`, `openrouter`, and `anthropic`. Pi's
  `AGENT_MODEL=provider/model` selection is named in the startup diagnostic;
  it does **not** imply Claude Code credentials or Codex CLI credentials.
  Those readers use different credential stores and must not publish to Pi's
  pool. Old automatic Pi pool readings are ignored, including a previous
  `unknown` reading caused by missing Claude credentials.

  To retain quota protection, supply readings for the **selected Pi provider
  and account** using `HIVE_CONTRIBUTOR_QUOTA_READING_FILE` (recommended for a
  live, atomically refreshed source) or `HIVE_CONTRIBUTOR_QUOTA_READING_JSON`.
  These explicit sources still take precedence and missing, malformed,
  `unknown`, or `stale` readings still hold work; `continue-*` does not bypass
  them. Setting only `HIVE_CONTRIBUTOR_QUOTA_POOL_DIR` does not create a Pi
  reader. With no explicit source, Pi follows the unsupported-backend
  `unprovisioned` behavior above: work is held, and the startup warning names
  the ways to release it. To take work without a reading, declare what the relay
  costs (`hivectl hives relay edit <name> --budget-kind pay_per_use
  --monthly-cap <usd>`, or `--budget-kind local` for a local model), or set
  `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit`. `HIVE_CONTRIBUTOR_QUOTA_GUARD=off`
  at launch turns the whole guard off. The last two are **not quota protection** and may spend paid credits.

- **Codex** — the app-server `account/rateLimits/read` method, as #6833
  specified. All returned windows (`primary`, `secondary`, and any
  `rateLimitsByLimitId` scoped windows) fold in, worst window binds
  ([#6952](https://github.com/hivecommons/hive/issues/6952),
  [#6964](https://github.com/hivecommons/hive/issues/6964)). When
  `AGENT_MODEL` names a model, a bucket whose `normalModelSlug` names a
  different model is left out of both the published reading and the
  banked-reset trigger; shared buckets (no `normalModelSlug`) and
  `ordinaryUsageAllowed` always apply
  ([#10865](https://github.com/hivecommons/hive/issues/10865)).
  The relay applies the same rule to a published window that names a model, so
  a reading published without `AGENT_MODEL` does not hold it for another model
  ([#26660](https://github.com/hivecommons/hive/issues/26660)).

- **Claude Code** — the HTTP `GET /api/oauth/usage` endpoint the Claude Code
  HUD polls, **not** the status-line JSON `rate_limits.five_hour` /
  `rate_limits.seven_day` fields #6833's table named
  ([#6965](https://github.com/hivecommons/hive/issues/6965)). This amends that
  table row. Reason: the HTTP source needs no contributor status-line command
  to exist, needs no ephemeral status-line overlay in container launch modes,
  and works headless, so enabling the guard never overwrites or depends on a
  contributor's own status line. The endpoint returns the same two windows the
  status line would (`session`≈`five_hour`, `weekly_all`≈`seven_day`); each is
  tagged with its documented duration so the shared window banding applies. The
  request sends no model prompt, so it consumes no model turn. When no `limits`
  window carries a percent, the response's top-level `five_hour` / `seven_day`
  `utilization` objects are read instead
  ([#23923](https://github.com/hivecommons/hive/issues/23923)). An unrecognized
  payload (no percent in `limits` and no top-level utilization) is reported as
  an explicit error and enters the unknown-data behaviour rather than a
  permissive full-headroom reading; the error names the response's shape (key
  names and JSON types, never values). The known envelope with nothing in it
  (`limits: []` and null `five_hour` / `seven_day`, as a signed-in account can
  return) is the same hold, but its cause is `usage_unavailable` rather than
  `unrecognized_schema`, so the Overview gauge does not claim Claude changed
  its usage format.

  A `weekly_scoped` window limits one model (`scope.model`, such as `Fable`).
  The reading carries that name, and the relay leaves the window out of the
  guard, of the reported percentage and of the recovery check when
  `AGENT_MODEL` is another Claude family (Fable, Haiku, Opus, Sonnet; the
  version does not matter). It still counts when the window names no model or
  an unknown one, when no model is set, when the alias runs two models
  (`opusplan`), and when the reading has no other window
  ([#26660](https://github.com/hivecommons/hive/issues/26660)).

- **Agy** — the `/usage` command's structured print-mode envelope, rather than
  the decorative text the earlier prober scraped, and windows carry their reset
  time ([#6966](https://github.com/hivecommons/hive/issues/6966),
  [#6986](https://github.com/hivecommons/hive/issues/6986)).

  #6966 modelled the response on the field names #6833 described in prose — a
  root `quota` key holding a flat `windows` map with `reset_at` and
  `duration_mins` — because no live payload was obtainable on the verifying
  host. A capture on agy 1.2.1 showed none of that exists, so the adapter
  rejected every real payload and reported `unknown` on a correctly configured
  host. This documents the captured shape instead:

  `--output-format json` is a **print-mode response formatter, not a quota
  API**, so the reply is a result envelope with the quota data under
  `command.data`, reached when `command.name == "usage"`:

  ```
  command.data.groups[].buckets[] → {id, window ("weekly"|"5h"),
                                     remaining_fraction (0..1), reset_time}
  ```

  There is **no plan tier** in the payload, and no numeric per-window duration —
  `window` is a label the adapter maps to a duration so the shared banding
  applies.

  **Agy meters two independent pools**: Gemini models (`gemini-*` bucket ids)
  and third-party Claude/GPT models (`3p-*`), each with its own weekly and 5h
  bucket, routinely at very different levels. Which pool a task consumes depends
  on the model the relay runs, so `AgyProber.Model` selects the applicable
  group. With no model known, the reading binds on the worst bucket across every
  pool — deliberately the conservative direction: it can hold work the
  contributor's real pool could have served, but it cannot admit work against an
  exhausted one. Bucket IDs stay group-qualified so the guard's message names
  the pool that bound.

  Capability is detected from the envelope — a `SUCCESS` status carrying
  `command.name == "usage"` and populated `command.data` — not from whether
  `--output-format json` was accepted, which is a general print-mode flag that
  says nothing about `/usage`. Anything else is reported as an explicit error
  and enters the unknown-data behaviour rather than the earlier scraper's
  confident-wrong-number failure mode. The captured envelope reports
  `num_turns: 0` and `usage.total_tokens: 0`, so a reading consumes no model
  turn — verified rather than argued.

  **SOURCE DECISION (kubestellar/hive#6986, amends #6833's adapter table).**
  The agy adapter reads the **CLI** — it invokes `agy --print "/usage"
  --output-format json` directly (`src/pkg/rotation/rotation.go`, `AgyProber.
  Probe`) and parses the result envelope above. It does **not** read the
  documented status-line `quota` map. This is the same treatment #6965 gave the
  Claude row: the divergence is written down here so the next reader does not
  "fix" the adapter back onto the status line. Reason the CLI won: `/usage`
  needs no contributor status-line command to exist and no ephemeral status-line
  overlay in container launch modes, and it works headless — so enabling the
  guard neither depends on nor overwrites a contributor's own status line.

  Consequently #6966's inherited criterion — *"an existing contributor status
  line is preserved, in local and container launch modes, with a test covering
  a contributor who already has one configured"* — is **N/A for the agy path**,
  not an unchecked box. The adapter touches no status line on either launch
  mode, so there is nothing to preserve or chain; there is no status-line write
  for a test to guard. Were the source ever moved to the status-line `quota`
  map, that preservation/chaining criterion would come back into force for both
  local and container modes, with the test it asks for.

  **Distinguishing a dead adapter from an unconfigured host
  (kubestellar/hive#6986).** Because the accepted-shape path is now proven
  against a real capture but agy's shape could still drift, the adapter tags
  every failure with a cause so a silently-broken adapter is not invisible.
  `unrecognized_schema` (a `SUCCESS` envelope whose quota shape the adapter
  cannot map — a dead adapter on a host that *does* have credentials) is
  reported as a different condition than `no_credentials` (a non-`SUCCESS`
  envelope: the CLI ran but is not serving usage) and `not_installed` (no `agy`
  on `PATH`). The cause travels on the Headroom (`probe_error_cause` in its JSON
  diagnostics) and into the published reading (`cause` on the `unknown`
  reading). Every cause is still an `unknown`/hold — the categorization only
  makes the reason visible, it never turns a hold into an admit, so the
  fail-safe direction #6833 requires is intact.



When the guard holds a *pushed* assignment (rather than merely withholding
`ready`), the relay does not just drop the work — it tells the hub, so the hub
can hand the task to a contributor who can run it and record **no** failure,
trust, or cooldown penalty against this host, because a local capacity hold is
not a task failure. That decline is a `task_declined` frame carrying
`reason: local_capacity_guard`
([#6833](https://github.com/hivecommons/hive/issues/6833)), delivered *after*
the task metadata is offered but *before* the scoped credential is.

Whether the hub understands that frame is **negotiated on an advertised
capability, never inferred from a protocol version**
([#6954](https://github.com/hivecommons/hive/issues/6954)). Two directions meet
here:

- **The hub advertises `quota_preflight_v1`** in its `server_capabilities` on
  `auth_ok`. The relay reads it (`hubSupportsQuotaPreflight`) and only sends the
  `task_declined` to a hub that has said it accepts one.
- **The relay advertises `quota_preflight_v1` back**, in
  `capabilities.relay_capabilities` on `auth_response` — the outbound mirror of
  the hub's set. The hub gates the auto-accept credential hold on *that token*,
  not on the relay's declared protocol version. Before #6954 the hub proxied on
  `relay_protocol_version != ""`, which withheld the credential from **every**
  relay that declared any version — #6931 never bumped `RELAY_PROTOCOL_VERSION`,
  so every deployed relay tripped it, and it only kept working by the accident
  that the in-tree relay has always sent `task_accepted` unconditionally. Gating
  on the token makes the contract explicit: the hub withholds only when the relay
  has *stated* it will answer with an accept or a decline.

Adding `relay_capabilities` is a new **optional** field, so it is backward
compatible by construction and `RELAY_PROTOCOL_VERSION` is deliberately not
bumped (it stays in step with the hub's `contributorProtocolVersion`). The
mixed-version behaviour is therefore:

- **New relay ↔ new hub:** both advertise the token; the hub withholds the
  credential and waits for `task_accepted`/`task_declined`. Full negotiation.
- **Old relay ↔ new hub:** the old relay advertises no `relay_capabilities`, so
  the hub reads "cannot preflight" and delivers the credential on the
  auto-accept path exactly as it did before #6833. This is the deliberate
  backward-compatible choice — an old relay must not be stranded waiting for a
  credential it will never earn because it cannot accept or decline.
- **New relay ↔ old hub:** the old hub does not advertise `quota_preflight_v1`,
  and there is **no honest decline to send it** — a `task_failed` would slander
  the contributor host for a hold that is nobody's fault, and accepting the work
  would spend a provider round-trip to be refused. So when the guard must hold a
  pushed assignment against such a hub, the relay **closes the websocket**
  rather than lie or run work it will not complete. That is a blunt but
  deliberate fallback, logged as such and covered by a test — not an incident.
- **Hub advertising no capabilities:** treated identically to the old-hub case.

Run-stage assignments add one more negotiated token: `run-stage`
([#8297](https://github.com/hivecommons/hive/issues/8297)). A staged run is
still one task lease, but the lease now carries a Hive-owned `stage`
(`spec`, `plan`, or `implement`) and every stage advance or retry mints a new
`task_gen`. Plain tasks keep sending no `stage`, so old relays keep working
there. A relay that is offered staged run work must declare `run-stage` in
`capabilities.relay_capabilities`; otherwise the hub refuses that staged item
instead of silently downgrading it to an unstaged task.
When `task_mcp.remote_enabled` is on, the per-task MCP lease token also carries
the stage that was on the task lease when the token was minted. The hub refuses
that bearer with `stage_mismatch` after the run moves to another stage, while
plain unstaged task tokens retain the existing behavior.



### Pointing external extensions at Hive

Hosted hives expose the copy-paste values under **Settings → Extensions**. All
external tools connect to the same contributor relay WebSocket and authenticate
with a contributor registration token minted from the existing `/contribute`
flow:

- **Relay URL:** paste `wss://<your-hive-host>/contribute` as the hub URL
  (`HIVE_HUB`). The `/contribute` landing page generates this value from the
  request host (`pkg/dashboard/contribute_landing.go`) and the relay resolves it
  to the WebSocket endpoint it uses internally, `/api/contribute/ws`.
- **Registration token:** paste the `registration_token` value into the tool as
  `HIVE_REGISTRATION_TOKEN`. Open `/contribute` from the Extensions card and
  use the existing register/reissue flow: first-time setup calls
  `POST /api/contribute/register` and returns the token once; rotation calls
  `POST /api/contribute/reissue-token` with GitHub authentication and
  invalidates the previous token. Save the plaintext token; Hive stores only
  its hash.
- **Capabilities:** put the required token in
  `capabilities.relay_capabilities` during relay auth (or the tool's
  equivalent capability/env field).
- **Verify it connected:** the Extensions card reads
  `GET /api/contribute/relay-peers`, the small name + relay-capability
  projection of the connected fleet (#28841), while the `/contribute`
  Operations tab reads the full `GET /api/contribute/fleet` snapshot. A
  connected peer appears with its self-declared
  `capabilities.relay_capabilities`; the card's "Connected peers declaring …"
  row filters that live list.

Per extension:

- **Flue:** enable `runs.external.flue` in Settings → Extensions, choose
  `shadow` or `report-only`, set the endpoint/workflow version if your Flue
  runtime requires them, paste the relay URL and registration token into the
  Flue-side relay/connector config, and have the peer declare `ext-exec/flue`.
  Verify it in Settings → Extensions → Flue: the peer must appear under
  "Connected peers declaring `ext-exec/flue`". Builds
  without the `extwork_flue` tag show the card as not built in and will not
  dispatch Flue work until redeployed with that tag.
- **Crustify / Wavefront:** enable `governor.work_source.wavefront`, provide
  exactly one graph `path` or `url`, the target `repo`, and optional receipts
  directory. Paste the same relay URL and registration token into the
  Crustify/Wavefront peer and declare `run-stage` so Wavefront nodes can be
  delivered as staged run work. Verify it in the Crustify / Wavefront card under
  "Connected peers declaring `run-stage`".
- **Generic relays / ClankeR:** use the same relay URL and registration token;
  declare only the capabilities the relay actually supports. Plain issue-fixing
  relays may declare no extra capability. Relays willing to take staged runs
  declare `run-stage`; relays that host an external engine declare its exact
  `ext-exec/...` token. The Extensions tab lists currently connected peers and
  their declared capabilities.

External-execution items add engine-scoped tokens: `ext-exec/flue`,
`ext-exec/omp`, and `ext-exec/claude-managed-agents`
([#8361](https://github.com/hivecommons/hive/issues/8361),
[#14124](https://github.com/hivecommons/hive/issues/14124)). A run-stage item
that names an external engine (`ext_exec: flue`, `ext_exec: omp`, or
`ext_exec: claude-managed-agents`) is offered only while the operator has
enabled that engine's binding AND the relay declares that engine's token in
`capabilities.relay_capabilities`. A relay without the token, or a hub with
the binding off, refuses that item; it is never handed out as ordinary local
work, and declaring one token grants nothing for another engine. The token
grants nothing by itself: each engine receives only a bounded context bundle,
and the hub still decides acceptance of its receipt.

**Claude Managed Agents self-hosted host.** The
`ext-exec/claude-managed-agents` token is an opt-in for the private-spoke
hosted adapter. The relay sends no vendor key, GitHub token, or dashboard
credential; Hive sends the bounded prompt/repository context only after the
normal lease authority is durable. The adapter keeps the session in advisory
`shadow` or `report-only` mode, refuses direct GitHub write paths, and records
token and list-cost metering in the spoke ledger with a hard USD 25 daily cap.

**OMP workbench as a contributor host** ([#6899](https://github.com/hivecommons/hive/issues/6899)).
An already-running OMP workbench does not embed the relay; it registers as a
contributor peer declaring `ext-exec/omp` and speaks a small set of `ext_*`
frames on the same channel. It receives `ext_offer` with the assignment
summary only (`execution_key`, `work_key`, `task_id`, `task_gen`, `stage`,
`summary`) and must answer `ext_accept` or `ext_decline` before Hive sends
`ext_start` with the bounded bundle; it reports `ext_progress` (`accepted`,
`running`, `waiting`, `terminal`, `unknown`, with `stage`) so the hub's audit
carries its state, acknowledges `ext_cancel` with `acknowledged` and
`stopped` as separate facts, and finishes with `ext_receipt` carrying a
`stage-receipt/v1` document. It receives no repository credential and no
dashboard token; the receipt is evidence Hive verifies, not authority. Because
`omp` is T3 (unconfined), only report-only stages are ever bound to it: the
adapter refuses a write-capable stage in code. The frame table and
conformance rows are in
[External workflow admission](design/external-workflow-admission.md).

**Compatibility boundary with [#6825](https://github.com/hivecommons/hive/issues/6825).**
Adding a relay→hub capability list is a change to the assignment boundary that
RFC #6825 proposes (its status is *parked proposal — not accepted*, parked on
[#26067](https://github.com/hivecommons/hive/issues/26067)). #6954 is the sub-issue split out to carry exactly
this wire change independently of that RFC, and it does the **minimum**: one
capability token in each direction, gating one existing decision. It does *not*
implement #6825's broader capability-aware assignment model, and whichever of the
two lands second must not silently redefine the `quota_preflight_v1` vocabulary.
One thing is explicitly left alone here: the older #6541 quota-park path still
sends `task_failed` with `failure_kind: environment` rather than a
`local_capacity_guard` decline; migrating it onto the negotiated decline is a
small protocol question left open rather than pre-empted here; if #6825 is
revived, it is settled in that revival, since the original #6825 discussion
is closed with the proposal parked.

### The GitHub token outlives the task, because the hub re-mints it

The scoped GitHub token the relay pushes with is valid for **55 minutes**
(`wsTokenTTL`), which is shorter than the 4-hour absolute backstop above. A task
is therefore allowed to run for longer than any single token lives. That gap is
covered, not ignored: the hub re-mints ahead of expiry, so a task running to the
backstop is expected to use several tokens in succession.

**Minting.** The token is minted per task and scoped to that task's repository
and the contributor's trust tier. It is delivered *after* the task's acceptance
decision, on the `token_refresh` wire shape rather than inside `task_assign`
itself — under the default auto-accept this is immediate, and under the opt-in
explicit-acceptance mode it waits for the human. The relay's handler writes it
to a single `0600` file (`GH_TOKEN_CACHE`, overridable with
`HIVE_GH_TOKEN_CACHE`); that file is the only place the token lives.
A Forgejo task credential is kept apart from GitHub tooling, in
`<GH_TOKEN_CACHE>.forgejo` (also `0600`, replaced on refresh); the task
prompt refers to it as `${HIVE_FORGEJO_TOKEN_CACHE}`. It carries
`write:repository` and `read:issue` only, so the relay writes no issue
comment or label on a Forgejo task. A credential limited to its repository
cannot read `GET /user`, which is why `task_assign` names the user it acts as
in `forge_login`.

**Refresh.** On every heartbeat the hub checks whether the active task's token
was minted at least **50 minutes** ago (`wsTokenRefreshPeriod`) and, if so,
re-mints and pushes a fresh `token_refresh`. The relay overwrites the cache file
in place. The five-minute gap before the 55-minute expiry absorbs clock skew and
any `gh` command already in flight, so push access does not lapse between the
old token dying and the new one landing. Refresh is unconditional on task
duration: it re-arms each time it fires, so a task at the 4-hour backstop has
been refreshed roughly four times.

Two things follow from refresh being driven by the hub's heartbeat:

- **It requires a live socket and an active task.** A task with no assignment,
  or a connection whose socket has dropped, is not refreshed. A reconnect that
  re-adopts a task through the server-issued lease re-mints immediately and
  re-arms the cycle — without that step the resumed session's mint time would
  stay zero and refresh would never fire again for the life of the connection
  ([#2610](https://github.com/hivecommons/hive/issues/2610)).
- **A failed re-mint is not fatal, but it is announced.** If the mint errors the
  hub logs it, leaves the relay's existing token in place, and retries on the
  next heartbeat — and it now also sends the relay a `token_refresh_failed`
  carrying a reason and no token material, so the relay logs the condition
  against the task it belongs to
  ([#5447](https://github.com/hivecommons/hive/issues/5447)). Both the heartbeat
  and the resume path do this, and the hub advertises `token_refresh_failed` in
  its `auth_ok` capability set. The message is advisory: nothing is revoked, no
  task is failed, and a relay that ignores it behaves exactly as before. The
  no-App-auth case is still silent — it is a deployment posture, not a failure.

**Expiry is now read, and warned on — but never enforced.** Each `token_refresh`
carries a `token_expires_at` timestamp. The relay records it and, on each
progress tick, compares it against the clock: it warns once the credential is
within five minutes of expiry or already past it, and says so more pointedly
when the hub has separately reported a failed renewal. The warning is throttled
to once every ten minutes so a long task does not spam its log.

It stops at warning deliberately. `token_expires_at` is the *hub's* wall clock
read on the *relay's*, so a machine with a few minutes of skew would refuse work
on a perfectly valid credential — strictly worse than today, where the token
simply works. GitHub's answer to the actual call remains the authority on
whether a token is good; the warning exists so that when the call does fail, the
cause is already named in the log rather than surfacing as a generic
authentication error. If you see an authentication failure on a task that has
been running for around an hour, look for these two lines first.

**Removal.** The token is unlinked on **every** task-exit path, before the agent
is interrupted, so a turn that survives the stop cannot keep pushing against an
issue the hub has already offered to someone else
([#5353](https://github.com/hivecommons/hive/issues/5353),
[#5373](https://github.com/hivecommons/hive/issues/5373)). It is deliberately
*not* dropped when the relay declines an offered task: a decline is not an exit,
and dropping the credential there would destroy the token belonging to the task
still being worked. Unlinking the file does not revoke the token — it stays
valid at GitHub for the remainder of its 55 minutes — so removal bounds *this
relay's* use of it, not the credential's lifetime.

Relay *shutdown* is a task-exit path too
([#5655](https://github.com/hivecommons/hive/issues/5655)). Stopping a busy
relay with Ctrl-C (or SIGTERM) runs the same task-exit contract before the
process dies: credential unlink first, then an interrupt of the live agent —
which matters when a detached or container-owned tmux session outlives the
relay — and no relaunch, since the process is exiting. A `process.on('exit')`
backstop additionally unlinks the token on **every** exit, including a crash
from an uncaught exception, so the credential cannot outlive the process short
of SIGKILL. The hub is not messaged on shutdown; the socket drop already books
the release through the disconnect cooldown path
([#5097](https://github.com/hivecommons/hive/issues/5097)).

One exception: a stop that lands just after a task finished. If the relay
has already sent that task's `task_complete` or `task_failed` and the socket
has not finished writing it, the relay waits up to 5 seconds
(`HIVE_RELAY_SHUTDOWN_FLUSH_MS`) for the write before it exits. That is below
the 10-second stop timeout of docker and podman. While it waits, it sends no
`ready` and hands back any task it is offered. A second Ctrl-C or SIGTERM
exits at once. In a container, the entrypoint waits for the relay before it
ends the container, so the relay gets that time. Without the wait, the hub
recorded a finished task as abandoned and offered the issue again.

## What the contributor image can run

The image carries a deliberately small **repository-check baseline** on top of
the relay's own dependencies, so a container-mode agent can run the checked-out
repository's real checks rather than a substitute for them
([#7925](https://github.com/hivecommons/hive/issues/7925)):

| Area | Shipped |
| --- | --- |
| Languages / runtimes | `python3`, `go`, `node`/`npm` |
| Python | `pip`, `pytest`, `pyyaml`, `jsonschema`, `requests`, `venv` |
| Build / task runners | `make`, `just` |
| Shell and data | `shellcheck`, `jq`, `yq` (the Go mikefarah/yq v4, not Debian's Python `yq`) |
| VCS and platform | `git`, `gh`, `curl`, `tmux`, `bubblewrap` |

Before this baseline existed, an agent could *edit* a Python-, Make- or
`just`-driven repository in container mode but could not run its test suite,
its `just check`, or its `make ci`. The reason that is a correctness problem
and not only a convenience one is substitution: on one task, pytest-style tests
were run under `python3 -m unittest`, reported `Ran 0 tests ... OK`, and were
about to be cited as a passing run — the kind of false verification claim this
repository's reviewers police. Deferring to CI is a fine answer when a check
cannot run locally; reaching for a proxy that looks green is not.

**Python packages install into a virtualenv, not the system Python.** Debian
marks its system Python externally-managed (PEP 668) and the container runs as
the unprivileged `dev` user, so a bare `pip install` would fail twice over. The
image therefore ships `/opt/hive/pyenv` — created with `--system-site-packages`
so the distribution-packaged `yaml`/`jsonschema`/`requests`/`pytest` remain
importable through it, owned by `dev`, and first on `PATH` with `VIRTUAL_ENV`
set to match. `pip install <anything>` and `python3 -m pytest` therefore work
inside a task with no privilege and no flags, and nothing outside the venv is
modified. Prefer `python3 -m pytest` over bare `pytest` when a repository needs
a plugin you just installed; the `pytest` on `PATH` is a shim onto exactly that
command, so the two agree.

**Container tooling is deliberately absent.** `podman`, `skopeo`, `buildah`,
`crane` and `oras` are not in the image and are not planned for it: they need
privileges the contributor container should not hold. A task that genuinely
needs to build or inspect an OCI image is a task for local mode or a derived
image, not for the stock contributor container.

**Beyond the baseline, the repository declares what it needs** in a small
manifest, `<checkout>/.hive/tools` — one directive per line, `#` comments
([#7925](https://github.com/hivecommons/hive/issues/7925), second half):

```
pip ruff==0.6.9
pip "pytest-cov>=5,<6"
apt libfoo-dev        # recorded in the relay log, not installed
```

When a task is assigned and its checkout already exists under
`$HIVE_WORKSPACE_DIR/<owner>/<repo>`, the relay runs `bin/repo-toolchain.sh`
against it **before typing the prompt** and installs the `pip` lines into the
venv above in one `python3 -m pip install -- …` call. The first task on a repo
has no checkout yet (the agent clones it), so that task runs on the baseline
alone and every later one gets the extras; the step is time-boxed
(`HIVE_REPO_TOOLCHAIN_TIMEOUT_MS`, default 180 s) and never fails a task — a
container without egress logs pip's failure and the task proceeds.

The manifest is content from the repository under work, so nothing in it is
executed: only `pip <requirement>` is acted on, each requirement must be a bare
PEP 508 `name[extras][version-spec]` (URLs, paths, `-r`, `--index-url`, `-e`
and anything pip would read as an option are rejected and named), at most 32
of them, and `--` ends pip's option parsing. `apt` lines are recorded and
skipped — the container runs unprivileged by design and has no sudo — so the
log says what the image is missing rather than the task silently lacking it.
`.devcontainer/devcontainer.json`'s `postCreateCommand` is deliberately not
honoured: it is an arbitrary shell command from the checkout. For anything
apt-shaped, a derived image with an entrypoint hook remains the supported way
to add tools — see below.

## Extending the contributor image (downstream hooks)

The contributor entrypoint (`bin/contributor-agent.sh`) ships an extension seam
for derived images ([#2393](https://github.com/hivecommons/hive/issues/2393)
item 4), so a downstream front end (for example `projectbluefin/donate-clanker`)
can inject setup without forking the entrypoint and re-implementing its tmux
wait/attach logic:

1. **Hook directory** — every readable `*.sh` in `/etc/hive/entrypoint.d/`
   (override the directory with `HIVE_ENTRYPOINT_HOOK_DIR`) is run, in shell
   glob order.
2. **Inline hook** — if `HIVE_PRE_AGENT_HOOK` is set, its value is then
   `eval`'d.

Both run at a deliberate point in startup: **after** the contributor env
(`contributor.env`) and the default backend helpers (`backends.conf`) are
loaded, and **before** backend detection and the tmux/CLI launch. Hooks are
**sourced, not exec'd**, which is what makes the seam useful:

- anything a hook `export`s is inherited by the relay, the tmux session, and
  the CLI backend;
- a hook can override shell helpers such as `backend_binary()` or
  `backend_perm_flag()` and the override survives, because nothing reloads the
  defaults after the seam runs.

A minimal derived image. The base tag must match the launcher's channel:
`:edge` for a v6 checkout, `:v5-latest` for v5 (`:latest` can resolve to
either line; see `HIVE_CONTRIBUTOR_IMAGE` in [env-vars.md](env-vars.md)). Deriving from the other channel reproduces
[#13248](https://github.com/hivecommons/hive/issues/13248), since the
launcher's entrypoint features are missing from the image.

```dockerfile
FROM ghcr.io/hivecommons/hive-contributor:edge
COPY 10-my-setup.sh /etc/hive/entrypoint.d/10-my-setup.sh
```

```bash
# /etc/hive/entrypoint.d/10-my-setup.sh — sourced by the entrypoint
export MY_TOOL_CONFIG=/etc/mytool.yaml
backend_binary() { echo "my-wrapped-cli"; }
```

Trust note: hooks run with the entrypoint's full privileges inside the
contributor container, and `HIVE_PRE_AGENT_HOOK` is `eval`'d verbatim — only
bake hooks into images you build, and only pass `HIVE_PRE_AGENT_HOOK` values
you would be willing to type into that container's shell yourself. Both knobs
are listed in the [environment variable reference](env-vars.md).

## Troubleshooting: the backend dies seconds after every task

Symptom: the CLI starts fine and sits at its prompt, the relay reports `CLI ready` and `Task prompt sent to CLI`, and then the backend exits a few seconds later with a non-zero status — no crash, no log, no message. The pane falls back to a shell, and (on a relay without the liveness fix) subsequent task prompts get typed into that shell.

Check the pane's working directory:

```bash
tmux display-message -p -t <session> '#{pane_current_path}'
```

If it ends in `(deleted)` — or the pane's shell printed `shell-init: error retrieving current directory` when it started, or your prompt shows the directory as `.` — the tmux **server** is holding a working directory that no longer exists, and every pane it forks inherits it. This happens when the server was started from a directory that was later removed (for example a nested clone's `v2/pkg/agent`, orphaned when the repo renamed `v2/` to `src/`).

Backends differ here: `agy` refuses to run without a resolvable working directory and exits `2`; `claude`, `codex` and `goose` tolerate it, so the same server looks fine for them.

`just contribute-hive` now `cd`s into the repo as part of the launch command, which works around a poisoned server, and warns when it detects one. To clear it properly:

```bash
tmux kill-server    # ends ALL tmux sessions, then start the relay again
```

Note that `tmux new-session -c <path>` does **not** fix this on an already-poisoned server: the pane is still forked into the deleted directory.

## Troubleshooting: the tmux session itself is gone

Symptom: the relay logs `CLI ready`, accepts a task, then reports the CLI as `starting` on every tick and eventually fails the task as `environment` — ten minutes later (`CLI_READY_TIMEOUT_MS`), having renewed its lease the whole time. `tmux ls` on the host shows no `contributor` session (or `no server running`).

Cause: `tmux capture-pane` failing for *any* reason reads as an empty pane, and an empty pane classifies as `starting`. When the whole session disappears — typically an operator attached to the pane at the moment the CLI exited, so their client ended the shell in the ~1 s window before the relaunch command was typed — the relay had no way to tell "starting" from "gone" ([#7863](https://github.com/hivecommons/hive/issues/7863)).

The relay now checks `tmux has-session` at the top of every readiness poll. If the session is missing it recreates it with the entrypoint's name, geometry and working directory (`tmux new-session -d -s <session> -x 200 -y 50 -c <AGENT_CWD>`), types the CLI launch into it, and logs loudly:

```
tmux session 'contributor' no longer exists — ... recreating it (#7863).
Recreated tmux session 'contributor' and relaunched claude; waiting for it to become ready.
```

If the session cannot be recreated (tmux binary gone, server socket unwritable), a task currently held by the relay is failed **on that poll** with `failure_kind: environment`, so the hub can hand it to another contributor instead of waiting out the lease. The relay keeps polling, so a session an operator creates by hand is picked up on the next tick.

Note that this is different from the poisoned-server case above: a recreated session inherits the server's working directory, so if `pane_current_path` shows `(deleted)` you still need `tmux kill-server`.

## Troubleshooting: `Hostname/IP does not match certificate's altnames`

Symptom: every connect attempt logs

```
Connecting to wss://hosted-<slug>.hive.kubestellar.io/api/contribute/ws...
WebSocket error: Hostname/IP does not match certificate's altnames: Host: hosted-<slug>.hive.kubestellar.io. is not in the cert's altnames: DNS:*.hive.hivecommons.dev, …
Connection closed (code=1006 …) Reconnecting in 16000ms...
```

Cause: the hosted fleet moved apex from `*.hive.kubestellar.io` to `*.hive.hivecommons.dev` on 2026-09-04. A `~/.config/hive/contributor.env` written by `just contribute-setup` before that date still carries the old host on its `HIVE_HUB` line. The old apex answers HTTP with a 301, but a WebSocket handshake does not follow redirects, and the hosted subdomains are outside the current certificate, so the TLS handshake fails before any redirect could be seen.

What the relay does now:

- **Known retired apex** — `contribute-hive` (and the relay itself, including on a `SIGUSR1` reload) rewrites `*.hive.kubestellar.io` to `*.hive.hivecommons.dev` in memory, keeping the per-hive label, and warns once naming the file to edit. Nothing is written back to `contributor.env`; update the `HIVE_HUB` line there (or re-run `just contribute-setup`) to silence the warning.
- **Any other hostname mismatch** — the relay stops redialing that URL (no more `Reconnecting in …` loop), prints one remediation line naming `contributor.env`, and, for a hosted hive, asks the hub's `/api/registry` for the hive's current `dashboardUrl` and retries there **once**. `relay-status.json` reports the parked hub as `readiness: hive-moved`. A standalone hive (no hub to ask) is parked immediately.

Fix: `export HIVE_HUB=wss://<current hive host>/contribute` for this run, and change the `HIVE_HUB` line in `~/.config/hive/contributor.env` to match; or `just contribute-setup <cli>` to pick the hive again from the hub's listing. Your registration token is unchanged by the move.

## Protocol compatibility

Both sides state a contributor-protocol version: the hub advertises its own on `auth_ok`, and the relay declares `relay_protocol_version` in `auth_response`. Since [#2547](https://github.com/hivecommons/hive/issues/2547) both sides also **compare** them, so an old relay against a new hub is something you are told about rather than something you infer from misbehaviour:

- **On the relay** — a mismatch prints one line on the contributor's own terminal (`Protocol older: hub 1.4 is behind this relay 1.2 …`), once per hub.
- **On the hub** — the Operations tab shows a `protocol: client 1.1 · hub 1.2 · older than this hub` line under the clanker row, and the hub log records the verdict at connect.

Versions are `MAJOR.MINOR`. A MINOR difference is purely additive — the older side simply doesn't know about features added since. A MAJOR difference means the wire contract changed and behaviour is undefined; update the relay.

**Nothing is gated on this, in either direction.** A drifted or even majorly-incompatible relay authenticates, is admitted, and receives exactly the work it received before; a relay that sees a hub version it doesn't recognise keeps working normally. A version is self-reported client text, so acting on it would mean routing on a value the client controls. The comparison is a diagnostic, not a control — if you need to keep a client away from work, use the server-side controls (trust tiers, `contribute_allow_models`, the allow/deny filters), which are enforced rather than declared.

A relay that declares no version at all reads as `unknown` and is **not** treated as incompatible — that is what every relay written before the versioned handshake sends.

Both surfaces render nothing when the versions agree, so a healthy fleet stays quiet. The in-tree relay and hub always match (a test fails the build if they drift); the comparison exists for third-party relays and for deployments running a hub and relay from different releases.

Protocol 1.4 adds one optional relay health report: `auth_response` may carry
`knowledge_loaded: true|false` plus `knowledge_error` when the relay's
`~/agent.md` is missing or fails the knowledge-export shape check. The hub stores
that state on the contributor profile and surfaces it on the Operations clanker
row: loaded knowledge renders no badge, a reported missing or invalid export shows
`no knowledge loaded` with the relay's reason in the tooltip, and a protocol 1.4+
relay that omits the state shows the warning `knowledge: not reported` because a
current relay should have sent it. Older relays (protocol before 1.4, or no
declared protocol) instead get a neutral grey `knowledge: not reported — relay
too old` badge whose tooltip points at the protocol mismatch line and tells the
contributor to update the checkout and restart `just contribute-hive`. A relay
may later send `knowledge_state` with the same two fields when its background
knowledge refresh changes the loaded state; old hubs ignore the new message, and
new hubs treat an absent field as not reported rather than false.

## Priority PR-fix scheduling groundwork (#12436)

**Design history, not an availability warning.** The scheduling-primitive notes below describe the earlier #12436 groundwork. Current v5 has stage reconciliation, task delivery, relay parallel/preempt handling, and capability advertisement; use [fix-pr tasks](#fix-pr-tasks) for the shipped contract and [operator visibility](#what-the-operator-sees-operations--connected-contributor-agents) to verify delivery. A relay that does not advertise `fix_pr_interrupt_v1` still does not receive mid-task interrupts.

<details>
<summary>Original groundwork contract and implementation checklist</summary>

The groundwork accepted optional `capabilities.parallel_sessions` on `auth_response`.
That proposal counted **all** sessions, including the primary: omitted/zero or one meant
single-session; three means one primary plus at most two parallel fixes.
Declarations are advisory, bounded to 0–64, and do not override server-side
concurrency limits or credential/acceptance gates. This field alone does **not**
opt a relay into interrupts. No `fix-pr` server capability was advertised at that stage; current capability negotiation is described in [fix-pr tasks](#fix-pr-tasks).

`pkg/contributefix` supplies the scheduling primitive for the stage-072 adapter:

- Create one queue per contributor account, not per socket/session. Supply only
  verified, claim-linked feedback, with repo, PR number, head SHA, PR creation
  time, failing checks and review asks. External authors without a relay claim
  must not be put in a relay queue.
- `Dispatch` reserves fix tasks with `kind: fix-pr`, `priority: interrupt`, a
  `prs` list of head-specific feedback, and instructions to push to the existing
  branches with the same sign-off. Its IDs are **local reservation IDs**, not
  replacements for the wire task ID/generation or scoped credential checks.
- Human changes-requested feedback precedes CI-red feedback; otherwise oldest
  PR first, with a stable repo/number tie-break. CI tasks coalesce only with the
  same repository, check name **and** nonempty error signature. Matching feedback
  arriving after delivery waits for that batch, rather than mutating its payload
  or running a second task for the same cause concurrently.
- Parallel dispatch reserves at most `min(parallel_sessions - 1,
  max_parallel_fixes)` tasks, never the primary session. The caller invokes
  `Dispatch` again after `Finish` to refill slots. Offline queues do not dispatch.
- Single-session dispatch proposes `preempt` once. The adapter must park the
  primary with its claim alive, finish the fix, actually resume the primary,
  then acknowledge `ResumePrimary`. The focus window starts at that resume,
  not at dispatch or completion. A duplicate acknowledgement cannot extend it.
- Reject delivery **before acceptance** with `Reject`; this restores queued
  feedback without overwriting a newer head. Accepted-task failures instead use
  `Finish`, with retry policy handled by the adapter. Stale completion IDs cannot
  free newer slots, and stale green observations cannot remove a newer head.
- `Counts` reports queued **PRs** and in-flight **tasks** (a coalesced task may
  cover multiple PRs). Every new-work claim boundary must consult `canClaimNew`;
  pending, in-flight, or not-yet-resumed work prevents taking new issues.

At the groundwork stage the queue was in memory and not wired into stage reconciliation or task selection. Its implementation checklist covered persistence/recovery, presence/grace settings, enqueue/dequeue logs, profile/dashboard counts, idempotent GitHub nudges, gated takeover, relay parallel launch/park/resume, heartbeat capabilities, stage mirrors, legacy-writer retirement, and Settings/config parity (#12436).

That checklist is design history, not a statement that today's relay lacks delivery. The current binding in `pkg/dashboard/contribute_fixqueue.go` and relay handlers in `bin/contributor-relay.js` implement the shipped dispatch modes above. Verify the deployed peer's advertised capabilities and Operations view rather than inferring delivery from this old proposal.

</details>

## Custom stylesheets

The contributor leaderboard and spoke dashboard accept a shareable custom stylesheet parameter, letting a hive brand its public surfaces from a public GitHub repo. See [Custom stylesheets](custom-stylesheets.md) for the accepted `owner/repo/path.css@ref` form, the server-side sanitizer rules, scoping, and the size cap.

## Umbrella and owner-only issues are never handed to a relay

A relay cannot finish an umbrella (its children carry the work) or an issue that waits on a person, and a claim on one wastes a task. The hub therefore refuses both at offer time, drops them from `actionable_items` / `candidate_items`, and counts them as `umbrella_items` / `human_only_items`. Nothing is edited on the issue: it keeps its stage, stays actionable for the owner and the hive in the dashboard, and an umbrella is closable (the owner, the per-repo `parent_autoclose` policy, the tracker-closing sweep). This is deliberately not the `hive/tracking` marker, which blocks every automatic close.

```yaml
hub:
  contribute_umbrella:
    enabled: true                    # default; false restores the old tracker check only
    labels: [umbrella, tracker, epic, meta-tracker]
    title_prefixes: ["[Tracking]", "[Epic]", "[Umbrella]", "[Tracker]"]
    task_list_min: 2                 # issue or PR references in a checklist
    human_only_labels: [needs-human, human-only]
    withdraw_advertisement: true     # remove help wanted / good first issue from an umbrella on the next sweep
    per_repo:
      owner/repo:
        labels: [umbrella, program]
        withdraw_advertisement: false
```

A per-repo field that is left out inherits the hive-wide value. The relay's own empty-queue message can name these counts; that is a relay-side follow-up.
