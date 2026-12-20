# Register a self-hosted hive on a hub

This page is for people who run their own hive and want it listed on a hub such as hive.hivecommons.dev. It mirrors the **Self-host** card on the hub's `/get-started` page. Operators who run a hub and want to enable or audit this flow should read [hub-deployment.md](hub-deployment.md#self-service-registration) instead.

A self-hosted hive is complete on its own. Listing it on a hub is optional and gives you a public entry in Active Hives, an online badge, and a place in the fleet views. The hub lists your hive as directory metadata only. It never sends your hive credentials, upgrades or management actions, and you never receive the hub's master secret.

## Before you start

- A running or ready-to-run hive. See [Docker Compose](quickstart-docker-compose.md), [Podman](quickstart-podman.md) or [Kubernetes](kubernetes-deployment.md).
- A GitHub account with **admin** permission on every repo the hive will work on. The hub checks this with your own GitHub token at registration time. `maintain` or `write` is not enough.
- A GitHub account with **admin** permission is all a public repo needs. You do **not** need a hosted hive, and your own hive's GitHub App is not involved: registration is self-service from **My Hives** on the hub.
- For a **private or org-restricted repo** the hub cannot read your role with your sign-in token. It then asks the hub's own GitHub App, installed on that repo, for your role. Install the Hive Commons App from [github.com/apps/hivecommons-hive/installations/new](https://github.com/apps/hivecommons-hive/installations/new) (on hive.hivecommons.dev) and retry. This is a different App from the one you created for your own hive; yours does not help the hub. The refusal message says to install the Hive GitHub App on the repo but does not link to it, so use this link.
- Your dashboard does not need to be public. The dashboard URL in the form is optional, and the hub refuses a private or internal address, so leave it blank for a tailnet-only hive. The hive reaches the hub with outbound heartbeats only, so tailnet-only with no Funnel works; you just do not get a clickable dashboard link in the hub listing unless you also tunnel the dashboard (see "Optional: an outbound tunnel" below).
- A hub whose operator has enabled self-service registration. If the **Register your own hive** button sends you to the self-hosting guide instead of opening a form, the hub has it off; ask that hub's operator.

## Steps

1. Sign in to the hub with GitHub and open **My Hives**.
2. Click **Register your own hive**.
3. Fill in a short name, the GitHub org, the repos (as `owner/name`), and optionally the public `https` URL of your hive's dashboard. Your hive ID becomes `byo-<your login>--<name>`, with two hyphens between login and name.
4. Submit. The hub checks admin permission on each repo. One failing repo refuses the whole request and stores nothing.
5. **Copy the key now.** The dialog shows `HIVE_HEARTBEAT_KEY` exactly once and the hub keeps only a hash. Closing the dialog is final. If you miss it, rotate the key (below) rather than registering again.
6. Start the spoke with one of the snippets below, substituting the values from the dialog.
7. After the first accepted heartbeat the hive shows as online in **Self-hosted hives** and appears in Active Hives with the **self-hosted** type.

## Snippets

The dialog gives you these three, already filled in. Each sets `HIVE_HUB_URL`, `HIVE_ID`, `HIVE_HEARTBEAT_KEY` and `HIVE_SSO_PUBLIC_KEY`. The heartbeat key authenticates the spoke to the hub; the public key verifies signed hub responses. Do not set `HIVE_HUB_SECRET`; a self-service hive never has one.

The heartbeat key authenticates your spoke **to** the hub. `HIVE_SSO_PUBLIC_KEY`
is the hub's hex-encoded Ed25519 public key, which the spoke uses to verify the
hub's signed **response**. It is not the heartbeat key. During a hub signing-key
rotation, ask the operator for the previous public key as well and set it as
`HIVE_SSO_PUBLIC_KEY_PREV`. Never put the hub's private key or master secret on
the spoke.

**The same key also lets the hub sign people in to your hive.** The spoke uses
`HIVE_SSO_PUBLIC_KEY` to accept sign-in handoffs from the hub as well as to
check heartbeat responses. Once it is set, anyone who can sign with the hub's
key, including a hub admin, can open your dashboard through the hub, and may get
owner access. To limit who can sign in, set `dashboard.authorized_users`. If you
do not want hub sign-in at all, leave `HIVE_SSO_PUBLIC_KEY` unset: heartbeats
still work, but the spoke cannot check that responses really came from the hub.

Docker Compose:

```yaml
services:
  hive:
    image: ghcr.io/hivecommons/hive:stable
    environment:
      HIVE_HUB_URL: "https://hive.example.com"
      HIVE_ID: "byo-yourlogin--yourname"
      HIVE_HEARTBEAT_KEY: "<the key shown once>"
      HIVE_SSO_PUBLIC_KEY: "<hub public key>"
```

Podman:

```sh
podman run -d --name hive \
  -e HIVE_HUB_URL="https://hive.example.com" \
  -e HIVE_ID="byo-yourlogin--yourname" \
  -e HIVE_HEARTBEAT_KEY="<the key shown once>" \
  -e HIVE_SSO_PUBLIC_KEY="<hub public key>" \
  ghcr.io/hivecommons/hive:stable
```

Kubernetes (mount or `envFrom` this Secret into the spoke Deployment):

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: hive-hub-credentials
type: Opaque
stringData:
  HIVE_HUB_URL: "https://hive.example.com"
  HIVE_ID: "byo-yourlogin--yourname"
  HIVE_HEARTBEAT_KEY: "<the key shown once>"
  HIVE_SSO_PUBLIC_KEY: "<hub public key>"
```

The snippets show only the hub-facing variables. Your hive still needs its usual configuration (GitHub token or App, model backend, storage) from the quickstart you followed.

Older snippets lack the public key. Ask the hub operator for its current SSO
public key through a trusted channel and set `HIVE_SSO_PUBLIC_KEY` on the
spoke. Hub signing-key rotations also require manually refreshing this key:
the hub cannot update a self-hosted spoke. Alternatively, intentionally rotate
the heartbeat key to get a new snippet, and update both `HIVE_HEARTBEAT_KEY`
and `HIVE_SSO_PUBLIC_KEY` on the spoke. See the
[hub rotation guidance](hub-deployment.md#master-rotation-and-spokes-that-hold-only-derived-keys).

## Registering does not turn on Ask Hive

A registered hive is a directory listing and a heartbeat; it does not by itself enable Ask Hive. The hub relay serves hosted hives by default. A hub admin can opt in to registered hives (`HIVE_ASK_RELAY_HIVES=registered`) and the hive then needs `ask.enabled: true` and `ask.mode: hub` ([Ask AI help](ask-ai-help.md#a-self-hosted-hive-on-the-hub-relay)). Whether hive.hivecommons.dev serves registered hives is the hub operator's setting. Until you know it does, configure your own Kapa.ai key with `ask.kapa.api_key_file` ([Ask AI help](ask-ai-help.md#turning-it-on-for-a-self-hosted-hive)).

## Public or private listing

A new registration is listed publicly in Active Hives and the hub registry unless you register it as private. The **Register your own hive** form has no visibility field, so a form registration is always public. To change it later, call the visibility endpoint as the owner while signed in to the hub:

```http
PUT /api/saas/hives/byo-yourlogin--yourname/visibility
Content-Type: application/json

{"is_public": false}
```

Send `{"is_public": true}` to list it publicly again. **My Hives** shows a visibility switch for hosted hives only, so for a self-hosted hive this endpoint is the way to change it. The hub's stored choice overrides the `hub.is_public` value your spoke reports. A hive registered before the hub stored this choice keeps using the spoke's `hub.is_public` until you set it here. The endpoint is listed in the [hub SaaS API reference](api-reference/hub-saas.md).

## Rotate the key

Open **Self-hosted hives** and click **Rotate key** on the entry. The hub mints a new key and shows it once, the same way as at registration. The previous key keeps working for ten minutes so a running spoke can be updated without a gap; after that only the new key is accepted. Rotate if the key was lost, pasted somewhere it should not have been, or if you suspect it leaked.

With the default `env` keystore, `HIVE_HEARTBEAT_KEY` is also fallback key
material for secrets at rest when neither `HIVE_SECRETS_KEY_FILE` nor
`HIVE_SECRETS_KEY` is set. The encryption key is derived separately; rotating
the heartbeat key still changes the sealing key. Preserve the old heartbeat key
as `HIVE_HEARTBEAT_KEY_PREVIOUS` while existing secrets are re-sealed, or use a
separate secrets key. Keep old key material until migration is complete; see
[secrets at rest](env-vars.md#secrets-at-rest-keystore) and
[rotation guidance](hub-deployment.md#master-rotation-and-spokes-that-hold-only-derived-keys).

## Remove the hive

Click **Remove** on the entry. The key stops working at once and the listing disappears. Your hive keeps running; only the hub entry is gone. A hub admin can also remove any self-service hive.

## Expiry

A registered hive that sends no accepted heartbeat for 24 hours (the hub's default; the dialog shows the actual window) is removed automatically, key and listing together. This also applies to a registration that never heartbeated. If your hive was down for longer than that, register it again and start it with the new key.

## Limits and what the key does

- One person may hold a limited number of self-service hives at once; the hub's default is 5. Remove one to register another.
- The key authenticates heartbeats for your one hive ID and nothing else. It cannot act as another hive, as a hosted hive, or as the hub.
- The hub never gives a self-service hive GitHub App credentials, a gateway, a cluster ID, authorized-user lists, upgrade or branch-switch instructions, restarts or fleet-breaker actions. Display-only data such as hub banners still arrives.
- Every registration, refusal, rotation, removal and expiry is written to the hub's audit log without the key.

## Troubleshooting

- **The button goes to the self-hosting guide instead of a form.** The hub has self-service registration off. Ask the operator to set `HIVE_HUB_SELFSERVICE_REGISTRATION`.
- **403 "could not verify your admin role".** Install the Hive Commons App on that repo (link above) and retry; see the second bullet under Before you start.
- **403 naming a repo.** You do not have admin permission on that repo under the GitHub account you signed in with. Fix the permission or remove the repo from the list.
- **429.** You are at the per-user cap. Remove an entry you no longer use.
- **The hive never shows as online.** Check that `HIVE_HUB_URL`, `HIVE_ID` and `HIVE_HEARTBEAT_KEY` are set on the spoke and that `HIVE_ID` matches the registered ID exactly. The spoke logs `hub heartbeat rejected status=401` when the key does not match; rotate and paste the new key.
- **`heartbeat verify` reports `bad-signature`.** This checks the hub's response signature, not the bearer key sent to the hub. Snippets from before this setup change set only `HIVE_HUB_URL`, `HIVE_ID` and `HIVE_HEARTBEAT_KEY`, so they did not install the response-verification key. Check that the trusted `HIVE_SSO_PUBLIC_KEY` (and, during rotation, `HIVE_SSO_PUBLIC_KEY_PREV`) matches the hub's signing generation and is available to the spoke. A missing, malformed or stale key, a modified response, or a wrong hub can all cause this warning. In the default `log-only` mode the response is accepted without verified authenticity; in `enforce` mode it is rejected. Do not treat acceptance as proof of a valid signature. The hub's delegation-key endpoint publishes a different key and is not the heartbeat verification key.
- **`feedback: hub bundle relay failed` with status 503.** This is a separate feedback relay request; the status alone does not establish why the hub could not handle it or whether it is related to heartbeat verification. Ask the hub operator to inspect the feedback service and its logs.
- **The entry disappeared.** It expired after the hub's heartbeat window. Register again.

## Optional: an outbound tunnel for relays and the dashboard

A hive behind a tailnet or NAT can open one outbound WebSocket to the hub, so the hub can carry traffic to it. Set `hub.tunnel: true` in the hive config (off by default). The hive dials `/api/tunnel` with its heartbeat key and reconnects with backoff.

- Contributor relays: the hub forwards `/h/<hive-id>/api/contribute/...` over the tunnel. The hive still checks task tokens and writes its own audit log. While the tunnel is up the hub also advertises a ready-made relay URL (`tunnelContributeUrl`, `<hub>/h/<hive-id>/contribute`) in `/api/registry` and `/api/saas/my-hives`, so `just contribute-setup` can pick a hive that has no public dashboard. A contributor using a hub with a non-default public URL sets `HIVE_REGISTRY_ORIGIN` to match.
- Dashboard: also set `hub.tunnel_dashboard: true`. The hub serves the dashboard on the hive's own host, `https://<hive-id>.<tunnel domain>/`, never under the hub's address, so the browser keeps each hive's cookies and storage apart from the hub's. The hub operator chooses the tunnel domain with `HIVE_HUB_TUNNEL_DASHBOARD_DOMAIN` and points a wildcard DNS name and certificate for it at the hub. The domain must not share the hub's registrable domain; the hub refuses one that does, and with none set the dashboard is not offered. The owner opens it from the hive's name in My Hives (or `<hub>/h/<hive-id>/open`); the hub checks ownership, hands over to the hive's host with a single-use pass, and signs the owner in on the hive through `HIVE_SSO_PUBLIC_KEY`. While the tunnel is down, My Hives shows "Dashboard unreachable". On that host the hub admits only the owner, re-checks ownership on every request, and refuses everyone else before the request reaches your hive. The hub's own cookies are never forwarded to the hive.
- Ask Hive: with Ask enabled on the spoke and the hub operator allowing registered hives (`HIVE_ASK_RELAY_HIVES=registered`), owners can open Ask Hive from their Fleet row. It does not need `hub.tunnel_dashboard`. The spoke still checks local access and consent; a disconnected tunnel reports that the hive is unreachable.
- Every forwarded request is logged by the hub and by the hive. Only self-hosted hives can tunnel, and a hub operator can turn the feature off with `HIVE_HUB_TUNNEL_DISABLED=1`.
- While the tunnel is down, the hive is offline for relays and proxied requests answer 502. The heartbeat keeps arriving and reports the tunnel's state, so the hub's My Hives row shows a "hub tunnel down" line instead of the hive merely looking unreachable.
