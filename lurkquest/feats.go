package lurkquest

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// feat is a personal achievement (players see "badges"). Once earned it is kept. done looks at the
// hero after every tick; nil means that the feat is granted where it happens. The ids are saved.
type feat struct {
	id, name, how string
	done          func(*Player) bool
}

const (
	hour = 3600.0
	day  = 24 * hour

	throneOver  = 5 // heroes a realm needs, and the level, for its leader to be worth a badge
	throneLevel = 10
	tellFeats   = 3 // heroes announced per tick, so that an update or a busy moment is no flood
	lineBytes   = 380
)

func level(n int) func(*Player) bool      { return func(p *Player) bool { return p.Level >= n } }
func lurked(s float64) func(*Player) bool { return func(p *Player) bool { return p.Lurked >= s } }
func calm(s float64) func(*Player) bool   { return func(p *Player) bool { return p.Calm >= s } }
func streak(n int) func(*Player) bool     { return func(p *Player) bool { return p.Streak >= n } }
func wins(n int) func(*Player) bool       { return func(p *Player) bool { return p.Wins >= n } }
func quested(n int) func(*Player) bool    { return func(p *Player) bool { return p.Quests >= n } }
func geared(n int) func(*Player) bool     { return func(p *Player) bool { return p.gear() >= n } }

func worn(n int, ok func(Item) bool) func(*Player) bool {
	return func(p *Player) bool {
		have := 0
		for _, it := range p.Gear {
			if ok(it) {
				have++
			}
		}
		return have >= n
	}
}

var feats = []feat{
	{"level1", "Hello Void", "reach level 1", level(1)},
	{"level10", "Double Digits", "reach level 10", level(10)},
	{"level25", "Quiet Storm", "reach level 25", level(25)},
	{"level42", "Answer to Everything", "reach level 42", level(42)},
	{"level60", "Myth of the Backlog", "reach level 60", level(60)},
	{"level100", "Integer Overflow", "reach level 100", level(100)},

	{"lurk24", "Part of the Furniture", "24 hours of lurking", lurked(24 * hour)},
	{"lurk250", "Dust Collector", "250 hours of lurking", lurked(250 * hour)},
	{"lurk1500", "Cobweb Keeper", "1500 hours of lurking", lurked(1500 * hour)},
	{"lurk5000", "Living Fossil", "5000 hours of lurking", lurked(5000 * hour)},

	{"calm1", "Lips Sealed", "1 day without talking, leaving or changing nick", calm(day)},
	{"calm7", "Vow of Silence", "7 days of the same silence", calm(7 * day)},
	{"calm30", "Radio Silence", "30 days of silence", calm(30 * day)},
	{"calm100", "Heat Death", "100 days of silence", calm(100 * day)},

	{"streak5", "Creature of Habit", "here 5 days in a row", streak(5)},
	{"streak21", "Always On", "here 21 days in a row", streak(21)},
	{"streak90", "Load-Bearing Lurker", "here 90 days in a row", streak(90)},
	{"streak365", "Once Around the Sun", "here 365 days in a row", streak(365)},

	{"win1", "Opening Move", "win a fight", wins(1)},
	{"win25", "Bar Brawler", "win 25 fights", wins(25)},
	{"win100", "Keyboard Gladiator", "win 100 fights", wins(100)},
	{"win500", "Undisputed", "win 500 fights", wins(500)},
	{"loss100", "Punching Bag", "lose 100 fights", func(p *Player) bool { return p.Losses >= 100 }},
	{"monster10", "Pest Control", "defeat 10 monsters", func(p *Player) bool { return p.Monsters >= 10 }},
	{"raid10", "Camp Crasher", "win 10 raids", func(p *Player) bool { return p.Raids >= 10 }},
	{"upset", "Wrong Weight Class", "beat a hero 10 levels above you", nil},
	{"crit", "Precise to the Byte", "land a critical hit", nil},

	{"quest1", "Errand Runner", "complete a quest", quested(1)},
	{"quest10", "Frequent Quester", "complete 10 quests", quested(10)},
	{"quest50", "Quest Bureaucrat", "complete 50 quests", quested(50)},
	{"culprit", "It Was Me", "break the silence of a quest", nil},

	{"dressed", "Fully Dressed", "wear something in all ten slots", worn(len(slots), func(it Item) bool { return it.Level > 0 })},
	{"gear100", "Heavy Luggage", "gear total of 100", geared(100)},
	{"gear300", "Walking Armory", "gear total of 300", geared(300)},
	{"relic", "Museum Piece", "wear a relic", worn(1, func(it Item) bool { return it.Relic })},
	{"thief", "Five-Finger Discount", "swap gear in the dark, as a shadow", nil},

	{"throne", "Top of the Pile", fmt.Sprintf("lead a realm of %d or more heroes from level %d on", throneOver, throneLevel), nil},
	{"split", "Split Happens", "be torn away by a netsplit and come back", nil},
	{"newyear", "Happy New Epoch", "lurk on New Year's Day", func(p *Player) bool { return time.Unix(p.Seen, 0).YearDay() == 1 }},
}

func (g *Game) grant(p *Player, id string) {
	if _, ok := p.Won[id]; ok {
		return
	}
	if p.Won == nil {
		p.Won = map[string]int64{}
	}
	p.Won[id] = p.Seen
	p.fresh = append(p.fresh, id)
	g.changed = true
}

// attend counts the days in a row. A day on which nobody could play (the bot was away, the game
// was off) does not break a streak: what counts is the day the realm was last alive.
func (g *Game) attend(p *Player, now time.Time) {
	y, m, d := now.Date()
	if today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400; today != g.today {
		g.before, g.today = g.today, today
	}
	switch p.Day {
	case g.today:
		return
	case g.before:
		p.Streak++
	default:
		p.Streak = 1
	}
	p.Day = g.today
}

// award gives out the feats that heroes have reached and announces them.
func (g *Game) award(heroes []*Player) {
	if len(g.players) >= throneOver {
		if lead := ranked(g.players)[0]; lead.as != "" && lead.Level >= throneLevel {
			g.grant(lead, "throne")
		}
	}
	told := 0
	for _, p := range heroes {
		for _, f := range feats {
			if f.done != nil && f.done(p) {
				g.grant(p, f.id)
			}
		}
		if len(p.fresh) == 0 || told == tellFeats {
			continue // told on a later tick
		}
		told++
		var got []string
		how := ""
		for _, f := range feats {
			if slices.Contains(p.fresh, f.id) {
				got = append(got, paint(pink, f.name))
				how = f.how
			}
		}
		p.fresh = nil
		if len(got) > 1 {
			how = fmt.Sprintf("%d of %d badges", len(p.Won), len(feats))
			if more := len(got) - 6; more > 0 {
				got = append(got[:6], fmt.Sprintf("%d more", more))
			}
		}
		g.say("", fmt.Sprintf("%s%s earned %s %s", badge("✪ BADGE", pink), name(p), strings.Join(got, ", "), paint(grey, "· "+how)))
	}
}

// Badges lists what a hero has earned: the latest ones in a line, or everything.
func (g *Game) Badges(nick string, all bool) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.find(nick)
	if p == nil {
		return nil, errNoHero
	}
	got := p.feats()
	head := fmt.Sprintf("%s%s has %s of %d", badge("✪ BADGES", pink), name(p), bold(len(got)), len(feats))
	if len(got) == 0 {
		return []string{head + "."}, nil
	}
	if !all {
		slices.SortStableFunc(got, func(a, b feat) int { return cmp.Compare(p.Won[b.id], p.Won[a.id]) })
		if len(got) > 5 {
			got, head = got[:5], head+", latest"
		}
	}
	out := make([]string, len(got))
	for i, f := range got {
		out[i] = paint(pink, f.name)
	}
	return wrap(head+": ", out, " · "), nil
}

// feats returns what p has earned, in the order of the table.
func (p *Player) feats() (out []feat) {
	for _, f := range feats {
		if _, ok := p.Won[f.id]; ok {
			out = append(out, f)
		}
	}
	return out
}

// featRules lists all badges and how to get them.
func featRules() []string {
	out := make([]string, len(feats))
	for i, f := range feats {
		out[i] = paint(pink, f.name) + ": " + f.how
	}
	return wrap(badge("✪ BADGES", pink)+"Yours to keep once earned. ", out, " · ")
}

// wrap joins parts into lines that fit in an IRC message.
func wrap(head string, parts []string, sep string) (lines []string) {
	line := head
	for i, s := range parts {
		switch {
		case i == 0:
		case len(line)+len(sep)+len(s) > lineBytes:
			lines, line = append(lines, line), ""
		default:
			line += sep
		}
		line += s
	}
	return append(lines, line)
}
