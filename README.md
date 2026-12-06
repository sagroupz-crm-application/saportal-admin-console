# SA Portal — Admin Console

Operations control center for the SA Portal service fleet. Runs as its own
microservice (port **8020**, your standard structure: `main.go`, `go.mod`,
`config`, `routes`, `handler`, `services`) and manages every other service
through a **dynamic, JSON-persisted catalog** — adding a service is data, never
a code change.

## Features

- **Live dashboard** — per service: running state, health check, CPU, memory,
  uptime, port. Auto-refreshes.
- **Lifecycle control** — start / stop / restart per service (via systemd).
- **Logs** — recent journal snapshot + live streaming over server-sent events.
- **Pull & restart deploys** — per service: `git pull` (clones first when the
  directory is empty) → optional build command → systemd restart → health
  check, with step-by-step progress and history.
- **Dynamic catalog** — add/edit/remove services from the UI or the REST API;
  everything persists to `services.json`.
- **Token auth** — every `/api/*` call needs the bearer token (long random
  value in production).

## Run (development, Windows or Linux)

```bash
cd admin-console
cp .env.example .env     # adjust ADMIN_TOKEN
go build -o bin/admin-console.exe .
./bin/admin-console.exe  # http://localhost:8020
```

On non-Linux systems OS control (systemd/journald) shows as `n/a os`; the
catalog, UI and API still work.

## Production (Ubuntu + systemd)

1. Build a Linux binary: `GOOS=linux GOARCH=amd64 go build -o bin/admin-console .`
2. Install: `/opt/saportal/admin-console/admin-console` with `services.json`
   and `.env` beside it (see `deploy/systemd/saportal-admin-console.service`).
3. Grant the service user permission to control the fleet — `/etc/sudoers.d/saportal-console`:

   ```
   saportal ALL=(root) NOPASSWD: /usr/bin/systemctl start saportal-*, /usr/bin/systemctl stop saportal-*, /usr/bin/systemctl restart saportal-*, /usr/bin/systemctl show saportal-*, /usr/bin/journalctl -u saportal-*
   ```

   and set `CONSOLE_SUDO="sudo -n"` in the console's `.env`.
4. Access only via SSH tunnel (the console binds to 127.0.0.1):

   ```bash
   ssh -L 8020:localhost:8020 you@server
   # open http://localhost:8020
   ```

## REST API (token: `Authorization: Bearer <token>`)

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/overview` | all services + live status |
| GET/POST | `/api/v1/services` | list / add definitions |
| GET/PUT/PATCH/DELETE | `/api/v1/services/{name}` | one definition |
| POST | `/api/v1/services/{name}/start` `/stop` `/restart` | lifecycle |
| GET | `/api/v1/services/{name}/logs?lines=300` | journal snapshot |
| GET | `/api/v1/services/{name}/logs/stream` | live stream (SSE; `?token=` accepted) |
| POST | `/api/v1/services/{name}/deploy` | pull → build → restart → health |
| GET | `/api/v1/services/{name}/deploy` | running flag + recent history |

Service definition fields: `name`, `description`, `dir`, `unit`, `port`,
`health_path`, `group`, `git_repo`, `git_branch`, `build_command`, `disabled`.

## Security notes

- Bind stays on `127.0.0.1`; never expose 8020 publicly.
- `ADMIN_TOKEN` must be a long random string in production.
- The console can run arbitrary `build_command` strings as its user — that user
  should own the service checkouts and nothing else.
