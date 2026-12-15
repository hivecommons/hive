# Rossoctl components as opt-in runtime backends

**Status: design (v6); phase 1 (chaining through a TLS-bridging proxy) and the per-hive switch (phase 3) implemented; the moca adapter (#24119) is merged as an isolated pilot and this RFC wires it as an opt-in backend.**
RFC issue: [#24095](https://github.com/hivecommons/hive/issues/24095); phases are #24096 to #24100.

## What this is

Hive talks to its agent runtime only through `crux.Runtime`. Crux is the default and the only
implementation that meets the [Crux platform contract](https://github.com/hivecommons/crux/blob/main/docs/platform-primitives.md).
[Rossoctl](https://github.com/rossoctl) (an IBM-hosted umbrella: `moca`, `cortex`, `eventing-lab`,
`autobench`, `state-lab`) ships components that overlap parts of what Crux does. This RFC lets a hive
use those components where they fit, without moving the boundary and without giving up the contract.

The rule: **a component earns a place behind `crux.Runtime` by passing the contract's acceptance test,
requirement by requirement, and the result is published.** Crux stays the default. A backend is chosen
per hive and fails closed.

## What the two overlap on

Read from the rossoctl READMEs and docs at the time of writing; each row is verified or marked open
before its phase starts.

| Concern | Crux | Rossoctl | Fit |
|---|---|---|---|
| Egress proxy and traffic policy | MITM proxy, write-surface and traffic policy (contract R43 to R52) | `cortex`: forward proxy with its own TLS bridge, plugin pipeline, parent proxy via `listener.upstream_proxy` | Chain: Crux first, cortex as the upstream proxy |
| Observability and cost | Run records, OTel (R21, R40) | `cortex observe`: every model and tool call, tokens, cost, per session | Complementary; cortex sees what Crux does not |
| Agent runtime | Real CLI agents under supervision, `clear_on_kick`, templated prompts, exclusive delivery (R1 to R15) | `moca`: warm worker pool, durable Redis sessions, resume by id, `/turn` over HTTP | Overlaps, but session durability is the opposite of R1 |
| Sandbox | Contained runs and policy (R16 to R18) | `moca`: container or Firecracker microVM per command; laptop sandbox service | Overlaps; needs the contract's containment tests |
| Work governance | Effect ledger, human gates, audit, taskmcp, git identity (R26 to R36) | Not found | Stays in Hive and Crux |

Hive's own layer (claims, holds, autonomy levels, merge gate, review, knowledge, ClankeR) is not
in this table because nothing in Rossoctl replaces it.

## Verified facts that shape the design

- Crux's MITM proxy can already chain its upstream legs through a forward proxy over `CONNECT`
  (`network.upstream_proxy`: `url`, `hosts`, `no_proxy`; `crux/proxy/upstream_chain.go`).
- Cortex runs a forward proxy (default `listener.forward_proxy_addr` `:47600`) that decrypts with
  its own CA (`tls_bridge.ca_dir`) and can itself sit behind a parent proxy
  (`listener.upstream_proxy`).
- So Crux to cortex to the model host is a configuration, with one gap: Crux verified the chained
  TLS leg against the system roots (plus per-host GHE bundles), so it rejected cortex's re-signed
  certificates. Phase 1 closes that gap with `network.upstream_proxy.ca_file`.

## Design

### Boundary

No change to `crux.Runtime`. A rossoctl-backed runtime is a second implementation of the same
families (Lifecycle, Observer, Kicker, Definitions, Fleet, Credentials, Resumer, Supervisor,
Restorer, Background, Authorizer). The remote-runtime path that `crux serve` and `crux/api` already
define is the natural seam: an adapter can run as a sidecar and answer that API.

### Selection

`rossoctl.enabled` per hive (hive.yaml and Settings, Features), default `false` meaning `crux`, read through `crux/runtime.New`.
An unknown value, or a backend that has not declared which requirement IDs it passes, refuses to
start. It never silently falls back to a different runtime.

### Conformance

The contract's requirements become a runnable suite any `crux.Runtime` backend executes. The
output is a table: requirement ID, pass, gap, or not applicable, with the evidence. Hive's
claims about a backend are exactly what this table shows. The first targets are the requirements
where Rossoctl differs most: R1 to R4 (clear context on every run), R10 to R14 (exclusive
delivery, CLI agents), R16 to R18 (containment) and R43 to R52 (traffic policy).

### What the first backend can claim

moca Harness runs a model turn over HTTP, not a real coding-agent CLI, so it cannot meet R10 (real
CLIs are driven). The adapter in this tree is therefore a pilot, and the first backend candidate
is moca Sandbox running under Crux, which keeps Crux's CLI supervision and replaces only the
container. Separately, moca resumes sessions by default, which puts R1 (clear on every run) at
risk; the adapter opens a fresh session per kick, and that is proven only against a fake moca
server, not yet live. The backend stays off by default, and rossoctl is not part of v7.

## Phases

1. **Chain Crux through cortex (implemented).** `network.upstream_proxy.ca_file` (env
   `HIVE_UPSTREAM_PROXY_CA_FILE`) adds a PEM bundle to the trust pool for chained TLS legs.
   Off by default. An unreadable or empty bundle is logged at boot and the whole upstream-proxy block is
   ignored, exactly like a malformed URL, so egress goes direct rather than failing; the pilot
   should alarm on that log line. Open: passthrough tunnels (uninspected `CONNECT`) are
   end-to-end TLS between the agent and the host, so cortex's bridge CA must be trusted by the
   agent itself (cortex's own `configure` sets the agent's CA variables). Document, then verify
   in a pilot before recommending it for agents that Hive does not launch.
2. **Conformance suite (implemented).** Contract acceptance tests runnable against any backend
   (`crux/conformance`, #24149); the baseline table is the Crux run, and the moca backend is
   scored in `crux/rossoctl/backend_test.go`.
3. **Backend selection (implemented).** Per-hive switch, default off, fail closed, declared
   requirement set:

   ```yaml
   rossoctl:
     enabled: false          # default; true selects the rossoctl backend
     control_url: https://moca-control.example
     harness_url: https://moca-harness.example
     token_env: HIVE_MOCA_API_TOKEN   # NAME of the env var holding the token; never the token
   ```

   Settings, Features, "Rossoctl runtime backend (experimental)" edits the same keys. The runtime is
   built at boot, so a change needs a restart (the dialog says so). With `enabled: false` or the
   block absent, nothing is registered and the hive runs Crux exactly as before. With
   `enabled: true`, `cmd/hive` registers the backend once and selects it before `crux/runtime.New`;
   a missing endpoint, a missing or empty token variable, or `CRUX_BACKEND` set to anything but
   `rossoctl` stops the hive at boot. It never falls back to Crux. Precedence: `rossoctl.enabled`
   decides. `CRUX_BACKEND` alone cannot enable the backend (nothing is registered, so
   `CRUX_BACKEND=rossoctl` without the switch fails at boot as an unavailable backend).
   The optional cortex egress stays the separate `network.upstream_proxy.ca_file` switch (phase 1),
   documented above and not part of this section of the dashboard.
4. **moca adapter (implemented as a pilot, #24119).** Lifecycle, Observer and Kicker over moca's
   HTTP `/turn`, in `crux/rossoctl/{moca,runtime}.go`. It honours clear on every run: moca resumes
   sessions by default, so the adapter starts a fresh session per kick. The pilot is not itself a
   Hive runtime; `crux/rossoctl/backend.go` wraps it as a `crux.Runtime` (declarative agent
   definitions and mode-derived permission gates; everything else is absent and reported as a gap)
   and registers it through `RegisterBackend` when `rossoctl.enabled` is true. Scored by phase 2.
5. **Docs and positioning.** A "rossoctl pilot" section in the Crux contract; no claims about
   Rossoctl beyond what the suite shows.

## Non-goals

- Replacing Crux as the default.
- Moving Hive's governance (claims, holds, merge gate, review, ClankeR) behind either backend.
- Running Hive on Rossoctl's Kubernetes installer or operator.
- Promising dates or parity before the suite has run.

## Risks and open questions

- Moca and the other deployment paths are labelled Preview; interfaces can change. Pin versions
  in the suite.
- Session durability (moca) against clear-on-kick (R1) is the main semantic gap.
- Double interception (Crux then cortex) adds a hop and a second CA to manage; measure latency in
  the pilot.
- Which Rossoctl owner supports the adapter is a staffing question, not a technical one.
- Two repositories hold the contract and its consumers: `hivecommons/crux` (the contract) and
  `hivecommons/hive` (the selection and chaining code). Changes to the contract go through the
  contract's change process, not this document.
