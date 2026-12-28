package irc

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botIAask/config"
	"botIAask/lurkquest"
)

// lurkNetwork is an event network with a games store, whose config edits are saved and synced
// like a real rehash.
func lurkNetwork(t *testing.T, games ...config.ChannelGame) (*ircNetwork, *sink) {
	t.Helper()
	n, out := newEventNetwork(t)
	store, err := lurkquest.OpenStore(filepath.Join(t.TempDir(), "games.db"))
	if err != nil {
		t.Fatal(err)
	}
	n.SetGamesStore(store)
	t.Cleanup(func() {
		n.stopGames()
		n.SaveGames() // waits for a loop's own save
		store.Close()
	})
	n.getCfg().IRC.Networks[0].Games = games
	path := filepath.Join(t.TempDir(), "config.yaml")
	n.configPath = path
	n.rehashHook = func(string) error {
		c, err := config.LoadConfig(path)
		if err == nil {
			n.cfg.Store(c)
			n.syncGames("")
		}
		return err
	}
	return n, out
}

func enter(n *ircNetwork, channel, names string) {
	fire(n, "bot!u@h", "JOIN", channel)
	fire(n, "srv", "353", "bot", "=", channel, names)
	fire(n, "srv", "366", "bot", channel, "End")
}

func has(out *sink, parts ...string) func() bool {
	return func() bool {
		for _, l := range out.all() {
			ok := true
			for _, p := range parts {
				ok = ok && strings.Contains(l, p)
			}
			if ok {
				return true
			}
		}
		return false
	}
}

func count(out *sink, part string) (c int) {
	for _, l := range out.all() {
		if strings.Contains(l, part) {
			c++
		}
	}
	return c
}

func TestLurkChannelControl(t *testing.T) {
	n, out := lurkNetwork(t, config.ChannelGame{Channel: "#Idle"})
	enter(n, "#idle", "@bot +alice bob")
	waitFor(t, "modes and topic", has(out, "TOPIC #Idle", "/msg bot !lurk join <class>"))
	if !has(out, "MODE #Idle +mnt")() {
		t.Fatalf("no +mnt: %v", out.all())
	}
	fire(n, "carol!u@h", "JOIN", "#idle")
	waitFor(t, "greeting", has(out, "NOTICE carol", "Welcome", "/msg bot !lurk help"))

	// Joining works from a private message, and the hero gets voice.
	fire(n, "carol!u@h", "PRIVMSG", "bot", "!lurk join Quiet Ranger")
	waitFor(t, "hero", has(out, "PRIVMSG #Idle", "carol", "Quiet Ranger", "enters the realm"))
	waitFor(t, "voice", has(out, "MODE #Idle +v carol"))
	waitFor(t, "private status", has(out, "PRIVMSG carol", "Quiet Ranger"))

	// The channel answers game commands only, and everything else is talking.
	fire(n, "carol!u@h", "PRIVMSG", "#idle", "!temp 100C")
	n.lurk("#idle").poke() // fines are told on the next tick
	waitFor(t, "fine", has(out, "NOTICE carol", "FINE", "for talking"))
	if has(out, "212")() {
		t.Fatalf("another command was answered in a game channel: %v", out.all())
	}
	fire(n, "carol!u@h", "PRIVMSG", "#idle", "!lurk top")
	waitFor(t, "scoreboard", has(out, "PRIVMSG #idle", "HALL OF LURKERS"))
	fire(n, "carol!u@h", "PRIVMSG", "#idle", "!lurk help events") // long: only for who asked
	waitFor(t, "event help", has(out, "NOTICE carol", "quest", "keep silent"))
	if has(out, "PRIVMSG #idle", "keep silent")() {
		t.Fatal("the long help went to the channel")
	}

	fire(n, "carol!u@h", "PRIVMSG", "bot", "!lurk badges")
	waitFor(t, "badges", has(out, "PRIVMSG carol", "BADGES", "carol"))

	// A foreign topic is put back at the next upkeep, not before.
	topics := count(out, "TOPIC")
	fire(n, "op!u@h", "TOPIC", "#idle", "mine now")
	run := n.lurk("#IDLE")
	n.keepLurkChannel(run, time.Now())
	if count(out, "TOPIC") != topics {
		t.Fatal("topic fight: changed back at once")
	}
	n.keepLurkChannel(run, time.Now().Add(2*lurkUpkeep))
	if count(out, "TOPIC") != topics+1 {
		t.Fatal("topic not put back")
	}

	// Leaving and coming back keeps the hero.
	fire(n, "carol!u@h", "QUIT", "bye")
	if p := run.game.Playing(); len(p) != 0 {
		t.Fatalf("still playing: %v", p)
	}
	fire(n, "carol!u@h", "JOIN", "#idle")
	if p := run.game.Playing(); len(p) != 1 {
		t.Fatalf("not back: %v", p)
	}
	fire(n, "", "\x00DISCONNECT")
	if p := run.game.Playing(); len(p) != 0 {
		t.Fatalf("playing while disconnected: %v", p)
	}
}

func TestLurkOps(t *testing.T) {
	defer func(d time.Duration) { lurkOpsGrace = d }(lurkOpsGrace)
	lurkOpsGrace = time.Millisecond
	n, out := lurkNetwork(t, config.ChannelGame{Channel: "#idle"})
	enter(n, "#idle", "bot alice")
	waitFor(t, "first try", has(out, "MODE #idle +mnt"))
	for range 3 {
		fire(n, "srv", "482", "bot", "#idle", "You're not channel operator")
	}
	waitFor(t, "ask for ops", has(out, "needs operator status"))
	n.keepLurkChannel(n.lurk("#idle"), time.Now().Add(time.Hour))
	if count(out, "+mnt") != 1 || count(out, "needs operator") != 1 {
		t.Fatalf("keeps trying without ops: %v", out.all())
	}
	fire(n, "ChanServ!u@h", "MODE", "#idle", "+o", "bot")
	// The refused topic counts as not set, a confirmed one (its text cut by the server) as set.
	waitFor(t, "second try", func() bool { return count(out, "+mnt") == 2 && count(out, "TOPIC") == 2 })
	fire(n, "bot!u@h", "TOPIC", "#idle", "LURKQUEST Stay conn")
	n.keepLurkChannel(n.lurk("#idle"), time.Now().Add(time.Hour))
	if count(out, "+mnt") != 3 || count(out, "TOPIC") != 2 {
		t.Fatalf("after the topic was confirmed: %v", out.all())
	}
}

func TestGameCommandPerChannel(t *testing.T) {
	n, out := lurkNetwork(t)
	enter(n, "#a", "@bot alice")
	enter(n, "#b", "@bot alice")
	n.handleGameCommand("#a", strings.Fields("on speed=200% penalty=0 board=0"))
	n.handleGameCommand("alice", strings.Fields("#b on guest=yes events=50"))
	want := []config.ChannelGame{{Channel: "#a", Speed: 200, Penalty: -1, Board: -1}, {Channel: "#b", Guest: true, Events: 50}}
	if g := n.netCfg().Games; len(g) != 2 || g[0] != want[0] || g[1] != want[1] {
		t.Fatalf("saved %+v", g)
	}
	if !has(out, "PRIVMSG #a", "speed 200%, penalty 0%", "no scoreboard, full channel control")() {
		t.Fatalf("reply: %v", out.all())
	}
	if len(n.netCfg().Channels) != 2 {
		t.Fatalf("game channels must be joined: %+v", n.netCfg().Channels)
	}

	// Same nick, separate heroes.
	n.handleLurkCommand("#a", "alice", strings.Fields("join Mage"))
	n.handleLurkCommand("#b", "alice", strings.Fields("join Thief"))
	waitFor(t, "both heroes", func() bool {
		return has(out, "PRIVMSG #a", "the Mage enters")() && has(out, "PRIVMSG #b", "the Thief enters")()
	})
	if has(out, "MODE #b")() || has(out, "TOPIC #b")() {
		t.Fatalf("touched a guest channel: %v", out.all())
	}
	if n.lurkSaid("#b", "alice", "hi") || !n.lurkSaid("#a", "alice", "hi") {
		t.Fatal("only the owned channel swallows other lines")
	}

	// Off keeps settings and progress; on brings them back.
	n.handleGameCommand("#a", []string{"off"})
	if n.lurk("#a") != nil || n.lurk("#b") == nil || !has(out, "MODE #a -m")() {
		t.Fatalf("off: %v", out.all())
	}
	n.handleGameCommand("#a", []string{"on"})
	if g := n.netCfg().Games[0]; g != want[0] {
		t.Fatalf("settings lost: %+v", g)
	}
	if s, err := n.lurk("#a").game.Status("alice"); err != nil || !strings.Contains(s, "Mage") {
		t.Fatalf("hero lost: %q %v", s, err)
	}

	n.handleGameCommand("#a", strings.Fields("event quest"))
	n.handleGameCommand("#a", strings.Fields("on speed=0"))
	n.handleGameCommand("#a", strings.Fields("on turbo=9"))
	n.handleGameCommand("alice", []string{"list"})
	n.handleGameCommand("#a", strings.Fields("reset yes"))
	for _, w := range [][]string{{"game: a quest needs"}, {"game: speed for #a"}, {`"turbo=9"`}, {"PRIVMSG alice #b: 1 hero, 1 lurking"}, {"starts over"}} {
		if !has(out, w...)() {
			t.Errorf("missing %q in %v", w, out.all())
		}
	}
	if _, err := n.lurk("#a").game.Status("alice"); err == nil {
		t.Fatal("reset kept the hero")
	}
}

func TestLurkSurvivesRestart(t *testing.T) {
	n, _ := lurkNetwork(t, config.ChannelGame{Channel: "#idle", Guest: true})
	enter(n, "#idle", "@bot alice")
	n.handleLurkCommand("#idle", "alice", strings.Fields("join Mage"))
	n.stopGames()
	n.SaveGames()
	n.gamesMu.Lock()
	n.games = nil // a new process
	n.gamesMu.Unlock()
	n.syncGames("#idle")
	if p := n.lurk("#idle").game.Playing(); len(p) != 1 || p[0] != "alice" {
		t.Fatalf("playing after restart: %v", p)
	}
}

// After a reconnect the channel is still +m and the bot has no ops, so nobody hears it: once it is
// opped it says that the game goes on and takes control again.
func TestLurkReconnectMuted(t *testing.T) {
	n, out := lurkNetwork(t, config.ChannelGame{Channel: "#idle"})
	enter(n, "#idle", "@bot alice")
	n.handleLurkCommand("#idle", "alice", strings.Fields("join Mage"))
	run := n.lurk("#idle")
	waitFor(t, "the topic", has(out, "TOPIC #idle"))

	n.membersMu.Lock() // what the disconnect callback does
	n.channelMembers = map[string]map[string]struct{}{}
	n.membersMu.Unlock()
	n.gamesOffline()
	if s, err := n.GameState("test", "#idle"); err != nil || s.Running || s.Heroes[0].As != "" {
		t.Fatalf("while disconnected: %+v %v", s, err)
	}
	enter(n, "#idle", "bot @alice")
	if n.lurk("#idle") != run {
		t.Fatal("the reconnect started a second game loop")
	}
	waitFor(t, "the first dawn", func() bool { return count(out, "DAWN") == 1 })
	fire(n, "srv", "482", "bot", "#idle", "You're not channel operator")
	fire(n, "srv", "404", "bot", "#idle", "Cannot send to channel (+m)")
	modes := count(out, "MODE #idle +mnt")
	fire(n, "alice!u@h", "MODE", "#idle", "+o", "bot")
	waitFor(t, "a dawn that is heard, and control", func() bool { return count(out, "DAWN") == 2 && count(out, "MODE #idle +mnt") == modes+1 })
	fire(n, "alice!u@h", "MODE", "#idle", "+v", "alice")
	run.poke()
	time.Sleep(30 * time.Millisecond)
	if count(out, "DAWN") != 2 {
		t.Fatal("dawn repeated")
	}
}

// Who somebody is reaches the game from a WHO reply, an extended JOIN, a login and a host change.
func TestLurkWho(t *testing.T) {
	n, out := lurkNetwork(t, config.ChannelGame{Channel: "#idle"})
	enter(n, "#idle", "@bot ann")
	waitFor(t, "who is who", has(out, "WHO #idle"))
	run := n.lurk("#idle")
	playing := func(want string) {
		t.Helper()
		if got := strings.Join(run.game.Playing(), " "); got != want {
			t.Fatalf("playing: %q, want %q", got, want)
		}
	}
	fire(n, "ann!~a@h1", "PRIVMSG", "bot", "!lurk join Tester")
	waitFor(t, "hero", func() bool { return len(run.game.Playing()) == 1 })
	fire(n, "srv", "354", "bot", lurkWhoToken, "#Idle", "~a", "h1", "ann", "0")
	fire(n, "ann!~a@h1", "CHGHOST", "~a", "cloak.ann")

	// The new connection is in before the old one times out.
	fire(n, "ann444!~a@cloak.ann", "JOIN", "#idle", "*", "Ann")
	playing("ann")
	fire(n, "ann!~a@cloak.ann", "QUIT", "Ping timeout")
	playing("ann444")
	waitFor(t, "voice for the new nick", has(out, "MODE #idle +v ann444"))
	fire(n, "ann444!~a@cloak.ann", "NICK", "ann")
	fire(n, "ann!~a@cloak.ann", "ACCOUNT", "AnnaK")
	fire(n, "ann!~a@cloak.ann", "QUIT", "bye")

	fire(n, "other!~o@h2", "JOIN", "#idle", "AnnaK", "Ann")
	playing("other")
	fire(n, "other!~o@h2", "QUIT", "bye")
	fire(n, "third!~o@h3", "JOIN", "#idle") // no extended-join here
	fire(n, "srv", "352", "bot", "#idle", "~o", "h3", "srv", "third", "H", "0 x")
	playing("")
	fire(n, "srv", "354", "bot", lurkWhoToken, "#idle", "~o", "h3", "third", "AnnaK")
	playing("third")
}

func TestLurkTopicFollowsLeader(t *testing.T) {
	n, out := lurkNetwork(t, config.ChannelGame{Channel: "#idle"})
	enter(n, "#idle", "@bot alice bob")
	waitFor(t, "first topic", has(out, "TOPIC #idle"))
	run, now := n.lurk("#idle"), time.Now()
	for _, nick := range []string{"alice", "bob"} {
		if err := run.game.Join(nick, "Tester"); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []struct {
		nick  string
		level int
		after time.Duration // since the start; the regular upkeep is far away
		want  int           // new topics
	}{
		{"alice", 5, 2 * time.Minute, 1},
		{"alice", 6, 4 * time.Minute, 0}, // the same leader can wait
		{"bob", 7, 4 * time.Minute, 1},
		{"alice", 8, 4*time.Minute + 5*time.Second, 0}, // too soon after bob
		{"alice", 8, 5 * time.Minute, 1},
	} {
		if err := run.game.Edit(c.nick, lurkquest.Change{Nick: c.nick, Class: "Tester", Side: "grey", Level: c.level}); err != nil {
			t.Fatal(err)
		}
		was := count(out, "TOPIC")
		n.keepLurkChannel(run, now.Add(c.after))
		if got := count(out, "TOPIC") - was; got != c.want || c.want == 1 && !has(out, "TOPIC", c.nick, fmt.Sprintf(", level %d", c.level))() {
			t.Fatalf("step %d: %d topics, want %d", i, got, c.want)
		}
	}
}
