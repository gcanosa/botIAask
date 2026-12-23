package web

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"

	"botIAask/config"
)

// editConfig applies fn to the config and saves it. fn rejects an edit by returning (http status,
// error). The edit is made on a fresh copy that replaces s.cfg only once it is on disk, so a rejected
// or unsaved edit never drifts into memory (where the next unrelated save would write it out).
// It starts from the file, not from s.cfg: !join, !part and !news start|stop save the file without
// telling the dashboard, and starting from our own copy would undo them.
func (s *Server) editConfig(fn func(cfg *config.Config) (status int, err error)) (int, error) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	next, err := config.LoadConfig(config.DefaultConfigPath)
	if errors.Is(err, fs.ErrNotExist) {
		next, err = config.CloneConfig(s.cfg)
	}
	if err != nil {
		return http.StatusInternalServerError, fmt.Errorf("Failed to read config: %w", err)
	}
	if status, err := fn(next); err != nil {
		return status, err
	}
	if err := config.SaveConfig(config.DefaultConfigPath, next); err != nil {
		return http.StatusInternalServerError, fmt.Errorf("Failed to save config: %w", err)
	}
	s.cfg = next
	return 0, nil
}

// mutateConfig is editConfig for handlers: it reports whether the edit was saved; on false the error
// response has already been written. The caller must rehash; settings that are applied without a
// rehash go through mutateLive.
func (s *Server) mutateConfig(w http.ResponseWriter, fn func(cfg *config.Config) (status int, err error)) bool {
	if status, err := s.editConfig(fn); err != nil {
		http.Error(w, err.Error(), status)
		return false
	}
	return true
}

// mutateLive is mutateConfig for settings applied without a rehash. The bot's own copy gets the same
// edit: IRC commands that change the config (!join, !aop, !gh add) save that copy, and would
// otherwise write the old value back.
func (s *Server) mutateLive(w http.ResponseWriter, fn func(cfg *config.Config) (status int, err error)) bool {
	oldInterval := s.getConfig().RSS.IntervalMinutes
	if !s.mutateConfig(w, fn) {
		return false
	}
	live := s.getConfig()
	if s.bot != nil {
		if err := s.bot.UpdateConfig(func(c *config.Config) { _, _ = fn(c) }); err != nil {
			log.Printf("web: settings saved, but the bot keeps the old ones until a rehash: %v", err)
		}
		live = s.bot.GetConfig()
	}
	// The RSS fetcher shares the bot's copy (!news on|off edits it in place).
	switch {
	case s.rssFetcher == nil:
	case live.RSS.IntervalMinutes != oldInterval:
		s.rssFetcher.ApplyConfig(live) // restarts the loop for the new interval
	default:
		s.rssFetcher.SetConfig(live)
	}
	return true
}

// adminList returns the admin hostmask slice an edit targets: the global admin.admins for an empty
// network, otherwise that network's own list. ok is false for an unknown network.
func adminList(cfg *config.Config, network string) (list *[]string, ok bool) {
	if network == "" {
		return &cfg.Admin.Admins, true
	}
	i := config.IRCNetworkIndex(cfg.IRC.Networks, network)
	if i < 0 {
		return nil, false
	}
	return &cfg.IRC.Networks[i].Admins, true
}
