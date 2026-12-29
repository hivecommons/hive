# The fake-hub test fixture

The fake hub and a fake AI tool, published as a versioned test fixture
([#24541](https://github.com/hivecommons/hive/issues/24541)). A client that
drives the contributor relay can use them to test end to end — against the
**real** relay, with no live hive, no credential and no AI quota.

- **Image:** `ghcr.io/hivecommons/hive-fakehub` — tagged by the same docker.yml
  build as the hive image: `<sha7>`, `<branch>-latest`, the line's build
  channel (`candidate` on v6, `edge` on v7), and `vX.Y.Z` on every tagged
  release. It never gets `stable`: `promote-stable.yml` promotes only the
  runtime images, and a test fixture has no soak to pass. Pin the `vX.Y.Z`
  (or `<sha7>`) tag matching the hive release you test against: the fixture speaks that release's relay protocol, and its default
  advertised capability set is that release's.
- **Source:** [`bin/fakehub/fakehub.js`](../../bin/fakehub/fakehub.js) (the
  hub), [`bin/fakehub/fake-claude`](../../bin/fakehub/fake-claude) (the fake
  AI tool). Hive's own suites use them too
  ([`bin/test_fakehub_fixture.sh`](../../bin/test_fakehub_fixture.sh)); before
  this fixture existed, `bin/test_backend_smoke.sh` carried an inline copy
  that external clients had to vendor and track by hand.
- **Contract tests:** [`bin/test_fakehub_fixture.sh`](../../bin/test_fakehub_fixture.sh)
  pins the whole contract below (run `bash bin/test_fakehub_fixture.sh`).

## What the fake hub serves

| Surface | Endpoint | Behaviour |
| --- | --- | --- |
| Relay WebSocket | `ws://host/contribute` (also `/api/contribute/ws`) | The relay handshake (`auth_challenge` → `auth_ok`), task assignment on `ready`, `ping`/`pong`, and the advisory frames a modern relay sends (`quota_hold`, `busy_elsewhere`, `review_round`, `standby_declare`, `repo_scope`). |
| Federation | `GET /api/hives` | The fixture's hive list, the shape `hivectl` discovery reads. |
| Status | `GET /api/contribute/status` | Fixture counts plus the live authenticated-connection count. |
| Admission preview | `GET /api/contribute/check` | Fixture's answer (`{"allowed":true}` by default). |
| Repositories | `GET /api/contribute/repositories` | The fixture's contribution-eligible repository list. |
| Registration | `POST /api/contribute/register` | Returns the fixture's registration token. |
| **Inspection** | `GET /_fake/state` | The leases the hub holds (by contributor and by task), every frame received and sent per connection, and every task's outcome — so a test asserts "the hive holds no task for this contributor" instead of scraping logs. |

The WebSocket protocol version and the advertised `server_capabilities`
mirror the hive release the image ships beside. Both come from the fixture
file, so the "older hive" path is testable by switching tokens off — no
hunting for an older image.

## The fixture file

Everything a run does — tasks to assign, faults to inject, HTTP fixture
data, advertised capabilities — is one JSON file. See
[`bin/fakehub/fixture.example.json`](../../bin/fakehub/fixture.example.json)
for a documented example with every fault kind. Shape (add-only; unknown
fields are ignored, never removed):

```json
{
  "schema": 1,
  "hub": {
    "hive_name": "fake-hive",
    "contributor_id": "fake-contributor",
    "trust_tier": "contributor",
    "registration_token": "fake-registration-token",
    "protocol_version": "1.4",
    "server_capabilities": ["token_refresh", "quota_hold_v1"],
    "auth_fault": null
  },
  "tasks": [
    {
      "task_id": "fixture-1", "task_gen": 1, "kind": "issue",
      "repo": "hivecommons/example", "number": 1,
      "title": "happy-path fixture task",
      "prompt": "…the prompt delivered to the relay…",
      "faults": { "revoke_after_ms": 1500, "disconnect_after_ms": 1000 }
    }
  ],
  "http": { "hives": [ … ], "status": { … }, "check": { … }, "repositories": { … } }
}
```

- `hub.registration_token` is **validated**: a relay presenting any other
  token is answered with `auth_failed`, so the wrong-token path needs no
  fault knob.
- `hub.auth_fault` — `null` (default), `"refuse"` (plain auth refusal) or
  `"quota"` (a quota/model refusal with remediation fields).
- Task `faults` are armed at assignment time:
  - `revoke_after_ms` — the hub sends `task_revoke` and takes the lease back;
  - `disconnect_after_ms` — the hub drops the socket mid-task and reclaims
    the lease on disconnect, the way a real hub does. This fires once per
    task, so the task can finish after it is offered again.
- An empty `tasks` list answers every `ready` with `task_unavailable`
  (`no_matching_work`).
- `schema` is the fixture/`/_fake/state` contract version; a fixture with a
  newer schema than the server is refused loudly.

### `/_fake/state`

```json
{
  "schema": 1,
  "connections": [ { "id": 1, "contributor_id": "…", "frames_received": [ … ], "frames_sent": [ … ] } ],
  "leases": { "by_contributor": { "fake-contributor": [] }, "by_task": {} },
  "tasks": [ { "task_id": "fixture-1", "state": "completed", "outcome": { "verdict": "no_work_needed" } } ]
}
```

Task `state` is one of `pending`, `assigned`, `working`, `completed`,
`failed`, `declined`, `revoked`, `disconnected`. A lease is released on
completion, failure, decline, revoke and disconnect — the last two are the
guarantees a relay client most needs to prove. A lease is owned by the
connection that acquired it (`connection_id` in the `by_task` view), so only
that socket's close releases it. A task whose lease was reclaimed on
disconnect returns to the available pool — it stays `disconnected` in the
state view until a later `ready` is offered it again, the way the real hub
requeues a reclaimed task.

## The fake AI tool (`fake-claude`)

A backend CLI stand-in that behaves like Claude Code at the relay's seams:
one-shot `-p "<prompt>"` with a `HIVE_VERDICT` sentinel, non-zero exits with
diagnostics, the login wall, the quota-exhaustion limit line, and interactive
ready chrome. Select it with the **backend setting** — `AGENT_BACKEND=fakeclaude`
(it is in `KNOWN_BACKENDS` in `config/backends.conf`; the relay maps it to
the `fake-claude` binary) — so the real relay and container are what is
tested, never a PATH shadow of the real `claude`.

Behaviour is selected by env (`HIVE_FAKE_CLAUDE_MODE`,
`HIVE_FAKE_CLAUDE_WORK_MS`, `HIVE_FAKE_CLAUDE_EXIT_CODE`,
`HIVE_FAKE_CLAUDE_VERDICT`) or by a directive line inside the task prompt,
which is how a fixture scripts per-task behaviour:

```
HIVE_FAKE: mode=quota-refusal
HIVE_FAKE: mode=login-wall
HIVE_FAKE: mode=fail exit_code=7
HIVE_FAKE: mode=work work_ms=1500 verdict="complete — fixture PR"
```

Modes: `work` (default — output, a scripted delay, the verdict), `fail`,
`login-wall`, `quota-refusal`. The quota-refusal line and the login-wall /
ready chrome are the exact wordings the relay's own classifiers
(`bin/lib/pane-classifier.js`) match for the claude backend, and
`fakeclaude` is classified through the claude branches — the seams under
test are the real ones.

## Running it

In CI, from a checkout (the shape `bin/test_fakehub_fixture.sh` uses):

```bash
# the hub (ws resolves from NODE_PATH the way the contributor image does it)
npm install --prefix "$WORK" ws
NODE_PATH="$WORK/node_modules" node bin/fakehub/fakehub.js "$WORK/hub.port" fixture.json &
HUB_PORT=$(cat "$WORK/hub.port")

# the real relay, with the fake backend selected by name
PATH="$PWD/bin/fakehub:$PATH" \
AGENT_BACKEND=fakeclaude CONTRIBUTOR_MODE=headless \
HIVE_HUB="ws://127.0.0.1:$HUB_PORT/contribute" \
HIVE_REGISTRATION_TOKEN=fake-registration-token \
node bin/contributor-relay.js

# assert on the hub's own state, not on logs
curl "http://127.0.0.1:$HUB_PORT/_fake/state" | jq '.leases.by_contributor'
```

The published image listens on port 8080 on the container's loopback by
default. To run the relay on the host, opt in to a container-wide bind and
publish the port on **host loopback only**:

```bash
docker run -d --name fakehub -p 127.0.0.1:8080:8080 -e FAKEHUB_HOST=0.0.0.0 \
  -v "$PWD/fixture.json:/fixture.json:ro" -e FAKEHUB_FIXTURE=/fixture.json \
  ghcr.io/hivecommons/hive-fakehub:v6.x.y
# hub at ws://127.0.0.1:8080/contribute — fake-claude is inside the image at
# /usr/local/bin/fake-claude; copy or mount it where the relay runs.
```

For a CI sidecar, set `FAKEHUB_HOST=0.0.0.0` on an isolated container
network shared only with trusted test clients and don't publish the port.
Never expose the fixture to untrusted clients: `/_fake/state` requires no
authentication and includes raw frames, and registration returns a known
fixture token by default. Use synthetic data and tokens only.

Environment: `FAKEHUB_PORT` (fixed port; default ephemeral, discovered via
the port-file argument; the image sets 8080), `FAKEHUB_HOST` (default
`127.0.0.1`), `FAKEHUB_FIXTURE` (fixture path), `FAKEHUB_IDLE_TIMEOUT_MS`
(optional: exit after that much time with no traffic, so a forgotten
container does not leak forever).

## Versioning

The image tag tracks the hive release (same tags as the hive image, retagged
`vX.Y.Z` by the tagged-release workflow). The fixture file and `/_fake/state`
carry their own `schema` version, which follows the add-only rule used for
other machine-readable output: fields are added, never removed or repurposed,
and a schema bump refuses old fixtures loudly instead of half-working them.
