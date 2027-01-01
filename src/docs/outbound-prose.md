# Outbound text: no em-dashes

Nothing hive or its agents send out of the hive may contain an em-dash
(U+2014), or an en-dash (U+2013) used as a dash. This page lists where that
rule is enforced and how CI keeps new send paths from skipping it
([#18970](https://github.com/hivecommons/hive/pull/18970),
[#19103](https://github.com/hivecommons/hive/issues/19103)).

## The filter

There is one filter, `src/crux/prosefilter`. The root module reaches it
through `src/pkg/prosefilter`, which only delegates. The filter lives in the
`crux` module so the egress proxy, which cannot import `pkg/`, uses the same
function.

- `Sanitize` rewrites multi-line Markdown prose. An em-dash becomes ` - `
  (or `- ` / ` -` at the start or end of a line). An en-dash with spaces on
  both sides becomes ` - `. An en-dash in a range such as `3-5` written with
  U+2013 is left alone.
- `SanitizeTitle` does the same for a single line.
- `SanitizeJSON` applies the same rule to the string values under named keys
  of a JSON document, at any depth, and leaves every other value unchanged.
- Fenced code blocks, inline code spans and blockquote lines are never
  changed, because they carry quoted or pasted content.

Agents are also told the rule in every kick (the plain-dash rule in the kick
header), so most text never needs rewriting.

## Where it applies

| Path | Boundary | Filtered |
| --- | --- | --- |
| Agent relay requests (PR, issue, comment, review bodies and titles) | `relayBody`, `CreatePR`, the issue-request watcher (`src/pkg/github`) | yes |
| Agent GitHub writes through the egress proxy (`gh api`, `gh pr comment`, `gh pr create`, REST and GraphQL) | `sanitizeAgentWriteProse` in `src/crux/proxy/outbound_prose.go` | yes |
| Agent Linear writes through the egress proxy | same, Linear mutation variables | yes |
| Agent commit messages | HEAD commit message in the push broker (`src/crux/pushbroker/commit_message.go`) | yes, HEAD only (see below) |
| Hive-signed commits (`createCommitOnBranch`) | `src/pkg/github/pr_request_signed.go` | yes |
| Squash and merge commit messages hive writes | `MergePRVia` in `src/pkg/github/pullrequest.go` | yes |
| Hive-rendered GitHub comments, issues and status notes | source templates | enforced at the source by the emit ratchet |
| ntfy, Slack and Discord webhook alerts | `notify.(*Notifier).Send` | yes |
| Slack DMs from the hub | `hub.sendSlackDM` | yes |
| Discord bot messages, embeds, edits, threads, topics | `discord.(*Bot).do`, `setChannelTopic` | yes |
| Hub Discord webhooks (requests, GitHub activity feed) | `hub.postDiscordRequestWebhook`, `hub.(*GitHubActivityFeed).postDiscord` | yes |
| Hub ntfy alert | `hub.(*HubServer).pushAuthAuditAlert` | yes |
| Meeting chat and spoken text (Quorum `chat.post`, `say`, `say.prewarm`) | `meetings.(*Client).post` | yes |
| Hub-filed GitHub issue titles (self-reports, feedback) | `hub.postHubGitHubIssue` | yes |
| Hub-filed issue bodies, seen-log comments and affected-hives edits | `pkg/fleetreport` templates | emit ratchet (the affected-hives block is parsed back from the issue by its separators, so it is not rewritten after rendering) |
| Linear advisory digest | `LinearAdvisoryPoster.PostDigest` filters before its skip-if-unchanged compare; the footer marker is now plain ASCII and the old em-dash marker is still recognised | yes |
| Linear and Jira work-source writes | `worksource.linearGraphQL`, `worksource.(*jiraSource).doJSON` | yes |
| Linear agent activity | `linearagent.doGraphQL` | yes |
| DIBS inbox ideas | `inbox.(*DibsDestination).Deliver` | yes |
| GitLab, Gitea and Forgejo writes | `pkg/forge` | emit ratchet |
| Email replies | no sender is wired yet | not applicable |

## The egress proxy

An agent that writes to GitHub itself talks to GitHub through the hive's MITM
egress proxy. Before #19103 the relay forwarded an allowed write verbatim, so
an agent's `gh api` comment kept its em-dashes even though hive's own writes
were filtered. The proxy now rewrites, just before forwarding:

- REST JSON bodies: `body`, `title` and `message` at any depth, which covers
  issue and PR comments, PR and issue titles and bodies, review bodies and
  their inline `comments[].body`, review-thread replies and contents-API
  commit messages.
- GraphQL mutation variables: `body` and `title` when the document names a
  comment, review, review-thread reply, PR or issue mutation (`addComment`,
  `addPullRequestReviewComment`, `addPullRequestReviewThreadReply`,
  `createPullRequest`, `updatePullRequest`, `createIssue`, `updateIssue` and
  the related review and comment-edit mutations). The query text is never
  changed, so a string literal written inline in the query is not rewritten.
- Linear mutation variables: `body`, `title` and `description`.

It never changes a body that is not JSON, a body that declares a non-JSON
`Content-Type`, any other field, git smart-HTTP or LFS traffic, or the hive's
own control-plane requests. A body over 1 MiB is forwarded unchanged rather
than truncated. When a body changes, its `Content-Length` is recomputed. One
debug line records the agent, method, path and the number of fields and dashes
changed, never the text.

## Commit messages

A commit message travels inside the pushed git objects, so it cannot be
rewritten in transit without changing object ids. The push broker, which
already amends an agent's HEAD commit for the trailing-newline rule, rewrites
the HEAD commit message with the same filter before pushing. Only HEAD is
rewritten: an older commit in the same push keeps its message, because the
broker never rebases an agent's branch. The rewrite is best-effort: if the message cannot be
read or amended, the broker logs a warning and pushes the commit unchanged. Hive squash-merges, and the squash
commit message it writes is filtered, so the commit that lands on the default
branch is clean either way. On the hub, agent workspaces have hooks disabled
(`core.hooksPath=/dev/null`), so this is done by the broker rather than a
`commit-msg` hook. A contributor container is the exception
([#26730](https://github.com/hivecommons/hive/issues/26730)): it pushes
straight to GitHub, past the hub's broker and egress proxy, so the container
entrypoint installs `bin/lib/contributor-commit-msg.sh` as the `commit-msg`
hook of every repository it clones from launch on (through
`init.templateDir`, so a repository's own hooks keep working). The hook
removes a `Co-authored-by:`, `Assisted-by:` or `Generated-by:` naming a coding
tool, a line that is only a footer crediting one, and every `Signed-off-by:`
except the committer's own, and refuses a commit made as a coding tool or one
whose only sign-off is somebody else's. It is skipped by `git commit
--no-verify`, by a clone that existed before the container started, by a
repository that sets its own `core.hooksPath`, and by a commit whose author
was overridden with `git commit --author` to a coding tool (the hook only
judges commits the committer also authored).

### Worker git hooks

A `Signed-off-by:` certifies origin under the DCO, and a tool or a model
cannot do that: CONTRIBUTING.md ("Multi-author and agent PRs") forbids a bot
sign-off. Models add one anyway, beside the real one, and the container hook
did not reach a clone left in the workspace by an earlier run, a contributor
in local mode, or a local worker (`bin/scanner-worker.sh`,
`bin/reviewer-farm.sh`)
([#26730](https://github.com/hivecommons/hive/issues/26730)). Those launch
paths (`bin/agent-launch.sh` where `bin/lib` ships beside it, the container
entrypoint, and the local-mode `contribute-hive` recipe) now give the agent
`core.hooksPath` through its environment, as a `GIT_CONFIG_*` pair, pointing
at shims that run `bin/lib/agent-git-hook.sh`. No git config file is written,
and every repository the agent commits in is covered, old clones included.

- `prepare-commit-msg` and `commit-msg` remove a `Signed-off-by:` naming an AI
  tool or a model from a commit the committer authored and print each line
  removed. Git still runs `prepare-commit-msg` with `git commit --no-verify`. Every other
  line stays. It never refuses a commit; when no sign-off is left it says so
  (`git commit --amend -s --no-edit` adds the committer's own), and the DCO
  check is what judges that.
- `pre-push` refuses a push when one of the outgoing commits the committer
  both authored and committed still carries such a line, for example in a
  commit made before the worker hooks were installed. The hook names the
  commit and the line. `git commit --amend --no-edit` runs the commit hooks
  again and clears it.
  Other people's commits and merges are not judged: a commit somebody else
  authored keeps its message through the commit hooks, so the push gate leaves it
  alone too — the worker cannot clean what a rebase or a cherry-pick left
  under the worker's committer identity.
- Every hook name then runs the repository's own hook: the one in its hooks
  directory or in the `core.hooksPath` its own configuration names.

The relay's lent push (`bin/lib/fix-push.js`) refuses a fix push whose
commits carry such a sign-off, the same way. It walks the first-parent line
from the PR head only, and skips a commit whose author is not its committer,
so base-branch history a merge brought in and somebody else's cherry-picked
commit do not refuse the push: the worker cannot amend a commit that already
landed.

**Agent co-authors are removed by default**
([#28004](https://github.com/hivecommons/hive/issues/28004)). The hooks and the
lent push treat a `Co-authored-by:`, `Assisted-by:` or `Generated-by:`
naming a tool, and a line that is only a footer crediting one ("Generated
with", "Made with" and the like), like the sign-off: removed at commit time,
refused at push and lent push. The name is read as a whole, however the tool
spells it; `testdata/ai-credit-lines.txt` is the table of spellings. A local
worker also starts Claude Code with its attribution
keys off (`--settings`), and the container seeds `includeCoAuthoredBy: false`
into the Copilot CLI's `settings.json` when the key is absent. A human's
`Co-authored-by:` is never touched. `HIVE_AGENT_STRIP_AI_COAUTHORS=false` (also
`0`, `off`, `no`) in the worker's environment leaves the tool lines alone, for a
hive whose repositories accept them. It is an environment variable and not a
`hive.yaml` key because every step it governs runs in the worker's own process,
on a contributor's machine or container, where the hub's configuration is not
read. It does not change the hub's own filters below
(`HIVE_AGENT_AI_ATTRIBUTION_FILTER`, [#20620](https://github.com/hivecommons/hive/issues/20620))
or the contributor container's `commit-msg` hook above, which keep removing
tool co-authors from hive lanes' and container commits as before.

The hooks fail open: an error in them never blocks a commit or a push, and
`HIVE_AGENT_AI_ATTRIBUTION_FILTER` set off turns them off. The match list is
`bin/lib/ai-trailers.sh`, one shell copy read by the hooks, the lent push and
the pull request check; a Go test fails when it and
`src/crux/prosefilter/attribution.go` disagree. The hub image carries
`agent-launch.sh` without `bin/lib`, so hub lanes get no hook and stay with
the broker and the proxy.

## AI tool attribution

Coding CLIs credit themselves by default: Claude Code adds
`Co-Authored-By: Claude <model> <noreply@anthropic.com>` to every commit and a
"Generated with Claude Code" line to every PR body, and the Copilot CLI adds a
`Co-authored-by: Copilot` trailer. None of it may reach a hive commit or PR
([#20620](https://github.com/hivecommons/hive/issues/20620)).

- **At the source.** Every Claude settings file hive seeds (the shared
  `~/.claude/settings.json` interactive agents read, both inference-agent
  files, and the contributor container's staged `~/.claude/settings.json`)
  carries `"attribution": {"commit": "", "pr": ""}` and the older
  `"includeCoAuthoredBy": false`. Both are merged in only when absent, so an
  operator's explicit value wins within the settings file. Contributor
  launches for Claude Code and LiteLLM pass the keys with `--settings` by
  default, overriding the staged attribution values. The worker's
  `HIVE_AGENT_STRIP_AI_COAUTHORS` switch controls this launch override.
  A sandbox Job seeds no settings file, so its Claude command line passes the
  same keys with `--settings`.
  Every agent kick also carries the house rule not to credit an AI tool,
  which covers the other backends.
- **Push broker.** The HEAD commit amend that rewrites dashes also removes the
  lines when the lane authored HEAD. An older outgoing lane commit that still
  carries one is fixed by replaying the outgoing commits onto the base with
  the lines removed: trees, authors, committers, dates and every other line
  are kept, and the push stays a fast forward. On the lane's own commits the
  removal includes a `Signed-off-by:` naming an AI tool; everything else
  keeps its `Signed-off-by:`. Only
  when that is not possible (a merge in the range, a range that does not sit
  on the base, a person's commit that would have to move) is the push
  refused, naming the line to remove. Merge commits are not judged.
- **Egress proxy, pushes.** An in-pod lane push whose own commits (merges
  included) carry one is refused with the line to remove (the proxy cannot
  rewrite pushed objects).
  This matches the sign-off rules the proxy already enforces on pushes, and
  like them it runs only where the proxy reads the push.
- **Egress proxy, text.** The same JSON text fields the dash filter covers (PR
  and issue bodies, comments, contents-API commit messages, GraphQL mutation
  variables) lose the lines.
- **Hive's relays.** The PR, issue and comment bodies hive posts for an agent
  (`hive-open-pr`, the write-surface relays, the forge request relay) lose the
  lines, and so does the App-signed re-author commit built from the branch
  commits.
- **Squash merges hive performs.** The squash body hive rebuilds from the
  branch commits drops the lines, and a `Signed-off-by:` naming an AI tool
  with them when another sign-off stays on the branch
  ([#26730](https://github.com/hivecommons/hive/issues/26730)); the App-signed
  re-author commit follows the same rule. Each removed line is logged with the
  commit it came from.
- **Pull request check.** "Sign-off survives the squash"
  (`src/scripts/check-squash-signoff-attribution.sh`) fails a commit that
  carries a `Signed-off-by:` naming an AI tool or a model beside a real one
  (`tool-signoff`); before, the real sign-off was enough for it to pass. This
  repository also sets `AI_TRAILER_CHECK_MODE=fail`, so the check fails an AI
  tool's co-author line too. Unset, agent co-authors are not judged.

Two kinds of line always match. The first is a `Co-authored-by:`,
`Assisted-by:` or `Generated-by:` whose name or address identifies an AI tool: a
tool's own address such as `noreply@anthropic.com`, a GitHub noreply address of
an AI account such as `Copilot`, or a name such as `Claude Opus 5.5`. The second
is a line that is only a footer crediting a tool, such as "Generated with Claude
Code", "Made with Cursor" or "This commit was generated by Claude Code". The
name is read as a whole, in any case and with or without an address: every word
must be a tool's name, a word tools put beside it or a version, so `Claude`,
`Copilot CLI` and `GPT-5 via Codex` match and `Claude Dupont` does not.
`Co-authored-by: Claude <claude@example.com>` is a person.
`testdata/ai-credit-lines.txt` is the table of spellings every copy is tested
against.

A third kind is a `Signed-off-by:` naming an AI tool, never on a person's
commit: the push broker removes it from a commit a hive lane wrote itself and
the egress proxy refuses it there, the worker git hooks remove it from a commit
the committer authored, and a squash message hive builds drops
it when the branch carries another sign-off
([#26730](https://github.com/hivecommons/hive/issues/26730)). A tool cannot
certify the DCO, and the real sign-off stays. The address is optional in both
trailers: the bare `Signed-off-by: Claude Code` matches too. A human co-author,
including one named Claude or one who works at an
AI vendor, and every other `Signed-off-by:` are kept. Lines inside a closed fenced
code block or a blockquote are quoted content and are left alone. Commits
already on a forge are never rewritten, and a merge hive does not compose
(a squash GitHub or Prow composes, or a merge or rebase that lands the branch
commits themselves) keeps whatever the branch commits say.

## Switch

`HIVE_AGENT_PROSE_FILTER` turns off the rewriting of text an agent wrote
itself (its writes through the proxy and its HEAD commit message). It is on by
default; `false`, `0`, `off` or `no` turns it off. Text hive composes is always
filtered.

`HIVE_AGENT_AI_ATTRIBUTION_FILTER` does the same for the AI attribution rules
above (proxy text, proxy push refusal, broker amend and refusal). It is on by
default and takes the same off values. The squash message hive builds is
always filtered.

## CI guards

- `TestOutboundSitesInventory` (`src/pkg/prosefilter/outbound_sites_test.go`)
  scans every non-test Go file under `src/pkg`, `src/cmd` and `src/crux` for
  functions that send an HTTP request with a body. Each one must be listed in
  its inventory as filtered (it calls the filter), filtered upstream by a
  named function that calls the filter, a hive template under the emit
  ratchet, or machine traffic with a reason. A new sender that is not listed
  fails CI, as does a filtered site that stops calling the filter. The test
  also pins the proxy, push broker, relay, PR, merge and notification
  boundaries.
- `TestNoNewDashesInEmittedText` (`src/pkg/prosefilter/emit_guard_test.go`)
  is a ratchet on hive's own templates: the dash count of each emitter file
  may only go down.

## Follow-ups

- GraphQL string literals inlined in the query text are not rewritten.
- Commits other than HEAD in a multi-commit push keep their messages.
- `pkg/fleetreport` still renders ` - ` separators as em-dashes in the
  affected-hives block and the seen log (held by the emit ratchet). Moving
  them to plain hyphens needs a parser that accepts both forms for issues
  already filed.
