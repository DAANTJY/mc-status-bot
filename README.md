# MC Status Bot

A Discord bot that keeps an eye on your Minecraft **Java** and **Bedrock** servers, with a small web dashboard.

![Web dashboard](docs/images/dashboard.png)

## What it does

- Checks your servers every 5 seconds, also when nobody is online.
- Keeps **one** status message in Discord up to date: online/offline, players, version and ping.
- Posts an alert when a server goes offline, comes back online or changes version.
- Slash commands: `/status`, `/players`, `/version`, `/uptime`, `/history`, `/ping`, `/help`.
- Web dashboard with live status, player activity and history.

It only watches. It cannot start, stop or change your server.

## Quick start

You need Docker with Compose.

```bash
git clone https://github.com/DAANTJY/mc-status-bot.git
cd mc-status-bot
cp .env.example .env
# Open .env and fill in your Discord token, server ID, channel ID and server addresses
docker compose up -d --build
```

The dashboard is now available at <http://127.0.0.1:8080>.

Check that it is running with `docker compose ps` (it should say *healthy*) and `docker compose logs -f bot`.

To update later: `git pull && docker compose up -d --build`. Your history and the Discord status message are kept.

## Discord bot setup

1. Create an application in the [Discord Developer Portal](https://discord.com/developers/applications), add a bot and copy the token into `DISCORD_TOKEN`.
2. Invite the bot with the scopes `bot` and `applications.commands`. Administrator is not needed, and neither are privileged intents.
3. In the status channel, give the bot: **View Channel**, **Send Messages**, **Embed Links**, **Read Message History** and, optionally, **Attach Files** (for the server icon).
4. Turn on Developer Mode in Discord, then right-click to copy the server ID into `DISCORD_GUILD_ID` and the channel ID into `DISCORD_STATUS_CHANNEL_ID`.

## Minecraft server

- **Java:** works out of the box on port 25565.
- **Bedrock:** UDP port 19132. Make sure your firewall lets it through.
- Server on the same machine as Docker? Keep `host.docker.internal` as the host.
- Want the full Java player list? Set `enable-query=true` in `server.properties` and `JAVA_QUERY_ENABLED=true` in `.env`.

## More information

- [docs/configuration.md](docs/configuration.md): every setting.
- [docs/guide.md](docs/guide.md): dashboard login, reverse proxy and HTTPS, security, backups, troubleshooting and development.

## Roadmap

Ideas for future versions. The bot stays read-only: no RCON, start/stop or kick/ban.

- [ ] Monitor more than one Java and Bedrock server
- [ ] Daily or weekly summary in Discord (uptime, peak players, outages)
- [ ] Mention a chosen role when a server goes offline
- [ ] Optional join/leave messages (Java Query, off by default)
- [ ] Alert on high ping that lasts several minutes
- [ ] Player chart in Discord with `/stats`
- [ ] Planned maintenance windows without offline alerts
- [ ] Prometheus `/metrics` endpoint
- [ ] Public status page for players
- [ ] Push notifications via webhooks (ntfy, Pushover)

## License

[MIT](LICENSE)
