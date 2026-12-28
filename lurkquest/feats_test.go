package lurkquest

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func won(p *Player, id string) bool { _, ok := p.Won[id]; return ok }

func TestFeatsEarnedOnce(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range feats {
		if seen[f.id] || seen[f.name] || f.how == "" {
			t.Fatalf("bad entry %+v", f.id)
		}
		seen[f.id], seen[f.name] = true, true
	}

	g := quiet(t, "alice", "bob")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.Local)
	a, b := g.players["alice"], g.players["bob"]
	g.Tick(time.Second, now)
	if out := g.Take(); len(out) != 0 || len(a.Won) != 0 {
		t.Fatalf("something for nothing: %+v", out)
	}
	a.Wins, a.TTL = 1, 1e6
	g.Tick(time.Second, now)
	g.Tick(time.Second, now)
	if out := g.Take(); len(out) != 1 || !strings.Contains(out[0].Text, "Opening Move") || !strings.Contains(out[0].Text, "win a fight") {
		t.Fatalf("said: %+v", out)
	}

	// A hero who was there before there were badges gets them in one line.
	b.Level, b.TTL, b.Wins, b.Lurked = 45, 1e9, 120, 300*hour
	for i := range b.Gear {
		b.Gear[i] = Item{Level: 20, Relic: i == 0}
	}
	g.Tick(time.Second, now)
	if out := g.Take(); len(out) != 1 || !strings.Contains(out[0].Text, "more") || len(out[0].Text) > lineBytes {
		t.Fatalf("said: %+v", out)
	}
	for id, want := range map[string]bool{"level42": true, "level60": false, "win100": true, "lurk250": true, "dressed": true, "relic": true, "gear100": true, "gear300": false} {
		if won(b, id) != want {
			t.Fatalf("%s: %v", id, !want)
		}
	}
	if won(a, "dressed") || won(a, "relic") {
		t.Fatal("badges for bare hands")
	}

	// Kept after a restart, not announced again.
	data, err := g.State()
	if err != nil {
		t.Fatal(err)
	}
	g, err = Load(data)
	if err != nil {
		t.Fatal(err)
	}
	g.Present([]string{"bob"})
	g.Take()
	g.Tick(time.Second, now)
	if out := g.Take(); len(out) != 0 || !won(g.players["bob"], "win100") {
		t.Fatalf("after a restart: %+v", out)
	}
	some, err1 := g.Badges("BOB", false)
	every, err2 := g.Badges("bob", true)
	if err1 != nil || err2 != nil || len(some) != 1 || strings.Count(some[0], " · ") != 4 ||
		strings.Count(strings.Join(every, " · "), " · ") != len(g.players["bob"].Won)-1 {
		t.Fatalf("lists: %q %q", some, every)
	}
	for _, l := range g.Rules("!lurk", "badges") {
		if len(l) > lineBytes+50 {
			t.Fatalf("%d bytes: %s", len(l), l)
		}
	}
}

func TestSilenceAndStreak(t *testing.T) {
	g := quiet(t, "alice", "bob")
	a, b := g.players["alice"], g.players["bob"]
	now := time.Date(2026, 3, 1, 1, 0, 0, 0, time.Local)
	for d := range 5 {
		if d == 3 {
			g.Gone() // the bot is away for two days: nobody's streak suffers
			now = now.AddDate(0, 0, 2)
			g.Present([]string{"alice", "bob"})
		}
		if d == 2 {
			g.Leave("bob", Part)
		}
		g.Tick(20*time.Hour, now)
		now = now.AddDate(0, 0, 1)
	}
	if a.Streak != 5 || !won(a, "streak5") || b.Streak != 2 || won(b, "streak5") {
		t.Fatalf("streaks: %d %d", a.Streak, b.Streak)
	}
	if a.Calm != 100*hour || !won(a, "calm1") || b.Calm != 40*hour {
		t.Fatalf("silence: %v %v", a.Calm/hour, b.Calm/hour)
	}
	b.Calm = 5
	g.Leave("bob", Split) // not their fault
	if b.Calm != 5 || !won(b, "split") {
		t.Fatal("a netsplit counted as leaving")
	}
	g.Talk("alice", "oops")
	if a.Calm != 0 {
		t.Fatal("still silent after talking")
	}

	// Somebody else breaking a quest is a fine, but not a slip of one's own.
	g.Arrive(Who{Nick: "bob"})
	a.Level, b.Level, a.Calm = questLevel, questLevel, 7
	if err := g.Trigger("quest"); err != nil {
		t.Fatal(err)
	}
	g.Talk("bob", "hi")
	if a.Calm != 7 || !won(b, "culprit") || won(a, "culprit") {
		t.Fatal("the wrong hero is to blame")
	}
	if !slices.Contains(b.fresh, "culprit") {
		t.Fatal("not announced")
	}
}

func TestThrone(t *testing.T) {
	g := quiet(t, "a", "b", "c", "d", "e")
	g.players["c"].Level, g.players["c"].TTL = throneLevel-1, 1e6
	g.Tick(time.Second, time.Now())
	if won(g.players["c"], "throne") {
		t.Fatal("too easy")
	}
	g.players["c"].Level++
	g.Tick(time.Second, time.Now())
	if !won(g.players["c"], "throne") || won(g.players["a"], "throne") {
		t.Fatal("the leader has no badge")
	}
}
