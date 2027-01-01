// Package ircusage prints a terminal-friendly IRC command reference for the bot CLI.
package ircusage

import (
	"fmt"
	"io"
	"os"

	"botIAask/meta"
	"golang.org/x/term"
)

// UseColorForStdout returns true if output should use ANSI (TTY and NO_COLOR unset).
func UseColorForStdout() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return term.IsTerminal(int(os.Stdout.Fd()))
}

type line struct {
	cmd, desc string
}

// User command rows (prefix "!" is default; configurable in config).
var userLines = []line{
	{cmd: "!ask <query>", desc: "Ask the AI (name configurable; default ask)"},
	{cmd: "!bc <expr>", desc: "Evaluate a math expression, e.g. 5+5"},
	{cmd: "!temp <value>C|F", desc: "Convert Celsius to Fahrenheit or back, e.g. !temp 100C, !temp 98.6F, !temp 36,6C. Alias !t"},
	{cmd: "!ipcheck <ip>", desc: "Geolocate an IP: country, region, city, lat/lon, ASN/ISP, timezone, reverse DNS. Alias !ip"},
	{cmd: "!hostcheck <host>", desc: "!ipcheck for a hostname, plus a WHOIS line: owner org (if not redacted), registrar, reg/exp dates, nameservers. Alias !host"},
	{cmd: "!latest <name|owner/repo|URL>", desc: "Newest released version: GitHub owner/repo, gitlab.com/codeberg.org/sourceforge.net URLs (or gh:/gl:/cb:/sf:), bare names via Repology, then the GitHub repo with that exact name. Alias !latestversion"},
	{cmd: "!apple", desc: "Newest stable macOS, iOS, iPadOS, watchOS, tvOS and visionOS (version + build) from Apple's official developer releases feed"},
	{cmd: "!kernel", desc: "kernel.org trees only: mainline, stable, linux-next, every longterm branch with release and projected EOL dates (kernel.org / endoflife.date)"},
	{cmd: "!linux", desc: "Newest Ubuntu, Mint, Debian, Raspberry Pi OS, RHEL, CentOS Stream, Fedora (endoflife.date / raspberrypi.com), kernel.org mainline/stable/longterm/linux-next, FreeBSD/NetBSD/OpenBSD"},
	{cmd: "!callsign <call>", desc: "Ham radio callsign lookup: name, location, grid, CQ/ITU zones, licence (HamQTH worldwide, callook.info for US). Alias !qrz"},
	{cmd: "!map <place>", desc: "Find a city, country or address (OpenStreetMap) and link it on Google Maps with its coordinates (e.g. !map buenos aires, argentina)"},
	{cmd: "!dict [lang:]<word>", desc: "Wiktionary dictionary: part of speech and definitions (in English) of a word in the given language, default en (e.g. !dict es:casa, !dict it:gatto)"},
	{cmd: "!wiki [lang:]<query>", desc: "Wikipedia search: best article, description and URL, plus other matches; ambiguous terms list the candidates (e.g. !wiki es:argentina)"},
	{cmd: "!weather [-f|-c] [place]", desc: "Weather now and 4, 8, 16 hours ahead (e.g. Barcelona, Spain); no place = your saved city; -f °F, -c °C. Alias !w"},
	{cmd: "!forecast [-f|-c] [place]", desc: "5-day forecast: high/low, chance of rain, wind; no place = the city saved with !weather -set; -f °F, -c °C. Alias !f"},
	{cmd: "!weather -set [-f|-c] [city]", desc: "Save your default city and/or unit for !weather and !forecast, e.g. !weather -set -f Boston"},
	{cmd: "!weather -del", desc: "Forget your saved city and unit"},
	{cmd: "!movie <title>", desc: "Year, IMDb rating, short plot (OMDb; omdb.api_key or OMDB_API_KEY)"},
	{cmd: "!flight <IATA> [date]", desc: "Flight status (AirLabs: sched, delay, O/D, progress; key in config; paid = high quota)"},
	{cmd: "!titles", desc: "Top 5 world headlines right now, one per story, each with a short link (Google News, BBC as backup); refreshed when older than 30 minutes, shown at most every 5 minutes per channel"},
	{cmd: "!news [limit]", desc: "Fetch recent RSS items (in channels with news enabled; limit 1–10)"},
	{cmd: "!bookmark ...", desc: "ADD <URL> [nickname] | FIND <text>. Alias !bm"},
	{cmd: "!uptime", desc: "Show bot and session uptime"},
	{cmd: "!time [city|country|zone]", desc: "Current time in major cities (one per time zone), or in one city, country or time zone: utc+6, gmt-3, +5:30, est, Europe/Madrid"},
	{cmd: "!spec", desc: "Show system prompt spec"},
	{cmd: "!paste", desc: "Get a link to upload a text paste"},
	{cmd: "!upload", desc: "Get a link to upload a file (max size in web settings)"},
	{cmd: "!download [N]", desc: "List your approved uploads with URLs (newest first; optional last N)"},
	{cmd: "!euro", desc: "Euro / forex rate view"},
	{cmd: "!peso", desc: "Argentine peso rate view"},
	{cmd: "!convert <amount> <from> <to>", desc: "Convert between currencies, e.g. !convert 100 USD ARS. Alias !conv"},
	{cmd: "!crypto", desc: "Crypto market view"},
	{cmd: "!stock <name|ticker> [period]", desc: "Price from Yahoo Finance for a stock, ETF, index, crypto, future or currency pair, found by company name or ticker: change today, day and 52-week range, market open/closed. Period 1d|3d|5d|1m|3m|6m|1y instead shows start → now, % change, average, low/high and a sparkline (e.g. !stock nvidia, !stock apple 1m, !stock ^GSPC 1y, !stock bitcoin 5d)"},
	{cmd: "!ping", desc: "Measure your round-trip lag to the bot (CTCP PING)"},
	{cmd: "!ping <host>", desc: "Single probe: RTT in ms, or unreachable"},
	{cmd: "!reminder ...", desc: "add <time> <note> (time e.g. 30m/2h/3d, 0=on next join) | del <id> | list | read <id>. Alias !rem"},
	{cmd: "!tell <nick> <msg>", desc: "Leave a message; delivered when that nick is next seen"},
	{cmd: "!seen <nick>", desc: "When a nick was last active, or whether it is here now; follows nick changes and points out who looks like the same person"},
	{cmd: "!chanstats [#chan] [days]", desc: "Channel activity from logs: colored 24h busy-hours bar, busiest hour/day, top talkers (default 7d, max 30)"},
	{cmd: "!lurk join <class>", desc: "LurkQuest: create your hero in a game channel (also by private message to the bot)"},
	{cmd: "!lurk [nick]", desc: "Your hero, or somebody else's: level, progress, gear total, duels"},
	{cmd: "!lurk top|quest|gear [nick]", desc: "Scoreboard, the running quest, or what a hero wears"},
	{cmd: "!lurk badges [nick]", desc: "Achievements: the latest ones, or all of them by private message"},
	{cmd: "!lurk side light|grey|shadow", desc: "Light: +10% power; shadow: -10% power, more critical hits, steals gear"},
	{cmd: "!lurk help [events|fights|badges]", desc: "The rules of the game; events (blessing, curse, duel, raid, quest, ...), fights and sides, or every badge and how to earn it"},
	{cmd: "!todo ...", desc: "add <text> (public web) | list | del <id> | private <text> (admins: staff-only)"},
	{cmd: "!help", desc: "Short command list in the channel"},
}

// Admin command rows (hostmask + !admin session).
var adminLines = []line{
	{cmd: "!admin", desc: "Log in to an admin session (hostmask must match config)"},
	{cmd: "!admin off", desc: "Log out of admin session"},
	{cmd: "!join #channel [key]", desc: "Join a channel; optional +k key (saved in config)"},
	{cmd: "!part [#channel]", desc: "Leave a channel (updates config when applicable)"},
	{cmd: "!ignore <nick>", desc: "Ignore a user"},
	{cmd: "!unignore <nick>", desc: "Stop ignoring a user"},
	{cmd: "!say #chan <msg>", desc: "Send a message to a channel"},
	{cmd: "!news on|off", desc: "Toggle news for the current channel (session only)"},
	{cmd: "!news start|stop", desc: "Turn global RSS-to-IRC announcements on/off (saves config)"},
	{cmd: "!stats", desc: "Colorful bot stats: uptime, 24h activity, channels, data counts, services, host CPU/RAM/heap"},
	{cmd: "!topic [#chan] <text>", desc: "Set the channel topic (bot needs @ if the channel is +t)"},
	{cmd: "!youtube [on|off] [#chan|*]", desc: "YouTube link previews (title, length, views, likes) per channel; * = whole network; no args lists where it is on"},
	{cmd: "!guard [#chan] on [joins]|off", desc: "Flood guard (bot needs @), saved to config: on = +m (only +v and up talk), voices you, and keeps +l at members+joins (default 5) re-set every interval (default 30s, set per channel in the dashboard), re-applied on rejoin; off = -ml. The dashboard can set +l without +m"},
	{cmd: "!game list", desc: "LurkQuest channels on this network: heroes, leader, settings"},
	{cmd: "!game [#chan] on [setting=value ...]", desc: "Run LurkQuest in a channel (joins it): speed, penalty, events in percent (100 = normal, 0 = off), board = hours between scoreboards, guest=yes to leave topic, modes and other commands alone"},
	{cmd: "!game [#chan] off", desc: "Stop the game; settings and progress are kept"},
	{cmd: "!game [#chan] event <name>", desc: "Make something happen: blessing, curse, fate, duel, monster, raid, side, quest"},
	{cmd: "!game [#chan] del <nick>|reset yes", desc: "Delete one hero, or the whole realm of that channel"},
	{cmd: "!kick [#chan] <nick> [reason]", desc: "Kick a nick (channel defaults to where you say it)"},
	{cmd: "!akick add|del|list ...", desc: "Auto-kick list: add [#chan] <nick|mask> [reason] (nick = ban *!*@host via WHOIS, kicks now) | del [#chan] <mask|number> | list [#chan]"},
	{cmd: "!aop add|del|list ...", desc: "Auto-op list, same syntax as !akick (nick = *!user@host via WHOIS, opped now)"},
	{cmd: "!avoice add|del|list ...", desc: "Auto-voice list, same syntax as !akick (nick = *!user@host via WHOIS, voiced now)"},
	{cmd: "!op [nick]", desc: "Give channel operator to self or nick (in channel)"},
	{cmd: "!deop [nick]", desc: "Remove channel operator (in channel)"},
	{cmd: "!voice [nick]", desc: "Give voice to self or nick (in channel)"},
	{cmd: "!devoice [nick]", desc: "Remove voice (in channel)"},
	{cmd: "!ticket ...", desc: "pending | approve <ID> | cancel <ID>"},
	{cmd: "!gh list", desc: "List tracked GitHub repos (channels, event filter, token state)"},
	{cmd: "!gh add <owner>/<repo> [net:#chan ...] [--private]", desc: "Track a repo; --private prompts for a PAT via PM (requires a verifiably secure/TLS connection)"},
	{cmd: "!gh del <owner>/<repo>", desc: "Stop tracking a repo"},
	{cmd: "!reddit list", desc: "List followed subreddits (channels, NSFW, last poll error)"},
	{cmd: "!reddit add <sub> [#chan|net:#chan ...] [--nsfw]", desc: "Announce new posts of a subreddit (default: this channel); adds channels to an already followed sub; NSFW subs need --nsfw"},
	{cmd: "!reddit del <sub> [#chan|net:#chan ...]", desc: "Stop announcing a subreddit in those channels, or everywhere with no channels"},
	{cmd: "!gh search <owner>/<repo> <query>", desc: "PR/issue # or commit SHA -> live GitHub lookup; else local text/regex search over recent events"},
	{cmd: "!rehash", desc: "Reload config from disk (sends each logged-in admin NOTICEs with a change summary)"},
	{cmd: "!quit [reason]", desc: "Disconnect (default message from irc.quit_message or app meta)"},
}

// ansi
const (
	reset     = "\033[0m"
	bold      = "\033[1m"
	dim       = "\033[2m"
	cyan      = "\033[36m"
	cyanHi    = "\033[1;36m"
	yellow    = "\033[33m"
	yellowHi  = "\033[1;33m"
	magentaHi = "\033[1;35m"
)

// Fprint writes the full IRC command reference. When color is false, output is plain text.
func Fprint(w io.Writer, color bool) {
	if color {
		fmt.Fprintf(w, "%s%s v%s — IRC command reference%s\n", bold, meta.Name, meta.Version, reset)
		fmt.Fprint(w, dim, "Command prefix and AI trigger name are configurable in config (defaults: ", cyanHi, "!", reset+dim, " and ", cyanHi, "ask", reset+dim, ").\n\n")
		fmt.Fprintf(w, "%s── User commands ──%s\n", bold+cyan, reset)
		for _, row := range userLines {
			fmt.Fprintf(w, "  %s%s%s  %s%s%s\n", cyan, row.cmd, reset, dim, row.desc, reset)
		}
		fmt.Fprintf(w, "\n%s── Admin commands ──%s\n", bold+magentaHi, reset)
		fmt.Fprint(w, dim, "Require matching hostmask in config and an active ", yellowHi, "!admin", reset+dim, " session.\n\n")
		for _, row := range adminLines {
			fmt.Fprintf(w, "  %s%s%s  %s%s%s\n", yellow, row.cmd, reset, dim, row.desc, reset)
		}
		fmt.Fprint(w, "\n")
		return
	}

	fmt.Fprintf(w, "%s v%s — IRC command reference\n", meta.Name, meta.Version)
	fmt.Fprintf(w, "Command prefix and AI trigger name are configurable in config (defaults: ! and ask).\n\n")
	fmt.Fprintln(w, "── User commands ──")
	for _, row := range userLines {
		fmt.Fprintf(w, "  %-30s  %s\n", row.cmd, row.desc)
	}
	fmt.Fprintln(w, "\n── Admin commands ──")
	fmt.Fprintln(w, "Require matching hostmask in config and an active !admin session.")
	fmt.Fprint(w, "\n")
	for _, row := range adminLines {
		fmt.Fprintf(w, "  %-30s  %s\n", row.cmd, row.desc)
	}
	fmt.Fprint(w, "\n")
}
