# MC Status Bot

A small, always-on monitor for Minecraft **Java** and **Bedrock** servers, with a Discord bot and a read-only web dashboard. One Go process, SQLite as the only storage, no Redis.

- Polls Java (TCP status), optional Java Query (UDP) and Bedrock (RakNet/UDP) independently, every 5 s by default: also with zero players online and while a server is offline.
- Keeps one Discord status message with a card per server: status colour, server icon, address, version, protocol, latency, coloured MOTD and players. It is only edited when the visible content changes (at least 30 s between edits; online/offline changes get priority).
- Sends alert cards for online ↔ offline (with the reason), version changes and an optional player threshold, with debounce, cooldown and bundling.
- Read-only slash commands: `/status`, `/players`, `/version`, `/uptime`, `/history`, `/ping`, `/help`.
- Web dashboard (English and Dutch) and JSON API on `127.0.0.1:8080`.

This is a monitoring tool only: no RCON, console, start/stop, kick/ban or file management.

> **About "real time":** Minecraft has no push status stream. Detection is done by polling and usually takes about *interval + timeout* (≈ 5–8 s by default). A server is only reported offline after `MONITOR_FAILURE_THRESHOLD` (default 2) failed checks in a row, so a single lost UDP packet does not cause an alert.

---

## 1. Installation

Requires Docker Engine with Compose v2.

```bash
cp .env.example .env
chmod 600 .env
# Fill in at least: DISCORD_TOKEN, DISCORD_GUILD_ID, DISCORD_STATUS_CHANNEL_ID,
# and JAVA_HOST and/or BEDROCK_HOST (leave empty to skip that edition)

docker compose up -d --build
docker compose ps          # wait until the status is "healthy"
docker compose logs -f bot
```

The dashboard is then available at <http://127.0.0.1:8080/> on the Docker host.

### Creating the Discord bot

1. Create an application in the Discord Developer Portal and add a bot. Copy the token into `DISCORD_TOKEN`.
2. **Do not enable any privileged intents.** The bot uses no Gateway intents at all.
3. Invite the bot with the scopes `bot` and `applications.commands`, **without Administrator**.
4. In the status channel (and the alert channel, if you use one) give the bot only these permissions:
   - View Channel
   - Send Messages
   - Embed Links (the status message is an embed)
   - Read Message History (to find and edit the existing status message)
   - Attach Files (optional, for the server icon on the card; without it the card is shown without an icon)
5. Enable Developer Mode in Discord and copy the server ID into `DISCORD_GUILD_ID` and the channel ID into `DISCORD_STATUS_CHANNEL_ID`. `DISCORD_ALERT_CHANNEL_ID` is optional; when empty, alerts go to the status channel.

Slash commands are registered only in the configured guild, and only re-registered when their definition changes.

### Minecraft server

- **Java:** the standard status ping (TCP, port 25565) works without extra settings.
- **Java Query (optional):** set `enable-query=true` and `query.port` in `server.properties`. Query uses UDP and **never** decides whether the server is online; it only completes the player list. The status ping returns at most a sample of names, and the bot and dashboard say so.
- **Bedrock:** UDP 19132. Bedrock does not return player names. A UDP timeout can also be caused by a firewall or NAT.
- Minecraft on the same host? Use `host.docker.internal` (already mapped in Compose via `host-gateway`) and make sure the host firewall allows traffic from the Docker bridge network.

---

## 2. Configuration

[`.env.example`](.env.example) contains only the basics: Discord details, server addresses and a few on/off switches. An edition is monitored as soon as its host is set; leave it empty to skip that edition.

All other settings (polling, rate limits, history, dashboard login, reverse proxy) have safe defaults and are documented in [docs/configuration.md](docs/configuration.md). Add a line to your `.env` to change one.

The bot validates every value at startup. On an invalid value it stops immediately; the error names the key, never the value.

### Secrets

- `.env` is listed in `.gitignore` and `.dockerignore`. Only commit `.env.example`.
- On a production server, prefer a Docker secret over `.env` for the token. See [docs/configuration.md](docs/configuration.md#secrets-as-docker-secrets).
- The token is never logged and never stored in SQLite. The logger also masks anything that looks like a token, Authorization header or bcrypt hash.

---

## 3. Web interface

| Route | Content |
|---|---|
| `GET /` | Dashboard: key figures, player activity, occupancy and availability, server cards and server details. |
| `GET /stats` | Statistics per server (24 h / 7 d) and the uptime history. |
| `GET /activity` | Activity and logs: status changes, version changes and monitor errors. |
| `GET /healthz` | Docker health check. Returns only `ok`/`unhealthy`, no details. |
| `GET /api/v1/status` | Current bot and Minecraft status from the cache. |
| `GET /api/v1/stats?range=24h` | `24h` or `7d` only. Reports insufficient data below 10 samples. |
| `GET /api/v1/series?range=24h` | Time buckets for the charts: `1h`, `24h` or `7d`. |
| `GET /api/v1/events?limit=50` | `limit` must be between 1 and 200. Optional `edition=java\|bedrock`. |

The web interface never starts a Minecraft check itself; it only reads the status cache and SQLite. It is read-only: only `GET` and `HEAD` are accepted. Every response gets a strict CSP and `nosniff`, framing is forbidden and API responses are not cached (`no-store`).

The dashboard is in English by default. The NL/EN switch in the top right is remembered in a cookie.

### Access

By default the dashboard is only reachable on the host itself (`127.0.0.1:8080`). From another machine, an SSH tunnel is the simplest option:

```bash
ssh -L 8080:127.0.0.1:8080 user@docker-host
# then open http://127.0.0.1:8080/ locally
```

### Enabling Basic Auth

```bash
# Reads the password from stdin (at least 12 characters) and prints a bcrypt hash
docker compose run --rm -T bot hash-password
```

Then set in `.env`:

```dotenv
WEB_AUTH_ENABLED=true
WEB_AUTH_USERNAME=admin
# Note: in a Compose .env file every $ must be written as $$
WEB_AUTH_PASSWORD_HASH=$$2a$$12$$...
```

You can also pass the hash as a Docker secret (`secrets/web_password_hash`) via `docker-compose.secrets.yml`; no escaping is needed there. Basic Auth sends the password with every request, so use it **only over TLS** or an SSH tunnel. `/healthz` needs no auth, so the Docker health check keeps working.

### Reverse proxy and TLS

Never expose the web interface directly to the internet. Two common setups:

**A. Proxy on the host** (Caddy/nginx running outside Docker). Keep the port binding `127.0.0.1:8080:8080` and proxy to `127.0.0.1:8080`.

Caddy:

```caddyfile
mc-status-bot.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

nginx:

```nginx
server {
    listen 443 ssl;
    server_name mc-status-bot.example.com;
    # ssl_certificate ... ; ssl_certificate_key ... ;
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
    }
}
```

**B. Proxy in another container.** Remove the `ports` block from `docker-compose.yml` and attach the proxy to the same network (`mc-status-bot_bot`, or create a shared external network). The proxy then reaches the bot at `http://mc-status-bot:8080`; only the proxy publishes a port.

To serve under a sub-path such as `https://host/mc-status-bot/`, set `WEB_BASE_PATH=/mc-status-bot/` and proxy that path **without** stripping the prefix.

For a publicly reachable proxy, set `WEB_AUTH_ENABLED=true` or let the proxy authenticate (for example forward-auth or a VPN).

---

## 4. Security

The container runs with:

- a fixed non-root UID/GID `65532`
- a `read_only` root filesystem
- `cap_drop: ALL` and `no-new-privileges`
- no privileged mode, no Docker socket and no host network, PID or IPC
- a small `/tmp` tmpfs with `noexec,nosuid,nodev`
- limits on CPU (0.5), memory (128 MB) and PIDs (64)

The image is a distroless static image without a shell or package manager (about 30 MB), pinned by digest.

**Network egress, honestly:** the Docker bridge network is **not** an egress allowlist; the container can in principle connect anywhere. To restrict it, use the host firewall (for example the `DOCKER-USER` chain in iptables/nftables) and allow only:

- DNS to a trusted resolver
- HTTPS/WSS (TCP 443) to Discord
- TCP to `JAVA_HOST:JAVA_PORT`
- UDP to `JAVA_QUERY_HOST:JAVA_QUERY_PORT` (only when Query is enabled)
- UDP to `BEDROCK_HOST:BEDROCK_PORT`

---

## 5. SQLite: storage and backups

The database lives in the volume `mc-status-bot_data` (`/data/mc-status-bot.sqlite3`). It uses WAL mode, a 5 s busy timeout and a single writer goroutine that batches writes in short transactions. Migrations run automatically at startup.

The volume holds the status message ID, the last known status per edition, samples and events. After a restart the bot edits the same Discord message and does not resend old alerts.

**Backup (consistent, with a short stop):**

```bash
docker compose stop bot
docker run --rm -v mc-status-bot_data:/data:ro -v "$PWD":/backup alpine \
  tar czf /backup/mc-status-bot-$(date +%F).tar.gz -C /data .
docker compose start bot
```

On a clean stop the bot runs a WAL checkpoint. Always copy the whole directory, including any `-wal` and `-shm` files.

**Online backup without stopping** (using the `sqlite3` CLI in a helper container):

```bash
docker run --rm -v mc-status-bot_data:/data -v "$PWD":/backup alpine sh -c \
  "apk add --no-cache sqlite >/dev/null && sqlite3 /data/mc-status-bot.sqlite3 \".backup '/backup/mc-status-bot.sqlite3'\""
```

**Restore:** stop the bot, put the file back into the volume (owner `65532:65532`) and start it again.

---

## 6. Troubleshooting

| Symptom | Cause / fix |
|---|---|
| Container exits immediately with `invalid configuration` | The error names the key that is missing or invalid. |
| Java is `OFFLINE` with reason *timeout* or *refused* | Check host and port, and the host firewall for the Docker bridge network. On Linux you need `host-gateway` (already in Compose). |
| Bedrock is always `OFFLINE` with reason *timeout* | Does UDP 19132 pass the firewall or NAT? Is the port right (`server-port` in Bedrock's `server.properties`)? |
| No player names | Normal for Bedrock. For Java the status ping only returns a sample; enable Query for the full list. |
| Log: `discord permission error` | The bot is missing channel permissions (see §1). It only retries after `DISCORD_FORBIDDEN_RETRY_SECONDS` (1 h); restart the container after fixing the permissions. |
| Status message deleted | The bot verifies the message is really gone and then creates exactly one new message. |
| Slash commands do not appear | Check the `applications.commands` scope and `DISCORD_GUILD_ID`. |
| Status `STALE` | There has been no check for longer than `STALE_AFTER_SECONDS`. Look for stuck checks in the logs. |
| Container is `unhealthy` | The monitor loop has not completed a cycle for too long. A Discord outage alone does **not** make the container unhealthy. See `docker compose logs`. |
| Dashboard not reachable from another PC | By design: it only listens on `127.0.0.1`. Use an SSH tunnel or a reverse proxy (§3). |
| `401` on the dashboard | Check the username and hash, and that every `$` in `.env` is written as `$$`. |

For more detail set `LOG_LEVEL=DEBUG` to see every check with its duration. At INFO a compact summary appears every 5 minutes, next to transitions and errors.

---

## 7. Development and tests

```bash
go vet ./...
go test -count=1 ./...                                       # unit and integration tests, no Discord token needed
docker build --target test -t mc-status-bot-test . && docker run --rm mc-status-bot-test   # with -race (needs CGO)
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

The tests use fake Java and Bedrock servers and a fake Discord target. Among other things they cover:

- continuous polling with 0 players
- exactly one offline and one online alert
- 0 extra Discord calls in a simulated stable hour
- 429 handled with `retry_after`
- no endless retries on 403
- a deleted status message is recreated exactly once
- the message ID survives a restart
- the web pages, API, auth and headers
- a clean shutdown with an intact SQLite database
- no secrets in the logs

### Updates

1. Update dependencies with `go get -u ./... && go mod tidy`, then run the tests and `govulncheck`.
2. Update the base images by changing both the tags **and** the `@sha256` digests in the `Dockerfile`.
3. Rebuild and restart with `docker compose up -d --build`.

## Project layout

```text
cmd/mc-status-bot/       startup and shutdown; subcommands healthcheck, hash-password, version
internal/
  config/                reading and validating .env
  minecraft/
    java/                Java status (TCP) and Query (UDP)
    bedrock/             Bedrock status (RakNet/UDP)
    mctest/              fake servers for tests
  monitor/               pollers, supervisor and health check
  status/                status model and transition detection (online/offline/version)
  discord/
    bot.go               Discord connection and slash-command handling
    commands.go          /status, /players, /version, /uptime, /history, /ping, /help
    publisher.go         the only Discord writer: work loop and sending alerts
    publisher_status.go  creating, reusing and updating the single status message
    publisher_errors.go  reacting to Discord errors (429, 403, 404, 5xx)
    statusmessage.go     the status cards and their fingerprint
    motd.go              MOTD with Minecraft colours as a coloured Discord code block
    message.go           a Discord message: text, cards and server icons
    alerts.go            bundling alerts and rendering them as cards
    backoff.go, format.go
  storage/
    store.go             opening, closing and cleaning up the database
    migrate.go           migrations from migrations/*.sql
    statements.go        write statements
    writer.go            the single writer goroutine
    queries.go, stats.go, series.go   reads, statistics and chart buckets
  web/
    server.go            routes and HTTP server
    api.go, series.go    JSON API (/api/v1/...) and /healthz
    dashboard.go         dashboard, statistics and activity pages
    i18n.go              English UI text with Dutch translations
    middleware.go        security headers, login, read-only
    templates/, static/  HTML, CSS and JavaScript
  security/              password checks and masking secrets in logs
docs/configuration.md    all settings
```
