---
title: Secret env-var names are a cross-module wire contract pinned by secret_env_contract.txt — update the registry and the crux strip list together
type: gotcha
layer: project
state: approved
tags: [repo:hivecommons/hive, ci, testing, architecture, security]
source: hivecommons/hive#29169 (architect finding, pinned in the same issue)
scope:
  paths: [src/crux/agent/manager_tmux_env.go, src/pkg/hub/spoke/keys.go, src/pkg/hub/hub_env_key_aliases.go, src/pkg/terminalassert/**, src/pkg/dashboard/terminal_session_gate.go, src/internal/testutil/secret_env_contract.txt]
  labels: []
  lanes: []
---

Before renaming, retiring or adding one of the hive process's secret
environment-variable names — `HIVE_TERMINAL_KEY`, `HIVE_HEARTBEAT_KEY`,
`HIVE_SESSION_KEY`, `HIVE_INVITE_KEY`, `HIVE_HUB_SECRET`,
`HIVE_TTYD_CREDENTIAL`, `HIVE_TTYD_ATTACH_KEY`, `HIVE_DASHBOARD_TOKEN`,
`DASHBOARD_AUTH_TOKEN` — know that the name is a wire contract between the
two Go modules under `src/`. The root module declares it at the leaf
(`pkg/hub/spoke`, `pkg/terminalassert`, the dashboard's session gate,
`pkg/tui/client`); the nested crux module hand-copies it into
`inheritedCredentialEnvVars` (`crux/agent/manager_tmux_env.go`), the tmux
credential strip list that keeps hive-process secrets out of every agent
pane. crux deliberately never requires the root module (`src/go.work` keeps
it consumable on its own), so it cannot import a single one of those
declarations — every crux-side spelling is a hand copy.

The gate is the checked-in registry
`src/internal/testutil/secret_env_contract.txt`. Its root-side half
(`secret_env_contract_test.go` in `src/internal/testutil`) requires each
listed leaf declaration to exist and hold the registered name (an entry with
no owning declaration must still appear as a quoted literal in a root-module
source file). Its crux-side half
(`crux/agent/manager_tmux_env_contract_test.go`, skipped when the module is
built standalone) requires the strip list to cover every registry name. So a
root-side rename fails CI until the registry follows, and then fails again
until the strip list follows. Inside the root module, `pkg/hub`'s copies of
the spoke-side names must be declared as aliases of the spoke leaf
(`hub_env_key_alias_test.go` in `pkg/hub`, the `#6719` pattern from
`terminal_key_alias_6719_test.go`), never as independent literals.

Adding a hub-injected per-hive secret: declare the name once at the spoke
leaf, list it in the registry, and add it to the strip list — all in the same
PR; the crux coverage test fails until the strip list carries it. Removing a
name is a deliberate retirement: delete the registry line and the owners in
the same change. The wire-contract ratchet
(`wire_contract_ratchet_test.go`) does not cover this seam — its literal
classes are `X-Hive-*` headers and `/data/...`, `/tmp/.hive-*`,
`/var/run/hive*` paths, and env-var names match no class.
