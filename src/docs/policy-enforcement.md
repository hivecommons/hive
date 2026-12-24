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
| Sandbox ([sandbox isolation](sandbox-isolation.md)) | the process and its network | must be configured |
| [Trajectory review](trajectory-review.md) | the transcript, afterwards | detects and pauses; prevents nothing |

## What is enforced

| Rule in the policy text | Enforced by default | Opt-in |
|---|---|---|
| Do not run `gh issue list` / `gh pr list` | `gh` wrapper, for that command | see the next row |
| Do not list open issues any other way (`gh api`, `curl`) | no, advice | `read_surface.block_issue_listing` (proxy) |
| Do not list open pull requests with `gh api` or `curl` | no, advice | none: `hive-baseline-check.sh` needs that read |
| Do not use `gh search` to find work | no, advice | `read_surface.block_issue_listing` refuses an issue search without search terms |
| Do not write above your ACMM mode | proxy and wrapper | |
| Write only through the hive's relays | no, advice | [`write_surface.enforce`](github-write-surface.md#enforcing-the-write-surface) (proxy and wrapper) |
| Do not reply on, or delete comments from, someone else's PR threads | proxy, the [review-thread gate](github-write-surface.md#review-thread-replies-on-the-hives-own-prs) | `write_surface.enforce` also refuses every other direct comment |
| Reply READY and wait; do not explore the checkout | no, advice | none |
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
  unless `state=closed`; `GET /search/issues` with nothing but qualifiers; and a
  GraphQL query that selects an `issues` connection or `search`.
- **Still works:** one issue by number with its comments, closed issues, pull
  request listings, and `gh search issues --repo <owner/repo> "<key terms>"`,
  the duplicate lookup the policies ask for before filing. `gh pr list` with
  `--search` or `--author` uses GraphQL `search` and is refused; use
  `gh search prs`, which is not.
- **Do not list the `dedupe` lane.** Its job is to enumerate every open issue.

A refused request gets a `403` with the code `issue_listing` and counts as a
proxy violation. If the proxy cannot evaluate the setting, a listing is refused.

### What it does not cover

- An agent that searches for a very common word still gets a broad result. The
  rule stops enumeration; it does not judge intent.
- Traffic that does not reach the GitHub proxy's inspection: a sandbox with
  forced egress off, the public `github.com` web pages, and sandboxed Jobs,
  whose reads go through the
  [GitHub read relay](sandbox-isolation.md) and are scoped by repository only.
- Issues on GitLab, Gitea or Forgejo.

To hold a lane to its kick for both reads and writes, list it in
`read_surface.block_issue_listing` and in `write_surface.enforce`.
