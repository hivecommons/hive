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
| [tunaos.org](https://tunaos.org) | Ran a self-hosted full hive (two ACMM L5/L6 spokes across 43 tuna-os repositories) until 2026-12-17; now runs [hive-lite](https://github.com/tuna-os/hive-lite), a lightweight fork of Hive (single binary, worker/reviewer/decider roles, crux reused as-is) | Production | [GitHub org](https://github.com/tuna-os); full-hive production evidence in [#5773](https://github.com/hivecommons/hive/issues/5773); fork switch and throughput evidence in [#24964](https://github.com/hivecommons/hive/issues/24964) |
| [Project Bluefin](https://github.com/projectbluefin) | Self-managed hive over `projectbluefin/dakota` and related repos, running at a measured ACMM level | Production | Confirmed by Bluefin's own docs ([docs.projectbluefin.io/factory](https://docs.projectbluefin.io/factory/)); operational feedback in [#4928](https://github.com/hivecommons/hive/issues/4928), [#6449](https://github.com/hivecommons/hive/issues/6449), [#6450](https://github.com/hivecommons/hive/issues/6450) |
| [Frostyard](https://github.com/frostyard) | Autonomous development operations for frostyard projects | Pre-production | |
| [Open Horizon](https://github.com/open-horizon) | Standardization and enforcement for code consistency | Pre-production | |
| [Open Horizon Services](https://github.com/open-horizon-services) | Ensuring code consistency over community contributions | Pre-production | |
| [Danathar](https://github.com/Danathar) | Autonomous development operations for Danathar projects | Pre-production | https://github.com/Danathar |



## Adopter Tiers

These tiers define the allowed values for the **Maturity Level** column in the
table above — they are not a separate list.

### 🥇 Production
Organizations running Hive in production environments. Organizations running a fork that reuses Hive's contracts (for example hive-lite) are listed here with the fork named in the description.

### 🥈 Pre-production
Organizations using Hive in development, staging, or pilot
environments.

### 🥉 Evaluation
Organizations actively evaluating Hive for future use.

---

*Want to be listed? We'd love to hear about your use case! Open a PR or reach out to the community on [Discord](https://hivecommons.dev/discord) or the [hivecommons-dev Google Group](https://hivecommons.dev/join).*
