# Hive dashboard reverse proxy

`src/proxy` is the Node/Express reverse proxy that fronts the dashboard, Go API, terminal, contribution, leaderboard, and snapshot routes.

## Role in the architecture

The proxy listens on `HIVE_PROXY_PORT` (default `3001`) and forwards API traffic to the Go dashboard API at `HIVE_API_URL` or `127.0.0.1:${HIVE_API_PORT}` (default `3002`). It also proxies ttyd on `/terminal`, contribution WebSockets on `/api/contribute/ws`, and selected public pages such as `/leaderboard` and `/snapshot`.

## Auth headers

For `/api` requests, the proxy verifies the bearer token when `HIVE_DASHBOARD_TOKEN` is set: mutating requests without it are rejected with 401, and `X-Hive-Internal` — which the Go API treats as owner-equivalent, gateway-authenticated trust — is injected **only** on requests (any method) that actually presented the token. Unauthenticated reads are forwarded with no trust material and fail closed at the Go API. The proxy also strips user-supplied `X-Hive-User`, `X-Hive-Role`, and `X-Hive-Internal` headers before proxying, so a browser client can never forge dashboard-internal identity.

Terminal access requires either the hosted hub identity cookie plus per-hive authorization, or a spoke-minted `hive_terminal_assertion` cookie prepared by the Go dashboard. The shared dashboard token is never accepted from `?token=` terminal URLs; token-secured browser clients must call `/api/terminal/handoff` with the normal Authorization header before navigating to `/terminal`.

## Security headers

Every response gets a restrictive CSP, `X-Content-Type-Options: nosniff`, `Referrer-Policy: strict-origin-when-cross-origin`, and no-store cache headers. `X-Frame-Options: DENY` is set except for `/snapshot` when the Go API returns an explicit HTTPS frame-ancestor allowlist; that route relies on CSP `frame-ancestors` because `X-Frame-Options` has no allowlist form.

## Request log

Every request the proxy serves — including terminal websocket sessions, the 401/403 its auth gates answer themselves, and its 502 error paths, none of which reach the Go request log behind it — is recorded as one JSON line by `request_log.js` and kept in the `proxy` log source through the `output_log.js` sink, so the admin MCP `log_read` tool can read it. Each record carries the time, level, method, path with query values removed, status, duration and the proxy's own auth outcome (`public` / `ok` / `session` / `failed` / `none`), and its request id is echoed in an `X-Hive-Request-Id` response header and in the proxy's failure lines, so a client-visible refusal can be matched to the proxy's own record; on a forwarded request the proxy also sends the id upstream, so the Go `requests` record's `request_id` joins the two logs per request. The records also carry the gateway's half of the pre-handler wait `duration_ms` cannot see: `accept_ms`, on a socket's first request only, from the socket being accepted to the proxy starting on the request, and `forward_ms`, on a forwarded request, from the proxy starting on it to sending it upstream — during a slow spell, the seconds show up in one of the two logs' fields or in neither, which is what names the waiting part. A forwarded record also carries `upstream_ms` (sending the request upstream to its answer's headers) and the Go API's `queue_ms` and `app_ms` from that answer's `Server-Timing`. `slow_requests.js` keeps the 20 slowest requests of at least one second from the last 7 days, with those timings, in `slowest-requests.json` beside the proxy log (reloaded at start), and prints each one that enters the list as a warn-level `slow request` line in the `proxy` log source.

## Local development

```bash
cd src/proxy
npm install
HIVE_DASHBOARD_TOKEN=dev HIVE_API_URL=http://127.0.0.1:3002 npm start
npm test
```

Set `HIVE_STATIC_DIR` to serve a built dashboard from a non-default path.
