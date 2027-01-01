package irc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"botIAask/internal/guard"
	"botIAask/internal/httpx"
	"botIAask/rss"
)

// vars so tests can swap them.
var (
	googleNews     = "https://news.google.com"
	shortenTitle   = rss.ShortenURLWithService
	titlesLinkWait = 12 * time.Second
)

// titlesMaxLink drops a link that is still long because every shortener failed (Google's run to
// 700+ characters); a plain BBC link fits.
const titlesMaxLink = 80

// addLinks replaces the feed links with short ones to the articles, all at the same time. It waits
// at most titlesLinkWait: a headline without a link is better than a list that comes too late.
func addLinks(list []headline, shortener string) {
	type short struct {
		i    int
		link string
	}
	done := make(chan short, len(list))
	for i := range list {
		link := list[i].link
		list[i].link = ""
		guard.Go("titleLink", func() { done <- short{i, titleLink(link, shortener)} })
	}
	timeout := time.After(titlesLinkWait)
	for range list {
		select {
		case s := <-done:
			list[s.i].link = s.link
		case <-timeout:
			log.Printf("[TITLES] links not ready after %s, left out", titlesLinkWait)
			return
		}
	}
}

// titleLink returns a short link to the article behind a feed link, or "".
func titleLink(link, shortener string) string {
	if !webLink(link) {
		return ""
	}
	if strings.HasPrefix(link, googleNews+"/rss/articles/") {
		article, err := googleArticle(link)
		if err != nil {
			log.Printf("[TITLES] article address: %v (using Google's link)", err)
		} else {
			link = article
		}
	}
	if link = shortenTitle(link, shortener); len(link) > titlesMaxLink {
		return ""
	}
	return link
}

func webLink(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

var (
	googleSigRe = regexp.MustCompile(`data-n-a-sg="([^"]+)"`)
	googleTsRe  = regexp.MustCompile(`data-n-a-ts="(\d+)"`)
)

// googleArticle finds the address behind a Google News feed link. The link itself leads to a page
// that redirects with JavaScript, after a cookie-consent page in the EU; this makes the call that
// page makes. Not a documented API: callers must cope with an error.
func googleArticle(link string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	page, err := googleDo(ctx, http.MethodGet, link, "")
	if err != nil {
		return "", err
	}
	sig, ts := googleSigRe.FindSubmatch(page), googleTsRe.FindSubmatch(page)
	if sig == nil || ts == nil {
		return "", errors.New("no signature in Google's page")
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(link, googleNews+"/rss/articles/"), "?")
	args, err := json.Marshal([]any{
		"garturlreq",
		json.RawMessage(`[["X","X",["X","X"],null,null,1,1,"US:en",null,1,null,null,null,null,null,0,1],"X","X",1,[1,1,1],1,1,null,0,0,null,0]`),
		id, json.RawMessage(ts[1]), string(sig[1]),
	})
	if err != nil {
		return "", err
	}
	call, err := json.Marshal([][][]string{{{"Fbv4je", string(args)}}})
	if err != nil {
		return "", err
	}
	body, err := googleDo(ctx, http.MethodPost, googleNews+"/_/DotsSplashUi/data/batchexecute", url.Values{"f.req": {string(call)}}.Encode())
	if err != nil {
		return "", err
	}
	return googleAnswer(body)
}

// googleAnswer reads )]}' [["wrb.fr","Fbv4je","[\"garturlres\",\"<address>\",1]",...],...]
func googleAnswer(body []byte) (string, error) {
	var rows [][]any
	if i := bytes.IndexByte(body, '['); i >= 0 {
		if err := json.NewDecoder(bytes.NewReader(body[i:])).Decode(&rows); err != nil {
			return "", fmt.Errorf("Google's answer: %w", err)
		}
	}
	for _, row := range rows {
		if len(row) < 3 || row[0] != "wrb.fr" {
			continue
		}
		text, _ := row[2].(string)
		var res []any
		if json.Unmarshal([]byte(text), &res) != nil || len(res) < 2 {
			continue
		}
		if link, _ := res[1].(string); webLink(link) {
			return link, nil
		}
	}
	return "", errors.New("no address in Google's answer")
}

func googleDo(ctx context.Context, method, addr, form string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, addr, strings.NewReader(form))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36")
	req.Header.Set("Cookie", "SOCS=CAI") // skips the EU cookie-consent page, as in youtube.go
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	}
	resp, err := latestHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Google: HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, httpx.MaxBody))
}
