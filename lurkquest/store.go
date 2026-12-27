package lurkquest

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"

	"botIAask/db"
	"botIAask/internal/ircfold"
)

// Store is data/games.db: one saved realm per network and channel.
// ponytail: the whole realm is one JSON value, rewritten on each save (500 heroes = ~150 KB); one
// row per hero if that ever gets slow.
type Store struct {
	db *sql.DB
	mu sync.Mutex // saves happen one at a time, so an older state never lands on a newer one
}

func OpenStore(path string) (*Store, error) {
	sqldb, err := db.OpenDatabase(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}
	if _, err := sqldb.Exec(`
		CREATE TABLE IF NOT EXISTS lurkquest (
			network TEXT NOT NULL,
			channel TEXT NOT NULL,
			state   TEXT NOT NULL,
			updated DATETIME DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (network, channel)
		)`); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to create table: %w", err)
	}
	return &Store{db: sqldb}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Load returns the channel's saved game, a new one if there is none. A game that can't be read is
// an error: starting over would overwrite it.
func (s *Store) Load(network, channel string) (*Game, error) {
	var state []byte
	err := s.db.QueryRow(`SELECT state FROM lurkquest WHERE network = ? AND channel = ?`, strings.ToLower(network), ircfold.Nick(channel)).Scan(&state)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return Load(state)
}

// Save stores the game if it changed since the last save.
func (s *Store) Save(network, channel string, g *Game) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, err := g.State()
	if err != nil || state == nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO lurkquest (network, channel, state) VALUES (?, ?, ?)
		ON CONFLICT (network, channel) DO UPDATE SET state = excluded.state, updated = CURRENT_TIMESTAMP`,
		strings.ToLower(network), ircfold.Nick(channel), string(state)); err != nil {
		g.Unsaved()
		return err
	}
	return nil
}
