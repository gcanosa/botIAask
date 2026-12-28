// Package lurkquest is an idle RPG for one IRC channel: heroes level up by staying connected and
// quiet; talking, leaving and changing nick push the next level away. A Game knows nothing about
// IRC connections: the irc package feeds it joins, parts and lines, calls Tick, and sends what
// Take returns.
package lurkquest

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"botIAask/internal/ircfold"
	"botIAask/internal/ttlcache"
)

const (
	maxPlayers  = 500 // per channel
	maxClass    = 24  // runes
	maxOutbox   = 40  // pending lines; more than that is a flood, not a game
	maxNews     = 50  // channel lines kept for the dashboard
	maxFine     = 7 * 86400
	questLevel  = 5 // lowest level that is sent on quests
	backAfter   = time.Hour
	aliasFor    = 24 * time.Hour      // how long a hero is still known by the nick last played under
	forgetAfter = 30 * 24 * time.Hour // newcomers (below level 3) unseen this long are dropped
)

// Settings tune one channel's game. Speed, Penalty and Events are multipliers (1 = normal).
type Settings struct {
	Speed   float64       // how fast game time runs
	Penalty float64       // size of the fines, 0 = none
	Events  float64       // how often random events happen, 0 = never
	Board   time.Duration // scoreboard announcement interval, 0 = never
	How     string        // how to join, e.g. "/msg bot !lurk join <class>"
	Help    string        // how to get the rules, e.g. "/msg bot !lurk help"
	Greet   bool          // tell newcomers how to join (NOTICE, once a day)
}

// Line is one message to send: to the channel when To is empty, else a NOTICE to that nick.
type Line struct{ To, Text string }

// Item is what a hero wears in one slot; Relic marks the slot's named rarity.
type Item struct {
	Level int  `json:"l,omitempty"`
	Relic bool `json:"r,omitempty"`
}

// Player is one hero. Times are seconds of game time (real time x Settings.Speed), except Lurked.
type Player struct {
	Nick   string           `json:"nick"` // the nick it was created with: its owner
	Class  string           `json:"class"`
	Side   int              `json:"side,omitempty"` // 1 light, -1 shadow, 0 grey
	Level  int              `json:"level"`
	TTL    float64          `json:"ttl"` // left until the next level
	Lurked float64          `json:"lurked"`
	Wins   int              `json:"wins,omitempty"`
	Losses int              `json:"losses,omitempty"`
	Fines  float64          `json:"fines,omitempty"` // all fines so far
	Gear   [len(slots)]Item `json:"gear"`
	Seen   int64            `json:"seen"`
	Last   string           `json:"last,omitempty"` // nick last in use, to find the hero again after an outage

	// Who plays it, for somebody who comes back under another nick (who.go).
	Account string `json:"account,omitempty"` // services login
	User    string `json:"user,omitempty"`
	Host    string `json:"host,omitempty"`

	// For the feats (feats.go).
	Won      map[string]int64 `json:"won,omitempty"` // feat id -> when (unix)
	Quests   int              `json:"quests,omitempty"`
	Raids    int              `json:"raids,omitempty"`    // won
	Monsters int              `json:"monsters,omitempty"` // defeated
	Calm     float64          `json:"calm,omitempty"`     // real seconds lurked since the last slip
	Day      int64            `json:"day,omitempty"`      // last day here (days since 1970)
	Streak   int              `json:"streak,omitempty"`   // days in a row

	as    string  // nick in use in the channel now, "" = offline
	hold  int     // how sure it is that they own the hero (who.go)
	fined float64 // fines since the last tick, reported there in one notice
	why   string
	fresh []string // feats not announced yet
}

// Quest is a joint task: it succeeds when Left runs out before any of its heroes is fined.
type Quest struct {
	Heroes []string `json:"heroes"` // folded nicks (keys of Game.players)
	Goal   string   `json:"goal"`
	Left   float64  `json:"left"`
}

// Game is one channel's realm. All exported methods are safe for concurrent use and never block
// on I/O, so they can run on the IRC read loop.
type Game struct {
	mu      sync.Mutex
	set     Settings
	players map[string]*Player            // by folded Player.Nick
	online  map[string]*Player            // by folded Player.as
	who     map[string]Who                // everybody in the channel, by folded nick
	sure    *ttlcache.Cache[string, bool] // was told that a hero looks like theirs, by folded nick
	quest   *Quest
	today   int64 // last day the realm was alive, and the one before that (days since 1970)
	before  int64
	out     []Line
	news    []News // newest last; not saved
	changed bool
	toBoard time.Duration
	greeted *ttlcache.Cache[string, bool]
	rnd     *rand.Rand
}

type saved struct {
	Players map[string]*Player `json:"players"`
	Quest   *Quest             `json:"quest,omitempty"`
	Today   int64              `json:"today,omitempty"`
	Before  int64              `json:"before,omitempty"`
}

// Load rebuilds a game from State; empty data starts a new realm.
func Load(data []byte) (*Game, error) {
	var s saved
	if len(data) > 0 {
		if err := json.Unmarshal(data, &s); err != nil {
			return nil, fmt.Errorf("lurkquest: saved game: %w", err)
		}
	}
	g := &Game{
		set:     Settings{Speed: 1, Penalty: 1, Events: 1},
		players: map[string]*Player{},
		online:  map[string]*Player{},
		who:     map[string]Who{},
		sure:    &ttlcache.Cache[string, bool]{TTL: 10 * time.Minute, Max: 2048},
		quest:   s.Quest,
		today:   s.Today,
		before:  s.Before,
		greeted: &ttlcache.Cache[string, bool]{TTL: 24 * time.Hour, Max: 2048},
		rnd:     rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())), //nolint:gosec // dice, not secrets
	}
	for k, p := range s.Players {
		if p != nil {
			g.players[k] = p
		}
	}
	return g, nil
}

// State returns the game to store, or nil when nothing changed since the last call.
func (g *Game) State() ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.changed {
		return nil, nil
	}
	old := time.Now().Add(-forgetAfter).Unix()
	for k, p := range g.players {
		if p.as == "" && p.Level < 3 && p.Seen < old {
			delete(g.players, k)
		}
	}
	data, err := json.Marshal(saved{g.players, g.quest, g.today, g.before})
	if err == nil {
		g.changed = false
	}
	return data, err
}

// Unsaved makes the next State return the game again (a save failed).
func (g *Game) Unsaved() {
	g.mu.Lock()
	g.changed = true
	g.mu.Unlock()
}

// Configure applies new settings; levels, gear and progress carry over (TTLs are game time).
func (g *Game) Configure(s Settings) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s.Board != g.set.Board {
		g.toBoard = s.Board
	}
	g.set = s
}

// Take returns and clears the pending lines.
func (g *Game) Take() []Line {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := g.out
	g.out = nil
	return out
}

func (g *Game) say(to, text string) {
	g.changed = true
	if to == "" {
		g.news = append(g.news, News{time.Now().Unix(), text})
		g.news = g.news[max(len(g.news)-maxNews, 0):]
	}
	if len(g.out) < maxOutbox {
		g.out = append(g.out, Line{to, text})
	}
}

// need is the game time level takes to complete: 10 minutes, 15% more per level, and one more day
// per level from 50 on so that it stays reachable.
func need(level int) float64 {
	return 600*math.Pow(1.15, float64(min(level, 50))) + 86400*float64(max(level-50, 0))
}

func (p *Player) power() float64 {
	n := 1 + p.Level + p.gear()
	return float64(n) * (1 + 0.1*float64(p.Side))
}

func (p *Player) gear() (sum int) {
	for _, it := range p.Gear {
		sum += it.Level
	}
	return sum
}

// roster returns the online heroes in a stable order.
func (g *Game) roster() []*Player {
	return ranked(g.online)
}

// ranked sorts best first: highest level, then closest to the next one.
func ranked(m map[string]*Player) []*Player {
	out := make([]*Player, 0, len(m))
	for _, p := range m {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *Player) int {
		return cmp.Or(cmp.Compare(b.Level, a.Level), cmp.Compare(a.TTL, b.TTL), strings.Compare(a.Nick, b.Nick))
	})
	return out
}

// ---- presence ----

func (g *Game) login(p *Player, nick string) {
	p.as, p.Last = nick, nick
	g.online[ircfold.Nick(nick)] = p
	g.changed = true
}

// logout takes the hero using nick offline and returns it, nil if there is none.
func (g *Game) logout(nick string) *Player {
	key := ircfold.Nick(nick)
	p := g.online[key]
	if p != nil {
		p.as, p.fined, p.hold = "", 0, stranger
		delete(g.online, key)
		g.changed = true
	}
	return p
}

// Present matches the realm with the channel's full member list (the bot just joined, or the
// game was just switched on). Nobody is fined for what happened while the bot was not looking.
func (g *Game) Present(nicks []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	here := map[string]bool{}
	for _, n := range nicks {
		here[ircfold.Nick(n)] = true
	}
	for key, p := range g.online {
		if !here[key] {
			g.logout(p.as)
		}
	}
	clear(g.who)
	woke := false
	for _, n := range nicks {
		woke = g.settle(Who{Nick: n}) || woke
	}
	if woke {
		g.dawn()
	}
}

// Dawn says again that the game is on: the channel could not hear the bot until now.
func (g *Game) Dawn() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.online) > 0 {
		g.dawn()
	}
}

func (g *Game) dawn() {
	lead := ranked(g.players)[0]
	text := fmt.Sprintf("%sThe realm awakes with %s lurking. %s leads at level %s.",
		badge("☼ DAWN", yellow), plural(len(g.online), "hero", "heroes"), title(lead), bold(lead.Level))
	if q := g.quest; q != nil {
		text += fmt.Sprintf(" The quest to %s goes on: %s left.", q.Goal, bold(g.dur(q.Left)))
	}
	g.say("", text)
}

// Gone takes everybody offline without fines: the bot itself left or lost the connection.
func (g *Game) Gone() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, p := range g.roster() {
		g.logout(p.as)
	}
	clear(g.who)
	g.out = nil
}

// Arrive handles a JOIN. It reports whether w is a hero who is now playing.
func (g *Game) Arrive(w Who) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.settle(w) {
		g.welcomeBack(w.Nick)
		return true
	}
	key := ircfold.Nick(w.Nick)
	if _, done := g.greeted.Get(key); g.set.Greet && !done && len(g.out) < 10 && g.ghost(w) == nil {
		g.greeted.Put(key, true)
		g.say(w.Nick, fmt.Sprintf("%sWelcome! This channel is an idle RPG: the less you say, the stronger you get. Start with %s · Rules: %s",
			badge("⚔ LURKQUEST", yellow), bold(g.set.How), bold(g.set.Help)))
	}
	return false
}

// Ways to leave a channel, with the base fine of each.
const (
	Part  = 180
	Quit  = 20
	Kick  = 250
	Split = 0 // netsplit: not the hero's fault
)

// Leave handles PART, QUIT and KICK. It returns the nick that plays the hero from now on, if its
// player is already back on a new connection.
func (g *Game) Leave(nick string, how int) (heir string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := ircfold.Nick(nick)
	delete(g.who, key)
	p := g.online[key]
	if p == nil {
		return ""
	}
	p.Seen = time.Now().Unix()
	if how == Split {
		g.grant(p, "split")
	}
	g.slip(p, float64(how), "leaving")
	g.logout(nick)
	heir = g.heir(p)
	if heir == "" || !g.settle(g.who[ircfold.Nick(heir)]) {
		return ""
	}
	g.welcomeBack(heir)
	return heir
}

// Rename follows a nick change: a hero keeps playing under the new nick, for a fine unless that is
// its own nick, and somebody who takes the nick of an offline hero becomes that hero. It reports
// whether the latter happened.
func (g *Game) Rename(from, to string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := ircfold.Nick(from)
	w := g.who[key]
	w.Nick = to
	delete(g.who, key)
	if p := g.online[key]; p != nil {
		delete(g.online, key)
		g.login(p, to)
		if !same(p.Nick, to) {
			g.slip(p, 30, "changing nick")
		}
	}
	return g.settle(w)
}

// Talk fines nick for a line said in the channel, by its length.
func (g *Game) Talk(nick, text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if p := g.online[ircfold.Nick(nick)]; p != nil {
		g.slip(p, float64(len([]rune(text))), "talking")
	}
}

// slip is a fine for something p did, which also ends its silence.
func (g *Game) slip(p *Player, base float64, why string) {
	if base > 0 {
		p.Calm = 0
	}
	g.fine(p, base, why)
}

// fine pushes p's next level away by base seconds, more at higher levels, and fails its quest.
func (g *Game) fine(p *Player, base float64, why string) {
	base *= g.set.Penalty
	if base <= 0 {
		return
	}
	g.changed = true
	amount := min(base*math.Pow(1.13, float64(p.Level)), maxFine)
	p.TTL += amount
	p.fined += amount
	p.Fines += amount
	p.why = why
	if q := g.quest; q != nil && slices.Contains(q.Heroes, ircfold.Nick(p.Nick)) {
		g.quest = nil
		g.grant(p, "culprit")
		g.say("", fmt.Sprintf("%s%s broke the silence by %s and the quest to %s is lost. The whole realm pays for it.",
			badge("✖ QUEST FAILED", red), name(p), why, q.Goal))
		for _, o := range g.roster() {
			g.fine(o, 15, "the failed quest")
		}
	}
}

// ---- time ----

// Tick advances the game by the real time elapsed since the last call.
func (g *Game) Tick(elapsed time.Duration, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.online) == 0 || elapsed <= 0 {
		return
	}
	g.changed = true
	dt := elapsed.Seconds() * g.set.Speed
	heroes := g.roster()
	for _, p := range heroes {
		p.Seen = now.Unix()
		p.Lurked += elapsed.Seconds()
		p.Calm += elapsed.Seconds()
		g.attend(p, now)
		p.TTL -= dt
	}
	for _, p := range heroes {
		for p.TTL <= 0 {
			g.levelUp(p)
		}
		if p.fined > 0 {
			g.say(p.as, fmt.Sprintf("%s%s for %s. Level %d in %s.", badge("✖ FINE", red),
				paint(red, "+"+g.dur(p.fined)), p.why, p.Level+1, g.dur(p.TTL)))
			p.fined = 0
		}
	}
	if q := g.quest; q != nil {
		if q.Left -= dt; q.Left <= 0 {
			g.finishQuest(q)
		}
	}
	// ponytail: crowds above 30 don't add events, so a big channel stays readable
	for _, e := range events {
		if g.rnd.Float64() < e.perDay*g.set.Events*float64(min(len(g.online), 30))*dt/86400 {
			_ = e.run(g) // an event that can't happen now just doesn't
		}
	}
	g.award(heroes)
	if g.set.Board > 0 {
		if g.toBoard -= elapsed; g.toBoard <= 0 {
			g.toBoard = g.set.Board
			for _, l := range g.top(5) { // not say: the dashboard has its own scoreboard
				g.out = append(g.out, Line{"", l})
			}
		}
	}
}

func (g *Game) levelUp(p *Player) {
	p.Level++
	p.TTL += need(p.Level)
	text := fmt.Sprintf("%s%s reached level %s! Level %d in %s.", badge("▲ LEVEL UP", green), title(p), bold(p.Level), p.Level+1, g.dur(p.TTL))
	if loot := g.findItem(p); loot != "" {
		text += " " + loot
	}
	g.say("", text)
	if p.Level >= 10 || g.rnd.IntN(2) == 0 {
		g.fight(p, g.rival(p))
	}
}

// findItem rolls for loot and puts it on when it beats what p wears; "" when it doesn't.
func (g *Game) findItem(p *Player) string {
	slot := g.rnd.IntN(len(slots))
	r := g.rnd.Float64()
	it := Item{Level: 1 + int(1.5*float64(p.Level)*r*r)} // low rolls are common
	if p.Level >= 20 && g.rnd.IntN(30) == 0 {
		it = Item{Level: p.Level + 10 + g.rnd.IntN(20), Relic: true}
	}
	old := p.Gear[slot]
	if it.Level <= old.Level {
		return ""
	}
	p.Gear[slot] = it
	if it.Relic {
		return fmt.Sprintf("A relic! They now carry the %s (was %d).", it.in(slot), old.Level)
	}
	return fmt.Sprintf("Loot: %s (was %d).", it.in(slot), old.Level)
}

// shift moves p's next level by pct percent of the time left and returns how much that is.
func (g *Game) shift(p *Player, pct float64) string {
	d := max(p.TTL, 0) * pct / 100
	p.TTL += d
	return g.dur(math.Abs(d))
}

// rival picks another online hero, nil if p is alone.
func (g *Game) rival(p *Player) *Player {
	others := slices.DeleteFunc(g.roster(), func(o *Player) bool { return o == p })
	if len(others) == 0 {
		return nil
	}
	return others[g.rnd.IntN(len(others))]
}

func (g *Game) between(lo, hi float64) float64 { return lo + g.rnd.Float64()*(hi-lo) }

// fight lets p attack foe, or a monster when foe is nil. Only the attacker's clock is at stake,
// unless the blow is critical.
func (g *Game) fight(p, foe *Player) {
	who, power, win, lose, kind := "", 0.0, 10.0, 6.0, "☠ MONSTER"
	if foe != nil {
		who, power, kind = name(foe), foe.power(), "⚔ DUEL"
		win, lose = float64(min(5+foe.Level/5, 25)), float64(min(4+foe.Level/8, 15))
	} else {
		who, power = bold(pick(g, monsters)), p.power()*g.between(0.6, 1.4)
	}
	roll, foeRoll := g.between(0, p.power()), g.between(0, power)
	head := fmt.Sprintf("%s%s [%.0f/%.0f] ", badge(kind, purple), name(p), roll, p.power())
	vs := fmt.Sprintf("%s [%.0f/%.0f]", who, foeRoll, power)
	if roll < foeRoll {
		p.Losses++
		if foe != nil {
			foe.Wins++
		}
		g.say("", fmt.Sprintf("%sattacks %s and loses: level %d is %s further away.", head, vs, p.Level+1, paint(red, g.shift(p, lose))))
		return
	}
	p.Wins++
	text := fmt.Sprintf("%sdefeats %s: level %d is %s closer.", head, vs, p.Level+1, paint(green, g.shift(p, -win)))
	if foe == nil {
		p.Monsters++
	} else {
		foe.Losses++
		if foe.Level >= p.Level+10 {
			g.grant(p, "upset")
		}
		slot := g.rnd.IntN(len(slots))
		mine, theirs := &p.Gear[slot], &foe.Gear[slot]
		switch {
		case g.rnd.IntN(100) < 3-2*p.Side: // the shadow strikes harder
			g.grant(p, "crit")
			text += fmt.Sprintf(" Critical hit! %s falls back %s.", name(foe), paint(red, g.shift(foe, g.between(5, 20))))
		case p.Level >= 10 && theirs.Level > mine.Level && g.rnd.IntN(20) == 0:
			*mine, *theirs = *theirs, *mine
			text += fmt.Sprintf(" The spoils: %s!", mine.in(slot))
		}
	}
	g.say("", text)
}

// ---- random events ----

type event struct {
	name   string
	perDay float64           // per online hero and game day
	help   string            // for players; the percentages are those used by run
	run    func(*Game) error // says why when it can't happen now
}

var errAlone = errors.New("not enough heroes online")

var events = []event{
	{"blessing", 0.6, "good luck for one hero, next level 5-12% closer", func(g *Game) error {
		return g.omen("☘ BLESSING", green, blessings, -g.between(5, 12))
	}},
	{"curse", 0.4, "bad luck for one hero, next level 5-12% further away", func(g *Game) error {
		return g.omen("☄ CURSE", red, curses, g.between(5, 12))
	}},
	{"fate", 0.1, "rare and big: 10-60% closer, or one time in five 10-50% further away", (*Game).fate},
	{"duel", 0.5, "one hero attacks another: 5-25% closer when it wins, 4-15% further away when it loses", func(g *Game) error {
		p := g.anyone()
		if p == nil || g.rival(p) == nil {
			return errAlone
		}
		g.fight(p, g.rival(p))
		return nil
	}},
	{"monster", 0.3, "one hero fights a creature: 10% closer when it wins, 6% further away when it loses", func(g *Game) error {
		p := g.anyone()
		if p == nil {
			return errAlone
		}
		g.fight(p, nil)
		return nil
	}},
	{"raid", 0.15, "two teams of 2-3 heroes fight: winners 15% closer, losers 8% further away", (*Game).raid},
	{"side", 0.3, "the light helps its heroes by 5-10%; the shadow lets its own swap for better gear, or makes them pay 1-5%", (*Game).sides},
	{"quest", 0.2, "2-4 heroes of level 5 or more must keep silent until the time is up: 20% closer. If one of them is fined, everybody online pays", (*Game).startQuest},
}

// EventNames lists what Trigger accepts.
func EventNames() []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.name
	}
	return out
}

// Trigger makes a random event happen now.
func (g *Game) Trigger(what string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, e := range events {
		if strings.EqualFold(e.name, what) {
			return e.run(g)
		}
	}
	return errors.New("unknown event, one of: " + strings.Join(EventNames(), ", "))
}

func (g *Game) anyone() *Player {
	heroes := g.roster()
	if len(heroes) == 0 {
		return nil
	}
	return heroes[g.rnd.IntN(len(heroes))]
}

// omen moves one hero's clock by pct percent, told with one of texts.
func (g *Game) omen(kind, color string, texts []string, pct float64) error {
	p := g.anyone()
	if p == nil {
		return errAlone
	}
	where := "closer"
	if pct > 0 {
		where = "further away"
	}
	g.say("", fmt.Sprintf("%s%s %s Level %d is %s %s.", badge(kind, color), name(p), pick(g, texts), p.Level+1, paint(color, g.shift(p, pct)), where))
	return nil
}

func (g *Game) fate() error {
	if g.rnd.IntN(5) == 0 {
		return g.omen("♆ FATE", red, dooms, g.between(10, 50))
	}
	return g.omen("♆ FATE", green, wonders, -g.between(10, 60))
}

func (g *Game) raid() error {
	heroes := g.roster()
	size := min(len(heroes)/2, 3)
	if size < 2 {
		return errAlone
	}
	g.rnd.Shuffle(len(heroes), func(i, j int) { heroes[i], heroes[j] = heroes[j], heroes[i] })
	a, b := heroes[:size], heroes[size:2*size]
	sum := func(team []*Player) (s float64) {
		for _, p := range team {
			s += p.power()
		}
		return s
	}
	if g.between(0, sum(a)) < g.between(0, sum(b)) {
		a, b = b, a
	}
	for _, p := range a {
		p.Wins++
		p.Raids++
		g.shift(p, -15)
	}
	for _, p := range b {
		p.Losses++
		g.shift(p, 8)
	}
	g.say("", fmt.Sprintf("%s%s storm the camp of %s and win: 15%% closer to their next level, the losers fall back 8%%.",
		badge("⚑ RAID", purple), names(a), names(b)))
	return nil
}

// sides gives the light and the shadow their own luck; grey heroes are left alone.
func (g *Game) sides() error {
	heroes := slices.DeleteFunc(g.roster(), func(p *Player) bool { return p.Side == 0 })
	if len(heroes) == 0 {
		return errors.New("everyone online is grey")
	}
	p := heroes[g.rnd.IntN(len(heroes))]
	if p.Side > 0 {
		g.say("", fmt.Sprintf("%sThe light shines on %s: level %d is %s closer.", badge("☀ LIGHT", yellow), name(p), p.Level+1, paint(green, g.shift(p, -g.between(5, 10)))))
		return nil
	}
	slot := g.rnd.IntN(len(slots))
	if foe := g.rival(p); foe != nil && foe.Gear[slot].Level > p.Gear[slot].Level {
		p.Gear[slot], foe.Gear[slot] = foe.Gear[slot], p.Gear[slot]
		g.grant(p, "thief")
		g.say("", fmt.Sprintf("%s%s sneaks past %s and swaps gear in the dark: %s is theirs now.", badge("☾ SHADOW", grey), name(p), name(foe), p.Gear[slot].in(slot)))
		return nil
	}
	g.say("", fmt.Sprintf("%sThe shadow asks %s for its price: level %d is %s further away.", badge("☾ SHADOW", grey), name(p), p.Level+1, paint(red, g.shift(p, g.between(1, 5)))))
	return nil
}

func (g *Game) startQuest() error {
	if g.quest != nil {
		return errors.New("a quest is already running")
	}
	heroes := slices.DeleteFunc(g.roster(), func(p *Player) bool { return p.Level < questLevel })
	if len(heroes) < 2 {
		return fmt.Errorf("a quest needs 2 online heroes of level %d or more", questLevel)
	}
	g.rnd.Shuffle(len(heroes), func(i, j int) { heroes[i], heroes[j] = heroes[j], heroes[i] })
	heroes = heroes[:min(len(heroes), 4)]
	q := &Quest{Goal: pick(g, quests), Left: g.between(2, 5) * 3600}
	for _, p := range heroes {
		q.Heroes = append(q.Heroes, ircfold.Nick(p.Nick))
	}
	g.quest = q
	g.say("", fmt.Sprintf("%s%s set out to %s. They must keep silent for %s, or the whole realm pays.",
		badge("✦ QUEST", teal), names(heroes), q.Goal, bold(g.dur(q.Left))))
	return nil
}

func (g *Game) questers(q *Quest) (out []*Player) {
	for _, k := range q.Heroes {
		if p := g.players[k]; p != nil {
			out = append(out, p)
		}
	}
	return out
}

func (g *Game) finishQuest(q *Quest) {
	g.quest = nil
	heroes := slices.DeleteFunc(g.questers(q), func(p *Player) bool { return p.as == "" })
	if len(heroes) == 0 {
		return
	}
	for _, p := range heroes {
		p.Quests++
		g.shift(p, -20)
	}
	g.say("", fmt.Sprintf("%s%s did it: they managed to %s! 20%% closer to their next level.", badge("✦ QUEST DONE", teal), names(heroes), q.Goal))
}

// ---- commands ----

// Join creates nick's hero (or brings it back online). The error is the reply to the user.
func (g *Game) Join(nick, class string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := ircfold.Nick(nick)
	w := g.who[key]
	w.Nick = nick
	if g.settle(w) {
		return nil
	}
	cur := g.online[key]
	if cur != nil && cur.hold > resembles {
		return fmt.Errorf("you already play as %s", title(cur))
	}
	if p := g.players[key]; p != nil {
		if foreign(p, w) {
			return fmt.Errorf("the hero %s belongs to another login, take another nick", p.Nick)
		}
		return fmt.Errorf("the hero %s is being played by %s", p.Nick, p.as)
	}
	if p := cmp.Or(cur, g.ghost(w)); p != nil {
		_, sure := g.sure.Get(key)
		g.sure.Put(key, true)
		switch {
		case evidence(p, w) >= ownAccount:
			return fmt.Errorf("your hero %s is still played by %s, it comes to you when they leave", p.Nick, p.as)
		case !sure && p == cur:
			return fmt.Errorf("you already play as %s. Not yours? Repeat the command to start your own hero", title(p))
		case !sure:
			return fmt.Errorf("%s looks like you, and comes to you when %s leaves. Not yours? Repeat the command to start your own hero", title(p), p.as)
		}
	}
	class = cleanClass(class)
	if class == "" {
		return errors.New("choose a class, any words you like, e.g. \"Silent Wizard\"")
	}
	if len(g.players) >= maxPlayers {
		return errors.New("the realm is full")
	}
	p := &Player{Nick: nick, Class: class, TTL: need(0), Seen: time.Now().Unix()}
	g.players[key] = p
	if cur != nil {
		g.logout(nick)
	}
	g.settle(w)
	g.say("", fmt.Sprintf("%s%s enters the realm! Level 1 in %s, if they can keep quiet.", badge("★ NEW HERO", yellow), title(p), g.dur(p.TTL)))
	return nil
}

func cleanClass(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) || unicode.IsSpace(r) {
			return r
		}
		return -1
	}, s)
	r := []rune(strings.Join(strings.Fields(s), " "))
	return strings.TrimSpace(string(r[:min(len(r), maxClass)]))
}

// SetSide moves nick's hero to "light", "grey" or "shadow".
func (g *Game) SetSide(nick, side string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.online[ircfold.Nick(nick)]
	if p == nil {
		return "", errNoHero
	}
	i := slices.Index(sideNames, strings.ToLower(side))
	if i < 0 {
		return "", errors.New("choose light (+10% power, few critical hits), grey, or shadow (-10% power, more critical hits, steals gear)")
	}
	p.Side = i - 1
	g.changed = true
	return fmt.Sprintf("%s now walks the %s path.", name(p), sideNames[i]), nil
}

var errNoHero = errors.New("no such hero in this realm")

// find returns the hero nick plays right now, else the one that nick owns.
func (g *Game) find(nick string) *Player {
	key := ircfold.Nick(nick)
	if p := g.online[key]; p != nil {
		return p
	}
	return g.players[key]
}

// Remove deletes nick's hero.
func (g *Game) Remove(nick string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.players[ircfold.Nick(nick)]
	if p == nil {
		return errNoHero
	}
	if p.as != "" {
		g.logout(p.as)
	}
	delete(g.players, ircfold.Nick(p.Nick))
	if g.quest != nil && slices.Contains(g.quest.Heroes, ircfold.Nick(p.Nick)) {
		g.quest = nil
	}
	g.changed = true
	return nil
}

// Reset wipes the realm.
func (g *Game) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.players)
	clear(g.online)
	g.quest, g.out, g.news, g.changed = nil, nil, nil, true
}

// Playing returns the current nicks of the online heroes.
func (g *Game) Playing() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, p := range g.roster() {
		out = append(out, p.as)
	}
	return out
}
