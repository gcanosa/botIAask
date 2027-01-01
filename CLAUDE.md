# botIAask — Developer Guide

## Project Overview

botIAask is a feature-rich IRC bot written in Go. It connects to IRC via `ergochat/irc-go`, answers questions via an OpenAI-compatible LLM endpoint (LM Studio by default), and exposes an optional web dashboard on port 3366.

**Binary:** `go build .` produces `./botIAask`  
**Go version:** `go.mod` is the minimum (Go 1.26); production uses the version pinned in the `Dockerfile` (1.27.5). Keep that one on the latest patch: 1.26.2 shipped 32 known standard library vulnerabilities. Check with `GOTOOLCHAIN=go<version> govulncheck ./...`  
**Run:** `go run main.go` (foreground) or `go run main.go -dashboard` (daemon + web UI)

---

## Package Map

| Package | Purpose |
|---------|---------|
| `main` (root) | Entry point, daemon lifecycle, signal handling |
| `ai/` | OpenAI-compatible HTTP client wrapping `go-openai` |
| `irc/` | IRC connection, command dispatch, all bot commands |
| `config/` | YAML config load/save, struct definitions |
| `web/` | HTTP server and dashboard handlers, split by topic (`server.go` core/routes, `auth_handlers.go`, `irc_admin.go`, `uploads_api.go`, `settings_api.go`, `finance_api.go`, `logs_api.go`, `stats_api.go`, `news_api.go`, `changelog_api.go`, `weather_api.go`, `games_api.go`, …), auth DB, CSRF |
| `uploads/` | Paste and file upload DB + disk storage |
| `rss/` | RSS feed fetching, deduplication, IRC announcements |
| `github/` | GitHub repo activity tracking (commits via branch heads, PRs/releases/issues via the Events API, or webhooks), PAT encryption, IRC announcements |
| `reddit/` | Followed subreddits → IRC: public `/r/<sub>/new/.rss` (gofeed, no key), dedup by post id, announce oldest first |
| `crypto/` | CoinGecko price fetching, market history DB |
| `stats/` | Activity tracking, SQLite persistence |
| `bookmarks/` | URL bookmark DB |
| `shortlinks/` | Private URL shortener store (code ↔ URL, `data/shortlinks.db`) |
| `logger/` | Channel event logging, log rotation, `ChannelActivity` (log parsing for `!chanstats`) |
| `lurkquest/` | LurkQuest, the idle RPG: pure game engine (no IRC), texts, `data/games.db` store |
| `flight/` | OpenSky/AirLabs flight tracking |
| `weather/` | Open-Meteo weather data (5s per attempt, one retry on network errors, resolved cities cached in memory 30 days; raw errors go to the log only) |
| `omdb/` | OMDB movie database lookups |
| `progtodo/` | Programmer TODO list DB |
| `db/` | Shared SQLite connection pooling and PRAGMA helpers |
| `meta/` | Version, name, author constants |
| `internal/guard/` | `guard.Go` / `guard.Wrap`: run goroutines and timer callbacks with panic recovery |
| `internal/securefs/` | `MkdirPrivate`: 0700 dirs for `data/`, backups and `logs/` |
| `internal/ttlcache/`, `internal/httpx/`, `internal/ircfold/` | size-bounded TTL cache; capped JSON/XML decoding of third-party responses; IRC nick case folding |
| `internal/ircusage/` | Command usage tables; source for `-usage`, `!help` and `!help <cmd>` (alphabetical, `Names`/`Lookup`) |
| `internal/sysinfo/` | System info (gopsutil wrapper) |

---

## Configuration

All configuration lives in `config/config.yaml` (active) and `config/config.yaml.template` (reference). The config is YAML-only — no `.env` file. Some API keys fall back to environment variables (see `config/config.go`).

**Secrets at rest**: `config/secrets.go` AES-256-GCM-encrypts every secret in `config.yaml` (IRC services/SASL password, channel keys, `web.auth.password`, `flight.api_key`, `omdb.api_key`, `github.token`, `github_tracker.webhook_secret`) as `enc:<base64>`, using `data/github_secret.key` (same key as GitHub PATs). `LoadConfig` decrypts into memory; `SaveConfig` encrypts a copy. Plaintext values are accepted and auto-migrated (file rewritten encrypted) on next load. To change a secret by hand, write it in plaintext and restart. New secret field → add it to `mapSecrets`. Lose the key = re-enter secrets. The key file is only auto-created when it does not exist; an unreadable or wrong-length file is a startup error (never silently regenerated). `-debug` defaults to off (debug logs raw IRC lines incl. credentials). Also encrypted: `services.nickserv_password` and `services.client_cert` (PEM cert+key).

`github.token` is also used by `!latest` for any `owner/repo` an IRC user types: give it **no private-repo access** (no scope or `public_repo`); a classic `repo`-scope token is logged as a warning. `bot.rate_limiting`: `burst` commands per sender per `window` seconds, per network (`limit` is unused). The shipped template has no default dashboard password: with `web.auth.password` empty a random one is generated and logged once. `bot.private_files: true` makes new `data/`, `data/backups/`, `logs/` dirs 0700 and log files 0600 (`internal/securefs`); it is **off by default on purpose**: the production Quadlet unit (`deploy/botiaask.container`) runs rootless with `User=%U` and no `keep-id`, so the host operator reads the bind-mounted logs/backups through the "other" permission bits. Turn it on for bare-metal multi-user hosts (or together with `UserNS=keep-id`).

**IRC network auth** (per network, dashboard-only — no IRC commands, by design): SASL PLAIN or EXTERNAL (`services.mechanism`, needs `use_ssl` + client cert); NickServ `IDENTIFY` on connect when SASL is off and a NickServ password is stored; dashboard "Network authentication" panel does NickServ register/identify (`web/irc_auth.go`, `irc/nickserv.go`) and generates/uploads/removes the client cert (only its SHA-256 fingerprint is ever returned). With `bot.debug: true`, irc-go logs raw sent lines, including IDENTIFY/REGISTER passwords — keep debug off in production.

**Channel access** (`irc.networks[].access`, `config/irc_access.go`): `{channel, mask, level: op|voice|kick, reason}`, masks are `nick!user@host` globs (`config.MaskMatch`, `NormalizeMask`, `ValidateAccess`). Applied on JOIN (`irc/access_cmd.go` `applyAccess`, in `guard.Go`): kick (+b mask, KICK; never an admin) beats op beats voice. Edited by `!akick`/`!aop`/`!avoice add|del|list` (admin session, one `handleAccessCommand` keyed by `accessCmds`; `add <nick>` WHOISes: kick bans `*!*@host`, op/voice store `*!user@host`), `!kick`, and the dashboard "Channel access" card (`/api/irc/access`, `handleIRCAccess`); MODE/KICK lines go through the pacer (`chanop`).

**YouTube link previews** (`irc/youtube.go`): per network `irc.networks[].youtube_preview: ['#chan' | '*']` (off when empty), toggled by admin `!youtube on|off [#chan|*]` or the dashboard "YouTube link previews" card (`/api/irc/youtube` GET/PUT whole list, `handleIRCYouTube`, `config.NormalizeYouTubePreview`). Scrapes `ytInitialPlayerResponse` from the watch page (no API key; `SOCS=CAI` cookie skips the EU consent page); silent on failure, per-sender limiter key `youtube`, shares `cmdSem`, 2-min per-channel dedupe.

**Flood guard** (`irc/guard_cmd.go`): per network `irc.networks[].guard: [{channel, joins 1-50, moderate, interval 5-600s (0 = 30)}]` (`config.NormalizeGuard`), edited by admin `!guard [#chan] on [joins]|off` (always `moderate: true`, also voices the caller) or the dashboard "Channel flood guard" card (`/api/irc/guard` GET/PUT whole list, `handleIRCGuard`). `syncGuards` reconciles the running loops with config on rehash (`ApplyLiveConfig`) and on 366 for a (re)joined channel: `+m` if moderate, `+l members+joins` re-set every `interval` (`!guard on` keeps an existing interval); removing an entry sends `-l`/`-ml`. How +l moves is `irc.networks[].guard_settings` (`grace_seconds` 180, `min_limit` 30 (per channel `guard[].min_limit`), `lower_delay_seconds` 300, `threshold` 2; 0 = default, negative = off), decided by the pure `guardRun.next` (tested on a virtual clock in `TestGuardRestartNeverLocksOut`): a forced sync (366 after a (re)join) sends `-l` and sets no +l during the grace period, so an ircd restart's reconnect wave never gets 471; raises at once (+threshold headroom), lowers only after the delay in steps > threshold; every change is logged old -> new with the reason.

**LurkQuest** (`lurkquest/`, `irc/lurk_cmd.go`): idle RPG per channel, `irc.networks[].games: [{channel, paused, guest, speed, penalty, events (percent), board_hours}]` (`config.NormalizeGames`; 0 = default, negative = off; `ChannelGame.Resolved`), edited by admin `!game` and the dashboard LurkQuest panel (`web/games_api.go`: `/api/games` GET all networks / PUT one network's whole list; `/api/games/realm` GET = stats, scoreboard and last 50 channel lines, POST `action: event|edit|del|reset`; engine side in `lurkquest/admin.go`, through `Bot.GameState`/`Bot.EditGame`, which also work on a paused or offline game); a running game's channel is added to the channel list (`EnsureAutoJoin`). Names, texts and items are our own on purpose: don't copy those of other idle games. `Game` methods are in-memory and lock-only, so the IRC callbacks (`lurkJoined`, `lurkLeft`, `lurkSaid`, ...) call them on the read loop; `runLurk` (one goroutine per channel, 5s tick) is the only sender. `syncGames` reconciles runs with config on connect, rehash and 366. Games live on `Bot.games` (keyed network+channel), not on `ircNetwork`, so reconnects and pauses keep them; `stopGames` detaches an old connection before a new one takes over. Outages: a disconnect freezes the game (`gamesOffline`: heroes offline, no fines, clock and quest stand still), the 366 after the rejoin resumes it (`Present`). Back without ops the channel is still `+m`: a 404 marks the run `muted`, logged-in admins are told, and the first MODE change repeats the DAWN line. `Player.TTL`, fines and quests are **game** seconds (real x speed): only `Tick` and `dur` convert. Saved every 30s if changed and on exit (`SaveGames`); an unreadable save stops that game instead of overwriting it. Who owns a hero is decided in `lurkquest/who.go` (`evidence`, `settle`): services login + nick > login > nick > a lookalike (same nick without digits/punctuation from the same host, or the same ident within 24h; a longer/shorter nick with the same host **and** ident; the nick last played under, 24h). Stronger evidence takes a hero back from weaker, another login never gets it, and when an old connection finally leaves, an idle lookalike in the channel inherits the hero (`heir`). `Player.Account` is bound by the first login that plays the hero under its own nick (editable in the dashboard); one login can't start a second hero, a lookalike can by repeating `!lurk join`. The server's side of it: caps `extended-join`, `account-notify`, `chghost`, plus one `WHO` (WHOX when offered) after the 366 (`askWho`), repeated every `lurkUpkeep` only where the caps are missing. Achievements ("badges") are the `feats` table in `lurkquest/feats.go`: `done` is checked after every tick, `nil` ones are `grant`ed where they happen; ids are saved, so never rename or reuse one. Unless `guest`, the bot owns the channel (`keepLurkChannel`): `+mnt`, `+v` for players, topic put back at most every 10 min (it shows the top 3; only a new leader updates it at once, at most once a minute), only `!lurk`/`!help`/`!admin` answered to non-admins; after a 482 it waits for `+o`. Lock order: `lurksMu` before `lurkRun.mu`.

**Reddit** (`reddit/`, `config/reddit.go`): `reddit: {enabled, interval_minutes (30, min 2), subreddits: [{name, channels: ['net:#chan'], nsfw}]}`. Polls all subs in ONE combined request (`/r/a+b+c/new/.rss?limit=100`, UA `botIAask/<version>`; one request per sub got rate-limited from the 2nd one), posts routed by the `/r/<sub>/comments/` part of their link; a 403/429 or Reddit's HTML bot check marks every sub's status and is retried next cycle; posts announced oldest first across subs, max 10 per cycle, link `https://redd.it/<id>`; a newly followed sub announces only its newest 3. NSFW: checked once on add via `about.json` (`irc.AllowRedditSub`, a blocked check allows); the feed has no per-post NSFW flag. Edited by admin `!reddit list|add|del` (`irc/reddit_admin.go`) and the admin dashboard Reddit panel (`/api/reddit` GET/POST settings, `/api/reddit/toggle`, `/api/reddit/subs` POST/PATCH/DELETE, `web/reddit_api.go`); every edit rehashes. The fetcher lives on the bot (`Bot.RedditFetcher()`), so the web server reaches it through `s.bot`.

**`!titles`** (`irc/titles_cmd.go`): top 5 world headlines on demand, no config. Its feeds (Google News World US edition, then BBC World) are **not** in `rss.feed_urls` on purpose: everything there is announced and stored. One list for all channels and networks (`titlesBoard`), fetched again only when somebody asks and it is over 30 minutes old (2 minutes' pause after a failure, the old list stays). Printed at most every 5 minutes per channel; an earlier repeat gets a NOTICE. Google's order is the ranking; `pickTitles` skips a headline that shares a word stem with one already picked, so a new generic news word that causes wrong skips goes into `titleCommon`. Links (`irc/titles_links.go`) are made once per list, in parallel, for at most `titlesLinkWait`: Google's feed links open a cookie-consent page in the EU, so `googleArticle` asks Google for the real address first (undocumented `batchexecute` call, may break: then the Google link is shortened instead); a link that stays long because every shortener failed is left out.

**Config reload** at runtime: send `SIGHUP` to the process, call `!rehash` in IRC, or use the `/api/rehash` web endpoint.

---

## Databases

All SQLite databases are created at first run in `data/`. Each subsystem owns its own file:

| File | Owner |
|------|-------|
| `rss_seen.db` | `rss` package (`last_seen` keeps rows still in a live feed from being pruned/re-announced; new feeds announce only their newest 3 items, max 10 announcements per cycle) |
| `stats.db` | `stats` package (`bot_stats` snapshots + `chan_activity` per-channel daily rollups for web Channel Stats, built from `logs/` by `stats.RunChanRollup`; `logger.ParseDayLog` is the parser) |
| `bookmarks.db` | `bookmarks` package (also reminders, tells, `seen`, `weather_prefs` = per-nick `!weather -set` city/unit, also used by `!forecast`) |
| `shortlinks.db` | `shortlinks` package (private shortener; losing it breaks every `/r/<code>` link already announced) |
| `uploads.db` | `uploads` package |
| `games.db` | `lurkquest` package (one JSON state per network+channel) |
| `crypto.db` | `crypto` package |
| `prog_todos.db` | `progtodo` package |
| `web_auth.db` | `web` package (auth, sessions, CSRF tokens) |
| `github_seen.db` | `github` package (event/commit dedup, per-repo ETag cache, `branch_heads` last announced head per branch) |
| `reddit_seen.db` | `reddit` package (post ids; `last_seen` refreshed while a post is still in `/new`, pruned after 14 days unseen) |

The `db/` package provides shared `OpenDB()` with connection pooling and WAL-mode pragmas.

Notable columns: `reminders.owner_fold` (indexed, case-folded owner), `uploads.expires_at` (unix; the public paste list pages in SQL on it). `!seen` never stores or repeats private-message text, and repeats channel text only in the channel it was said in. `seen` also keeps login, ident and host (`account`, `user`, `host`; from the message source and `account-tag`) only to spot the same person under another nick (`seenAlias`, `lurkquest.SamePerson`): never print them. `!tell` and reminders stay nick-only on purpose, a wrong guess would hand over private text. The daemon holds an `flock` on the PID file (`WritePIDFile`); `PIDFileInUse` is the liveness check (a recorded pid alone can be reused by another process).

Schema migrations use `ALTER TABLE ADD COLUMN` with "duplicate column" error tolerance — errors are logged but don't abort startup.

`data/github_secret.key` (not a DB) is a random AES-256 key auto-generated on first run, encrypting GitHub PATs stored in `config.yaml` (`github_tracker.repos[].token_encrypted`). Back it up alongside `data/` — losing it makes stored tokens unrecoverable (re-enter them via the dashboard; public repos are unaffected).

### GitHub Tracker: token scope for private repos

The polling loop (`github/fetcher.go` `pollRepo`) makes two conditional (ETag, a 304 is free) calls per repo: `GET /repos/{owner}/{repo}/branches?per_page=100` (`pollBranches`) for **commits**, and `GET .../events` for `PullRequestEvent`, `ReleaseEvent`, `IssuesEvent` (opened/closed only), `CreateEvent`, `DeleteEvent` (`github/events.go`). **Why not PushEvent from the Events API**: it lags by minutes to hours (a push surfaced 5h after the release that followed it), carries no commit list, and only the newest push survived collapsing. Instead each moved branch (head differs from `branch_heads` in `github_seen.db`) costs one `GET .../commits?sha=<head>&per_page=20`, the walk stops at the previous head, and **one line per commit** is announced oldest first (title = first line clipped to 150 runes, link = the commit URL). The first poll of a repo (no stored ETag) and a branch seen for the first time are only recorded, never printed; the branch-list ETag is stored only after every moved branch was handled (a failed fetch retries). Commits are deduped by SHA in `seen_events` (so merging a branch does not repeat its commits); everything new is recorded but at most `maxLines` (5) are printed per repo per cycle, newest, with one `+N earlier updates not shown` line first; all lines of a cycle are sorted by time (`announce`). `event_types` without `push` skips the branch calls. Announcement tags show the natural GitHub identifier per kind (`[PUSH]` one line per commit with the short SHA colored in the body, `[PR #N]`, `[RELEASE <tag>]`, `[ISSUE #N]`, `[BRANCH <name>]`/`[TAG <name>]`), and links are shortened via the same `rss.ShortenURLWithService` helper RSS uses (`config.RSS.url_shortener`) before being broadcast. For a **public** repo no token is needed (or use a `public_repo`-scope classic PAT just for the higher rate limit). For a **private** repo, create the token at https://github.com/settings/tokens and enter it via the dashboard or `!gh add ... --private` (never hand-edit `token_encrypted`):

- **Classic PAT**: `repo` scope (full control of private repositories — GitHub has no finer-grained classic scope that covers push+PR+release+issues events).
- **Fine-grained PAT**: select the specific repo(s) and grant, read-only:
  - **Contents** — covers push/commit events, releases, and branch/tag create/delete
  - **Pull requests** — covers PR events
  - **Issues** — covers `IssuesEvent` and the `!gh search` issue-number lookup fallback
  - **Metadata** is mandatory and auto-included; nothing else is required.

### GitHub Tracker: webhook delivery (per repo)

The Events API is polled and is "not built for real-time use" (GitHub: 30s-6h latency; plus `interval_minutes`), and a late event can surface after newer ones. A repo with `webhook: true` (dashboard "Webhook delivery" checkbox / PATCH `webhook`) is **skipped by the poll loop** and fed by `POST /api/github/webhook` (`web/github_tracker.go` `handleGitHubWebhook`, no session/CSRF; `github/webhook.go` `HandleWebhook`). Auth is the HMAC-SHA256 `X-Hub-Signature-256` over the raw body with `github_tracker.webhook_secret` (one secret for all repos, encrypted at rest, empty = webhooks off; the dashboard "Generate" button makes one; setting `webhook: true` without a secret is a 400). GitHub side: repo Settings → Webhooks, URL `<dashboard>/api/github/webhook`, `application/json`, the secret, events push/pull requests/releases/issues/branch-or-tag creation/deletion. Needs repo admin rights and an internet-reachable dashboard; a body over the 1 MiB `secure()` cap is refused (413).

Deliveries reuse `eventAnnouncements` + `announce` (dedup via `X-GitHub-Delivery` for events and by commit SHA for push lines, same event-type filter, same formatting): the webhook type maps to the Events API type, and a `push` delivery becomes one line per commit it carries (`webhookPush`, GitHub lists up to 20). One worker goroutine announces in arrival order (queue of 64, a full queue or IRC being down answers 503 so GitHub can redeliver; there is no re-poll for a missed webhook). Tag pushes and branch deletes are ignored on `push` since `create`/`delete` announce them. Webhook repos are **never** in the public feed (no token needed, so they may be private). A repo must use polling or webhook, not both (the event IDs differ, so both would announce twice).

`GET /api/github/public` (no auth, `handleGitHubPublic`) is the regular-visitor view of the GitHub panel: only token-less repos (no channels/errors) and their last 40 announced events from `seen_events`, IRC codes and the `[TAG] (repo)` lead stripped. A repo with a token never appears there.

`event_types` per repo now accepts `push`, `pull_request`, `release`, `issues`, `create`, `delete` (empty means all of them).

`!gh search <owner>/<repo> <query>` makes **separate, on-demand** calls outside the polling loop: a numeric query tries `GET .../pulls/{number}` then falls back to `GET .../issues/{number}`; a 7–40 char hex string calls `GET .../commits/{sha}`; anything else searches the `seen_events` history locally (regex/text match over already-announced events, no live API call). These on-demand calls don't share `Fetch()`'s rate-limit backoff — a burst of searches has no protection of its own (known limitation).

### GitHub Tracker: IRC admin commands

`!gh list` / `!gh add <owner>/<repo> [network:#chan ...] [--private]` / `!gh del <owner>/<repo>` / `!gh search <owner>/<repo> <query>` (admin + `!admin` session required, see `irc/github_admin.go`). Adding a repo without `--private` mirrors the dashboard's add flow (validate, save, rehash, best-effort channel join) with no token. `--private` is the **only** way to attach a token from IRC, and it's deliberately narrow:

- Refused outright if invoked in a channel — a PAT must never be typed where it can be logged by every client/bouncer in the room.
- In a PM, the bot first `WHOIS`es the admin and waits (5s) for numeric `671` (`RPL_WHOISSECURE`) before offering the flow. Not every ircd sends this numeral even over a real TLS connection — the check is intentionally fail-closed (no `671` = treated as unverifiable = refused, pointing the admin at the web dashboard instead), so `!gh add --private` may always refuse on less mainstream networks even when the connection actually is encrypted.
- If secure, the bot asks the admin to reply with the PAT in that same PM within 120s; the reply is intercepted before normal PRIVMSG logging/`!seen`/`!tell` processing so the plaintext token never touches `logs/`.
- Editing an existing repo's token is still dashboard-only; IRC only adds/removes whole repo entries.

---

## Web Dashboard Auth

- Session cookies: `admin_session` (HttpOnly, Secure, SameSite=Strict, 24h TTL)
- CSRF: every mutating request (POST/PUT/PATCH/DELETE) must include `X-CSRF-Token` header or `csrf_token` form field. The CSRF token is returned at login.
- `requireAdmin(w, r)` (wraps `requireAdminCSRF(r)` and writes the 401) — first line of every admin handler; GET handlers that return staff-only data use `staffAdminFromRequest(r)`. A session with a pending forced password change never passes either.
- `mutateConfig(w, fn)` (`web/config_edit.go`) — the only way a handler edits the config: under the lock it loads `config.yaml`, applies `fn`, saves, and only then swaps `s.cfg`, so a rejected or unsaved edit never reaches memory. It starts from the **file** because `!join`/`!part`/`!news start|stop` save it without telling the dashboard. The caller must rehash. Settings applied **without** a rehash (weather, log retention, LLM, RSS, uploads, GitHub settings, RSS announce) use `mutateLive`, which also gives the bot the edit (`Bot.UpdateConfig`): IRC commands save the bot's copy and would otherwise write the old value back. Query values are already decoded by `r.URL.Query()`: decoding again turned `#c++` into `#c`. Use `config.IRCNetworkIndex` / `adminList` instead of hand-written loops.
- Passwords: 12–72 bytes (`ValidatePassword`); changing your own needs `current_password` unless it is the forced first change; you cannot delete yourself or the last user.
- Public SSE streams (`/api/logs/stream`, `/api/stats/stream`) are capped per IP/total (`connLimiter`); `/api/logs/catalog` is cached 30s; log history/stream read only the file tail; `/api/stats/history` is bucketed to ≤600 points.
- `csrfValid(r, sessionToken)` — use this when session is already validated separately. `staffAdminFromRequest(r)` already enforces CSRF on mutating methods.
- `web/middleware.go` `secure()` wraps the mux: `nosniff`/`X-Frame-Options`/`Referrer-Policy` headers and a 1 MiB body cap (all routes except `/upload`). No CSP yet (dashboard uses inline `onclick`).
- In `web/templates/app.js`, never interpolate IRC/feed/user text into `innerHTML` raw: use `financeEscapeHtml()`, `safeHref()` for `href`, and `jsq()` inside single-quoted inline-handler strings.
- **Dashboard cards with editable inputs must survive the 5s status poll.** `fetchStatus` re-runs `fetchIRCNetworks` (and `fetchAISettings`, …) every 5s while `#admin` is open, and `ircNetworksRender` re-fetches every IRC card, so any `innerHTML = ...` render of a card that holds `<input>`/`<select>` silently resets what the admin is typing back to the server/default value ("my change reverts immediately"). Rules for a new/edited card: (1) put `data-keep-edits` on the container that is re-rendered and render it through `setHTMLKeepEdits(el, html, force)` (skips a poll render once the admin typed in it; the flag clears on a forced render); (2) save and network-switch paths pass `force=true`, poll paths pass nothing; (3) only update DOM-tied state (`window._xRows` index lists) when `setHTMLKeepEdits` returned true, or indices stop matching the DOM; (4) for a `<select>`/URL field instead keep the pick in a JS variable (`aiPicked`, `aiLoadedURL`). Seen twice: LLM card (`68de008`) and flood guard card (interval / Min +l).
- **Dashboard look**: no inline styles; build cards from the shared classes in `style.css` (`.card-head`, `.card-desc`, `.card-more` for long help, `.form-row`, `.field`, `.input`, `.check`, `.data-table`, `.pager`, `.empty`, `.status-line`) and colours from the theme variables (light/dark/mono). Nav items are plain `#hash` links: `showPanel` runs from `hashchange` and loads that panel, so no `onclick`. Admin-only panels go under `#admin-nav`; `fetchStatus` leaves them on logout and redraws the open panel when the sign-in state changes.
- **Assets**: `index.html`, `app.js` and `style.css` are embedded, gzipped once at start and served with an ETag. `index.html` is served as is (no template actions, enforced by a test). Chart.js is pinned with an SRI hash: a version bump needs a new hash. A chart keeps the colours it was built with, so theme changes rebuild it (`applyTheme`).
- Shared upstream fetches (weather) must not use the visitor's request context directly (`context.WithoutCancel`): a page reload cancelled the fetch and the failure was cached for everyone.
- `/api/logs/*` accept only `#`/`&` channels and configured networks (non-`#` names map to the private-message log).
- Initial admin password: if `web.auth.password` is empty in config, a random 32-char hex password is generated and printed once to the log.

---

## URL Shorteners

`rss.ShortenURLWithService` (used by RSS, GitHub tracker, IRC) tries the preferred service, then the chain `self`, is.gd, tinyurl, v.gd, clck.ru, da.gd. `self` is the private shortener: links are `<web.base_url>/r/<code>` (public, no-auth `handleShortRedirect` in `web/shortlinks.go`, 302), enabled/HTTPS-forced via `short_links:` in config or the dashboard RSS settings. It only works while the dashboard is running and reachable from the internet; `https: true` only rewrites the scheme of `web.base_url` (the app itself serves plain HTTP, so use it only behind a TLS proxy). Only http(s) URLs are accepted; existing links keep resolving even if the feature is switched off. Links expire after `short_links.expire_days` (default 90, -1 = never) without being created/opened (`last_used`, updated at most daily); a daily goroutine in `web/shortlinks.go` purges them.

---

## AI Client

`ai/client.go` wraps the OpenAI SDK with a 90-second HTTP timeout (`lmStudioTimeout`). The bot passes an IRC-specific system prompt that enforces terse, plain-text responses. Replies go through `stripThink` (everything up to the last `</think>` is dropped; an unclosed `<think>` is an error), so reasoning models work with no per-model setting. The dashboard LLM card is a `<select>` filled once (or on "Refresh model list") from `GET /api/ai/models[?url=]` (admin; `ai.ListModels`, embedding models filtered), ✓ = active model; the admin panel's status poll re-runs `fetchAISettings`, so the admin's unsaved pick (`aiPicked`) and an edited URL are kept across it. A model not in `/models` can still be set in `config.yaml` + rehash.

---

## Adding a New IRC Command

0. Output goes through `sendPrivmsg`/`sendNotice` only: they are paced (`irc/pacer.go`, ircevent has no flood control) and a refused line is logged (MODE/KICK: `chanop`; never call `b.conn.Send/Privmsg` directly), so **never `time.Sleep` in a handler** (it pins one of the 4 command slots) and cap lists at `maxListLines`. Rate-limit anything expensive with `b.rateLimited(target, sender)`. Anything slow or multi-line triggered from an IRC event callback (join, privmsg) must run in `guard.Go`, not on the read loop. Tests use `newCaptureNetwork` (captures output, no network).
1. Add a handler method on `*Bot` in `irc/bot.go` (or a new file in `irc/`).
2. Register it in the command dispatch map in `bot.go`.
3. Add usage text in `internal/ircusage/print.go` (rows are sorted automatically; `!help` and `!help <cmd>` read them — add an optional intro in `about` in `lookup.go` for commands needing explanation). A short name goes in `ircusage.Aliases` (`expandAlias` rewrites the first word before dispatch), not in the handler.
4. If it fetches external data, set an explicit HTTP client timeout, decode with `httpx.DecodeJSON`/`DecodeXML` (size cap), and cache slow-changing answers with `ttlcache` (see `!linux`, `!apple`, `!latest`).

---

## Security Notes

- All DB queries use parameterized statements — no string concatenation in SQL.
- File downloads validate `ContentPath` is within the uploads/pastes directory using `pathWithinDir`.
- `GetClientIP(r, trustForwarded bool)` — only pass `true` when behind a trusted reverse proxy (`web.trust_forwarded_for: true` in config).
- Rate limiting for logins: 5 attempts / 15 minutes per IP (`web/rate_limiter.go`).

---

## Development Workflow

```bash
# Build
go build .

# Test all packages
go test ./...

# Race detector
go test -race ./...

# Vet
go vet ./...

# Lint (settings in .golangci.yml, expected result: 0 issues)
golangci-lint run ./...
```

If the linter prints `could not import ... export data version`, it is too old for the installed Go: `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest`.

Logs go to `logs/<server>_<channel>_<date>.log` (IRC channel events; the channel part is lower-cased by `logger.ChannelFileKey`, older logs may have mixed-case spellings, so readers use `logger.DayLogPaths` to find all of a day's files).  
Files older than `logger.rotation_days` are gzipped into `logs/archive/`; optional `logger.archive_days` (0 = forever) deletes archives whose logged day is older than that (daily, re-read on rehash). The dashboard log list hides not-joined channels with no day inside the retention window.  
The bot's own process log (the `log` package: connects, reconnects, errors, recovered panics, plus fatal crash traces via `debug.SetCrashOutput`) is teed to `logs/debug/bot_<date>.log` (`logger.StartDebugLog`), rotated/purged into `logs/debug/archive/` with the same settings. It's the only place daemon-mode output survives (the forked child's stdio is `/dev/null`). The dashboard Logs panel shows it to admins as "Bot debug log" (catalog entry with `debug: true`; `/api/logs/history` and `/api/logs/stream` take `debug=1`, admin-only).  
Runtime data (DBs, PID file) lives in `data/`.
