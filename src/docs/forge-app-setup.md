# Forge setup: GitLab, Gitea, and Forgejo

> **Read this first.** On **GitHub.com and GitHub Enterprise** the Forge App is a
> GitHub App and everything works — see [GitHub App setup](github-app-setup.md).
> On **GitLab, Gitea, and Forgejo** support is partial and differs per forge. A
> hive whose repositories are all on one of them boots without GitHub
> credentials and enumerates its work through the adapters
> ([#19669](https://github.com/hivecommons/hive/issues/19669)), and a mixed
> hive lists each non-GitHub repository through its own forge. **Forgejo** is
> furthest along: on a forge-only hive, agents clone, push, open pull requests
> and read reviews and CI through the hive's relays, and the automerge sweep
> merges; see
> [Forgejo](integrations/forgejo.md). **Gitea** can file issues, open pull
> requests and merge through its adapter, and sandbox Job kicks clone and push
> there, but a pod-run agent has no clone relay and there are no review or CI
> reads.
> **GitLab** can list, comment, label, hold, merge and file issues (the
> dashboard's Hive News RFC publishing files through its adapter), but cannot
> open merge requests, and agents' requests are still refused there. On all
> three, agents still run through the `gh` CLI
> wrapper, and the advisory report and merge gate are
> GitHub-only; the stage engine reconciles issue stages on all three and PR
> stages on Forgejo (Gitea and GitLab PR stages remain open) ([#25723](https://github.com/hivecommons/hive/issues/25723)). The operation list per adapter is on
> [Forges: GitLab, Gitea and Forgejo](integrations/forges.md), and the
> remaining work is tracked in
> [#22066](https://github.com/hivecommons/hive/issues/22066). This page lets you
> establish what works on your forge in one read instead of discovering it
> after an install.

## Terminology

The dashboard and docs call the app Hive installs on your source control system
the **Forge App**, and the docs call the system itself your **forge**. That
naming is deliberately forge-neutral because the code abstraction underneath it
is. The naming does not, on its own, imply the non-GitHub paths are finished —
this page is the difference.

## What is supported today

| Forge | Agents do work | Read API | Comment / label / hold | Open issues & PRs | Merge | Dashboard login |
| --- | --- | --- | --- | --- | --- | --- |
| GitHub.com | Yes | Yes | Yes | Yes | Yes | Yes |
| GitHub Enterprise | Yes | Yes | Yes | Yes | Yes | Yes |
| GitLab (SaaS or self-managed) | **No**: no clone or push, and agents' requests are refused | Work discovery only | Governor writes only | **Issues hive-side only**: Hive News RFC publishing; no pull requests | Adapter, used by a mixed hive's merge relay | **No** |
| Gitea | **Partial**: sandbox Job kicks and dashboard Sessions clone and push; no clone relay for pod-run agents | Work discovery only | Governor writes; agents' requests on a forge-only hive | Yes, on a forge-only hive | Adapter, used by a mixed hive's merge relay | **No** |
| Forgejo | **Partial**, on a forge-only hive: clone, push, open pull requests, read reviews and CI | Yes | Governor writes; agents' requests on a forge-only hive | Yes, on a forge-only hive | Yes: the automerge sweep and a mixed hive's merge relay | **No** |

Every non-GitHub operation in the table runs through a `pkg/forge` adapter,
chosen from `project.forge` or per repository from `project.repo_policies[]`
(`src/cmd/hive/forgewire.go`). "Work discovery only" means the governor lists
open issues and change requests through the adapter, but there are no pull
request, review or CI reads. "Governor writes only" means the governor's
escalation sweep and hold guard post their comments and labels through the
adapter, while agents' comment and label requests are refused. On a forge-only
hive, the forge request relay serves agents' `hive-open-pr`, issue, comment and
label requests through the adapter; on GitLab it refuses them, because its
adapter cannot create merge requests (its `CreateIssue` seam serves only the
hive's own filing, not agents' requests). A forge-only hive does not serve
agents' merge requests yet. The forge relays run only when every repository is
off GitHub; in a mixed hive, agents' requests still go to GitHub. Gitea and
Forgejo are separate kinds (`gitea` and `forgejo`) that share one REST client,
so a call that differs between them can change in one kind without touching the
other. Forgejo adds its own reads, sweeps, git credentials and relays on top of
that client, which is why it is further along than Gitea.

**A hive cannot yet run the full loop on GitLab, Gitea, or Forgejo.** On GitLab
no configuration makes agents work, because they cannot clone or push. On a
forge-only Gitea hive, sandbox Job kicks clone, push and open pull requests,
but a pod-run agent has no clone relay and there are no review or CI reads
([#22079](https://github.com/hivecommons/hive/issues/22079)). On a forge-only
Forgejo hive, the hive finds work and agents clone, push
and open pull requests, within the gaps listed on
[Forgejo](integrations/forgejo.md).

The design rationale for the abstraction is
[ADR-0005](adr/0005-forge-abstraction.md). What remains is listed under
[What full support would require](#what-full-support-would-require).

## Why: the agent execution path is GitHub-only

The forge abstraction and the thing agents actually run are two different
mechanisms, and only the second one moves work.

Agents do not call the forge abstraction. They shell out to the **`gh` CLI**,
through the wrapper Hive installs ahead of it on `PATH`
(`bin/gh-wrapper.sh`), which injects a **GitHub App installation token** and
enforces the per-agent restriction rules. The higher-level helpers agents use to
file work — `bin/hive-open-issue.sh`, `bin/hive-open-pr.sh`, `bin/hive-merge.sh`
— are all built on that same `gh` path. There is no `glab` equivalent, no Gitea
CLI, and no forge-neutral shell entry point.

The wrapper does not even let an agent call GitHub directly for writes: it
intercepts `gh pr create`, `gh issue create`, and `gh issue comment` and redirects
them to those helpers, which write request files that the hive daemon consumes
and executes with an App installation token. The GitHub MCP server's write tools
are explicitly denied for the same reason, so that route is closed too.

So the write path that matters — open an issue, push a branch, open a PR, merge
it — is GitHub-shaped end to end. On a forge-only hive the same request files
are consumed by forge relays instead of the GitHub ones, and they reach only as
far as each adapter does: Forgejo serves clone, push, `hive-open-pr`, issue,
comment and label requests and `hive-gh` reads; Gitea serves the push,
issue, comment, label and `hive-open-pr` requests and `hive-gh` reads, but
not clone requests; GitLab serves none.
Agents still run the same `gh`-shaped tools on every forge, and making that path
forge-neutral is
[#22085](https://github.com/hivecommons/hive/issues/22085).

Three further consequences follow, and each is load-bearing:

- **Authentication.** Every credential path is a GitHub App: App ID, private key,
  installation ID, per-tier minted installation tokens. GitLab, Gitea and Forgejo
  have no GitHub App, so none of that machinery has an analogue. The GitLab and
  Gitea adapters authenticate with a plain personal access token. Forgejo can mint
  a short-lived JWT per tier for git, and one for REST when
  `forgejo.integration.rest_audience` is set; see
  [Forgejo git credentials](#forgejo-git-credentials-one-short-lived-token-per-tier).
- **Dashboard login.** Signing in uses GitHub OAuth or a configured OIDC provider.
  There is no GitLab, Gitea or Forgejo login provider, including for a hive whose
  `project.forge` names one.
- **Webhooks.** Both forge webhook receivers verify `X-Hub-Signature-256` and read
  `X-GitHub-Event`. There is no GitLab (`X-Gitlab-Token`), Gitea or Forgejo
  receiver, so a non-GitHub hive learns of changes only by polling
  ([#22087](https://github.com/hivecommons/hive/issues/22087)).

## Why the adapters exist anyway

`src/pkg/forge` is a genuine, tested abstraction, written so Hive is not
permanently welded to GitHub. It defines a forge-neutral `Forge` interface plus
neutral types — note `ChangeRequest` rather than "pull request", since that is a
GitHub term — and adapters for GitHub (wrapping `pkg/github`), GitLab (REST v4),
and Gitea and Forgejo (one shared REST v1 client, with a Forgejo adapter type on
top).

All of them implement the same operation set:

| Operation | Meaning |
| --- | --- |
| `GetRepo` | Fetch one repo/project by its slug |
| `ListOpenIssues` | Open issues (GitHub's adapter filters out PRs, which its REST API models as issues) |
| `ListOpenChangeRequests` | Open pull requests / merge requests |
| `CreateIssueComment` | Comment on an issue or change request |
| `AddLabels` / `RemoveLabel` | Label maintenance |
| `SetHold` | Apply or clear the `hold` merge gate, via the label |

What is deliberately **absent** matters as much as what is present:

- **Merge is optional.** `Merger` is an optional extension interface kept off
  `Forge`, because merge semantics diverge across forges — strategy names, gate
  checks, MR-versus-PR. Every adapter implements it. GitLab accepts the MR with
  `merge`, `squash` or `rebase`, a head-SHA guard and branch removal. Gitea and
  Forgejo refuse a held or changes-requested pull request and honour a head-SHA
  guard. GitHub's delegates to the client's merge, which production GitHub merges
  call directly. Two production callers use it: a mixed hive's merge relay sends
  a merge request for a GitLab, Gitea or Forgejo repository to that forge's
  adapter, and Forgejo's automerge sweep merges through it. A forge-only hive
  does not serve agents' merge requests yet
  ([#22074](https://github.com/hivecommons/hive/issues/22074)), and moving the
  merge gate itself off GitHub is
  [#22086](https://github.com/hivecommons/hive/issues/22086).
- **Creation is partial.** Gitea and Forgejo implement `CreateIssue` and
  `CreateChangeRequest` through optional seams (`forge.IssueCreator`,
  `forge.ChangeRequestCreator`), and on a forge-only hive the forge request
  relay uses them for agents' `hive-open-pr`, issue, comment and label requests
  ([#19670](https://github.com/hivecommons/hive/issues/19670)). GitLab
  implements `CreateIssue` only (`forge.IssueCreator`,
  [#22081](https://github.com/hivecommons/hive/issues/22081)); it has neither
  `FindIssueByMarker` nor `CreateChangeRequest` — the former leaves the
  convergence publisher's paired `forge.IssueSeam` unsatisfiable on it, the
  latter is why the relay refuses it — and the `Forge` interface itself still
  has no create methods.
- **Richer reads are not Forgejo-only; the sweeps still are, for Gitea.**
  `forge.ReadAPI` (one pull request or issue, reviews, comments, CI status and
  logs) is implemented on the REST client the Gitea family shares, so the Gitea
  and Forgejo kinds get the same reads ([#22079](https://github.com/hivecommons/hive/issues/22079)),
  and separately by the GitLab adapter. It feeds the `hive-gh` read relay and
  the CI status and mergeability work discovery reports for a Gitea or Forgejo
  pull request. `forge.SweepAPI` (the automerge and close-on-merge sweeps) is
  implemented by the Forgejo and GitLab adapters, not Gitea's.

That is the ceiling on this path: the base interface covers the read path plus
light write operations, and the create, merge and richer read operations an
agent needs live on optional seams that not every adapter implements.

## The configuration surface that exists

These keys parse and validate today. They are documented here because they are
real and you will find them in the source — **not** because setting them makes a
non-GitHub hive fully work. Their consumers are the dashboard, whose Platform
card and Projects cards read them to display the forge name and instance host;
the governor, whose work discovery, escalation and hold-guard writes build an
adapter from them; the forge request relay on a forge-only hive; a mixed hive's
merge relay; the push and read relays on Gitea and Forgejo repositories; and,
on Forgejo, the sweeps and the clone relay.
The [table above](#what-is-supported-today) says how far each forge gets.

```yaml
project:
  forge: gitlab        # "github" (default) | "gitlab" | "gitea" | "forgejo"

gitlab:
  gitlab_url: https://gitlab.example.com   # default https://gitlab.com
  token_env: GITLAB_TOKEN                  # env var NAME, never the token

gitea:
  gitea_url: https://gitea.example.com     # no default; required for Gitea
  token_env: GITEA_TOKEN                   # env var NAME, never the token

forgejo:
  forgejo_url: https://codeberg.org        # no default; required for Forgejo
  token_env: FORGEJO_TOKEN                 # env var NAME, never the token
```

Notes that will save you a wrong guess:

- `gitlab:`, `gitea:` and `forgejo:` are **top-level** blocks, siblings of
  `github:` — not nested inside it.
- `token_env` names the **environment variable to read the token from**, and
  `token_file` names a file under `/secrets` or `/data/secrets` that holds it.
  When both are set, the file wins, and a bad file is an error with no
  fallback to the env var. The token value is never written to config,
  matching Hive's no-secrets-in-config rule. Use `GITLAB_TOKEN` /
  `GITEA_TOKEN` / `FORGEJO_TOKEN` unless you have a reason not to.
- Omitting `project.forge` means GitHub, so every existing config is unaffected.
- GitLab defaults to `https://gitlab.com`. Gitea and Forgejo have **no** default
  — there is no single public host, so selecting either forge without a URL is a
  configuration error at client construction.
- The instance URL is the **bare instance root**. The adapters append `/api/v4`
  (GitLab) and `/api/v1` (Gitea and Forgejo) themselves; adding the suffix
  yourself produces a doubled path.
- A Forgejo instance configured as `gitea` is detected. The spoke reads
  `/api/v1/version` from each instance a `gitea` repo resolves to, at startup
  and every ten minutes for instances it has not read yet (a failed request,
  or one added by a reload). When the answer is a Forgejo version
  (`X.Y.Z+gitea-A.B.C` from Forgejo 7.0 on, `A.B.C+N` before), it logs one
  warning per instance suggesting `forge: forgejo`, the only kind with the
  Forgejo automerge and close-on-merge sweeps. The request carries the
  `gitea.token_env` token only where that token may go (the `forge_url` host
  rule below).
- GitLab repos get the same automerge and close-on-merge sweeps as Forgejo
  ([#22114](https://github.com/hivecommons/hive/issues/22114)), every two
  minutes, with the `gitlab` token. The automerge sweep merges an open,
  non-draft merge request that carries `governor.labels.automerge` and no
  blocking label, when the label was last added (`resource_label_events`) by
  someone other than the author whose project membership is Developer or
  higher, no push (a new merge request version) followed it, GitLab reports
  it `mergeable`, and every commit status at the head succeeded (a skipped
  job does not count, an allowed failure does not block). The merge is pinned
  to that head. The close-on-merge sweep closes an issue a merged merge
  request names with a closing keyword that GitLab left open, for a merge
  request by the token's own user or a Developer or higher; it needs that
  user to be a Developer or higher on the project too. Membership is read from
  `GET /projects/:id/members/all/:user_id`, so inherited group membership
  counts, and a Reporter, Guest or pending member is never trusted.
- A single repo can live on a different forge from the rest of the project with
  `project.repo_policies[].forge` and `forge_url` (bare instance root; inherits
  `gitlab_url` / `gitea_url` / `forgejo_url` when omitted). Unlike
  `project.forge`, these keys are validated at load: an unknown kind, a
  non-http(s) URL, or a Gitea or Forgejo repo with no URL anywhere is a config
  error. A `forge_url` must also be on the same host and port as its forge
  block's URL, because the block's token is only sent to that host. A mismatch
  is a config error. The GitLab block URL defaults to `https://gitlab.com`. A
  Gitea or Forgejo block with no URL of its own is not checked. The governor's
  escalation writes and its repo-scoped kicks follow the per-repo value; the
  token still comes from the forge-wide `token_env` or `token_file`.

```yaml
project:
  repo_policies:
    - repo: mirror
      forge: gitea
      forge_url: https://codeberg.org
```

### Gitea git credentials: one shared access token

A sandbox Job kick, a dashboard Session and a forge-only hive's push relay
clone from and push to a Gitea repo's own host: its `forge_url`, or
`gitea.gitea_url`, which must agree with it
([#22079](https://github.com/hivecommons/hive/issues/22079)). The URL must use
https, except for a loopback host. Git sends the `gitea.token_env` (or
`gitea.token_file`) access token only to that host. The token is sent as an
HTTP Basic credential scoped to the remote URL. Gitea reads the password as
the token and ignores the user name.

Gitea has no counterpart to Forgejo's authorized integrations, so there is no
short-lived token per tier. Every tier uses that one token, the read-only
advisor and shared-uid-read tiers included, and the hive needs it to have
write access to push. The read-only tiers can therefore push with it. Hive
logs a warning at boot while any repo is on Gitea, and no setting clears it.
Limit what the token can reach instead. Create it for a dedicated Gitea user
that is a collaborator on the hive's repositories only, because a Gitea access
token cannot be limited to chosen repositories itself.

The clone relay a pod-run agent uses (`hive-clone`) serves Forgejo repos only
for now; the `hive-gh` read relay serves Gitea repos.

### Forgejo git credentials: one short-lived token per tier

Git clone and push on a Forgejo repo send a token only to that repo's forge
host. By default the token is the `forgejo.token_env` access token, the one
every agent tier shares, and it never expires. The read-only tiers (advisor
and shared-uid-read) can then push with it, and hive logs a warning at boot
and shows it in the dashboard's forge settings while this is the case. Set
`forgejo.integration` to
have hive sign a one-hour JWT for each push and clone instead. Forgejo's
authorized integrations accept these tokens, and each tier gets its own
integration, the Forgejo analogue of a GitHub App installation token:

```yaml
forgejo:
  forgejo_url: https://forgejo.example.com
  integration:
    issuer: https://keys.example.com      # https origin serving the key list
    key_file: /etc/hive/forgejo-jwt.pem   # RSA key, mode 0600/0400, or 0440 group hive-launch
    audiences:                            # token tier -> integration audience
      contributor: "<audience>"
      advisor: "<audience>"
```

1. Generate the RSA key (2048 bits or more), and publish the two files that
   `hive forge key-list --issuer https://keys.example.com --key /etc/hive/forgejo-jwt.pem --out DIR`
   writes at the issuer, over https (see
   [Host the key list](#host-the-key-list)), or set `serve_key_list: true`
   to have the spoke serve them (see
   [Let the spoke serve the key list](#let-the-spoke-serve-the-key-list)).
   The key host must be live before step 2.
   When the spoke serves the list, start it with `issuer`, `key_file` and
   `serve_key_list: true`, leaving `audiences` unset until step 3. It logs
   one warning while `audiences` is empty. Git clone and push
   fail for tiers without an available less-privileged integration; no
   shared access token is substituted.
2. For each tier, run

   ```sh
   forgejo admin user create-authorized-integration --username <hive user> --name hive-<tier> \
     --issuer https://keys.example.com --scope <scope> \
     --repo <owner/repo1> --repo <owner/repo2> --claim-eq sub=hive:<tier>
   ```

   `--username` is the Forgejo user the integration acts as, the hive's
   user, and `--name` is a label for the integration. Forgejo requires both.
   Pass `--scope` and `--repo` explicitly, because both default to `all`.
   Give one `--repo` flag per repository: Forgejo does not split a value at
   commas, so `--repo owner/app,owner/lib` fails with `invalid repo name`.
   The `--repo` flags replace the default `all`, so the integration refuses
   any repository you did not list.

   Forgejo fetches `<issuer>/.well-known/openid-configuration` and the key
   list it names when you create the integration, before it saves anything.
   If the command fails with `invalid issuer`, fix the key host before you
   continue. This is the only end-to-end check of the key host before the
   first clone.
3. Copy each integration's audience under `audiences`, keyed by tier.
   Update the spoke configuration and restart it to pick up the audiences.

If the issuer host resolves to a private or loopback address, Forgejo refuses
it by default, and step 2 fails with `authorized_integration can only call
allowed HTTP servers (check your authorized_integration.ALLOWED_DOMAINS
setting)`. Set the issuer host in Forgejo's `app.ini`:

```ini
[authorized_integration]
ALLOWED_DOMAINS = keys.example.com
```

Setting `ALLOWED_DOMAINS` replaces the default, which allows every external
host and no private one, so Forgejo then fetches only from the hosts you
list. `ALLOW_LOCALNETWORKS = true` instead allows every private and loopback
address.

A tier with no audience gets the closest less-privileged tier that has one,
and never a more-privileged one. A tier with none cannot clone or push. The
`sub` claim is `hive:<tier>`, so a token minted for one tier is refused by
every other tier's integration.

The key file must be owner-only (0600 or 0400), or group-readable only by
`hive-launch` (GID 1002, the pod `fsGroup`), which is how a Kubernetes Secret
mounted at `/secrets` with `defaultMode: 0440` presents it. hive refuses a
group-readable key under any other group, because agent UIDs share group
`node` (GID 1000), and refuses any key that others can read. A key kept under
`/data/secrets` is sealed in place by the keystore at boot and still loads
afterwards. `hive validate` reports a `key_file` that does not exist or
cannot be read. It never contacts the issuer and does not compare the
published key list with `key_file`, so `config OK` does not mean a clone will
work: a key host that is down or serves the wrong key shows up only as
`Authentication failed` on the first clone or push.

By default `forgejo.integration` covers git clone and push only. Work
discovery, the issue and pull request relays, merges and both sweeps call the
Forgejo REST API with the access token from `forgejo.token_env` or
`forgejo.token_file`. The hive writes labels, comments and merges with it, so
it needs `write:repository` and `write:issue`; the live end-to-end run in
[#19909](https://github.com/hivecommons/hive/issues/19909) used
`write:repository,write:issue,read:user,read:organization`. An unset
`token_env` variable fails with an error that names it.

The close-on-merge sweep first identifies the token's own user
through `GET /user`, which needs the `read:user` scope. A token limited to
specific repositories cannot carry `read:user`; Forgejo then answers that
call with 403 and the sweep skips the repo ([#19994](https://github.com/hivecommons/hive/issues/19994)).
The automerge sweep does not look up the token's user, so it is not affected
by this; the queue pass described below does look it up (it runs before each
automerge pass), and without `read:user` and without `forgejo.login` it logs a
WARN and skips every repository, so nothing is queued. There are two ways out: either keep `read:user` on an all-repositories
token, or name the hive's own Forgejo username in `forgejo.login` so the
close-on-merge sweep and the queue pass skip the lookup and use it directly. The login is not a
secret:

```yaml
forgejo:
  forgejo_url: https://forgejo.example.com
  login: hive-bot
```

The sweeps also read the collaborator permission endpoint,
`GET /repos/<owner>/<repo>/collaborators/<login>/permission`, to judge who
may release a merge or close an issue. Forgejo answers it for the caller's
own login to any collaborator, but for another login only to a repository or
site admin, so a hive user with write but not admin access gets 403 for
every other author ([#19914](https://github.com/hivecommons/hive/issues/19914)).
The automerge sweep then falls back to the repo's assignee list: a labeller
on it may release a merge, because adding the automerge label already takes
write on pull requests. The close-on-merge sweep refuses that fallback, a
decision recorded in [#22075](https://github.com/hivecommons/hive/issues/22075):
the assignee list also holds members of a team with write on any one unit,
or with read on pull requests, and a merged pull request only proves its
author could open one, which takes no write. On such a hive it honours
closing keywords only from the hive's own user, and logs one WARN per
refused author naming the access requirement. To honour other authors'
closing keywords, give the hive's Forgejo user repository admin (or site
admin), which lets the sweep read every author's permission.

Before each automerge pass the queue pass runs
([#25939](https://github.com/hivecommons/hive/issues/25939)): when a change
request's recorded review verdict approves exactly its current head and
every commit status there succeeded, the hive applies the queue labels
itself — `dco`, derived from the change request's own commit trailers, and
`governor.labels.automerge` — through its own service identity (the token's
user), the non-author writer the automerge sweep's admission checks demand.
On GitHub the DCO bot and the verdict flow do this; on a forge nothing did,
so an approved, green, mergeable change request never entered the merge
queue. The write-back gate decides each write under the
`self_satisfy_approval` kind (ACMM L6 by default), the hive never queues its
own change requests (the sweep refuses a label the author added, so those
keep waiting for a person), and an unsigned non-merge commit or the `no-dco`
label keeps the change request out of the queue. The pass needs the token's
user (`read:user`, or `forgejo.login` on a repo-limited token), and it
re-reads the head just before writing the labels, so a push that lands after
the verdict is never queued. It queues a change request once: if a person
removes the labels the next pass re-queues it, but a change request pushed
after it was queued needs a person to remove the stale automerge label
before the pass queues the new head. GitLab repos get no queue pass:
their wiring installs no verdict resolver, so their queue stays
human-driven.

To move the REST calls to a short-lived token as well, create one more
authorized integration for the hive's own identity and put its audience under
`rest_audience`:

```sh
forgejo admin user create-authorized-integration --username <hive user> --name hive-rest \
  --issuer https://keys.example.com \
  --scope write:repository,write:issue,read:user,read:organization \
  --repo <owner/repo1> --repo <owner/repo2> --claim-eq sub=hive:rest
```

```yaml
forgejo:
  integration:
    rest_audience: "<audience>"   # REST integration, sub=hive:rest
```

With `rest_audience` set, every REST client the hive builds sends a one-hour
JWT with `sub` `hive:rest` for that integration, minted again 10 minutes
before it expires, and REST no longer reads the access token. Without it,
REST keeps using the access token, so existing configs are unchanged
([#19920](https://github.com/hivecommons/hive/issues/19920)). A failed mint,
for example an unreadable key file, builds no REST client and names
`rest_audience` in the error; it does not fall back to the access token.

- The REST integration needs the same scopes as the access token above, and
  it must cover every repository the hive works on, as each tier's
  integration does.
- Forgejo acts on a JWT as the user that owns the integration. The
  close-on-merge sweep reads that user through `GET /user`, or takes it from
  `forgejo.login`, and trusts closing keywords from it, and the hive's
  issues, comments and merges are made as it. Pass the hive's own Forgejo
  user, the same user the access token belonged to, as `--username`, and
  keep `read:user` in the scope unless `forgejo.login` is set.
- `rest_audience` is set beside at least one tier audience, and it must
  differ from every tier audience; `hive validate` refuses a repeated one.
- The REST token is reused until shortly before it expires, but a change to
  the key file's size or modification time drops it, so the rotation below
  applies to REST as well.
- The Forgejo automerge sweep reads the collaborator permission endpoint,
  the sweeps read the issue timeline, and the close-on-merge sweep reads
  `GET /user` ([#19914](https://github.com/hivecommons/hive/issues/19914)).
  The nightly Forgejo JWT lane (`.github/workflows/forgejo-jwt.yml`) calls
  each of them on Forgejo 17 with a JWT for a `sub=hive:rest` integration
  created as above, logs the status, and fails on an answer the hive does
  not handle ([#19920](https://github.com/hivecommons/hive/issues/19920)):
  - The issue timeline must answer 200; the sweeps have no fallback for it.
  - A 403 from the collaborator permission endpoint makes the automerge
    sweep read the repo's assignee list instead, as it does for an access
    token with write but not admin access. The lane checks that list
    answers 200. The close-on-merge sweep never uses the list: it refuses
    assignee-list authors and honours only the hive's own user's closing
    keywords on such a credential ([#22075](https://github.com/hivecommons/hive/issues/22075)).
  - A 403 from `GET /user` makes the close-on-merge sweep use
    `forgejo.login`. Without `forgejo.login` the sweep skips the repo with
    an error that names `forgejo.login`. If Forgejo refuses `read:user` on
    an integration limited to repositories, set `forgejo.login`.

#### The queue identity: merge queue admission after an approve

The automerge sweep releases a merge only on a change request that carries
the automerge label, added by someone other than its author with write
access, and the hive's DCO reading comes from its own `dco` label. The queue
pass above applies both to an approved, green, signed-off change request
through the hive's own service identity — but never to one the hive authored
itself: the sweep refuses a label the author added, and the hive's REST
identity is the author of the pull requests its relays open, so those change
requests are the gap this identity fills
([#25939](https://github.com/hivecommons/hive/issues/25939)).

The fix is a second identity. Create one more authorized integration, this
time for a user that is NOT the hive's own — a non-author write identity such
as the repository or site admin:

```sh
forgejo admin user create-authorized-integration --username <admin user> --name hive-queue \
  --issuer https://keys.example.com \
  --scope write:repository,write:issue,read:user \
  --repo <owner/repo1> --repo <owner/repo2> --claim-eq sub=hive:queue
```

```yaml
forgejo:
  integration:
    queue_audience: "<audience>"   # queue integration, sub=hive:queue
```

With `queue_audience` set, a queue-admission pass runs before the automerge
sweep on every sweep tick. When a change request's recorded review verdict
approves its head (the same review aggregate the merge-eligibility gate
reads), the combined commit status at that head is green and every non-merge
commit carries a `Signed-off-by` trailer, the pass applies the automerge
label and the hive's own `dco` label (derived from those trailers, never on
trust) through a one-hour JWT with `sub` `hive:queue` for that integration.
The sweep's own admission checks stay exactly as they are and keep judging
the release: the label adder (the queue identity) is not the author, a push
after the label still refuses the merge, and the label write goes through
the mutation boundary and the write-back gate. The verdict is head-pinned,
so a push after admission leaves the new head unadmitted until it is
reviewed again, and the pass re-reads the head inside the label write
itself, so a push that lands between the listing and the write is not
labelled either.

- The queue integration must be created for a different Forgejo user than
  the hive's own (`--username` above): a queue identity that authors a
  change request leaves it unadmitted, exactly as a person self-labelling
  their own pull request releases nothing.
- Keep `read:user` in the scope: the pass reads the queue identity's login
  through `GET /user` to tell its own change requests apart, and skips the
  repository with a WARN when it cannot.
- The sweep still reads the label adder's permission, so either the hive's
  own user needs repository admin to read the queue identity's permission,
  or the queue identity appears on the repo's assignee list (the
  write-but-not-admin fallback, [#19914](https://github.com/hivecommons/hive/issues/19914)).
- `queue_audience` must differ from every tier, `rest_audience` and
  contributor audience; `hive validate` refuses a repeated one.
- The hive's own `dco` label is derived from the change request's commit
  trailers, exactly as the queue pass above derives it and as the GitHub DCO
  stage pass does — never applied on trust: an unsigned non-merge commit or
  the `no-dco` label keeps the change request out of the queue until it is
  signed off. Like any label it persists across a later head change; the
  head-pinned verdict still leaves the new head unadmitted until it is
  reviewed again, and a person removing the stale automerge label lets the
  next pass re-admit the new head once it is approved.
- Without `queue_audience` the pass is off and an approved pull request
  waits for a person to add the labels, as before.

#### Contributor task credentials

Contributor tasks use a **separate Forgejo user** and a separate authorized
integration for **each** repository.

1. Create a dedicated Forgejo user for contributor work, for example
   `relay-bot`. It must not be the hive's own user (`forgejo.login`, or the
   user behind the hive's token or REST integration). Forgejo acts on an
   integration JWT as the integration's user. If that were the hive's user,
   contributor PRs, comments and labels would look like the hive's own work,
   and the close-on-merge sweep and the write-back gate would trust them as
   hive-authored ([#20059](https://github.com/hivecommons/hive/issues/20059)).
   Give this user access only to the repositories contributors work on,
   never admin access. Its merged pull requests are trusted like those of
   any other user with write access.
2. For each repository, create an integration for that user with exactly one
   `--repo`, never `all` or several repositories. Forgejo enforces repository
   access on the integration, not on a claim in the JWT. Use a distinct
   audience from every other integration and grant only the permissions
   needed for contributor work. The claim rule is
   `sub=hive:relay-contributor`, which no hive tier token carries.
   A contributor task clones, pushes a branch and opens a pull request, so
   it needs `write:repository` and `read:issue` to read the issue it works
   on. Do not add `read:user`: Forgejo accepts only repository and issue
   scopes on an integration limited to repositories and refuses to create
   one with any other. Do not grant `write:issue` either:
   the task never comments on or labels issues, so a `blocked` or
   already-done verdict leaves its label to the hive or a person, and the
   relay keeps unaddressed advisor notes in its log instead of posting them
   on the PR.

   ```sh
   forgejo admin user create-authorized-integration --username relay-bot --name hive-contributor-repo \
     --issuer https://keys.example.com --scope write:repository,read:issue \
     --repo <owner/repo> --claim-eq sub=hive:relay-contributor
   ```

3. Put the returned audience under `forgejo.integration.contributor_audiences`,
   keyed by the exact `owner/repo`, and name the user in `contributor_login`.
   A missing repository audience is never replaced with a tier-wide or REST
   audience.

```yaml
forgejo:
  login: hive-bot
  integration:
    contributor_login: relay-bot
    contributor_audiences:
      "my-org/my-repo": "<repository integration audience>"
    # Needed when the hive has only one Forgejo repository; see below.
    contributor_scope_probe_repos: ["my-org/scope-canary"]
```

**What the hive checks.** `hive validate` refuses `contributor_audiences`
without `contributor_login` or without `forgejo.login`, and a
`contributor_login` equal to `forgejo.login`. Before the first credential for a repository is handed to a
contributor, and again 10 minutes later, the hub mints it and checks it against
Forgejo. Any failure, including a network error, means no credential is
handed out and the task is not assigned.

- **Identity.** The hub reads the hive's own user through the `forgejo.login`
  binding (`GET /user` with the hive's token), then proves which user the
  contributor credential acts as. The answer must be `contributor_login` and
  must not be the hive's user. When the credential can read `GET /user`, that
  answer is used. A credential limited to its repository cannot (Forgejo
  answers 403 for want of `read:user`), so the hub reads
  `GET /repos/<repo>/collaborators/<user>/permission` on the credential's own
  repository instead. Forgejo answers that only for the caller's own user,
  unless the caller is a site or repository administrator. The read of the
  hive's user must be refused (403), which rules out the hive's user and any
  administrator, and the read of `contributor_login` must answer 200 and name
  that user. Any other answer to either read, or to `GET /user`, refuses the
  credential, because it could be acting as the hive's user.
- **Repository scope.** Forgejo has no API that reports an integration's
  repositories. The hub therefore reads each of the hive's other Forgejo
  repositories, the other `contributor_audiences` repositories, and every
  `contributor_scope_probe_repos` entry with the credential
  (`GET /repos/<other>`). A credential limited to its repository gets 401,
  403 or 404. A 200 is accepted only for a public repository on which Forgejo
  reports neither `push` nor `admin` permission, which any credential can
  read. Push or admin permission, a private or internal repository, a
  missing `permissions` object or any other answer refuses the credential.
  The check only reads: a write attempt such as opening a pull request would
  measure the wrong thing, since opening one needs only read access and a
  repository with pull requests turned off answers 404 even to a token that
  can push there. The same read of the credential's own repository must
  answer 200 with `push` permission first; otherwise the probes prove
  nothing and the credential is refused. `admin` on its own repository is
  refused too, since it would let a contributor's agent lift the branch
  protection below. A refused credential puts the repository on the same
  10-minute unmintable cooldown as a GitHub repository the App cannot mint
  for, so the check is not repeated on every `ready`.
- A hive with a single Forgejo repository has nothing to probe, so it needs
  at least one `contributor_scope_probe_repos` entry: a repository on the same
  Forgejo that the contributor user can write to but no contributor
  integration lists. Without one, no credential is handed out. A probe
  repository the contributor user cannot reach answers 404 whatever the
  credential's scope, so it proves nothing. Configure a private canary that
  `contributor_login` can write to even when the hive has other Forgejo
  repositories.

**Protect the repository.** Inside its repository the contributor user can do
whatever its Forgejo permissions allow, and every contributor on that
repository shares it. Protect the default branch and every branch the hive
pushes, so `contributor_login` can push only to `hive-task/*` branches and
cannot merge. Contributor branches are pushed into the repository itself,
not a fork, so also:

- protect tags, so a contributor cannot push a release tag;
- keep Actions secrets away from unprotected branches, or require a
  maintainer to approve workflow runs from `contributor_login`, since a
  pushed branch can change `.forgejo/workflows/`;
- set an approvals whitelist on protected branches that leaves out
  `contributor_login`, since that user can submit an approving review on
  any pull request, including the hive's own.

Contributor work is credited only through review: a Forgejo
task's reported PR is never verified against GitHub, so it earns no
PR-gated trust credit. An assignment or `/claim` comment by the shared
`contributor_login` is ignored by the claim gate, since any contributor
could have made it. A *mapped* per-contributor login is different: it
names one person, so its assignment or `/claim` counts as a claim
([#21125](https://github.com/hivecommons/hive/issues/21125)). Neither
login is trusted for merge: the Forgejo automerge sweep never counts an
automerge label (or approving review) added by a contributor login as a
release, and the close-on-merge sweep does not trust a PR one authored,
whatever its repository permission. The scope probes count only
repositories on the credential's own Forgejo host (plus every
`contributor_scope_probe_repos` entry), since a repository on another host
answers 404 whatever the scope.

**What it cannot check.** The probe covers only the repositories the hive
knows about. A repository the contributor user can write to that is not in
the hive's config or in `contributor_scope_probe_repos` is not probed, which
is why the contributor user should have access to nothing else. The relay
keeps its own Forgejo API calls on the task's repository, but the agent on
the contributor's machine holds the credential for up to an hour, so the
Forgejo-side restriction is the real boundary.

#### Per-contributor Forgejo identities

The shared `contributor_login` above is the default and keeps working. To let
Forgejo attribute each contributor's push, pull request and comment to a
distinct user, bind a contributor to their own Forgejo user and to one
integration per repository created for that user
([#20827](https://github.com/hivecommons/hive/issues/20827)):

```yaml
forgejo:
  login: hive-bot
  integration:
    contributor_login: relay-bot          # shared fallback
    contributor_audiences:
      "my-org/my-repo": "<shared repository integration audience>"
    contributor_identities:
      alice:                              # the relay's hive login (GitHubUsername)
        login: alice-forgejo              # a Forgejo user, never hive-bot or relay-bot
        audiences:
          "my-org/my-repo": "<integration audience created for alice-forgejo>"
      bob:
        login: bob-forgejo
        audiences:
          "my-org/my-repo": "<integration audience created for bob-forgejo>"
```

Create each user and each integration the same way as step 1 and step 2,
always for that contributor's user and exactly one repository. The audience
must differ from every tier, REST, shared and other per-contributor audience;
`hive validate` enforces that, along with distinct logins that are neither
`forgejo.login` nor `contributor_login`. Forgejo acts on an integration JWT as
the integration's user, so the credential is per-contributor because the
audience is.

- **Resolution.** A contributor is matched by hive login, case-insensitively.
  A mapped contributor's credential is minted for their audience, the
  identity check above must prove their `login`, and the same
  repository-scope checks run. The
  `task_assign` `forge_login` is their login, so the relay credits a PR only
  when that user opened it from `hive-task/<task id>`.
- **No mapping.** A contributor with no entry keeps the shared
  `contributor_login` and `contributor_audiences`, unchanged from before
  #20827. A mapped contributor whose entry has no audience for the repository
  is refused rather than silently demoted to the shared identity, because the
  operator intended per-person attribution.
- **Strict mode.** Set `require_contributor_identity: true` to refuse any
  contributor without a per-contributor entry instead of using the shared
  identity. Off by default, preserving today's behavior.
- **Revocation.** Revoking one contributor is deleting or disabling that
  contributor's integration (and Forgejo user); the others keep working.
  Rotating an integration means replacing its audience in that
  contributor's `audiences` entry. `hive forge contributor-identity` below
  makes both config changes and checks a new audience before writing it.
- **Claims and assignment.** A mapped contributor's Forgejo user counts. An
  assignment or `/claim` comment by their login blocks the issue for others
  in the claim gate, because the login names that person
  ([#21125](https://github.com/hivecommons/hive/issues/21125)). The shared
  `contributor_login` stays ignored.
- **Merge trust.** A contributor login, mapped or shared, is still a relay
  account: its automerge label and approving review are never a release, and
  its authored PR is not trusted for close-on-merge. That holds on the
  contributor's own PR too, so a mapped user cannot approve itself into a
  merge. Forgejo records *who* acted, but merge trust stays with a
  maintainer.

**Provisioning, checking and rotating with `hive forge contributor-identity`**
([#21072](https://github.com/hivecommons/hive/issues/21072)). Forgejo has no
API that creates an authorized integration, so each user and integration is
still created with `forgejo admin user create` and
`forgejo admin user create-authorized-integration` (or in the Forgejo UI), one
integration per contributor and repository:

```sh
forgejo admin user create-authorized-integration --username alice-forgejo --name hive-contributor-my-repo \
  --issuer https://keys.example.com --scope write:repository,read:issue \
  --repo my-org/my-repo --claim-eq sub=hive:relay-contributor
```

The command prints the integration's `audience`. Everything after that runs
against the hive's config (`-config`, default `HIVE_CONFIG` or
`/etc/hive/hive.yaml`), with the hive's signing key and Forgejo token, so run
it where the hive runs (in Kubernetes, `kubectl exec` into the hive pod):

```sh
# Add or rotate: mint a credential for the new audience, run the hub's
# identity and scope checks on it, and write it only if they pass.
hive forge contributor-identity set -contributor alice -login alice-forgejo \
  -repo my-org/my-repo -audience <audience>

# Check every configured identity (and the shared contributor_login) the way
# the hub checks a credential before handing it out; exit 1 on any refusal.
hive forge contributor-identity check
hive forge contributor-identity check -contributor alice   # what the hub resolves for alice, per repository
hive forge contributor-identity check -contributor alice -repo my-org/my-repo -audience <audience>   # a candidate, nothing written

# Revoke: after deleting the integration (or the user) in Forgejo.
hive forge contributor-identity remove -contributor alice -repo my-org/my-repo
hive forge contributor-identity remove -contributor alice
```

- `set` never writes an audience whose credential fails a check, never moves
  a mapped contributor to another Forgejo user (their other audiences belong
  to the old user's integrations; `remove` them first), and validates the
  config as `hive validate` does. To rotate, create the new integration, `set`
  its audience, then delete the old integration `set` names. A task
  credential lives up to an hour and the hub re-mints it from the config, so
  deleting the old integration at once cuts off tasks in flight.
- `remove -repo` keeps the contributor mapped, so the hub refuses them on
  that repository. `remove` without `-repo` drops the mapping; the
  contributor then gets the shared `contributor_login` unless
  `require_contributor_identity` is on. Either way, revoke the integration in
  Forgejo, which is what stops a credential already handed out.
- `set` and `remove` save the config the way a dashboard settings save does,
  and the running hive reloads it. When the config is generated elsewhere
  (GitOps, a read-only ConfigMap with no runtime copy), use `check -audience`
  to vet the new audience and change the source instead.

#### Pod-run agents clone through the hive

An agent that runs in the hive pod (`sandbox.runtime` off) gets no
credential for the Forgejo host: the access token is stripped from its pane,
and the agents' proxy never attaches a token to a forge host. A plain
`git clone` of a private repo fails with HTTP 401. The agent asks the hive
instead ([#19997](https://github.com/hivecommons/hive/issues/19997)):

```sh
hive-clone --repo <owner/repo> [--dir <path>]          # new checkout
hive-clone --repo <owner/repo> --fetch [--dir <path>]  # update a checkout
```

For an AGit pull request without a head branch, add `--pr <number>` to
either command. The relay fetches only that PR's `refs/pull/<number>/head`,
and the checkout receives it as `refs/hive/pull/<number>/head`. Inspect it
with `git diff origin/main...refs/hive/pull/<number>/head` (substitute the
PR's base branch for `main`), or check it out detached. It is a pull ref,
not a writable source branch. If the forge cannot fetch the requested ref,
the request fails rather than returning a checkout without the PR.

The hive's clone relay serves the request on a hive whose repos are all off
GitHub, as the push relay does:

- The request file must be owned by the agent's own UID, mapped to the agent
  it names. There is no shared-UID fallback, so a hive without per-agent UIDs
  refuses every clone request.
- The repo must be one of `project.repos`, not paused, and in the agent's
  repo scope. A clone is a read, so the agent's ACMM mode and whether it is
  paused do not gate it; an advisory agent clones at the advisor tier. The URL is built from the configured name and
  `forgejo.forgejo_url`, never from the request.
- `forgejo.integration` is required. The hive mints a one-hour JWT for the
  agent's own token tier and fetches with it. It never uses the long-lived
  `token_env` token for this. If the mint fails, nothing is fetched.
- The forge URL must be https; the relay refuses a plain-http
  `forgejo_url`. The fetch runs as the hive, in a fresh hive-owned git
  directory, with the push relay's git hardening: system and global config
  off, no hooks or credential helpers, TLS verification on, https only, and
  no redirects followed. The token is in the environment of the hive's own
  git process and its https helper only, as a header scoped to the repo URL,
  and it passes through the hive's egress proxy as any of the hive's own
  forge calls do. It is never in an argument, a file, a log line or the
  agent's environment, and any git output is scrubbed of it.
- The agent receives a git bundle of the repo's branches and tags, mode 0600
  and owned by its UID, in `/var/run/hive-metrics/clone-requests`.
  `hive-clone` checks that the result and the bundle are the hive's and its
  own, clones from or fetches the bundle as the agent, checks out the
  default branch, points `origin` at the plain https URL, and deletes the
  bundle. An agent has at most one bundle at a time, and the relay removes
  one left behind after 30 minutes. Each scan serves at most one request per
  agent, oldest first. `HIVE_FORGE_CLONE_MAX_BUNDLE_BYTES` caps a bundle (2 GiB
  by default).
- The hive needs no `CAP_CHOWN` for this. Where it can give the bundle away
  with `chown` it does; where it cannot (the stock pod, whose hive process
  keeps only an ambient `CAP_NET_ADMIN`), it writes the bundle as the agent's
  UID through the image's `su-exec` helper, so the result is the same 0600
  agent-owned file.

A later `git fetch origin` has no credential either; run `hive-clone --fetch`.
Publish work with `hive-push-branch`, which pushes through the push relay.

#### Rotate the signing key

The key file is read at every mint, so replacing it rotates the key. Forgejo
caches the key list for `[authorized_integration] CACHE_TTL` in its
`app.ini`, 10 minutes by default, and does not fetch it again when a token
names a key ID it does not know. A token signed with a key that is not yet in
Forgejo's cached copy is refused, and the clone or push fails with
`Authentication failed`. Rotate in this order:

1. Publish a key list with both the old and the new key:
   `hive forge key-list --issuer https://keys.example.com --key old.pem --key new.pem --out DIR`.
2. Wait longer than Forgejo's `CACHE_TTL` (more than 10 minutes by default),
   so Forgejo fetches the new list.
3. Point `key_file` at the new key, or replace the file in place.
4. One hour after step 3, when the last token signed with the old key has
   expired, publish the key list with the new key only.

When the spoke serves the key list itself (`serve_key_list: true`, see
[Let the spoke serve the key list](#let-the-spoke-serve-the-key-list)), the
same order becomes:

1. Write the new key to its own path and add that path to
   `previous_key_files`, leaving `key_file` on the old key, and apply the
   config. `previous_key_files` only publishes a key and never signs with
   it, so the served list now holds both keys and tokens are still signed
   with the old one.
2. Wait longer than Forgejo's `CACHE_TTL`, plus the one-minute
   `Cache-Control` max-age of the served list if a cache sits in front of the
   spoke.
3. Point `key_file` at the new key and `previous_key_files` at the old one.
   New tokens are signed with the new key, and both still verify.
4. One hour after step 3, remove the old key from `previous_key_files`.

The served list re-reads a key file when its size, mode or modification
time changes, so replacing a file in place is picked up without a restart.

#### The key host is a git dependency

Forgejo keeps no stale copy of the key list. If the host that serves it at
`issuer` is unreachable for longer than the cache window (`CACHE_TTL`, 10
minutes by default), Forgejo refuses every JWT, and every clone and push on a
Forgejo repo fails until the host is back. Run the key host with the same
availability you expect from git.

#### Host the key list

Any https web server can serve the two files `hive forge key-list` writes.
Forgejo is strict about how it fetches them. Apart from the issuer form,
which Hive checks itself, and the private-address rule, which has its own
`ALLOWED_DOMAINS` error, a broken rule shows up only as `invalid issuer` when
you create the integration, or as `Authentication failed` on a clone:

- Forgejo refuses any scheme but https, and the certificate must be one
  Forgejo trusts.
- Hive accepts only `https://host[:port]`, with no path, query or fragment,
  as the issuer, and refuses any other `issuer` at config load and in
  `hive validate`. So the files sit at the root of the host:
  `/.well-known/openid-configuration` and `/jwks.json`.
- Forgejo follows no redirects. Serve both paths directly, with no login
  page, no `http` to `https` redirect and no trailing-slash redirect in front
  of them.
- `jwks_uri` in the discovery document must be on the issuer's host.
  `hive forge key-list` writes it that way; do not move `jwks.json` to
  another host.
- Forgejo reads at most 16 KiB of each response. The files `hive forge
  key-list` writes for two keys are under 2 KiB.
- A host on a private address needs `ALLOWED_DOMAINS`, as described above.

For example, with nginx, and `DIR` the directory you passed to `--out`:

```nginx
server {
    listen 443 ssl;
    server_name keys.example.com;
    ssl_certificate     /etc/ssl/keys.example.com.crt;
    ssl_certificate_key /etc/ssl/keys.example.com.key;
    root DIR;
    location = /.well-known/openid-configuration { default_type application/json; }
    location = /jwks.json { default_type application/json; }
    location / { return 404; }
}
```

Check the host from a machine on Forgejo's network before you create the
integration. Both requests must answer 200 with JSON, and no redirect:

```sh
curl -sS -o /dev/null -w '%{http_code} %{redirect_url}\n' https://keys.example.com/.well-known/openid-configuration
curl -sS -o /dev/null -w '%{http_code} %{redirect_url}\n' https://keys.example.com/jwks.json
```

#### Let the spoke serve the key list

Instead of a separate key host, the spoke's dashboard can serve both
documents itself, so the key host is up whenever the hive that mints the
tokens is up ([#19996](https://github.com/hivecommons/hive/issues/19996)).
It is off by default. Turn it on only when `issuer` is the dashboard's own
https origin:

```yaml
forgejo:
  integration:
    issuer: https://hive.example.com          # the dashboard's own origin
    key_file: /etc/hive/forgejo-jwt.pem
    serve_key_list: true
    previous_key_files:                       # optional: published, never signs
      - /etc/hive/forgejo-jwt.old.pem
    audiences:
      contributor: "<audience>"
```

- The dashboard then answers `GET /.well-known/openid-configuration` and
  `GET /jwks.json` with no login. They are the only anonymous paths this
  adds, and only while `serve_key_list` is on; with it off both answer 404
  like any unknown path. A hosted spoke's ingress passes the two paths
  through to the spoke the same way.
- Both documents are rendered from `key_file` and `previous_key_files` and
  hold public keys only: the modulus and exponent of each key, its key ID,
  the issuer and the `jwks_uri`. No private key material and no file path is
  served.
- The routes serve GET only, with `Content-Type: application/json` and
  `Cache-Control: public, max-age=60`, and are rate limited per client
  address. Behind a reverse proxy every request shares the proxy's address,
  so the limit is then shared too; Forgejo fetches each document only once
  per `CACHE_TTL`.
- If `key_file` cannot be read, both paths answer 503 and the dashboard logs
  why, and Forgejo refuses new tokens once its cached copy expires. A
  `previous_key_files` entry that cannot be read is left out of the list and
  logged; `hive validate` reports it.
- `previous_key_files` holds key files in the same form and mode as
  `key_file`, at most four of them. They are published and never used to
  sign, and only their public half is served.
  It is refused without `serve_key_list`: with a separate key host, pass the
  old key to `hive forge key-list --key` instead.
- The issuer rules above still apply and are checked at config load: an
  https origin with no path. Your reverse proxy must pass both paths through
  with no authentication and no redirect, and a spoke Forgejo reaches on a
  private address still needs `ALLOWED_DOMAINS`.

Check the two paths with the `curl` commands above, pointed at the
dashboard's origin, before you create the integration.

### Do not confuse `project.forge` with `github.forge`

Two unrelated settings share the word "forge", and mixing them up is the most
likely way to break a working hive:

| Key | Meaning | Values |
| --- | --- | --- |
| `project.forge` | Which forge **family** a spoke executes against — selects the `pkg/forge` adapter (read by the dashboard, the governor, the forge relays and the merge relay; see above) | `github`, `gitlab`, `gitea`, `forgejo` |
| `github.forge` | Which GitHub **instance** this hive's App and repos live on — drives App ID, app slug, and API URL | a GitHub host label |

`github.forge` is part of the GitHub App identity system and is fully live. Do
not set it to `gitlab`, `gitea` or `forgejo`; those are not GitHub hosts and it
is not that kind of setting.

## If you evaluate the adapters anyway

Should you exercise `pkg/forge` directly — from a test or your own program — the
tokens it expects are ordinary access tokens, not apps:

| Forge | Credential | Sent as |
| --- | --- | --- |
| GitLab | Personal, project, or group access token | `PRIVATE-TOKEN` header |
| Gitea / Forgejo | Personal access token | `Authorization: token <TOKEN>` |

Scope them to the repositories the hive would work on, with read access to
issues and merge/pull requests, plus write access to issue comments and labels if
you intend to exercise the comment/label/hold operations. A token may be omitted
entirely for unauthenticated reads of public projects; private projects and all
writes require one. Use a throwaway token — this is an evaluation path, not a
supported deployment. A hive on Forgejo can use short-lived JWTs instead; see
[Forgejo git credentials](#forgejo-git-credentials-one-short-lived-token-per-tier).

One further caveat if you do: Hive's egress proxy enforces ACMM policy only on
hosts registered for mode enforcement, which today are GitHub hosts, the Linear
API, and the hosts of every configured GitLab, Gitea and Forgejo repository
(`gitlab.gitlab_url`, `gitea.gitea_url`, `forgejo.forgejo_url` and each
`repo_policies[].forge_url`), where the per-forge hard denies apply too
([#22087](https://github.com/hivecommons/hive/issues/22087)). A host your
config never names is still tunneled without request-level ACMM enforcement.

## What full support would require

Listed so the size of the gap is legible, not as a plan of record. Each item
links to its tracker under [#22066](https://github.com/hivecommons/hive/issues/22066).

1. Per-repository routing of agent requests in a mixed hive. A hive with any
   repository on GitHub enumerates each repository on another forge through
   that forge's adapter and merges it through the adapter, but its agents'
   other requests still go to GitHub
   ([#22084](https://github.com/hivecommons/hive/issues/22084)).
2. The rest of the request relay on a forge-only hive: claim, close, PR-edit,
   review-posting and merge requests
   ([#22074](https://github.com/hivecommons/hive/issues/22074)).
3. Parity with Forgejo on the other forges: the sweeps and the clone relay on
   Gitea, which already clones, pushes, answers `hive-gh` reads and is
   registered with the egress proxy
   ([#22079](https://github.com/hivecommons/hive/issues/22079)); create seams on
   GitLab ([#22081](https://github.com/hivecommons/hive/issues/22081)), then clone,
   push, review and pipeline reads and sweeps
   ([#22082](https://github.com/hivecommons/hive/issues/22082)).
4. A forge-neutral agent execution path, since agents reach their forge through
   the `gh` CLI wrapper rather than through `pkg/forge`
   ([#22085](https://github.com/hivecommons/hive/issues/22085)).
5. The advisory report, merge gate and Gitea/GitLab PR stages moved off GitHub-only code
   ([#22086](https://github.com/hivecommons/hive/issues/22086)).
6. Credential plumbing for token-based forges alongside the GitHub App minting
   machinery, including per-tier scoping. Forgejo mints a short-lived token per
   tier for git and one for REST; GitLab and Gitea use one access token for
   everything, Gitea git on every tier included (see
   [Gitea git credentials](#gitea-git-credentials-one-shared-access-token)).
7. Webhook receivers and dashboard login providers for the non-GitHub forges,
   and egress-proxy registration for GitLab hosts: landed for GitLab and Gitea
   ([#22087](https://github.com/hivecommons/hive/issues/22087)); a
   `project.forge: gitlab` or `gitea` hive offers an OAuth sign-in with that
   forge's identity when `gitlab.oauth_client_id` / `gitea.oauth_client_id` is
   configured. Forgejo keeps its proxy registration only.
8. Nightly workflows against real instances: the full governor loop on Forgejo
   ([#22078](https://github.com/hivecommons/hive/issues/22078)), and smoke workflows for
   Gitea
   ([#22080](https://github.com/hivecommons/hive/issues/22080)) and GitLab
   ([#22083](https://github.com/hivecommons/hive/issues/22083)).

## See also

- [GitHub App setup](github-app-setup.md) — the supported path: app creation,
  permissions, Setup URL, and `/gh-setup`.
- [Getting started](getting-started.md) — first-session setup, including Step 0.
- [Troubleshooting](troubleshooting.md) — Forge App and credential symptoms.
- [Operator reference](operator-reference.md) — the full configuration surface.
- [Forge operation readiness bar](forge-readiness.md) — the per-forge conformance and live-exercise checklist that separates "adapters available" from "complete hive operation", and the proving-exercise-or-adapter-only decision ([#26029](https://github.com/hivecommons/hive/issues/26029)) it feeds.
