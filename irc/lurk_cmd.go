package irc

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"botIAask/config"
	"botIAask/internal/guard"
	"botIAask/internal/ircfold"
	"botIAask/lurkquest"

	"github.com/ergochat/irc-go/ircmsg"
)

const (
	lurkTick     = 5 * time.Second
	lurkSave     = 30 * time.Second
	lurkUpkeep   = 10 * time.Minute // how often the topic and +mnt are put back
	lurkCrown    = time.Minute      // shortest time between topics for a new leader
	lurkVoices   = 3                // nicks per MODE line: the most every server accepts
	lurkChanMode = "+mnt"
	lurkWhoToken = "77" // marks our WHOX replies
)

// lurkOpsGrace is how long services get to op the bot before it asks for it in the channel.
var lurkOpsGrace = 30 * time.Second

// splitQuit matches the QUIT text of a netsplit: two server names, nothing else.
var splitQuit = regexp.MustCompile(`^\S+\.\S+ \S+\.\S+$`)

// lurkRun is one channel's running game on one connection. The game itself lives on the Bot
// (lurkGame), so a reconnect or a pause keeps it in memory.
type lurkRun struct {
	channel string
	game    *lurkquest.Game
	wake    chan struct{} // something to send now
	stop    chan struct{}

	mu       sync.Mutex
	guest    bool     // config: leave the channel's modes, topic and other commands alone
	resync   bool     // (re)joined or opped: set modes, voice everyone, check the topic
	voice    []string // nicks waiting for +v
	opless   bool     // the server said the bot is not an operator (482)
	muted    bool     // the server refused a line to the channel (404): +m and no ops
	asked    string   // last topic sent; without ops the server refuses it
	topic    string   // last topic the server confirmed, or found already right
	badTopic bool     // somebody else changed it
	leader   string   // in the last topic sent
	nextLead time.Time
	unknown  bool // just (re)joined: ask who is who
	nextWho  time.Time
	nextKeep time.Time
}

func (r *lurkRun) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// SetGamesStore enables channel games (data/games.db). Call before Start.
func (b *Bot) SetGamesStore(s *lurkquest.Store) { b.gamesStore = s }

// gameKey names one game: lower-case network, folded channel.
type gameKey struct{ network, channel string }

// lurkGame returns the channel's game, loading it on first use.
func (b *Bot) lurkGame(network, channel string) (*lurkquest.Game, error) {
	if b.gamesStore == nil {
		return nil, errors.New("the games database is not available")
	}
	b.gamesMu.Lock()
	defer b.gamesMu.Unlock()
	key := gameKey{strings.ToLower(network), ircfold.Nick(channel)}
	if g := b.games[key]; g != nil {
		return g, nil
	}
	g, err := b.gamesStore.Load(network, channel)
	if err != nil {
		return nil, err
	}
	if b.games == nil {
		b.games = map[gameKey]*lurkquest.Game{}
	}
	b.games[key] = g
	return g, nil
}

func (b *Bot) lurkSettings(nc config.IRCNetworkConfig, c config.ChannelGame) lurkquest.Settings {
	c = c.Resolved()
	return lurkquest.Settings{
		Speed:   float64(c.Speed) / 100,
		Penalty: float64(c.Penalty) / 100,
		Events:  float64(c.Events) / 100,
		Board:   time.Duration(c.Board) * time.Hour,
		How:     fmt.Sprintf("/msg %s %slurk join <class>", nc.Nickname, b.pfx()),
		Help:    fmt.Sprintf("/msg %s %slurk help", nc.Nickname, b.pfx()),
		Greet:   !c.Guest,
	}
}

// GameState is a channel game as the dashboard shows it.
type GameState struct {
	Running bool `json:"running"`
	NoOps   bool `json:"no_ops"` // it should own the channel but is not an operator there
	lurkquest.Realm
}

// configuredGame returns the game of a channel in the config, running or paused.
func (b *Bot) configuredGame(network, channel string) (*lurkquest.Game, error) {
	nc, _ := config.FindIRCNetworkByName(b.getCfg().IRC.Networks, network)
	i := slices.IndexFunc(nc.Games, func(g config.ChannelGame) bool { return strings.EqualFold(g.Channel, channel) })
	if i < 0 {
		return nil, fmt.Errorf("no game in %s on %s", channel, network)
	}
	g, err := b.lurkGame(network, channel)
	if err == nil {
		g.Configure(b.lurkSettings(nc, nc.Games[i])) // a paused or offline game has no run to do it
	}
	return g, err
}

// lurkRun returns the game of a channel the bot is in right now, nil if it is not being played.
func (b *Bot) lurkRun(network, channel string) *lurkRun {
	if n := b.network(network); n != nil && n.memberCount(channel) > 0 {
		return n.lurk(channel)
	}
	return nil
}

// GameState returns the realm of a configured game.
func (b *Bot) GameState(network, channel string) (GameState, error) {
	g, err := b.configuredGame(network, channel)
	if err != nil {
		return GameState{}, err
	}
	s := GameState{Realm: g.Realm()}
	if run := b.lurkRun(network, channel); run != nil {
		run.mu.Lock()
		s.Running, s.NoOps = true, run.opless && !run.guest
		run.mu.Unlock()
	}
	return s, nil
}

// EditGame applies an admin's change to a configured game, saves it and sends what it announced.
func (b *Bot) EditGame(network, channel string, change func(*lurkquest.Game) error) error {
	g, err := b.configuredGame(network, channel)
	if err != nil {
		return err
	}
	if err := change(g); err != nil {
		return err
	}
	if run := b.lurkRun(network, channel); run != nil {
		run.poke()
	}
	return b.gamesStore.Save(network, channel, g)
}

// SaveGames stores every game in memory; call it before the process exits.
func (b *Bot) SaveGames() {
	b.gamesMu.Lock()
	defer b.gamesMu.Unlock()
	for key, g := range b.games {
		if err := b.gamesStore.Save(key.network, key.channel, g); err != nil {
			log.Printf("irc[%s]: LurkQuest on %s: save: %v", key.network, key.channel, err)
		}
	}
}

// syncGames makes the running games match this network's config: paused or removed ones stop, new
// ones start, changed settings apply in place. joined is a channel the bot just (re)joined (366),
// or "".
func (b *ircNetwork) syncGames(joined string) {
	nc := b.netCfg()
	want, err := config.NormalizeGames(nc.Games)
	if err != nil {
		log.Printf("irc[%s]: games config ignored: %v", b.name, err)
	}
	var freed []string // channels the game no longer owns: MODE lines are paced, so after the lock
	defer func() {
		for _, c := range freed {
			b.unmoderate(c)
		}
	}()
	b.lurksMu.Lock()
	defer b.lurksMu.Unlock()
	keep := map[string]bool{}
	for _, c := range want {
		if c.Paused {
			continue
		}
		key := ircfold.Nick(c.Channel)
		run := b.lurks[key]
		fresh := run == nil
		if fresh {
			game, err := b.lurkGame(b.name, c.Channel)
			if err != nil {
				log.Printf("irc[%s]: LurkQuest on %s not started: %v", b.name, c.Channel, err)
				continue
			}
			run = &lurkRun{channel: c.Channel, game: game, guest: c.Guest, wake: make(chan struct{}, 1), stop: make(chan struct{})}
			if b.lurks == nil {
				b.lurks = map[string]*lurkRun{}
			}
			b.lurks[key] = run
		}
		keep[key] = true
		run.game.Configure(b.lurkSettings(nc, c))
		run.mu.Lock()
		tookOver, letGo := run.guest && !c.Guest, !run.guest && c.Guest
		run.guest = c.Guest
		if here := ircfold.Nick(joined) == key; here || fresh || tookOver {
			run.resync, run.unknown, run.opless, run.muted = true, true, false, false
			run.game.Present(slices.DeleteFunc(b.members(c.Channel), b.isSelf))
		}
		run.mu.Unlock()
		if letGo {
			freed = append(freed, c.Channel)
		}
		if fresh {
			guard.Go("lurkquest", func() { b.runLurk(run) })
		}
		run.poke()
	}
	for key, run := range b.lurks {
		if keep[key] {
			continue
		}
		delete(b.lurks, key)
		close(run.stop)
		run.game.Gone()
		if !run.isGuest() {
			freed = append(freed, run.channel)
		}
	}
}

// stopGames detaches this connection from its games before another one takes over: late events of
// the old connection must not touch them.
func (b *ircNetwork) stopGames() {
	b.lurksMu.Lock()
	defer b.lurksMu.Unlock()
	for key, run := range b.lurks {
		delete(b.lurks, key)
		close(run.stop)
		run.game.Gone()
	}
}

// gamesOffline takes all heroes offline, without fines, while the connection is down.
func (b *ircNetwork) gamesOffline() {
	for _, run := range b.lurkRuns() {
		run.game.Gone()
	}
}

func (r *lurkRun) isGuest() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.guest
}

// unmoderate lifts the game's +m so people can talk again, unless the flood guard wants it too.
func (b *ircNetwork) unmoderate(channel string) {
	if !slices.ContainsFunc(b.netCfg().Guard, func(g config.ChannelGuard) bool {
		return g.Moderate && strings.EqualFold(g.Channel, channel)
	}) {
		b.chanop("MODE", channel, "-m")
	}
}

// runLurk is the game's clock and its only sender, so slow (paced) output never holds up the IRC
// read loop.
func (b *ircNetwork) runLurk(run *lurkRun) {
	t := time.NewTicker(lurkTick)
	defer t.Stop()
	last := time.Now()
	saved := last
	save := func() {
		if err := b.gamesStore.Save(b.name, run.channel, run.game); err != nil {
			log.Printf("irc[%s]: LurkQuest on %s: save: %v", b.name, run.channel, err)
		}
	}
	defer save()
	for {
		select {
		case <-run.stop:
			return
		case <-b.quit:
			return
		case <-run.wake:
		case <-t.C:
		}
		now := time.Now()
		run.game.Tick(now.Sub(last), now)
		last = now
		b.flushLurk(run, now)
		if now.Sub(saved) >= lurkSave {
			save()
			saved = now
		}
	}
}

// flushLurk sends what the game has to say, after looking after the channel.
func (b *ircNetwork) flushLurk(run *lurkRun, now time.Time) {
	b.keepLurkChannel(run, now)
	b.askWho(run, now)
	for _, l := range run.game.Take() {
		if l.To == "" {
			b.sendPrivmsg(run.channel, b.sanitize(l.Text))
		} else {
			b.sendNotice(l.To, b.sanitize(l.Text))
		}
	}
}

// keepLurkChannel is the bot's control over a game channel: +mnt, +v for whoever plays, and the
// topic. The modes and a changed topic are put back every lurkUpkeep; a new leader is in the topic at
// once. Without ops it waits for them.
func (b *ircNetwork) keepLurkChannel(run *lurkRun, now time.Time) {
	want, leader := run.game.Topic()
	run.mu.Lock()
	if run.guest || run.opless || b.memberCount(run.channel) == 0 {
		run.mu.Unlock()
		return
	}
	voice := run.voice
	run.voice = nil
	upkeep := run.resync || !now.Before(run.nextKeep)
	crowned := leader != run.leader && !now.Before(run.nextLead)
	topic := (upkeep || crowned) && (run.badTopic || want != run.topic)
	if run.resync {
		voice = run.game.Playing()
	}
	if upkeep {
		run.resync, run.nextKeep = false, now.Add(lurkUpkeep)
	}
	if topic {
		run.asked, run.leader, run.nextLead = want, leader, now.Add(lurkCrown)
	}
	run.mu.Unlock()

	if upkeep {
		b.chanop("MODE", run.channel, lurkChanMode)
	}
	for nicks := range slices.Chunk(voice, lurkVoices) {
		b.chanop("MODE", run.channel, append([]string{"+" + strings.Repeat("v", len(nicks))}, nicks...)...)
	}
	if topic {
		b.chanop("TOPIC", run.channel, want)
	}
}

// askWho asks for the user, host and login of everybody in the channel: after joining it, and
// regularly on a network that has logins but doesn't tell about them itself.
func (b *ircNetwork) askWho(run *lurkRun, now time.Time) {
	if b.memberCount(run.channel) == 0 {
		return
	}
	caps := b.conn.AcknowledgedCaps()
	_, onJoin := caps["extended-join"]
	_, onLogin := caps["account-notify"]
	_, whox := b.conn.ISupport()["WHOX"]
	run.mu.Lock()
	ask := run.unknown || whox && !(onJoin && onLogin) && !now.Before(run.nextWho)
	if ask {
		run.unknown, run.nextWho = false, now.Add(lurkUpkeep)
	}
	run.mu.Unlock()
	switch {
	case ask && whox:
		b.chanop("WHO", run.channel, "%tcuhna,"+lurkWhoToken)
	case ask:
		b.chanop("WHO", run.channel)
	}
}

// lurk returns the running game of a channel, nil if there is none.
func (b *ircNetwork) lurk(channel string) *lurkRun {
	b.lurksMu.RLock()
	defer b.lurksMu.RUnlock()
	if len(b.lurks) == 0 {
		return nil
	}
	return b.lurks[ircfold.Nick(channel)]
}

func (b *ircNetwork) lurkRuns() []*lurkRun {
	b.lurksMu.RLock()
	defer b.lurksMu.RUnlock()
	out := make([]*lurkRun, 0, len(b.lurks))
	for _, r := range b.lurks {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *lurkRun) int { return strings.Compare(a.channel, b.channel) })
	return out
}

// ---- IRC events (called on the read loop: nothing here may block) ----

func (r *lurkRun) addVoice(nick string) {
	r.mu.Lock()
	if !r.guest && !r.opless { // getting control voices everyone (resync)
		r.voice = append(r.voice, nick)
	}
	r.mu.Unlock()
	r.poke()
}

// whoSent is the sender of a message. The login comes with every line (account-tag), or with a JOIN
// (extended-join) or ACCOUNT; "*" is none.
func whoSent(e ircmsg.Message) lurkquest.Who {
	nuh, _ := e.NUH()
	_, account := e.GetTag("account")
	switch {
	case e.Command == "JOIN" && len(e.Params) >= 3:
		account = e.Params[1]
	case e.Command == "ACCOUNT" && len(e.Params) >= 1:
		account = e.Params[0]
	}
	return lurkquest.Who{Nick: nuh.Name, User: nuh.User, Host: nuh.Host, Account: strings.TrimPrefix(account, "*")}
}

func (b *ircNetwork) lurkJoined(e ircmsg.Message) {
	run := b.lurk(e.Params[0])
	who := whoSent(e)
	if run == nil || b.isSelf(who.Nick) { // our own join is handled when the member list is in (366)
		return
	}
	if run.game.Arrive(who) {
		run.addVoice(who.Nick)
	} else { // their login may tell, where askWho has to ask for it; a wave of joins asks once
		run.mu.Lock()
		if soon := time.Now().Add(lurkSave); run.nextWho.After(soon) {
			run.nextWho = soon
		}
		run.mu.Unlock()
	}
	run.poke()
}

// lurkKnown passes on what the server says about somebody: a login (ACCOUNT), a new host (CHGHOST)
// or a WHO reply. channel is "" for all.
func (b *ircNetwork) lurkKnown(channel string, who lurkquest.Who) {
	if b.isSelf(who.Nick) {
		return
	}
	for _, run := range b.lurkRuns() {
		if (channel == "" || ircfold.Nick(run.channel) == ircfold.Nick(channel)) && run.game.Identify(who) {
			run.addVoice(who.Nick)
		}
	}
}

func (b *ircNetwork) lurkLeft(channel, nick string, how int) {
	run := b.lurk(channel)
	switch {
	case run == nil:
	case b.isSelf(nick):
		run.game.Gone()
	default:
		if heir := run.game.Leave(nick, how); heir != "" {
			run.addVoice(heir)
		}
		run.poke()
	}
}

func (b *ircNetwork) lurkQuit(channel, nick, reason string) {
	how := lurkquest.Quit
	if splitQuit.MatchString(reason) {
		how = lurkquest.Split
	}
	b.lurkLeft(channel, nick, how)
}

func (b *ircNetwork) lurkRenamed(channel, from, to string) {
	run := b.lurk(channel)
	if run == nil || b.isSelf(from) || b.isSelf(to) {
		return
	}
	if run.game.Rename(from, to) {
		run.addVoice(to)
	}
	run.poke()
}

// lurkSaid fines whoever talks in a game channel. It reports true when the line must go no
// further: in a channel the game owns, only game commands (and admins) are answered.
func (b *ircNetwork) lurkSaid(channel, nick, text string) bool {
	run := b.lurk(channel)
	if run == nil {
		return false
	}
	guest := run.isGuest()
	if word, ok := strings.CutPrefix(text, b.pfx()); ok {
		word, _, _ = strings.Cut(word, " ")
		b.loginsMu.RLock()
		admin := b.loggedInAdmins[adminSessionKey(b.name, nick)]
		b.loginsMu.RUnlock()
		if guest || admin || slices.Contains([]string{"lurk", "help", "admin"}, strings.ToLower(word)) {
			return false
		}
	}
	run.game.Talk(nick, text)
	return !guest
}

// lurkTopic notes the channel's topic: by is "" for the one found on joining (332).
func (b *ircNetwork) lurkTopic(channel, by, text string) {
	run := b.lurk(channel)
	if run == nil {
		return
	}
	right, _ := run.game.Topic()
	run.mu.Lock()
	if by != "" && b.isSelf(by) { // confirmed; the text may be cut to the server's length
		run.topic, run.badTopic = run.asked, false
		run.mu.Unlock()
		return
	}
	run.badTopic = text != right
	if !run.badTopic {
		run.topic = right
	}
	run.mu.Unlock()
}

// lurkOps reacts to losing (482) or getting operator status in a game channel.
func (b *ircNetwork) lurkOps(channel string, opped bool) {
	run := b.lurk(channel)
	if run == nil {
		return
	}
	run.mu.Lock()
	tell := !opped && !run.opless && !run.guest
	run.opless, run.resync = !opped, opped
	run.mu.Unlock()
	if tell {
		grace := lurkOpsGrace
		guard.Go("lurkquest ops", func() {
			time.Sleep(grace)
			running := b.lurk(channel) == run // before run.mu: syncGames locks them in this order
			run.mu.Lock()
			still, muted := running && run.opless && !run.guest, run.muted
			run.mu.Unlock()
			if !still {
				return
			}
			b.sendPrivmsg(run.channel, "LurkQuest needs operator status here to set the topic, +m and voices. Op me, or use "+b.pfx()+"game on guest=yes to play without it.")
			if muted {
				b.NotifyAdmins(fmt.Sprintf("LurkQuest: I have no ops in %s on %s and the channel is moderated, so nobody there can hear me. The game goes on; please op me.", run.channel, b.name))
			}
		})
	}
	run.poke()
}

// lurkMuted notes that the channel refused a line of ours (404). After a reconnect the channel is
// still +m and the bot not yet an operator.
func (b *ircNetwork) lurkMuted(channel string) {
	if run := b.lurk(channel); run != nil {
		run.mu.Lock()
		run.muted = true
		run.mu.Unlock()
	}
}

// lurkModes follows a mode change: a bot that could not be heard may be now, so it says that the
// game is on. If it is still muted, the next 404 says so.
func (b *ircNetwork) lurkModes(channel string) {
	run := b.lurk(channel)
	if run == nil {
		return
	}
	run.mu.Lock()
	was := run.muted
	run.muted = false
	run.mu.Unlock()
	if was {
		run.game.Dawn()
		run.poke()
	}
}

// ---- commands ----

// handleLurkCommand: !lurk [#chan] [join|top|gear|quest|side|help|<nick>].
func (b *ircNetwork) handleLurkCommand(target, sender string, args []string) {
	say := func(s string) { b.sendPrivmsg(target, b.sanitize(s)) }
	channel, rest, ok := channelArg(target, args)
	run := b.lurk(channel)
	if !ok { // private message without a channel: the game the sender is in, or the only one
		runs := b.lurkRuns()
		i := slices.IndexFunc(runs, func(r *lurkRun) bool { return b.inChannel(r.channel, sender) })
		if i < 0 && len(runs) == 1 {
			i = 0
		}
		if i >= 0 {
			run = runs[i]
		}
	}
	if run == nil {
		var where []string
		for _, r := range b.lurkRuns() {
			where = append(where, r.channel)
		}
		if len(where) == 0 {
			say("LurkQuest is not running on this network.")
		} else {
			say("LurkQuest is played in " + strings.Join(where, ", ") + ".")
		}
		return
	}
	reply := func(s string, err error) {
		if err != nil {
			s = fmt.Sprintf("@%s: %v.", sender, err)
		}
		say(s)
	}
	sub, arg := "", ""
	if len(rest) > 0 {
		sub, arg = strings.ToLower(rest[0]), strings.Join(rest[1:], " ")
	}
	who := sender
	if arg != "" {
		who = rest[1]
	}
	switch sub {
	case "join":
		if !b.inChannel(run.channel, sender) {
			say(fmt.Sprintf("@%s: join %s first, the game is played there.", sender, run.channel))
			return
		}
		if err := run.game.Join(sender, arg); err != nil {
			reply("", err)
			return
		}
		run.addVoice(sender)
		if !ircChannelTarget(target) {
			reply(run.game.Status(sender))
		}
	case "top":
		n := maxListLines
		if ircChannelTarget(target) {
			n /= 2
		}
		for _, l := range run.game.Top(n) {
			say(l)
		}
	case "gear":
		reply(run.game.Gear(who))
	case "badges", "achievements":
		lines, err := run.game.Badges(who, !ircChannelTarget(target)) // all of them only in private
		if err != nil {
			reply("", err)
		}
		for _, l := range lines {
			say(l)
		}
	case "quest":
		say(run.game.Quest())
	case "side":
		reply(run.game.SetSide(sender, arg))
	case "help":
		for _, l := range run.game.Rules(b.pfx()+"lurk", arg) {
			if arg != "" && ircChannelTarget(target) { // long: not for the whole channel
				b.sendNotice(sender, b.sanitize(l))
			} else {
				say(l)
			}
		}
	case "":
		s, err := run.game.Status(sender)
		if err != nil {
			err = fmt.Errorf("you have no hero yet, start with %slurk join <class> (%slurk help explains the game)", b.pfx(), b.pfx())
		}
		reply(s, err)
	default:
		reply(run.game.Status(rest[0]))
	}
}

// handleGameCommand: !game list | [#chan] on [setting=value ...] | off | event <name> | del <nick> |
// reset yes (admin session required, see bot.go).
func (b *ircNetwork) handleGameCommand(target string, args []string) {
	say := func(s string) { b.sendPrivmsg(target, b.sanitize(s)) }
	usage := fmt.Sprintf("Usage: %sgame list | [#chan] on [speed=100 penalty=100 events=100 board=%d guest=no] | off | event <%s> | del <nick> | reset yes",
		b.pfx(), config.GameDefaultBoard, strings.Join(lurkquest.EventNames(), "|"))
	if len(args) == 1 && strings.EqualFold(args[0], "list") {
		b.listGames(target)
		return
	}
	channel, rest, ok := channelArg(target, args)
	if !ok || len(rest) == 0 {
		say(usage)
		return
	}
	sub, rest := strings.ToLower(rest[0]), rest[1:]
	if sub == "on" || sub == "off" {
		c, err := b.switchGame(channel, sub == "on", rest)
		if err != nil {
			say("game: " + err.Error())
		} else if sub == "off" {
			say(fmt.Sprintf("LurkQuest is off in %s. Settings and progress are kept.", channel))
		} else {
			say(fmt.Sprintf("LurkQuest is on in %s: %s.", channel, describeGame(c)))
		}
		return
	}
	run := b.lurk(channel)
	if run == nil {
		say(fmt.Sprintf("LurkQuest is not running in %s.", channel))
		return
	}
	var err error
	done := ""
	switch {
	case sub == "event" && len(rest) == 1:
		err = run.game.Trigger(rest[0])
		run.poke()
	case sub == "del" && len(rest) == 1:
		err = run.game.Remove(rest[0])
		done = "Hero removed: " + rest[0]
	case sub == "reset" && len(rest) == 1 && strings.EqualFold(rest[0], "yes"):
		run.game.Reset()
		done = "The realm of " + channel + " starts over"
	default:
		say(usage)
		return
	}
	if err != nil {
		done = "game: " + err.Error()
	}
	if done != "" {
		say(done + ".")
	}
}

// switchGame turns the channel's game on (applying "name=value" settings) or off and saves it. A
// channel the bot is not in yet is added to the config, which joins it.
func (b *ircNetwork) switchGame(channel string, on bool, opts []string) (config.ChannelGame, error) {
	var entry config.ChannelGame
	err := b.editNetwork("!game", func(n *config.IRCNetworkConfig) error {
		i := slices.IndexFunc(n.Games, func(g config.ChannelGame) bool { return strings.EqualFold(g.Channel, channel) })
		if i < 0 {
			if !on {
				return fmt.Errorf("no game in %s", channel)
			}
			n.Games = append(n.Games, config.ChannelGame{Channel: channel})
			i = len(n.Games) - 1
		}
		n.Games[i].Paused = !on
		for _, o := range opts {
			if err := setGameOption(&n.Games[i], o); err != nil {
				return err
			}
		}
		entry = n.Games[i]
		if on {
			n.EnsureAutoJoin(channel)
		}
		var err error
		n.Games, err = config.NormalizeGames(n.Games)
		return err
	})
	return entry, err
}

func setGameOption(g *config.ChannelGame, opt string) error {
	name, value, _ := strings.Cut(strings.ToLower(opt), "=")
	if name == "guest" {
		if value != "yes" && value != "no" {
			return errors.New("guest is yes or no")
		}
		g.Guest = value == "yes"
		return nil
	}
	field := map[string]*int{"speed": &g.Speed, "penalty": &g.Penalty, "events": &g.Events, "board": &g.Board}[name]
	n, err := strconv.Atoi(strings.TrimSuffix(value, "%"))
	if field == nil || err != nil || n < 0 {
		return fmt.Errorf("%q: use speed, penalty, events or board = a number, or guest=yes|no", opt)
	}
	if n == 0 {
		n = -1 // off; in the config 0 means "default"
	}
	*field = n
	return nil
}

func describeGame(c config.ChannelGame) string {
	c = c.Resolved()
	s := fmt.Sprintf("speed %d%%, penalty %d%%, events %d%%, ", c.Speed, c.Penalty, c.Events)
	if c.Board > 0 {
		s += fmt.Sprintf("scoreboard every %dh, ", c.Board)
	} else {
		s += "no scoreboard, "
	}
	if c.Guest {
		return s + "guest (channel left alone)"
	}
	return s + "full channel control (needs ops)"
}

func (b *ircNetwork) listGames(target string) {
	games := b.netCfg().Games
	if len(games) == 0 {
		b.sendPrivmsg(target, "No games on this network.")
	}
	for i, c := range games {
		if i == maxListLines {
			b.sendPrivmsg(target, fmt.Sprintf("… and %d more (see the dashboard).", len(games)-i))
			break
		}
		state := "off"
		if run := b.lurk(c.Channel); run != nil {
			state = run.game.Summary()
			run.mu.Lock()
			if run.opless && !run.guest {
				state += ", NO OPS"
			}
			run.mu.Unlock()
		}
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("%s: %s · %s", c.Channel, state, describeGame(c))))
	}
}

// members returns the nicks in a channel (any case of its name).
func (b *ircNetwork) members(channel string) []string {
	b.membersMu.RLock()
	defer b.membersMu.RUnlock()
	var out []string
	for name, members := range b.channelMembers {
		if strings.EqualFold(name, channel) {
			for nick := range members {
				out = append(out, nick)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (b *ircNetwork) inChannel(channel, nick string) bool {
	return slices.ContainsFunc(b.members(channel), func(m string) bool { return ircfold.Nick(m) == ircfold.Nick(nick) })
}
