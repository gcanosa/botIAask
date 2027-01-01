package irc

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"botIAask/internal/httpx"
	"botIAask/meta"
)

const (
	titlesCount    = 5
	titlesTTL      = 30 * time.Minute // a list this old is fetched again, but only when somebody asks
	titlesRetry    = 2 * time.Minute  // wait after a failed fetch
	titlesCooldown = 5 * time.Minute  // per channel: the list is several lines, and the same for everybody
	titlesMaxRunes = 110
)

// titlesFeeds are tried in order (var so tests can swap it). Google's order is a ranking over many
// outlets, so its first items are the big stories; BBC is the spare. They are not in rss.feed_urls
// on purpose: everything there is announced and stored.
var titlesFeeds = []string{
	"https://news.google.com/rss/headlines/section/topic/WORLD?hl=en-US&gl=US&ceid=US:en",
	"https://feeds.bbci.co.uk/news/world/rss.xml",
}

type headline struct {
	title, source string
	link          string    // the feed's link; addLinks turns it into a short one, or ""
	at            time.Time // zero when the feed gives no usable date
}

// titlesBoard is the one list every channel and network shares.
type titlesBoard struct {
	mu             sync.Mutex // held during a fetch, so people asking at once cause one request
	list           []headline
	fetched, tried time.Time

	shownMu sync.Mutex
	shown   map[string]time.Time // network+channel -> last time the list was printed there
}

var titles titlesBoard

// get returns the list and when it was fetched. If no feed answers, the old list (or none) stays.
// shortener is the preferred service for the links of a new list.
func (t *titlesBoard) get(shortener string) ([]headline, time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Since(t.fetched) < titlesTTL || time.Since(t.tried) < titlesRetry {
		return t.list, t.fetched
	}
	t.tried = time.Now()
	for _, feed := range titlesFeeds {
		list, err := fetchTitles(feed)
		if err != nil {
			log.Printf("[TITLES] %s: %v", feed, err)
			continue
		}
		addLinks(list, shortener)
		t.list, t.fetched = list, time.Now()
		break
	}
	return t.list, t.fetched
}

// claim reports whether the list may be printed in channel now; if not, when it last was.
func (t *titlesBoard) claim(network, channel string) (last time.Time, ok bool) {
	t.shownMu.Lock()
	defer t.shownMu.Unlock()
	key := network + "\x00" + strings.ToLower(channel)
	if last = t.shown[key]; time.Since(last) < titlesCooldown {
		return last, false
	}
	if t.shown == nil {
		t.shown = map[string]time.Time{}
	}
	t.shown[key] = time.Now()
	return last, true
}

func fetchTitles(feed string) ([]headline, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feed, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", meta.Name+"/"+meta.Version)
	resp, err := latestHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var doc struct {
		Items []struct {
			Title  string `xml:"title"`
			Link   string `xml:"link"`
			Source string `xml:"source"` // Google only: the outlet, also at the end of the title
			Date   string `xml:"pubDate"`
		} `xml:"channel>item"`
	}
	if err := httpx.DecodeXML(resp.Body, httpx.MaxBody, &doc); err != nil {
		return nil, err
	}
	var all []headline
	for _, it := range doc.Items {
		h := headline{title: oneLine(it.Title), source: oneLine(it.Source), link: strings.TrimSpace(it.Link)}
		if h.source == "" {
			h.source = "BBC News"
		}
		h.title = strings.TrimSuffix(h.title, " - "+h.source)
		h.at, _ = time.Parse(time.RFC1123, strings.TrimSpace(it.Date))
		if h.title != "" {
			all = append(all, h)
		}
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no headlines in the feed")
	}
	return pickTitles(all), nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// pickTitles keeps the feed's order and skips a headline about a story that is already in the
// list, so one big event doesn't fill it.
func pickTitles(all []headline) []headline {
	var out []headline
	var seen []string
	for _, h := range all {
		words := titleWords(h.title)
		if slices.ContainsFunc(words, func(w string) bool { return slices.Contains(seen, w) }) {
			continue
		}
		if out, seen = append(out, h), append(seen, words...); len(out) == titlesCount {
			break
		}
	}
	return out
}

var titleWordRe = regexp.MustCompile(`[\p{L}\p{N}]+`)

// titleStem is how much of a word counts: "Ukraine" and "Ukrainian" are the same story.
const titleStem = 5

// titleSame maps stems that name one country but don't start alike.
var titleSame = map[string]string{
	"chine": "china", "irani": "iran", "iraqi": "iraq", "frenc": "franc", "briti": "brita", "spani": "spain",
	"turki": "turke", "greek": "greec", "swedi": "swede", "polis": "polan", "danis": "denma", "irish": "irela",
	"kyiv": "ukrai", "mosco": "russi", "kreml": "russi", "putin": "russi", "zelen": "ukrai", "havan": "cuba",
	"cuban": "cuba", "netan": "israe", "gaza": "israe", "pales": "israe", "beiji": "china", "tehra": "iran",
}

// titleCommon are stems that say nothing about which story it is.
// ponytail: word overlap with a hand-made list; a miss costs one repeated or skipped headline.
var titleCommon = func() map[string]bool {
	m := map[string]bool{}
	for w := range strings.FieldsSeq(`
		about across after again ahead all along also amid among and any are around back been befor behin
		being betwe but can come could day days did does down durin each early end even ever every few first
		five for four from full get gets give go goes had has have he her here his hold how into its just
		keep last late lates least left less like live long look made make many may month more most much must
		near never new news next night not now off old once one only open other our out over own part past
		put says said saw see seen set she shoul show since six some still such take than that the their them
		then there these they this those three throu time to today told too took top two under until updat
		upon use very want wants was way week weeks well were what when where which while who whose why will
		with withi won would year years yet you your
		accus actio agree aid air airst alert amer ameri annou appea armed army arres attac ban bans begin
		biggs block blow bomb borde calls call case charg chief child citie city civil claim clash condem
		confi confl count court crash crisi dead deadl deal death defen deman deplo destr die died dies
		drone elect emerg enemy expla explo face faces fail falls famil fear fears feder fight fire fired
		force forei found free gover group gun hit hits hosta hours house human hundr injur inter inves
		issue jail join key kill kille kills launc law lawma lead leade leavi major man march media meet
		meeti men milit minis missi move murde natio north south east west easte weste north offic oil
		opera order parli party peace peopl plan plans plane polic polit power presi press priso prime
		probe prote publi raid raids raise reach regim regio repor respo retur rise risk rival rule run
		sanct scien secur seek sees senio sente shoot shot sourc speak spoke stand start state stop storm
		strik suppo suspe talk talks targe tensi terro testi thous threa toll trade trial troop truce trump
		turn unite urge urges viola visit vote votes vows war warn warni warns wars weapo win wins woman
		women work world wound cease donal`) {
		m[w] = true
	}
	return m
}()

// titleWords returns the stems that identify what a headline is about, mostly names.
func titleWords(title string) []string {
	var out []string
	for _, w := range titleWordRe.FindAllString(strings.ToLower(title), -1) {
		r := []rune(w)
		if len(r) < 3 || r[0] >= '0' && r[0] <= '9' {
			continue
		}
		w = string(r[:min(titleStem, len(r))])
		if titleCommon[w] {
			continue
		}
		if s, ok := titleSame[w]; ok {
			w = s
		}
		out = append(out, w)
	}
	return out
}

func titlesAgo(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	}
	return humanizeDuration(d) + " ago"
}

func formatTitles(list []headline, fetched, now time.Time) []string {
	lines := []string{"\x0304,01[TITLES]\x03 🌍 " + ircBold + "World news" + ircBold + " \x0314· updated " + titlesAgo(now.Sub(fetched)) + "\x03"}
	for i, h := range list {
		title := h.title
		if r := []rune(title); len(r) > titlesMaxRunes {
			title = string(r[:titlesMaxRunes])
			if cut := strings.LastIndexByte(title, ' '); cut > 0 {
				title = title[:cut]
			}
			title += "…"
		}
		if i == 0 {
			title = ircBold + title + ircBold
		}
		tail := " \x0314· " + h.source
		if !h.at.IsZero() {
			tail += " · " + humanizeDuration(now.Sub(h.at))
		}
		tail += "\x03"
		if h.link != "" {
			tail += " \x0312\x1f🔗\x1f\x03 " + h.link
		}
		lines = append(lines, fmt.Sprintf("%s %d %s %s%s", ircYellow, i+1, ircEnd, title, tail))
	}
	return lines
}

// handleTitlesCommand prints the top world headlines (!titles), at most once per titlesCooldown in
// a channel; whoever asks again sooner gets a private notice instead.
func (b *ircNetwork) handleTitlesCommand(target, sender string) {
	list, fetched := titles.get(b.getCfg().RSS.URLShortener)
	if len(list) == 0 {
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: titles: news unavailable right now, try again in a few minutes", sender)))
		return
	}
	if ircChannelTarget(target) {
		if last, ok := titles.claim(b.name, target); !ok {
			nick := b.netCfg().Nickname
			if b.conn != nil && b.conn.CurrentNick() != "" {
				nick = b.conn.CurrentNick()
			}
			b.sendNotice(sender, fmt.Sprintf("Headlines were shown in %s %s. For your own copy: /msg %s %stitles",
				target, titlesAgo(time.Since(last)), nick, b.pfx()))
			return
		}
	}
	for _, l := range formatTitles(list, fetched, time.Now()) {
		b.sendPrivmsg(target, b.sanitize(l))
	}
}
