<!--
AI contribution policy template from Hive Commons.
How to use it: https://github.com/hivecommons/hive/blob/v5/src/docs/ai-contribution-policy.md

1. Replace every {{PLACEHOLDER}}.
2. In section 10, keep ONE level block and delete the others.
3. Delete this comment and any "Optional" lines you do not want.
4. Save as AI_POLICY.md in your repository root, or in your organization's
   .github repository so it applies to every repository. Link it from
   CONTRIBUTING.md.
This template is not legal advice. Ask your foundation or counsel about
licensing questions specific to your project.
-->

# AI Contribution Policy

Last reviewed: {{YYYY-MM-DD}}

{{PROJECT_NAME}} welcomes contributions made with help from AI tools. This
policy says how to use them so maintainers can trust what they review. It
applies alongside [CONTRIBUTING.md]({{CONTRIBUTING_URL}}) and
[SECURITY.md]({{SECURITY_URL}}).

This policy is not legal advice. For background, read the Linux Foundation's
[Guidance Regarding Use of Generative AI Tools for Open Source Software Development](https://www.linuxfoundation.org/legal/generative-ai).

## 1. Scope

This policy covers {{SCOPE: "this repository" or "every repository in the
ORG organization"}}: code, tests, docs, commit messages, PR descriptions,
issues, reviews and security reports, made with any AI tool, including
agents. Using AI only to read, search or learn, with none of its output in
your contribution, is out of scope.

## 2. What is allowed

You may use AI tools to write, review, test, translate or explain a
contribution if you follow the rules below. We do not require a particular
tool. Check that your tool's terms do not limit use of its output in a way
that conflicts with our license.

## 3. Disclosure

Disclose AI help whenever a tool wrote or substantially changed part of your
contribution. Spell-checking, search and completions of a few words need no
disclosure.

- **PR description:** add a sentence saying which tool you used, what you
  used it for, and how you checked the result.
- **`Co-authored-by` is for people.** Do not use it to name a tool or model.
- Optional, if you run Hive: agent PRs are opened by your GitHub App, and
  their description ends with a footer naming the agent, backend and model
  (`-- hive: agent=NAME backend=BACKEND model=MODEL`). The
  `governor.attribution_trailer` setting controls it and is on by default.
- Optional, commit trailer: {{TRAILER: delete this line, or require a trailer
  such as `Assisted-by: AGENT:MODEL` on each commit a tool helped write.}}
  <!-- Background: the Linux kernel documented an Assisted-by commit trailer
  in 2026, later dropped the model name from it, and then removed it in
  favor of disclosure in the cover letter or PR description. Projects differ
  on this; a PR description note is the common baseline. -->

## 4. Human responsibility

- **If you submit it, you own it.** Review all AI output before you open a
  PR, and be ready to explain every change and answer review questions
  yourself.
- **Every agent has a responsible human**, named in {{AGENT_REGISTRY: for
  example MAINTAINERS.md}}, who answers for its output.
- Agent PRs pass the same required checks as human PRs. Section 10 says who
  may merge them.

## 5. DCO and sign-off

{{DCO_OR_CLA: keep the DCO text below, or replace it with your CLA process.}}

Every commit needs a [Developer Certificate of Origin](https://developercertificate.org)
sign-off (`git commit -s`).

- Sign only your own commits. Never add `Signed-off-by` for another person,
  an agent or a tool. An AI tool working for you must not sign off itself.
- {{AGENT_SIGNOFF: choose one. "Agents sign off only the commits they author,
  under their own bot identity." OR "Agents do not sign off; the responsible
  human reviews and signs each commit."}}
- Maintainers do not merge over a failing DCO check.

## 6. Licensing and copyright

- Contributions are accepted under {{LICENSE: for example Apache-2.0}}.
  Everything you submit must be compatible with it.
- Do not submit output that reproduces third-party code or text unless you
  have the right to contribute it, you keep its notices, and its license is
  compatible with ours. If output looks copied and you cannot tell from
  where, leave it out.
- Whether purely AI-generated material can be protected by copyright is
  unsettled and varies by country. Copied material keeps its original
  copyright. This does not change what you certify when you sign off.

## 7. Security reports

AI-assisted vulnerability reports are welcome. Before you file one, reproduce
the issue on a supported version, check that every file and function it
names exists, remove speculation, and disclose AI use. Report privately as
described in [SECURITY.md]({{SECURITY_URL}}). Unverified or invented reports
are closed.

## 8. Quality expectations

- Small, focused PRs that link an issue.
- A behavior change comes with a test that fails without it.
- Describe only what you actually did. Never claim checks you did not run.
- No bulk, unrequested changes without an accepted issue.

## 9. Non-compliant PRs

- Missing disclosure or sign-off: we ask you to fix it, and the PR waits.
- Low effort or cannot be explained: we may close it with a link to this
  policy.
- Fabricated content: we close it, and repeated cases go through the
  [Code of Conduct]({{CODE_OF_CONDUCT_URL}}) process.
- Agent PRs: a maintainer may close the PR, hold it, pause the agent, or
  lower the agent's autonomy level.

## 10. Agent autonomy

<!-- Keep ONE block below and delete the rest. Levels follow the AI Codebase
Maturity Model (ACMM): https://arxiv.org/abs/2604.09388 -->

<!-- Option A: no project-operated agents -->
This project does not run its own AI agents. Every change is opened and
merged by a person.

<!-- Option B: ACMM L1-L2, agents advise only -->
Our agents run at ACMM level {{L1 or L2}}. They observe and report findings,
and may post comment-only reviews. They do not open issues or PRs. People
open and merge all changes.

<!-- Option C: ACMM L3-L5, agents propose, humans merge -->
Our agents run at ACMM level {{L3, L4 or L5}}. They may open issues and PRs.
Every agent PR is labelled `hold`, and a maintainer reviews it and releases
the hold before it can merge. Agents never merge.

<!-- Option D: ACMM L6, merge on green -->
Our agents run at ACMM level L6. Eligible agent PRs merge automatically when
all required checks pass, in repositories where a maintainer has turned
auto-merge on: {{REPO_LIST}}. Auto-merge never skips a failing required
check, a DCO failure or a human-applied `hold`. Agent PRs to repositories
outside the project stay held for human review. The maintainer who turned
auto-merge on is accountable for what it merges.

At every level, agent reviews are advisory and never count as a required
human approval. Raising the level is a human decision, made by
{{DECISION_PROCESS: for example lazy consensus of maintainers}}.

## 11. Reviewing this policy

Maintainers review this policy every {{REVIEW_MONTHS: for example 6}} months,
and when foundation guidance changes. Changes are made by pull request.
