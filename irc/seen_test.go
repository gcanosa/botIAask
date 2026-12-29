package irc

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"botIAask/bookmarks"

	"github.com/ergochat/irc-go/ircmsg"
)

func seenNetwork(t *testing.T) (*ircNetwork, func(nick, in string) string) {
	t.Helper()
	n, out := newEventNetwork(t)
	db, err := bookmarks.NewDatabase(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	n.bookmarksDB = db
	enter(n, "#c", "@bot asker")
	return n, func(nick, in string) string {
		t.Helper()
		n.handleSeenCommand(in, "asker", "!seen "+nick)
		all := out.all()
		last := all[len(all)-1]
		for _, private := range []string{"isp.example", "~id", "Account"} {
			if strings.Contains(last, private) {
				t.Fatalf("%q was shown: %s", private, last)
			}
		}
		_, text, _ := strings.Cut(last, "@asker: ")
		return text
	}
}

// was moves a nick's record to d ago.
func was(t *testing.T, n *ircNetwork, nick string, d time.Duration) {
	t.Helper()
	s, ok, err := n.bookmarksDB.GetSeen(n.name, nick)
	if err != nil || !ok {
		t.Fatalf("no record of %s: %v", nick, err)
	}
	s.LastSeen = time.Now().Add(-d)
	if err := n.bookmarksDB.RecordSeen(s); err != nil {
		t.Fatal(err)
	}
}

func TestSeenOnlineAndRenamed(t *testing.T) {
	n, seen := seenNetwork(t)
	check := func(nick, in, want string) {
		t.Helper()
		if got := seen(nick, in); got != want {
			t.Fatalf("%s: %q, want %q", nick, got, want)
		}
	}
	check("nobody", "#c", "I haven't seen nobody.")
	fire(n, "srv", "353", "bot", "=", "#c", "silent")
	check("silent", "#c", "silent is here now.")

	fire(n, "bob!~id@isp.example", "JOIN", "#c")
	fire(n, "bob!~id@isp.example", "PRIVMSG", "#c", "hi all")
	was(t, n, "bob", 5*time.Hour)
	check("BOB", "#c", "bob is here now, last active 5h ago in #c, saying: hi all.")
	check("bob", "asker", "bob is online now, last active 5h ago in #c.") // the text stays in its channel

	fire(n, "bob!~id@isp.example", "NICK", "zed")
	was(t, n, "bob", 2*time.Hour)
	check("bob", "#c", "bob changed nick to zed 2h ago, and is here now.")
	fire(n, "zed!~id@isp.example", "NICK", "zak")
	was(t, n, "zed", time.Hour)
	check("bob", "#c", "bob changed nick to zak 1h ago, and is here now.")
	fire(n, "zak!~id@isp.example", "QUIT", "bye")
	was(t, n, "zak", 10*time.Minute)
	check("bob", "#c", "bob changed nick to zak 1h ago; zak was last seen 10m ago (quit).")
	fire(n, "bob!~id@isp.example", "JOIN", "#c")
	fire(n, "bob!~id@isp.example", "NICK", "Bob") // only the case: not a rename
	check("bob", "#c", "bob is here now, last active 0s ago in #c (join).")
}

func TestSeenSamePerson(t *testing.T) {
	n, seen := seenNetwork(t)
	const looks = "looks like the same person"
	fire(n, "bob!~id@isp.example", "JOIN", "#c")
	fire(n, "bobby!~x@other.example", "JOIN", "#c")
	fire(n, "ann!~a@isp.example", "JOIN", "#c") // same host, another nick: a neighbour
	fire(n, "bob444!~id@isp.example", "JOIN", "#c")
	was(t, n, "bob444", time.Minute)
	fire(n, "bob!~id@isp.example", "QUIT", "Ping timeout") // after bob444 came in
	if got := seen("bob", "#c"); !strings.Contains(got, "(quit). bob444, here now, "+looks) {
		t.Fatalf("still online: %q", got)
	}
	fire(n, "bob444!~id@isp.example", "QUIT", "bye")
	was(t, n, "bob", 72*time.Hour)
	was(t, n, "bob444", 3*time.Hour)
	if got := seen("bob", "#c"); !strings.Contains(got, "3d ago (quit). bob444, seen 3h ago, "+looks) {
		t.Fatalf("seen later: %q", got)
	}
	if got := seen("bob444", "#c"); strings.Contains(got, looks) {
		t.Fatalf("bob was not seen after bob444: %q", got)
	}

	// A login: any nick. It comes with each line and is kept when a line doesn't carry it.
	tag := map[string]string{"account": "AccountX"}
	n.conn.HandleMessage(ircmsg.MakeMessage(tag, "carl!~id2@a.example", "PRIVMSG", "#c", "hi"))
	fire(n, "carl!~id2@a.example", "QUIT", "bye")
	was(t, n, "carl", time.Hour)
	fire(n, "moon!~q@b.example", "JOIN", "#c", "accountx", "real name")
	if got := seen("carl", "#c"); !strings.Contains(got, "moon, here now, "+looks) {
		t.Fatalf("same login: %q", got)
	}
	// The same nick stem and host, but another login: somebody else.
	fire(n, "carl_!~id2@a.example", "JOIN", "#c", "AccountY", "real name")
	fire(n, "moon!~q@b.example", "QUIT", "bye")
	was(t, n, "moon", 2*time.Hour)
	if got := seen("carl", "#c"); strings.Contains(got, looks) {
		t.Fatalf("another login: %q", got)
	}
}
