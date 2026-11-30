# CLI reference

Hive ships several command-line tools. This page lists each one, what it is
for, and where its full reference lives. Start here if you know you want a
command line but not which one.

| Command | Who uses it | What it does | Reference |
| --- | --- | --- | --- |
| `hive` | Operators | Runs the Hive service (governor, agents, and dashboard API). You normally start it through Docker Compose, Podman, or Kubernetes rather than by hand. | [Quick Start (Docker Compose)](quickstart-docker-compose.md), [Podman](quickstart-podman.md), [Kubernetes](kubernetes-deployment.md) |
| `hivectl` | Operators | Non-interactive client for a running hive's dashboard API: inspect state, manage agents, knowledge, beads, governor settings, claims, and review evidence. Includes `hivectl tui`, a full-screen terminal dashboard. | [hivectl](hivectl.md) |
| `crux` | Developers and operators | Command line for the agent runtime: run, list, tail, kick, and stop agents with no governor or dashboard. `crux serve` exposes the runtime over a local API. | [`crux` CLI](crux-cli.md), [`crux serve`](crux-serve.md) |
| `bd` | Operators and contributors | The bead work-ledger CLI: create, query, and update work items and knowledge entries. | [`bd` beads CLI](beads-cli.md) |
| `hive-gh` | Agents and developers | Compact GitHub CLI reads used inside agent sessions, with one-line denials from the GitHub proxy. | [Compact GitHub CLI reads](github-cli-compact.md) |

## Commands you type on GitHub

Maintainers also steer a hive with slash commands in issue and pull request
comments, such as `/hive` and `/fixed`. Those are not a local CLI; see
[Maintainer commands](maintainer-commands.md).

## Agent CLIs that Hive drives

Hive runs coding-agent CLIs (for example Claude Code, Copilot, Goose, and
Codex) as its backends. They are not Hive commands. For setup, see
[CLI backend setup](../../docs/backend-setup.md). For how their versions are
pinned, see [CLI pins and the automated pin bump](cli-pins.md).
