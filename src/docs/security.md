# Security notes: log scrubbing and secret redaction

> **Scope:** this page covers log redaction only. For the operator-facing security model (Ed25519 sessions/SSO, key rotation, forced proxy egress and `CAP_NET_ADMIN`, supply chain), see [security-model.md](security-model.md); for the attacker-oriented view, see [security-threat-model.md](security-threat-model.md).

Hive wraps its structured `slog` handler with `pkg/logscrub`. The wrapper redacts recognized token-like strings before log records reach the underlying handler.

**This covers the Go process only.** The contributor relay is a separate Node process and does not use `pkg/logscrub` at all — it carries its own, independently written redaction. The two are described separately below, because they do not cover the same things. See [Two redaction layers, not one](#two-redaction-layers-not-one).

## What is scrubbed

The current redaction pattern replaces matches with `[REDACTED]` in:

- log messages,
- string-valued attributes,
- `encoding.TextAppender` and `encoding.TextMarshaler` attributes (including scrubbed marshal errors), checked in the order `slog.TextHandler` uses on Go 1.27+ (TextAppender first; Go 1.26 slog ignores TextAppender and renders MarshalText) so the scrubbed text matches what would otherwise have been rendered,
- `error` and `fmt.Stringer` attributes rendered to text,
- resolved `slog.LogValuer` attributes, recursively scrubbed by their resolved kind,
- attributes nested inside slog groups, and
- attributes attached with `logger.With(...)`.

Recognized patterns are:

- GitHub token prefixes `ghs_`, `ghp_`, `gho_`, `ghu_`, `ghr_`, and `github_pat_` followed by at least ten token characters.
- GitLab personal access tokens (`glpat-` followed by at least 20 characters from `[A-Za-z0-9_-]`).
- Google API keys (`AIza` followed by exactly 35 characters from `[A-Za-z0-9_-]`).
- JWT-like strings beginning with `eyJ` and containing three base64url segments.
- Hive canary values (`HIVE-CANARY-` followed by 48 hex characters).
- AWS access key IDs (`AKIA`/`ASIA` followed by 16 uppercase alphanumerics).
- `Bearer` authorization values of 16 characters or more. Format placeholders and shell/template variables such as `%s`, `%q`, `%v`, `$TOKEN`, `${TOKEN}`, and `{{ .Token }}` are not secrets and are left unchanged.
- PEM private-key blocks — RSA, EC, OpenSSH, DSA, encrypted, and PGP private-key blocks — redacted whole, including multi-line bodies.

The GitHub and JWT shapes live in the exported `logscrub.TokenPattern`, and the GitLab and Google API key shapes in the exported `logscrub.GitLabTokenPattern` and `logscrub.GoogleAPIKeyPattern`, which other packages (for example `pkg/ioscan`) reuse rather than duplicating; keep those the single source of truth.

Agent-facing sandbox stdout/stderr uses the same Go patterns with typed markers instead of the log marker: a masked span is shown as `<redacted:kind>`, for example `<redacted:bearer-token>`. That marker means the agent did not see the original bytes and must not quote the marker as code or infer what the hidden span contained. Logs and audit-shaped Go outputs continue to use `[REDACTED]`.

The cost endpoint also redacts the configured gateway API key from native-cost probe errors before returning the error text.

## Two redaction layers, not one

`pkg/logscrub` protects the **Go process**. The contributor relay (`bin/contributor-relay.js`) is a **separate Node process** that never loads it, and redacts on its own with a `redactTokens()` function. Both exist and both work — but they are separate implementations with separate pattern lists, and reading only the section above would leave you assuming a coverage the relay does not have.

The relay applies `redactTokens()` to agent output before it leaves the host: to the captured tmux tail, and to the combined stdout/stderr tail of a headless task. See [Contributor relay](contributor-relay.md).

### Where they differ

| Shape | `pkg/logscrub` (Go) | relay `redactTokens()` (Node) |
| --- | :---: | :---: |
| `ghs_` `ghp_` `gho_` `ghu_` `ghr_` | yes | yes |
| `github_pat_` | yes | yes |
| GitLab `glpat-` | yes | yes |
| Google API keys (`AIza…`) | yes | yes |
| JWTs (`eyJ…` triples) | yes | yes |
| `HIVE-CANARY-…` | yes | yes |
| AWS `AKIA`/`ASIA` keys | yes | yes |
| `Bearer <value>` | yes | yes |
| PEM private-key blocks | yes | yes |
| Slack/Discord webhooks and Slack tokens (`xox*`, `xapp-`) | yes | **no** |
| Backend provider credentials | no | Pi backend only |

Pattern and placeholder details worth knowing:

- **Minimum match length.** Both Go and the relay require 10 or more characters after GitHub prefixes (`{10,}`) and 20 or more after `glpat-` (`{20,}`). The open-ended bound is deliberate so a *longer* token is not redacted only in its prefix, leaking its tail ([#4267](https://github.com/hivecommons/hive/issues/4267)). The Google API key shape is the exception: `AIza` plus exactly 35 characters, so a longer run is not that key shape (both sides use the same bound).
- **Character class.** Both Go and the relay accept `[A-Za-z0-9_]` after every GitHub prefix, and `[A-Za-z0-9_-]` after `glpat-` and after `AIza`.
- **Placeholder text.** Both Go (for logs and audit records) and the relay write `[REDACTED]`.

When the relay's backend is Pi, `redactTokens()` additionally strips the configured provider credential values by literal substring match — a mechanism neither layer applies to GitHub tokens.

**The practical reading:** GitHub, GitLab (`glpat-`), Google API keys (`AIza…`), JWT, canary, AWS, `Bearer`, and private-key shapes are covered on both paths. Slack/Discord webhook URLs and Slack tokens (`xox*`, `xapp-`) are redacted in the hive's own logs and **not** in relay-forwarded agent output.

## When a redaction reaches an agent that is reading code

Redaction protects a log sink. It is a hazard for an agent, because a masked
line is indistinguishable from source: the placeholder sits exactly where the
characters the agent is reasoning about used to be.

This is not hypothetical. On [#8067](https://github.com/hivecommons/hive/issues/8067)
a reviewer agent quoted

```
printf 'header = "Authorization: ******"\n' "$TOKEN"
```

and reported that the format string contained no `%s`, so the credential was
never sent. The file said `Authorization: Bearer %s`. The reasoning was sound
and the conclusion was wrong, because a scrubber — not this one; Go writes
`[REDACTED]`, never a run of asterisks — had rewritten the text on the way in.
The review was published, so the mask reached the PR author looking like their
own code.

Two mitigations, in order of how much they are worth relying on:

- **The relay refuses to publish a review whose evidence is masked text.**
  `redactedQuoteRefusal`, `pkg/github/review_redaction_guard.go:82`, inspects
  the fenced blocks and inline code spans of a review body before the
  review-request watcher submits it. A body that quotes a redaction marker is
  quarantined with an error naming the quotation to re-read, and no review is
  posted. Prose *about* redaction is untouched — only text quoted as code
  counts. The marker vocabulary is `FindRedactionMarker`,
  `crux/logscrub/redaction.go:55`, which recognizes hive's own `[REDACTED]` and
  `[REDACTED-JWT]` alongside the `<redacted>`, `***REDACTED***` and bare
  `******` forms other layers emit — the layer that masks the text is not
  always one of ours.
- **The reviewer prompts say so.** `groundingSection`
  (`pkg/review/prompts.go:74`) and the reviewer policies
  (`policies/reviewer-queue.md`, `policies/reviewer-advisory.md`) tell the
  reviewer that a mask is a hive artifact, never a defect, and that a line
  carrying one must be re-read from the repository before it is quoted.

Note the design principle this shares with the turn model: `Clone`/`Step`
deliberately do **not** scrub, precisely so an agent never reads redacted
content back as fact (see
[design/reentrant-turn-model.md](design/reentrant-turn-model.md)). Scrub on the
way *out*, to a sink; never on the way *in*, to a reasoner.

## Limits

- Scrubbing is pattern-based, not a general secret scanner. A secret with another shape can still appear if code logs it directly.
- A redaction that lands in text an agent reads is a correctness hazard, not just a lossy log. See the section above; `pkg/logscrub` cannot tell whether its caller is writing to a sink or to a model.
- Non-text slog values (such as ints, bools, slices, maps, and structs without the text interfaces above) are passed through unchanged. Strings inside arbitrary containers are not recursively scrubbed; a `slog.LogValuer` resolving to such a container has the same limitation.
- Errors, Stringers, TextAppenders, and TextMarshalers are forwarded as scrubbed strings, even if they also implement `json.Marshaler`. JSON log consumers may therefore see a string where they previously saw a number or object.
- `pkg/logscrub` redaction happens in the Hive logging path. Data written by external tools, agent CLIs, or third-party proxies is not automatically covered unless it flows through Hive's scrubbed logger. Agent terminal output forwarded by the contributor relay is a partial exception — it is redacted, but by the relay's own narrower pattern list, not by `pkg/logscrub`.
- The two layers can drift. They are separate implementations with no shared source of truth, so a pattern added to one does not appear in the other; the table above is accurate as of writing and worth re-checking against both implementations before relying on it.
- False positives are replaced with `[REDACTED]`; there is no runtime allow-list or custom pattern configuration today.

## Operator checks

To validate a deployment, emit a test log through Hive code or a local unit test using a fake `ghp_...` value and confirm that only `[REDACTED]` reaches the configured log sink. Never test with a real credential.
