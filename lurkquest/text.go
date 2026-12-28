package lurkquest

import (
	"fmt"
	"strings"
)

// mIRC colours, always two digits so that a number may follow.
const (
	green  = "03"
	red    = "04"
	purple = "06"
	orange = "07"
	yellow = "08"
	teal   = "10"
	blue   = "12"
	pink   = "13"
	grey   = "14"
)

// \x0F (reset all) closes every span: a bare \x03 would swallow a digit that follows.
func paint(color, s string) string { return "\x03" + color + s + "\x0F" }
func badge(label, color string) string {
	return "\x02\x03" + color + ",01 " + label + " \x0F "
}
func bold(v any) string { return fmt.Sprintf("\x02%v\x02", v) }

func name(p *Player) string  { return bold(p.Nick) }
func title(p *Player) string { return name(p) + " the " + p.Class }

// names joins heroes as "a, b and c".
func names(ps []*Player) string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = name(p)
	}
	if len(out) < 2 {
		return strings.Join(out, "")
	}
	return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func pick(g *Game, list []string) string { return list[g.rnd.IntN(len(list))] }

// dur shows game seconds as the real time they take, in two units: "1d 4h", "2h 10m", "8m 20s".
func (g *Game) dur(seconds float64) string { return span(seconds / g.set.Speed) }

func span(seconds float64) string {
	s := int(max(seconds, 0))
	switch {
	case s >= 86400:
		return fmt.Sprintf("%dd %dh", s/86400, s%86400/3600)
	case s >= 3600:
		return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
	case s >= 60:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	}
	return fmt.Sprintf("%ds", s)
}

var sideNames = []string{"shadow", "grey", "light"} // Player.Side + 1

var slots = [...]string{"Blade", "Shield", "Helm", "Armor", "Gloves", "Boots", "Cloak", "Ring", "Amulet", "Charm"}

// relics are the named rarities, one per slot.
var relics = [len(slots)]string{
	"Netsplit Blade", "Shield of the Last ircd", "Helm of 56k Whispers", "Armor of a Thousand Idles", "K-Line Gauntlets",
	"Ping Timeout Boots", "Cloak of Eternal AFK", "Ring of the Silent Op", "Amulet of Lost Lag", "Charm of the First Modem",
}

// tier is the quality word and colour of an item level.
func tier(level int) (word, color string) {
	switch {
	case level < 10:
		return "Worn", grey
	case level < 20:
		return "Sturdy", green
	case level < 35:
		return "Fine", blue
	case level < 50:
		return "Royal", pink
	case level < 75:
		return "Mythic", orange
	}
	return "Eternal", yellow
}

func (it Item) label(slot int) string {
	if it.Relic {
		return fmt.Sprintf("%s (%d)", relics[slot], it.Level)
	}
	word, _ := tier(it.Level)
	return fmt.Sprintf("%s %s (%d)", word, slots[slot], it.Level)
}

func (it Item) in(slot int) string {
	_, color := tier(it.Level)
	if it.Relic {
		color = orange
	}
	return paint(color, it.label(slot))
}

// Status describes one hero in a line.
func (g *Game) Status(nick string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(nick)
	if p == nil {
		return "", errNoHero
	}
	done := p.progress()
	full := int(done * 10)
	state := paint(green, "● lurking")
	if p.as == "" {
		state = paint(grey, "○ offline")
	}
	return fmt.Sprintf("%s%s · level %s · %s%s %.0f%% · level %d in %s · gear %d · %s side · %d won, %d lost · %s · lurked %s · %s",
		badge("⚔ HERO", yellow), title(p), bold(p.Level), paint(green, strings.Repeat("▰", full)), paint(grey, strings.Repeat("▱", 10-full)), done*100,
		p.Level+1, g.dur(p.TTL), p.gear(), sideNames[p.Side+1], p.Wins, p.Losses, plural(len(p.Won), "badge", "badges"), span(p.Lurked), state), nil
}

// Gear lists what one hero wears; the colour is the tier.
func (g *Game) Gear(nick string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(nick)
	if p == nil {
		return "", errNoHero
	}
	parts := make([]string, len(slots))
	for i, it := range p.Gear {
		_, color := tier(it.Level)
		parts[i] = slots[i] + " " + paint(color, fmt.Sprint(it.Level))
		if it.Relic {
			parts[i] = it.in(i)
		}
	}
	return fmt.Sprintf("%s%s · %s · total %s", badge("⚒ GEAR", yellow), name(p), strings.Join(parts, " · "), bold(p.gear())), nil
}

// Quest describes the running quest.
func (g *Game) Quest() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.quest == nil {
		return badge("✦ QUEST", teal) + "Nobody is on a quest."
	}
	return fmt.Sprintf("%s%s must %s: %s to go.", badge("✦ QUEST", teal), names(g.questers(g.quest)), g.quest.Goal, bold(g.dur(g.quest.Left)))
}

// Top returns the scoreboard with the n best heroes.
func (g *Game) Top(n int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.top(n)
}

func (g *Game) top(n int) []string {
	all := ranked(g.players)
	if len(all) == 0 {
		return []string{badge("♛ HALL OF LURKERS", yellow) + "The realm is empty. Start with " + bold(g.set.How)}
	}
	out := []string{fmt.Sprintf("%s%s, %d lurking", badge("♛ HALL OF LURKERS", yellow), plural(len(all), "hero", "heroes"), len(g.online))}
	for i, p := range all[:min(n, len(all))] {
		color, dot := grey, paint(grey, "○")
		if i < 3 {
			color = [...]string{yellow, "15", orange}[i]
		}
		if p.as != "" {
			dot = paint(green, "●")
		}
		out = append(out, fmt.Sprintf("%s %s \x02%-16s\x02 level %3d  next %-8s gear %4d  %s",
			paint(color, fmt.Sprintf("%2d.", i+1)), dot, p.Nick, p.Level, g.dur(p.TTL), p.gear(), paint(grey, p.Class)))
	}
	return out
}

// Topic is the channel topic: how to join and the top 3. The scores come last, for servers that cut
// it. leader is "" until somebody has a level.
func (g *Game) Topic() (text, leader string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	text = badge("⚔ LURKQUEST", yellow) + "Stay connected, keep quiet, level up. · Play: " + g.set.How
	for i, p := range ranked(g.players) {
		if i == 3 || p.Level == 0 {
			break
		}
		if i == 0 {
			leader = p.Nick
			text += fmt.Sprintf(" · %s %s, level %d", paint(yellow, "♛"), title(p), p.Level)
		} else {
			text += fmt.Sprintf(" · %d. %s (%d)", i+1, p.Nick, p.Level)
		}
	}
	return text, leader
}

// Rules explains the game in a few lines. topic is "" for the basics, "events", "fights" (and
// sides), "badges" or the name of one event.
func (g *Game) Rules(cmd, topic string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	topic = strings.ToLower(topic)
	var out []string
	for _, e := range events {
		if topic == "events" || topic == e.name {
			out = append(out, paint(purple, e.name)+": "+e.help+".")
		}
	}
	switch {
	case topic == "events":
		head := badge("✦ EVENTS", purple) + "They happen by themselves to heroes who are online. Percentages are of the time left to the next level."
		if g.set.Events == 0 {
			head += " Random events are switched off here."
		}
		return append([]string{head}, out...)
	case len(out) > 0:
		return out
	case topic == "badges":
		return featRules()
	case topic == "fights" || topic == "sides":
		return []string{
			badge("⚔ FIGHTS", purple) + "Your power is 1 + level + gear. Both sides roll up to their power and the higher roll wins, so a weak hero can be lucky: [12/30] is a roll of 12 with power 30.",
			"Only the attacker gains or loses time, more against a high level. A winner can land a critical hit (the loser falls back 5-20%) or, from level 10, swap an item for a better one. Level-ups often start a fight, from level 10 always.",
			fmt.Sprintf("%s light: +10%% power, small boosts, 1%% critical hits · grey: 3%% critical hits · shadow: -10%% power, 5%% critical hits, may swap for better gear. Choose with %s",
				bold("Sides:"), bold(cmd+" side light|grey|shadow")),
		}
	}
	fines := "Talking, leaving, quitting and changing nick push your next level away."
	if g.set.Penalty == 0 {
		fines = "Talking costs nothing here."
	}
	return []string{
		badge("⚔ LURKQUEST", yellow) + "Stay in the channel and your hero levels up, finds gear, duels and goes on quests by itself. " + fines + " Your hero knows you by nick and login, or by host if you come back as Nick_ or Nick444.",
		fmt.Sprintf("%s join <class> · %s [nick] hero · %s top · %s gear [nick] · %s badges [nick] · %s quest · %s side light|grey|shadow",
			bold(cmd), bold(cmd), bold(cmd), bold(cmd), bold(cmd), bold(cmd), bold(cmd)),
		fmt.Sprintf("First level in %s, each one takes 15%% longer. More: %s", g.dur(need(0)), bold(cmd+" help events|fights|badges")),
	}
}

// Summary is one plain line for admins.
func (g *Game) Summary() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := fmt.Sprintf("%s, %d lurking", plural(len(g.players), "hero", "heroes"), len(g.online))
	if all := ranked(g.players); len(all) > 0 {
		s += fmt.Sprintf(", %s leads at level %d", all[0].Nick, all[0].Level)
	}
	if g.quest != nil {
		s += ", quest: " + g.dur(g.quest.Left) + " left"
	}
	return s
}

var blessings = []string{
	"finds a forgotten shell account full of gold.",
	"gets an autograph from a retired IRC operator.",
	"drinks from the Fountain of Low Latency.",
	"wins a staring contest against the server clock.",
	"is adopted by a friendly daemon.",
	"finds a shortcut through a hidden channel.",
	"naps on a warm rack and wakes up wiser.",
	"catches a falling star and trades it for experience.",
	"guesses the passphrase of the Old Library.",
}

var curses = []string{
	"trips over a loose Ethernet cable.",
	"is chased around the map by a confused spam bot.",
	"reads the entire changelog and forgets why.",
	"steps into a puddle of undefined behaviour.",
	"loses a week's wages betting on a coin flip.",
	"gets stuck in a queue behind forty goblins.",
	"wakes up in the wrong time zone.",
	"polishes the wrong end of the sword.",
	"is hit by a carrier pigeon with a very large attachment.",
}

var wonders = []string{
	"is lifted by an unseen hand and set down further along the road.",
	"solves the riddle of the Root Server, and time bends in their favour.",
	"hears the ancient modem song and understands every note.",
}

var dooms = []string{
	"looks into the Null Device, and it looks back.",
	"is struck by lightning out of a clear blue cloud.",
	"opens the box labelled DO NOT OPEN.",
}

var monsters = []string{
	"a Spam Golem", "the Lag Hydra", "a Feral Bouncer", "a Flood Elemental", "a Pack of Zombie Clones",
	"the Ghost of a Timed-Out User", "a Topic Snatcher", "a Cursed Paste", "a Caps Lock Ogre", "a Very Rusty Bot",
}

var quests = []string{
	"recover the lost MOTD from the Cave of Dead Servers",
	"escort a single packet across the Backbone Mountains",
	"silence the Troll King of the lower channels",
	"relight the beacon of the first modem",
	"map the tunnels under the Great Firewall",
	"return the stolen ping to its rightful pong",
}
