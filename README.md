# ORBIT

**Universal digital operations platform** — free, self-hosted, modular.

ORBIT replaces a stack of disconnected subscriptions (task management, automation, data, docs) with one platform: independent modules sharing a single login, one data model, and a built-in automation engine. A task event in one module can trigger a workflow that updates data in another — natively, without glue code.

> **Status: v1.2.0 — released and self-hostable today.** Twelve tagged releases so far. The platform core plus four product modules are live, hardened by a [published security audit](docs/security/audit-2026-11-21.md) with a live attack suite that runs against every release. Decisions are documented as [ADRs](docs/adr); every feature ships from a written [plan](docs/plans) with end-to-end verification.

## What works today

- **Accounts & workspaces** — signup, login (Argon2id, revocable sessions, rate limiting), tenant-isolated workspaces, shareable invites, in-app notifications
- **Work Management** — projects, boards (drag-and-drop), list/calendar/timeline views, tasks, subtasks, dependencies, labels, comments, time tracking
- **Data** — tables with typed columns, records, CSV import/export, public forms on secret URLs
- **Docs** — pages attached to projects, feeding the event log
- **Automation engine** — durable Postgres-backed workflows: event/manual/webhook/schedule triggers, HTTP, log, email, and branch nodes, **connector presets** (Slack, Discord, Telegram, generic webhook), per-step durability, restart recovery, **workflow evals** (dry-run replays with assertions), self-healing failure notifications with one-click retry
- **AI-native surface** — built-in **MCP server** (JSON-RPC, 10 tools) so Claude/Cursor/ChatGPT can operate your workspace, plus named **agent identities** with audit attribution
- **API tokens & security** — Bearer tokens (SHA-256 at rest), live security audit over every route, uniform 404s on secret URLs
- **Desktop app** — Electron shell for any self-hosted instance (`apps/desktop`)

## Run the full stack

Requires Docker with Compose:

```bash
git clone https://github.com/devspak-s8/orbit.git
cd orbit
docker compose up -d
```

- Web UI: http://localhost:8081
- API: http://localhost:8082/healthz
- PostgreSQL: `localhost:5434` (user `orbit`, password `orbit`, db `orbit`)

The API applies database migrations automatically at startup.

### Self-hosting and network exposure

The Compose file is configured for local use. It publishes the web UI on
`8081:80`, the API directly on `8082:8080`, and PostgreSQL on `5434:5432`.
These mappings bind to all host interfaces by default, and the stack does not
provide TLS. Do not expose the database port to untrusted networks. The API
only needs PostgreSQL on the internal Compose network at `db:5432`; remove
the database `ports` mapping unless host access is needed. If you do need host
access, bind it to loopback, for example `127.0.0.1:5434:5432`. Changing the
host port alone does not secure the database.

Before making an instance reachable outside your machine:

- Replace the development database credentials. In `compose.yaml`, update
  `POSTGRES_USER`, `POSTGRES_PASSWORD`, and `POSTGRES_DB` under `db`, and
  update the matching credentials and database in the API's
  `ORBIT_DATABASE_URL`. Compose currently hard-codes these values, so setting
  a shell variable alone does not change the containers. Keep production
  secrets out of version control; URL-encode special characters in a password
  used in `ORBIT_DATABASE_URL`.
- The Compose stack serves HTTP, not HTTPS. For a TLS reverse proxy running on
  the Docker host, bind the web port to loopback (`127.0.0.1:8081:80`) and
  remove the API's `8082:8080` mapping; the web container already proxies
  `/v1` API requests to the API service internally. It does not forward
  `/mcp`, so removing the mapping cuts off MCP clients. If you use them, bind
  the API to loopback instead (`127.0.0.1:8082:8080`) and, for remote clients,
  route `/mcp` to it from the TLS proxy. If the reverse proxy is another
  container, connect it to the Compose network instead of publishing the web
  or API ports publicly.
- When TLS terminates before the API, set `ORBIT_COOKIE_SECURE` to the literal
  value `true` in the API service's `environment` so session cookies are sent
  only over HTTPS. Compose currently leaves it unset. `ORBIT_CORS_ORIGINS`
  defaults to the local Vite dev server; the Compose web UI and API share an
  origin through nginx, so change CORS only when a separate browser origin
  needs direct API access. List only the exact allowed origins, separated by
  commas.

`POSTGRES_PASSWORD` initializes a new database volume; changing it in
`compose.yaml` does not rotate the password in an already-initialized
`orbit-db` volume. Update the password in PostgreSQL as part of rotation.

## Development

Prerequisites: Go 1.26+, Node 22+, Docker.

```bash
docker compose up -d db   # database only

cd server
go run ./cmd/api          # API on :8080 (uses localhost:5434)

cd apps/web
npm install
npm run dev               # web on :5173, proxies /v1 to :8080
```

### Tests

```bash
cd server && go test ./...
```

Requires the dev database (`docker compose up -d db`). CI runs the same suite against a fresh PostgreSQL on every push.

### Configuration

These are the API's defaults from `server/internal/config`. The Compose file
explicitly sets `ORBIT_HTTP_ADDR` and `ORBIT_DATABASE_URL`; its database URL
uses the internal hostname `db:5432`, while the default below is for running
the API directly on your host. To configure other API settings in Compose,
add them to the `api` service's `environment` section.

| Variable | Default | Purpose |
|---|---|---|
| `ORBIT_HTTP_ADDR` | `:8080` | API listen address |
| `ORBIT_DATABASE_URL` | `postgres://orbit:orbit@localhost:5434/orbit?sslmode=disable` | PostgreSQL connection string |
| `ORBIT_CORS_ORIGINS` | `http://localhost:5173` | Allowed browser origins (comma-separated) |
| `ORBIT_COOKIE_SECURE` | `false` | Set to the literal `true` when the API is served over HTTPS; enables the Secure flag on session cookies |
| `ORBIT_DATA_DIR` | `./data` | Directory for File Studio's disk-backed uploads |
| `ORBIT_SMTP_HOST` | *(empty)* | Outbound SMTP relay for email nodes — empty disables email with a clear error |
| `ORBIT_SMTP_PORT` | `587` | SMTP relay port |
| `ORBIT_SMTP_USER` / `ORBIT_SMTP_PASS` | *(empty)* | SMTP credentials |
| `ORBIT_SMTP_FROM` | `orbit@localhost` | Envelope sender |
| `ORBIT_LLM_BASE_URL` | `https://api.openai.com/v1` | OpenAI-compatible endpoint for AI workflow nodes |
| `ORBIT_LLM_API_KEY` | *(empty)* | API key for the configured LLM endpoint |
| `ORBIT_LLM_MODEL` | *(empty)* | Model name sent to the configured endpoint |

File Studio uploads are stored on disk under `ORBIT_DATA_DIR`, not in
PostgreSQL. In the Compose stack the default `./data` resolves to `/data`,
which the API container's non-root user (UID 10001) cannot create, so uploads
fail with a 500 error. To enable them, add a persistent volume in
`compose.yaml`:

```yaml
services:
  api:
    environment:
      ORBIT_DATA_DIR: /home/orbit/data
    volumes:
      - orbit-files:/home/orbit

volumes:
  orbit-files:
```

Merge these keys into the existing sections. Mount the volume at
`/home/orbit`, which that user already owns; a new named volume mounted at
`/data` is owned by root and uploads still fail.

### Webhooks

Any workflow can be triggered from anywhere on the internet: give it the
`webhook` trigger, validate it, and the workflow page shows a unique URL:

```bash
curl -X POST -H "Content-Type: application/json" \
  -d '{"name":"Ada","message":"hello"}' \
  http://your-orbit/hooks/<token>
```

The JSON body becomes the run's payload — `{{payload.name}}` in any node
config substitutes from it. The secret is the URL; unknown URLs return
the same 404 as missing ones. Deliveries are rate-limited and audited.

### Desktop app

ORBIT also ships as a desktop app: an Electron shell for any self-hosted
instance. Enter your server URL once — the app verifies `/healthz`, then
opens your workspace in its own window with a tray icon.

```bash
cd apps/desktop
npm install
npm start         # run from source
npm run dist      # build the installer (Windows NSIS; mac/linux configured)
```

## Contributing

The highest-leverage contribution is a **new module** — ORBIT is designed
so a module is a self-contained Go package plus a web page, with the
platform providing accounts, workspaces, events, and automation:

1. Read `docs/adr/0002-modular-monolith-and-monorepo.md`, then study
   `server/internal/demo` (the reference module: schema, manifest, routes,
   events, uninstall hook — under 150 lines of Go)
2. Pick from the post-1.0 module list in `docs/ROADMAP.md` — Infrastructure
   Studio, Observability, Security Lab, AI Studio, File Studio — or propose
   your own
3. Connector presets (Twilio, GitHub, PagerDuty…) are self-contained
   entries in `server/internal/automation/connectors.go`

Every PR runs the full suite (Go + web build, serialized against a fresh
PostgreSQL). A live security audit (`TestSecurityAudit`) runs against a
booted instance — add your routes to its inventory and it will verify
your auth and tenant isolation for you.

## Backups

Back up PostgreSQL and the File Studio data directory. PostgreSQL contains
workspace records and file metadata; uploaded file contents are stored
separately under `ORBIT_DATA_DIR`. The Compose stack needs the volume described
in [Configuration](#configuration) before File Studio uploads work.

These commands use the default `orbit` user and database. If you changed
`POSTGRES_USER` or `POSTGRES_DB`, pass the new values to `-U` and `-d`. The
file commands assume the `/home/orbit` volume and at least one upload.

```bash
mkdir -p backups

# Back up the database
docker compose exec -T db pg_dump -U orbit -d orbit > backups/orbit-$(date +%Y%m%d-%H%M%S).sql

# Back up File Studio uploads
docker compose exec -T api tar -C /home/orbit -czf - data > backups/orbit-files-$(date +%Y%m%d-%H%M%S).tar.gz

# Restore into an empty database that is already running
cat backups/orbit-YYYYMMDD-HHMMSS.sql | docker compose exec -T db psql -U orbit -d orbit

# Restore File Studio uploads
cat backups/orbit-files-YYYYMMDD-HHMMSS.tar.gz | docker compose exec -T api tar -C /home/orbit -xzf -
```

Do not use `docker compose down -v` to prepare a restore on an existing
instance: it deletes all Compose-managed volumes. Restore into a deliberately
fresh database instead, and preserve the File Studio data directory separately.

The restore path is verified: a dump of the alpha schema (15 tables) restores cleanly with all data intact.

## Architecture

```
apps/web/         React + TypeScript + Tailwind (Vite)
apps/desktop/     Electron shell for any self-hosted instance
server/           Go API — domains: identity, workspaces, modules, events,
                  automation (workflow engine), work (Work Management),
                  demo (reference module)
compose.yaml      Full stack: web (nginx) -> api (Go) -> db (PostgreSQL)
docs/adr/         Architecture decision records
docs/plans/       Implementation plans (e.g. Work Management)
```

Key decisions (see [docs/adr](docs/adr)): modular monolith, standard-library HTTP, PostgreSQL as the only infrastructure, workflows as durable Postgres-backed executions, event publishing transactional with the change that produced it.

## Licence

Apache License 2.0 — see [LICENSE](LICENSE).