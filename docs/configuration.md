# Configuration

The basic settings are in [`.env.example`](../.env.example). Every other setting has a default that suits almost everyone. To change one, add the line to your `.env`.

The bot validates all values at startup. If something is wrong, it stops immediately with an error that names the setting (never its value).

## Discord

| Setting | Default | Description |
|---|---|---|
| `DISCORD_TOKEN` | *(required)* | Bot token. For production prefer `DISCORD_TOKEN_FILE` (Docker secret, see below). |
| `DISCORD_GUILD_ID` | *(required)* | ID of the Discord server. Slash commands are registered only there. |
| `DISCORD_STATUS_CHANNEL_ID` | *(required)* | Channel for the single status message. |
| `DISCORD_ALERT_CHANNEL_ID` | status channel | Channel for alerts. |
| `DISCORD_STATUS_ENABLED` | `true` | Maintain the status message. |
| `DISCORD_ALERTS_ENABLED` | `true` | Send alerts (online/offline, version, player threshold). |
| `PLAYER_ALERT_THRESHOLD` | `0` | Alert when at least this many players are online. `0` = off. |
| `ALERT_ON_STARTUP` | `false` | Send one alert at startup if the status differs from before the restart. |

### Discord traffic and rate limits

Only change these if you know why. Lower values mean more Discord traffic.

| Setting | Default | Description |
|---|---|---|
| `DISCORD_STATUS_MIN_EDIT_INTERVAL_SECONDS` | `30` | Minimum time between two edits of the status message (min. 5). |
| `DISCORD_STATUS_PRIORITY_MIN_INTERVAL_SECONDS` | `5` | Minimum time for online/offline changes (≤ the previous value). |
| `DISCORD_STATUS_LATENCY_REFRESH_SECONDS` | `300` | Small latency changes only become visible after this time. |
| `DISCORD_LATENCY_CHANGE_THRESHOLD_MS` | `50` | A latency jump that becomes visible immediately. |
| `DISCORD_ALERT_COOLDOWN_SECONDS` | `60` | Cooldown per server and alert type, against alert storms. |
| `DISCORD_ALERT_BUNDLE_SECONDS` | `3` | Alerts within this window are bundled. |
| `DISCORD_ALERT_MAX_AGE_SECONDS` | `900` | Unsent alerts older than this are dropped after a restart. |
| `DISCORD_RETRY_MAX_SECONDS` | `300` | Maximum wait after Discord outages. |
| `DISCORD_FORBIDDEN_RETRY_SECONDS` | `3600` | Wait after a permission error (403). |

## Minecraft servers

An edition is monitored as soon as `*_HOST` is set. `JAVA_ENABLED=false` or `BEDROCK_ENABLED=false` turns it off without removing the address.

| Setting | Default | Description |
|---|---|---|
| `JAVA_HOST` | *(empty)* | Host name or IP (no `http://` and no port). |
| `JAVA_PORT` | `25565` | TCP port. |
| `JAVA_DISPLAY_NAME` | `Java Edition` | Name in Discord and on the dashboard. |
| `JAVA_PUBLIC_ADDRESS` | *(empty)* | Address players use (`host` or `host:port`), shown on the Discord cards and the dashboard. Empty = hidden. |
| `JAVA_ENABLED` | on when the host is set | |
| `JAVA_QUERY_ENABLED` | `false` | Full player list via Query (UDP). Requires `enable-query=true` on the server. Never decides whether the server is online. |
| `JAVA_QUERY_HOST` | `JAVA_HOST` | |
| `JAVA_QUERY_PORT` | `JAVA_PORT` | `query.port` from `server.properties`. |
| `JAVA_QUERY_INTERVAL_SECONDS` | `30` | Query has its own, slower pace. |
| `BEDROCK_HOST` | *(empty)* | Host name or IP. |
| `BEDROCK_PORT` | `19132` | UDP port. |
| `BEDROCK_DISPLAY_NAME` | `Bedrock Edition` | |
| `BEDROCK_PUBLIC_ADDRESS` | *(empty)* | See `JAVA_PUBLIC_ADDRESS`. |
| `BEDROCK_ENABLED` | on when the host is set | |

## Checks (polling)

The bot checks continuously, also when nobody is online and when the server is offline.

| Setting | Default | Description |
|---|---|---|
| `MONITOR_INTERVAL_SECONDS` | `5` | Time between checks. |
| `MONITOR_MIN_INTERVAL_SECONDS` | `3` | Lower bound for the interval. |
| `MONITOR_TIMEOUT_SECONDS` | `3` | Timeout per check (≤ interval). |
| `MONITOR_FAILURE_THRESHOLD` | `2` | Failed checks in a row before a server counts as offline. |
| `MONITOR_JITTER_PERCENT` | `10` | Small random shortening of the interval. |
| `MONITOR_MAX_BACKOFF_SECONDS` | `15` | Maximum delay after repeated timeouts. |
| `MAX_CONCURRENT_CHECKS` | `2` | Maximum number of concurrent checks. |
| `STALE_AFTER_SECONDS` | `20` | Older checks are shown as "stale" (> interval + timeout). |
| `VERSION_DEBOUNCE_CHECKS` | `2` | A new version must be seen this many times before an alert is sent. |

## History and privacy

| Setting | Default | Description |
|---|---|---|
| `HISTORY_RETENTION_DAYS` | `30` | Samples and events older than this are deleted. |
| `STORE_PLAYER_NAMES` | `false` | Keep player names in the history. |
| `PLAYER_NAMES_LIMIT` | `20` | Maximum number of player names shown. |
| `DATABASE_PATH` | `/data/mc-status-bot.sqlite3` | Already set in Docker. |

## Web dashboard

| Setting | Default | Description |
|---|---|---|
| `WEB_ENABLED` | `true` | Dashboard on/off. The bot also works without it. |
| `WEB_BASE_PATH` | `/` | For example `/mc-status-bot/` behind a reverse proxy. |
| `WEB_SHOW_ADDRESSES` | `false` | Show server addresses on the dashboard. |
| `WEB_AUTH_ENABLED` | `false` | Log in with a username and password. |
| `WEB_AUTH_USERNAME` | | |
| `WEB_AUTH_PASSWORD_HASH` | | bcrypt hash, see below. |
| `WEB_LISTEN_ADDRESS` | `127.0.0.1:8080` | Already set in Docker. The dashboard is only reachable on `127.0.0.1:8080` of the host. |

### Dashboard login

```bash
docker compose run --rm -T bot hash-password   # type the password (min. 12 characters), Enter
```

Put the output in `.env` and write every `$` as `$$`:

```dotenv
WEB_AUTH_ENABLED=true
WEB_AUTH_USERNAME=admin
WEB_AUTH_PASSWORD_HASH=$$2a$$12$$...
```

## Other

| Setting | Default | Description |
|---|---|---|
| `LOG_LEVEL` | `INFO` | `DEBUG`, `INFO`, `WARNING` or `ERROR`. |
| `HEALTH_MAX_CYCLE_AGE_SECONDS` | automatic | How old the last check may be before the container becomes "unhealthy". |

## Secrets as Docker secrets

On a production server, keep the token out of `.env`:

```bash
mkdir -p secrets && chmod 700 secrets
printf '%s' 'YOUR_TOKEN' > secrets/discord_token
touch secrets/web_password_hash     # leave empty, or the output of hash-password
chmod 600 secrets/*
docker compose -f docker-compose.yml -f docker-compose.secrets.yml up -d
```

The bot then reads `DISCORD_TOKEN_FILE`. `WEB_AUTH_PASSWORD_HASH_FILE` works the same way, and needs no `$$` escaping.
