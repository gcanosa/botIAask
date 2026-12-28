package lurkquest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"botIAask/internal/ircfold"
)

// News is one line said in the channel (with IRC formatting codes).
type News struct {
	At   int64  `json:"at"`
	Text string `json:"text"`
}

// Hero is a player as shown on the dashboard. Next, Lurked and Fines are real seconds.
type Hero struct {
	Nick     string   `json:"nick"`
	As       string   `json:"as"` // nick in use now, "" = offline
	Class    string   `json:"class"`
	Side     string   `json:"side"`
	Level    int      `json:"level"`
	Next     float64  `json:"next"`
	Progress int      `json:"progress"` // percent of the current level
	Gear     int      `json:"gear"`
	Items    []string `json:"items"`
	Badges   []string `json:"badges"`
	Wins     int      `json:"wins"`
	Losses   int      `json:"losses"`
	Lurked   float64  `json:"lurked"`
	Fines    float64  `json:"fines"`
	Seen     int64    `json:"seen"`
	Account  string   `json:"account"` // services login it is bound to
	Host     string   `json:"host"`    // user@host last seen
}

// Realm is a snapshot of a whole game, heroes best first.
type Realm struct {
	Heroes    []Hero  `json:"heroes"`
	Quest     string  `json:"quest"` // "" = none
	Questers  string  `json:"questers"`
	QuestLeft float64 `json:"quest_left"`
	News      []News  `json:"news"`
}

// progress is how much of its level p has done, 0 to 1.
func (p *Player) progress() float64 { return min(max(1-p.TTL/need(p.Level), 0), 1) }

// Realm returns everything the dashboard shows.
func (g *Game) Realm() Realm {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := Realm{Heroes: []Hero{}, News: append([]News{}, g.news...)}
	for _, p := range ranked(g.players) {
		h := Hero{Nick: p.Nick, As: p.as, Class: p.Class, Side: sideNames[p.Side+1], Level: p.Level, Next: p.TTL / g.set.Speed,
			Progress: int(p.progress() * 100), Gear: p.gear(), Items: []string{}, Badges: []string{}, Wins: p.Wins, Losses: p.Losses,
			Lurked: p.Lurked, Fines: p.Fines / g.set.Speed, Seen: p.Seen, Account: p.Account}
		if p.Host != "" {
			h.Host = p.User + "@" + p.Host
		}
		for i, it := range p.Gear {
			if it.Level > 0 {
				h.Items = append(h.Items, it.label(i))
			}
		}
		for _, f := range p.feats() {
			h.Badges = append(h.Badges, f.name+" ("+f.how+")")
		}
		r.Heroes = append(r.Heroes, h)
	}
	if q := g.quest; q != nil {
		var who []string
		for _, p := range g.questers(q) {
			who = append(who, p.Nick)
		}
		r.Quest, r.Questers, r.QuestLeft = q.Goal, strings.Join(who, ", "), q.Left/g.set.Speed
	}
	return r
}

// Change is an admin's edit of one hero. Nick hands the hero to another nick; a nil Next leaves
// the time to the next level alone.
type Change struct {
	Nick    string   `json:"nick"`
	Class   string   `json:"class"`
	Side    string   `json:"side"`
	Level   int      `json:"level"`
	Next    *float64 `json:"next"`    // real seconds
	Account string   `json:"account"` // "" = the next login that plays it under its own nick
}

const maxLevel = 1000

// Edit applies c to nick's hero, all of it or nothing.
func (g *Game) Edit(nick string, c Change) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	from, to := ircfold.Nick(nick), ircfold.Nick(c.Nick)
	p := g.players[from]
	class, side := cleanClass(c.Class), slices.Index(sideNames, c.Side)
	switch {
	case p == nil:
		return errNoHero
	case c.Nick == "" || len(c.Nick) > 64 || strings.ContainsFunc(c.Nick, func(r rune) bool {
		return !unicode.IsPrint(r) || strings.ContainsRune(" ,*?!@#:", r)
	}):
		return errors.New("invalid nick")
	case len(c.Account) > 64 || strings.ContainsFunc(c.Account, func(r rune) bool { return !unicode.IsPrint(r) || r == ' ' }):
		return errors.New("invalid login")
	case from != to && g.players[to] != nil:
		return fmt.Errorf("%s already has a hero", c.Nick)
	case class == "":
		return errors.New("the class can't be empty")
	case side < 0:
		return errors.New("the side is light, grey or shadow")
	case c.Level < 0 || c.Level > maxLevel:
		return fmt.Errorf("the level must be 0-%d", maxLevel)
	case c.Next != nil && !(*c.Next >= 1 && *c.Next <= 10*365*86400): // also refuses NaN
		return errors.New("the time to the next level must be between 1 second and 10 years")
	}
	p.Nick, p.Class, p.Side, p.Level = c.Nick, class, side-1, c.Level
	if c.Next != nil {
		p.TTL = *c.Next * g.set.Speed
	}
	if from != to {
		delete(g.players, from)
		g.players[to] = p
		p.Last, p.User, p.Host = "", "", "" // or the old owner would get it back
		if q := g.quest; q != nil {
			if i := slices.Index(q.Heroes, from); i >= 0 {
				q.Heroes[i] = to
			}
		}
	}
	if from != to || !same(p.Account, c.Account) {
		p.Account = c.Account
		p.hold = evidence(p, g.who[ircfold.Nick(p.as)])
	}
	g.changed = true
	return nil
}
