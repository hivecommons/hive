Docker Compose is the default standalone runtime for a local Hive spoke; this page preserves the former top-level README quick start in full.

## Quick Start

Two supported standalone runtimes. **Docker Compose is the default** and is what
the rest of this README assumes; **Podman** is a parallel supported choice, not
an experiment and not a recommendation over Docker. Pick one; they install the
same two services (Hive plus its authenticating gateway) and land the dashboard
on the same port.

| | [Docker Compose](#quick-start-docker-compose) | [Podman](quickstart-podman.md) |
| --- | --- | --- |
| Lifecycle | `docker compose up -d` | Quadlet units under systemd |
| Runs as | the Docker daemon | rootful **or** rootless |
| Update path | pull and recreate; optional Watchtower profile | [pinned by digest, with rollback](podman-quadlet-update-rollback.md) |

## Quick Start (Docker Compose)

**Prerequisites**

- Docker Engine 24+ with the Compose v2 plugin (`docker compose`, not the legacy `docker-compose`)
- A Linux, macOS, or Windows (WSL2) host on `amd64` or `arm64`; the pre-built images are multi-arch
- `git`, `openssl`, and a GitHub token (PAT or App) for the org you want the hive to work on

Follow these steps in order. Each step ends with what you should see before
you move on.

1. **Clone the repository.**

   ```bash
   git clone https://github.com/hivecommons/hive.git
   cd hive
   ```

2. **Generate `src/hive.yaml` from the example.** The example ships
   `dashboard.port: 3001` for local source runs. Compose needs the Go API on
   3002 for its healthcheck, so this command rewrites the port while it copies
   the file. The `sed` syntax works on Linux, macOS, and WSL2.

   ```bash
   sed 's/^  port: 3001$/  port: 3002/' src/hive.yaml.example > src/hive.yaml
   ```

3. **Set the required project fields in `src/hive.yaml`.** Open the file and
   set `project.org` and `project.repos`. Set `project.primary_repo` to one of
   those repos, or remove the field. You can also set `project.ai_author`. See
   [Minimum required configuration](operator-reference/README.md#minimum-required-configuration).

4. **Create `src/.env` with owner-only permissions.** The file holds live
   tokens, so create it with mode `0600` before writing anything to it.

   ```bash
   install -m 600 /dev/null src/.env
   ```

   Use `src/.env`, not `./.env`. `-f src/docker-compose.yaml` makes `src/` the
   Compose project directory, so Compose reads `.env` from there, the same
   place the compose file's own `./hive.yaml` and `./secrets` mounts resolve
   against. A `.env` at the repo root is read by nothing. Both paths are
   gitignored, so neither git nor Compose warns you: the hive starts and then
   returns 401 on every GitHub call, which looks like a bad token rather than
   an unread file.

5. **Add your GitHub token.** A classic PAT needs the `repo` scope; see
   [Personal access token (PAT) scopes](github-app-setup.md#personal-access-token-pat-scopes).

   ```bash
   echo "HIVE_GITHUB_TOKEN=ghp_..." >> src/.env
   ```

6. **Add a dashboard token (required).** The dashboard's auth proxy enforces
   this token and refuses to start without one, so the gateway on `:3001`
   would proxy to a port nothing is listening on.
   [`src/deploy/quadlet/hive.env.example`](../deploy/quadlet/hive.env.example)
   is the contract for both runtimes.

   ```bash
   printf 'HIVE_DASHBOARD_TOKEN=%s\n' "$(openssl rand -hex 32)" >> src/.env
   ```

7. **Start the stack.** `--wait` returns once the services report healthy.

   ```bash
   docker compose -f src/docker-compose.yaml up -d --wait
   ```

8. **Verify the installation.** The dashboard is at `http://localhost:3001`.
   Check that it responds through the gateway.

   ```bash
   curl -sf http://127.0.0.1:3001/api/health     # -> {"status":"ok"}
   ```

9. **Continue with the first session.** Your container is running, so go back
   to [Getting started](getting-started.md#obtain-a-hive-and-check-access) and
   follow the first-session route, starting with
   [Step 0](getting-started.md#step-0--before-you-start-do-this-first).

The pre-built image tag is documented in [src/docs/operator-reference.md#image-provenance-and-tags](operator-reference.md#image-provenance-and-tags). Standalone image references come from one source of truth, [`src/deploy/standalone-images.sh`](../deploy/standalone-images.sh).

To build from source instead of pulling the pre-built image:

```bash
docker compose -f src/docker-compose.yaml build
docker compose -f src/docker-compose.yaml up -d --wait
```
