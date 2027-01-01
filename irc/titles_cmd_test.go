package irc

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"botIAask/config"
)

const titlesTestFeed = `<rss><channel>
<item><title>Russian Missiles Pound Kyiv Hours Before Truce - The New York Times</title><link>https://example.org/kyiv</link><pubDate>%s</pubDate><source url="x">The New York Times</source></item>
<item><title>Trump speaks with Putin before ceasefire in Ukraine - Politico</title><source url="x">Politico</source></item>
<item><title>Cuba &amp; allies meet - Reuters</title><source url="x">Reuters</source></item>
<item><title>Cuban president vows to resist - CNN</title><source url="x">CNN</source></item>
<item><title>Airstrikes reported across Yemen</title></item>
<item><title>Attacks reported in Mozambique</title></item>
<item><title>Pope adopts a puppy</title></item>
<item><title>Sixth story from Peru</title></item>
</channel></rss>`

// titlesServer serves the test feed (or a 500 while down) and counts requests; the board starts empty.
func titlesServer(t *testing.T) (hits *atomic.Int32, down *atomic.Bool) {
	hits, down = new(atomic.Int32), new(atomic.Bool)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		if down.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, titlesTestFeed, time.Now().Add(-52*time.Minute).UTC().Format(http.TimeFormat))
	}))
	old, oldShorten := titlesFeeds, shortenTitle
	titlesFeeds, titles = []string{srv.URL}, titlesBoard{}
	shortenTitle = func(link, _ string) string { return strings.Replace(link, "example.org", "s.test", 1) }
	t.Cleanup(func() { srv.Close(); titlesFeeds, titles, shortenTitle = old, titlesBoard{}, oldShorten })
	return hits, down
}

func TestTitlesPickAndFormat(t *testing.T) {
	titlesServer(t)
	list, err := fetchTitles(titlesFeeds[0])
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range list {
		got = append(got, h.title+"|"+h.source)
	}
	want := "Russian Missiles Pound Kyiv Hours Before Truce|The New York Times\nCuba & allies meet|Reuters\n" +
		"Airstrikes reported across Yemen|BBC News\nAttacks reported in Mozambique|BBC News\nPope adopts a puppy|BBC News"
	if s := strings.Join(got, "\n"); s != want {
		t.Fatalf("got\n%s\nwant\n%s", s, want)
	}

	now := time.Now()
	list[1].title = strings.Repeat("ñandú ", 40)
	lines := formatTitles(list, now.Add(-12*time.Minute), now)
	if len(lines) != 6 || !strings.Contains(lines[0], "updated 12 min ago") {
		t.Fatalf("lines %q", lines)
	}
	if !strings.Contains(lines[1], "· The New York Times · 52m\x03 \x0312") || !strings.HasSuffix(lines[1], " https://example.org/kyiv") {
		t.Errorf("first headline: %q", lines[1])
	}
	if !strings.Contains(lines[2], "ñandú… ") || len([]rune(lines[2])) > 150 {
		t.Errorf("long headline not clipped at a word: %q", lines[2])
	}
}

func TestTitlesCacheAndCooldown(t *testing.T) {
	hits, down := titlesServer(t)
	n, out := newCaptureNetwork(t, &config.Config{})
	say := func(target, nick string) []string {
		before := len(out.all())
		n.handleCommand(target, "!titles", nick, nick+"!u@h")
		return out.all()[before:]
	}

	if got := say("#chan", "ana"); len(got) != 6 || !strings.HasPrefix(got[0], "PRIVMSG #chan ") ||
		!strings.HasSuffix(got[1], "🔗\x1f\x03 https://s.test/kyiv") || strings.Contains(got[2], "🔗") {
		t.Fatalf("first use: %q", got)
	}
	if got := say("#Chan", "bob"); len(got) != 1 || !strings.HasPrefix(got[0], "NOTICE bob ") || !strings.Contains(got[0], "/msg bot !titles") {
		t.Fatalf("inside the cooldown: %q", got)
	}
	for range 2 {
		if got := say("bob", "bob"); len(got) != 6 {
			t.Fatalf("private message: %q", got)
		}
	}
	if got := say("#other", "bob"); len(got) != 6 {
		t.Fatalf("other channel: %q", got)
	}
	if hits.Load() != 1 {
		t.Fatalf("%d requests, want 1", hits.Load())
	}

	// Past the cooldown and the 30 minutes, with the feed down: old list, one attempt, then a pause.
	down.Store(true)
	titles.shown = nil
	titles.fetched, titles.tried = time.Now().Add(-3*time.Hour), time.Now().Add(-3*time.Hour)
	if got := say("#chan", "ana"); len(got) != 6 || !strings.Contains(got[0], "updated 3h ago") {
		t.Fatalf("feed down: %q", got)
	}
	say("ana", "ana")
	if hits.Load() != 2 {
		t.Fatalf("%d requests, want 2 (no retry inside titlesRetry)", hits.Load())
	}
	titles.tried = time.Now().Add(-titlesRetry)
	down.Store(false)
	if got := say("ana", "ana"); !strings.Contains(got[0], "updated just now") {
		t.Fatalf("feed back: %q", got)
	}
}

func TestTitlesUnavailableAndFallback(t *testing.T) {
	hits, down := titlesServer(t)
	down.Store(true)
	n, out := newCaptureNetwork(t, &config.Config{})
	n.handleTitlesCommand("#chan", "ana")
	if got := out.all(); len(got) != 1 || !strings.Contains(got[0], "unavailable") {
		t.Fatalf("no list at all: %q", got)
	}
	if len(titles.shown) != 0 {
		t.Fatal("a failure must not start the cooldown")
	}

	bad := httptest.NewServer(http.NotFoundHandler())
	defer bad.Close()
	down.Store(false)
	titlesFeeds, titles.tried = []string{bad.URL, titlesFeeds[0]}, time.Time{}
	hits.Store(0)

	// Everybody at once: one fetch, one list in the channel.
	before := len(out.all())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() { n.handleTitlesCommand("#chan", fmt.Sprint("nick", i)) })
	}
	wg.Wait()
	var msgs, notices int
	for _, l := range out.all()[before:] {
		if strings.HasPrefix(l, "NOTICE ") {
			notices++
		} else {
			msgs++
		}
	}
	if hits.Load() != 1 || msgs != 6 || notices != 7 {
		t.Fatalf("requests %d, channel lines %d, notices %d; want 1, 6, 7", hits.Load(), msgs, notices)
	}
}
