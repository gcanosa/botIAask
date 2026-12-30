package irc

import "testing"

func TestAliases(t *testing.T) {
	n, out := newEventNetwork(t)
	for in, want := range map[string]string{
		"!w": "!weather", "!w -f Boston": "!weather -f Boston", "!f": "!forecast", "!flight x": "!flight x",
		"!t 100C": "!temp 100C", "!time": "!time", "!tell bob hi": "!tell bob hi", "!bm FIND a  b": "!bookmark FIND a  b",
		"!wiki x": "!wiki x", "!ipcheck x": "!ipcheck x", "w": "w", "!": "!", "": "",
	} {
		if got := n.expandAlias(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	name := n.getCfg().Bot.CommandName
	n.getCfg().Bot.CommandName = "w"
	if got := n.expandAlias("!w hi"); got != "!w hi" {
		t.Errorf("the AI command is hidden by an alias: %q", got)
	}
	n.getCfg().Bot.CommandName = name // before any command runs: they read it
	for msg, want := range map[string]string{
		"!w": "weather [-f|-c] <place>", "!f": "forecast [-f|-c] <place>", "!t 100C": "212", "!rem": "database not initialized", "!conv": "!convert", "!ip": "!ipcheck <ip>",
		"!host": "!hostcheck <host>", "!qrz": "!callsign <call>", "!latestversion": "!latest <name",
		"!help bm": "ADD <URL>", "!wiki": "!wiki",
	} {
		fire(n, "ann!u@h", "PRIVMSG", "#chan", msg)
		waitFor(t, msg, has(out, want))
	}
}
