# RFC #24999: Local model server and budget declaration for relays

Status: proposed. Decisions are listed at the end and are for clubanderson. Nothing here is implemented. Forager items H19 and H20 of #24846.

Scope: a saved relay's configuration (`profiles.yml` relay entries, `hivectl hives relay edit`), the launcher's container networking for one endpoint, and the quota guard's handling of "no reading". Assignment, trust tiers and hub protocol are not changed.

## Context

Since H5 a relay with no usable quota reading is held with `quota_unmeasurable` when its tool is one the hive has a quota reader for; since #27409 any other tool, such as `pi`, takes work with a warning (see [the quota guard](../src/docs/contributor-relay.md#the-contributor-quota-guard-holds-before-the-provider-refuses)). The setting that overrides either default, `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit` or `=hold`, is a process environment variable: a desktop client cannot set it for one relay, and it affects every relay the process runs. Relays that spend metered API credit, and relays on a local model, have no subscription window to read, so on a tool with a quota reader they sit held by default.

A relay runs in a container (docker, podman or krun). The container has its own loopback, so a model server on the contributor's machine at `127.0.0.1:11434` is unreachable from it. Host networking would reach it but removes the isolation the launcher relies on, so it is not an option.

`hivectl hives audit` rows carry a cost since H18 (#24988). For a model the price table does not know, the cost is `estimated` from a tier price. For a local model that estimate is wrong: the real marginal cost is zero.

## H19: local model server

### Configuration

```
hivectl hives relay edit <name> --model-server http://127.0.0.1:11434/v1 [--model-server-key-env OLLAMA_API_KEY]
hivectl hives relay edit <name> --model-server ""        # remove it
```

The relay entry in `profiles.yml` gains:

```yaml
model_server:
  url: http://127.0.0.1:11434/v1
  key_env: OLLAMA_API_KEY   # optional: the NAME of a variable, never a value
```

`hivectl hives list -o json` and `hivectl hives relay edit -o json` report `model_server.url` and whether a key variable is named. A key value is never stored, printed or logged. Older hivectl builds keep the key through `profiles.preserve_unknown`.

Validation, in `hivectl` and again in the launcher: the scheme is `http` or `https`; the host is `localhost`, a loopback address, or a private (RFC 1918, unique local) address. A public host is refused: that would send a task's code to a third party under the name of a local model.

### Reaching the host without host networking

1. **Host alias.** A loopback host in the URL is rewritten for the container to the runtime's alias: `host.docker.internal` (with `--add-host host.docker.internal:host-gateway` on Linux Docker), `host.containers.internal` on podman. The relay receives the rewritten URL; the saved profile keeps the contributor's original. This works wherever the server listens on a non-loopback address, and on Docker Desktop, podman machine and Lima, where the alias reaches the host's loopback.
2. **Gateway forwarder.** On a Linux host, a server bound only to loopback is not reachable through the alias. The launcher then starts a small forwarder, owned by the relay's lifecycle, that listens on the container network's gateway address on a random port and copies bytes to the loopback endpoint. It binds the gateway address only, never `0.0.0.0` and never a public interface, and exits with the relay.
3. **Egress.** The container egress allowlist gains exactly the one host and port. Nothing else is opened.

### Handing it to the backend

The container receives one variable, `HIVE_LOCAL_MODEL_ENDPOINT`, plus `HIVE_LOCAL_MODEL_KEY` when `key_env` is set (read from the launcher's environment, passed by name into the container, not on a command line). The entrypoint maps it onto the backend's own base-URL variable, reusing the existing gateway route: `ANTHROPIC_BASE_URL` for Claude Code (through the LiteLLM-style endpoint the Justfile already supports), `OPENAI_BASE_URL` for Codex and OpenCode. A backend with no base-URL route is refused up front with a message naming it, not started and failed later.

### Cost

A relay with a model server is priced `$0` with price source `local` (see H18's `cost_status`: `priced`), so Forager shows a real zero instead of a tier estimate.

## H20: budget declaration

### Configuration

```
hivectl hives relay edit <name> --budget subscription|pay-per-use|local [--budget-monthly-usd 40]
```

```yaml
budget:
  kind: pay_per_use       # subscription (default) | pay_per_use | local
  monthly_usd: 40         # optional, calendar month in the contributor's local time
```

A relay with a `model_server` defaults to `local` unless it says otherwise.

### Semantics

| Kind | No quota reading | Cap |
|---|---|---|
| `subscription` | today's behavior: held with `quota_unmeasurable` on a tool with a quota reader, admitted with a warning on any other | not applicable |
| `pay_per_use` | admitted; `quota.source` is `budget` | `monthly_usd` if set |
| `local` | admitted; `quota.source` is `budget` | not applicable |

This is the per-relay form of `HIVE_CONTRIBUTOR_QUOTA_UNPROVISIONED=admit`: it changes only how "no reading" is treated for this relay. A real reading, when there is one, still decides, so a `pay_per_use` relay on a backend with a published reading is still guarded.

A cap is checked against the sum of the relay's terminal audit rows for the current month (H18). When the sum reaches `monthly_usd` the relay holds with reason `budget_exhausted` and `hivectl relay status` shows the spend and the cap; the hold lifts at the start of the next month or when the cap is raised. Rows whose cost is `unknown` count at the tier estimate and are flagged `estimated` in the status, so a cap is conservative.

### Visibility

The budget kind and amounts stay on the contributor's machine. The hive sees no new field: assignment is unchanged and no amount leaves the machine.

## Compatibility

Both blocks are optional keys on the relay entry. A relay without them behaves as today. A hivectl that predates them keeps them (unknown-key preservation) and ignores them, and a relay that predates them ignores the variables. `hivectl capabilities` gains `hives.model_server` and `hives.budget` when each lands.

## Decisions

1. Host reach: approve alias first plus the Linux gateway forwarder, or ship only the alias and require a non-loopback listener on Linux.
2. `local` as its own kind, or `pay_per_use` with a zero price.
3. Cap enforcement: the relay holds (this document), or the cap is advisory and never holds.
4. Unknown-cost rows under a cap: count at the tier estimate (recommended), count as zero, or hold.
5. Budget kind visible to the hive for assignment (not recommended), or local only (recommended).

## Not in scope

Stopping a running task at a per-task cost limit; billing or invoicing; hub-side budgets; installing a model server; new backends (H22, H23).

## Related

#24846, #24988 (H18 cost on audit rows), #24882 and #24906 (H5 unmeasurable hold), #23833.
