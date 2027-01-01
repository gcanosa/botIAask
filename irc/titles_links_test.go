package irc

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTitleLinks(t *testing.T) {
	broken := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case broken:
			w.WriteHeader(http.StatusTooManyRequests)
		case r.Method == http.MethodGet && r.URL.Path == "/rss/articles/ABC":
			fmt.Fprint(w, `<c-wiz data-n-a-sg="SIG" data-n-a-ts="1700"></c-wiz>`)
		case r.Method == http.MethodPost && strings.Contains(r.FormValue("f.req"), `\"ABC\",1700,\"SIG\"`):
			fmt.Fprint(w, ")]}'\n\n"+`[["wrb.fr","Fbv4je","[\"garturlres\",\"https://paper.test/a?x\\u003d1\",1]",null],["di",9]]`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	oldNews, oldShorten, oldWait := googleNews, shortenTitle, titlesLinkWait
	defer func() { googleNews, shortenTitle, titlesLinkWait = oldNews, oldShorten, oldWait }()
	googleNews = srv.URL
	var asked string
	shortenTitle = func(link, service string) string { asked = service + " " + link; return "https://s.test/1" }

	feedLink := srv.URL + "/rss/articles/ABC?oc=5"
	if got := titleLink(feedLink, "is.gd"); got != "https://s.test/1" || asked != "is.gd https://paper.test/a?x=1" {
		t.Errorf("article link: got %q, shortened %q", got, asked)
	}
	broken = true
	if got := titleLink(feedLink, ""); got != "https://s.test/1" || asked != " "+feedLink {
		t.Errorf("lookup broken, want Google's link shortened: got %q, shortened %q", got, asked)
	}
	shortenTitle = func(link, _ string) string { return link } // every shortener failed
	if got := titleLink("https://long.test/"+strings.Repeat("x", 300), ""); got != "" {
		t.Errorf("long link kept: %q", got)
	}
	if got := titleLink("https://www.bbc.co.uk/news/articles/c1", ""); got == "" {
		t.Error("a link that is short enough was dropped")
	}
	for _, bad := range []string{"", "javascript:alert(1)", "/news"} {
		if got := titleLink(bad, ""); got != "" {
			t.Errorf("titleLink(%q) = %q", bad, got)
		}
	}

	// One slow link must not hold the list back or cost the others theirs.
	titlesLinkWait = 200 * time.Millisecond
	release, finished := make(chan struct{}), make(chan struct{})
	shortenTitle = func(link, _ string) string {
		if strings.Contains(link, "slow") {
			defer close(finished)
			<-release
		}
		return link
	}
	list := []headline{{link: "https://a.test/slow"}, {link: "https://a.test/fast"}}
	addLinks(list, "")
	if list[0].link != "" || list[1].link != "https://a.test/fast" {
		t.Errorf("slow link: %+v", list)
	}
	close(release)
	<-finished // before the deferred restore of the vars it read
}

func TestGoogleAnswerRejects(t *testing.T) {
	for _, body := range []string{"", "<html>", ")]}'\n[[\"wrb.fr\",\"Fbv4je\",null]]", `[["wrb.fr","Fbv4je","[\"garturlres\",\"javascript:x\"]"]]`, `[["wrb.fr"]]`, `[[1,`} {
		if got, err := googleAnswer([]byte(body)); err == nil {
			t.Errorf("googleAnswer(%q) = %q, want an error", body, got)
		}
	}
}
