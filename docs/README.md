# docs/

This directory holds contributor guides, design records and some older pages.
The current documentation lives in [`src/docs/`](../src/docs/); its full
catalogue is the [documentation map](../src/docs/documentation-map.md). Start
there unless you are looking for one of the pages below.

## Start here

- [Getting started as a first-time contributor](getting-started-contributing.md) — the end-to-end path for a first code or documentation contribution.
- [Local development](development.md) — prerequisites, build and test loop for the Go codebase.
- [Hive Commons repositories](repositories.md) — the sibling repositories developed alongside Hive.

## Running and configuring agents

- [Agent backend setup](backend-setup.md) — setup notes for the agent CLI backends.
- [Inference backends](inference-backends.md) — routing agents through OpenAI-compatible model gateways.
- [Running Goose unattended at scale with Hive](goose-at-scale.md)
- [Hive Hub — Backup & Disaster Recovery](HUB_DISASTER_RECOVERY.md)
- [Sharing one credential directory across spokes](constellation-shared-credentials.md) — when constellation spokes may draw on one provider account, and the `pool_id`, RWO/PVC and concurrent-refresh rules that follow.
- [GitHub App installation budget across spokes](constellation-github-app-budget.md) — why each spoke should have its own App installation, and what the hub shows when installations are shared.
- [Route recommendations](constellation-route-recommendations.md) — asking the hub which spoke should take a new repo, and why the answer is a recommendation only.
- [Runs](runs.md) — how a run is represented as a staged task lease.
- [Readiness-first preparation](readiness-preparation.md)
- [Outreach anti-spam and deduplication ruleset](outreach-antispam.md)

## Design records and RFCs

Proposals and designs here are not commitments; check each page for its status.

- [Hive Federation](federation-design.md)
- [RFC #4002: Re-entrant conversation-as-state turn model](rfc-4002-reentrant-conversation-state.md) and its [phased delivery roadmap](rfc-4002-phased-roadmap.md)
- [RFC #5691: Constellation hubs and coordinated spokes](rfc-5691-constellation.md)
- [RFC #5698: Backend capacity, model inventory, pacing, and placement](rfc-5698-backend-capacity-model-inventory-placement.md)
- [RFC #6825: Capability-aware contributor task assignment](rfc-6825-capability-aware-contributor-task-assignment.md)
- [RFC #17054: LLM-ranked knowledge advisor](rfc-17054-llm-ranked-knowledge-advisor.md)
- [RFC #19788: Hive Chat config assist (model-proposed, owner-confirmed config changes)](rfc-19788-hive-chat-config-assist.md)
- [RFC #21408: Betty's audio and turn-taking, with parts borrowed from Meetily and Pipecat](rfc-21408-betty-audio-and-turn-taking.md)
- [RFC #22085: A forge-neutral agent execution path](rfc-22085-forge-neutral-agent-execution.md)
- [RFC #22948: CI health advisor](rfc-22948-ci-health-advisor.md)
- [RFC #23833: More contributor backends, headless-first](rfc-23833-more-contributor-backends.md)
- [RFC #25283: Contributor MCP — official easy way for external agents to work Hive tasks](rfc-25283-contributor-mcp.md)
- [RFC #25721: A consistent, predictable issue-to-merge stage ladder](rfc-25721-consistent-issue-to-merge-ladder.md)
- [RFC #27251: Run Quorum in its own pod](rfc-27251-quorum-pod.md)
- [RFC #24265: Reduce human involvement in the merge and decision loop](rfc-24265-delegate-operator-merge-loop.md)
- [RFC #24999: Local model server and budget declaration for relays](rfc-24999-local-model-and-budget.md)
- [RFC #22969: Adaptive Experience System part 1 — Hive Skins, experience layers and the skin marketplace](rfc-22969-adaptive-experience-skins.md)
- [RFC #7629: Standby contributors](rfc-7629-standby-contributors.md)
- [RFC #24999: Local model backend and per-relay budgets](rfc-24999-local-model-and-budget.md)
- [RFC #24265: Reduce human involvement in the merge and decision loop](rfc-24265-delegate-operator-merge-loop.md)
- [RFC #24999: Local model server and budget declaration for relays](rfc-24999-local-model-and-budget.md)
- [Contribute-app distribution roadmap](contribute-distribution-roadmap.md)
- [Proposed upstream issue: Goose-at-scale guide](goose-at-scale-upstream-proposal.md)
- [OpenAI Symphony specification alignment review](design/symphony-spec-alignment.md)
- [Hive: Hub & Spoke presentation](presentations/hive-hub-and-spoke.html) (HTML slides)

## Moved or retired

These pages are kept so existing links keep working. Do not use them for the
current deployment.

- [Architecture](architecture.md), [Hive landscape and positioning](landscape.md) and [Advisory digest staleness](advisory-staleness.md) — redirects to their `src/docs/` pages.
- [Legacy v1 architecture](LEGACY-v1-architecture.md), [macOS support (launchd)](macos.md) and [Troubleshooting](troubleshooting.md) — retired v1 documentation.
- [Migrating from Hive v1 to v2](migration-v1-v2.md) — historical; both ends of the migration are retired.

## Other

- [Model rankings](model-rankings.md) — evidence breadth, difficulty mix, adjusted score and confidence tiers.
- [Head-to-head evaluation](contribute-eval.md) — the opt-in eval task mode: sandboxed same-issue runs, pairwise scoring, Bradley-Terry ratings and the optional blinded judge.
- [Consolidator proof run](consolidator-proof-run.md) — proof artifact from the consolidator bundling exercise; no code depends on it.
- [`readme/`](readme/README.md) — graphics and chart data used by the root README.
