package lurkquest

import (
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// quiet is a game without random events or scoreboard, with fixed dice.
func quiet(t *testing.T, heroes ...string) *Game {
	t.Helper()
	g, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	g.rnd = rand.New(rand.NewPCG(1, 2))
	g.Configure(Settings{Speed: 1, Penalty: 1, How: "/msg bot !lurk join <class>", Greet: true})
	for _, n := range heroes {
		if err := g.Join(n, "Tester"); err != nil {
			t.Fatal(err)
		}
	}
	g.Take()
	return g
}

func text(g *Game) string {
	var sb strings.Builder
	for _, l := range g.Take() {
		sb.WriteString(l.To + "|" + l.Text + "\n")
	}
	return sb.String()
}

func TestLevelsAndSpeed(t *testing.T) {
	g := quiet(t, "alice")
	g.Tick(599*time.Second, time.Now())
	if g.players["alice"].Level != 0 {
		t.Fatal("levelled up early")
	}
	g.Tick(time.Second, time.Now())
	if p := g.players["alice"]; p.Level != 1 || !strings.Contains(text(g), "LEVEL UP") {
		t.Fatalf("no level after 10 minutes: %+v", p)
	}
	g = quiet(t, "bob")
	g.Configure(Settings{Speed: 10})
	if s, _ := g.Status("bob"); !strings.Contains(s, "level 1 in 1m 0s") {
		t.Fatalf("speed 10 should show a tenth of the time: %q", s)
	}
	g.Tick(time.Minute, time.Now())
	if g.players["bob"].Level != 1 {
		t.Fatal("speed ignored")
	}
}

func TestFines(t *testing.T) {
	g := quiet(t, "alice", "bob")
	p := g.players["alice"]
	g.Talk("ALICE", "héllo") // 5 runes at level 0
	g.Talk("nobody", "hello")
	if p.TTL != 605 {
		t.Fatalf("ttl = %v, want 605", p.TTL)
	}
	g.Talk("alice", "12345")
	g.Tick(time.Second, time.Now())
	if out := text(g); strings.Count(out, "alice|") != 1 || !strings.Contains(out, "+10s") {
		t.Fatalf("want one notice for both fines:\n%s", out)
	}
	before := p.TTL
	g.Leave("alice", Split)
	if p.TTL != before || p.as != "" {
		t.Fatalf("a netsplit must take her offline for free: %+v", p)
	}
	g.Tick(time.Hour, time.Now())
	if p.TTL != before {
		t.Fatal("offline heroes must not progress")
	}
	g.Configure(Settings{Speed: 1, Penalty: 0})
	was := g.players["bob"].TTL
	g.Leave("bob", Kick)
	if g.players["bob"].TTL != was {
		t.Fatal("fined with penalty 0")
	}
}

func TestNickFollowsAndGhostLogin(t *testing.T) {
	g := quiet(t, "alice")
	g.Rename("alice", "alice|away")
	if p := g.players["alice"]; p.as != "alice|away" || p.TTL != 630 {
		t.Fatalf("rename: %+v", p)
	}
	if g.Arrive(Who{Nick: "alice"}) {
		t.Fatal("somebody else took over a hero that is being played")
	}
	if err := g.Join("alice", "Thief"); err == nil {
		t.Fatal("joined with the nick of a hero that is being played")
	}
	if heir := g.Leave("alice|away", Quit); heir != "alice" { // waiting there since the Arrive above
		t.Fatalf("the hero went to %q", heir)
	}
	g.Leave("alice", Quit)
	if g.Arrive(Who{Nick: "alice_"}) || !g.Rename("alice_", "Alice") {
		t.Fatal("taking your nick back must bring the hero back")
	}
	if got := g.Playing(); len(got) != 1 || got[0] != "Alice" {
		t.Fatalf("playing: %v", got)
	}
}

func TestPresent(t *testing.T) {
	g := quiet(t, "alice", "bob", "carol")
	g.Gone()
	g.Present([]string{"bob", "Carol", "stranger"})
	if got := g.Playing(); len(got) != 2 || !strings.Contains(text(g), "2 heroes lurking") {
		t.Fatalf("playing: %v", got)
	}
	ttl := g.players["bob"].TTL
	g.Present([]string{"alice"}) // bob and carol left unseen
	if got := g.Playing(); len(got) != 1 || got[0] != "alice" || g.players["bob"].TTL != ttl {
		t.Fatalf("playing: %v", got)
	}
}

func TestQuest(t *testing.T) {
	g := quiet(t, "alice", "bob", "carol")
	if err := g.Trigger("quest"); err == nil {
		t.Fatal("a quest started with level 0 heroes")
	}
	g.players["alice"].Level, g.players["bob"].Level = questLevel, questLevel
	if err := g.Trigger("quest"); err != nil {
		t.Fatal(err)
	}
	g.Talk("carol", "not on the quest")
	if g.quest == nil {
		t.Fatal("a bystander failed the quest")
	}
	g.Talk("bob", "oops")
	if out := text(g); g.quest != nil || !strings.Contains(out, "QUEST FAILED") || g.players["carol"].fined < 30 {
		t.Fatalf("quest should fail for everyone:\n%s", out)
	}
	if err := g.Trigger("quest"); err != nil {
		t.Fatal(err)
	}
	g.quest.Left = 1
	g.players["alice"].TTL = 1002
	g.Tick(2*time.Second, time.Now())
	if g.quest != nil || g.players["alice"].TTL != 800 || !strings.Contains(text(g), "QUEST DONE") {
		t.Fatalf("quest reward: %+v", g.players["alice"])
	}
}

// Every event, many times: no panics, clocks stay positive, lines stay valid and short enough for IRC.
func TestLongRun(t *testing.T) {
	g := quiet(t, "alice", "bob", "carol", "dave", "eve", "Mallory[away]")
	g.Configure(Settings{Speed: 50, Penalty: 1, Events: 10, Board: time.Hour, How: "/msg bot !lurk join <class>"})
	if _, err := g.SetSide("alice", "light"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.SetSide("bob", "Shadow"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i := range 40000 {
		if i%5000 == 0 {
			g.Talk("eve", "hello there")
		}
		g.Tick(5*time.Second, time.Now())
		for _, l := range g.Take() {
			if len(l.Text) > 440 || !utf8.ValidString(l.Text) || strings.ContainsAny(l.Text, "\r\n") || strings.Contains(l.Text, "%!") {
				t.Fatalf("bad line (%d bytes): %q", len(l.Text), l.Text)
			}
			kind, _, _ := strings.Cut(strings.TrimPrefix(l.Text, "\x02\x03"), " \x0F")
			seen[strings.TrimSpace(kind[5:])] = true
		}
		for _, p := range g.players {
			if p.TTL <= 0 {
				t.Fatalf("clock ran out without a level: %+v", p)
			}
		}
	}
	for _, want := range []string{"▲ LEVEL UP", "⚔ DUEL", "☠ MONSTER", "⚑ RAID", "☀ LIGHT", "☾ SHADOW", "☘ BLESSING", "☄ CURSE", "♆ FATE", "✦ QUEST", "✦ QUEST DONE", "♛ HALL OF LURKERS"} {
		if !seen[want] {
			t.Errorf("never saw %q (got %v)", want, seen)
		}
	}
	for _, f := range []func(string) (string, error){g.Status, g.Gear} {
		if s, err := f("alice"); err != nil || len(s) > 440 {
			t.Fatalf("%d bytes, %v: %q", len(s), err, s)
		}
	}
	if g.players["alice"].Level < 20 {
		t.Fatalf("alice only reached level %d", g.players["alice"].Level)
	}
}

func TestJoinCleansClass(t *testing.T) {
	g := quiet(t)
	for _, bad := range []string{"", "  ", "\x03\x02"} {
		if g.Join("alice", bad) == nil {
			t.Fatalf("class %q accepted", bad)
		}
	}
	if err := g.Join("alice", "\x0304Red\r\n \u202eWizard of the very long and boring name"); err != nil {
		t.Fatal(err)
	}
	if c := g.players["alice"].Class; c != "04Red Wizard of the very" {
		t.Fatalf("class = %q", c)
	}
}

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "games.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	g := quiet(t, "alice")
	g.players["alice"].Gear[3] = Item{Level: 42, Relic: true}
	g.players["old"] = &Player{Nick: "old", Seen: 1}
	if err := s.Save("Libera", "#Idle", g); err != nil {
		t.Fatal(err)
	}
	if state, err := g.State(); state != nil || err != nil {
		t.Fatalf("saved again without a change: %s %v", state, err)
	}
	back, err := s.Load("libera", "#idle")
	if err != nil || back.players["alice"].Gear[3].Level != 42 || back.players["old"] != nil {
		t.Fatalf("loaded %+v, %v", back, err)
	}
	if other, err := s.Load("libera", "#other"); err != nil || len(other.players) != 0 {
		t.Fatalf("channels must not share a realm: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE lurkquest SET state = 'broken'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load("libera", "#idle"); err == nil {
		t.Fatal("a damaged save must be an error, not a new realm")
	}
}

func TestAdminEditAndRealm(t *testing.T) {
	g := quiet(t, "alice", "bob")
	g.Configure(Settings{Speed: 2, Penalty: 1})
	g.players["alice"].Level, g.players["bob"].Level = questLevel, questLevel
	if err := g.Trigger("quest"); err != nil {
		t.Fatal(err)
	}
	ttl := g.players["alice"].TTL
	ok := Change{Nick: "Alicia", Class: "Night Owl", Side: "shadow", Level: 12}
	for _, bad := range []Change{
		{Nick: "bob", Class: "x", Side: "grey"}, {Nick: "", Class: "x", Side: "grey"}, {Nick: "a b", Class: "x", Side: "grey"},
		{Nick: "alice", Class: " ", Side: "grey"}, {Nick: "alice", Class: "x", Side: "blue"}, {Nick: "alice", Class: "x", Side: "grey", Level: -1},
		{Nick: "alice", Class: "x", Side: "grey", Next: new(float64)},
	} {
		if g.Edit("alice", bad) == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if err := g.Edit("ALICE", ok); err != nil {
		t.Fatal(err)
	}
	r := g.Realm()
	h := r.Heroes[0]
	if h.Nick != "Alicia" || h.As != "alice" || h.Class != "Night Owl" || h.Side != "shadow" || h.Level != 12 || h.Next != ttl/2 {
		t.Fatalf("edited hero: %+v", h)
	}
	if r.Quest == "" || !strings.Contains(r.Questers, "Alicia") || len(r.News) != 3 {
		t.Fatalf("realm: %+v", r)
	}
	g.Talk("alice", "still on the quest") // the hand-over kept both the player and the quest
	if g.quest != nil || g.Realm().Heroes[0].Fines == 0 {
		t.Fatal("hand-over lost the quest or the player")
	}
	next := 90.0
	ok.Next = &next
	if err := g.Edit("alicia", ok); err != nil || g.players["alicia"].TTL != 180 {
		t.Fatalf("next level time: %v %+v", err, g.players["alicia"])
	}
}

// The bot loses its connection in the middle of a quest and comes back later.
func TestOutage(t *testing.T) {
	g := quiet(t, "alice", "bob", "carol")
	for _, p := range g.players {
		p.Level = questLevel
	}
	if err := g.Trigger("quest"); err != nil {
		t.Fatal(err)
	}
	g.Rename("carol", "carol_away") // not on the quest or it fails: only the nick matters here
	_ = g.startQuest()
	left, ttl := g.quest.Left, g.players["carol"].TTL

	g.Gone()
	g.Tick(5*time.Hour, time.Now())
	if g.quest == nil || g.quest.Left != left || g.players["carol"].TTL != ttl {
		t.Fatal("the clock ran during the outage")
	}
	data, err := g.State() // the process may be restarted too
	if err != nil {
		t.Fatal(err)
	}
	if g, err = Load(data); err != nil {
		t.Fatal(err)
	}
	g.Present(nil) // connected, not in the channel yet
	g.Present([]string{"dave", "carol_away", "alice"})
	if p := g.Playing(); len(p) != 2 || g.players["carol"].as != "carol_away" || g.players["bob"].as != "" || g.players["carol"].TTL != ttl {
		t.Fatalf("playing after the outage: %v", p)
	}
	if out := g.Take(); len(out) != 1 || !strings.Contains(out[0].Text, "goes on") {
		t.Fatalf("said: %+v", out)
	}
	if !g.Arrive(Who{Nick: "bob"}) {
		t.Fatal("bob came back later but is not playing")
	}

	// a hero handed to somebody else does not follow its old owner
	g.Gone()
	if err := g.Edit("carol", Change{Nick: "erin", Class: "x", Side: "grey"}); err != nil {
		t.Fatal(err)
	}
	if g.Arrive(Who{Nick: "carol_away"}) || !g.Arrive(Who{Nick: "erin"}) {
		t.Fatal("hand-over ignored")
	}
}

func TestRules(t *testing.T) {
	g := quiet(t)
	if r := g.Rules("!lurk", ""); len(r) != 3 || !strings.Contains(r[2], "!lurk help events") {
		t.Fatalf("basics: %q", r)
	}
	all := g.Rules("!lurk", "Events")
	if len(all) != 1+len(events) || !strings.Contains(all[0], "switched off") { // quiet: Events is 0
		t.Fatalf("events: %q", all)
	}
	for _, e := range events {
		if r := g.Rules("!lurk", e.name); len(r) != 1 || !strings.Contains(r[0], e.name) || e.help == "" {
			t.Fatalf("%s: %q", e.name, r)
		}
	}
	for _, l := range append(all, append(g.Rules("!lurk", "fights"), g.Rules("!lurk", "")...)...) {
		if len(l) > 400 {
			t.Fatalf("%d bytes do not fit in one IRC line: %s", len(l), l)
		}
	}
}

func TestTopic(t *testing.T) {
	long := strings.Repeat("n", 29)
	g := quiet(t, long+"1", long+"2", long+"3", long+"4", "zero")
	if topic, leader := g.Topic(); leader != "" || !strings.HasSuffix(topic, "join <class>") {
		t.Fatalf("nobody has a level yet: %q %q", topic, leader)
	}
	for i, level := range []int{40, 99, 98, 97} {
		p := g.players[long+string(rune('1'+i))]
		p.Level, p.Class = level, strings.Repeat("c", maxClass)
	}
	topic, leader := g.Topic()
	if leader != long+"2" || !strings.Contains(topic, "2. "+long+"3 (98) · 3. "+long+"4 (97)") || strings.Contains(topic, long+"1") {
		t.Fatalf("%q", topic)
	}
	if len(topic) > 307 { // a common TOPICLEN
		t.Fatalf("%d bytes with the longest names", len(topic))
	}
}
