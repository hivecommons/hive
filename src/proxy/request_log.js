// request_log.js gives the dashboard auth proxy the per-request record the Go
// dashboard's request log cannot have: terminal websocket sessions, /terminal
// handoffs, the 401/403 the auth gates answer themselves and every proxy error
// path never reach the Go server, so they appear in no request record anywhere
// (hivecommons/hive#26032 — the Go log names its own blind spot in
// pkg/dashboard/request_log.go).
//
// One JSON record per request is printed on stdout, so the existing
// output_log.js sink keeps it as the "proxy" log source the admin MCP log_read
// tool reads — no new file, platform or dependency. The record follows the Go
// request log's shape where the two overlap:
//
//   {"time":"<RFC3339>","level":"info","msg":"request","id":"<16 hex>",
//    "method":"GET","path":"/api/health?","status":200,"duration_ms":1,
//    "auth":"public","accept_ms":2,"forward_ms":1}
//
//   - time and level come FIRST, exactly like the slog JSON the hive itself
//     logs, because logread.parseHead (src/crux/logread/parse.go) reads them
//     from that prefix: a request record answers log_read's min_level filter
//     like any other line.
//   - path keeps query KEYS but drops every query VALUE, mirroring the Go
//     requestLogPath: "?token=abc&lines=5" is recorded as "?token=&lines=",
//     so a secret in a URL is never written down. Bounded to 2048 characters.
//   - auth is a bounded enum of the PROXY's own outcome, in the Go request
//     log's vocabulary plus one value the Go side cannot have:
//       public  the proxy demanded nothing (forwarded reads, public routes,
//               static files)
//       ok      a proxy gate admitted the request (dashboard token verified,
//               or the terminal gate authorized the identity)
//       session the proxy deferred to the Go API's own session check
//               (hive_session cookie on a mutation)
//       failed  a proxy gate refused the request after credentials were
//               presented
//       none    a proxy gate refused the request with no usable credentials
//     The outcome is never derived from the path, only from what a gate
//     decided, so the enum cannot grow with the URL space.
//   - id is echoed to the client in X-Hive-Request-Id and appears in the
//     proxy's failure lines, so a proxy-side refusal can be correlated with
//     the Go request-log record of the same request. For requests the proxy
//     forwards to the Go API the id is also sent upstream in the same
//     header, and the Go request log records it as request_id, so during a
//     slow spell (hivecommons/hive#28839) one request's records join across
//     both logs.
//   - accept_ms and forward_ms are the gateway's half of the pre-handler
//     wait the Go request log's duration_ms cannot see (hivecommons/hive#28839):
//     accept_ms, on a socket's FIRST request only, from the socket being
//     accepted (server.js stamps it) to the proxy starting on the request —
//     the network in front of the gateway; forward_ms, on a forwarded
//     request, from the proxy starting on it to sending it upstream — the
//     proxy's own gates and event loop. The rest of the wait shows up in the
//     Go record's queue_ms (the hive's process) or nowhere the logs can see
//     (the network between gateway and hive), which is exactly what the
//     join is for.
//   - upstream_ms, queue_ms and app_ms (hivecommons/hive#28839), on a request
//     forwarded to the Go API: upstream_ms from sending it upstream to the
//     answer's headers coming back, and the Go API's own queue;dur and
//     app;dur read from that answer's Server-Timing, so one record splits a
//     slow request between this proxy, the hop to the Go API, the hive's
//     process and the handler. slow_requests.js keeps the slowest of them.
//
// Websocket upgrades bypass Express entirely (Node routes them to the
// server's 'upgrade' handler), so that handler records them through the same
// writer: status 101 on handoff, 401 on a terminal refusal, and 444 —
// nginx's "close without response" — when an upgrade to a path with no
// websocket is dropped.

import crypto from 'crypto';

export const REQUEST_LOG_PATH_MAX = 2048;

// requestLogPath is the request's path with every query value removed; the
// query keys stay, so "?token=abc&lines=5" is recorded as "?token=&lines="
// (the Go requestLogPath). Bounded so one long URL cannot fill a file.
export function requestLogPath(rawUrl) {
  let u;
  try {
    u = new URL(rawUrl, 'http://hive.local');
  } catch {
    // new URL throws on a target such as an absolute-form one with an invalid
    // port. Never write the raw string: keep only what precedes a query or
    // fragment, and drop an absolute-form scheme and authority.
    const bare = String(rawUrl || '').split(/[?#]/)[0].replace(/^[a-z][a-z0-9+.-]*:\/\/[^/]*/i, '');
    const keys = (String(rawUrl || '').match(/\?([^#]*)/) || [])[1];
    let p = bare.startsWith('/') ? bare : '/';
    if (keys) p += `?${keys.split('&').map((part) => `${part.split('=')[0]}=`).join('&')}`;
    return p.slice(0, REQUEST_LOG_PATH_MAX);
  }
  let p = u.pathname;
  if (u.search) {
    const parts = u.search.slice(1).split('&').map((part) => `${part.split('=')[0]}=`);
    p += `?${parts.join('&')}`;
  }
  return p.length > REQUEST_LOG_PATH_MAX ? p.slice(0, REQUEST_LOG_PATH_MAX) : p;
}

// requestLogLevel mirrors the Go requestLogLevel: 5xx error, 4xx warn, else
// info. Status 0 (connection closed before any response) is info, like the
// Go handler's implicit-200 case.
export function requestLogLevel(status) {
  if (status >= 500) return 'error';
  if (status >= 400) return 'warn';
  return 'info';
}

// proxyAuthOutcome is the PROXY's own auth outcome for a served request. A
// gate that made a decision stamps req.hiveAuth (ok / session / failed /
// none); otherwise the proxy verified the dashboard token itself, or demanded
// nothing. See the enum in the header comment.
export function proxyAuthOutcome(req) {
  if (req.hiveAuth) return req.hiveAuth;
  if (req.hiveTokenVerified) return 'ok';
  return 'public';
}

export function newRequestId() {
  return crypto.randomBytes(8).toString('hex');
}

// createRequestLogger returns the request-record writer for one proxy
// process. opts exists for the tests: emit captures the lines, now and newId
// are injectable.
export function createRequestLogger(opts = {}) {
  const emit = opts.emit || ((line) => console.log(line));
  const now = opts.now || Date.now;
  const newId = opts.newId || newRequestId;
  // onRecord sees every finished record (server.js feeds the slow-request
  // recorder); it must never throw into a request.
  const onRecord = opts.onRecord || null;

  function write(req, status, auth, startMs, id, extra = {}) {
    const end = now();
    const rec = {
      time: new Date(end).toISOString(),
      level: requestLogLevel(status),
      msg: 'request',
      id,
      method: req.method,
      path: requestLogPath(req.originalUrl || req.url),
      status,
      duration_ms: end - startMs,
      auth,
    };
    // The pre-request fields are optional (hivecommons/hive#28839): absent
    // when the socket carried no accept stamp or the request was never
    // forwarded, so an old record's shape is unchanged.
    if (Number.isFinite(extra.acceptMs)) rec.accept_ms = extra.acceptMs;
    if (Number.isFinite(extra.forwardMs)) rec.forward_ms = extra.forwardMs;
    if (Number.isFinite(extra.upstreamMs)) rec.upstream_ms = extra.upstreamMs;
    if (Number.isFinite(extra.queueMs)) rec.queue_ms = extra.queueMs;
    if (Number.isFinite(extra.appMs)) rec.app_ms = extra.appMs;
    emit(JSON.stringify(rec));
    if (onRecord) {
      try { onRecord(rec); } catch { /* the record is already written */ }
    }
  }

  return {
    // middleware records every request Express serves — including the 401/403
    // the auth gates answer themselves and the 502s the proxy error handlers
    // write, none of which reach the Go request log.
    middleware(req, res, next) {
      const id = newId();
      req.hiveRequestId = id;
      res.setHeader('X-Hive-Request-Id', id);
      const start = now();
      // The gateway's own pre-request wait (hivecommons/hive#28839): on a
      // socket's first request, how long the socket had been accepted before
      // Node parsed the request. On a reused keep-alive socket the accept
      // time predates this request by however long the client kept it open,
      // so no accept_ms is recorded rather than a misleading one.
      const socket = req.socket;
      const firstOnSocket = socket && !socket.hiveRequestSeen;
      if (socket) socket.hiveRequestSeen = true;
      const acceptMs = firstOnSocket && Number.isFinite(socket.hiveAcceptedAt)
        ? start - socket.hiveAcceptedAt
        : undefined;
      let done = false;
      const record = (status) => {
        if (done) return;
        done = true;
        write(req, status === undefined ? res.statusCode : status, proxyAuthOutcome(req), start, id, {
          acceptMs,
          // server.js stamps req.hiveForwardAt when it hands the request to
          // the Go API; measured from this middleware's start.
          forwardMs: Number.isFinite(req.hiveForwardAt) ? req.hiveForwardAt - start : undefined,
          // server.js stamps req.hiveUpstreamAt and req.hiveUpstreamTiming
          // when the Go API's answer headers arrive.
          upstreamMs: Number.isFinite(req.hiveUpstreamAt) && Number.isFinite(req.hiveForwardAt)
            ? req.hiveUpstreamAt - req.hiveForwardAt
            : undefined,
          queueMs: req.hiveUpstreamTiming && req.hiveUpstreamTiming.queueMs,
          appMs: req.hiveUpstreamTiming && req.hiveUpstreamTiming.appMs,
        });
      };
      res.on('finish', () => record());
      // A client that hangs up mid-response never reaches 'finish'; record
      // what was sent, or status 0 when nothing was.
      res.on('close', () => record(res.headersSent ? res.statusCode : 0));
      next();
    },

    // upgrade records a websocket handshake, which Node routes past Express.
    // Called at each decision in the server's 'upgrade' handler: handoff
    // (101), terminal refusal (401) or a dropped upgrade to an unknown path
    // (444). Stamps and returns the request id so it can be echoed in the
    // refusal the socket writes and in the proxy error handlers' lines.
    upgrade(req, status, auth) {
      const id = newId();
      req.hiveRequestId = id;
      write(req, status, auth, now(), id);
      return id;
    },
  };
}

// logLevelled prints one operational line with an explicit level, shaped as
// the slog JSON the hive itself logs ({"time","level","msg"}), so the admin
// MCP log_read tool reads its level: an unleveled line is dropped by a
// min_level filter exactly when an operator is filtering for failures.
// error/warn go to stderr like console.error/console.warn, info to stdout.
export function logLevelled(level, msg) {
  const line = JSON.stringify({ time: new Date().toISOString(), level, msg });
  if (level === 'error' || level === 'warn') console.error(line);
  else console.log(line);
}
