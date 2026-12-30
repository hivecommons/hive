#!/usr/bin/env node
// fakehub.js — the published fake hub fixture (hivecommons/hive#24541).
//
// Hive's own tests have always carried an inline fake hub: the Node WebSocket
// server inside bin/test_backend_smoke.sh (five message types, no HTTP) and
// the Python one in src/deploy/test_contribute_move.sh. Neither is published,
// versioned or documented for use outside hive, so every client built on the
// relay protocol (Forager, hivectl tooling, external integrators) copies the
// smoke-test one and drifts from the protocol by hand. This file is that hub,
// factored out and grown to the contract the issue names:
//
//   * speaks the contributor relay WebSocket protocol (the same five message
//     types plus the advisory frames a modern relay sends), with the server
//     capability set taken from the fixture so a client can test the
//     "older hive" path by switching tokens off;
//   * serves the HTTP endpoints clients read (GET /api/hives,
//     /api/contribute/status, /api/contribute/check, /api/contribute/repositories,
//     POST /api/contribute/register) with fixture data;
//   * injects scripted faults (auth refusal, post-assign disconnect, revoke)
//     from the same fixture;
//   * exposes GET /_fake/state — the leases the hub holds by contributor and
//     task, every frame received, and every task's outcome — so a test can
//     assert "the hive holds no task for this contributor" without scraping
//     logs.
//
// Everything a run does is set by ONE fixture file (JSON) so a test is data,
// not a fork of this server. The fixture and /_fake/state both carry a
// `schema` version; changes to either follow the add-only rule the machine-
// readable output elsewhere in hive follows (unknown fields are ignored,
// never removed).
//
// The only dependency is `ws`, resolved exactly the way bin/contributor-relay.js
// resolves it inside the contributor image: a node_modules beside the script,
// then NODE_PATH. In the published image (src/Dockerfile.fakehub) it is
// installed at build time; in a checkout, install it into a scratch dir and
// export NODE_PATH (the shape bin/test_backend_smoke.sh already uses).
//
// Usage: node fakehub.js [PORT_FILE] [FIXTURE_JSON]
//   argv[2]  port file — written once the listener is bound, so a test can
//            discover an ephemeral port without polling (same shape as the
//            smoke test's fakehub-ws.js). Optional: without it the bound port
//            is printed to stdout as {"port":N}.
//   argv[3]  fixture file. Optional: FAKEHUB_FIXTURE env, then the built-in
//            default fixture (one trivial task) when neither is given.
// Env: FAKEHUB_PORT (fixed port instead of ephemeral; PORT_FILE wins),
//      FAKEHUB_FIXTURE, FAKEHUB_HOST (default 127.0.0.1 — the fixture exists
//      to be driven from localhost or a CI sidecar, never exposed).

'use strict';

const fs = require('fs');
const http = require('http');
const path = require('path');
const WebSocket = require('ws');

// ── Fixture ─────────────────────────────────────────────────────────────────
//
// SCHEMA_VERSION is the fixture/`_fake/state` contract version. Add-only: a
// new field bumps nothing, removing or repurposing one bumps the number and
// old fixtures are refused loudly (below) rather than half-worked.
const SCHEMA_VERSION = 1;

// The default capability set mirrors what a current hive hub advertises on
// auth_ok (serverCapabilities() in src/pkg/dashboard/contribute_protocol.go)
// and the same protocol version. The fake hub must speak the protocol of the
// hive release it ships beside — the image tag and this list move together —
// which is also why capabilities are fixture-switchable: a client tests
// against an older hive by turning the tokens its release did not have off,
// not by hunting down an older image.
const DEFAULT_SERVER_CAPABILITIES = [
  'token_refresh',
  'task_unavailable_reasons',
  'prompt_preview',
  'capability_declare',
  'credential_after_accept',
  'agent_role_claim',
  'completion_verdict',
  'capability_routing',
  'token_refresh_failed',
  'quota_preflight_v1',
  'blocked_verdict',
  'standby_v1',
  'needs_decision_verdict',
  'run-stage',
  'ext-exec/flue',
  'ext-exec/omp',
  'ext-exec/vibe-kanban',
  'ext-exec/claude-managed-agents',
  'fix_pr_interrupt_v1',
  'repo_scope_v1',
  'quota_hold_v1',
  'busy_elsewhere_v1',
  'review_round_v1',
  'fix_only_ready_v1',
  'eval_task_v1',
  'console_diagnostics_v1',
];
const DEFAULT_PROTOCOL_VERSION = '1.4';

// The built-in fixture: the smallest thing that exercises the happy path —
// one task whose prompt the fake-claude backend (bin/fakehub/fake-claude)
// answers with a HIVE_VERDICT line. Tests that need faults, extra tasks or
// different capabilities mount their own fixture file.
function defaultFixture() {
  return {
    schema: SCHEMA_VERSION,
    hub: {
      hive_name: 'fake-hive',
      contributor_id: 'fake-contributor',
      trust_tier: 'contributor',
      registration_token: 'fake-registration-token',
      protocol_version: DEFAULT_PROTOCOL_VERSION,
      server_capabilities: DEFAULT_SERVER_CAPABILITIES.slice(),
      auth_fault: null,
    },
    tasks: [
      {
        task_id: 'fixture-1',
        task_gen: 1,
        kind: 'issue',
        repo: 'hivecommons/example',
        number: 1,
        title: 'fixture task',
        prompt:
          'This is a fake-hub fixture task. Do not read, create or modify any files. ' +
          'Reply with exactly this single line and nothing else: ' +
          'HIVE_VERDICT: no_work_needed — fakehub fixture',
        faults: null,
      },
    ],
    http: {
      hives: [
        {
          id: 'fake',
          project_name: 'Fake Hive',
          org: 'hivecommons',
          hub_url: 'http://127.0.0.1:1/contribute',
          dashboard_url: '',
        },
      ],
      status: {
        actionable_items: 1,
        candidate_items: 1,
        candidate_items_raw: 1,
        total_registered: 1,
        surface: 'hub',
        api_version: DEFAULT_PROTOCOL_VERSION,
      },
      check: { allowed: true },
      repositories: {
        repositories: [
          {
            id: 'github.com/hivecommons/example',
            forge: 'github',
            host: 'github.com',
            owner: 'hivecommons',
            name: 'example',
            admitted: true,
          },
        ],
        refused: [],
      },
    },
  };
}

// loadFixture reads and validates a fixture file. A fixture whose schema is
// missing or newer than this server is a hard error, not a best-effort
// default: silently running a fixture the server only half-understands is
// exactly the protocol-drift-by-accident this fixture exists to prevent.
function loadFixture(fixturePath) {
  if (!fixturePath) return defaultFixture();
  let raw;
  try {
    raw = fs.readFileSync(fixturePath, 'utf8');
  } catch (e) {
    console.error(`fakehub: cannot read fixture ${fixturePath}: ${e.message}`);
    process.exit(2);
  }
  let fixture;
  try {
    fixture = JSON.parse(raw);
  } catch (e) {
    console.error(`fakehub: fixture ${fixturePath} is not valid JSON: ${e.message}`);
    process.exit(2);
  }
  if (!Number.isInteger(fixture.schema)) {
    console.error(`fakehub: fixture ${fixturePath} carries no integer "schema" — refusing to guess`);
    process.exit(2);
  }
  if (fixture.schema > SCHEMA_VERSION) {
    console.error(`fakehub: fixture ${fixturePath} is schema v${fixture.schema}; this fakehub speaks v${SCHEMA_VERSION}. Use an older fixture or a newer fakehub.`);
    process.exit(2);
  }
  return fixture;
}

// normalizeFixture fills the optional pieces so the server code below never
// has to null-check: absent hub block, absent tasks, absent http block and
// absent per-task faults all collapse to their defaults.
function normalizeFixture(fixture) {
  const hub = Object.assign(
    {
      hive_name: 'fake-hive',
      contributor_id: 'fake-contributor',
      trust_tier: 'contributor',
      registration_token: 'fake-registration-token',
      protocol_version: DEFAULT_PROTOCOL_VERSION,
      server_capabilities: DEFAULT_SERVER_CAPABILITIES.slice(),
      auth_fault: null,
    },
    fixture.hub || {},
  );
  // An explicitly empty server_capabilities array is meaningful ("older hive
  // with nothing advertised"); only a missing key means "default set".
  if (fixture.hub && fixture.hub.server_capabilities === undefined) {
    hub.server_capabilities = DEFAULT_SERVER_CAPABILITIES.slice();
  }
  const tasks = Array.isArray(fixture.tasks) ? fixture.tasks : [];
  const httpFixture = fixture.http || {};
  return {
    schema: fixture.schema,
    hub,
    tasks: tasks.map((t, i) => ({
      task_id: t.task_id || `fixture-${i + 1}`,
      task_gen: Number.isInteger(t.task_gen) ? t.task_gen : 1,
      kind: t.kind || 'issue',
      repo: t.repo || 'hivecommons/example',
      number: Number.isInteger(t.number) ? t.number : i + 1,
      title: t.title || 'fixture task',
      prompt: t.prompt || 'HIVE_VERDICT: no_work_needed — fakehub fixture',
      faults: t.faults || null,
    })),
    http: httpFixture,
  };
}

// ── Hub state ───────────────────────────────────────────────────────────────
//
// Everything /_fake/state reports. One object, mutated in place, so the state
// endpoint is a snapshot read with no reconstruction step that could itself
// drift from what the server actually did.
const state = {
  schema: SCHEMA_VERSION,
  started_at: new Date().toISOString(),
  fixture: { schema: SCHEMA_VERSION, source: null },
  connections: [],
  leases: { by_contributor: {}, by_task: {} },
  tasks: [],
};
const firedDisconnects = new Set();

function newConnection() {
  const conn = {
    id: state.connections.length + 1,
    connected: true,
    contributor_id: null,
    authenticated: false,
    ready_count: 0,
    quota_hold: null,
    busy_elsewhere: null,
    review_round: null,
    standby: null,
    repo_scope: null,
    frames_received: [],
    frames_sent: [],
  };
  state.connections.push(conn);
  return conn;
}

function recordInbound(conn, msg) {
  conn.frames_received.push({ at: new Date().toISOString(), frame: msg });
}

function recordOutbound(conn, msg) {
  conn.frames_sent.push({ at: new Date().toISOString(), frame: msg });
}

// acquireLease/releaseLease maintain the two lease views /_fake/state serves.
// The by_contributor map is the one the issue names: a client asserts "the
// hive holds no task for this contributor" after a completion, pause or quit.
function acquireLease(conn, task) {
  state.leases.by_task[task.task_id] = {
    task_id: task.task_id,
    contributor_id: conn.contributor_id,
    // Leases are owned by the connection that acquired them, so the close
    // handler can release exactly this socket's leases — every connection
    // here authenticates as the fixture's one contributor, so a
    // contributor_id match would let a stale socket's late close wipe the
    // lease a reconnected socket is actively working (#24627 review).
    connection_id: conn.id,
    acquired_at: new Date().toISOString(),
  };
  const held = state.leases.by_contributor[conn.contributor_id] || (state.leases.by_contributor[conn.contributor_id] = []);
  if (!held.includes(task.task_id)) held.push(task.task_id);
}

// Only the connection that holds a lease can release it: a late frame
// (task_complete, a revoke timer) from a stale socket must not clear the
// lease a reconnected socket is working, any more than its close may.
function releaseLease(conn, task) {
  const lease = state.leases.by_task[task.task_id];
  if (!lease || lease.connection_id !== conn.id) return;
  delete state.leases.by_task[task.task_id];
  const held = state.leases.by_contributor[lease.contributor_id];
  if (held) {
    const i = held.indexOf(task.task_id);
    if (i >= 0) held.splice(i, 1);
  }
}

function taskState(taskId) {
  return state.tasks.find((t) => t.task_id === taskId);
}

// ── WebSocket protocol ──────────────────────────────────────────────────────
//
// The relay-side handshake is driven by the hub: auth_challenge first, then
// auth_ok (or auth_failed) on auth_response, then a task_assign in answer to
// each ready. Task completion arrives as task_complete/task_failed; the hub
// records the outcome and drops the lease, which is precisely the guarantee a
// client is here to test its side of.
function handleConnection(ws, fixture) {
  const conn = newConnection();
  const send = (msg) => {
    recordOutbound(conn, msg);
    try {
      ws.send(JSON.stringify(msg));
    } catch (_) {
      /* a closed socket is a client-side fault; the frames_sent log keeps
         what we tried to deliver. */
    }
  };

  send({ type: 'auth_challenge' });

  // Arm faults at assignment time and clear timers on close. A scripted
  // disconnect is consumed only when it fires, so a re-offer can finish.
  const faultTimers = [];
  const armTaskFaults = (task) => {
    const faults = task.faults || {};
    if (Number.isFinite(faults.disconnect_after_ms) && faults.disconnect_after_ms >= 0 &&
        !firedDisconnects.has(task.task_id)) {
      faultTimers.push(setTimeout(() => {
        if (state.leases.by_task[task.task_id]?.connection_id !== conn.id ||
            ws.readyState !== WebSocket.OPEN) return;
        firedDisconnects.add(task.task_id);
        console.log(`fakehub: scripted disconnect after ${faults.disconnect_after_ms}ms on task ${task.task_id}`);
        try {
          ws.close(1000, 'fixture disconnect');
        } catch (_) { /* already closed */ }
      }, faults.disconnect_after_ms));
    }
    if (Number.isFinite(faults.revoke_after_ms) && faults.revoke_after_ms >= 0) {
      faultTimers.push(setTimeout(() => {
        if (state.leases.by_task[task.task_id]?.connection_id !== conn.id) return;
        console.log(`fakehub: scripted revoke after ${faults.revoke_after_ms}ms on task ${task.task_id}`);
        send({ type: 'task_revoke', task_id: task.task_id, task_gen: task.task_gen, reason: 'fixture revoke' });
        releaseLease(conn, task);
        const ts = taskState(task.task_id);
        if (ts) ts.state = 'revoked';
      }, faults.revoke_after_ms));
    }
  };
  const clearFaultTimers = () => faultTimers.forEach(clearTimeout);

  // The next task this hub has not handed out yet. Task objects are shared
  // with state.tasks, so assignment marks survive across connections.
  // 'disconnected' tasks are back in the pool: the real hub requeues a task
  // whose lease it reclaimed on disconnect, so a relay that reconnects (or a
  // second one) is offered it again on its next ready; the state endpoint
  // shows 'disconnected' for the gap between the drop and the re-offer.
  const nextUnassignedTask = () => fixture.tasks.find((t) => {
    const ts = taskState(t.task_id);
    return !ts || ts.state === 'pending' || ts.state === 'disconnected';
  });

  ws.on('message', (data) => {
    let msg;
    try {
      msg = JSON.parse(data.toString());
    } catch (_) {
      return;
    }
    recordInbound(conn, msg);

    switch (msg.type) {
      case 'auth_response': {
        conn.contributor_id = fixture.hub.contributor_id;
        // The registration token is validated the way a real hub validates
        // it, so a client's wrong-token path is testable without any fault
        // knob: hand the relay a token that is not the fixture's and the
        // answer is auth_failed.
        if (typeof fixture.hub.registration_token === 'string' &&
            fixture.hub.registration_token &&
            msg.registration_token !== fixture.hub.registration_token) {
          send({ type: 'auth_failed', reason: 'fixture auth refusal: registration token rejected' });
          return;
        }
        // auth_fault is the hub-side refusal seam: "refuse" answers a plain
        // auth_failed (bad token / revoked account shapes), "quota" answers
        // the model/quota refusal that carries remediation lines. Both keep
        // the socket open the way a real hub does; the relay backs off and
        // retries, which is itself behaviour a client may want to test.
        if (fixture.hub.auth_fault === 'refuse' || fixture.hub.auth_fault === 'quota') {
          const reason = fixture.hub.auth_failure_reason ||
            (fixture.hub.auth_fault === 'quota'
              ? 'fixture quota refusal: no capacity for this contributor'
              : 'fixture auth refusal: registration token rejected');
          const failure = { type: 'auth_failed', reason };
          if (fixture.hub.auth_fault === 'quota') {
            failure.accepted_models = fixture.hub.accepted_models || [];
          }
          send(failure);
          return;
        }
        conn.authenticated = true;
        send({
          type: 'auth_ok',
          contributor_id: fixture.hub.contributor_id,
          trust_tier: fixture.hub.trust_tier,
          hive_name: fixture.hub.hive_name,
          connection_id: `fake-conn-${conn.id}`,
          protocol_version: fixture.hub.protocol_version,
          server_capabilities: fixture.hub.server_capabilities,
        });
        return;
      }

      case 'ready': {
        conn.ready_count += 1;
        if (!conn.authenticated) return;
        const task = nextUnassignedTask();
        if (!task) {
          // No work left: the real hub answers a ready it cannot serve with
          // task_unavailable (capability task_unavailable_reasons adds the
          // machine-readable reason). A client's "queue empty" path is as
          // load-bearing as its happy path, so the fake hub speaks both.
          send({
            type: 'task_unavailable',
            reason: 'no_matching_work',
            detail: 'the fixture has no unassigned task left',
          });
          return;
        }
        const ts = taskState(task.task_id) ||
          state.tasks[state.tasks.push({ task_id: task.task_id, task_gen: task.task_gen, state: 'pending', outcome: null }) - 1];
        ts.state = 'assigned';
        acquireLease(conn, task);
        armTaskFaults(task);
        send({
          type: 'task_assign',
          task_id: task.task_id,
          task_gen: task.task_gen,
          kind: task.kind,
          repo: task.repo,
          number: task.number,
          title: task.title,
          prompt: task.prompt,
        });
        return;
      }

      case 'task_accepted':
        return;

      case 'task_progress': {
        const ts = taskState(msg.task_id);
        if (ts && ts.state === 'assigned') ts.state = 'working';
        return;
      }

      case 'task_complete':
      case 'task_failed':
      case 'task_declined': {
        const ts = taskState(msg.task_id);
        // A real hub ignores a completion for a lease it no longer holds
        // (revoked, reclaimed on disconnect). The frame is still recorded
        // above; the outcome just must not overwrite the terminal state the
        // hub itself chose — a revoked task that the relay then reports
        // failed (its child was killed by the revoke) stays 'revoked'.
        // Held means held by this socket: a late frame from a stale socket
        // must not settle a task another connection now holds.
        const lease = state.leases.by_task[msg.task_id];
        const stillHeld = !!lease && lease.connection_id === conn.id;
        const heldElsewhere = !!lease && !stillHeld;
        if (ts && !heldElsewhere && (stillHeld || ts.state === 'assigned' || ts.state === 'working')) {
          ts.state = msg.type === 'task_complete' ? 'completed'
            : msg.type === 'task_failed' ? 'failed' : 'declined';
          ts.outcome = msg.type === 'task_declined'
            ? { reason: msg.reason || null }
            : {
                result: msg.result || null,
                verdict: msg.verdict || null,
                reason: msg.reason || null,
                pr_url: msg.pr_url || null,
                permanent: msg.permanent === undefined ? null : msg.permanent,
              };
        } else if (ts && !ts.outcome) {
          ts.outcome = { late_frame: msg.type, reason: msg.reason || null };
        }
        const task = fixture.tasks.find((t) => t.task_id === msg.task_id);
        if (task) releaseLease(conn, task); // no-op unless this socket holds it
        clearFaultTimers();
        return;
      }

      case 'quota_hold':
        conn.quota_hold = { state: msg.state || null, reason: msg.reason || null, at: new Date().toISOString() };
        return;

      case 'busy_elsewhere':
        conn.busy_elsewhere = { state: msg.state || null, at: new Date().toISOString() };
        return;

      case 'review_round':
        conn.review_round = { state: msg.state || null, at: new Date().toISOString() };
        return;

      case 'standby_declare':
        conn.standby = { lanes: (msg.standby && msg.standby.lanes) || [], at: new Date().toISOString() };
        send({
          type: 'standby_ack',
          standby: {
            accepted: (msg.standby && msg.standby.lanes) || [],
            rejected: [],
          },
        });
        return;

      case 'repo_scope':
        conn.repo_scope = { mode: msg.mode || null, repositories: msg.repositories || [], at: new Date().toISOString() };
        send({
          type: 'repo_scope_ack',
          accepted: true,
          scope_version: msg.scope_version || 0,
          mode: msg.mode || 'all',
          repositories: msg.repositories || [],
        });
        return;

      case 'ping':
        send({ type: 'pong' });
        return;

      default:
        // Unknown frames are recorded (above) and ignored: a newer relay
        // against this hub is the add-only case, exactly as on a real hub.
        return;
    }
  });

  ws.on('close', () => {
    conn.connected = false;
    clearFaultTimers();
    // A disconnect mid-task is the "no task left held after quit" case the
    // issue names: the real hub reclaims the lease on disconnect, so the
    // fake hub must too or the state endpoint would lie about it.
    for (const taskId of Object.keys(state.leases.by_task)) {
      const lease = state.leases.by_task[taskId];
      if (lease.connection_id === conn.id) {
        delete state.leases.by_task[taskId];
        const held = state.leases.by_contributor[lease.contributor_id];
        if (held) {
          const i = held.indexOf(taskId);
          if (i >= 0) held.splice(i, 1);
        }
        const ts = taskState(taskId);
        if (ts && (ts.state === 'assigned' || ts.state === 'working')) ts.state = 'disconnected';
      }
    }
  });
}

// ── HTTP endpoints ──────────────────────────────────────────────────────────
//
// The read endpoints clients hit before or beside the WebSocket: hivectl's
// hub discovery (GET /api/hives), the launcher preflights (/api/contribute/
// check), and the status/repositories surfaces. Bodies are fixture data with
// the live connection count merged into /api/contribute/status, so a client
// can distinguish "hub answered" from "fixture answered" only by what the
// fixture says, never by a missing field.
function jsonResponse(res, code, body) {
  const payload = JSON.stringify(body);
  res.writeHead(code, {
    'Content-Type': 'application/json',
    'Content-Length': Buffer.byteLength(payload),
    'Cache-Control': 'no-store',
  });
  res.end(payload);
}

function handleHTTP(req, res, fixture) {
  const url = new URL(req.url, 'http://localhost');
  const route = `${req.method} ${url.pathname}`;

  switch (route) {
    case 'GET /_fake/state':
      // The inspection endpoint: the whole point of the fixture. Served from
      // the live state object — leases, frames, outcomes — plus the fixture's
      // own schema/source so a test can pin both halves of the version
      // contract in one read.
      jsonResponse(res, 200, state);
      return;

    case 'GET /api/hives':
      // hivectl's DiscoverHubHives reads {"hives":[...]} and treats an empty
      // or missing list as a malformed registry, so the fixture's list is
      // served verbatim and the default carries one entry.
      jsonResponse(res, 200, { hives: fixture.http.hives || [] });
      return;

    case 'GET /api/contribute/status': {
      const base = Object.assign({}, fixture.http.status || {});
      base.hub = 'online';
      base.active_contributors = state.connections.filter((c) => c.authenticated && c.connected).length;
      base.served_sha = 'fakehub';
      jsonResponse(res, 200, base);
      return;
    }

    case 'GET /api/contribute/check':
      jsonResponse(res, 200, fixture.http.check || { allowed: true });
      return;

    case 'GET /api/contribute/repositories':
      jsonResponse(res, 200, {
        repositories: (fixture.http.repositories && fixture.http.repositories.repositories) || [],
        refused: (fixture.http.repositories && fixture.http.repositories.refused) || [],
        generated_at: new Date().toISOString(),
      });
      return;

    case 'POST /api/contribute/register': {
      // Registration is self-asserted on a real hub and returns a token; the
      // fake hub hands back the fixture's token so a client can drive the
      // full register-then-connect flow without a GitHub round trip.
      let body = '';
      req.on('data', (chunk) => {
        body += chunk;
        if (body.length > 4096) req.destroy();
      });
      req.on('end', () => {
        let parsed = {};
        try {
          parsed = JSON.parse(body || '{}');
        } catch (_) { /* a body the real hub would 400; the fixture still registers */ }
        const who = (parsed.github_username || 'fake-user').trim();
        console.log(`fakehub: registered github_username=${who} (fixture token issued)`);
        jsonResponse(res, 200, {
          contributor_id: fixture.hub.contributor_id,
          registration_token: fixture.hub.registration_token,
          message: 'Registered against the fake hub — the token is the fixture token',
        });
      });
      return;
    }

    default:
      jsonResponse(res, 404, { error: `no such route: ${route}` });
      return;
  }
}

// ── Startup ─────────────────────────────────────────────────────────────────

function main() {
  const portFile = process.argv[2] || null;
  const fixturePath = process.argv[3] || process.env.FAKEHUB_FIXTURE || null;
  const wantPort = portFile ? 0 : Number(process.env.FAKEHUB_PORT || 0) || 0;
  const host = process.env.FAKEHUB_HOST || '127.0.0.1';

  const fixture = normalizeFixture(loadFixture(fixturePath));
  state.fixture = { schema: fixture.schema, source: fixturePath };
  // Seed the task table so /_fake/state lists the fixture's tasks (as
  // pending) even before any relay connects.
  for (const t of fixture.tasks) {
    if (!taskState(t.task_id)) {
      state.tasks.push({ task_id: t.task_id, task_gen: t.task_gen, state: 'pending', outcome: null });
    }
  }

  const server = http.createServer((req, res) => handleHTTP(req, res, fixture));

  // The relay connects to HIVE_HUB (canonical path /contribute); the hub's
  // own dashboard route is /api/contribute/ws. Both land on the same
  // protocol here so a client can use either spelling it already has.
  const wss = new WebSocket.Server({ noServer: true });
  wss.on('connection', (ws) => {
    // ws emits 'error' on a malformed client frame (bad opcode, oversize
    // payload, invalid UTF-8) and then closes the socket; unhandled, that
    // error is an uncaught exception that kills the whole fixture.
    ws.on('error', (err) => {
      console.log(`fakehub: websocket error: ${err && err.message ? err.message : err}`);
    });
    handleConnection(ws, fixture);
  });
  server.on('upgrade', (req, socket, head) => {
    const url = new URL(req.url, 'http://localhost');
    if (url.pathname !== '/contribute' && url.pathname !== '/api/contribute/ws') {
      socket.write('HTTP/1.1 404 Not Found\r\n\r\n');
      socket.destroy();
      return;
    }
    wss.handleUpgrade(req, socket, head, (ws) => wss.emit('connection', ws));
  });

  server.listen(wantPort, host, () => {
    const port = server.address().port;
    const line = JSON.stringify({ port, host, fixture: fixturePath || 'built-in', schema: SCHEMA_VERSION });
    if (portFile) {
      fs.writeFileSync(portFile, String(port));
    }
    console.log(`fakehub: listening on ${host}:${port} (${line})`);
  });

  // A fixture server must not outlive its test: with no traffic at all, exit
  // after the timeout so a forgotten container does not leak forever. Any
  // new connection or HTTP request resets the clock; an established socket
  // exchanging only frames does not.
  const IDLE_TIMEOUT_MS = Number(process.env.FAKEHUB_IDLE_TIMEOUT_MS || 0);
  if (IDLE_TIMEOUT_MS > 0) {
    let lastActivity = Date.now();
    const bump = () => { lastActivity = Date.now(); };
    wss.on('connection', bump);
    server.on('request', bump);
    setInterval(() => {
      if (Date.now() - lastActivity >= IDLE_TIMEOUT_MS) {
        console.log('fakehub: idle timeout reached; exiting');
        process.exit(3);
      }
    }, 1000).unref();
  }
}

main();
