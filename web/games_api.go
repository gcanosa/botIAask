package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"botIAask/config"
	"botIAask/lurkquest"
)

// networkGames is one network's part of the dashboard's LurkQuest settings table.
type networkGames struct {
	Name  string               `json:"name"`
	Known []string             `json:"known"` // configured channels, offered as rows
	Games []config.ChannelGame `json:"games"`
}

// handleGames reads all networks' LurkQuest channels (GET) or replaces one network's list (PUT
// {network, games}); the rehash starts, stops or retunes the live games. A running game's channel
// is joined.
func (s *Server) handleGames(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		var req struct {
			Network string               `json:"network"`
			Games   []config.ChannelGame `json:"games"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		list, err := config.NormalizeGames(req.Games)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !s.mutateConfig(w, func(cfg *config.Config) (int, error) {
			i := config.IRCNetworkIndex(cfg.IRC.Networks, strings.TrimSpace(req.Network))
			if i < 0 {
				return http.StatusNotFound, errors.New("Unknown network")
			}
			cfg.IRC.Networks[i].Games = list
			for _, g := range list {
				if !g.Paused {
					cfg.IRC.Networks[i].EnsureAutoJoin(g.Channel)
				}
			}
			return 0, nil
		}) {
			return
		}
		if err := s.runFullRehashFromWeb("web (LurkQuest)"); err != nil {
			http.Error(w, "Saved but failed to apply: "+err.Error(), http.StatusInternalServerError)
			return
		}
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	nets := []networkGames{}
	for _, n := range s.getConfig().IRC.Networks {
		ng := networkGames{Name: n.Name, Known: []string{}, Games: append([]config.ChannelGame{}, n.Games...)}
		for _, c := range n.Channels {
			ng.Known = append(ng.Known, c.Name)
		}
		nets = append(nets, ng)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"networks": nets, "defaults": config.ChannelGame{}.Resolved(), "events": lurkquest.EventNames()})
}

// handleGameRealm shows one channel's realm (GET ?network=&channel=) or changes it (POST {network,
// channel, action: event|edit|del|reset, ...}); both answer with the realm as it is afterwards.
func (s *Server) handleGameRealm(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdmin(w, r) {
		return
	}
	if s.bot == nil {
		http.Error(w, "IRC bot not running", http.StatusServiceUnavailable)
		return
	}
	req := struct {
		Network string           `json:"network"`
		Channel string           `json:"channel"`
		Action  string           `json:"action"`
		Event   string           `json:"event"`
		Nick    string           `json:"nick"`
		Hero    lurkquest.Change `json:"hero"`
	}{Network: r.URL.Query().Get("network"), Channel: r.URL.Query().Get("channel")}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Bad request", http.StatusBadRequest)
			return
		}
		if err := s.bot.EditGame(req.Network, req.Channel, func(g *lurkquest.Game) error {
			switch req.Action {
			case "event":
				return g.Trigger(req.Event)
			case "edit":
				return g.Edit(req.Nick, req.Hero)
			case "del":
				return g.Remove(req.Nick)
			case "reset":
				g.Reset()
				return nil
			}
			return errors.New("unknown action")
		}); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	state, err := s.bot.GameState(req.Network, req.Channel)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	for i := range state.News {
		state.News[i].Text = strings.TrimSpace(ircFormatRe.ReplaceAllString(state.News[i].Text, ""))
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(state)
}
