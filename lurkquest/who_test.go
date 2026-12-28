package lurkquest

import (
	"strings"
	"testing"
	"time"
)

func plays(g *Game, nick, hero string) bool { p := g.players[hero]; return p != nil && p.as == nick }

func TestStem(t *testing.T) {
	for in, want := range map[string]string{"NickName444": "nickname", "[Bob]_": "bob", "`bob^": "bob", "x1y": "x1y", "123": ""} {
		if got := stem(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// Without services: somebody comes back under the nick their client falls back to.
func TestBackUnderAnotherNick(t *testing.T) {
	const host, other = "1.isp.example", "2.isp.example"
	for name, c := range map[string]struct {
		w    Who
		days int // since last seen
		want bool
	}{
		"number, same host":           {Who{"NickName444", "~nn", host, ""}, 90, true},
		"underscore, new ip":          {Who{"NickName_", "nn", other, ""}, 0, true},
		"new ip, long ago":            {Who{"NickName_", "nn", other, ""}, 3, false},
		"letter, same host and ident": {Who{"NickNameX", "nn", host, ""}, 0, true},
		"letter, other ident":         {Who{"NickNameX", "xx", host, ""}, 0, false},
		"other nick, same host":       {Who{"zed", "nn", host, ""}, 0, false},
		"similar nick, stranger":      {Who{"NickName444", "~zz", other, ""}, 0, false},
	} {
		g := quiet(t)
		g.Arrive(Who{"NickName", "~nn", host, ""})
		if err := g.Join("NickName", "Tester"); err != nil {
			t.Fatal(err)
		}
		g.Leave("NickName", Quit)
		g.players["nickname"].Seen -= int64(c.days) * 86400
		g.Take()
		if g.Arrive(c.w) != c.want || plays(g, c.w.Nick, "nickname") != c.want {
			t.Errorf("%s: want %v", name, c.want)
		}
		if out := text(g); c.want != strings.Contains(out, "is back as") {
			t.Errorf("%s: said %q", name, out)
		}
	}
}

// The case that makes clients change nick: the old connection is still in the channel.
func TestGhostHandsOver(t *testing.T) {
	g := quiet(t)
	g.Arrive(Who{"bob", "~b", "h", ""})
	if err := g.Join("bob", "Tester"); err != nil {
		t.Fatal(err)
	}
	g.Take()
	if g.Arrive(Who{"bob444", "~b", "h", ""}) || !plays(g, "bob", "bob") {
		t.Fatal("taken from a connection that is alive")
	}
	if out := g.Take(); len(out) != 0 {
		t.Fatalf("greeted like a newcomer: %+v", out)
	}
	if err := g.Join("bob444", "Tester"); err == nil || !strings.Contains(err.Error(), "bob") {
		t.Fatalf("a second hero without a warning: %v", err)
	}
	if heir := g.Leave("bob", Quit); heir != "bob444" || !plays(g, "bob444", "bob") {
		t.Fatalf("heir: %q", heir)
	}
	ttl := g.players["bob"].TTL
	g.Rename("bob444", "bob") // taking the own nick back is free
	if p := g.players["bob"]; p.TTL != ttl || p.as != "bob" || len(g.players) != 1 {
		t.Fatalf("%+v", p)
	}
}

// Two people behind one host: the guess can be wrong, and both can put it right.
func TestWrongGuess(t *testing.T) {
	g := quiet(t)
	g.Arrive(Who{"bob", "web", "h", ""})
	_ = g.Join("bob", "Tester")
	g.Leave("bob", Quit)
	if !g.Arrive(Who{"bobby", "web", "h", ""}) {
		t.Fatal("no guess")
	}
	if g.Join("bobby", "Baker") == nil {
		t.Fatal("no warning")
	}
	if err := g.Join("bobby", "Baker"); err != nil || !plays(g, "bobby", "bobby") || !plays(g, "", "bob") {
		t.Fatalf("own hero: %v", err)
	}
	if !g.Arrive(Who{"bob", "web", "h", ""}) || !plays(g, "bob", "bob") || !plays(g, "bobby", "bobby") {
		t.Fatal("bob is not back")
	}

	g.Leave("bob", Quit)
	g.Arrive(Who{"bob2", "web", "h", ""})
	if !g.Arrive(Who{"bob", "elsewhere", "new", ""}) || !plays(g, "bob", "bob") || g.online["bob2"] != nil {
		t.Fatal("the owner of the nick must win from a lookalike")
	}
}

func TestLogin(t *testing.T) {
	g := quiet(t)
	g.Arrive(Who{"bob", "~b", "h1", "Bob"})
	_ = g.Join("bob", "Tester")
	if g.players["bob"].Account != "Bob" {
		t.Fatal("login not stored")
	}
	g.Leave("bob", Quit)

	// Any nick, any host: the login decides, whether known on joining or later.
	if !g.Arrive(Who{"zed", "~z", "h9", "bob"}) || !plays(g, "zed", "bob") {
		t.Fatal("login ignored")
	}
	g.Leave("zed", Quit)
	g.players["bob"].Last = ""
	if g.Arrive(Who{"guest7", "~z", "h7", ""}) || !g.Identify(Who{"guest7", "~z", "h7", "Bob"}) || !plays(g, "guest7", "bob") {
		t.Fatal("logged in later")
	}
	if g.Identify(Who{"nobody", "~z", "h7", "Bob"}) {
		t.Fatal("identified somebody who isn't here")
	}
	g.Leave("guest7", Quit)

	// The nick with another login is somebody else; without one it still counts...
	if g.Arrive(Who{"bob", "~b", "h1", "mallory"}) {
		t.Fatal("played by another login")
	}
	if err := g.Join("bob", "Thief"); err == nil || !strings.Contains(err.Error(), "another login") {
		t.Fatalf("joined: %v", err)
	}
	g.Leave("bob", Quit)
	if !g.Arrive(Who{"bob", "~x", "h5", ""}) {
		t.Fatal("not logged in yet, but it is their nick")
	}
	// ... until the owner of the login shows up. One login, one hero.
	if !g.Arrive(Who{"bob_", "~b", "h1", "Bob"}) || !plays(g, "bob_", "bob") {
		t.Fatal("the login must win from the nick")
	}
	g.Arrive(Who{"bob__", "~b", "h1", "Bob"})
	for range 3 {
		if g.Join("bob__", "Clone") == nil {
			t.Fatal("two heroes with one login")
		}
	}

	// Kept after a restart; an admin can hand the hero over.
	data, _ := g.State()
	g, err := Load(data)
	if err != nil {
		t.Fatal(err)
	}
	g.Present([]string{"xavier"})
	if !g.Identify(Who{"xavier", "u", "h", "Bob"}) {
		t.Fatal("login forgotten")
	}
	if err := g.Edit("bob", Change{Nick: "bob", Class: "x", Side: "grey", Account: "mallory"}); err != nil {
		t.Fatal(err)
	}
	if !g.Arrive(Who{"mal", "m", "m", "mallory"}) || !plays(g, "mal", "bob") {
		t.Fatal("not handed over")
	}
}

// After an outage the bot first sees nicks only; the WHO replies follow.
func TestPresentThenWho(t *testing.T) {
	g := quiet(t)
	g.Arrive(Who{"bob", "~b", "h", ""})
	_ = g.Join("bob", "Tester")
	g.Gone()
	g.Present([]string{"bob444", "ann"})
	if len(g.Playing()) != 0 {
		t.Fatal("too early")
	}
	if g.Identify(Who{"ann", "~a", "h", ""}) || !g.Identify(Who{"bob444", "~b", "h", ""}) || !plays(g, "bob444", "bob") {
		t.Fatal("not recognized by the WHO reply")
	}
	g.Tick(time.Second, time.Now())
	if g.Identify(Who{"bob444", "~b", "h", ""}) {
		t.Fatal("recognized twice")
	}
}
