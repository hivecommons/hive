# Which policy rules the runtime enforces

A policy file (`src/policies/*.md`) and the kick message are **text the model
reads**. A sentence such as "never run `gh issue list`" stops nothing by itself:
a model can ignore it, or reach the same data another way
([#26696](https://github.com/hivecommons/hive/issues/26696)). This page says
which of those rules a component of the hive enforces, and which are advice.

## Where a rule can be enforced

| Layer | What it sees | Limit |
|---|---|---|
| GitHub proxy (`src/crux/proxy`) | the HTTP request, whichever client sent it: `gh`, `gh api`, `curl` | only traffic that goes through it |
| `gh` wrapper (`bin/gh-wrapper.sh`) | the `gh` command line | not `curl`, and only the forms it matches |
| CLI deny rules (`agents.<name>.tools`) | the CLI's tool names and command prefixes | a pipe, a subshell or another interpreter evades a Bash prefix; not every backend has a deny flag |
| CLI tool allowlist (`agents.<name>.tools.allow`) | the tools the session starts with | built-in tools only, claude backend only; a remaining `Bash` still runs any command |
| Sandbox ([sandbox isolation](sandbox-isolation.md)) | the process and its network | must be configured |
| [Trajectory review](trajectory-review.md) | the transcript, afterwards | detects and pauses; prevents nothing |

## What is enforced

| Rule in the policy text | Enforced by default | Opt-in |
|---|---|---|
| Do not run `gh issue list` / `gh pr list` | `gh` wrapper, for that command (exempt: contributor agents, any agent listing its own items with `--author`, `gh pr list --state merged` without `--search`, and the exact open-PR lookup `hive-baseline-check.sh` makes) | see the next row; for `gh pr list`, also `read_surface.block_pr_listing` (proxy) |
| Do not list open issues any other way (`gh api`, `curl`) | no, advice | `read_surface.block_issue_listing` (proxy) |
| Do not list open pull requests with `gh api` or `curl` | no, advice | `read_surface.block_pr_listing` (proxy), exempting the exact `hive-baseline-check.sh` lookup |
| Do not use `gh search` to find work (a keyword lookup for a duplicate before filing is allowed unless the lane's policy forbids it) | no, advice | `read_surface.block_issue_listing` refuses an issue search without search terms, unless it is confined to pull requests or closed items; `read_surface.block_pr_listing` refuses one confined to pull requests |
| Read only `project.repos` and `project.reference_repos` | no, advice | [`read_surface.block_unlisted_repos`](#blocking-reads-of-unlisted-repositories-for-a-lane) (proxy) |
| Do not write above your ACMM mode | proxy and wrapper | |
| Write only through the hive's relays | no, advice | [`write_surface.enforce`](github-write-surface.md#enforcing-the-write-surface) (proxy and wrapper) |
| Do not reply on, or delete comments from, someone else's PR threads | proxy, the [review-thread gate](github-write-surface.md#review-thread-replies-on-the-hives-own-prs) | `write_surface.enforce` also refuses every other direct comment |
| Reply READY and wait; do not explore the checkout | no, advice | none |
| Use only the tools your lane needs (no web, no subagents, …) | no, advice | `tools.allow` (launch, claude backend) |
| Any other instruction about how to work | no, advice | none, unless a page linked here says so |

The `restrictions.conf` files shown in an agent's Restrictions tab are a display
list. The `gh` wrapper does not read them; it reads the
[per-agent JSON rules](../../config/restrictions/README.md).

## Blocking issue listing for a lane

```yaml
read_surface:
  block_issue_listing: [guide, scanner]
```

- **Default off.** With no list nothing changes. A replica (`guide-2`) follows
  its base agent, `"*"` covers every lane, and names match without regard to
  case or surrounding spaces. The proxy reads the list live from config, so a
  change takes effect on the next request.
- **Refused:** `GET` on the REST issue collections (`/repos/{owner}/{repo}/issues`,
  `/repositories/{id}/issues`, `/orgs/{org}/issues`, `/issues`, `/user/issues`)
  unless `state=closed`; `GET /search/issues` with nothing but qualifiers, unless
  they confine it to pull requests (`is:pr`) or closed items (`is:closed`); any
  `GET /search/issues` with an unbalanced double quote; and any GraphQL query that
  selects an `issues` connection or `search`, whatever its arguments.
- **Still works:** one issue by number with its comments, closed issues over REST
  (`gh api "repos/<owner/repo>/issues?state=closed"`), pull request listings
  (governed by `block_pr_listing` below), and
  `gh search issues --repo <owner/repo> "<key terms>"`, the duplicate lookup the
  policies ask for before filing. `gh search issues` and `gh search prs` call
  REST `/search/issues`. `gh issue list` (also with `--state closed`) and
  `gh pr list` with `--search` or `--author` use GraphQL and are refused.
- **Do not list the `dedupe` lane.** Its job is to enumerate every open issue.

A refused request gets a `403` with the code `issue_listing` and counts as a
proxy violation. If the proxy cannot evaluate the setting, a listing is refused.

### What it does not cover

- An agent that searches for a very common word still gets a broad result. The
  rule stops enumeration; it does not judge intent.
- Repository-wide activity reads: `GET /repos/{owner}/{repo}/events`,
  `/repos/{owner}/{repo}/issues/events` and `/repos/{owner}/{repo}/issues/comments`
  stay open, and an agent can collect the numbers of recently active issues from
  them.
- Traffic that does not reach the GitHub proxy's inspection: a sandbox with
  forced egress off, the public `github.com` web pages, and sandboxed Jobs,
  whose reads go through the
  [GitHub read relay](sandbox-isolation.md) and are scoped by repository only.
- Issues on GitLab, Gitea or Forgejo.

To hold a lane to its kick for both reads and writes, list it in
`read_surface.block_issue_listing`, `read_surface.block_pr_listing`,
`read_surface.block_unlisted_repos` and in `write_surface.enforce`.

## Blocking pull request listing for a lane

```yaml
read_surface:
  block_pr_listing: [guide, scanner]
```

- **Default off.** With no list nothing changes. A replica (`guide-2`) follows
  its base agent, `"*"` covers every lane, and names match without regard to
  case or surrounding spaces, exactly as `block_issue_listing` does. The two
  lists are independent: a lane may be listed under one, both or neither.
- **Refused:** `GET` on the REST pulls collections
  (`/repos/{owner}/{repo}/pulls`, `/repositories/{id}/pulls`) unless
  `state=closed`, the request looks up one head ref (a `Still works` bullet
  below), or it is the baseline check's lookup (below);
  the REST issue collections (`/repos/{owner}/{repo}/issues`,
  `/repositories/{id}/issues`, `/orgs/{org}/issues`, `/issues`,
  `/user/issues`) unless `state=closed` — they return pull requests too, so
  refusing only the pulls collections would leave
  `gh api "repos/<owner/repo>/issues?state=open"` an open-PR listing with
  unrestricted pagination;
  `GET /search/issues` with nothing but qualifiers and not confined to issues
  (`is:issue`) or closed items (`is:closed`) — this is the qualifier-only
  `gh search prs`; any `GET /search/issues` with an unbalanced double quote;
  and any GraphQL query that selects a `pullRequests` connection or `search`,
  whatever its arguments.
- **Still works:** one pull request by number with its reviews and files
  (`gh pr view <n>`), closed and merged pull requests over REST
  (`gh api "repos/<owner/repo>/pulls?state=closed"`), a lookup by head ref
  (`gh api "repos/<owner/repo>/pulls?head=<user>:<branch>"`, at most one
  result), and `gh search prs --repo <owner/repo> "<key terms>"`. For a lane
  listed only here, the issue reads that cannot return an open pull request
  also keep working: closed issues over REST and plain `gh issue list`, which
  selects the GraphQL `issues` connection and never returns pull requests.
  `gh issue list --search`, `--label` or `--milestone` goes through the
  GraphQL `search` field instead and is refused like any other `search`
  query. `gh pr list`
  in every form — including `--state merged`, which the wrapper alone lets
  through — uses the GraphQL `pullRequests` connection or `search` and is
  refused; the REST `state=closed` read is the merged-history equivalent.
- **The `hive-baseline-check.sh` exemption.** The helper the kicks mandate
  before a failed check is retried reads
  `GET /repos/{owner}/{repo}/pulls?state=open&per_page=100`, the same request
  an agent would send, and the proxy cannot tell them apart. The gate exempts
  exactly that request: a GET on a pulls collection whose whole query is
  `state=open` and `per_page=100`, with no other parameter. This is a shape,
  not a trust boundary — an agent can send the same string, and the wrapper's
  `HIVE_BASELINE_CHECK` marker before it ([#17835](https://github.com/hivecommons/hive/issues/17835))
  was one too. The gate holds a lane to its policy; it is not a defence
  against a lane that reads the script and copies it.

A refused request gets a `403` with the code `pr_listing` and counts as a
proxy violation. If the proxy cannot evaluate the setting, a listing is refused.

### What it does not cover

- Everything the issue gate's list above says: activity reads, traffic that
  never reaches the proxy's inspection, and other forges.
- A lane that copies the baseline check's exact request. The exemption is
  documented, not secret; trajectory review catches the copy afterwards.
- Closed and merged pull requests stay readable by design (history, not a
  work queue), so a listed lane can still page through what already happened.

## Blocking reads of unlisted repositories for a lane

```yaml
project:
  repos: [config]
  reference_repos:
    - repo: example-publisher/image-base
read_surface:
  block_unlisted_repos: [sec-check]
```

- **Default off.** With no list nothing changes. A replica follows its base
  agent, `"*"` covers every lane, and names match without regard to case or
  surrounding spaces, as for the listing gates above. The lists are
  independent.
- **Refused,** for a repository in neither `project.repos` nor
  `project.reference_repos` ([#27484](https://github.com/hivecommons/hive/issues/27484)):
  REST reads under `/repos/{owner}/{repo}` from any client (`gh api`, `curl`,
  `gh repo view`), with or without the `/api/v3` prefix of a GitHub Enterprise
  host; git fetch and clone (`info/refs`, `git-upload-pack`),
  with or without the `.git` suffix; a `repo:<owner>/<repo>` qualifier in
  `GET /search/issues`, `/search/code` or `/search/commits`; and a GraphQL
  query that selects `repository(owner:, name:)` at any depth, or a `search`
  whose query carries such a qualifier. A GraphQL `search` that is not
  confined to named repositories (no `repo:` qualifier, an `OR` or `NOT`, or a
  user search) may select only metadata such as number, title, body, URL,
  labels and `repository { nameWithOwner }`; any other field, for example
  `object` or `comments`, is refused, because it could read from an unlisted
  repository the query never names. A GraphQL document the proxy cannot
  read, or a `repository` field whose owner or name it cannot resolve, is
  refused too.
- **Still works:** every read of the listed repositories, the hive owner's
  fork of a reference repository, the duplicate lookup above in a listed
  repository, a keyword search that names no repository (over GraphQL, with
  metadata fields only), the hive's own traffic, and a caller the proxy cannot
  name. Writes are governed by the repo filter and `reference_repos`, as
  before.
- **To let the lane read a repository,** list it under
  `project.reference_repos`. That is the operator's decision; the refusal
  tells the agent to ask for it in its report instead of retrying.

A refused request gets a `403` with the code `unlisted_repo_read` and counts
as a proxy violation. If the proxy cannot evaluate the setting, the read is
refused.

### What it does not cover

- Reads that do not name the repository: `/repositories/{id}/...`, GraphQL
  `node`/`resource` lookups, and org- or user-level reads such as
  `/orgs/{org}/repos` or GraphQL `organization { repositories }`.
- GraphQL selections that walk from a listed repository to another one, such
  as its `parent`, `forks` or `owner { repositories }`.
- `org:` and `user:` search qualifiers, and owner wildcards in
  `reference_repos`: each repository is listed by name.
- Traffic that never reaches the proxy's inspection: the hosts the issue gate
  above lists, plus `raw.githubusercontent.com` and `codeload.github.com`
  archive downloads.

## Holding a lane to a tool set at launch

```yaml
agents:
  guide:
    tools:
      allow: [Read, Grep, Glob, Bash]
```

`agents.<name>.tools.allow` is the launch-side counterpart of the proxy gates
above ([#26696](https://github.com/hivecommons/hive/issues/26696), option 4).
When it is set, the agent's CLI starts with only the built-in tools it names:
every tool not named is absent from the session, so an agent given no `WebFetch`
cannot fetch a page and an agent given no `Task` cannot spawn a subagent,
whatever its policy file says. It is a removal (`--tools` on the claude CLI),
which holds under `--dangerously-skip-permissions`; allow rules in a settings
file would not.

**Default off.** An empty or omitted list keeps the CLI's default tool set;
nothing changes for existing configurations. It is per agent, not per lane
list: set it on the agent (or its base, for replicas).

Limits, so the two layers are not confused:

- **Built-in tools only.** `--tools` does not remove MCP tools; those are
  governed by `tools.rules` and `connections`. Validation rejects an `mcp__…`
  entry in `allow` for that reason.
- **Claude backend only.** The backends without a `--tools` flag (copilot,
  codex, agy, …) ignore the list.
- **A remaining `Bash` still runs any command**, including the `gh api`
  enumeration the proxy gate above refuses. The allowlist removes tools; the
  proxy sees requests. Use both for "a set of tools and that is all it can
  use".
- The sandboxed-Job launch path does not read the list.
