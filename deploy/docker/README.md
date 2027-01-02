# Magpie Docker Compose Stack

Runs Magpie as a non-root container (`UID 10001`) with HTTP MCP + REST API + Prometheus `/metrics`, health-checked via stdlib `magpie serve --healthcheck` (no `curl`/`wget` needed in minimal or browser images).

## 1. Create the shared secret token

Both `magpie` (UID `10001`) and `prom/prometheus` (`nobody`, UID `65534`) run non-root and read the same read-only bind-mounted secret at `/run/secrets/magpie_token`. Keep the directory `0700` on the host so other local users cannot traverse it, and the token file `0444` so both non-root container UIDs can read it:

```bash
mkdir -p secrets
chmod 0700 secrets
openssl rand -hex 32 > secrets/magpie.token
chmod 0444 secrets/magpie.token

# On SELinux-enforcing hosts (Fedora / RHEL / Rocky):
# chcon -t container_file_t secrets/magpie.token
```

If you run **only** `magpie` (without the `monitoring` profile), you may tighten the token file to `chown 10001:10001 secrets/magpie.token && chmod 0400 secrets/magpie.token`.

## 2. Start the stack

```bash
# Core server only (MCP + REST API + /metrics):
docker compose up -d --wait

# Core server + Prometheus scraper (http://127.0.0.1:9090):
docker compose --profile monitoring up -d --wait

# Core server + isolated URL watcher:
MAGPIE_WATCH_URL=https://example.com docker compose --profile watch up -d --wait
```

## 3. Verify endpoints

```bash
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/openapi.json | head -c 120
curl -fsS -H "Authorization: Bearer $(cat secrets/magpie.token)" http://127.0.0.1:8080/metrics | grep magpie_pages_total
```

## Browser rendering (`--render browser`)

Set `MAGPIE_TAG=browser` (or `v0.9.2-browser`) in `.env` and uncomment `shm_size: 1gb` and `init: true` under `services.magpie` in `docker-compose.yml`.

## Why `watch` uses its own SQLite volume

SQLite WAL mode relies on shared memory (`-shm`). Sharing one SQLite database across two containers over VirtioFS/9p (Docker Desktop) or network volumes risks `SQLITE_PROTOCOL` or `SQLITE_IOERR_SHMMAP`. The optional `watch` service writes to its own `magpie-watch-data` volume (`watch.db`) and traps `SIGTERM` cleanly.
