# Running Magpie as a Headless Server

Run `magpie serve --transport http --api --metrics --log-format json` on a Linux VPS, macOS host, Windows server, or container orchestrator to expose the 16-tool MCP endpoint (`/mcp`), the OpenAPI 3.1 REST API (`/api/v1/*`, `/openapi.json`), Firecrawl v2 compatibility (`--compat firecrawl`), and Prometheus telemetry (`/metrics`).

All ready-to-use service definitions live under [`deploy/`](../deploy/).

## Requirements & security defaults

- **Non-root execution:** every template runs Magpie as an unprivileged user (never `root`).
- **Loopback by default:** `--addr` defaults to `127.0.0.1:8080`. Binding a non-loopback address (`0.0.0.0:8080`) refuses to start unless a Bearer token is provided via `--token-file` or `MAGPIE_SERVE_TOKEN`.
- **Token files, never CLI flags or world-readable descriptors:** pass `--token-file` pointing to a restricted secret file instead of baking tokens into `.plist`, `.xml`, or `.env` files.
- **Built-in health check:** `magpie serve --healthcheck [--addr 127.0.0.1:8080]` probes `GET /healthz` using Go stdlib (bypasses `HTTP_PROXY`, touches no SQLite DB, exits `0` on HTTP 200 and `1` otherwise) so minimal and browser container images need neither `curl` nor `wget`.

---

## Linux (systemd)

Templates: [`deploy/systemd/`](../deploy/systemd/).

```bash
# 1. Create service user and directories
sudo useradd --system --home-dir /var/lib/magpie --shell /usr/sbin/nologin magpie
sudo install -d -o magpie -g magpie -m 0750 /etc/magpie /etc/magpie/jobs /var/lib/magpie /var/cache/magpie /var/backups/magpie

# 2. Generate Bearer token (0600, owned by magpie)
openssl rand -hex 32 | sudo tee /etc/magpie/serve.token >/dev/null
sudo chown magpie:magpie /etc/magpie/serve.token
sudo chmod 0600 /etc/magpie/serve.token

# 3. Install environment & unit files
sudo cp deploy/systemd/magpie.env.example /etc/magpie/magpie.env
sudo chown magpie:magpie /etc/magpie/magpie.env
sudo chmod 0600 /etc/magpie/magpie.env

sudo cp deploy/systemd/magpie.service /etc/systemd/system/
sudo cp deploy/systemd/magpie-job@.service /etc/systemd/system/
sudo cp deploy/systemd/magpie-backup.service deploy/systemd/magpie-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now magpie.service magpie-backup.timer

# 4. Verify
/usr/bin/magpie serve --healthcheck --addr 127.0.0.1:8080
sudo journalctl -u magpie.service -n 20 --no-pager
```

### Scheduled recipe jobs (`magpie-job@.service`)

Drop any validated recipe at `/etc/magpie/jobs/<name>.magpie.yaml` and pair it with a `.timer` unit calling `magpie-job@<name>.service`. The template invokes `/usr/bin/magpie run /etc/magpie/jobs/%i.magpie.yaml` directly (no shell word-splitting).

### Chromium sandbox note on Linux

`magpie.service` deliberately omits `NoNewPrivileges=yes` so Chromium's sandbox can initialize when `--render browser` runs. If your VPS kernel disables unprivileged user namespaces (`kernel.unprivileged_userns_clone=0`), either enable them or set `MAGPIE_CHROME_NO_SANDBOX=1` in `/etc/magpie/magpie.env` only inside an isolated container/VM.

---

## macOS (launchd)

Template: [`deploy/launchd/com.motherlodelab.magpie.plist`](../deploy/launchd/com.motherlodelab.magpie.plist).

```bash
mkdir -p ~/.config/magpie ~/Library/Logs/magpie
openssl rand -hex 32 > ~/.config/magpie/serve.token
chmod 0600 ~/.config/magpie/serve.token

sed "s|REPLACE_WITH_USER|$USER|g" deploy/launchd/com.motherlodelab.magpie.plist \
  > ~/Library/LaunchAgents/com.motherlodelab.magpie.plist

launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/com.motherlodelab.magpie.plist
magpie serve --healthcheck --addr 127.0.0.1:8080
```

---

## Windows (WinSW / NSSM)

Templates and PowerShell setup/teardown instructions: [`deploy/windows/`](../deploy/windows/README.md) (`magpie-winsw.xml`).

---

## Docker Compose & Prometheus `/metrics`

Templates: [`deploy/docker/`](../deploy/docker/README.md).

```bash
cd deploy/docker
mkdir -p secrets && chmod 0700 secrets
openssl rand -hex 32 > secrets/magpie.token && chmod 0444 secrets/magpie.token
# On SELinux-enforcing hosts: chcon -t container_file_t secrets/magpie.token

docker compose --profile monitoring up -d --wait
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS -H "Authorization: Bearer $(cat secrets/magpie.token)" http://127.0.0.1:8080/metrics | grep magpie_pages_total
```

Both `magpie` (`UID 10001`) and `prom/prometheus` (`UID 65534`) mount the secret read-only at `/run/secrets/magpie_token`. Magpie suppresses the `chmod 0600` warning for `/run/secrets/*` mounts while preserving it for regular host paths.

The optional `watch` profile (`docker compose --profile watch up -d`) mounts an isolated `magpie-watch-data` volume so two containers never share one SQLite WAL file across a virtualized filesystem, and cleanly traps `SIGTERM` on container stop.

---

## TLS Reverse Proxy (Mandatory `Host` Rewrite)

> **Important (`HostGuard` DNS-rebinding defense):** When Magpie listens on `127.0.0.1:8080`, `loopback.HostGuard` rejects any request whose `Host` header is not a loopback address (`127.0.0.1`, `localhost`, `[::1]`) with **HTTP 403 Forbidden** — including `/healthz` and `/openapi.json`. Your reverse proxy **must** rewrite the upstream `Host` header to `127.0.0.1:8080`.

### Caddy (`Caddyfile`)

```caddyfile
mcp.example.com {
    reverse_proxy 127.0.0.1:8080 {
        header_up Host 127.0.0.1:8080
        flush_interval -1
    }
}
```

(`flush_interval -1` keeps SSE streams on `/api/v1/runs/{id}/events` and Streamable HTTP MCP unbuffered.)

### nginx

```nginx
server {
    listen 443 ssl http2;
    server_name mcp.example.com;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host 127.0.0.1:8080;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_read_timeout 300s;
    }
}
```

If browser clients call the server from a web origin, pass `--allow-origin https://app.example.com` (repeatable) so `OriginGuard` admits that origin.

---

## Backups, Upgrades & Troubleshooting

- **Online SQLite backups:** always use `sqlite3 "$db" ".backup '...'"` (as in `magpie-backup.service`), never `cp cache.db` while the server is writing WAL pages.
- **Upgrades:** `PRAGMA user_version` is kept additive (`1`). Stop the service (`systemctl stop magpie` or `docker compose pull && docker compose up -d`), replace the binary/image, and start it again; `magpie serve --healthcheck` confirms readiness.
- **403 Forbidden behind Caddy/nginx:** verify `header_up Host 127.0.0.1:8080` / `proxy_set_header Host 127.0.0.1:8080;` is set, and pass `--allow-origin` if a browser `Origin` header is present.
- **401 Unauthorized on `/metrics` or `/api/v1/*`:** ensure the client sends `Authorization: Bearer <token>` matching `--token-file` (whitespace trimmed).
- **`EACCES` reading `/run/secrets/magpie_token` in Docker/Podman:** check `chmod 0700 secrets && chmod 0444 secrets/magpie.token` and on SELinux hosts run `chcon -t container_file_t secrets/magpie.token`.
