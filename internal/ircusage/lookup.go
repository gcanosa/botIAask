package ircusage

import (
	"sort"
	"strings"
)

// Row is one usage line of a command, e.g. Cmd "!gh list", Desc "List tracked GitHub repos".
type Row struct {
	Cmd, Desc string
	Admin     bool
}

// about holds an optional one-line explanation shown first by "!help <cmd>" for commands
// whose rows alone don't say what the feature is.
var about = map[string]string{
	"reddit":  "Follows subreddits and announces each new post once, oldest first, in the channels chosen per subreddit (public feed, no API key). Admin session required; the dashboard Reddit panel edits the same list.",
	"gh":      "Tracks GitHub repos and announces pushes, PRs, releases, issues and branch/tag events in IRC channels.",
	"lurk":    "LurkQuest is an idle RPG: stay in the game channel and say nothing, and your hero levels up, finds gear, duels and goes on quests. Talking, leaving and changing nick cost time. Each channel has its own heroes.",
	"game":    "Runs LurkQuest, an idle RPG, per channel, each with its own settings and progress. By default the bot owns the channel (needs ops): topic, +mnt, voices for players, game commands only. The dashboard LurkQuest panel edits the same list.",
	"temp":    "Converts between Celsius and Fahrenheit: end the number with C or F.",
	"weather": "The weather now and 4, 8 and 16 hours ahead, from Open-Meteo, in °C by default; !forecast has the days ahead. -set saves your city and unit for your nick, for both commands; anyone using your nick can see them, so save nothing more precise than you would share.",
	"ticket":  "Approve or cancel pending upload tickets (files/pastes waiting for staff approval).",
}

// Aliases are the short or second names of commands, without prefix. Mention a new one in the
// command's row too (a test checks it).
var Aliases = map[string]string{
	"bm":            "bookmark",
	"conv":          "convert",
	"f":             "forecast",
	"host":          "hostcheck",
	"ip":            "ipcheck",
	"latestversion": "latest",
	"qrz":           "callsign",
	"rem":           "reminder",
	"t":             "temp",
	"w":             "weather",
}

func init() {
	// Keep every listing (CLI reference and IRC !help) alphabetical.
	for _, ls := range [][]line{userLines, adminLines} {
		sort.SliceStable(ls, func(i, j int) bool { return ls[i].cmd < ls[j].cmd })
	}
}

func cmdName(cmd string) string {
	f := strings.Fields(strings.TrimPrefix(cmd, "!"))
	if len(f) == 0 {
		return ""
	}
	return strings.ToLower(f[0])
}

// Names returns the sorted, de-duplicated command names (no prefix) for user or admin commands.
func Names(admin bool) []string {
	ls := userLines
	if admin {
		ls = adminLines
	}
	var out []string
	for _, l := range ls {
		n := cmdName(l.cmd)
		if len(out) == 0 || out[len(out)-1] != n {
			out = append(out, n)
		}
	}
	return out
}

// Lookup returns every usage row for the named command (user rows first) and its optional
// explanation. ok is false when the command is unknown.
func Lookup(name string) (rows []Row, intro string, ok bool) {
	name = strings.ToLower(strings.TrimPrefix(name, "!"))
	if full, ok := Aliases[name]; ok {
		name = full
	}
	for _, set := range []struct {
		ls    []line
		admin bool
	}{{userLines, false}, {adminLines, true}} {
		for _, l := range set.ls {
			if cmdName(l.cmd) == name {
				rows = append(rows, Row{l.cmd, l.desc, set.admin})
			}
		}
	}
	return rows, about[name], len(rows) > 0
}
