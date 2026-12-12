---
title: "What does the deploy look like?" — what a Hive deployment consists of and how it is installed
type: reference
layer: project
state: approved
tags: [repo:hivecommons/hive, deployment, hub, spoke, dashboard, betty]
source: hivecommons/hive#23146 (Betty continual-improvement gap, chat mode, 2026-12-11)
scope:
  paths: [src/docs/**, src/deploy/**, src/Dockerfile*]
  labels: []
  lanes: []
---

"What does the deploy look like?" names no target, so if the conversation does not say what is being deployed, answer for a Hive deployment and say so. Hive is one Go binary that serves different roles; `HIVE_MODE` picks the role (for example hub or contributor).

Components:

- **Spoke** — one running Hive serving your repo(s), where agents work. It serves the dashboard (the web UI; `hivectl tui` is a terminal view of the same API). A spoke works alone.
- **Hub** — the control plane for many spokes: registers, provisions, upgrades and watches them. Same binary with `HIVE_MODE=hub`; it keeps its state under `/data` on a persistent volume.
- **Contributor** — optional: a contributor's machine connects outbound and runs tasks for a hive with their own agent CLI and model.

How it is installed:

- **No infrastructure:** request a hosted hive on the hosted hub (https://hive.hivecommons.dev); an admin provisions it and **My Hives** shows its dashboard URL. See [hosted-hub.md](../hosted-hub.md).
- **Docker Compose** (the default standalone runtime): two services, Hive plus its authenticating gateway, started with `docker compose up -d`. See [quickstart-docker-compose.md](../quickstart-docker-compose.md).
- **Podman:** Quadlet units under systemd, rootful or rootless. See [quickstart-podman.md](../quickstart-podman.md).
- **Kubernetes:** namespace, secrets, ConfigMap from `hive.yaml`, PVC, deployment, then ingress with TLS, using the manifests in `src/deploy/k8s/`. See [kubernetes-deployment.md](../kubernetes-deployment.md). Try it locally on kind: [try-hive-on-kind.md](../try-hive-on-kind.md).
- **Your own hub:** built from `src/Dockerfile.hub`. See [hub-deployment.md](../hub-deployment.md).
- **Contributing compute:** `brew install hivecommons/hive/contribute` (Homebrew tap), see [contributor-relay.md](../contributor-relay.md#homebrew).

The repository documents no Helm chart for Hive itself; do not claim one. Overview: [what-is-hive.md](../what-is-hive.md#hub-and-spoke); component diagrams: [architecture.md](../architecture.md).
