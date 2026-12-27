package web

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"botIAask/config"
	"botIAask/irc"
	"botIAask/lurkquest"
)

func gamesTest(t *testing.T) (s *Server, do func(h http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder) {
	t.Helper()
	cfg := &config.Config{}
	off := false
	cfg.IRC.Networks = []config.IRCNetworkConfig{{Name: "libera", Server: "irc.libera.chat", Port: 6697, Nickname: "bot",
		Channels: []config.IRChannel{{Name: "#a", AutoJoin: &off}, {Name: "#b", AutoJoin: &off}}}}
	s, cookie, csrf := setupNetworkEditTest(t, cfg)
	return s, func(h http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if method != http.MethodOptions { // OPTIONS stands for "no session" here
			req.AddCookie(cookie)
			req.Header.Set("X-CSRF-Token", csrf)
		}
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec
	}
}

// PUT replaces one network's games (validated, persisted) and joins their channels.
func TestGamesSettings(t *testing.T) {
	s, do := gamesTest(t)
	if rec := do(s.handleGames, http.MethodPut, "/api/games", `{"network":"LIBERA","games":[{"channel":"#A","speed":200,"penalty":-1},{"channel":"#b","paused":true},{"channel":"#new","guest":true}]}`); rec.Code != 200 ||
		!strings.Contains(rec.Body.String(), `{"channel":"#A","paused":false,"guest":false,"speed":200,"penalty":-1,"events":0,"board_hours":0}`) ||
		!strings.Contains(rec.Body.String(), `"known":["#a","#b","#new"]`) ||
		!strings.Contains(rec.Body.String(), `"speed":100,"penalty":100,"events":100,"board_hours":6}`) {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{`[{"channel":"#a b"}]`, `[{"channel":"*"}]`, `[{"channel":"#a","speed":-1}]`, `[{"channel":"#a","speed":10001}]`, `[{"channel":"#a","events":1001}]`, `[{"channel":"#a","board_hours":169}]`} {
		if rec := do(s.handleGames, http.MethodPut, "/api/games", `{"network":"libera","games":`+bad+`}`); rec.Code != 400 {
			t.Fatalf("%s accepted: %d", bad, rec.Code)
		}
	}
	saved, err := config.LoadConfig(config.DefaultConfigPath)
	if err != nil || len(saved.IRC.Networks[0].Games) != 3 {
		t.Fatalf("not persisted: %v %+v", err, saved)
	}
	if ch := saved.IRC.Networks[0].Channels; !ch[0].AutoJoinEnabled() || ch[1].AutoJoinEnabled() || !ch[2].AutoJoinEnabled() {
		t.Fatalf("only running games join their channel: %+v", ch)
	}
	for _, h := range []http.HandlerFunc{s.handleGames, s.handleGameRealm} {
		if rec := do(h, http.MethodOptions, "/api/games", ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("without a session: %d", rec.Code)
		}
	}
}

// The realm view and the hero edits, on a game that is switched off: no IRC connection needed.
func TestGameRealm(t *testing.T) {
	s, do := gamesTest(t)
	store, err := lurkquest.OpenStore(filepath.Join(t.TempDir(), "games.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	g, _ := lurkquest.Load(nil)
	for _, n := range []string{"alice", "bob"} {
		if err := g.Join(n, "Tester"); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Save("libera", "#a", g); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.CloneConfig(s.getConfig())
	if err != nil {
		t.Fatal(err)
	}
	cfg.IRC.Networks[0].Games = []config.ChannelGame{{Channel: "#a", Paused: true, Speed: 200}}
	s.bot = irc.NewBot(cfg, nil)
	s.bot.SetGamesStore(store)

	get := "/api/games/realm?network=libera&channel=%23a"
	// a level 0 hero needs 600 s; at 200% that is 300, also while the game is off
	if rec := do(s.handleGameRealm, http.MethodGet, get, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"next":300,`) || !strings.Contains(rec.Body.String(), `"running":false`) || strings.Count(rec.Body.String(), `"class":"Tester"`) != 2 {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(s.handleGameRealm, http.MethodGet, "/api/games/realm?network=libera&channel=%23b", ""); rec.Code != 404 {
		t.Fatalf("a channel without a game: %d", rec.Code)
	}
	post := func(rest string) *httptest.ResponseRecorder {
		return do(s.handleGameRealm, http.MethodPost, "/api/games/realm", `{"network":"libera","channel":"#A",`+rest+`}`)
	}
	if rec := post(`"action":"edit","nick":"alice","hero":{"nick":"alice","class":"Boss","side":"light","level":7}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"class":"Boss","side":"light","level":7`) {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body.String())
	}
	if rec := post(`"action":"del","nick":"bob"`); rec.Code != 200 || strings.Contains(rec.Body.String(), `"bob"`) {
		t.Fatalf("del: %d %s", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{`"action":"del","nick":"bob"`, `"action":"event","event":"duel"`, `"action":"nuke"`} {
		if rec := post(bad); rec.Code != 400 {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	if back, err := store.Load("libera", "#a"); err != nil || len(back.Realm().Heroes) != 1 || back.Realm().Heroes[0].Level != 7 {
		t.Fatalf("not saved at once: %v", err)
	}
	if rec := post(`"action":"reset"`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"heroes":[]`) {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body.String())
	}
}
