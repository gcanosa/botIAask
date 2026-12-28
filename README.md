# botIAask

**botIAask** is a feature-rich IRC bot powered by AI, designed for modern channel management and interactive experiences. Built in Go, it combines traditional IRC bot functionalities with advanced AI integration (via LM Studio), a professional web dashboard, and a secure administrative workflow.

## 🚀 Key Features

### 🤖 AI & IRC Interaction
- **AI-Powered Responses**: Ask questions directly to an AI model using `!ask`.
- **RSS & news**: Configurable feeds; optional IRC announcements and per-channel toggles.
- **GitHub Activity Tracking**: Announce pushes, pull requests, releases, issues, and branch/tag creation or deletion from tracked repos to any number of networks/channels, including private repos via an encrypted-at-rest access token. Each announcement tag carries the natural GitHub identifier (`[PUSH abcd123]`, `[PR #42]`, `[RELEASE v1.0]`, `[ISSUE #7]`, `[BRANCH name]`), and links are auto-shortened. Polled by default, or near-instant and in order through GitHub webhooks (see [GitHub Webhooks](#github-webhooks-instant-in-order-announcements)). Manage repos from the web dashboard or via `!gh list/add/del/search` in IRC.
- **LurkQuest**: An idle RPG for IRC channels: stay connected, keep quiet, level up. Switched on per channel, each with its own settings and heroes; in its channel the bot can run the topic, modes and voices. The dashboard has a LurkQuest panel for admins: stats, scoreboard, recent events, editing heroes and the settings of every channel.
- **Rate Limiting**: Intelligent command throttling to prevent spam.
- **Log Rotation**: Automatic multi-day log management for all channels.

### 📊 Web Dashboard
- **Real-time Monitoring**: Track uptime, AI requests, and connection status.
- **Live Log Streaming**: View IRC channel activity directly in the browser via SSE.
- **interactive Stats**: Visualized bot usage and channel metrics with historical views.
- **Link Bookmarks**: Search and manage bookmarked URLs from IRC.
- **Financial Dashboard**: Real-time tracking of Crypto, Euro, and Argentinean Peso rates.

### 📝 Secure Paste System
- **Ephemeral Uploads**: Users can generate temporary links with `!paste` to upload logs or code.
- **File uploads**: `!upload` provides a time-limited form to submit a binary file (size limit configurable in the web dashboard). The IRC bot and web dashboard must use the **same** `uploads` SQLite file (see `uploads.db_path` in config if your working directory differs between processes).
- **Admin Approval**: Pastes and file uploads require manual approval before public links work.
- **Syntax Highlighting**: Beautiful rendering of shared code snippets.
- **Auto-Expiration**: Pastes are automatically removed after a configurable duration.

---

## 🛠 Quick Setup

### Prerequisites
- [Go](https://golang.org/doc/install) 1.22 or higher (see `go.mod` for the exact toolchain the project targets).
- [LM Studio](https://lmstudio.ai/) (for AI capabilities) or any OpenAI-compatible API.

### Installation

1. **Clone the repository:**
   ```bash
   git clone https://github.com/gcanosa/botIAask.git
   cd botIAask
   ```

2. **Configure the bot:**
   Copy `config/config.yaml.template` to `config/config.yaml` and edit `config/config.yaml` to set your IRC server, channel preferences, AI endpoint, and all internal parameters.
   ```yaml
   irc:
     server: "irc.libera.chat"
     nickname: "MyBot"
     channels: ["#mychannel"]
   ai:
     lm_studio_url: "http://localhost:1234/v1"
   ```

3. **Run the bot:**
   ```bash
   # Remember to copy config.yaml.template file from config folder to a file named config.yaml and set up the parameters, otherwise bot will fail to load configuration.

   # Run in foreground for debugging
   go run main.go

   # Or run with the web dashboard enabled in daemon mode
   go run main.go -dashboard
   ```

---

## 💻 Command Line Interface

`botIAask` includes a CLI to manage the bot’s lifecycle, optional RSS maintenance, and quick introspection.

- **`-h` / `-help`**: prints application flags only (name, version, and `flag` defaults). It does not list IRC commands.
- **`-usage`**: prints a full **IRC** command reference, grouped into user commands and admin commands. On a color-capable TTY, user commands and admin commands use different colors; set the environment variable **`NO_COLOR`** (to any value) to force plain text.

| Option | Description |
| :--- | :--- |
| `-dashboard` | Starts the bot in daemon mode and enables the web dashboard. |
| `-daemon` | Runs the bot in the background (daemon mode). |
| `-debug` | Verbose console output from the process (default: `true`). |
| `-mode <start\|stop\|restart>` | Controls the daemon process explicitly. |
| `-news` | Enables the RSS fetcher in the background. |
| `-updatenews [limit]` | Backfills the news database and exits. |
| `-dropnews` | Clears all news data and exits. |
| `-rehash` | Sends `SIGHUP` to the PID in `daemon.pid` so a running daemon reloads `config/config.yaml`. |
| `-usage` | Prints the IRC user/admin command list (see above). |
| `-version` | Prints name and version. |
| `-about` | Shows project details and author. |

In **`config/config.yaml`**, under `rss`, **`announce_to_irc`** defaults to `true`. Set it to `false` to keep fetching and updating the local news database without posting to IRC (avoids flooding the channel after long downtime). You can also run **`-updatenews [limit]`** once to backfill the database before starting the bot.

---

## 💬 IRC Commands

### User Commands
Command **prefix** (default `!`) and the AI trigger name (default `ask`) are set in `config/config.yaml` under `bot.command_prefix` and `bot.command_name`.

| Command | Description |
| :--- | :--- |
| `!ask <query>` | Asks the AI; same behavior as the configured command name. |
| `!bc <expr>` | Evaluates a math expression (e.g. `5+5`). |
| `!news [limit]` | Fetches recent items from the configured RSS database in channels where news is enabled (limit 1–10). |
| `!bookmark` | `ADD <URL> [nickname]` or `FIND <text>` to add or search bookmarks. Alias `!bm`. |
| `!uptime` | Application uptime and current IRC session uptime. |
| `!spec` | Shows the system prompt spec string used for AI replies. |
| `!paste` | Generates a secure, temporary link to upload a text paste. |
| `!upload` | Generates a secure, temporary link to upload a file (max size in web **Uploads** settings). |
| `!download [N]` | Lists your approved uploads with download URLs (newest first; optional last *N*). |
| `!euro` | Euro / forex panel. |
| `!peso` | Argentine peso view. |
| `!crypto` | Crypto market view. |
| `!reminder` | `add <note>`, `del <id>`, or `list` (per-user reminders). Alias `!rem`. |
| `!chanstats [#chan] [days]` | Channel activity from the daily logs: a colored 24-hour busy-hours bar (`00h`–`24h`, bot local time), busiest/quietest hour, peak weekday and top 5 talkers. Defaults to the current channel and 7 days (max 30); only reads plain `logs/*.log`, not archived `.gz`. |
| `!lurk join <class>` / `!lurk [nick]` | LurkQuest: create your hero in a game channel, or show one. Also works by private message. The hero is yours by services login, nick, or host/ident when you come back as `Nick_` or `Nick444`. |
| `!lurk top\|quest\|gear\|badges\|side\|help` | Scoreboard, running quest, gear, personal achievements, light/grey/shadow side, and the rules. `help badges` lists every achievement; `help events` and `help fights` explain blessings, curses, duels, raids, quests and sides; `help <event>` just one. |
| `!help [command]` | Alphabetical list of commands; `!help <command>` (e.g. `!help gh`) shows its usage lines and a short explanation. |

### Admin Commands
*Admins must match a **hostmask** in `config/config.yaml` **and** be in an active **`!admin`** session.* Mode commands (`!op`, `!deop`, `!voice`, `!devoice`) are used **in a channel** where the bot can set modes.

| Command | Description |
| :--- | :--- |
| `!admin` | Starts an admin session. |
| `!admin off` | Ends the admin session. |
| `!join #channel [key]` | Joins a channel; optional channel key is stored in config. |
| `!part [#channel]` | Parts a channel and updates `config/config.yaml` when applicable. |
| `!ignore <nick>` | Ignores a nickname. |
| `!say #channel <message>` | Sends a message to a channel. |
| `!news on` / `!news off` | Enables or disables news for the **current** channel (session only). |
| `!news start` / `!news stop` | Turns global RSS-to-IRC announcements on or off; persists `rss.announce_to_irc` in config. |
| `!stats` | Colorful bot stats: uptime, 24h activity, channels, data counts, services, host CPU/RAM/heap. |
| `!op [nick]` / `!deop [nick]` | Channel operator; in a channel, acts on the invoker or the given nick. |
| `!voice [nick]` / `!devoice [nick]` | Channel voice. |
| `!ticket pending` | Lists pending paste/file tickets. |
| `!ticket approve <ID>` | Approves a ticket (paste or file). |
| `!ticket cancel <ID>` | Cancels a ticket. |
| `!game [#chan] on [setting=value ...]` / `off` | Runs LurkQuest in a channel: `speed`, `penalty`, `events` (percent, 0 = off), `board` (hours between scoreboards), `guest=yes` (leave topic, modes and other commands alone). Off keeps settings and progress. |
| `!game list` / `event <name>` / `del <nick>` / `reset yes` | Lists the games, makes an event happen, deletes a hero, or starts the channel's realm over. |
| `!gh list` | Lists tracked GitHub repos (channels, event filter, token state). |
| `!gh add <owner>/<repo> [net:#chan ...] [--private]` | Tracks a repo. `--private` prompts for a PAT via PM, and only over a connection the server confirms is encrypted. |
| `!gh del <owner>/<repo>` | Stops tracking a repo. |
| `!gh search <owner>/<repo> <query>` | A PR/issue number or commit SHA does a live GitHub lookup; anything else searches recent local activity by text/regex. |
| `!rehash` | Reloads configuration from disk (notifies other admins). |
| `!quit [reason]` | Disconnects; quit message from `irc.quit_message` or default banner. |

---

## 🌐 Web Dashboard Features

The dashboard (default: `http://localhost:3366`) provides several administrative and public features:

- **Admin Control Panel**: Manage pastes, toggle bot features, and manage web user accounts.
- **Live Logs**: Dedicated view for watching channel activity in real-time.
- **Channel Stats** (admin): per-channel history with a busy-hours chart, weekday×hour heatmap, daily trend, top talkers, command usage, `+o/+h/+v/…` mode activity and topic changes; 7d/30d/90d/1y ranges, hover for details. Data is a compact daily rollup (`chan_activity` in `data/stats.db`, ~0.5 KB per channel-day) built from `logs/` and `logs/archive/` on startup (so existing history is backfilled) and refreshed every 10 minutes; kept for `stats.chan_retention_days` (default 365). Mode/topic changes are only counted from when this feature first ran, since older logs don't contain them.
- **Paste Viewer**: Publicly accessible view for approved pastes (`/p/<ID>`).
- **File uploads**: Admin **Uploads** panel, configurable max size; approved files at `/f/<ID>`.
- **Market View**: Live financial data panel for crypto and currency rates.
- **System Stats**: Detailed charts for AI requests and system performance.
- **Bookmarks**: Searchable database of links shared across channels.
- **GitHub Tracker**: Add/edit/remove tracked repos, set per-repo target channels and event-type filters (push/pull_request/release/issues/create/delete), and enter a Personal Access Token for private repos (stored encrypted, never shown again). For private repos, create the token at https://github.com/settings/tokens: a classic PAT needs the `repo` scope, or a fine-grained PAT scoped to the repo needs read-only **Contents** (push/release/branch-tag events), **Pull requests**, and **Issues**. The same repos can also be managed from IRC with `!gh list/add/del/search`. Each repo is either polled (default) or delivered by webhook; the **?** buttons in the panel walk through the webhook setup.

### GitHub Webhooks (instant, in-order announcements)

Polling GitHub's events feed is slow and can deliver events late or out of order (GitHub documents 30 seconds to 6 hours of latency). A **webhook** makes GitHub call the bot as soon as something happens, so the announcement appears within seconds, in order. Use it for repos you have admin rights on; keep polling for the rest.

Requirements: admin rights on the GitHub repo, and a dashboard that GitHub can reach from the internet (port forward or, better, a TLS reverse proxy so the URL is `https://`). The bot must be connected to IRC and the GitHub tracker enabled.

1. **Create the secret.** In the dashboard open **GitHub** → **Settings**, tick **Enabled**, click **Generate** next to *Webhook secret* and **Apply Changes**. One secret is shared by all repos (stored encrypted; empty means webhooks are off).
2. **Add the webhook on GitHub.** Repo → **Settings** → **Webhooks** → **Add webhook**, then fill in:
   - **Payload URL**: `https://<your-dashboard>/api/github/webhook`
   - **Content type**: `application/json`
   - **Secret**: the value from step 1
   - **Events**: *Let me select individual events* → Pushes, Pull requests, Releases, Issues, Branch or tag creation, Branch or tag deletion. Keep *Active* ticked.
3. **Switch the repo to webhook mode.** When adding the repo in **Track a Repo** tick **Webhook delivery**; for a repo already tracked click **Edit** and answer `webhook` at the delivery prompt (`poll` switches it back). Channels and event filters work exactly as with polling.
4. **Test.** GitHub sends a *ping* straight away: **Recent Deliveries** on the webhook should show a green tick. Push a commit and the line shows up in the channel.

The same steps are available inside the dashboard: click the **?** next to *Webhook secret* or *Webhook delivery*.

Troubleshooting (GitHub → webhook → **Recent Deliveries** → pick a delivery → **Response**):

| Response | Meaning |
|----------|---------|
| `202` / `200` | Accepted (`200` is the ping). |
| `204` | Ignored on purpose, e.g. an unannounced event type. A pushed tag is announced through the *branch or tag creation* event. |
| `401` | Wrong secret: the one on GitHub differs from the one saved in the dashboard. |
| `404` | The repo is not tracked, or is not in webhook mode (check the owner/repo spelling). |
| `503` | Tracker disabled, no secret saved, the bot is not connected to IRC, or too many deliveries are queued. Use **Redeliver** later: webhooks are never re-polled. |
| `413` | Payload larger than 1 MiB (a very large push). |
| timeout / connection error | The dashboard is not reachable from the internet. |

Notes: a repo uses polling **or** a webhook, never both (it would be announced twice). Webhook repos show `hook` instead of the status dot and never appear in the public activity feed, since they need no token and may be private. A redelivered event is ignored if it was already announced.

### Web Dashboard Security

- **Initial admin password**: If `web.auth.password` is not set in `config.yaml`, a random 32-character password is generated on first run and printed once to the log — save it immediately.
- **CSRF protection**: All state-changing API endpoints require a valid `X-CSRF-Token` header (or `csrf_token` form field). The token is returned at login.
- **Login rate limiting**: 5 failed attempts per IP per 15 minutes.
- **Session cookies**: HttpOnly, Secure, SameSite=Strict, 24-hour TTL.
- **Reverse proxy**: If running behind a trusted proxy, set `web.trust_forwarded_for: true` in config to enable correct client IP detection. Leave it disabled (default) when exposed directly.

---

## 📄 License

This project is maintained by **Gerardo Canosa** (gera.canosa@gmail.com). 
Check the `LICENSE` file for more details.
