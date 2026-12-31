# Forges: GitLab, Gitea and Forgejo

## Audience

This page is for teams whose code lives on GitLab, Gitea or Forgejo and who want to know what Hive does with those forges today. It sits next to the [work source providers](work-source-providers.md) page: a **work source** (tracker) tells Hive what work exists; a **forge** is where the repositories, branches and change requests live. It is written from v5 code.

**Short answer:** GitHub.com and GitHub Enterprise are the only forges a hive can fully run against. A hive whose repositories are all on GitLab, Gitea or Forgejo now boots without GitHub credentials and finds its work: the governor lists each repository's open issues and change requests through the forge adapter (see [Work discovery on a forge-only hive](#work-discovery-on-a-forge-only-hive)). How much of the rest of the loop works differs per forge, as the [Supported operations](#supported-operations) matrix and the [Gaps](#gaps) list say. Forgejo is furthest along: on a forge-only hive, agents clone, push and open pull requests there, the automerge sweep merges (see [Forgejo](forgejo.md)), and work discovery carries issue claim facts (the relay's `hive/claimed-by-*` labels and assignees) plus closing-keyword PR linkage, so issues walk the stage ladder. Setup and the full list of reasons are on [Forge setup: GitLab, Gitea, and Forgejo](../forge-app-setup.md); the remaining work is tracked in [#22066](https://github.com/hivecommons/hive/issues/22066), and what "complete hive operation" would have to prove on each forge is the [forge readiness bar](../forge-readiness.md).

## Trackers and forges are separate settings

| Setting | Chooses | Values | Page |
| --- | --- | --- | --- |
| `governor.work_source.type` | Where the governor reads work items | `github` (default), `github_projects`, `linear`, `jira` | [Work sources](../work-sources.md) |
| `project.forge` | Which forge adapter the hive's repositories use | `github` (default), `gitlab`, `gitea`, `forgejo` | This page |
| `project.repo_policies[].forge`, `forge_url` | A different forge for one repository | same values; `forge_url` is a bare instance root | This page |

`project.forge` sets the forge for every repository in `project.repos`. A `project.repo_policies[]` entry can move one repository to another forge with `forge`, and to a different URL with `forge_url`, which defaults to `gitlab.gitlab_url` / `gitea.gitea_url` / `forgejo.forgejo_url`. A `forge_url` must be on the same host and port as its forge block's URL, because the block's token is only sent to that host. A mismatch fails config load. For `gitlab` the block URL defaults to `https://gitlab.com`. A `gitea` or `forgejo` block with no URL of its own is not checked. Unlike `project.forge`, the per-repo keys are validated at load. See [the setup page](../forge-app-setup.md#the-configuration-surface-that-exists). `gitea` and `forgejo` are separate kinds with separate config blocks. They share one REST client today because the two APIs match for the calls Hive makes, and a call that differs can change in one kind without touching the other, as [#19493](https://github.com/hivecommons/hive/issues/19493) describes. Not every seam serves every kind: the pull request, review and CI reads (`forge.ReadAPI`) and the `hive-gh` read relay serve `gitea` repositories too, through the REST client the two kinds share; the automerge and close-on-merge sweeps (`forge.SweepAPI`) and the clone relay serve `forgejo` (and, for the sweeps, `gitlab`) repositories only. Git clone and push and the egress-proxy host registration serve `gitea` repositories too. The remaining Gitea parity work is [#22079](https://github.com/hivecommons/hive/issues/22079). Do not confuse it with `github.forge`, which names a GitHub host for the GitHub App; see [the setup page](../forge-app-setup.md#do-not-confuse-projectforge-with-githubforge).

## Configuration

```yaml
project:
  forge: gitlab        # "github" (default) | "gitlab" | "gitea" | "forgejo"

gitlab:
  gitlab_url: https://gitlab.example.com   # default https://gitlab.com
  token_env: GITLAB_TOKEN                  # env var NAME, never the token

gitea:
  gitea_url: https://gitea.example.com        # no default; required for Gitea
  token_env: GITEA_TOKEN                   # env var NAME, never the token

forgejo:
  forgejo_url: https://codeberg.org        # no default; required for Forgejo
  token_env: FORGEJO_TOKEN                 # env var NAME, never the token
```

One repository on a different forge from the rest:

```yaml
project:
  repo_policies:
    - repo: mirror
      forge: gitea
      forge_url: https://codeberg.org      # bare instance root
```

| Key | Default | Notes |
| --- | --- | --- |
| `gitlab.gitlab_url` | `https://gitlab.com` | Instance root. The adapter appends `/api/v4`. |
| `gitlab.token_env` | `GITLAB_TOKEN` | Sent as the `PRIVATE-TOKEN` header. |
| `gitlab.token_file` | none | A file holding the token. See below. |
| `gitea.gitea_url` | none | Instance root. The adapter appends `/api/v1`. Without it the adapter cannot be built and the governor falls back to the GitHub client with a warning. |
| `gitea.token_env` | `GITEA_TOKEN` | Sent as `Authorization: token <TOKEN>`. |
| `gitea.token_file` | none | A file holding the token. See below. |
| `forgejo.forgejo_url` | none | Instance root. The adapter appends `/api/v1`. Same fallback as Gitea when unset. |
| `forgejo.token_env` | `FORGEJO_TOKEN` | Sent as `Authorization: token <TOKEN>`. |
| `forgejo.token_file` | none | A file holding the token. See below. |
| `forgejo.login` | none | The hive's own Forgejo username. Optional: lets the close-on-merge sweep use it when the `GET /user` lookup fails with 403, as it does for a repository-limited token ([#19994](https://github.com/hivecommons/hive/issues/19994)). It must be the token's own user, and it is trusted only with write on the repository. For a non-admin token that check fails for any other user; for an admin token it does not, so a wrong login there is not caught. |
| `gitlab.oauth_client_id` | none | The GitLab OAuth application's client id for dashboard sign-in. Set it (and the client secret) and a `project.forge: gitlab` hive offers "Sign in with GitLab" instead of the GitHub device flow ([#22087](https://github.com/hivecommons/hive/issues/22087)). |
| `gitlab.oauth_client_secret_env` | `GITLAB_OAUTH_CLIENT_SECRET` | The env var holding that application's client secret. |
| `gitlab.webhook_secret_env` | `GITLAB_WEBHOOK_SECRET` | The env var holding the shared secret GitLab sends in `X-Gitlab-Token` on webhook deliveries. |
| `gitea.oauth_client_id` | none | The Gitea OAuth application's client id for dashboard sign-in, as `gitlab.oauth_client_id`. |
| `gitea.oauth_client_secret_env` | `GITEA_OAUTH_CLIENT_SECRET` | The env var holding that application's client secret. |
| `gitea.webhook_secret_env` | `GITEA_WEBHOOK_SECRET` | The env var holding the secret Gitea HMAC-signs webhook deliveries with (`X-Gitea-Signature`). |

Each block reads its token the same way. When `token_file` is set, hive reads the token from that file and ignores the env var. The path must be absolute and under `/secrets` or `/data/secrets`, like other secret files in hive. The file is read each time the token is needed, so a rotated file takes effect on the next tick. A path outside those directories, an unreadable file, or an empty file is an error, and no request is sent. This includes the token git clone and push use on a Forgejo repo when `forgejo.integration` is unset, and on every Gitea repo. With no `token_file`, hive reads the env var as before.

The keys and defaults come from `GitLabConfig`, `GiteaConfig` and `ForgejoConfig` in `src/pkg/config/config.go`. The adapter is built per governor cycle in `src/cmd/hive/forgewire.go`, so a config reload takes effect on the next tick. An unknown `project.forge` value also falls back to the GitHub client and logs a warning.

## Webhooks and dashboard sign-in

A GitLab or Gitea hive can receive webhooks and offer its forge's own sign-in ([#22087](https://github.com/hivecommons/hive/issues/22087)):

- **Webhooks.** Point a GitLab or Gitea webhook at `https://<your-hive>/api/webhook/gitlab` or `/api/webhook/gitea` and set the matching secret env var (`GITLAB_WEBHOOK_SECRET` for the token GitLab sends in `X-Gitlab-Token`, `GITEA_WEBHOOK_SECRET` for the HMAC Gitea signs with). A verified delivery for a repo the hive manages wakes the governor within the wake debounce, like a GitHub delivery; without webhooks the hive polls. The receiver fails closed with `503` when no secret is set.
- **Sign-in.** With `gitlab.oauth_client_id` (or `gitea.oauth_client_id`) and the client secret env var set, the dashboard's sign-in page offers "Sign in with GitLab"/"Sign in with Gitea": an OAuth redirect whose callback resolves the contributor's identity and mints the same per-user session the GitHub device flow does, allowlist and all. The token is used only to prove identity and is never stored.

The egress proxy registers every GitLab, Gitea and Forgejo host the config resolves a repository to, so an agent's direct API calls to it are mode-enforced and the direct MR/PR create and merge operations are hard-denied for every mode.

## Supported operations

The neutral interface is `forge.Forge` in `src/pkg/forge/forge.go`. Merging is a separate, optional `forge.Merger` interface.

| Operation | GitHub | GitLab | Gitea | Forgejo |
| --- | --- | --- | --- | --- |
| `GetRepo`, `ListOpenIssues`, `ListOpenChangeRequests` | Yes | Yes | Yes | Yes |
| `CreateIssueComment`, `AddLabels`, `RemoveLabel` | Yes | Yes | Yes | Yes |
| `SetHold` (the `hold` label gate) | Yes | Yes | Yes | Yes |
| `Merge` (`forge.Merger`) | Yes: a hold gate and an optional head-SHA guard, then the GitHub client's merge. GitHub merges in production call the GitHub client directly | Yes: accepts the MR with `merge`, `squash` or `rebase` (rebase, then merge), an optional head-SHA guard and branch removal | Yes: with a hold gate, a changes-requested review gate and an optional head-SHA guard | As Gitea, run against a real Forgejo by the nightly smoke workflow |
| `CreateIssue` (`forge.IssueCreator`) | Yes | Yes: the labels go with the create and GitLab makes the ones the project does not have yet; the dashboard's Hive News RFC publishing files through it | Yes: the issue is created, then its labels are added by name | As Gitea |
| `FindIssueByMarker` (`forge.IssueFinder`) | Yes | No, so the paired `forge.IssueSeam` is not satisfiable on GitLab | Yes | Yes |
| `CreateChangeRequest` (`forge.ChangeRequestCreator`) | No: GitHub opens pull requests through the GitHub client | No | Yes: reuses an open pull request from the same head, and resolves an empty base to the default branch | As Gitea |
| Pull request, review, comment, commit status and Actions job reads (`forge.ReadAPI`) | No: the GitHub client reads them | Yes | Yes: the same read code as Forgejo, on the shared REST client ([#22079](https://github.com/hivecommons/hive/issues/22079)) | Yes |
| Automerge and close-on-merge sweep reads (`forge.SweepAPI`) | No: the GitHub sweeps use the GitHub client | No | No | Yes |

The GitLab merge maps forge errors onto shared ones: an MR with the `hold` label returns `ErrHoldActive`; HTTP 405 returns `ErrNotMergeable`; 406 returns `ErrAlreadyMerged`; 409 returns `ErrConflict`. Two production callers merge through `forge.Merger`. The Forgejo automerge sweep merges an eligible pull request through it (`src/pkg/forgesweep/forgesweep.go`). The merge relay of a mixed hive sends a merge request for a GitLab, Gitea or Forgejo repository to that forge's adapter, after the same merge-eligible check as on GitHub (`forgeMergeSelector` in `src/cmd/hive/forgewire.go`). A forge-only hive's request relay does not serve merge requests yet ([#22074](https://github.com/hivecommons/hive/issues/22074)). Moving the merge gate, and PR stages for Gitea and GitLab, onto `pkg/forge` is [#22086](https://github.com/hivecommons/hive/issues/22086).

## What runs through the adapter today

Two governor writes take their writer from `project.forge` instead of the GitHub client:

- the **escalation sweep**, which posts the evidence comment and the `needs-human` label on a stuck PR;
- the **hold guard**, which posts the drift comment and re-applies the `hold` label when a held PR's head moves.

Both are fed by the governor's enumeration. On a forge-only hive that enumeration runs through the forge adapter, so these writes reach the forge.

Other callers build an adapter too, each described in its own section: [work discovery](#work-discovery-on-a-forge-only-hive), the [forge request relay](#agent-requests-on-a-forge-only-hive) and the mixed-hive merge relay ([Supported operations](#supported-operations)). On Forgejo the read and clone relays and the automerge and close-on-merge sweeps do as well; see [Forgejo](forgejo.md).

## Work discovery on a forge-only hive

When `project.forge` is `gitlab`, `gitea` or `forgejo` and no `project.repo_policies[]` entry puts a repository on GitHub, the governor cycle enumerates through `pkg/forge` instead of `github.Client.EnumerateActionable` ([#19669](https://github.com/hivecommons/hive/issues/19669)). The code is `src/cmd/hive/forge_enumerate.go`.

- Each repository in `project.repos` that is not paused is listed with `ListOpenIssues` and `ListOpenChangeRequests`.
- The items fill the same actionable snapshot a GitHub hive builds, so the queue, kicks and dashboard read them the same way.
- Held items (the `hold` labels, the hive's pause label and the sentinel label) go to the hold list. Exempt labels, the hard-suppress labels and `project.issue_filter` are applied as on GitHub. Draft change requests are not offered.
- Reporter trust fails closed. The forge list payload has no author association, so only `reporter_trust.trusted_logins` can trust an author. Any other author's issue needs one of the `untrusted_require_labels`.
- Every issue author is treated as a person, so the injection scan and clarity gate judge the text.
- A repository whose listing fails is marked stale. If every repository fails, the cycle keeps its previous snapshot.
- The cycle runs with no GitHub client, even when one is configured. On Forgejo, each pull request's CI status and mergeability come from the forge: the combined commit status at its head and Forgejo's conflict check ([#20364](https://github.com/hivecommons/hive/issues/20364)). On GitLab and Gitea they stay unknown, which the merge classifier fails closed on. Review signals and dependency links are GitHub enrichments, so they stay unknown on every forge.

A hive with every repository on GitHub keeps the GitHub enumeration unchanged.

A mixed hive has repositories on GitHub and at least one on GitLab, Gitea or Forgejo ([#19703](https://github.com/hivecommons/hive/issues/19703)). It enumerates through the GitHub client first. The GitHub result's share for each non-GitHub repository is then dropped: its items, counts, patches and stale mark. Each such repository that is not paused is then listed through its forge adapter with the gates above, and the result is merged in.

- If a forge listing fails, that repository is marked stale with a zero count, and the GitHub share of the pass is kept.
- If the GitHub enumeration itself fails, the cycle keeps its previous snapshot, as on a GitHub hive.
- The GitHub CI status and workflow approval enrichment run only on PRs that live on GitHub. A Forgejo pull request gets its CI status and mergeability from Forgejo, as above. A change request on GitLab or Gitea keeps them unknown.

Agent PR and issue requests for a non-GitHub repository in a mixed hive still go to the GitHub relays ([#22084](https://github.com/hivecommons/hive/issues/22084)). A merge request is the exception: the merge relay sends it to the repository's forge, as [Supported operations](#supported-operations) says. Agents still reach their forge through the `gh` CLI wrapper, not through `pkg/forge`. [Why: the agent execution path is GitHub-only](../forge-app-setup.md#why-the-agent-execution-path-is-github-only) explains this.

## Agent requests on a forge-only hive

Agents do not write to a forge directly. They drop a request file (`hive-open-pr`, or an issue, comment or label request), and a hive relay makes the write. On a GitHub hive those relays run on the GitHub client. On a forge-only hive, the forge request relay serves the same request directories through `pkg/forge` ([#19670](https://github.com/hivecommons/hive/issues/19670)). The code is `src/cmd/hive/forge_request_relay.go`.

- Each request is authorized by the same agent-manager gate as on GitHub. The file's owner must be the agent it names, and the agent must be allowed the write at the hive's ACMM level. With no authorizer, every request is denied.
- The repository must be in `project.repos`, on a non-GitHub forge, not paused and in the agent's scope.
- Every pull request opened this way carries the ready-for-review gate label, so a person releases it. The GitHub relay's self-authorization, reporter-trust and duplicate-claim checks read GitHub data and are not ported, so the label holds the pull request in their place. On a Forgejo repository an approving verdict also releases it: when the newest verdict recorded for the pull request's exact head is an approve that deems it merge eligible, the eval cycle removes the label from the change request the relay opened ([#25938](https://github.com/hivecommons/hive/issues/25938)). A retried request for the same head returns the open pull request.
- An issue request files the issue with the agent's origin label. A comment request posts the comment. A label request adds and removes labels. No request may set or clear a hive-controlled label: the hold and gate labels, `approved-direction`, `needs-human`, `blocked`, the auto-merge label, `hive/*` and `stage/*`.
- A forge 4xx other than 408 or 429 is final. Other failures are retried a few times.
- Results are written next to the request as `<name>.result.json`. A refused request is renamed `.denied`, `.rejected` or `.bad`. A transient forge failure is retried a few times and then renamed `.failed`.
- On a GitLab repository every one of these requests is refused, comments and labels included, because the relay needs an adapter that can also open change requests, and the GitLab adapter cannot ([#22081](https://github.com/hivecommons/hive/issues/22081)); its `CreateIssue` seam serves only the hive's own Hive News RFC filing, not agents' requests. Finding an issue by marker is not the relay's requirement: that lookup belongs to the convergence publisher's `forge.IssueSeam`, which GitLab does not satisfy either (see the [supported operations](#supported-operations) matrix above).
- Any other issue request kind, such as claim, close or PR edit, is refused with a reason ([#22074](https://github.com/hivecommons/hive/issues/22074)).

The same relay serves more request types. On a Gitea or Forgejo repository it pushes the branch a pull request is opened from (`src/cmd/hive/forge_push_relay.go`), as described under [Git clone and push](#git-clone-and-push). On a Gitea or Forgejo repository it also serves the `hive-gh` read relay; on a Forgejo repository only, the `hive-clone` clone relay and a reviewer's `hive-review --record-verdict`. It answers merge requests, and the review requests that post to the forge (approve, request changes, comment and thread replies), with a reason instead of serving them. [Forgejo](forgejo.md) has the details.

## Git clone and push

A sandbox Job kick and a dashboard Session clone a Gitea or Forgejo repository from its own forge host and push back to it. On a forge-only hive, the push relay serves an agent's push-branch request the same way. The remote is `<host>/<owner>/<repo>.git` on the repository's `forge_url` or its block's URL. The URL must use https, except for a loopback host. The token is sent only to that host. The code is `src/cmd/hive/forge_remote.go`.

- On Forgejo, git uses a short-lived token per tier when `forgejo.integration` is set, else the `forgejo` block's access token.
- On Gitea, git uses the `gitea` block's access token for every tier, and hive logs a warning at boot ([#22079](https://github.com/hivecommons/hive/issues/22079)). See [Gitea git credentials](../forge-app-setup.md#gitea-git-credentials-one-shared-access-token).
- A GitLab repository is refused, because cloning from and pushing to GitLab is not implemented ([#22082](https://github.com/hivecommons/hive/issues/22082)).
- The egress proxy registers each configured Gitea and Forgejo host, so its mode rules and hard denies apply to an agent's direct API calls to that host.
- The clone relay a pod-run agent uses (`hive-clone`) serves Forgejo repositories only; the `hive-gh` read relay serves Gitea repositories too.

## Dashboard behavior

- The **Platform** tile (in Diagnostics on v5, its own section on v6) shows the forge kind and, for a self-managed instance, its URL. See [Dashboard sections](../dashboard-sections.md#platform).
- Each **Projects** card names its forge and host in its header, for example `🦊 GitLab · gitlab.example.com`. The card's forge is its `repo_policies[].forge` override when one is set, else `project.forge`. The card links to that instance, using GitLab's `/-/issues` and `/-/merge_requests` paths or Gitea's `/issues` and `/pulls`, including the per-item links built for an issue or change request with no URL of its own. A GitHub card shows its GitHub host as before. The section header names the hive's forge when every card agrees, and shows `N forges` when they differ. The data is the `forge` and `forgeUrl` fields of each repo in `/api/status`. See [Dashboard sections](../dashboard-sections.md#projects).

## Testing

Each adapter has unit tests against a fake HTTP server (`src/pkg/forge/*_test.go`). `merge_contract_test.go` checks the merge contract. The dashboard fields are covered by `src/pkg/dashboard/repo_forge_14115_test.go`.

## Gaps

- Enumeration through the forge covers forge-only hives and the non-GitHub repositories of a mixed hive. Agent request routing for a mixed hive is not done yet ([#22084](https://github.com/hivecommons/hive/issues/22084)).
- The stage engine reconciles open issues from the GitLab, Gitea and Forgejo enumeration. It checks the `stage_label` write-back policy against a fresh issue read before changing labels. Where writes are allowed, a held issue loses its stage label but keeps its hold. `governor.labels.stage.enabled: false` disables the sweep; `governor.labels.stage.engine.mode: shadow` leaves labels unchanged. Open pull requests walk the PR stage ladder (050 review-pending through 100 merge-queue) on Forgejo (not Gitea or GitLab yet), advanced as the facts settle and walked back only on a new head or red CI (never on a snapshot gap such as a pending or unreported CI status), left alone while held, and unchanged under `shadow`, from the CI status, the reviewer's recorded verdicts and the merge-eligible list ([#25723](https://github.com/hivecommons/hive/issues/25723)); advisory reports and full merge-gate parity remain open ([#22086](https://github.com/hivecommons/hive/issues/22086)).
- Agents reach their forge through the `gh` CLI wrapper, not through `pkg/forge` ([#22085](https://github.com/hivecommons/hive/issues/22085)).
- GitLab cannot open a merge request, so the forge request relay refuses every agent request on a GitLab repository ([#22081](https://github.com/hivecommons/hive/issues/22081)); the adapter can file an issue, but only for the hive's own Hive News RFC publishing, and it cannot find an issue by marker for the convergence publisher either (see the [supported operations](#supported-operations) matrix above). It has no git clone or push, no review, discussion or pipeline reads, and no sweeps ([#22082](https://github.com/hivecommons/hive/issues/22082)).
- Gitea can file issues, open pull requests, clone and push, and answer `hive-gh` reads, but has no clone relay, no per-tier git credential, no `hive-review --record-verdict`, and no automerge or close-on-merge sweep ([#22079](https://github.com/hivecommons/hive/issues/22079)).
- On a forge-only hive the forge request relay serves `hive-open-pr`, push-branch requests, the issue, comment, label, claim, close and edit-pr requests, `hive-review --record-verdict` and the review requests that post to the forge, and merge requests, on a Forgejo repository ([#19916](https://github.com/hivecommons/hive/issues/19916), [#20292](https://github.com/hivecommons/hive/issues/20292), [#22074](https://github.com/hivecommons/hive/issues/22074)). `hive-review --resolve-thread` is refused with a reason: its guard reads GitHub review-thread nodes.
- The hub's get-started flow accepts only GitHub and GitHub Enterprise repository URLs ([#22076](https://github.com/hivecommons/hive/issues/22076)).
- GitLab and Gitea have a webhook receiver, a dashboard login provider and egress-proxy registration ([#22087](https://github.com/hivecommons/hive/issues/22087)); Forgejo has egress-proxy registration but no webhook receiver or dashboard login provider yet. A GitLab or Gitea webhook wakes the governor cycle but does not patch a cache the way a GitHub delivery does: a forge-only hive re-enumerates on the wake.

The complete list is in [What full support would require](../forge-app-setup.md#what-full-support-would-require). For Forgejo specifically, what works on v5 and what is in progress is on [Forgejo](forgejo.md).
