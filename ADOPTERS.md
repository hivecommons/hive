# Adopters

Listed below are organizations that have adopted, or benefitted from, Hive in one way or another. We are delighted to welcome them to the Hive Commons community. If you are using Hive in your organization we would love to add you to the list below. You can open a pull request against this file directly.

## How to Add Yourself

1. Fork this repository
2. Add your organization to the table below using the schema: `| Organization | Description | Maturity Level | Further Information |`, where **Maturity Level** is one of the [adopter tiers](#adopter-tiers): `Production`, `Pre-production`, or `Evaluation`
3. Open a pull request with the title: `📖 docs: add <Organization> to ADOPTERS.md`

> ⚠️ **Maintainer note**: When opening PRs that restructure this file, always preserve existing adopter entries. Do not replace the file with a blank template.

## Adopters List

| Organization | Description | Maturity Level | Further Information |
| --- | --- | --- | --- |
| [KubeStellar Console](https://github.com/kubestellar/console) | Autonomous maintenance of the Console codebase — issue triage, fixes, review, and merge | Production | |
| [tunaos.org](https://tunaos.org) | Ran a self-hosted hub coordinating two ACMM L5/L6 spokes across 43 tuna-os repositories until 2026-12-17, when the fleet was torn down and moved to the hive-lite community fork | Production (until 2026-12-17) | [GitHub org](https://github.com/tuna-os); full-hive production evidence in [#5773](https://github.com/hivecommons/hive/issues/5773); fork switch and lite-era throughput evidence in [#24964](https://github.com/hivecommons/hive/issues/24964); [fork positioning](ROADMAP.md#community-forks-hive-lite) |
| [Project Bluefin](https://github.com/projectbluefin) | Self-managed hive over `projectbluefin/dakota` and related repos, running at a measured ACMM level | Production | Confirmed by Bluefin's own docs ([docs.projectbluefin.io/factory](https://docs.projectbluefin.io/factory/)); operational feedback in [#4928](https://github.com/hivecommons/hive/issues/4928), [#6449](https://github.com/hivecommons/hive/issues/6449), [#6450](https://github.com/hivecommons/hive/issues/6450) |
| [Frostyard](https://github.com/frostyard) | Autonomous development operations for frostyard projects | Pre-production | |
| [Open Horizon](https://github.com/open-horizon) | Standardization and enforcement for code consistency | Pre-production | |
| [Open Horizon Services](https://github.com/open-horizon-services) | Ensuring code consistency over community contributions | Pre-production | |
| [Danathar](https://github.com/Danathar) | Autonomous development operations for Danathar projects | Pre-production | https://github.com/Danathar |



## Adopter Tiers

These tiers define the allowed values for the **Maturity Level** column in the
table above — they are not a separate list. A row whose deployment has since
ended or moved off Hive keeps its tier with a dated qualifier, e.g.
`Production (until 2026-12-17)`, recording what was reached and when it
stopped holding.

### 🥇 Production
Organizations running Hive in production environments.

### 🥈 Pre-production
Organizations using Hive in development, staging, or pilot
environments.

### 🥉 Evaluation
Organizations actively evaluating Hive for future use.

---

*Want to be listed? We'd love to hear about your use case! Open a PR or reach out to the community on [Discord](https://hivecommons.dev/discord) or the [hivecommons-dev Google Group](https://hivecommons.dev/join).*
