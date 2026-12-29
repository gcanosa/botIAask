package lurkquest

import (
	"cmp"
	"fmt"
	"strings"
	"time"
	"unicode"

	"botIAask/internal/ircfold"
)

// Who is what the server tells about somebody in the channel. Account is the services login, ""
// when there is none or it isn't known (yet).
type Who struct{ Nick, User, Host, Account string }

// How sure the realm is that somebody owns a hero. More evidence takes a hero back from less.
const (
	stranger  = iota
	resembles // a similar nick from the same host or ident, or the nick last played under
	ownNick
	ownAccount
	ownBoth
)

func same(a, b string) bool { return a != "" && ircfold.Nick(a) == ircfold.Nick(b) }

// foreign: both have a services account, and not the same one.
func foreign(p *Player, w Who) bool {
	return p.Account != "" && w.Account != "" && !same(p.Account, w.Account)
}

func evidence(p *Player, w Who) int {
	own := same(p.Nick, w.Nick)
	switch {
	case foreign(p, w):
		return stranger
	case same(p.Account, w.Account) && own:
		return ownBoth
	case same(p.Account, w.Account):
		return ownAccount
	case own:
		return ownNick
	case p.resembles(w):
		return resembles
	}
	return stranger
}

// stem is a nick without what clients add when it is in use: "[Bob]_", "Bob444" -> "bob".
func stem(nick string) string {
	return strings.TrimFunc(ircfold.Nick(nick), func(r rune) bool { return !unicode.IsLetter(r) })
}

// alike guesses, without a login to go by, that two similar nicks are the same person. recent
// allows the ident alone to settle it (a new IP).
func alike(a, b Who, recent bool) bool {
	host := b.Host != "" && strings.EqualFold(a.Host, b.Host)
	user := b.User != "" && strings.TrimPrefix(a.User, "~") == strings.TrimPrefix(b.User, "~")
	x, y := stem(a.Nick), stem(b.Nick)
	if min(len(x), len(y)) < 3 {
		return false
	}
	return x == y && (host || user && recent) || host && user && (strings.HasPrefix(x, y) || strings.HasPrefix(y, x))
}

// SamePerson tells whether two nicks look like one person: the login decides when both have one.
func SamePerson(a, b Who, recent bool) bool {
	if a.Account != "" && b.Account != "" {
		return same(a.Account, b.Account)
	}
	return alike(a, b, recent)
}

// resembles recognizes somebody without an account who comes back under another nick.
// ponytail: a guess. Behind one webchat "bob2" can wake up as "bob"; the real bob takes the hero
// back by nick, and bob2 starts one of its own by repeating !lurk join.
func (p *Player) resembles(w Who) bool {
	recent := time.Since(time.Unix(p.Seen, 0)) < aliasFor
	return recent && same(p.Last, w.Nick) ||
		alike(Who{Nick: p.Nick, User: p.User, Host: p.Host}, w, recent) ||
		alike(Who{Nick: p.Last, User: p.User, Host: p.Host}, w, recent)
}

// settle notes who somebody in the channel is and gives them the hero they have the best claim to.
// It reports whether they start to play one now.
func (g *Game) settle(w Who) bool {
	key := ircfold.Nick(w.Nick)
	g.who[key] = w
	cur := g.online[key]
	if cur != nil && foreign(cur, w) {
		g.logout(w.Nick)
		cur = nil
	}
	best, top := cur, stranger
	if cur != nil {
		top = max(cur.hold, evidence(cur, w))
	}
	for _, p := range g.players {
		e := evidence(p, w)
		if p == cur || e == stranger || e < top || p.as != "" && e <= p.hold {
			continue
		}
		if e == top && (best == cur || cmp.Or(cmp.Compare(p.Seen, best.Seen), strings.Compare(best.Nick, p.Nick)) <= 0) {
			continue
		}
		best, top = p, e
	}
	if best == nil {
		return false
	}
	if best != cur {
		for _, p := range []*Player{cur, best} {
			if p != nil && p.as != "" {
				g.logout(p.as)
			}
		}
		g.login(best, w.Nick)
	}
	best.hold = top
	if w.Host != "" {
		best.User, best.Host = w.User, w.Host
	}
	if w.Account != "" && best.Account == "" && top >= ownNick {
		best.Account = w.Account
		g.changed = true
	}
	return best != cur
}

// Identify adds what the server says later about somebody in the channel: a WHO reply, a login, a
// new host. It reports whether they start to play a hero.
func (g *Game) Identify(w Who) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	old, here := g.who[ircfold.Nick(w.Nick)]
	if !here {
		return false
	}
	w.Account = cmp.Or(w.Account, old.Account) // logged out: still the same person
	if !g.settle(w) {
		return false
	}
	g.welcomeBack(w.Nick)
	return true
}

// welcomeBack tells who somebody plays when their nick doesn't, or after a long absence.
func (g *Game) welcomeBack(nick string) {
	p := g.online[ircfold.Nick(nick)]
	switch {
	case !same(p.Nick, nick):
		g.say("", fmt.Sprintf("%s%s is back as %s, level %s in %s.", badge("◆ RETURN", teal), title(p), bold(nick), bold(p.Level+1), g.dur(p.TTL)))
	case time.Since(time.Unix(p.Seen, 0)) > backAfter:
		g.say("", fmt.Sprintf("%s%s is back, level %s in %s.", badge("◆ RETURN", teal), title(p), bold(p.Level+1), g.dur(p.TTL)))
	}
}

// ghost returns the hero that w would play if an older connection, not gone yet, didn't.
func (g *Game) ghost(w Who) (hero *Player) {
	top := stranger
	for _, p := range g.roster() {
		if e := evidence(p, w); e > top {
			hero, top = p, e
		}
	}
	return hero
}

// heir returns the nick of an idle member of the channel with the best claim to p, whose player is
// leaving: usually the same person, reconnected before the old connection timed out.
func (g *Game) heir(p *Player) (nick string) {
	top := stranger
	for key, w := range g.who {
		if e := evidence(p, w); g.online[key] == nil && (e > top || e == top && e > stranger && w.Nick < nick) {
			nick, top = w.Nick, e
		}
	}
	return nick
}
