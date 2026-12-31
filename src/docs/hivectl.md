# hivectl

`hivectl` is the non-interactive command-line client for a running Hive
dashboard API. The `hive` binary runs the service; `hivectl` inspects and
operates it.

Choose the task before choosing credentials:

| I want to… | Start here | What you need |
| --- | --- | --- |
| Check or operate a running Hive | [First commands](#first-commands), then [command reference](#commands) | Its dashboard URL and an accepted credential. Reads do not grant permission to write. |
| Watch agents in a terminal | [Launch and endpoint selection](#launch-and-endpoint-selection) | A real terminal; the TUI uses `HIVE_DASHBOARD_URL`, not `--server`. |
| Contribute my worker to Hives | [Contributor profiles](#hives--named-profiles-for-the-hives-you-contribute-to) | Local contributor setup; profiles are separate from dashboard login. |
| Enroll a repository in hosted lite mode | [`enroll`](#enroll--spoke-based-lite-repo-enrollment) | Local `gh` authentication and repository access. |
| Export or analyze evidence locally | [`evidence`](#evidence--export-stored-bundles), [benchmarks](#evidence--benchmark) and [leaderboard records](#benchmarks-export-leaderboard-records-offline) | The inputs named by that command; these are not agent-control procedures. |
| Develop or record the TUI | [Seeing it run](#seeing-it-run) | A source checkout and the developer tools listed there. |

A **spoke** is a Hive connected to a coordinating **hub**. These deployment names do not choose your permissions: the dashboard's authentication policy does. See the [glossary](dashboard-glossary.md#terms) for other terms.

## Quick start

### Getting the binary

On a host installed with `bin/hive-podman-setup.sh` there is nothing to do:
the installer extracts `hivectl` from the Hive image onto the host —
`~/.local/bin/hivectl` rootless, `/usr/local/bin/hivectl` rootful — and
refreshes it on every re-run, so it always matches the running hive. This is
the supported route on image-based hosts (Fedora Silverblue/Bluefin, RHEL
image mode), which have no Go toolchain and a read-only `/usr` (#5646).

The same extraction works by hand against any pulled Hive image. The image
carries the binary as cargo at `/usr/local/share/hive/hivectl` (deliberately
off the container's PATH — it is a client of the dashboard API, not part of
the runtime; run it on the host, never inside the container):

```bash
podman create --name hivectl-extract ghcr.io/hivecommons/hive:stable
podman cp hivectl-extract:/usr/local/share/hive/hivectl ~/.local/bin/hivectl
podman rm hivectl-extract
```

Without any local image, each tagged GitHub release publishes the binary as
a release asset: `hivectl-linux-<arch>` for `amd64` and `arm64`, extracted
from the released image, so the download is byte-identical to the client
that image ships (#26889). Each asset sits beside a SHA-256 checksum
(`.sha256`) and a keyless cosign bundle (`.sigstore.json`) — the checksum
catches a damaged download, the signature proves the release workflow
published the file:

```bash
sha256sum -c hivectl-linux-amd64.sha256
cosign verify-blob hivectl-linux-amd64 \
  --bundle hivectl-linux-amd64.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/hivecommons/hive/\.github/workflows/tagged-release\.yml@'
chmod +x hivectl-linux-amd64
mkdir -p ~/.local/bin && mv hivectl-linux-amd64 ~/.local/bin/hivectl
```

This is the route for a contributor who only connects to remote hives (it is
the route Forager's terminal-free setup builds on); on an image-based host
prefer the installer above, whose client always matches the running hive.

Contributors working from a checkout usually do not need a Go toolchain: `just contribute-tui` and `just contribute-hives` call `bin/hivectl-bootstrap.sh`, which resolves `HIVECTL`, `./bin/hivectl`, user/system installs, and `PATH` in that order. If none exists, it resolves an image from the checkout: a reachable release tag image such as `ghcr.io/hivecommons/hive:v5.4.0` wins when `git describe --tags --abbrev=0` names a release tag and the checkout has no newer `src/pkg/hivectl` changes than that image; otherwise it falls back to the branch channel (`v5` → `stable`, `v6` → `candidate`, `v4` → `stable`), and pulls that channel again when the copy on the machine is too old for the checkout. It extracts the binary into `./bin/hivectl`, records the image digest plus `hivectl version` in `./bin/.hivectl.source`, and refreshes when the digest changes. It then deletes the images it pulled earlier and no longer needs (their IDs are in `./bin/.hivectl.images`); it keeps images it did not pull and images a container uses. Before running a staged binary, the bootstrap refuses if that binary's commit predates checkout-local `src/pkg/hivectl` changes (excluding Go and Node test files and `testdata` fixtures), naming the checkout version, image/binary version, and the escape hatches. Override the image with `HIVECTL_BOOTSTRAP_IMAGE=...`; the skew check still runs and the error notes the override. An explicit `HIVECTL=/path/to/hivectl` bypasses image and skew checks because the user chose the binary.

To build from source manually, run from the repository root:

```bash
(cd src && go build -o ../bin/hivectl ./cmd/hivectl)
```

### First commands

Ask the operator which authentication lane the target dashboard accepts. The shared token is not a substitute for a personal session.

| Dashboard deployment | Authenticate for API commands |
| --- | --- |
| Self-hosted with `dashboard.auth_token`, no `authorized_users` | Export `HIVE_DASHBOARD_TOKEN` with the server's token. See [token setup and rotation](env-vars.md#generating-and-rotating-hive_dashboard_token). |
| Direct-route spoke with an `authorized_users` allowlist, or hub-hosted Hive | Run `hivectl --server URL login`, approve its device-flow prompt, then use that same URL for commands. Login proves identity; the live allowlist decides your role. |

For a shared-token Hive:

```bash
# Point at a server (default: http://127.0.0.1:3001) and provide the token
# via an environment variable, never as a flag value. The value must match the
# server's dashboard token — see "Generating and rotating HIVE_DASHBOARD_TOKEN"
# in env-vars.md (generate with: openssl rand -hex 32).
export HIVE_DASHBOARD_TOKEN="..."
hivectl system status

# On a Podman-standalone host, talk to the gateway's published port — the
# installer prints the exact URL at the end of its run:
hivectl --server http://127.0.0.1:3001 system status

```

For a session-based Hive:

```bash
hivectl --server https://hive.example.com login
hivectl --server https://hive.example.com system status
```

Success prints the Hive's runtime status. Next, inspect `hivectl agent list` or open the [TUI](#launch-and-endpoint-selection). If access fails, check the URL and credential lane first; exit 3 means authentication or authorization failed, while exit 4 means a connection or timeout failure. A successful read does not prove permission for an owner-only write.

From a source checkout the binary is `bin/hivectl` instead. Repository enrollment is a separate task: see [`enroll`](#enroll--spoke-based-lite-repo-enrollment).

## Running against a local Hive

Read-only and operational commands (`system`, `agent list/get/logs/kick/...`,
`bead`, `governor get`, `observe`) work against a plain local Hive. A few
commands need extra setup that a hand-run instance may lack:

- **knowledge writes** (`create/update/delete/import`) require the knowledge
  layer to have a wiki `url` in `hive.yaml` — Hive does not bundle llm-wiki, so
  a `path`-only layer returns "no configured endpoint".
- **config writes** (`agent prompt/model/backend/pipeline set`, `governor
  *-set`) write to the server's `/data/policies` dir, which must be writable
  (e.g. a container or Linux run); some take effect only after reload/restart.
- **auth**: set `dashboard.auth_token` (or `HIVE_DASHBOARD_TOKEN`) and pass it
  via `--token-env`. Bearer auth is rejected on direct-route spokes
  (`authorized_users` set with `hub_proxied: false`), which require a per-user
  session instead.

## Global options

| Flag | Default | Description |
| --- | --- | --- |
| `--server` | `http://127.0.0.1:3001` | Dashboard API base URL |
| `--token-env` | `HIVE_DASHBOARD_TOKEN` | Env var holding the auth token |
| `--timeout` | `30s` | Per-request (or stream) timeout |
| `-o, --output` | `table` | Output format: `table`, `json`, `yaml`, `jsonl` |

Results go to stdout, errors to stderr. Exit codes:

| Code | Meaning |
| ---: | --- |
| 0 | Success |
| 1 | Local/unclassified failure |
| 2 | Invalid arguments or missing `--yes` |
| 3 | Authentication/authorization failure |
| 4 | Connection or timeout failure |
| 5 | Hive API/server-side error |

### Result object for commands that change state

With `-o json` (or `yaml`, `jsonl`), a command that changes state prints
exactly one result object on stdout, on success and on failure alike. The
text it prints in table mode, prompts included, goes to stderr instead:

```json
{ "schema": "hive.result/v1", "ok": true, "command": "hives use", "target": "acme",
  "changed": true, "warnings": [], "error": null }
```

- `changed` is `false` when the command found nothing to do (the hive was
  already active, the hub already followed that mode, a confirmation was
  declined).
- `warnings` lists the warnings the command also wrote to stderr.
- On failure `ok` is `false` and `error` is `{ "code": "...", "message": "..." }`;
  `code` is `usage`, `auth`, `connection`, `api` or `failure`, matching exit
  code 2, 3, 4, 5 or 1. A failed `hives hub adopt` or `refresh` can still
  report `changed: true` when it enrolled some Hives before another failed.
- `data`, when present, is the command's own payload: the server's answer to
  `contribute tokens revoke`, the per-Hive rows of `hives hub adopt` and
  `hives hub refresh`.

The commands are `hives add`, `reissue`, `use`, `move`, `set`, `enable`,
`disable`, `rename` and `remove`; `hives hub add`, `adopt`, `follow`,
`refresh` and `remove`; `contribute login`; `contribute tokens revoke`; and
`relay start`, `stop`, `drain` and `resume`, whose `data` is the relay's
[status object](#relay--status-stop-drain-and-resume-without-a-checkout).
Fields are only ever added; readers ignore fields they do not know.

## Commands

Use these groups as reference after connecting successfully. Before changing an agent, inspect its current state; after a write, read it back. Server-side role and policy checks still apply.

### version — local client and relay

```bash
hivectl version
hivectl version -o json
```

`hivectl version` works offline and reports the installed CLI build.
`hivectl system version` asks the running Hive for its version via the
dashboard's `/api/version` endpoint.

JSON output uses `schema: hive.version/v1` and includes `hivectl_version`
with `commit` when available. The `contributor_protocol_version` field is
the version the relay reported in the local status snapshot. The CLI verifies
that the snapshot belongs to a live relay. If the relay has no readable live
snapshot or its release does not report a protocol version, the field is
`null` in JSON and the text output says `unknown`. For a relay in an instance
directory, use its existing `HIVE_CONTRIBUTOR_CONFIG_DIR` to select the local
status.

### system — runtime state

Start with `status` for a summary, then `health` if something looks wrong. Use JSON for scripts; `snapshot` gives a broader diagnostic view. These commands inspect the service rather than start or restart it.

```bash
hivectl system status -o json
hivectl system health
hivectl system version
hivectl system snapshot
hivectl system events --follow --timeout 2m -o jsonl   # SSE stream as JSONL
```

`events` is a stream, so `--follow` is required and output must be `jsonl`.

### capabilities — what this hivectl supports

`capabilities` reports this binary's version, the versions of the file schemas it writes and the features it supports, without contacting a server. A client that drives hivectl checks a feature here instead of guessing from the version string.

```bash
hivectl capabilities -o json
```

```json
{
  "contributor_protocol_version": null,
  "features": ["ai_login.claude", "github.sign_in_stdin", "output.result", "profiles.preserve_unknown",
               "relay.drain", "relay.resume", "relay.start", "relay.status", "relay.stop"],
  "feature_availability": [
    {
      "name": "ai_login.claude",
      "available": true,
      "detail": "claude CLI at /usr/local/bin/claude"
    }
  ],
  "hivectl_version": "(devel)",
  "schema": "hive.capabilities/v1",
  "schemas": { "hive.profiles": 1, "hive.relay.status": 1, "hive.result": 1 }
}
```

`contributor_protocol_version` is read the same way as in [`hivectl version`](#version--local-client-and-relay): from the live local relay's status snapshot, and `null` when it cannot be known.

Feature names are only ever added; removing one bumps the `schema` major version. Readers ignore features and fields they do not know. `profiles.preserve_unknown` means a save of `~/.config/hive/profiles.yml` keeps keys this hivectl does not recognise; see the [`profiles.yml` schema policy](contributor-relay.md#profilesyml-schema-policy). `output.result` means state-changing commands print the [result object](#result-object-for-commands-that-change-state) (`hive.result`). Each `relay.<verb>` names a [`hivectl relay`](#relay--status-stop-drain-and-resume-without-a-checkout) verb this build has. `ai_login.claude` means this build has `hivectl ai-login claude`; because that flow drives the claude CLI, `feature_availability` reports whether the CLI is on this machine's PATH, so a client such as Forager can check before driving the command.

### agent — manage and operate agents

List agents to get an exact name, then inspect that agent and its logs. `kick` asks it to work; pause, resume, restart and delete are operational changes, not log filters. The `pause|resume|restart` line below denotes three alternatives: choose one word, rather than pasting the `|` characters into a shell.

```bash
hivectl agent list
hivectl agent get quality -o yaml
hivectl agent logs quality --lines 200
hivectl agent kick quality --prompt "Review the work list"
hivectl agent pause|resume|restart quality
hivectl agent export quality -o yaml            # portable AgentDefinition
hivectl agent import --file agent.yaml --preview # validate without applying
hivectl agent delete ux-discovery --yes
```

Configure an agent (prompt template, model/backend, pipeline toggles):

```bash
hivectl agent prompt get quality --raw
hivectl agent prompt set quality --file quality.md
hivectl agent model-set quality claude-sonnet-4-6
hivectl agent backend-set quality claude
hivectl agent jev-mode-set scanner assist                  # Jev typed-decision tool: off | assist
hivectl agent pipeline-set quality --file pipeline.yaml   # map of step: bool
```

### knowledge — inspect and maintain knowledge

Search or list entries before changing them, then get the exact layer and ID. `stats` and `health` help diagnose an empty or unavailable store. Writes need the layer's configured wiki endpoint; deletion needs `--yes`, and lifecycle-state changes are owner-only as described below.

The `knowledge` group is also available under the alias `wiki`. Suggestions are a separate local, PR-based workflow; they do not immediately publish knowledge.

```bash
hivectl knowledge search "user journey" --limit 20
hivectl knowledge list --limit 200 --offset 0 -o json  # first page across all layers
hivectl knowledge list --limit 200 --offset 200 -o json # next page
hivectl knowledge list --layer project        # layer: personal|project|org|community
hivectl knowledge list --state draft --tag review-feedback  # owner only: lessons awaiting approval
hivectl knowledge get project create-project
hivectl knowledge stats
hivectl knowledge health                      # knowledge engine health check
hivectl knowledge graph --root create-project --depth 3 -o json
hivectl knowledge export > hive-knowledge.md

hivectl knowledge create --file fact.yaml     # title + body required
hivectl knowledge update project create-project --file update.yaml
hivectl knowledge import --file ux-wiki.md --format markdown --layer project
hivectl knowledge delete project create-project --yes
```

Without `--layer`, `knowledge list` returns one page: `--limit` defaults to 50
(1–200), and `--offset` defaults to 0. The response includes `total`, `limit`,
`offset`, and `has_more`; while `has_more` is true, request the next page by
increasing `--offset` by `--limit`. `--type` applies before pagination.
With `--layer`, the command still lists the entire layer; combining `--layer`
with `--limit` or `--offset` is an error.
`--tag` (repeatable or comma-separated) lists only facts carrying every given
tag. `--state` (comma-separated `draft`, `approved`, `deprecated`,
`superseded` or `all`) lists only facts in those lifecycle states; any state
other than `approved` needs the owner role, and the server refuses the request
otherwise. Neither flag combines with `--layer`. Approve a listed draft with
`hivectl knowledge state <id> approved`.

`graph` reads the knowledge graph (`--root` optional; `--depth` defaults to 2
and must be greater than zero). `import` posts Markdown or structured content
from `--file` or `--stdin` (`--format` defaults to `markdown`, `--layer` to
`project`) and, like the other knowledge writes, needs the layer's wiki `url`
configured — see [Running against a local Hive](#running-against-a-local-hive).

`state` changes an entry's lifecycle state (`draft`, `approved`, `deprecated`
or `superseded`) in the local channel that holds it, via
`PUT /api/knowledge/entry/{id}/state`. It is owner-only, and the change is
recorded in the audit log together with `--reason`. `superseded` requires
`--superseded-by`, which names the replacement entry in the same channel. See
[Knowledge lifecycle states](knowledge-lifecycle.md#changing-state-over-the-api).

```bash
hivectl knowledge state old-relay deprecated --reason "relay removed"
hivectl knowledge state old-relay superseded --superseded-by relay-v2 --reason "relay rewritten"
```

`drain-memory --legacy` is a one-shot, owner-only drain of the shared
home's Claude auto-memory (`/data/home/.claude/projects/*/memory`), which
per-agent CLI homes stopped writing to but left in place. Each memory fact
becomes a `state: draft` entry in the `bead-synth-wiki` vault tagged
`cli-memory` and `agent:shared`, deduplicated by content hash, via
`POST /api/knowledge/cli-memory/drain-legacy`; the run is audited. Memory files
are left alone unless `--truncate` is given, and even then only files whose
every fact is now stored are emptied (`kept` lists the rest). Review the drafts
as described in
[Auto-memory drafts](knowledge-lifecycle.md#auto-memory-drafts).

```bash
hivectl knowledge drain-memory --legacy
hivectl knowledge drain-memory --legacy --truncate --output json
```

`suggest` lets an agent propose a knowledge change without changing what other
agents see. It runs locally against a repository checkout (no dashboard call):
it writes the change under `.hive/wiki/` (`--dir`, `--repo-root`) and prints
the branch, PR title and PR body to open a pull request with. The suggestion
becomes approved knowledge only when a human merges that PR; closing the PR
rejects it.

```bash
hivectl knowledge suggest --title "Retry relay uploads" --body-file note.md \
  --source https://github.com/acme/app/pull/12 --reason "learned while fixing #12" \
  --type gotcha --repo acme/app --layer project --tags relay,ops --pr-body-file pr.md
hivectl knowledge suggest --action replace --target old-relay --title "Relay v2" --stdin \
  --source acme/app#40 --reason "relay rewritten"
hivectl knowledge suggest --action deprecate --target old-relay --source acme/app#41 --reason "relay removed"
```

`--action` is `add` (default), `update` (rewrite `--target` in place),
`replace` (new entry; `--target` is marked `status: superseded` with
`superseded_by`, and the new entry records `supersedes`) or `deprecate`
(`--target` is marked `status: deprecated`). `--source` (PR/issue URL or
`owner/repo#N`) and `--reason` are always required. `--status` is the proposed
lifecycle status once merged (`draft`, `approved` — the default — or
`deprecated`). Existing entries with a similar title are written to the
entry's `related` front matter and listed in the PR body as possible
duplicates, and every entry carries a `dedupe_key`.

### bead — work items

A **bead** is a record in Hive's work ledger. It may track an issue, a review/advisory finding or another task; creating one does not itself open a GitHub issue or publish an approved knowledge entry. Use `knowledge` for knowledge entries.

First list the target agent's beads. Create a bead only when you want to add work to that store; `--priority 2` means medium priority. The supported priorities are 0 critical, 1 high, 2 medium, 3 low and 4 minor.

```bash
hivectl bead list --agent quality -o json
hivectl bead create --agent quality --title "Review UX journey" --type advisory --priority 2
hivectl bead reset --agent quality --reason "replace stale findings" --yes
```

**Reset closes work; it does not delete the ledger.** An owner may reset one agent's store with `--agent`, or every initialized agent store by omitting it. In those stores, open, in-progress and blocked beads become closed with the reason and timestamps; already closed records stay closed. The response reports closed counts. List the beads again to check the result, especially after an all-store reset: individual store failures are logged server-side, so a response is not a guarantee every store was reset. This does not close linked GitHub issues or change knowledge entries.

### workflow — workflow models

Inspect the hive's workflow-model library and make a copy from the terminal — until now a copy could be made only in the dashboard or through the API. Reads are open to any dashboard user; `copy` and `delete` need the owner role the API already enforces, and `delete` asks for `--yes`.

`copy` makes the same copy the dashboard's Duplicate button makes: it posts to the same `POST /api/workflows/{name}/{version}/duplicate` endpoint ([#28760](https://github.com/hivecommons/hive/issues/28760)), which saves the copy under the new name as version 1 with provenance `local` — or as the next free version when the name's `1` is already taken, so a copy never overwrites an existing workflow — the origin named in the description and recorded in the copy's `metadata.lineage` (`forkedFrom`). The model's `source` is kept exactly as the original's — it records where the model came from, and the editor shows it read-only for the same reason as Provenance: a value the model carries, not one a person picks. It does not decide how a copy behaves; only the workflow the binary ships is the built-in one, by its declared provenance — the store clears that claim on every saved file, whatever it says — and a copy under a new name is an ordinary model whose behaviour is set by its content and its `derivation.mode`.

```bash
hivectl workflow list                       # the catalogue: hive-default included
hivectl workflow get cncf-techdocs 1 -o json
hivectl workflow copy hive-default 1 my-lifecycle
hivectl workflow delete my-lifecycle 2 --yes
```

### governor — scheduler configuration

Read `governor get` before applying configuration. The `*-set` commands write the supplied configuration; agent add/remove changes the configured fleet. The server needs a writable policy directory, and some writes need a reload or restart as described [above](#running-against-a-local-hive).

```bash
hivectl governor get -o yaml
hivectl governor thresholds-set --file thresholds.yaml
hivectl governor budget-set --file budget.yaml
hivectl governor repos-set --file repos.yaml
hivectl governor agent-add ux-discovery --backend copilot --model claude-sonnet-4-6
hivectl governor agent-remove ux-discovery --yes
hivectl governor hotspots --repo hivecommons/hive   # merge hotspots: files concurrent PRs keep touching (GET /api/hotspots)
```

### github token — rotate the personal access token

Owner only, PAT-mode hives only (a GitHub App hive answers 409). The new token is read from `--stdin`, or from a prompt with echo turned off when you run the command in a terminal (a terminal on stdin is always read with echo off, even with `--stdin`). It is never accepted as an argument or flag value: a positional argument or a bad flag on `github token set` fails with a usage error that does not repeat what was typed, and any GitHub-token-shaped value (`ghp_...`, `github_pat_...`, the other `gh?_` forms and the old 40-hex format) is shown as `[REDACTED]` in every hivectl error.

The token is sent only to the configured `--server`: over https, or over plain http only to a loopback address. hivectl never follows a redirect on a request with a body, so a 3xx answer fails instead of carrying the token to another host, and no request follows a redirect from https to plain http. The server verifies the token against the configured GitHub API before anything is saved; a refused token (422) leaves the current one working, and a second attempt within the cooldown is refused with 429. The token is never printed back.

```bash
hivectl github token status                                  # fingerprint, login, last verified
pass show hive/github-pat | hivectl github token set --stdin
hivectl github token set --stdin < /run/secrets/github_pat
hivectl github token set                                     # prompts; input hidden
```

### ok-to-test-template — emit the /ok-to-test approval workflow

Prints the self-contained `issue_comment` GitHub Actions workflow that lets a repository's own `GITHUB_TOKEN` approve held (`action_required`) workflow runs on trusted same-repo bot PRs after a Hive App posts the command. The rendered workflow references no reusable workflow, so it works in repositories whose Actions policy only allows selected actions, on GitHub Enterprise Server, and in organizations that do not permit workflows from `hivecommons`; the Hive App itself needs no `actions: write` grant for this path. Install it in each governed repository by redirecting the output to `.github/workflows/hive-ok-to-test.yml`:

```bash
hivectl ok-to-test-template > .github/workflows/hive-ok-to-test.yml
hivectl ok-to-test-template --app-login hivecommons-hive[bot] > .github/workflows/hive-ok-to-test.yml
hivectl --server http://127.0.0.1:3001 ok-to-test-template > .github/workflows/hive-ok-to-test.yml
```

When `--app-login` is omitted, the login is read from the hive's `/api/config` (the `--server` the CLI points at). `--app-login` is required — a usage error, exit 2 — when the hive has no GitHub App configured.

| Flag | Default | What it does |
| --- | --- | --- |
| `--app-login <logins>` | the hive's configured App bot login | comma-separated Hive App bot login(s) allowed to issue the command |
| `--hive-app-login <logins>` | — | deprecated alias for `--app-login` |
| `--trusted-authors <authors>` | `dependabot[bot],renovate[bot]` | comma-separated trusted PR authors whose held runs the workflow approves; the App login(s) are always trusted |
| `--command <command>` | `/ok-to-test` | the slash command Hive posts on a held PR head |

The workflow's own behavior — who may issue the command, the same-repo-only rule, the `sentinel-alert` refusal and the approval step itself — is described in [GitHub App setup](github-app-setup.md). Fork heads are never covered: GitHub holds only same-repository `pull_request` runs behind the gate this workflow releases.

### claim / unclaim / claims — issue claims

```bash
hivectl claim hivecommons/hive#8380              # "mine" — contributors and agents back off
hivectl claim hivecommons/hive#8380 --until 6h   # hold longer than the hive default (4h)
hivectl claim hivecommons/hive#8380              # run again to renew
hivectl takeover hivecommons/hive#8380           # = claim --force: take over another person's claim
hivectl unclaim hivecommons/hive#8380            # release yours (or a lower-ranked holder's)
hivectl unclaim hivecommons/hive#8380 --force    # owner override: release regardless of holder
hivectl claims -o json                           # every live claim on this hive
```

A claim records who is working an issue *right now* ([#8380](https://github.com/hivecommons/hive/issues/8380)).
Holders are ranked **human > agent > contributor > external**: a human's claim takes an issue over from a hive
agent or a contributor agent and the displaced holder is told to stop — a relay session is
yanked off the item and handed different work immediately; an agent or an external bot sees the takeover
comment and the `preempted:<login>` label on the issue. At the same rank the command warns (`held`, exit 3
with the holder named) unless `--force`. A lower rank can never displace a higher one. Claims lapse on their
own (default 4h for a person, 2h for an agent kick, 15m for a relay task — configurable under `claims:` in
`hive.yaml`) and a relay's claim is released the moment its task finishes or is revoked. Any claim, a
person's included, is also released without being asked once `governor.claims.no_evidence_release_s`
(default 30m) passes with no sign of the holder's own work on the issue. The hive mirrors each
transition onto the GitHub issue as a `🔒`/`🔁`/`🔓` comment with a machine-readable `<!-- hive:claim … -->`
marker and a `claimed` label, so a human, a script or another hive can see the hold without asking the API.

### decide — let hive decide, outside the browser

```bash
hivectl decide hivecommons/hive#15126            # start a delegated decision, print the job, exit 0
hivectl decide hivecommons/hive#15126 --wait     # poll until done or failed (exit 1 on failure)
hivectl decide hivecommons/hive#15126 --status   # read the latest job without starting one
hivectl decide hivecommons/hive#15126 --type pr --no-merge --reason "reviewer requires_human"
```

The dashboard's "Let hive decide" as a command ([#24268](https://github.com/hivecommons/hive/issues/24268)):
when the browser tab wedges or its device auth expires, delegated decisions no longer freeze with it. The
command calls the dashboard's own `POST /api/repos/{owner}/{repo}/items/{number}/decide-delegated` route and
authenticates with hivectl's usual lanes (`hivectl login` session cookie, `HIVE_DASHBOARD_COOKIE`, or the
shared `HIVE_DASHBOARD_TOKEN`), so the hive resolves the same signed-in GitHub user, enforces the same
repo-hold role bar and `decisions.delegate.enabled` gate, and writes the same audit events and
operator-action ledger records as the dashboard's click — nothing is bypassed or widened, only the transport
changes. The job runs in the background on the hive: the command prints the started job (202), a 409 prints
the job already running and says to re-run with `--wait`, and a 401/403 answers with the dashboard's own
refusal. `--force` re-runs a stuck decision past the "already recorded" check, `--no-merge` decides without
the merger role (`/lgtm` + `/approve`, never a queued merge), and `--prs 10,11` decides an issue's nested
pull requests one by one. `--wait` is bounded by `--max-wait` (default 10m).

### review — review evidence

Use this to retrieve the evidence behind a PR review. Fetching needs **owner or merger** access to the target Hive; verifying a saved bundle needs no Hive session. Start with the newest bundle, then select an exact head if you are investigating an older decision.

```bash
hivectl review evidence hivecommons/hive#11061                  # newest bundle as JSON on stdout
hivectl review evidence hivecommons/hive#11061 --head 1a2b3c4   # a specific head (unique 7+ char prefix)
hivectl review evidence hivecommons/hive#11061 -o bundle.json   # save the bundle
hivectl review evidence hivecommons/hive#11061 --zip -o ev.zip  # bundle + verdict reports + review links
hivectl review evidence verify bundle.json --pubkey <hex>       # offline: hash + Ed25519 signature
hivectl review evidence verify ev.zip                           # uses the public key carried in the zip
```

`review evidence` reads `GET /api/review/evidence`. A bundle removed by retention
fails with `evidence expired`, not a generic not-found.

`verify` recomputes the canonical
hash, then checks the signature with `--pubkey` (hex, base64, or a file holding either) or, when omitted, the public
key embedded in the file (a zip manifest's `public_key`). Unsigned bundles, hash mismatches and bad signatures exit
non-zero. See [Review evidence bundle](review-evidence.md).

### search / repo health — portfolio search

```bash
hivectl search flaky test                                         # hits as a table: kind, repo, date, title, link
hivectl search --kind finding,sentinel --repo hivecommons/hive token
hivectl search revert --from 2026-10-01 --to 2026-10-28 -o json   # full response with highlights and facets
hivectl repo health hivecommons/hive                              # report-only health score and its components
```

`search` reads `GET /api/search` and needs owner or merger role; `repo health` reads
`GET /api/repos/{owner}/{repo}/health`. Both query only the hive named by `--server` (no hub fan-out). When that
hive runs with `search.enabled` off, both say `search is disabled on this hive` and exit non-zero. See
[Portfolio search](search.md).

### evidence — export stored bundles

Use this for a local report from evidence files you can read. No dashboard session or network is needed. By default it emits one JSONL row per PR; choose CSV for a spreadsheet, and check stderr for skipped invalid bundles before trusting totals.

```bash
hivectl evidence export                                            # every PR, JSON Lines on stdout
hivectl evidence export --since 168h --format csv --out ev.csv     # last 7 days as CSV
hivectl evidence export --since 2026-10-01T00:00:00Z --repo hivecommons/hive
hivectl evidence export --root ./evidence --format csv | column -ts,
```

#### Export storage and folding reference

`evidence export` reads the schema v1 bundles under `--root` (default `/data/evidence`, layout
`<org>/<repo>/<pr>/<sha>.json`) directly from the filesystem — no hive session, no network — and emits one row per
pull request, folding every bundle of the PR (verdicts from the newest bundle; outcome, links and open time from
whichever bundle recorded them) exactly as `GET /api/evidence/summary` does, so the numbers reconcile with the
dashboard Evidence charts.

#### Export filters and columns

`--since` takes an RFC3339 timestamp or a Go duration (`72h`) and keeps PRs opened at or after it; `--repo` narrows
to one `owner/name` (case-insensitive); `--format` is `jsonl`
(default) or `csv`; `--out FILE` writes a file instead of stdout. Rows are ordered by repo then PR number. Bundles that
do not parse or are not schema v1 are skipped and counted on stderr, never fabricated.

Columns: `repo`, `pr`, `head_sha`, `bundle_id`, `author_login`, `author_kind`, `author_model`, `acmm_level`,
`perspectives`, `reviewer_models`, `verdicts` (per perspective: perspective, verdict, model, backend, confidence),
`ci_conclusion`, `ci_captured_at`, `outcome` (`merged`, `closed` when a backfilled bundle records a close without merge, else `open`),
`merged_at`, `revert_of`, `reverted_by`, `followup_of`, `followed_up_by`, `shadow_review_would_have_held`,
`shadow_intent_would_have_blocked` (empty/`null` when the gate was not evaluated), `sentinel_hits`, `signed`,
`created_at`, `updated_at`, `opened_at`. In CSV, lists join with `;` and each verdict is `perspective:verdict:model:backend:confidence`.
Reporting only: nothing here reads into or alters merge eligibility. See
[Review evidence bundle](review-evidence.md#exporting).

### benchmarks: export leaderboard records offline

Use this to publish to [hivecommons.dev/benchmarks](https://hivecommons.dev/benchmarks/) by hand: it is the offline twin of the spoke's `GET /api/benchmarks/export` and runs the same converter over a local copy of the evidence tree. No dashboard session or network is needed.

```bash
hivectl benchmarks export --hive-hash 0123456789abcdef --out records.json      # one JSON array
hivectl benchmarks export --hive-id my-hive --since 2026-11-01 --by-month ./data/fleet
hivectl benchmarks export --hive-id my-hive --public-repo my-org/app --public-repo my-org/docs
```

`--root` (default `/data/evidence`) holds the schema v1 bundles. Exactly one of `--hive-id` (hashed locally and never written out) or `--hive-hash` (the 16 hex digits from Settings > Benchmarks or `/api/status`) is required. Output is a JSON array of records sorted by id, one author record and one reviewer record per PR, matching `schema/result.schema.json` in hivecommons/benchmarks. `--since` and `--until` take an RFC3339 time, `YYYY-MM-DD` or a Go duration and window on the bundle update time. `--by-month DIR` writes `DIR/<hash>/<YYYY-MM>.json` (the `data/fleet/` layout), merging by record id into any file already there and refusing to overwrite a file that is not a record array; commit those files to hivecommons/benchmarks as a pull request.

Privacy matches the HTTP exporter and is anonymized by default: records never carry logins, PR numbers, commit SHAs, prompts, finding text, paths or the hive id. `task.repo` and `source.org` appear only for repositories you list with `--public-repo owner/name`, because offline there is no GitHub client to look visibility up; list only repositories that are public. Differences from the HTTP exporter: bundle signatures are not verified, `cost.basis` is `unknown` (the launch-cost store lives on the running hive), and bundles that predate the `sandbox_runtime` stamp take `--sandbox-runtime` (default `none`). See [Benchmarks](benchmarks.md).

### selfreport: export reports that could not be filed

Use this when a hive cannot write to the report repo (a 403 behind a corporate network, a relay that is down): the report is queued in `/data/selfreport-outbox.json` and `hivectl selfreport export` prints it so you can file it by hand. See [Fleet report](fleet-report.md#the-fail-open-outbox).

```bash
hivectl selfreport export --format markdown
hivectl selfreport export --file ./selfreport-outbox.json --out reports.json
```

### evidence — benchmark

Use a benchmark when you want to compare PRs reviewed by Hive with those merged without it. You need a readable local evidence tree or a saved report for `--from-json`; the command does not log in to a Hive or send telemetry. It writes report and image files. `--readme FILE` supports legacy marked documents, not the hand-written root README.

```bash
hivectl evidence benchmark --month 2026-10 --out-dir src/docs/benchmarks
hivectl evidence benchmark --root ./evidence --month 2026-10 --spend cost.json --hub hub.json --source "hive-oke snapshot"
hivectl evidence benchmark --from-json src/docs/benchmarks/outcomes-2026-10.json --out-dir src/docs/benchmarks
```

#### Benchmark measures and inputs

`evidence benchmark` folds the schema v1 bundles under `--root` per PR and compares the pull requests Hive's review
swarm touched (**mediated**: at least one verdict or posted review on any head) with those merged without it
(**unmediated**): revert rate and change-failure rate over merges observed ≥ 14 days, median time-to-merge, CI failure
at merged head, the share of mediated merges that carried a `changes_requested` verdict before merging, and — when
`--spend` names a saved `GET /api/cost` response — cost per merged PR. Every rate carries its n and a 95 % Wilson
interval; n < 10 is `not reported`.

`--month YYYY-MM` bounds the merge time (default all), `--now` fixes the
observation time for maturation, `--hub` adds a saved `GET /api/hub/evidence` response as fleet context, `--source`
names the data in the methodology section.

#### Benchmark outputs and re-rendering

It writes `outcomes-YYYY-MM.{md,json}`,
`assets/outcomes-YYYY-MM-{bars,trend}.svg` and the legacy plain-language cards
`assets/outcomes-YYYY-MM-card-<name>-{dark,light}.{svg,png}` under `--out-dir` (the PNG is drawn in-process with an
embedded font), and `--readme FILE` rewrites a legacy document's
`<!-- outcomes:start -->…<!-- outcomes:end -->` block from the same report.

The legacy block carries only the cards
and flat sentences, no intervals: `--readme-min-base N` (default 200) is the smallest base a production-count card
may rest on, separate from the n ≥ 10 report threshold; `--stories FILE` supplies curated caught → fixed → merged
examples and `--red-team FILE` the prompt-injection evaluation counts (see [benchmarks/](benchmarks/README.md) for
both formats). The root README uses a separate renderer:
`node docs/readme/render-charts.mjs`. See [README graphics](../../docs/readme/README.md).

`--from-json FILE` skips the evidence tree and re-renders every output from a saved report, for
redrawing committed assets after a layout change. Local filesystem only; no hive session, no telemetry.
`src/scripts/outcome-benchmark.sh` wraps it (`--rerender` = `--from-json` on the newest committed report); see [benchmarks/](benchmarks/README.md).

### evidence — backfill bundles from GitHub history

Use backfill to reconstruct reporting records from GitHub history, not to manufacture review verdicts. You need GitHub API access through `$GITHUB_TOKEN`, `$GH_TOKEN` or `gh auth token`, plus a writable local output root for a real run. Start with `--dry-run`: it counts without writing. Then inspect the summary before choosing to write or refresh records.

```bash
hivectl evidence backfill --repo ublue-os/bluefin --since 2025-01-01 --dry-run          # counts only, writes nothing
hivectl evidence backfill --repo ublue-os/bluefin --since 2025-01-01 --root ./evidence   # write schema v1 bundles
hivectl evidence backfill --repo kubestellar/console --since 2026-03-01 --until 2026-05-01 --acmm-level 3
hivectl evidence backfill --repo hivecommons/hive --since 2026-06-01 --flag hive_on_hive
hivectl evidence backfill --repo ublue-os/bluefin --since 2025-01-01 --refresh-fields merge.opened_at  # fill a field on old bundles
```

#### Backfill provenance and limits

`evidence backfill` reconstructs evidence bundles from GitHub pull-request history for PRs created in
`[--since, --until)` and writes them under `--root` (default: the hive's `/data/evidence`) at
`<owner>/<repo>/<pr>/<head_sha>.json`. It talks to the GitHub API directly (token from `$GITHUB_TOKEN`,
`$GH_TOKEN` or `gh auth token`; `--github-api` for GHES), not to a hive. Only what history records is written —
author from the hive's own audit log when `--audit-log <audit.jsonl>` is given (a hive worker's PR the log cannot
name a model for gets model `unknown`), else with a documented kind heuristic (`--agent-login` names logins to
count as agents), merged / closed / open
with timestamps, merger, and revert / follow-up links under the live recorder's rules — and every bundle is marked
`backfilled: true`; verdicts, CI, sentinel and shadow fields are left absent, never fabricated. Pre-registration
exclusions are stamped as `backfill.flags` (`--flag placeholder_hive|hive_on_hive|under_min_merged`; `hive_on_hive`
and `under_min_merged` are added automatically), never applied by dropping PRs. Bundles that already exist are
skipped, so re-running is safe; `--skip-mergers` saves one request per merged PR; `--signing-key-file` signs the
output.

#### Refresh an earlier backfill

`--refresh-fields <list>` additionally fills the named fields (`merge.opened_at`, and `author` with `--audit-log`) on bundles an
earlier backfill already wrote, only where absent (`author` is corrected when the audit log disagrees) and only from the list page (no per-PR requests, ~1 call per 100
PRs); nothing else on those bundles changes, bundles that already have the field are not rewritten, and live
(non-backfilled) bundles are never touched. The summary reports `to_refresh` / `refreshed`. Record-only: nothing here reads into or alters merge eligibility. See
[Review evidence bundle, Backfilled bundles](review-evidence.md#backfilled-bundles) and the run plan in
[`research/backfill.md`](research/backfill.md).

#### Record the model of a pull request the hive did not launch

`hivectl evidence record-model <owner/repo#N> --backend <name> --model <id>` tells the hive which model wrote a pull
request opened by a local session, so the model statistics count it. It writes one audit log entry; the pull request
and its commits are not changed. Only the pull request's GitHub author or an owner of the hive can record it, and
running it again corrects it.

```bash
hivectl evidence record-model hivecommons/hive#28260 --backend claude --model claude-opus-5
```

#### Backfill issue reporting

`hivectl evidence backfill-issues --repo <owner/repo> --since <date> [--until <date>] [--root <dir>] [--agent-login <login>] [--dry-run]`
records GitHub issues opened and closed in the range as ISO-week files at
`<root>/<owner>/<repo>/issues/<year>-W<week>.json`. GitHub's issues endpoint also
contains pull requests; these are excluded. The command scans older issues too,
so a close in the range is counted even if the issue opened earlier. Each file
includes zero-count weeks, event times for exact custom summary windows, and
coverage bounds. Re-run it to refresh recent weeks. The files are reporting data
for operators and downstream readers. The dashboard work-balance card reads the
series for weeks before collector coverage and keeps the collector-maintained
rollup authoritative from its first covered Monday. For a collector starting
midweek, set the exclusive `--until` to the following Monday to cover the whole
boundary week; a shorter backfill retains audit fallback there. Neither path
affects merge eligibility.

### observe — read-only metrics

Use these commands to investigate usage and recent decisions without changing the Hive. For a cost jump, start with `tokens`; for who changed something, use `audit`. `trends` accepts a named range or hours, not both.

```bash
hivectl observe tokens -o json
hivectl observe audit
hivectl observe history
hivectl observe timeline
hivectl observe trends --range week        # or --hours 12 (1-720); not both
hivectl observe session-taint -o json      # owner only; read-only session taint labels and would-act ring
```

### skins — validate, pack, inspect and preview skin documents

`hivectl skins` works on [skin documents](skins-format.md) (YAML or JSON). `validate`, `pack`, `schema` and `dev` run entirely on your machine: they need no server, no token and no network, so a skin author or an agent can check a document before it is ever uploaded. Only `rollback` talks to a hive.

```bash
hivectl skins validate skin.yaml                         # coded problems, or "ok"
cat skin.yaml | hivectl skins validate --stdin
hivectl skins pack ./skin-dir -o json                    # canonical JSON + sha256 digest
hivectl skins schema > skin.schema.json                  # JSON Schema for editors and agents
hivectl skins dev skin.yaml --surface hub --ff phone     # local preview on fixture data
hivectl skins rollback --yes                             # owner only: reset the hive's default skin
```

| Command | What it does | Flags |
| --- | --- | --- |
| `skins validate [file]` | Parses one YAML or JSON document and runs the same Go validation the spoke and hub run on save. | `-f, --file <path>`, `--stdin` |
| `skins pack [file\|dir]` | Validates, then prints the canonical JSON bundle and its `sha256:` digest. Given a directory, reads the first of `skin.yaml`, `skin.yml`, `skin.json` in it. | `-f, --file <path\|dir>`, `--stdin` |
| `skins schema` | Prints the JSON Schema for skin documents, the one the Skin Studio loads from `/api/skins/schema`. | — |
| `skins dev [file\|dir]` | Validates, compiles the skin's CSS and serves a preview page on fixture (sample) data. | `-f, --file <path\|dir>`, `--stdin`, `-p, --port` (default `8080`), `--surface`, `--ff`, `--mode`, `--no-open` |
| `skins rollback` | Clears the hive's default skin (`dashboard.skin`) so it is derived from the `dashboard.theme` keys again. | `--yes` (required) |

The document comes from the positional argument, `--file`, or `--stdin`; with none of them the command fails with a usage error (exit 2). YAML is decoded strictly: an unknown field or a second YAML document in the same file is an error.

**Validation results.** In table mode (the default) `validate`, `pack` and `dev` print each problem as its code, message, field and suggested fix, then exit 2. With `-o json` (or `yaml`, `jsonl`) they print `{"ok": false, "error": "...", "problems": [{"code", "field", "message", "fix"}]}` instead and exit 0, so a script or agent reads `ok` rather than the exit code. A valid document prints `ok` (`{"ok": true}` with `-o json`). The codes are the stable `SKIN-*` codes listed in the [format reference](skins-format.md#limits-summary).

**Packing.** In table mode `pack` prints the canonical JSON followed by a `# digest: sha256:...` comment line, which is not part of the JSON. To write a bundle file, use JSON output and take the `canon` field: `hivectl skins pack skin.yaml -o json | jq -r .canon > my-skin.hiveskin.json`. The JSON result also carries `skin` (the parsed canonical document) and `digest`. The digest is computed as described in [Digest](skins-format.md#digest); a document that already carries a mismatched `digest` fails validation with `SKIN-DIGEST-001`.

**Previewing.** `skins dev` listens on port `--port` on all interfaces and prints `http://127.0.0.1:<port>/`. The page shows fixture data only — no hive is contacted.

- `--surface` picks `spoke`, `hub`, `contributor` or `widget`; the default is the first surface in the skin's `metadata.surfaces`, else `spoke`.
- `--ff` picks the form factor: `base` (default), `phone`, `tablet`, `desktop`, `wide` or `tv`.
- `--mode` picks `light` or `dark`; the default is the skin's own mode from its resolved theme.
- `--no-open` stops it printing the preview URL and watch notice at startup. It never opens a browser either way.

When the document is a file (or a directory containing one), `dev` watches that file and re-reads, re-validates and recompiles it after each save, printing `Reloaded skin from <file>`; reload the browser page to see the change. A save that no longer validates prints `reload failed: ...` and the previous version stays on screen. A document read from `--stdin` is not watched. Stop the server with Ctrl+C.

**Rolling back.** `skins rollback --yes` is the recovery for a hive whose selected default skin is broken or unreadable. It needs the owner role (the same as `PUT /api/config/dashboard/skin`), and it fails with exit 2 before contacting the hive when `--yes` is missing. It sets `dashboard.skin` to empty, so the default skin becomes the one derived from `dashboard.theme` (`hive/<theme>`, or `local/overrides` when theme overrides are set). Saved skin documents and the hive-wide, per-person and per-device look-layer selections under `dashboard.skins` are left unchanged; it is not an undo history, and it does not restore an earlier non-default choice. The change is saved to config and audited as `config_dashboard_skin`, and the hive's answer (the new `skin`, `skins` and `onboarding`) is printed.

### login / logout — hold a per-user session from the terminal

```bash
hivectl login                                    # against the default --server
hivectl --server https://hive.example.com login  # against a specific hive
hivectl logout
```

A hive dashboard identifies callers two ways, and they are not
interchangeable: self-hosted hives accept the shared bearer token
(`HIVE_DASHBOARD_TOKEN`), while hub-hosted hives and spokes with an
`authorized_users` allowlist accept only a **per-user session** — the
`hive_session` cookie the GitHub device-flow login mints, resolved on every
request against the live allowlist. `hivectl login` runs that device flow from
the terminal ([#5651](https://github.com/hivecommons/hive/issues/5651)): it
prints a one-time code and `https://github.com/login/device`, waits for you to
approve there, and caches the minted session so every subcommand — and
`hivectl tui` — presents it automatically.

Details worth knowing:

- **The login proves identity only.** It requests no OAuth scope at all, and
  your role (owner or viewer) is re-resolved by the hive on every request —
  caching a session caches who you are, never what you may do.
- **The cache** lives at `$XDG_CONFIG_HOME/hive/sessions.json` (default
  `~/.config/hive/sessions.json`), owner-only (0600), keyed by dashboard URL
  so one operator can hold sessions for several hives. The credential is never
  printed.
- **Precedence:** an explicitly exported `HIVE_DASHBOARD_COOKIE` always wins
  over the cache. The token lane is independent — both credentials are
  presented when both exist, and the hive honours whichever lane its
  deployment implements.
- **A hive runs one device flow at a time.** If another operator's login
  starts while yours is pending, yours is replaced and `hivectl login` says
  so — just run it again.
- **On an allowlist spoke, an unauthorized GitHub account is refused** with
  the server's own explanation naming the account; nothing is cached.
- **Sessions expire** (30 days server-side). When a cached session stops
  working, hivectl says to run `hivectl login` again instead of showing a bare
  401.
- `hivectl logout` ends the session server-side via the existing endpoint and
  removes the cached credential; the cache is cleared even when the hive is
  unreachable.

### ai-login — sign Claude Code in through a browser link, without a terminal

```bash
hivectl ai-login claude -o json            # run the sign-in flow
hivectl ai-login claude --status -o json   # check the current sign-in state
hivectl ai-login status -o json            # state and kind for every AI tool
```

`ai-login status` (`hive.ai_login.status/v1`) lists Claude Code, Codex and
Gemini CLI with a `state` and a `kind` (`subscription`, `api_key` or `none`).
Only presence and kind are read, never a token or key. Codex and Gemini report
`unknown` rather than `signed_out` when nothing is found, since they can keep
a login in an OS keyring. The Codex (`~/.codex/auth.json`) and Gemini
(`~/.gemini/oauth_creds.json`) file layouts are read as documented by those
tools and have not been verified against every release.

Signing Claude Code in normally means running `claude` in a terminal and
typing `/login` there. A contributor who drives their relays from a desktop
app such as [Forager](https://github.com/hivecommons/forager) has no terminal
to type into, so `hivectl ai-login claude`
([#24542](https://github.com/hivecommons/hive/issues/24542)) runs Claude
Code's own sign-in (`claude auth login`) with pipes instead of a TTY and
reports the browser link as JSON lines (schema `hive.ai_login/v1`):

```jsonc
{"schema":"hive.ai_login/v1","event":"open_url","url":"https://claude.ai/oauth/authorize?..."}
{"event":"need_code"}
{"event":"done","ok":true,"account":"user@example.com","expires_at":"2026-12-17T12:00:00Z"}
```

The client opens the `open_url` link in a browser, and when the stream emits
`need_code`, pipes the code the browser shows into the command's stdin. The
code is forwarded to Claude Code and never printed, logged or put on a
command line. The command requires `--output json` (or `jsonl`), runs until
the sign-in completes or is interrupted (the root `--timeout` does not apply
to the browser round-trip), and ends every run with a `done` event —
`ok:false` and a fixed error summary when the flow failed.

`done` can come without a code being sent: `claude auth login` also accepts an
approval on a localhost page, and it can give up by itself. Keep reading the
stream while you wait for the person, and stop asking for the code when `done`
arrives. hivectl starts Claude Code with `BROWSER=true`, so Claude Code opens no
page of its own beside the `open_url` link.

Details worth knowing:

- **Credentials land where the relay launcher stages from.** Claude Code
  writes the login to `~/.claude/.credentials.json` itself; the launcher's
  existing rules hold unchanged — the container receives the access token
  only, never a refresh token, and the host-side re-stage keeps it current.
- **`--status` reads that same file** and reports `signed_in`, `expiring`
  (within 10 minutes of expiry, the launcher's warning window), `expired` or
  `signed_out`, with the account and expiry, without starting a flow. This
  is the file a relay can actually run with; a login held only in a macOS
  Keychain cannot be staged and reads as `signed_out`.
- **`--relay <name>` is informational.** The login is shared by every relay
  on the machine; the flag exists so clients can pass the relay they are
  signing in for without hivectl rejecting it.
- **The flow needs the claude CLI on this machine** (`npm i -g
  @anthropic-ai/claude-code`); `hivectl capabilities` reports whether
  `ai_login.claude` is available.

### owner-action — sign hub actions for your self-hosted hive

```bash
hivectl owner-action keygen --key-file ~/.config/hive/owner-action.key
hivectl owner-action sign --key-file ~/.config/hive/owner-action.key \
  --hive byo-alice--lab --owner alice --kind breaker --arg state=engage
```

A self-hosted hive runs an action queued from **My Hives** on the hub only with
an approval signed by its owner's own key. `keygen` writes a new Ed25519 private
key (mode 0600, never overwriting) and prints the `hub.owner_action_public_key`
block to put in the hive's `hive.yaml`. `sign` prints one line of JSON (`id`,
`kind`, `args`, `approval`) to paste into the My Hives dialog or send to
`POST /api/hub/selfservice/hives/{id}/action`. `--owner` is the GitHub login
that registered the hive; `--kind` is `upgrade`, `switch_channel`, `restart`,
`breaker` or `reset_agent_restarts`; `--ttl` defaults to 10m (at most 15m). Both
commands run locally and contact neither the hub nor the hive. See
[Upgrade, restart or pause a self-hosted hive from the hub](hosted-hub.md#5-upgrade-restart-or-pause-a-self-hosted-hive-from-the-hub).

### tui — live terminal dashboard

```bash
hivectl tui
```

A full-screen, keyboard-driven view of the fleet — agents, the governor,
token/cost spend, recent activity, and active runs — over the same dashboard API the
non-interactive subcommands above use. It is not a second Hive runtime, just
another client of the API: same auth token, same endpoints, same SSE stream
the web dashboard consumes. Requires a real terminal.

This is the v1 delivery of the `hive tui` epic
([#4907](https://github.com/hivecommons/hive/issues/4907)); the design
rationale and the fixed architecture decisions behind it are recorded in
[`src/docs/design/tui.md`](design/tui.md).

#### Launch and endpoint selection

`hivectl tui` does **not** honour the root `--server` / `--token-env` flags the
other `hivectl` commands read: it builds its own client directly from three
environment variables, checked once at startup:

| Variable | Default | Meaning |
|---|---|---|
| `HIVE_DASHBOARD_URL` | `http://localhost:3001` | Dashboard API base URL |
| `HIVE_DASHBOARD_TOKEN` | *(empty)* | Shared dashboard token — the same variable `--token-env` defaults to |
| `HIVE_DASHBOARD_COOKIE` | *(empty)* | Session cookie header, for hives that do not accept the shared token — see [Credentials](#credentials) |

If you already have `HIVE_DASHBOARD_TOKEN` exported for the commands above,
`hivectl tui` picks it up for free — the token variable name is shared on
purpose. The base URL default differs by one detail from `--server`'s
(`http://localhost:3001` vs. `http://127.0.0.1:3001`): both resolve to the
same loopback dashboard, but set `HIVE_DASHBOARD_URL` explicitly if you also
pass `--server` to other commands against a non-default host, since the TUI
will not pick that flag up.

For contributor profile switching without the dashboard panes, use
`hivectl tui --hives`. That mode opens directly to the Hives overlay and does
not build a dashboard API client.

For watching a running contributor instead, use `just contribute-watch` or
`hivectl tui --watch`. This separate, credential-free view mirrors the tmux
session and follows the relay log, with `a` attach, `c` quota actions, `s`
confirmed Stop (as `just contribute-stop`; containers and krun only), and
`q` to leave the contributor running. It reads the existing
relay PID record and never launches work. `--watch` and `--hives` cannot be
combined. See [Watching a running contributor](contributor-relay.md#watching-a-running-contributor).

#### Credentials

The dashboard has two credential lanes and they are **not** interchangeable.
Which one your hive accepts is a property of how it was deployed, not a
preference:

| Your hive | What it accepts | Set |
|---|---|---|
| Self-hosted, `dashboard.auth_token` set, no `authorized_users` | Shared bearer token | `HIVE_DASHBOARD_TOKEN` |
| Spoke with an `authorized_users` allowlist (direct-route) | Per-user session **only** | `hivectl --server URL login`; cached session, or explicit `HIVE_DASHBOARD_COOKIE` |
| Hub-hosted | The hub's per-user session | `hivectl --server URL login`; cached session, or explicit `HIVE_DASHBOARD_COOKIE` |

The shared token grants unscoped owner and carries no per-user identity, which
is exactly why a spoke with an allowlist **disables** it — accepting it would
let any holder act as an owner and defeat the per-hive allowlist. Those hives
identify callers by the `hive_session` cookie the GitHub device-flow login
mints, resolved on every request against the live allowlist.

Terminal attach never appends the shared token to `/terminal` URLs. When a
shared-token hive needs a browser/WebSocket terminal open, the client first
posts to `/api/terminal/handoff` with the normal Authorization header and uses
the returned short-lived single-use `code` in the terminal URL.

`HIVE_DASHBOARD_COOKIE` is a **cookie header value**, not a bare session id —
the same string a browser would send:

```bash
export HIVE_DASHBOARD_COOKIE='hive_session=8f3c…'
hivectl tui
```

Several cookies are joined with `; `, which is what a hub-hosted hive needs
when its per-hive terminal assertion rides alongside the hub session. Taking a
header value rather than a named id is what lets one variable serve every
cookie-based deployment without the TUI having to know which kind of hive it
is talking to.

Normally, use [`hivectl login`](#login--logout--hold-a-per-user-session-from-the-terminal) rather than copying a browser cookie. The TUI loads the cached session for the URL in `HIVE_DASHBOARD_URL`; an explicitly exported `HIVE_DASHBOARD_COOKIE` takes precedence. Remove an obsolete override if a fresh login appears to have no effect.

For example, authenticate once, then launch against the same dashboard:

```bash
hivectl --server https://hive.example.com login
HIVE_DASHBOARD_URL=https://hive.example.com hivectl tui
```

Manual cookie headers remain supported for deployments that need additional cookies. Keep them private. The terminal login is implemented by [#5651](https://github.com/hivecommons/hive/issues/5651).

Both variables may be set at once, and both are sent. That is not redundancy:
a shared-token hive ignores the cookie and an allowlist hive ignores the token,
so setting both is how one exported environment works against every hive you
operate.

**If the credentials are rejected, `hivectl tui` refuses to start** rather than
opening a screen of empty panes. A `401` is a standing answer — no keypress in
the TUI can fix it — so it prints which variables to set and exits, leaving
your scrollback intact. Every other failure still opens normally: a hive that
is merely *down* is one of the main reasons to open the TUI, and the panes fill
themselves when it returns. A `403` also opens: that is a working session whose
role is too narrow for some reads, which the panes already handle individually.

#### The panes

A responsive grid — Agents, Governor, Tokens, Events and Runs — refreshed from two
independent loops with different cadences. At 120×40 and larger it uses the
classic 2×2 layout; on wide-but-short terminals it shows the focused pane and
the next pane side by side; on narrow terminals it gives the focused pane the
whole grid area. Press `z` (or `enter`) to zoom the focused pane, and `z` or
`esc` to restore the grid.

| Pane | Source | Cadence |
|---|---|---|
| **Agents** | `GET /api/agents`, joined with live per-agent state pushed over SSE | reconciliation loop |
| **Governor** | `GET /api/status` (live mode, queue, next evaluation, held lanes), `GET /api/config/governor` (eval interval) | reconciliation loop |
| **Tokens** | `GET /api/tokens` (counts, required) + `GET /api/cost` (estimate, optional) | activity loop, fixed |
| **Events** | `GET /api/audit` (newest-first operator/governor activity) | activity loop, fixed |
| **Runs** | `GET /api/runs` (active run rows); approve/reject verifies `GET /api/runs/{key}` before posting to the plan gate; `GET /api/plans` and draft plans' `GET /api/plan/{epic}` for the plan gates section | activity loop, fixed |

The **reconciliation loop** is what the SSE connection status affects: every
5 seconds while the stream is down or has not proven itself yet, stretching to
every 60 seconds once an event has actually been received on it (the stream
is doing the work at that point; the poll is just a reconciler catching a
roster change the stream does not announce, or a stream that stalled without
dropping the connection).

The **activity loop** — Tokens and Events — polls every 5 seconds
**unconditionally**, whether or not the SSE stream is connected. Nothing on
the stream carries token counts, estimated cost, audit rows, or run rows, so there is
no push event for those panes to wait on; tying them to the reconciliation
timer would make a *healthy* connection the reason they went stale. (This is
what `tui T32` / [#5421](https://github.com/hivecommons/hive/issues/5421)
fixed — earlier builds hung all seven reads off one timer, so a connected
stream paradoxically made the Tokens and Events panes twelve times staler.)

The **Governor** pane's `next eval` row counts down to the governor's next
evaluation from the status payload's `nextKickAt` (`in 4m`). It reads `due now`
for the first minute past that instant and `delayed 13m` after it, as the web
dashboard's Governor section does. The activity loop re-measures it on every
tick, so it keeps moving while a healthy stream only reconciles once a minute.
A hive too old to send `nextKickAt` shows `within 5m`, the configured interval
as an upper bound. The `next` row lists the agents queued for that evaluation
(`nextAgents`), and `held` names the standby lanes the governor is holding,
with the reason (`outreach (out of budget)`).

Both loops fetch once immediately on startup, so the frame fills in before
either interval elapses. A failed fetch never blanks a pane: the previous
successful frame stays on screen until the next successful read replaces it.
One field is the exception — a failed `/api/cost` read *clears* the cached
estimate rather than holding it, because a dollar figure attached to token
counts that have since moved by a fresh `/api/tokens` read is worse than an
honest `—`. Every write action below (pause/resume, model apply, kick,
ACMM apply, returning from a tmux attach) also triggers an immediate full
refresh of both loops, so the frame does not wait out an interval to show the
effect of the operator's own action.

`/api/audit` is the one poll-shaped read that needs owner (read-write) access;
a read-only token gets a 403 there like any other forbidden read, and it
travels the same swallowed-error path as a network failure — the Events pane
simply keeps its last successful snapshot rather than showing an error.

The **Agents** pane shows one row per agent with these columns:

- **STATE**: the state the web dashboard's agent card shows. It is one of
  `working`, `waiting on CI`, `idle`, `starting`, `paused`, `disabled`,
  `on demand`, `no cadence` (the current governor mode does not schedule the
  agent), `blocked`, `needs login`, `bridge broken`, `out of quota`, `down`,
  `stopped` (stopped by an operator), or a sandboxed run's failure (`no node`,
  `setup failed`, `run timed out`, `run failed`, `run overdue`,
  `node unhealthy`). The glyph beside the name groups these states: `●`
  working or waiting on CI; `○` idle, on demand or no cadence; `◐` starting;
  `Ⅱ` paused or disabled; and `×` anything you have to fix, including an agent
  that recorded an error. After a pause or resume from the TUI, the row reads
  `paused` or `resumed` until the next live state arrives.
- **MODEL** and **BACKEND**: the agent's configured model and backend.
- **LAST** and **NEXT**: when the agent was last kicked, and when the governor
  will next kick it.

Under the table, the selected agent's detail line says why it is in that
state, for example `blocked: …`, `paused: …` or `no cadence in surge`.
Otherwise it names the issue or pull request the agent is working on. Live
states arrive on the SSE stream. Until the stream delivers one, a row shows
only the configured enabled bit, with `—` in STATE.

#### Keybindings

| Key | Action | Scope |
|---|---|---|
| `tab` / `shift+tab` | Cycle pane focus forward / backward | global |
| `z` / `enter` | Zoom the focused pane; `z` or `esc` restores the grid | global |
| `j` / `k`, `↓` / `↑` | Move the row selection | Agents, Events, Runs panes |
| `p` | Pause or resume the selected agent (opens a y/n confirm) | Agents pane |
| `m` | Open the model picker for the selected agent | Agents pane |
| `K` | Kick the selected agent now | Agents pane |
| `i` | Open the read-only detail view of the selected agent: live output and recent kicks | Agents pane |
| `c` | Open the agent controls — restart, reset restarts, reasoning effort, backend switch, pin/unpin | Agents pane |
| `r` | Focus the Runs pane | global |
| `A` | Open the ACMM level overlay | global |
| `a` | Attach to the selected agent's tmux session, or approve the selected run checkpoint or plan gate | Agents / Runs panes |
| `x` | Reject the selected run checkpoint | Runs pane |
| `H` | Open the Hives overlay — your contributor profiles, with `enter` to switch | global |
| `C` | Open the read-only Contributors roster (`r` refresh, `esc` close) | global |
| `S` | List the hive's Inception sessions and attach to one | global |
| `F` | Open the fleet controls overlay — circuit breaker, Drain mode, governor boost | global |
| `D` | Open the approvals desk — list pending approvals and approve or deny them | global |
| `Q` | Open the read-only review queue | global |
| `?` | Toggle the help overlay (lists this table; dismisses on any key) | global |
| `q` / `ctrl+c` | Quit | global |

Case is meaningful and deliberate: `K` (kick), `A` (ACMM), `H` (hives), `F`
(fleet controls) and `D` (approvals) are the actions with the widest blast
radius bound to a bare key, so each sits on the shifted member of a pair whose
lowercase twin (`k` navigate, `a` attach, `h`, `f` and `d` unbound) is pressed
constantly during normal use — a missed shift never fires the bigger action by
accident. Actions apply to the selection in the **focused** pane only; pressing
`p`/`m`/`K`/`i`/`c` while a pane other than Agents is focused, or `a`/`x` while they do
not apply to the focused pane, is a no-op, never a guess at "the current
agent". `A`, `C`, `H`, `S`, `F`, `D` and `Q` are the exceptions and are global: an ACMM
level, the contributors, the Inception sessions, the fleet controls, the approval inbox
and the review queue are properties of the whole hive, and the hives list is not a property of this hive
at all.

**Every overlay below is modal**: while one is open it consumes *every* key,
including `q`, `tab`, and the other action letters — closing or resolving the
overlay is the only way those reach the frame underneath again. The ACMM
overlay is the one exception to "letters are bindings": once its typed
confirmation is open, ordinary letters (including `p`, `a`, `A`, `K`) are
literal text being typed into the confirmation phrase, not actions.

#### Contributors

`C` opens a read-only overlay listing the hive's contributors from
`GET /api/contributors`: id, GitHub login, connection status (`connected` for a
live relay connection, `online` for a recent heartbeat, otherwise `offline`),
trust tier, session count and current task. Rows are keyed by contributor id,
so two registrations under the same login stay two rows. `j`/`k` move the
selection, `r` refreshes, and the roster also refreshes on the activity poll
while the overlay is open. A failed read says so; it is never shown as an
empty roster, and a failed refresh keeps the last good rows with a notice.

#### Header health

After `hive:`, `governor:` and `ws:`, the header shows `alerts:` (the system
alerts from `GET /api/status`, with the count, worst severity and the most
severe message) and `version:` (the running release or commit from
`GET /api/version`, with `upgrade available` only when the server reports
it). When either read fails or has not happened yet the field reads
`unknown`, never `none`. Fields that do not fit the terminal width are shortened or
dropped whole, after the original three fields, so the header never wraps.

#### Runs

`r` focuses the Runs pane. The pane lists active staged runs from `GET /api/runs`
with the run key, current stage, what it is waiting on, and the age of the wait
or stage. `a` on a run whose `waiting_on` value is `human` approves the selected
checkpoint; `x` rejects it. Before either write the TUI checks `/api/role`,
refetches the selected row via `GET /api/runs/{key}`, and then posts to the
plan approve/reject route named by `plan_epic_id`. Non-human waits are no-ops
with a footer explanation, and a 403 reads `owner access required`.

Below the runs, a **PLAN GATES** section lists the plan gates waiting on the
owner, read from `GET /api/plans` (and `GET /api/plan/{epic}` for draft plans).
A `design` row is a plan whose design is `requested` or `needs_human`; a
`child` row is an open `human_required` task in a draft plan. Each row names
the plan, and a child row also names the child. `a` on a gate row opens a
confirmation (`y` confirm, `n` / `esc` cancel) that shows the gate kind, the
target plan and, for a child gate, the child. On `y` the TUI checks
`/api/role`, re-reads `GET /api/plan/{epic}`, and sends only the selected
gate's action: `POST /api/plan/{epic}/design/approve` for a design gate, or
`POST /api/plan/{epic}/child/{child}` with
`{"action":"retag","execution":"agent_suitable"}` for a child gate, which hands
the task to the agent fleet as the web dashboard's plan review does. If the
gate changed since it was listed, nothing is sent. Either way, the footer shows
the server's result (a 403 reads `owner access required`) and the panes
refresh; a gate leaves the list only when the next read says it is no longer
pending. `x` on a gate row does nothing: there is no reject route for these
gates.

#### Pause / resume

`p` on a selected agent opens a confirm dialog (`y` confirm, `n` / `esc`
cancel) rather than acting immediately. While the request is in flight the
dialog shows "Working…" and swallows further input; on failure it shows the
error in place and offers retry (`y`) or cancel. A 403 renders as `Pause
failed: owner access required` (or `Resume failed: …`) rather than the raw
HTTP error, since a forbidden pause/resume always means the same thing:
the token is not the hive owner's.

#### Model apply

`m` opens a picker for the selected agent's backend, fetching its model
catalogue asynchronously. The catalogue can carry two independent
qualifications, both shown as a note in the overlay when present:

- **Fallback** — endpoint discovery found nothing and the server substituted
  its static alias list; these ids are unverified guesses, not a confirmed
  catalogue.
- **Partial** — some of the backend's endpoints answered and others did not;
  a model's *absence* from the list proves nothing, since it may be served
  only by the endpoint that failed to answer.

`enter` applies the highlighted model. **Applying restarts the agent's
session** — the overlay states this before every apply — so the picker is not
a preview; choosing a model takes effect and interrupts in-flight work.
Applying is refused while a previous apply is still pending, so repeated
`enter` presses cannot queue a second restart. A 403 here renders as `Model
change failed: owner access required`.

#### Agent controls

`c` opens the controls the web dashboard's agent card offers beyond pause,
model and kick, for the selected agent, over the same owner-only endpoints:

| Row | Write | Effect |
|---|---|---|
| Restart | `POST /api/restart/{agent}` | Kills the session; the supervisor starts a fresh one. A kick still being delivered is cancelled, not replayed. |
| Reset restarts | `POST /api/reset-restarts/{agent}` | Zeroes the restart count the crash-loop breaker escalates on. |
| Reasoning effort | `POST /api/effort/{agent}/{effort}` | Saves the level (`default` clears it) and restarts the session. |
| Backend | `POST /api/switch/{agent}/{backend}` | Saves the backend and restarts the session; an agent that is not running picks it up when it starts. |
| Backend pin / Model pin | `POST /api/pin/{agent}/{cli,model}` or `/api/unpin/…` | Pins the current value, or releases the pin, so the governor stops (or resumes) changing it. |

The overlay reads the agent's current backend, model, effort, pins and restart
count from `GET /api/status`. The effort levels and backend choices are the
web card's: one level list per backend for `claude`, `codex` and `agy`, per
model from `GET /api/config/backends` for `omp`, `copilot` and `litellm`, and
the known backends plus every gateway `GET /api/config/governor/gateways`
lists. A backend with no effort control shows none, and a pin row offers pin or
unpin from the state the hive last reported, never a guess.

`enter` on effort or backend opens the choice list; on any other row, and on a
chosen value, it opens a y/n question naming the agent and the change. Nothing
is sent until `y`; `n` or `esc` sends nothing. The overlay stays bound to the
agent it was opened for, so a roster refresh that moves the Agents pane's
selection cannot retarget the write. A refused or failed write shows the
server's answer in the overlay (`… failed: owner access required` for a 403).
After a write the overlay re-reads the agent, and a successful write also
refreshes the Agents pane and puts the receipt in the footer. `r` re-reads the
agent and `esc` closes the overlay.

#### Agent detail

`i` on a selected agent opens a read-only view of it: the agent's live terminal
output (`GET /api/pane/{agent}`) and its recent kick outcomes
(`GET /api/kick-outcomes?agent=`). A read that is denied or unavailable says so
instead of showing an empty view.

| Key | Effect |
|---|---|
| `j` / `k`, `↓` / `↑` | Move the Agents pane selection and show the agent now under it |
| `r` | Re-read the output and kicks |
| `esc` / `i` | Close the view, back on the same row |

Every read is tied to the agent it was issued for, so output from one agent is
never shown under another's name after the selection moves. To act on the
agent, close the view and use `p`, `m`, `K` or `c`.

#### Kick

`K` queues an immediate run for the selected agent and reports the outcome in
the footer rather than the pane: `kick queued for <agent>` on success, or
`kick already in flight for <agent> (request deduplicated)` if one was already
queued. A 403 renders as `Kick failed: owner access required`. Only one local
kick request is in flight at a time; `K` is a no-op while the previous one is
still pending.

#### ACMM apply

`A` opens the ACMM level overlay from anywhere — the level is a property of
the whole hive, not the focused pane's selection. It fetches the pack list
(the level definitions the server has configured) asynchronously; a 403 here
renders as `ACMM packs unavailable: owner access required`.

Selecting a level and pressing `enter` does **not** apply it directly — it
begins a **typed confirmation**: the overlay asks for the exact phrase
`APPLY L<n>`, and only an exact match arms the apply on the next `enter`.
Anything else typed is a no-op; `esc` during confirmation backs out to the
list rather than closing the overlay outright, so a mistyped phrase costs one
key. Selecting the level already in force skips confirmation entirely and
shows a "nothing to apply" message instead, since there is no write to
protect against.

On success the overlay **stays open**, now showing the reconciliation
receipt, until the operator dismisses it with `enter` or `esc` — it does not
flash past into a footer line, and a second `enter` cannot re-apply. On a
partial failure (the level persisted server-side but the fleet has not yet
reconciled to it — a 500 after the write took effect), the overlay still
shows an apply error, but the app also triggers an immediate refresh anyway,
because the panes underneath may already describe a hive that has moved.

#### Fleet controls

`F` opens the fleet controls overlay from anywhere. It reads the three
fleet-wide controls the web dashboard offers and shows each one as the hive
reports it:

| Row | Read | Actions |
|---|---|---|
| Circuit breaker | `GET /api/breaker` | engage (`POST /api/breaker/engage`), release (`POST /api/breaker/release`) |
| Drain mode | `GET /api/producers/hold` | enable or disable (`POST /api/producers/hold` with `action` `hold` or `release`) |
| Governor boost | `GET /api/governor/boost` | set (`POST /api/governor/boost`), clear (`DELETE /api/governor/boost`) |

`j` / `k` select a row, and the footer names the one action the row's
current state allows: release an engaged breaker, engage a released one, and so
on. A row whose state could not be read — for example `unavailable: owner
access required`, because the Drain mode and boost reads are owner-only —
offers no action. `enter` opens a y/n confirmation that states the effect; `y`
sends that single request, and `n` or `esc` sends nothing. While the request is
in flight the overlay ignores every key. Afterwards it re-reads all three
controls, so the rows show what the server now reports, and the footer shows
the receipt, for example `Circuit breaker engaged`. A refused or failed request
is shown as a failure in the overlay, such as `Engage the circuit breaker
failed: owner access required`, with no receipt.

Drain mode is enabled without a deadline, so it lasts until it is disabled.
The boost is set with the server defaults: 24 hours, every scanner-role agent.
Use the web dashboard for a custom Drain deadline or boost duration. `esc`
closes the overlay.

#### Approvals desk

`D` opens the approvals desk from anywhere. It lists the requests waiting in
the hive's approval inbox (`GET /api/approvals`), one per entry: the agent, the
tool and the repository or issue it targets, with the request's title, then
when it was queued, when it expires, the operator rule that would resolve it
and the policy's rationale. A request queued while the hive was at ACMM L6 or
above is marked `POLICY BUG`, as on the web dashboard.

| Key | Action |
|---|---|
| `j` / `k` | Move the cursor |
| `space` | Select or unselect the request under the cursor |
| `*` | Select every request, or clear the selection when all are selected |
| `a` / `x` | Approve / deny the selection, or the request under the cursor when nothing is selected |
| `r` | Re-read the list |
| `esc` | Close the desk |

`a` and `x` open a y/n confirmation that states the decision, its effect and
the requests it applies to; `y` sends it and `n` or `esc` sends nothing. One
request is resolved with `POST /api/approvals/resolve` and a selected group with
one `POST /api/approvals/bulk` of at most 200 requests. While the request is in
flight the desk ignores every key. Afterwards it re-reads the list and reports
only what the server confirmed: `Approved 3 requests` when every request was
resolved, otherwise a failure naming each request that was not, for example one
another operator resolved first (`a3: already resolved`). A refused request is
shown as a failure with no receipt.

The list and both resolutions are owner-only. A non-owner sees `unavailable:
owner access required` and is offered no decision. A hive without the approval
desk configured says so. To attach a rationale to a decision, use the web
dashboard.

#### Review queue

`Q` opens the **review queue** from anywhere. It lists `GET /api/review/queue`
in the server's order, each item with its reference, the action it needs and
why. It is read-only: resolving an item stays in the web dashboard and the
approvals desk. An empty queue and one that could not be read are shown
differently.

| Key | Effect |
|---|---|
| `j` / `k`, `↓` / `↑` | Move the cursor |
| `r` | Re-read the queue |
| `esc` | Close the overlay |

The cursor follows the item across re-reads, because the queue is re-ranked
between reads. When the item has left the queue the cursor goes back to the top.

#### Attach: local tmux, or the dashboard's terminal proxy

`a` on a selected agent attaches to that agent's tmux session. Where the
session actually is decides how ([#5644](https://github.com/hivecommons/hive/issues/5644)):

- **Local fast path.** When `HIVE_DASHBOARD_URL` is loopback (or unset) and a
  local `tmux has-session -t hive-<agent>` succeeds, the terminal is handed to
  `tmux attach` directly — the original, zero-network behavior.
- **Remote attach.** When the dashboard is not loopback, or the local session
  does not exist — the recommended Podman install, where the sessions live
  inside the container under other UIDs — the TUI dials the dashboard's own
  `/terminal` websocket instead: the same authenticated reverse proxy the web
  dashboard's "▶ terminal" links use, in front of the container's ttyd.
  Nothing new is exposed for this; ttyd's port stays loopback-only inside the
  container, and the attach carries the same credentials as every other TUI
  request (`HIVE_DASHBOARD_TOKEN` and/or `HIVE_DASHBOARD_COOKIE` — see
  [Credentials](#credentials)), plus ttyd's own basic-auth credential derived
  the way the container derives it (`hive:<token>`, overridable with
  `HIVE_TTYD_CREDENTIAL` if the deployment overrode it too).

The fallback is never silent: a remote attach prints one line before the
session's first byte saying which hive it went through and which session it
attached to, so there is no ambiguity about what you are typing into. That
line never contains the token.

Both paths preflight before suspending the TUI, so a missing `tmux` binary, a
session that does not exist anywhere, an unreachable dashboard, or a refused
authorization surfaces as a footer message (`Attach failed: …`) instead of a
redraw flicker — a 403 reads `owner access required` like the other actions,
a 401 names both credential variables. Inside a remote session every
keystroke, `ctrl+c` included, belongs to the agent's terminal; you leave with
tmux's own detach (`prefix + d`, i.e. `Ctrl-b d` by default). Returning from
the session (however it ends, on either path) restores the TUI and
immediately refreshes the fleet, since the agent's state may have moved while
attached. If the connection drops mid-session rather than closing cleanly,
the footer says so — your last keystrokes may not have arrived.

#### Inception sessions: list and attach

`S` opens the **Inception sessions** overlay from anywhere. It lists the
sessions `GET /api/sessions` returns — only the ones you may see: your own,
shared ones, or all of them for an owner — with each row's name, **id**,
status, vendor, creator, how many terminals are attached and who holds the
keyboard. It discovers and attaches only; starting, renaming, closing or
publishing a session stays in the web dashboard.

| Key | Effect |
|---|---|
| `j` / `k`, `↓` / `↑` | Move the cursor |
| `enter` | Attach to the selected running session |
| `r` | Re-read the list |
| `esc` | Close the overlay |

The attach is addressed by the session's **id**, never its name: names are
free text and two sessions can share one. The cursor follows the id across
re-reads, the handoff code the TUI mints is bound to that id, and the
websocket opens `hive-sess-<id>` through the dashboard's `/terminal` proxy —
the same remote-terminal path, credentials and suspend/resume as a remote `a`
attach above, and the same one-line banner naming the session before its
first byte. Sessions are always attached through the dashboard, never a local
`tmux`, because they run inside the hive. Only the keyboard holder's terminal
is writable; anyone else attaches read-only, as in the web dashboard.

The overlay keeps these outcomes apart:

- **Sessions off** — `Inception sessions are not enabled on this hive.`
- **Empty** — `No Inception sessions are visible to you on this hive.`
- **Denied** — a 401 names `HIVE_DASHBOARD_TOKEN` and `HIVE_DASHBOARD_COOKIE`;
  a 403 reads `access denied for this credential`.
- **Gone before attach** — a session removed (404) or stopped (409) between
  the list and `enter` says so by name and id, and the list is re-read.

Detaching (`prefix + d`) returns to the overlay, which re-reads the list; the
fleet panes refresh as after any attach.

#### Hives: switching the hive you contribute to

`H` opens the **Hives** overlay from anywhere. It is the one view in the TUI
that is not a dashboard client: it lists the hives *this machine* can lend a
CLI to — the named profiles in `~/.config/hive/profiles.yml` — rather than
anything the hive on screen knows about, which is why it is global rather than
addressed at a pane. The rows are the ones
[`hivectl hives list`](#hives--named-profiles-for-the-hives-you-contribute-to)
prints, in the same order (active first, marked `*`), because the overlay calls
the same `pkg/hivectl` functions the CLI does — there is no second
implementation of the profiles file here.

| Key | Effect |
|---|---|
| `j` / `k`, `↓` / `↑` | Move the cursor |
| `enter` | Make the selected hive active — the same effect as `hivectl hives use` |
| `[` / `]` | Move the selected hive up or down in The Commons rank |
| `s` | Cycle the relay routing strategy: `ranked` → `spread` → `neediest` |
| `e` | Enable/disable new work for the selected hive, retaining its credentials |
| `a` | Add a hive: a two-field form (name, hub URL), then the registration POST |
| `d` | Remove the selected hive or relay — asks you to type its name |
| `r` | Rename the selected hive |
| `n` | Add a named relay to the selected hive |
| `m` | Edit a stopped relay's backend, model and reasoning effort |
| `o` | Start or stop the selected relay |
| `w` | Open the selected relay's watch view |
| `esc` | Close the overlay, or back out of an open form |

Named relays appear beneath their hive and reuse its registration and
repository selection. `n` asks for a name, a locally checked backend, a model
(optional for `bob`, which picks its own) and optional effort. Stop a running
relay before editing or removing it. Starts run in the background and write
`relay-launch.log` to the relay's instance directory. See [Several relays on one Hive](contributor-relay.md#several-relays-on-one-hive).

The **REACHABLE** column is the same probe `hivectl hives list --check` runs,
issued per distinct hub once the list is on screen. Nothing waits on it: the
rows render first and each hub's answer replaces `checking…` with `yes` or `no`
as it lands, so one dead hive costs the others nothing and cannot hold up the
overlay.

Opening the overlay migrates a legacy positional `contributor.env` exactly as
the first `hivectl hives` command would, and leaves that file byte-identical
until something actually changes. Every mutation then writes `profiles.yml`
first and regenerates `contributor.env` from it, so the relay keeps reading the
variables it always has, plus `HIVE_COMMONS_STRATEGY`. **`enter`, `[`/`]` and
`s` can move a running relay without a restart** — like the CLI, they rewrite
the projection and then signal the relay recorded in `contributor-relay.pid`
(or its docker/podman container) to reload it. Work already in flight stays with
the hub that assigned it; the next solicitation uses the new rank/strategy. If
no relay is running, the next relay start uses the saved Commons settings.

Two safety properties carry over from the CLI, unchanged:

- **Removal is gated on typing the hive's name**, because it discards a
  registration token the hub cannot reprint. Anything else typed is a no-op.
- **Registration tokens are never rendered.** The overlay's row type has no
  field for one; what reaches the frame is the name, hub, contributor id,
  session label and probe result.

Like every other overlay it is modal — and more strictly, because its add and
rename screens are **text fields**: while one is composing, ordinary letters
(including `q`, `p`, `a` and `K`) are characters being typed, not bindings.

#### Connection status and the poll fallback

The header's `ws:` field is `connected` only once an event has actually been
**received** on the SSE stream — not merely dialled, since a successful
subscribe hands back its channels before the request is even confirmed.
Everything else — before the first event, during a reconnect's backoff, and
right after a drop — reads `not connected`, because all three mean the same
thing to an operator: the numbers on screen are coming from the fallback poll,
not the stream. `hive:` (identity) and `governor:` (mode) never blank on a
drop; only `ws:` changes, so a flapping connection does not make the header
look like the hive itself went away.

On a drop, reconnection backs off starting at 1 second and doubling to a
30-second cap, and the reconciliation loop's cadence drops back from 60s to 5s
immediately along with an out-of-cycle fetch, so the fallback's first data
does not wait out a whole interval. The activity loop (Tokens, Events) is
unaffected by any of this — see [The panes](#the-panes) above.

#### Terminal size, help, resize, and quit

The grid needs at least **60×20** to stay readable; below that the frame is
replaced by a single centred `terminal too small (need at least 60x20)`
message rather than shrinking the panes into unreadable slivers. Resizing is
automatic — the layout re-derives itself from the terminal size on every
render, with no keybinding involved. `?` toggles a help overlay listing every
binding above; it dismisses on any keypress. Colors are chosen for contrast
against both light and dark terminal backgrounds, so the focused-pane border
and header stay legible either way. `q` or `ctrl+c` quits **from the top level
only** — while any overlay is open, `q` is swallowed like every other key, so
an operator dismisses the overlay first (see the modal rule above).

#### v1 boundaries

- **Login happens before launch, not inside a pane.** Run `hivectl login`
  against the target URL; the TUI uses its cached session unless
  `HIVE_DASHBOARD_COOKIE` is explicitly set. Shared-token deployments still
  need `HIVE_DASHBOARD_TOKEN`. See [Credentials](#credentials) and
  [#5651](https://github.com/hivecommons/hive/issues/5651).
- **No terminal emulation in-frame.** Remote attach
  ([#5644](https://github.com/hivecommons/hive/issues/5644)) suspends the TUI
  and streams the ttyd websocket through your own terminal, exactly as the
  local path suspends into `tmux attach`; the session is not re-rendered
  inside a pane.
- **Feature parity with the web dashboard's operator loop, not visual
  parity.** The TUI does not attempt to look like the web dashboard.

#### Seeing it run

Everything above is recorded as a VHS tape at
[`src/docs/design/tui.tape`](design/tui.tape) — launch, the four populated
panes, focus and navigation, the help overlay, and each write action in its
safe state. Render it with [VHS](https://github.com/charmbracelet/vhs)
(`brew install vhs`) and a Go toolchain; it needs no Docker, no network and no
cluster:

```bash
cd src
go build -o bin/hivectl ./cmd/hivectl
go run ./pkg/tui/testdata/demohive &     # loopback fixture; kill %1 to stop
vhs docs/design/tui.tape                 # writes docs/design/_out/tui.gif
```

The tape records against `src/pkg/tui/testdata/demohive`, a single-file,
stdlib-only, loopback-only fixture that serves fixed literals for the routes
the TUI reads — so the recording never captures a real hive's identity, agent
names or spend, and renders identically every time. The GIF is a build product
and is gitignored; the tape is the committed source of truth.

The tape deliberately does **not** complete a model apply or an ACMM apply (it
drives each to its confirmation and cancels), and omits local tmux attach and
SSE degradation, both of which need state the fixture cannot produce
deterministically. Each omission is explained in a comment in the tape itself.

Track any further work under the `hive tui` epic
([#4907](https://github.com/hivecommons/hive/issues/4907)).

### enroll — spoke-based lite repo enrollment

```bash
hivectl enroll OWNER/REPO
hivectl enroll OWNER/REPO --acmm-level 1
hivectl enroll OWNER/REPO --installation-id 123456
```

`enroll` verifies local `gh` authentication and repository access, then asks the
hub to place the repo on a spoke. Existing owned spokes receive the repo through
the heartbeat project-config callback; otherwise the hub provisions a hosted
lite spoke. Lite mode is advisory-only and capped at ACMM L2. It writes no
repository PAT or long-lived secret.

### contribute — registration token recovery and operator controls

`hivectl contribute login [profile]` rotates and saves a registration token using
GitHub identity proof; omitting the profile uses the active saved hive. Operator
commands `hivectl contribute tokens list`, `tokens revoke <contributor>`, and
`tokens revoke --all --yes` inspect ages and invalidate credentials without changing
trust tiers. See [token expiry and incident response](contributor-token-policy.md)
for policy settings, API equivalents, migration and relay restart instructions.

#### GitHub sign-in without the gh CLI

The contributor commands take your GitHub identity and token from the `gh` CLI. A client that runs GitHub's browser sign-in itself, such as a desktop app, can hand the result to hivectl instead, so the machine does not need `gh`:

```bash
printf '%s' "$TOKEN" | hivectl contribute github-sign-in --stdin -o json
hivectl contribute github-sign-out
```

`github-sign-in` reads one GitHub user access token from stdin (on a terminal it prompts with echo off, with or without `--stdin`). The token needs the scopes `gh auth login` asks for: `repo` and `read:org`. hivectl checks it with `GET https://api.github.com/user` and saves it only when GitHub accepts it with those scopes; a refused token exits with code 3 and leaves any earlier sign-in in place. It never takes the token as an argument or flag value, and never prints it:

```json
{ "ok": true, "login": "octocat", "scopes": ["read:org", "repo"], "expires_at": null }
```

The sign-in is stored owner-only (0600 files in a 0700 directory) in the contributor config directory (`~/.config/hive`, or `HIVE_CONTRIBUTOR_CONFIG_DIR`):

| File | Used by |
| --- | --- |
| `gh/hosts.yml` | `just contribute-hive` mounts a read-only copy as the container's `~/.config/gh` instead of the host's, so `gh` in the container uses this sign-in. |
| `gh-auth.env` | `GH_TOKEN` for the relay launchers, the same file `just contribute-setup` writes from `gh`. |

While a sign-in is stored, `hives add`, `hives reissue`, `contribute login` and the TUI use it instead of `gh`. `hives add` asks GitHub who you are each time, so an expired or revoked token stops it with a `GitHub login hold` error that names both fixes: sign in again, or run `github-sign-out` to go back to `gh`.

`github-sign-out` deletes `gh/hosts.yml`. If `gh-auth.env` still holds the stored sign-in, sign-out restores the previous launcher credentials when available; otherwise it removes the file. Sign-out leaves a newer `gh-auth.env` written by `just contribute-setup` alone. If no launcher credentials remain, run `just contribute-setup <cli>` or sign in again before launching a relay.

`just contribute-hive-instance <profile>` copies `gh-auth.env` and any stored `gh/hosts.yml` into that profile's private instance directory. Signing out changes the main config only: a running relay keeps its credentials, and the next successful instance launch refreshes its copy and removes the old `gh/hosts.yml` if no sign-in is stored. To invalidate the token itself, revoke it on GitHub.

### hives — named profiles for the hives you contribute to

`hives` manages your local contributor profiles: one saved identity and credential per Hive. It does not use a dashboard API client, so `--server` and `--token-env` do not select a profile. Discovery and registration can still contact a hub.

#### First use: inspect, choose and check

On a new contributor machine, complete `just contribute-setup <backend>` first. `hives add` performs only registration; it does not replace GitHub login or the backend CLI preflight. On a machine without `gh`, store a GitHub sign-in with [`hivectl contribute github-sign-in`](#github-sign-in-without-the-gh-cli) before `hives add`.

```bash
hivectl hives list
hivectl hives list --check -o json
hivectl hives use acme
hivectl hives repos acme
```

Use the exact saved name from `list` in place of `acme`. The active Hive is marked `*`. With `-o json`, each Hive row carries `relays`: the hive's named relays as `{name, backend, model, effort}`, empty when it has none; the table lists them below the rows. Each row also carries the profile's own saved `backend`, `model` and `effort` (set with `hives add --backend`, `--model` and `--effort`): what the profile's own relay launches with. A key is left out when the profile saves no value for it. Clients detect these keys through the `hives.list_model` feature of `hivectl capabilities` (#26539). `use` saves the choice and signals a managed running relay; the current task keeps its original Hive and lease, and the next solicitation uses the new choice. If no managed relay is found, the change applies on next start. A saved change or reload signal is not remote acknowledgement.

| Your task | Next step |
| --- | --- |
| Add one Hive | `hivectl hives add acme --hub URL`; for an identity already registered elsewhere, use the [recovery tasks](#contributor-tasks-and-recovery). |
| Run two Hives concurrently with different models (v6) | [Isolated relay setup and controls](contributor-relay.md#concurrent-isolated-relays); launch an instance for each hive profile. |
| Run several models on one Hive (v6) | Add named relays to one profile with `hivectl hives add acme --relay NAME --backend BACKEND --model MODEL` (without `--model` for `bob`, which picks its own). Launch each by its relay name; no new registration. |
| Pause new work without losing credentials | `hivectl hives disable acme`; later `enable acme`. Selecting a disabled profile does not re-enable it. |
| Limit repositories | [Editing repository selections](#editing-repository-selections); saved consent is not proof of runtime enforcement on old relays. |
| Review changes visually | `hivectl tui --hives` or `hivectl hives web`; stage changes, review the diff, then Apply. |
| Inspect without writes or discovery | [Contribution tree](#inspecting-the-contribution-tree-read-only). |
| Track or enroll a hub's advertised Hives | [Tracking hubs](#tracking-hubs), then the [adoption/refresh reference](#hub-adoption-and-refresh-reference). |
| Understand files, projections or adapter APIs | [Storage and adapter reference](#contributor-storage-and-adapter-reference). |

#### Contributor command reference

The commands below are independent examples, not a script to run from top to bottom. In particular, reissue rotates a credential and remove discards one.

```bash
hivectl hives list                                            # active hive marked *
hivectl hives list --check -o json                            # also probe each hub
hivectl hives add acme --hub wss://acme.hive.hivecommons.dev/contribute
hivectl hives reissue acme                                    # rotate a contributor token
hivectl hives reissue acme --hub wss://acme.hive.hivecommons.dev/contribute
hivectl hives use acme
hivectl hives instance acme                                  # v6: refresh isolated config, do not launch
just contribute-check claude                                 # preflight the backend if not already configured
hivectl hives add acme --relay acme-opus --backend claude --model claude-opus-4-6 --effort high --quota-reserve 10
hivectl hives instance acme-opus                              # optional: project the named relay without launching
just contribute-hive-instance acme-opus                      # project and launch the named relay
just contribute-watch acme-opus
just contribute-stop acme-opus
hivectl hives remove acme-opus                                # stopped relay only; keep the hive profile
hivectl hives export acme --out acme.hive-profile
hivectl hives import acme.hive-profile --name acme-laptop
hivectl hives session acme --label review
hivectl hives move acme up                                    # rank order
hivectl hives strategy shares                                 # ranked|spread|neediest|shares
hivectl hives disable acme                                    # pause new work, keep credentials
hivectl hives enable acme                                     # resume without registering again
hivectl hives web                                             # loopback web UI for The Commons
hivectl hives activity                                        # local completed-task history
hivectl hives activity --clear                                # forget it; profiles untouched
hivectl hives set acme --audit-level commands                 # off|lifecycle|commands|reasoning
hivectl hives set acme --shares 3                             # weight under the shares strategy
hivectl hives relay edit acme-opus --model claude-opus-4-6 --effort high
hivectl hives audit --task 1234                               # local audit story for one task
hivectl hives audit --clear --level reasoning                 # drop stored reasons, keep rows
hivectl hives stats acme                                      # your tasks, PRs, tier and rank on the hive
hivectl hives stats acme -o json                              # the hive.contributor.stats/v1 object
hivectl hives optout acme                                     # keep your name off the hive's public leaderboard
hivectl hives optout acme --opt-in                            # appear on the leaderboard again
hivectl hives waiting [acme] [-o json]                        # questions and reviews waiting on you, per hive
hivectl hives rename acme acme-prod
hivectl hives remove acme                                     # confirm, or --yes
hivectl hives hub add commons --url https://hub.example.org   # track a hub
hivectl hives hub show commons                                # advertised Hives, onboarded or not
hivectl hives hub adopt commons --follow current --yes         # review and enroll its Hives
hivectl hives hub follow commons --mode current-and-future-repos # future enrollment policy only
hivectl hives hub refresh commons --yes                        # refresh additions/removals
hivectl hives hub remove commons                              # keep enrolled Hive profiles
```

`hivectl hives instance <name>` is a v6 local projection command, not a relay
launcher. It accepts either a hive profile name or a named relay and prints the
directory it creates or refreshes under `~/.config/hive/instances/<name>`.
Profile and relay names share one case-insensitive namespace; directory names
are lowercased. A named relay uses its hive's credentials and repository
selection, with the relay's own backend, model, effort and session name.
Instances also inherit the base LiteLLM endpoint and optional
`claude-config.json` saved by setup. A `HIVE_LITELLM_ENDPOINT` in the environment
of `hivectl hives instance`, `hivectl relay start` or
`just contribute-hive-instance` is used for that run instead of the saved
endpoint, and a `litellm` instance's launch output names the server. Stop the instance before regenerating its
configuration.
`just contribute-hive-instance <name>` also copies the base GitHub auth file
and launches the relay. Management commands honor `HIVE_CONTRIBUTOR_CONFIG_DIR`
to select an instance store; `--server` does not select one. See the
[concurrent-relay guide](contributor-relay.md#concurrent-isolated-relays) for
setup, scoped controls, restart behavior, and runtime limitations.

Pass `--quota-reserve`, `--quota-reserve-short`, or `--quota-reserve-weekly`
when adding a profile or relay to set its quota guard thresholds. Use whole
percentages from 0 to 100. In the contributor TUI, select a stopped relay and
press `m` to edit its reserves. To change an existing profile, edit its
`quota_reserve` in `~/.config/hive/profiles.yml` using the keys
`min_remaining_pct`, `short_min_remaining_pct`, and
`weekly_min_remaining_pct`. Clear a field to use the launch environment or
relay default on the next start.

A named instance uses its own saved values over shell exports of
`HIVE_CONTRIBUTOR_QUOTA_MIN_REMAINING_PCT`,
`HIVE_CONTRIBUTOR_QUOTA_SHORT_MIN_REMAINING_PCT`, and
`HIVE_CONTRIBUTOR_QUOTA_WEEKLY_MIN_REMAINING_PCT` in both local and container
mode. Each named relay sets its reserves independently of its parent profile.
With no saved value or shell export, the base reserve defaults to 20% and the
short and weekly windows use the base reserve.

#### Hub adoption and refresh reference

`hivectl hives hub show NAME` is read-only discovery from `GET HUB/api/hives`.
`hub adopt NAME` reviews every advertised Hive, reuses matching profiles by
normalized HTTP origin, and registers only new Hives after confirmation. Use
`--hive URL` more than once to narrow the review; a narrowed adoption merges
the selected Hives into `hubs[].reviewed` and keeps every Hive reviewed by an
earlier run, so a later `hub refresh` never re-enrolls a Hive you reviewed and
then removed with `hives remove`. `--follow off` leaves a new
profile without a repository selection; `--follow current` snapshots
`GET /api/contribute/repositories`; `--follow current-and-future-repos` also
records permission to follow future repository additions. Without `--yes`,
enrollment requires a terminal and an explicit `y`/`yes`; EOF, a pipe, or any
other answer saves nothing and makes no registration request.

`hub follow NAME --mode MODE` changes only the saved policy. It never changes
current repository membership. `hub refresh [NAME]` compares the current
advertisement with `hubs[].reviewed`, reports newly advertised and
`no longer advertised` Hives, and retains removed profiles. Follow policies
other than `off` enroll new Hives automatically; `off` requires confirmation.
Successful registrations are committed even when another Hive is unavailable
or its registration fails, so a later adopt or refresh retries only what is
still missing.

Discovery/onboarding helpers resolve Hive identity by the HTTP origin of its
hub URL: `wss` maps to `https`, `ws` to `http`, hosts are lower-case, default
ports are omitted, and paths do not distinguish Hives. Overlapping discovery
paths reuse the saved endpoint, contributor ID, token and personal consent.
Unrelated origins require separate credentials. Deliberate legacy profiles
with different contributor IDs at the same origin remain separate; onboarding
must ask which identity to use instead of silently merging them.

`hivectl hives activity` summarizes the relay's local activity store
(`~/.config/hive/relay-activity.jsonl`, see
[contributor-relay.md](contributor-relay.md#local-activity-history-hivectl-hives-activity)):
per-repository completed tasks, per-outcome counts (`success`, `failure`,
`cancelled`, `scope-refused`) and last activity. Each task attempt counts once
and a repository reached through several hives is one row. Counts cover
retained history (last 90 days, up to 1000 attempts), not lifetime totals; with
no history it prints `unavailable (retention: …)` rather than zeros.
`--clear` deletes that file only — profiles, consent and repository selection
are unchanged. `-o json|yaml` prints the same rollup with `available`.

`hivectl hives set <name> --audit-level <off|lifecycle|commands|reasoning>`
chooses what the relay records locally for that hive (default `lifecycle`) and
projects `HIVE_RELAY_AUDIT_LEVEL` aligned with `HIVE_HUB`. `hivectl hives audit
[--since 24h|7d|<RFC 3339>] [--task <id>] [--level <level>] [--json]` reads the
leveled stream in the same file — lifecycle events, GitHub-touching `gh`/`git`
commands and, at `reasoning`, the assistant turn behind each command (see
[contributor-relay.md](contributor-relay.md#local-audit-levels-hivectl-hives-audit)).
`--clear --level reasoning` removes only the stored reasons. Nothing is uploaded.

`hivectl hives set <name> --shares <1-1000>` sets a hive's weight for
`hivectl hives strategy shares` (default 1) and projects `HIVE_HUB_SHARES`
aligned with `HIVE_HUB`; a relay serving several hives then takes tasks from
them in proportion to their shares. The relay reports the strategy as
`commons_strategy` and each hive's `share` in its status file.
`hivectl hives set <name> [--backend <b>] [--model <m>] [--effort <e>] | --clear-ai-tool` changes or
clears the AI tool saved on a hive's own profile (feature `hives.set_ai_tool`, #28625), which wins over
what a caller asks for when the hive's own relay starts. A new `--backend` must be a checked backend;
the saved model and effort are dropped when the backend changes unless passed too, and `""` clears a
value. `--clear-ai-tool` removes all three. The registration, named relays, shares and repositories are
kept, `contributor.env` follows, and a running relay keeps its settings until it restarts. `-o json`
prints `backend`, `model` and `effort` with the result.
`hivectl hives relay edit <relay> [--backend <b>] [--model <m>] [--effort <e>]` changes a saved
relay's backend, model or effort; a running relay applies it on restart. A new
`--backend` must be a checked backend (feature `hives.relay_backend`, #24846 H24). Moving a relay
to `bob` drops the saved model unless `--model` is passed too, because Bob picks its own. The relay form in
`hivectl tui --hives` does the same unless you type another model.
`hivectl hives relay edit <relay> --model-server <url> [--model-server-key-env NAME]` points one relay
at a model server on this machine or a private network (Ollama, vLLM, llama.cpp), stored as
`model_server` on the relay entry (`url`, `key_env`, the name of a host variable holding the key,
never the key). A public host is refused, and so is a backend without a base-URL route (only `claude`,
`codex` and `opencode` have one). `--model-server ""` removes it. The launcher gives the container one
endpoint, `HIVE_LOCAL_MODEL_ENDPOINT`, and the entrypoint maps it to `ANTHROPIC_BASE_URL` for `claude`
and `OPENAI_BASE_URL` for `codex` and `opencode`; a loopback host is rewritten to `host.docker.internal`
(`host.containers.internal` on podman) without host networking (docker on Linux also gets the
`host.docker.internal:host-gateway` mapping, which a plain docker engine does not define itself). On a
Linux host, where the alias reaches the container network's gateway and not the host's loopback, the
launcher starts a small gateway forwarder — bound to the gateway address only, on a random port,
stopped with the container — so a server bound only to loopback is reached too (#25178). Both launchers
do this, the Justfile recipe and the built-in checkout-free one alike (the latter runs the image's own
forwarder helper as a detached `--network host` container and removes it with the relay's); where the
runtime translates the alias itself (Docker Desktop, rootless runtimes, podman machine) the alias
endpoint is used directly, and on a plain Linux host a launch whose model server answers nowhere on
loopback fails before the container starts. The forwarder's port is reachable from other containers on
the runtime's default bridge (and, under the Linux weak host model, from the LAN) for the launch's
lifetime, so the forwarder authenticates every connection itself: the first request on a connection
must carry the relay's model server key (`--model-server-key-env`) as `Authorization: Bearer <key>` or
`x-api-key: <key>`, or it is answered 401 and closed without reaching the model server — whether or not
the server checks a key of its own. A relay without a key whose server would need the forwarder fails
the launch instead (fail closed), and so does an `https` loopback server that would need it, because
the forwarder cannot read request headers through TLS; set a key, or bind the server to an address the
container can reach. Setting a model
server implies budget
kind `local` unless `--budget-kind` says otherwise, and the relay's audit rows are priced `local`
(cost 0, `cost_price_source: local`) rather than at a tier estimate. `hives list` shows both. Feature:
`hives.model_server` (#25051 H19).
`hivectl hives relay edit <relay> --budget-kind subscription|pay_per_use|local [--monthly-cap <usd>]`
declares what the relay's work costs, stored as `budget` on the relay entry in `profiles.yml`
(`kind`, `monthly_cap_usd`; keys this hivectl does not know are kept). A `local` or `pay_per_use`
relay is not held by `quota_unmeasurable` when no quota reading exists: this is the per-relay form of
`HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit`, and a real reading still decides. A `pay_per_use`
relay with `--monthly-cap` (0 removes it) holds new tasks as `budget_hold` once the calendar month's
estimated spend (the cost on terminal audit rows, rows with no cost flagged `estimated`) reaches the cap;
the hold lifts next month or when the cap is raised. `relay status` reports a `budget` block (`kind`,
`monthly_cap_usd`, `spend_usd`, `estimated`). hivectl writes the spend to `budget-state.json` in the
relay's config directory whenever it reads `relay status`, because the price table is here and not in
the relay, so a hold follows the last status read — except under rootless Docker, where the relay reads
a staged copy of that directory: there hivectl's built-in launch (`hivectl relay launch`) refreshes the
staged copy while the container runs (every 60s, `HIVE_BUDGET_REFRESH_SECONDS` to change, 0 for off)
and hands the run's activity rows back to the instance directory before the stage is removed, so the
hold follows the run's own spend. The declaration never leaves the machine. Feature:
`relay.budget_declaration` (#25051 H20).
`hivectl backends check <name>` looks for the backend's CLI on PATH and records it in
`checked-backends`, with no repository checkout; its `scope` field says it checks the
executable only, not the model call or sandbox that `just contribute-check` runs.
`hivectl backends list` shows every known backend as installed and/or checked
(feature `backends.check`). `hives repos`
edits, `hives strategy` and `hives set` print one `hive.result` object with
`-o json`, and `hives list -o json` includes each hive's relays. Clients detect
these through the `hives.shares`, `hives.json` and `hives.relay_edit` features of
`hivectl capabilities` (#24846 H7, H8, H11).

`hivectl hives audit --json` (or `-o json`) prints a versioned object:
`{"schema": "hive.audit/v1", "available", "path", "retention", "rows"}`. Fields
are only ever added within a schema major version, so readers ignore the ones
they do not know. The `hives.audit_json` feature and the `hive.audit` entry in
`schemas` of `hivectl capabilities` advertise it (#24846 H16).

`hivectl hives stats <name> [-o json]` shows your own standing on a hive: tasks
completed, pull requests opened and merged, trust tier with what it allows and
what the next tier needs, and leaderboard rank (`not listed` when you opted out).
It reads the registration token from the profile as the relay does and sends it
to the hive's `GET /api/v1/contributor/me/stats`, which answers only for the
token's owner and caches for 60 seconds. `-o json` prints the versioned
`hive.contributor.stats/v1` object; readers ignore fields they do not know. A
hive without the endpoint reports "this hive does not offer stats" and the
command exits non-zero. The `hives.stats` feature of `hivectl capabilities`
advertises it (#25051, Forager H15).

`hivectl hives optout <name> [--opt-in] [-o json]` sets or clears your
leaderboard opt-out on a hive: opted out, the hive stops listing you on its
public leaderboard and `hivectl hives stats` answers `leaderboard: null`. It
sends only the registration token to the hive's
`PUT /api/v1/contributor/me/leaderboard-opt-out`, so it can change only your
own standing. After the hive confirms, the command prints your fresh stats so
the leaderboard line shows the change. A hive without the endpoint reports
"this hive does not offer the leaderboard opt-out" and the command exits
non-zero. The `hives.leaderboard_opt_out` feature of `hivectl capabilities`
advertises it (#25179, Forager H15).

`~/.config/hive/contributor.env` becomes a **generated projection** of that
file. The relay, `src/compose-contributor.yaml` and `just contribute-k8s` keep
reading the same `HIVE_HUB` / `HIVE_REGISTRATION_TOKEN` / `CONTRIBUTOR_ID`
lists they always have; the active/top-ranked hive is written first in each,
which is the hub the relay solicits from at startup (`activeHubIndex` 0 in
`bin/contributor-relay.js`). `HIVE_COMMONS_STRATEGY` is written alongside the
lists so the long-running relay can choose its next hive between tasks. Keys the
projection does not own —
`CONTRIBUTOR_USERNAME`, `AGENT_BACKEND`, `HIVE_LITELLM_ENDPOINT` — are carried
across rather than dropped, and the previous file is kept at
`contributor.env.bak`.

The projection also includes an aligned `HIVE_REPO_SCOPE` with one entry per
hub, in `HIVE_HUB` order and separated by `,`: `*` for a legacy profile,
otherwise that hub's sorted canonical repository IDs joined by `;`, with an
empty entry for no repositories. The whole value is wrapped in a literal pair
of single quotes so the separators survive `source`; the relay's env-file
parser strips them. For example, a legacy hub followed by a scoped hub with two
repositories projects as:

```sh
HIVE_REPO_SCOPE='*,github/github.com/hivecommons/hive;github/github.com/hivecommons/promptargs'
```

Readers must split on `,` first (aligned with `HIVE_HUB`) and only then on `;`
within one entry; splitting the whole value on `;` would merge hubs.
`HIVE_REPO_SCOPE_VERSION` is persisted as `repo_scope_version` and incremented
on every profile-store commit (including retries after projection failure).
These fields provide local state for the repository-scope protocol; they do
**not** by themselves enforce filtering on older relays/Hives. Scoped execution
requires the companion relay/Hive acknowledgement and admission work in
[#12570](https://github.com/hivecommons/hive/issues/12570). Operator admission,
trust and quota gates remain authoritative.

The first `hivectl hives` command (except the strictly read-only `hives tree`)
on a machine that still has the old positional `contributor.env` migrates it: entries are named after their hub
host, and the first hub in the legacy list stays active, so a running relay is
unaffected. Migration alone does not rewrite `contributor.env` — the
projection is written only when a command actually changes your hives. A
legacy file whose three lists disagree in length is **refused** rather than
guessed at, because pairing a token with the wrong hub points a live
credential at the wrong hive; fix the file (or re-run
`just contribute-setup`) and try again.

### Inspecting the contribution tree (read-only)

```bash
hivectl hives tree
hivectl hives tree -o json
hivectl hives tree -o yaml
```

Reads saved `profiles.yml` without migration, network requests, registration,
projection writes, or relay signals. Subscriptions currently appear under
**Direct Hives**: wiring persisted hub discovery into this command follows the
hub-entry work in #13174 / #13189. The shared `BuildContributionTree` read model
already accepts hub and repository discovery snapshots for TUI/Web adapters;
shared hub appearances reference one subscription and rollups count it once.
Separate profiles at one origin are never merged.

Selection, follow policy, readiness, and activity are separate. Without current
discovery the tree says **Membership incomplete**, never **All current**.
Absent repository selections are **Unrestricted — legacy**, not selected empty
snapshots. Explicitly empty consent remains off. Cross-profile repository
exclusions list their source subscription names and do not narrow legacy
profiles. Disabled subscriptions retain saved selections and follow policy.
Runtime readiness is unknown (or disabled); activity is unavailable, not zero.
No credentials or contributor identities are included in JSON/YAML output.
Selection source IDs are selection-level provenance, not repository ownership.
Profile-name keys identify the current snapshot only, not durable history.

### Editing repository selections

`hivectl hives repos <hive>` displays saved repository consent and each entry's
source (reviewed membership, snapshot, preset, or personal override). It never
prints registration tokens. JSON/YAML output includes excluded entries with
`selected: false` and distinguishes legacy unrestricted consent from an empty
selection.

```bash
hivectl hives repos acme
hivectl hives repos acme --select all-current  # review today's eligible membership
hivectl hives repos acme --exclude org/repo
hivectl hives repos acme --include other/project
hivectl hives repos acme --toggle-exclude org/repo
hivectl hives repos acme --clear org/repo      # clear both personal overrides
hivectl hives repos acme --deselect-current    # clear current consent, keep follow policy
hivectl hives repos acme --select none         # select nothing and stop following
hivectl hives repos acme --follow-new-repos     # allow additions on supported refresh
hivectl hives repos acme --follow-new-repos=false # stop following, keep current consent
hivectl hives repos acme --reset --yes         # restore legacy unrestricted consent
```

#### First use: restrict a legacy profile

1. Run `hivectl hives repos acme` to inspect saved consent.
2. Review today's eligible membership with `hivectl hives repos acme --select all-current`.
3. If needed, exclude a repository with `hivectl hives repos acme --exclude org/repo`.
4. Read the selection again and check the relay receipt. The scope should say `N repos` or `none`, not legacy `all`.

An unreviewed “all except one” wildcard is not supported. `all-current` must first turn legacy unrestricted consent into an explicit snapshot. Discovery errors, including an older Hive missing the endpoint, leave the saved selection unchanged.

#### Selection-operation reference

Use only one selection-edit operation per invocation:

| Operation | Membership effect | What it preserves |
| --- | --- | --- |
| `--select all-current` | Snapshots public `GET /api/contribute/repositories`; does not follow future additions. | Personal additions and exclusions; exclusions always win, even over an explicit inclusion. |
| `--select none` | Clears membership/additions and turns following off. | Exclusions, so later snapshots do not silently restore excluded work. |
| `--deselect-current` | Clears reviewed membership (including an all-current snapshot) and personal additions. No discovery or registration. | Accepted follow policy, exclusions, sources and preset review history. A later approved refresh may select repositories again. Refuses legacy unrestricted profiles. |
| `--follow-new-repos` / `--follow-new-repos=false` | Changes refresh permission only; neither fetches nor adds membership. Stopping following removes no current consent. | Current membership and exclusions; neither converts legacy unrestricted profiles. |
| `--reset --yes` | Drops the whole selection and restores **legacy unrestricted** consent. This is not a “select nothing” action. | The profile's identity/credential, not its repository restriction. |

Following uses the applicable preset/discovery refresh source, not a background poller or wildcard. To stop current work selection *and* following, choose `--select none`; to leave accepted following in place, use `--deselect-current` on an already scoped profile.

#### Repository IDs, receipts and compatibility

Repository arguments accept `owner/name` (defaults: `--forge github --host
github.com`) or canonical `forge/host/owner/name` IDs. Bare names are refused;
IDs are normalized to lower case. GitLab nested namespaces are supported.
`hives list` and the Hives overlay show the saved effective scope as `all`,
`N repos`, or `none`. In the overlay, **x** opens a repository exclusion toggle;
enter an ID (or GitHub `owner/name`) and press enter. This is the same operation
as `--toggle-exclude`, preserving personal additions when an exclusion is lifted.
Initialize snapshots or reset consent using the CLI.

Every selection write uses `ProfileStore.Commit` and then the existing relay
signal path. Adding/removing a Hive also signals the relay, including from the
TUI. If no relay is running, the receipt says the change applies on next start.
An already executing task keeps its original Hive credentials and lease.

**Compatibility:** these commands edit local consent and its generated
projection, not operator admission policy. Runtime scope negotiation,
fail-closed enforcement, and remote `unsupported` telemetry are companion work
in #12805 and #12806. A relay that does not understand `HIVE_REPO_SCOPE` cannot
enforce a saved repository selection; do not rely on this editor alone as an
execution boundary. Upgrade the Hive and relay together before relying on live
repository filtering. The scope column describes saved consent, not an
acknowledgement from the remote Hive.

### Contributor tasks and recovery

#### The same list is in the TUI

`just contribute-tui` (or `hivectl tui --hives`) opens the
[Hives overlay](#hives-switching-the-hive-you-contribute-to): the same rows,
with `enter` to switch, `[`/`]` to rank, `s` to cycle the strategy, `e` to enable/disable and
`a`/`d`/`r` to add, remove and rename. It calls these same functions, so
either surface leaves the files in the same state.

#### The contribution tree is in the TUI too

In the Hives overlay, `t` opens the
same Hub → Hive → Repository tree as `hivectl hives web`, with the same staged
edits, diff and Saved / Relay reload / Acknowledged receipt. `space` selects,
`x` excludes or clears an exclusion, `f` follows, `e` enables, `R` reviews and
restricts a legacy profile, `/` searches (keeping ancestry), `A` opens the bounded
change review, `D` discards and `ctrl+r` refreshes without losing staged edits. Hub
and Hive actions show affected counts before staging. In review, `↑`/`↓` or
`j`/`k` scroll wrapped rows; `PageUp`/`PageDown` page and `Home`/`End` jump.
Full target identities wrap without truncation. `Enter` explicitly applies;
`Esc` returns with edits kept. The review pins the title, scope and key hints,
scrolls only the diff, adapts to resize and pauses Apply
below 40 columns or 12 rows until its confirmation context fits again.
Nothing is written until Apply; a review whose profiles changed elsewhere must
be discarded and reviewed again, and leaving or quitting with unapplied edits asks first.

#### Disable instead of removing a hive to pause it

`hivectl hives disable <name>`
(or `just contribute-hives disable <name>`) preserves its URL, registration token,
contributor ID and rank. `enable <name>` restores eligibility without registration
or token rotation. Existing profiles default to enabled. Disabled profiles remain
visible in the CLI/TUI but are excluded from new work under **every** strategy;
selecting one as active does not re-enable it. Disable every other hive to focus
exclusively on one, even when it has no jobs. Changes signal the running relay
to reload immediately, without interrupting work on its original hive. With all
profiles disabled, the relay reports why it is idle and waits for an enable.
The generated `HIVE_HUB_DISABLED` boolean list follows the same profile ordering
as the hub/token/contributor-ID lists; disabled entries are not removed from
any credential list. Upgrade the relay together with `hivectl`: older relays
do not understand this local routing control.

#### The Commons strategies choose only between tasks

`ranked` (the default)
asks the highest-ranked hive first and falls through only when it reports no
work; `spread` uses rank-weighted rotation with occasional mixing so lower
ranked hives still receive some of your daily allotment; `neediest` polls
each hub's `/api/contribute/status` and prefers queued actionable work,
lightly boosted by idle contributor capacity when the hub reports
`active_contributors` and `total_registered`. The existing contributor quota
guard still runs before an offered task is accepted, so a local
daily/subscription cap can hold the relay regardless of which hive The
Commons picked.

#### The Commons web UI is local-only

`hivectl hives web` prints a
tokenized `http://127.0.0.1:<port>/` URL, serves only on loopback, and backs
the page with the same `profiles.yml` / generated `contributor.env` store as
the CLI and TUI. Its Hub → Hive → Repository tree reads saved consent without
migrating legacy profiles. **Refresh membership** discovers public membership
without registering or enrolling anything; failed discovery remains incomplete.
Selection, exclusions, follow rules, enable/disable and **Review and restrict**
are staged through the shared contribution editor. **Apply** commits the reviewed
diff; **Discard** drops unsaved edits. Shared branches and cross-Hive exclusions
are named in the diff. An empty explicit selection stays idle; legacy scope
remains labelled **Unrestricted — legacy** until explicitly restricted.
**Saved**, **Relay reload**, and **Acknowledged** are separate receipt fields.
A partial projection failure requires retrying Apply; a successful reload signal
is not acknowledgement. Readiness and activity remain **unavailable** until
evidence is integrated. Existing subscription, rank and strategy controls save
separately after an explicit Apply; pending tree edits must be applied or
discarded first.
Arrow keys expand/collapse and move through the tree, Space stages selection,
and Tab reaches search, row actions, Apply and Discard. Search keeps ancestry;
refreshing a staged review preserves edits and focus. Back, in-page navigation
and **Leave page** use a styled discard dialog. Browser toolbar reload and tab
close cannot show a custom dialog and abandon unsaved browser reviews; there is
no native confirmation prompt. Reviews are process-local, bounded to 64 tabs,
and abandoned reviews can expire after eight hours.
The API and HTML never return registration tokens, provider credentials or
GitHub tokens. API calls require the local token header and valid loopback
Host/same-origin requests. The printed URL carries a process-lifetime local UI
token and should not be shared; the page removes it from browser history.
No third-party assets are loaded.

#### Concurrent edits are never silently lost

The CLI, the TUI and the web
UI all commit `profiles.yml` under a shared owner-only lock file
(`profiles.yml.lock`) and only if the file is still the revision they loaded.
If another surface changed it in the meantime, nothing is written: the CLI
and TUI ask you to re-run or retry, and the web UI answers `409` asking you
to reload and review the current hives.

#### `use`, `move` and `strategy` switch a running relay

They regenerate the
projection, then signal the relay advertised in `contributor-relay.pid` (or
its recorded docker/podman container) to reload `contributor.env`. The task
currently in flight finishes on the hub that assigned it; the next
solicitation goes to the newly selected hive. If no relay is running, the next
relay start uses the saved Commons settings.

#### Last seen is local relay state

`hives list` reads
`~/.config/hive/hubs-seen.json`, written by the relay after `auth_ok` and
successful heartbeats at most once a minute. A `-` means this machine has not
seen that hub since the feature landed or since the file was removed.

#### `add` is the registration half of `contribute-setup` only

It POSTs to
`<hub>/api/contribute/register` and appends the result; it does not run the
`gh` login or the backend CLI preflight, so a first-time machine still wants
`just contribute-setup <backend>`. No bearer credential is sent to the hub.

#### Already registered elsewhere?

The register endpoint is unauthenticated,
so the hub will never hand an existing contributor's token back. On a
profile-store machine, rotate and save the contributor credential with
`hivectl hives reissue acme --hub <url>` (or omit `--hub` when `acme`
already exists locally). If you want to keep the old machine working, use
`hivectl hives export` on the holding machine and `hivectl hives import` on
the new one. Add the credential you already hold instead only when you have
the token and contributor id in hand:
`printf '%s' "$TOKEN" | hivectl hives add acme --hub <url> --token-stdin --contributor-id <id>`,
`just contribute-move` is unsafe with profiles because it rewrites
`contributor.env` behind `profiles.yml`; the next profile-store command
regenerates `contributor.env` from `profiles.yml`.

#### `reissue` rotates exactly one hive token

It calls the hub's
authenticated `/api/contribute/reissue-token` endpoint using your local `gh`
token, updates local profiles for that contributor on the same hive in
`profiles.yml`, and regenerates `contributor.env` through the profile store.
If the active profile is on the same hive and its credential cannot be matched,
the command prints a warning and shows how to switch to the refreshed profile.
Restart the relay to load the active profile's credential and session settings.
If the hub says this GitHub account is not registered, run
`hivectl hives add <name> --hub <url>` instead.

#### Moving a profile to another machine:

`hivectl hives export <name> --out
<file>` writes one passphrase-encrypted bundle. On the other machine,
`hivectl hives import <file> [--name <new-name>]` decrypts, validates and
appends it. The registration token is never printed unless you already hold
it and explicitly feed it to `add --token-stdin`.

#### Two sessions on one hive:

`hivectl hives session <name> --label <label>
[--name <new-name>]` copies a profile and sets `session`, so the projection
carries `HIVE_SESSION=<label>` only when that copied profile is active.

#### Registration tokens are never printed

, in any `-o` format.

#### `remove` discards a token the hub cannot reprint

, so it asks you to type
the hive name unless `--yes` is given.

#### Staged contribution edits and Apply receipts

In the TUI and Commons web tree, stage changes first, review the bounded diff, then choose **Apply**. Opening, editing, reviewing or discarding an unsaved review does not write profiles or signal the relay. The integrated surfaces use the same staged editor, so their receipts have the same meaning.

Repository selection, exclusions, following, and subscription enablement are
separate operations:

- **Select current / Deselect current** affects the entire named Hive or hub
  branch, regardless of search filters. Selection retains saved targets absent
  from discovery and the approved refresh-source mode. Deselect current preserves
  follow policy and exclusions; **Select none and stop following** remains the distinct CLI
  `--select none` operation. Inclusion requires complete discovery. Saved
  selections remain individually editable during an outage.
- **Exclude / Clear exclusion** changes only the personal veto. Clearing one
  preserves saved personal inclusions and does not approve an unselected target.
  Parent selection and enable/disable operations never erase exclusions.
- **Hive on/off** retains credentials, saved membership, and following. **Hub
  off** disables its shared subscriptions and turns off that hub's future-Hive
  enrollment. Re-enabling the hub does not resume future enrollment implicitly.
- **Review and restrict** explicitly converts a legacy unrestricted profile to
  the complete discovered snapshot, with following off. Failed discovery leaves
  it unchanged. Ordinary repository and branch-selection actions cannot convert
  legacy scope; disabling a legacy subscription does not convert it either.

The reviewed diff names selected/deselected subscription–repository pairs and counts them
once per subscription, even when the subscription appears under multiple hubs.
It separately records exclusions, follow policies, enablement, legacy
conversions, and the linked hub appearances. Selection changes masked by a veto
remain visible as saved-membership changes. Exclusion effects list the remaining
veto sources, every scoped subscription with affected saved membership
(including disabled ones), and enabled legacy unrestricted profiles that can
still receive the repository. This reflects the existing cross-profile exclusion
union; it does not change its semantics.

Apply returns three independent status fields, plus the saved scope generation:

| Field | Meaning |
| --- | --- |
| `Saved` | `profiles-and-projection-saved`, `profiles-saved/projection-failed`, `not-saved`, or `unchanged` for an empty diff. |
| `RelayReload` | `notified`, `pending-failed`, `no-managed-relay-found — saved for next start`, or `not-requested` when no complete save occurred. |
| `Acknowledged` | `pending` after a complete save; otherwise `unknown`. Notification alone never proves adoption. |

An empty diff writes and signals nothing. A projection failure reports that
profiles were already saved, keeps the reviewed diff, and allows an explicit
Apply retry against that saved revision. Further edits and Discard are refused
until projection repair completes: Discard cannot undo a save that happened.
A concurrent edit marks the diff stale and requires
reloading profiles and reviewing a new session; neither retry nor Discard can
silently merge or approve the old edits. Successful persistence consumes the diff
even when notification fails; the saved selection governs the next relay start.

No managed PID record is not proof that no relay exists. Until matching relay
status evidence is available, show **Change saved — relay adoption pending**;
do not claim that leasing stopped or an in-flight task was cancelled. Diffs and
receipts contain no registration tokens, provider/GitHub credentials, raw relay
command output, or credential-bearing endpoint queries.

#### Contribution presets

A contribution preset is a plain, credential-free document a project publishes
at a public HTTPS URL (or ships as a local file) to recommend Hives and
repositories to contribute to. It is a recommendation only: it grants nothing,
and each Hive's operator admission gates (disabled repos, holds, trust tiers,
model filters, quota) stay authoritative. It is unrelated to the encrypted
`hives export` bundle, which carries a registration token.

```yaml
version: 1                                   # integer; any other major is refused
name: Bluefin ecosystem
description: Hives Bluefin depends on        # optional, display only
revision: "2026-10-17"                       # optional, opaque publisher revision
hives:
  - url: https://bluefin-hive.example
    description: Why we recommend this Hive  # optional
    repositories: all-current                # or a list:
  - url: https://dependency-hive.example
    repositories:
      - repo: dependency-org/component-a     # full owner/name (GitLab may nest groups)
        forge: github                        # optional: github (default), gitlab, gitea
        host: github.com                     # optional: github.com / gitlab.com; required for gitea
        description: optional
hubs:                                        # optional
  - url: https://hub.example
    hives: all-current                       # or a list of Hive URLs advertised by the hub
```

`all-current` selects the current membership only; there is no `all` or
`follow` keyword, because following future additions is a personal setting,
not something a publisher can switch on. Repositories are identified by
`{forge, host, owner/name}` compared case-insensitively, and duplicates are
collapsed.

`hivectl` loads a preset from an `https://` URL or a local path and writes
nothing. It refuses:

- any scheme other than `https://` (including `file://`, `ws://`, `wss://`);
  `http://` only for loopback hosts, and URLs with embedded credentials;
- redirects that leave HTTPS; fetches send no credentials or cookies and time
  out after 30 seconds;
- documents larger than 256 KiB or with more than 1024 entries, multiple YAML
  documents, and YAML aliases;
- an unknown or missing `version`;
- any unknown field. Fields that carry credentials, shell commands, local
  execution settings or permission changes (`token`, `registration_token`,
  `*_api_key`, `secret`, `password`, `env`, `command`, `script`, `hooks`,
  `backend`, `model`, `session`, `permissions`, `allowed_tools`, …) are named
  in the error;
- repository entries that are not a full `owner/name` (display names are never
  matched) or that name an unknown forge.

##### Adopting and refreshing a preset

```bash
hivectl hives preset adopt https://bluefin.example/hive-preset.yml   # review, then confirm
hivectl hives preset adopt ./preset.yml --hive acme --follow-new-repos --yes
hivectl hives preset adopt ./preset.yml --onboard  # review destinations, then enroll missing Hives
hivectl hives preset refresh                     # re-fetch recorded presets and review changes
hivectl hives preset refresh --yes               # accept new recommendations
hivectl hives preset refresh --accept-removals   # also drop what the preset no longer recommends
```

Without `--onboard`, `adopt` matches each preset Hive to an existing profile by normalized origin. It
never registers or copies credentials: a Hive without a profile is reported as
`not onboarded, skipped` (onboard it with `hives add` and adopt again). For each
matched Hive it shows the review diff against your saved selection:

- `+` recommendations that become selected once you confirm (`--yes` skips the
  prompt). `all-current` snapshots the Hive's currently eligible repositories
  through the same discovery as `hives repos --select all-current`.
- `x` recommendations withheld by a personal exclusion. Exclusions always win
  and are never cleared by a preset.
- `-?` saved repositories the preset does not recommend. `adopt` keeps them.

Confirming records the accepted membership, the preset as a selection source,
and its provenance (`presets:` in `profiles.yml`: id, source, reviewed revision
and time) through the same save, `contributor.env` projection and relay reload
as `hives repos`. The reviewed revision is the publisher's `revision` plus a
digest of the document. Re-adopting a revision with nothing new is a no-op and
does not advance the scope generation. A recommendation of no repositories
saves an explicit empty selection, which idles that Hive; it never becomes
unrestricted. Without `--onboard`, hub entries are listed but not adopted.

**One-flow enrollment.** `adopt --onboard` also works before any profiles exist.
It fetches preset hubs' public `GET /api/hives` registries and snapshots the
selected advertised Hives (`hives: all-current` or an explicit list). It does
not recursively discover hubs. Duplicate origins share one profile and one
registration; an explicit direct Hive recommendation takes precedence over a
hub's whole-Hive recommendation. Existing credentials, disabled state, personal
exclusions, backend/provider authentication and quota settings are preserved.

Before registration, it shows the preset source, hub sources, effective Hive
URLs, repository diff and follow policy. Confirmation is mandatory (`--yes`
cannot be combined with `--onboard`); declining or reaching EOF without approval
leaves both profile files and registration state unchanged, including legacy
configuration. Browse/discovery requests may already have occurred. Missing
profiles receive unique generated names and reuse `hives add`'s registration
flow, using the current `gh` login or `--github-user LOGIN`. New profiles use
WebSocket contributor URLs; saved credentials never go to the preset or hub
publisher. Discovery refuses redirects and malformed/oversized hub responses.

An unavailable Hive or one without repository-scope discovery is not enrolled.
Registration failures are reported as pending and cause a nonzero exit; ready
profiles and accepted scope are saved, so retrying the same command does not
repeat successful registrations. Failed targets are not projected into the
relay; rerun `adopt --onboard` to resolve them. An existing remote registration
that returns no token still requires the supported `hives reissue` or import
flow—onboarding never retrieves credentials from a directory hub.

Hub membership is a current snapshot, not permission to enroll future Hives.
`refresh` can review repository changes at already-adopted hub members, but
never enrolls newly advertised Hives. Run `adopt --onboard` again to review those.
`--follow-new-repos` affects only reviewed Hive repository selections, not hub
membership. The command reloads an existing relay once after saving; it does
not start another relay or launch contribution work itself.

`refresh` re-fetches every recorded preset (or only `--hive <name>`) and diffs
it against the saved selection:

- **Additions** are applied automatically only at Hives that follow new
  repositories; elsewhere they are shown as `+?` and need confirmation (`--yes`
  or answering the prompt).
- **Removals** are shown as `-?` and kept unless you confirm them at the prompt
  or pass `--accept-removals`. `--yes` alone never removes anything.
- **Outages**: if the preset cannot be fetched or a Hive's discovery fails, that
  Hive is reported as `discovery unavailable`, its saved selection is left
  untouched, nothing is broadened, and the command exits non-zero.
- **Hubs**: for every recorded preset that lists hubs, including presets adopted
  without `--onboard`, `refresh` re-reads each hub's public `GET /api/hives`
  registry to review repository changes at hub members you already have
  profiles for. This is a network call to the hub with no credentials attached.
  An unreachable or malformed hub registry is reported as
  `hub discovery unavailable`; the refresh is then incomplete, the reviewed
  revision does not advance, and the command exits non-zero. Hub members
  without a profile are never enrolled by `refresh`.

The reviewed revision only advances when every Hive of the preset was reviewed
and nothing is left pending.

**Follow policy.** `--follow-new-repos` on `adopt` (off by default; pass
`--follow-new-repos=false` to turn it off) stores `follow_new_repositories` on
each adopted Hive's selection. It lets `refresh` include that Hive's new
recommendations without a prompt. Personal exclusions still take precedence,
and removals still need confirmation.

#### Tracking hubs

A hub runs a federation registry (`GET /api/hives`) that lists the Hives
associated with it. `hivectl hives hub` records hubs in the `hubs:` key of
`profiles.yml` and reads that registry, so you can see which Hives a hub
advertises without editing YAML:

```bash
hivectl hives hub add commons --url https://hub.example.org
hivectl hives hub list                 # -o json|yaml for scripts
hivectl hives hub show commons         # each advertised Hive, onboarded or not
hivectl hives hub remove commons       # stop tracking; Hive profiles are kept
```

**Adding or showing a tracked hub is discovery only.** The hub entry stores no credentials; those operations do not call `/api/contribute/register` or change profile membership. To enroll advertised Hives, use `hub adopt`; use `hub refresh` later to apply the saved follow policy to newly advertised Hives. You can also onboard one explicitly with `hivectl hives add`.

- `add` rejects a name already in use (case-insensitively) and a URL whose
  normalized origin is already tracked under another name. New hubs start with
  `follow: off`. `hub follow --mode current` or `current-and-future-repos` saves permission for automatic enrollment on a later `hub refresh`; it does not itself fetch or enroll anything. With `off`, refresh still needs confirmation (or `--yes`). These are command-driven refreshes, not a background subscription.
- `show` keys each advertised Hive by the normalized origin of its `hub_url`
  (the same identity rule as above) and marks it `onboarded as <profile>` when a
  saved profile has that origin, otherwise `not onboarded`. Entries without a
  usable `hub_url` are skipped, and a repeated origin is listed once.
- Discovery sends no token, does not follow redirects, and caps the response
  size. A redirect, a non-200 status, an unreachable hub, or a malformed body
  reports the hub as **unavailable** and exits non-zero. It is never shown as
  a hub with no Hives.
- A `profiles.yml` without `hubs:` loads and saves exactly as before.

See the [adoption and refresh reference](#hub-adoption-and-refresh-reference) for repository snapshots, partial failures and how previously reviewed Hives are retained.

<a id="relay--status-stop-drain-and-resume-without-a-checkout"></a>

### relay — status, stop, drain, pause, hand-back and resume without a checkout

`hivectl relay` reads and controls the relay of a saved hive profile or named relay ([#24535](https://github.com/hivecommons/hive/issues/24535)) with only the installed `hivectl`: no hive checkout and no `just`. A name resolves to its instance directory, `~/.config/hive/instances/<name>` — the one `just contribute-hive-instance <name>` runs in — and every verb reads the PID record and `relay-status.json` there, asking docker or podman only for the container that record names.

```bash
hivectl relay start acme-opus               # launch under a detached supervisor; returns at the first status
hivectl relay start acme-opus --quota-reserve 25   # this run's quota reserve, over the saved one
hivectl relay start acme-opus --count 3     # keep 3 copies running: acme-opus, acme-opus.2, acme-opus.3
hivectl relay start acme-opus --count 3 --memory 6g   # at most 6 GiB for each copy it starts; running copies keep theirs
hivectl relay start acme-opus --quota-guard off   # take work even when quota is low or cannot be read
hivectl relay start acme-opus --auto-update # save the image auto-update choice for this relay (#28142)
hivectl relay status acme-opus              # one line: state, task and other held work, isolation, auto-update on if saved, hive
hivectl relay status acme-opus -o json      # the versioned status object
hivectl relay status acme-opus -o json --watch   # one JSON object per line, on every change
hivectl relay list                          # one status line for every running relay, copies included
hivectl relay logs acme-opus                # follow the logs of the relay and all its copies as one stream
hivectl relay stop acme-opus                # returns once the relay and its container have exited
hivectl relay drain acme-opus               # finish the current task, then take no new work
hivectl relay pause acme-opus               # freeze the current task's agent; take no new work
hivectl relay hand-back acme-opus           # give the current task back to the hive; stay connected
hivectl relay resume acme-opus              # undo a drain, pause or hand-back
hivectl relay permit acme-opus              # let a capped relay take one more new task
```

`relay start` launches the relay in the background under a detached `hivectl relay supervise <name>` process and returns once the relay has written its first status, with that status ([#24866](https://github.com/hivecommons/hive/issues/24866)). The supervisor owns the launch for the whole run, as a foreground `just contribute-hive-instance` does: the launcher's staging dirs, credential re-staging and sync-back, and container cleanup all run under it, and it exits only when the launcher has. It holds `relay-supervisor.lock` for its whole run (`start` takes the lock before it spawns the supervisor and hands it over, so two concurrent starts never launch one instance twice), records itself in `relay-supervisor.json` before it starts the launcher, and writes its own and the launcher's output to `relay-launch.log`, both in the instance directory. If the supervisor exits before the first status, or `--wait` (default 10m) runs out, `start` fails and prints the end of that log. Starting a relay that is already running, or already starting, waits for it and reports `changed: false`. `--quota-reserve N` (a whole percentage from 0 to 100) overrides the saved reserve for this run only; `relay status` reports it as `quota.reserve_percent`. `--auto-update` (or `--auto-update=false`) is not a per-run override but a saved choice ([#28142](https://github.com/hivecommons/hive/issues/28142)): it is written to profiles.yml for the saved hive or relay the name resolves to — a copy's base, so it reaches every copy — and applies from that start on, after restarts, and with a checkout's launcher and the built-in one alike. On a newer contributor image the relay finishes what it holds, takes nothing new, and restarts on the new image; a relay with no saved choice keeps reading `HIVE_RELAY_AUTO_UPDATE` from its launching environment. `relay status` reports the saved choice as `auto_update`, and the one-line form shows `auto-update on` while it is on.

The supervisor launches the relay with the launcher of a hive checkout when one resolves — the Justfile named by `$HIVE_JUSTFILE`, or the nearest one above the working directory, with `just` on `PATH` — and otherwise with hivectl's own built-in launcher, the hidden `hivectl relay launch <name>` ([#24866](https://github.com/hivecommons/hive/issues/24866)): a machine with only `hivectl` and a container runtime (docker or podman) starts a container relay with no checkout, no `just` and no node. The built-in launcher is the Go twin of the Justfile recipe's container branch: it projects the instance (`hivectl hives instance`), stages the backend's CLI config into ephemeral directories under `${XDG_CACHE_HOME:-$HOME/.cache}/hive/relay-stage` — a path under the home directory, so the bind mounts also exist for Docker Desktop's, podman machine's and Lima's VM on macOS — runs the contributor container from `$HIVE_CONTRIBUTOR_IMAGE` (default `ghcr.io/hivecommons/hive-contributor:candidate`) with the same mounts, env narrowing and resource limits — including the local-model-server endpoint rewrite and the #25178 gateway forwarder — streams its logs, and on exit runs the credential sync-backs and deletes every staging dir, the H6/CWE-668 boundary. The omp, agy and pi staging rules are not reimplemented in Go: the helper that owns each (`omp-backend.js`, `agy-backend.js`, `pi-backend.js`) ships in the contributor image and runs from it, as a one-shot `"$RUNTIME" run --rm <image> <helper>` against the host directories, with no network, no new privileges and every capability dropped; an image that predates the helper the selected backend needs fails the launch with a message naming the image and the helper, before anything is staged. The Claude login is the exception: the launcher itself writes the refresh-less copy (the `claudeAiOauth` block without `refreshToken`, atomically at mode 0600) and re-stages a newer host access token on its timer (#22412), in Go on the host, so the host's `.credentials.json`, and the refresh token it carries (#22403), is never mounted into any image. The omp credential sync-back (#7922) does run from the image, every `HIVE_OMP_CREDENTIAL_SYNC_SECONDS` and once at exit, and is the one helper that writes a host store: it mounts the host's `~/.omp` read-write and writes the selected provider's credential row back when the container's is newer, so the contributor image is trusted with the host's omp credential store on this path exactly as the contributor container already is with the staged copy. Under podman the timer pass runs with SELinux label separation disabled and unlabelled mounts, so it never relabels the staging tree the running container has mounted. krun and native (local) relays still need a hive checkout's launcher; the built-in one says so instead of approximating their preflights.

`relay list` prints the `relay status` line of every relay running on this machine: each saved hive and named relay, each copy started with `relay start --count`, and the relay of a plain `just contribute-hive`, shown as `(default)`. Stopped relays, and relays that are still starting, are left out. The relays `bin/clanker-run.sh` starts are the exception: they share the default config directory (`~/.config/hive`), one `HIVE_CONTRIBUTOR_INSTANCE=<role>-<n>` apiece, and a shared directory offers `relay list` only the first live pid record and the one status file every instance rewrites, so they appear as at most one `(default)` line, which can read `error (status_stale)`; `bin/clanker-run.sh --status` reports each of them. With `-o json` it prints one object with `schema` (`hive.relay.list/v1`) and `relays`, a list of the same objects `relay status -o json` prints. `just contribute-list` runs it from a checkout.

`relay stop` stops a relay started by `relay start` through its supervisor: it sends the supervisor SIGTERM, which passes it to the launcher, and returns once the supervisor has exited. The supervisor exits only when everything the launcher started has, so the launcher's cleanup, including removing its container, has finished; `just` itself dies of the signal while its recipe is still cleaning up. A supervisor that has not exited after 60 seconds is killed with its launcher. A container relay's next start also waits up to 30 seconds for a previous container of the same name to be removed. It then removes a stopped leftover (unless `HIVE_KEEP_CONTAINER=true`), and otherwise fails saying the name is still taken; it never removes a running container. `relay stop` then stops any relay still recorded, as below. It stops a container relay with its recorded runtime (a krun container is removed, since the stop signal never reaches the guest) and sends a native relay SIGTERM, then SIGKILL after 10 seconds, ending its tmux session. A native PID that no longer runs `contributor-relay` is never signaled. The relay's own shutdown drops its hub connection, which releases a task it held. Stopping a relay that is not running succeeds and reports `stopped`. `relay stop <name>` also stops every copy started with `relay start <name> --count`; `relay stop <name>.2` stops only that copy, and `relay stop <name> --only` stops `<name>` itself and leaves its copies running. Clients detect `--count` and `--only` with the `relay.copies` feature. A stopped copy's credential files are deleted from its instance directory, and its next start writes them again. No verb prints or takes a token.

`relay start <name> --count N` treats a drained copy by who asked for the drain ([#28143](https://github.com/hivecommons/hive/issues/28143)). Scaling up resumes the copies that are on their way out because an earlier, lower count drained them — rather than starting extra ones — and the command's warnings name each copy it puts back to work. A drain it did not ask for is never withdrawn: a copy drained by `relay drain`, or by the launcher's image update ([#26601](https://github.com/hivecommons/hive/issues/26601)), keeps running, takes no new work and still counts towards N, and the warnings name it as left drained, with the `relay resume` that puts it back. The drain request records who asked (`requested_by` in `relay-control.json`): `hivectl-start-count` for a count, `launcher-auto-update` for the launcher, and nothing for a person. A person's drain takes the request over from any asker the file names — an earlier count's or the launcher's — so a drain a person meant to keep is never left credited to a count; a count never takes a request over from anyone. Taking the launcher's request over disowns it: the launcher abandons the image-update restart it was waiting on until `relay resume` lifts the person's drain, and asks again then when the image is still newer. `hivectl mcp`'s `relay_start` preview names the copies a confirmed call would put back to work in `resumes`, and its result repeats them in `warnings`.

The Hives overlay of `hivectl tui --hives` stops a relay through this same control (in-process, the code `relay stop` runs), so the overlay's stop path needs no checkout and no `just` either. Starting a relay from the overlay still runs `just contribute-hive-instance <name>`; `relay start` is the checkout-free way to start one (#24535, #24866).

`relay drain` asks the running relay to stop asking for new work: its current task runs to completion, then it stays connected and idle until `relay resume`. It also starts none of the reviews of its own open pull requests that an interactive relay otherwise does after every fifth finished task; a review or parallel fix that is running ends normally, and while the relay still holds a task of any role, running or paused, `relay list` and `relay status` show it as `draining` and name the work. The request is `relay-control.json` in the instance directory, which the relay checks every 2 seconds, so it reaches native, container and krun relays alike without a new signal. It names the run it is meant for (the `pid` and `started_at` the relay wrote to `relay-status.json`), so a restarted relay is never drained by a request left for an earlier one. A work request the relay sent before the drain arrived can still be answered with one task. Resuming a relay that is not drained succeeds with `changed: false`. Draining a relay that is already drained succeeds with `changed: false` when the same asker holds the request; a person's drain takes a standing count's or launcher's request over instead — it writes a new request, with a new `requested_at`, and reports `changed: true` — while a count's drain never takes a request over from anyone. Draining a relay that is not running fails.

`relay pause` writes a `pause` request to the same file and returns once the relay reports its agent frozen (within 15 seconds). The relay stops the agent's processes (SIGSTOP on the pane's or headless child's process tree, not the pane's shell), stops its own progress lease and stall clocks, and takes no new work. It sends `task_paused`, so the hive keeps the lease, claim and issue hold up to its maximum hold (`contribute.pause_max_hold_s`, reported as the task's `hold_deadline`) and then releases the task as a hand-back; a reconnect re-states the pause. Time spent paused does not count against the relay's own task budgets (the absolute task deadline, and a headless run's ceiling and startup deadline). `relay resume` thaws the agent, sends `task_resumed` and the same task continues. A relay with no task is paused too and takes no new work. Pausing a paused relay succeeds with `changed: false`. A hive that does not advertise `task_pause_v1` (`contribute.pause_max_hold_s: 0`, or an older hub) would reclaim a frozen task as wedged and book a failure, so the relay refuses: the verb fails and the task keeps running, with reason `pause_unsupported`. A relay that cannot find its agent to freeze (the herdr pane host, or a CLI that already exited) fails the verb the same way, with reason `pause_agent_not_found`. A pause or hand-back that fails is withdrawn before the verb returns, so the relay takes work again and never acts on it later.

`relay status -o json` lists `hives`: each hive the relay serves with `pause_max_hold_s`, the longest that hive holds a paused task for the relay (`0` means it refuses pauses or is not connected). The hive sets it with `contribute.pause_max_hold_s` (default 3600, up to 4 hours), so an operator who needs a hold of 65 minutes or more raises that setting on the hive; a relay reads the value it advertises and never assumes 60 minutes. A relay that does not report the field is left out of the list. Clients detect this with the `relay.status_holds` feature (#24846 H12).

`relay status -o json` also lists `tasks`: every task the relay holds, keyed by `id`, each with `role` (`primary`, `parallel_fix` for a parallel fix session, or `review_round`), `hive`, `repo`, `number`, `started_at`, `state` (`running` or `paused`) and, while frozen, `paused_at` and `hold_deadline`. `task` stays the primary task, so existing readers are unaffected. A `review_round` is the review of its own open pull requests that an interactive relay starts by itself after every fifth finished task. It comes from no hive and covers several repositories, so it has no `hive`, `repo` or `number`, `task` stays `null` and `state` stays `idle` while it runs, unless the relay is drained: a drained relay holding one reports `draining` with `drain_requested` (see `relay drain`); `relay pause` freezes it, and `relay task` answers `task_not_found` for its id. A relay that does not report the table is shown with no `tasks`. Clients detect this with the `relay.status_tasks` feature (#24846 H13).

While `relay start` is still pulling the contributor image, `relay status -o json` carries `image_pull`: the `image`, `started_at` and, once it is known, `progress` with `layers_total`, `layers_done`, `bytes_total` and `bytes_done`. The counts are of the image's distinct layers and their compressed size; layers this machine already had count as done. `state` stays `stopped` until the relay runs, as before. The built-in launcher gets the counts by pulling through the container runtime's API (Docker's socket, or a `podman system service` it runs for the length of the pull) and the totals from the registry's manifest, which it reads without credentials; it then runs `docker pull` or `podman pull` as before, and that command decides whether the pull worked. `progress` is absent, never estimated, while nothing has been counted and whenever one of these is not possible: a private image, an image name without a registry host, a Docker context that is not a local socket, or podman on macOS. `bytes_done` can pause near the end while the runtime unpacks layers, can go down when the runtime retries a layer, and equal totals mean downloaded, not started. `image_pull` is gone when the pull ends. A relay launched from a checkout's Justfile does not report it. With `--watch`, each update (at most one a second) prints a line. Clients detect this with the `relay.status_image_pull` feature.

`relay hand-back` writes a `hand_back` request: the relay sends `task_release` (reason `contributor_hand_back`, capability `task_release_v1`), stops its agent as a revoke does, and stays connected without taking new work until `relay resume`. The hive books no failure and can offer the issue to someone else at once. The verb returns once the hive acknowledges with `task_released`, or after 15 seconds without failing; the status's `hand_back.state` says where it stands. A hive that is not connected or does not take the frame fails the verb and the relay keeps the task (reason `hand_back_unsupported`). Handing back again before a resume succeeds with `changed: false`.

With `-o json` (or `yaml`, `jsonl`), `start`, `stop`, `drain`, `pause`, `hand-back`, `resume` and `permit` print one [result object](#result-object-for-commands-that-change-state) whose `data` is the status below; `status` prints the status object itself.

`relay permit` (`relay.permit`) lets a relay started with `HIVE_MAX_NEW_TASKS` or `HIVE_FIX_ONLY` take one more new task without a restart. It writes `relay-permit.json` beside the control file (a file of its own, so it never replaces a drain, pause or hand-back), and returns once the relay reports the permit in the status's `batch.permit_id` (within 15 seconds). Each permit allows one task and permits do not outlive the run. A relay with no cap, or one older than this hivectl, has nothing to permit and the verb says so. A relay that is already waiting on a `ready` it sent while capped answers that first, so the new task can take a moment to arrive.

`relay intake <name> --stop|--resume [--hive <host>]...` (`relay.intake`, #24846 H9) stops the running relay taking new tasks without a restart and without touching `profiles.yml`. While stopped it asks the hive for nothing and declines whatever the hive pushes anyway, fix-pr rework included, for every hive or only the named ones (`--hive` takes a host or hive URL the relay serves and may repeat); a task already running continues. The relay's own review of its open pull requests is not started either, also when only one hive is named, because one review covers the pull requests of every hive. `--resume` lifts it and a restart also takes work again. The request is `relay-intake.json` beside `relay-control.json`, a file of its own, so it never replaces a drain, pause or hand-back; `relay status` reports it as `intake` while a stop is in force. Unlike `relay drain` it can be limited to one hive and it refuses rework. Resuming one hive while the whole relay is stopped is refused.

`relay task pause|resume|hand-back <name> <task-id>` (`relay.task_control`, #24846 H13) acts on one task by its id (the `task_id` of a row in `relay status -o json` `tasks`), leaving the relay's other tasks and its asking for work alone; the task is the relay's primary task or one of its parallel fix sessions. `pause` freezes that task's agent and sends `task_paused`, `resume` thaws it, and `hand-back` sends `task_release` so the hive can offer the task to another contributor. pause needs the hive to advertise `task_pause_v1` and hand-back `task_release_v1`; a hive without it is refused rather than left half-paused. The request is `relay-task-control.json` beside `relay-control.json` and the outcome is `task_control` in the status (`applied`, `sent`, `released`, `task_not_found`, `unsupported`, `agent_not_found`, `relay_pause_holds`). A pause set with `relay pause` is lifted with `relay resume`, not with `relay task resume`. A relay older than this hivectl ignores the request, and the verb says so after 15 seconds.

`relay task park|unpark <name> <task-id>` (`relay.task_park`, #24846 H14) lets a headless relay run a second task while the first waits. `park` freezes the primary task's agent, sends `task_park` (the hive must advertise `task_park_v1`), and on `task_parked` moves the task's per-task state into a parked record, frees the relay's one task slot and asks for work again; the new task works in its own checkout directory (`.hive-slot-N` under the workspace) so the parked agent's files are untouched. `unpark` needs a free slot: it sends `task_unpark`, and on `task_unparked` the relay thaws the agent and the task is the current task again. The verb waits up to 15 seconds for the hive's answer (outcomes `parked`, `unparked`, `slot_busy`, `task_not_found`, `unsupported`). Parked tasks appear in `relay status -o json` `tasks` with `state: parked`. Limits: headless mode only (an interactive pane is one session); the parked task stays on the hive's pause clock (`contribute.pause_max_hold_s`) and is released as a hand-back when it runs out; parked agents live in the relay's memory, so a relay restart or a hive reconnect ends them and the hive reassigns the task; `hand-back` on a parked task releases it. A hive or relay without `task_park_v1` is refused, never half-parked.

`relay status -o json` (and `yaml`) prints this object. Readers must ignore fields they do not know; fields are only ever added within a `schema` major version.

```json
{
  "schema": "hive.relay.status/v1",
  "name": "acme-opus",
  "hive": "https://acme.example",
  "state": "working",
  "isolation": { "runtime": "podman", "mode": "krun" },
  "task": { "id": "ct-1", "repo": "owner/repo", "number": 123, "started_at": "2026-12-16T10:05:00Z" },
  "updated_at": "2026-12-16T10:05:01Z"
}
```

| Field | Meaning |
| --- | --- |
| `state` | `working` (holds a task), `draining` (holds a task its saved scope no longer covers, or one it finishes after `relay drain`, or, after `relay drain`, a review round or parallel fix while it holds no primary task, and takes no new work), `paused` (after `relay pause`: its task's agent is frozen, or it holds no task, and it takes no new work), `held` (the quota guard or provider quota is holding new work), `idle`, `stopped` (no live relay), or `error` (a live relay whose status cannot be read). |
| `reason` | Why, when the state has one: `no_work`, `quota_held`, `quota_unmeasurable` (held because no quota reading is available), `budget_hold` (the relay's monthly cap is reached, see `hives relay edit --monthly-cap`), `login_expired` (the AI tool's or GitHub's login expired; `login` says which), `cli_not_ready`, `drained` (idle after `relay drain`, holding no task of any role; a drained relay that still holds a review round or parallel fix is `draining` with `drain_requested`), `drain_requested` (draining after `relay drain`), `pause_requested` (paused after `relay pause`), `pause_pending`, `pause_agent_not_found` or `pause_unsupported` (working: not frozen yet, not freezable, or the hive does not take a paused task), `handed_back` (idle after `relay hand-back`), `hand_back_pending` or `hand_back_unsupported` (still holding the task), `all_subscriptions_disabled`, `no_repositories_selected`; for `error`, `pid_record_unreadable`, `status_unavailable` (not written yet, or written to a rootless-Docker staging copy), `status_unreadable` or `status_stale` (left by an earlier run); `supervisor_dead` for a relay whose `relay start` supervisor died. |
| `drain_requested_by` | While `reason` is `drained` or `drain_requested`: who asked for the drain — whatever `requested_by` on the control file records, passed through as written: `hivectl-start-count` (an earlier `relay start --count` scaling down), `launcher-auto-update` (the launcher's image update), empty (a person's `relay drain`, or a request that names no asker), or any other asker that wrote one. Omitted otherwise ([#28143](https://github.com/hivecommons/hive/issues/28143)). |
| `isolation` | `runtime` is `docker`, `podman` or `native`; `mode` is the launcher's recorded mode (`krun`, `headless`, …) when it recorded one. |
| `auto_update` | The relay's saved launcher auto-update choice (#28142): `true` keeps its contributor image current (see `relay start --auto-update`). Reported for a stopped relay too; a relay with no saved choice reports `false` and keeps reading `HIVE_RELAY_AUTO_UPDATE` from its launching environment. |
| `login` | Which sign-in to renew, `ai_tool` or `github`, while `reason` is `login_expired`. Advertised as `relay.login_hold`; `github` appears only where `relay.login_hold_github` is also advertised; `quota_unmeasurable` is advertised as `relay.quota_unmeasurable`. |
| `supervisor` | For a relay started by `relay start`: the supervisor's `pid` and `state`, `running` or `dead`. A dead supervisor makes a live relay `error` and a stopped one `stopped`, both with reason `supervisor_dead`: the relay ran, or runs, without the supervisor's credential re-staging and cleanup. Omitted for any other launch. |
| `image_pull` | While a starting relay waits for its contributor image: `image`, `started_at` and, when known, `progress` (`layers_total`, `layers_done`, `bytes_total`, `bytes_done`). Omitted otherwise; advertised as `relay.status_image_pull`. |
| `quota` | The reading behind quota holds: `source` (`automatic`, `file` or `unprovisioned`), `left_percent` (the tightest remaining window) and `reserve_percent` (the reserve that triggers a hold). The percentages are `null` when there is no fresh reading. The relay updates it within about 7 seconds of a change in the reading, also while it is drained, held or idle. Omitted by relays that predate it; advertised as `relay.status_quota`. `state` is the reading's own state (`available`, `unknown`, `stale` or `unprovisioned`), and while `left_percent` is `null`, `cause` says why: `no_window_for_model` (the reading is good but no window applies to this model, and the relay takes work), `awaiting_first_reading`, `unreadable`, `stale`, `no_reading_source`, `guard_off`, or the publisher's own cause such as `no_credentials` or `timeout`. Treat a cause you do not know as "no reading". Both are omitted by relays that predate them; advertised as `relay.status_quota_cause`. |
| `task` | The current task, or `null`: `id`, `repo` (`owner/repo` on GitHub, else the relay's canonical repository ID), `number` and `started_at`, each omitted when the relay did not report it; `paused_at` and `hold_deadline` while it is paused (`hold_deadline` only when the hive said its maximum hold). |
| `hand_back` | While a `relay hand-back` request stands: `task_id`, `state` (`sent`, `released` once the hive acknowledged, `no_task`, or `unsupported`) and `released_at`. Omitted otherwise. |
| `batch` | The relay's task cap, omitted when it has none: `max_new_tasks` (`HIVE_MAX_NEW_TASKS`, 0 with only `HIVE_FIX_ONLY`), `effective_max_new_tasks` (with permits), `new_tasks` taken, `permits` granted and `fix_only` (true while it asks for no new work). |

`relay pause` and `relay hand-back` need a relay at least as new as this hivectl; an older relay ignores the request, and `pause` then fails after 15 seconds while the request stands until `relay resume`.

### mcp — manage your relays from an AI client

`hivectl mcp` is a Model Context Protocol server for the relays on your own computer. Your AI client starts it and talks to it over stdin and stdout; it opens no network port and needs no hive checkout. For Claude Code:

```bash
claude mcp add hive-relays -- hivectl mcp
```

`hivectl` must be on your `PATH`; otherwise give its full path.

The tools are generated from the `relay`, `hives` and `backends` commands: `relay_start` is `hivectl relay start`, and its inputs are that command's arguments and flags. So you can ask your AI client to:

- show which relays run, and what each one is doing;
- save a new relay for a hive, change its model, or delete it;
- start three copies of a saved relay, let a relay finish its task, or stop it.

A tool that ends work, can cost money, registers or deletes needs two calls. The first call changes nothing and returns the exact command, a warning and a confirm code. The second call runs it. A code works once, for ten minutes, for the same inputs. The code makes the AI client show you what it is about to do, but it cannot prove that you agreed, so leave your AI client's own permission prompts on for these tools.

`relay_start` waits 2 minutes for each relay unless you set `wait`. If it reports that a relay is still starting, ask again: relays that already run are left alone.

The server has the environment your AI client gave it, which can lack variables that only your shell sets. For one start, give `relay_start` the `quota_guard` and `memory` inputs instead of setting `HIVE_CONTRIBUTOR_QUOTA_GUARD` and `HIVE_CONTAINER_MEMORY`.

`relay_start` uses hivectl's built-in launcher, whatever folder your AI client is open in. To use a checkout's launcher (krun and native relays need one), set `HIVE_JUSTFILE` for the server: `claude mcp add hive-relays -e HIVE_JUSTFILE=/path/to/hive/Justfile -- hivectl mcp`.

Commands that handle a registration token (`hives export`, `import` and `reissue`) and logs are not offered, and no tool returns a registration token. The server does not start inside a hive agent or a contributor relay's container. To run a hive from an AI client, use the [admin MCP](admin-mcp.md) instead.

When you add a command to one of these groups, give it a line in `mcpClasses` in `src/pkg/hivectl/commands/mcp.go`, and a warning in `mcpWarnings` if it is `mcpConfirm`; a test fails without them.

### Contributor storage and adapter reference

These are serialized formats and implementation contracts, not setup steps. Use the contributor tasks above to change consent; do not edit the generated environment file behind the profile store.

#### Profile schema and identity

Profiles live in
`~/.config/hive/profiles.yml` (mode 0600), one named entry per hive:

```yaml
version: 1
active: acme
commons_strategy: ranked
profiles:
    - name: acme
      hub: wss://acme.hive.hivecommons.dev/contribute
      contributor_id: contrib_a1b2
      registration_token: <secret>
      session: review          # optional: HIVE_SESSION for this profile
      added_at: 2026-09-21T10:00:00Z
      selection:               # optional: absent preserves legacy unrestricted scope
        mode: selected         # selected | all-current
        repositories: [github/github.com/acme/component]
        include: [github/github.com/acme/personal-addition]
        exclude: [github/github.com/acme/excluded]
        membership_snapshot: [] # accepted membership for all-current
        follow_new_repositories: false
        sources: [ecosystem]
presets:                       # optional local review history, not an export
    - id: ecosystem
      source: https://ecosystem.example/hive-preset.yaml
      reviewed_revision: "2026-10-17"
      accepted_at: 2026-10-17T10:00:00Z
hubs:                          # optional: tracked hubs, no credentials
    - name: commons
      url: https://hub.example.org
      follow: "off"            # off | current | current-and-future-repos
      reviewed: []              # normalized Hive origins from the last review
```

Repository identities are lower-case `<forge>/<host>/<owner>/<name>` (forge:
`github`, `gitlab`, or `gitea`; nested GitLab namespaces are preserved).
`selected` uses `repositories`; `all-current` uses the saved
`membership_snapshot`, not live discovery. Personal `include` entries are added,
then canonical `exclude` entries win across scoped appearances. An explicit
empty selection means **no repositories**, not unrestricted. Future following
is off by default; recording it does not itself discover or accept new members.
Selection and review history stay in the local store, not profile bundles or
printed profile exports. Schema version remains 1.

#### Environment projection and legacy migration

`~/.config/hive/contributor.env` becomes a **generated projection** of that
file. The relay, `src/compose-contributor.yaml` and `just contribute-k8s` keep
reading the same `HIVE_HUB` / `HIVE_REGISTRATION_TOKEN` / `CONTRIBUTOR_ID`
lists they always have; the active/top-ranked hive is written first in each,
which is the hub the relay solicits from at startup (`activeHubIndex` 0 in
`bin/contributor-relay.js`). `HIVE_COMMONS_STRATEGY` is written alongside the
lists so the long-running relay can choose its next hive between tasks. Keys the
projection does not own —
`CONTRIBUTOR_USERNAME`, `AGENT_BACKEND`, `HIVE_LITELLM_ENDPOINT` — are carried
across rather than dropped, and the previous file is kept at
`contributor.env.bak`.

The projection also includes an aligned `HIVE_REPO_SCOPE` with one entry per
hub, in `HIVE_HUB` order and separated by `,`: `*` for a legacy profile,
otherwise that hub's sorted canonical repository IDs joined by `;`, with an
empty entry for no repositories. The whole value is wrapped in a literal pair
of single quotes so the separators survive `source`; the relay's env-file
parser strips them. For example, a legacy hub followed by a scoped hub with two
repositories projects as:

```sh
HIVE_REPO_SCOPE='*,github/github.com/hivecommons/hive;github/github.com/hivecommons/promptargs'
```

Readers must split on `,` first (aligned with `HIVE_HUB`) and only then on `;`
within one entry; splitting the whole value on `;` would merge hubs.
`HIVE_REPO_SCOPE_VERSION` is persisted as `repo_scope_version` and incremented
on every profile-store commit (including retries after projection failure).
These fields provide local state for the repository-scope protocol; they do
**not** by themselves enforce filtering on older relays/Hives. Scoped execution
requires the companion relay/Hive acknowledgement and admission work in
[#12570](https://github.com/hivecommons/hive/issues/12570). Operator admission,
trust and quota gates remain authoritative.

The first `hivectl hives` command (except the strictly read-only `hives tree`)
on a machine that still has the old positional `contributor.env` migrates it: entries are named after their hub
host, and the first hub in the legacy list stays active, so a running relay is
unaffected. Migration alone does not rewrite `contributor.env` — the
projection is written only when a command actually changes your hives. A
legacy file whose three lists disagree in length is **refused** rather than
guessed at, because pairing a token with the wrong hub points a live
credential at the wrong hive; fix the file (or re-run
`just contribute-setup`) and try again.

#### Staging adapter contract

`pkg/hivectl.NewStagedEdits` is the shared staging layer for the contribution
tree surfaces. It freezes the loaded profile revision and the hub/repository
discovery snapshots used by `BuildContributionTree`. Opening a session, editing
its tree, reviewing `Diff()`, and discarding unsaved edits perform no writes or
relay signals. The integrated TUI and Web tree adapters use this layer's diff and receipt.

`Diff()` counts subscription–repository pairs once per subscription and exposes cross-profile exclusion effects from `ProfileSet.RepositoryScopes()`. Apply uses `ProfileStore.CommitExpecting`, then `SignalRunningRelay`. A concurrent write yields `ErrStaleRevision`; the surfaces must require a fresh review rather than silently merge that stale diff. See [Apply receipts](#staged-contribution-edits-and-apply-receipts) for the operator-visible outcomes.

## Input and safety

- Write commands take `--file <path>` or `--stdin` (JSON or YAML).
- Destructive actions (`agent delete`, `knowledge delete`, `bead reset`,
  `governor agent-remove`, `skins rollback`) require `--yes`.
- Request bodies are capped at 1 MiB, measured on the JSON-encoded payload;
  oversized input is rejected before anything is sent.
- Tokens are read from an environment variable, never passed as a flag value.
