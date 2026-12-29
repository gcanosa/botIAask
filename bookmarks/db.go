package bookmarks

import (
	"botIAask/db"
	"botIAask/internal/ircfold"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

type Bookmark struct {
	ID        int       `json:"id"`
	Network   string    `json:"network"`
	URL       string    `json:"url"`
	Nickname  string    `json:"nickname"`
	Hostname  string    `json:"hostname"`
	Timestamp time.Time `json:"timestamp"`
}

type Database struct {
	db *sql.DB
}

// Reminder is a user-owned note keyed by a short public_id (hex, like paste tickets).
// DueAt nil means the legacy "deliver on next join" behavior; a set DueAt is a
// timed reminder the scheduler fires once at that time, then deletes. Network is the
// IRC network (config.IRCNetworkConfig.Name) the reminder was created on/for.
type Reminder struct {
	PublicID  string     `json:"public_id"`
	Network   string     `json:"network"`
	OwnerNick string     `json:"owner_nick"`
	Note      string     `json:"note"`
	CreatedAt time.Time  `json:"created_at"`
	DueAt     *time.Time `json:"due_at,omitempty"`
}

// Tell is a message left for a nick on a given network, delivered when that nick is
// next seen there.
type Tell struct {
	PublicID  string    `json:"public_id"`
	Network   string    `json:"network"`
	FromNick  string    `json:"from_nick"`
	ToNick    string    `json:"to_nick"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"created_at"`
}

// Seen records the last observed activity for a nick on a given network. For Action "nick",
// Message is the new nick. Account, User and Host only serve to recognize the person: never show them.
type Seen struct {
	Network  string    `json:"network"`
	Nick     string    `json:"nick"`
	Channel  string    `json:"channel"`
	Action   string    `json:"action"`
	Message  string    `json:"message"`
	LastSeen time.Time `json:"last_seen"`
	Account  string    `json:"-"` // services login, "" = none or unknown
	User     string    `json:"-"`
	Host     string    `json:"-"`
}

func NewDatabase(dbPath string) (*Database, error) {
	sqldb, err := db.OpenDatabase(dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open bookmarks database: %w", err)
	}
	// Fresh DBs get (network, url) uniqueness directly, so the same URL can be bookmarked
	// independently on two networks. Existing DBs (global UNIQUE on url alone) are
	// rebuilt onto this shape by migrateBookmarksNetworkKey below.
	_, err = sqldb.Exec(`
		CREATE TABLE IF NOT EXISTS bookmarks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			network TEXT NOT NULL DEFAULT '',
			url TEXT NOT NULL,
			nickname TEXT,
			hostname TEXT,
			timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(network, url)
		)
	`)
	if err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to create bookmarks table: %w", err)
	}
	if err := migrateBookmarksNetworkKey(sqldb); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to migrate bookmarks table: %w", err)
	}

	// After the v2 migration (which recreates the table) so the index survives it.
	_, _ = sqldb.Exec(`CREATE INDEX IF NOT EXISTS idx_bookmarks_timestamp ON bookmarks(timestamp)`)

	_, err = sqldb.Exec(`
		CREATE TABLE IF NOT EXISTS reminders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			public_id TEXT NOT NULL UNIQUE,
			owner_nick TEXT NOT NULL,
			note TEXT NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)
	`)
	if err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to create reminders table: %w", err)
	}

	_, _ = sqldb.Exec(`CREATE INDEX IF NOT EXISTS idx_reminders_owner_nick ON reminders (owner_nick)`)

	// Per-nick !weather defaults (weather.go).
	if _, err := sqldb.Exec(`
		CREATE TABLE IF NOT EXISTS weather_prefs (
			network TEXT NOT NULL,
			nick_fold TEXT NOT NULL,
			city TEXT NOT NULL DEFAULT '',
			fahr INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (network, nick_fold)
		)
	`); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to create weather_prefs table: %w", err)
	}

	// Migration: due_at for timed reminders (NULL = legacy on-join delivery).
	// Project convention: tolerate the "duplicate column" error on re-runs.
	if _, err := sqldb.Exec(`ALTER TABLE reminders ADD COLUMN due_at DATETIME`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		sqldb.Close()
		return nil, fmt.Errorf("failed to add reminders.due_at: %w", err)
	}
	// Migration: network (IRC network name a reminder was created on), for multi-network scoping.
	if _, err := sqldb.Exec(`ALTER TABLE reminders ADD COLUMN network TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		sqldb.Close()
		return nil, fmt.Errorf("failed to add reminders.network: %w", err)
	}

	if _, err = sqldb.Exec(`
		CREATE TABLE IF NOT EXISTS tells (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			public_id TEXT NOT NULL UNIQUE,
			from_nick TEXT NOT NULL,
			to_fold TEXT NOT NULL,
			to_nick TEXT NOT NULL,
			message TEXT NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)
	`); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to create tells table: %w", err)
	}
	_, _ = sqldb.Exec(`CREATE INDEX IF NOT EXISTS idx_tells_to_fold ON tells (to_fold)`)
	if _, err := sqldb.Exec(`ALTER TABLE tells ADD COLUMN network TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		sqldb.Close()
		return nil, fmt.Errorf("failed to add tells.network: %w", err)
	}
	_, _ = sqldb.Exec(`CREATE INDEX IF NOT EXISTS idx_tells_network_to_fold ON tells (network, to_fold)`)

	// seen's primary key is (network, nick_fold) so !seen doesn't collide across networks
	// that happen to share a nick. Fresh DBs get this shape directly; existing legacy
	// (nick_fold-only PK) DBs are rebuilt by migrateSeenNetworkKey below.
	if _, err = sqldb.Exec(`
		CREATE TABLE IF NOT EXISTS seen (
			network TEXT NOT NULL DEFAULT '',
			nick_fold TEXT NOT NULL,
			nick TEXT NOT NULL,
			channel TEXT,
			action TEXT,
			message TEXT,
			last_seen DATETIME NOT NULL,
			PRIMARY KEY (network, nick_fold)
		)
	`); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to create seen table: %w", err)
	}
	if err := migrateSeenNetworkKey(sqldb); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to migrate seen table: %w", err)
	}
	for _, q := range []string{
		`ALTER TABLE seen ADD COLUMN account TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE seen ADD COLUMN user TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE seen ADD COLUMN host TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := sqldb.Exec(q); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			sqldb.Close()
			return nil, fmt.Errorf("failed to extend seen table: %w", err)
		}
	}
	// Older versions stored the text of private messages; !seen must never be able to repeat it.
	_, _ = sqldb.Exec(`UPDATE seen SET message = '' WHERE COALESCE(channel, '') = '' AND COALESCE(message, '') != ''`)

	if err := migrateReminderOwnerFold(sqldb); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("failed to migrate reminders owner_fold: %w", err)
	}

	return &Database{db: sqldb}, nil
}

// migrateReminderOwnerFold adds the case-folded owner column (like tells.to_fold) so reminder
// lookups for one nick use an index instead of loading every reminder of the network.
func migrateReminderOwnerFold(db *sql.DB) error {
	if _, err := db.Exec(`ALTER TABLE reminders ADD COLUMN owner_fold TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	rows, err := db.Query(`SELECT id, owner_nick FROM reminders WHERE owner_fold = ''`)
	if err != nil {
		return err
	}
	type row struct {
		id   int64
		nick string
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.nick); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(todo) > 0 {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		for _, r := range todo {
			if _, err := tx.Exec(`UPDATE reminders SET owner_fold = ? WHERE id = ?`, IRCCaseFoldNick(strings.TrimSpace(r.nick)), r.id); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	_, err = db.Exec(`CREATE INDEX IF NOT EXISTS idx_reminders_network_owner_fold ON reminders (network, owner_fold)`)
	return err
}

// bookmarksTableColumns returns the set of column names on table (via PRAGMA table_info).
func bookmarksTableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// migrateSeenNetworkKey rebuilds the seen table onto a (network, nick_fold) composite
// primary key if it's still the legacy single-column-PK shape (no network column) —
// a plain ALTER TABLE ADD COLUMN can't change a primary key, so this is a one-time
// create/copy/drop/rename. No-op once the network column already exists.
func migrateSeenNetworkKey(db *sql.DB) error {
	cols, err := bookmarksTableColumns(db, "seen")
	if err != nil {
		return err
	}
	if cols["network"] {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
		CREATE TABLE seen_v2 (
			network TEXT NOT NULL DEFAULT '',
			nick_fold TEXT NOT NULL,
			nick TEXT NOT NULL,
			channel TEXT,
			action TEXT,
			message TEXT,
			last_seen DATETIME NOT NULL,
			PRIMARY KEY (network, nick_fold)
		)`); err != nil {
		return fmt.Errorf("create seen_v2: %w", err)
	}
	if _, err := tx.Exec(`
		INSERT INTO seen_v2 (network, nick_fold, nick, channel, action, message, last_seen)
		SELECT '', nick_fold, nick, channel, action, message, last_seen FROM seen`); err != nil {
		return fmt.Errorf("copy seen rows: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE seen`); err != nil {
		return fmt.Errorf("drop legacy seen: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE seen_v2 RENAME TO seen`); err != nil {
		return fmt.Errorf("rename seen_v2: %w", err)
	}
	return tx.Commit()
}

// migrateBookmarksNetworkKey rebuilds the bookmarks table onto a (network, url) unique
// pair if it's still the legacy shape (global UNIQUE on url alone, no network column) —
// a plain ALTER TABLE ADD COLUMN can't change a UNIQUE constraint, so this is a one-time
// create/copy/drop/rename, mirroring migrateSeenNetworkKey. No-op once network exists.
func migrateBookmarksNetworkKey(db *sql.DB) error {
	cols, err := bookmarksTableColumns(db, "bookmarks")
	if err != nil {
		return err
	}
	if cols["network"] {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
		CREATE TABLE bookmarks_v2 (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			network TEXT NOT NULL DEFAULT '',
			url TEXT NOT NULL,
			nickname TEXT,
			hostname TEXT,
			timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(network, url)
		)`); err != nil {
		return fmt.Errorf("create bookmarks_v2: %w", err)
	}
	if _, err := tx.Exec(`
		INSERT INTO bookmarks_v2 (id, network, url, nickname, hostname, timestamp)
		SELECT id, '', url, nickname, hostname, timestamp FROM bookmarks`); err != nil {
		return fmt.Errorf("copy bookmarks rows: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE bookmarks`); err != nil {
		return fmt.Errorf("drop legacy bookmarks: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE bookmarks_v2 RENAME TO bookmarks`); err != nil {
		return fmt.Errorf("rename bookmarks_v2: %w", err)
	}
	return tx.Commit()
}

// AddBookmark inserts a bookmark scoped to network; the same URL can be bookmarked
// independently on different networks.
func (d *Database) AddBookmark(network, url, nickname, hostname string) (int64, error) {
	res, err := d.db.Exec("INSERT INTO bookmarks (network, url, nickname, hostname) VALUES (?, ?, ?, ?)",
		network, url, nickname, hostname)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// CountReminders returns the total number of stored reminders.
func (d *Database) CountReminders() (int, error) {
	var n int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM reminders`).Scan(&n)
	return n, err
}

func (d *Database) GetBookmarksCount(query string) (int, error) {
	var count int
	var err error
	if query == "" {
		err = d.db.QueryRow("SELECT COUNT(*) FROM bookmarks").Scan(&count)
	} else {
		q := "%" + query + "%"
		err = d.db.QueryRow(`
			SELECT COUNT(*) FROM bookmarks 
			WHERE id = ? OR url LIKE ? OR nickname LIKE ? OR hostname LIKE ?
		`, query, q, q, q).Scan(&count)
	}
	return count, err
}

func (d *Database) GetBookmarks(limit, offset int, query string) ([]Bookmark, error) {
	var rows *sql.Rows
	var err error

	if query == "" {
		rows, err = d.db.Query("SELECT id, url, nickname, hostname, timestamp FROM bookmarks ORDER BY timestamp DESC LIMIT ? OFFSET ?", limit, offset)
	} else {
		q := "%" + query + "%"
		rows, err = d.db.Query(`
			SELECT id, url, nickname, hostname, timestamp FROM bookmarks 
			WHERE id = ? OR url LIKE ? OR nickname LIKE ? OR hostname LIKE ?
			ORDER BY timestamp DESC LIMIT ? OFFSET ?
		`, query, q, q, q, limit, offset)
	}

	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var bookmarks []Bookmark
	for rows.Next() {
		var b Bookmark
		if err := rows.Scan(&b.ID, &b.URL, &b.Nickname, &b.Hostname, &b.Timestamp); err != nil {
			return nil, err
		}
		bookmarks = append(bookmarks, b)
	}
	return bookmarks, rows.Err()
}

// FindBookmarksByURLContains returns network's bookmarks whose URL contains pattern
// (substring match, newest first). Scoped to network so !bookmark find on one IRC network
// doesn't surface another network's bookmarks (a channel's bookmarks are network-local, same
// as its UNIQUE(network, url) storage key).
func (d *Database) FindBookmarksByURLContains(network, pattern string, limit int) ([]Bookmark, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}
	pat := bookmarkURLLikePattern(pattern)
	rows, err := d.db.Query(`
		SELECT id, url, nickname, hostname, timestamp FROM bookmarks
		WHERE url LIKE ? ESCAPE '\' AND network = ?
		ORDER BY timestamp DESC LIMIT ?`, pat, network, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Bookmark
	for rows.Next() {
		var b Bookmark
		if err := rows.Scan(&b.ID, &b.URL, &b.Nickname, &b.Hostname, &b.Timestamp); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// CountUserBookmarksSince is used for the !bookmark add rate limit; scoped to network so an
// active nick on one IRC network doesn't spuriously exhaust the same-named nick's quota on
// another network. timestamp holds CURRENT_TIMESTAMP text (UTC, "YYYY-MM-DD HH:MM:SS"), so
// since is bound in that exact format; a raw time.Time binds as a local-zone string that
// sorts wrongly against it.
func (d *Database) CountUserBookmarksSince(network, nickname string, since time.Time) (int, error) {
	var count int
	err := d.db.QueryRow("SELECT COUNT(*) FROM bookmarks WHERE network = ? AND nickname = ? AND timestamp > ?",
		network, nickname, since.UTC().Format("2006-01-02 15:04:05")).Scan(&count)
	return count, err
}

func (d *Database) DeleteBookmark(id int) error {
	res, err := d.db.Exec("DELETE FROM bookmarks WHERE id = ?", id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("bookmark not found")
	}
	return nil
}

func generateReminderPublicID() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// IRCCaseFoldNick applies RFC 1459 ASCII case mapping for IRC nick comparison ([→{, ]→}, etc.).
func IRCCaseFoldNick(s string) string { return ircfold.Nick(s) }

// AddReminder inserts a reminder for network; returns the new public_id (8 hex chars,
// paste-ticket style). dueAt nil = legacy on-join delivery; a non-nil dueAt is fired
// once by the scheduler.
func (d *Database) AddReminder(network, ownerNick, note string, dueAt *time.Time) (string, error) {
	ownerNick = strings.TrimSpace(ownerNick)
	note = strings.TrimSpace(note)
	if ownerNick == "" || note == "" {
		return "", fmt.Errorf("owner and note required")
	}
	var due any
	if dueAt != nil {
		due = dueAt.UTC()
	}
	for range 8 {
		id, err := generateReminderPublicID()
		if err != nil {
			return "", err
		}
		_, err = d.db.Exec(
			`INSERT INTO reminders (public_id, network, owner_nick, owner_fold, note, created_at, due_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, network, ownerNick, IRCCaseFoldNick(ownerNick), note, time.Now(), due,
		)
		if err == nil {
			return id, nil
		}
		if strings.Contains(err.Error(), "UNIQUE") {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("could not allocate unique reminder id")
}

// DueReminders returns timed reminders whose due time has passed, oldest first, across
// all networks (the caller uses each row's Network to pick the right connection).
func (d *Database) DueReminders(now time.Time) ([]Reminder, error) {
	rows, err := d.db.Query(`
		SELECT public_id, network, owner_nick, note, created_at, due_at FROM reminders
		WHERE due_at IS NOT NULL AND due_at <= ?
		ORDER BY due_at ASC`, now.UTC())
	if err != nil {
		return nil, err
	}
	return scanReminders(rows)
}

// ClearReminderDue converts a timed reminder back to on-join delivery (due_at = NULL),
// used when its due time arrives but the owner is offline.
func (d *Database) ClearReminderDue(publicID string) error {
	_, err := d.db.Exec(`UPDATE reminders SET due_at = NULL WHERE public_id = ?`, publicID)
	return err
}

// ListJoinReminders returns the legacy on-join reminders (due_at IS NULL) for ownerNick
// on network.
func (d *Database) ListJoinReminders(network, ownerNick string) ([]Reminder, error) {
	rows, err := d.db.Query(`
		SELECT public_id, network, owner_nick, note, created_at, due_at FROM reminders
		WHERE due_at IS NULL AND network = ? AND owner_fold = ?
		ORDER BY created_at ASC`, network, IRCCaseFoldNick(strings.TrimSpace(ownerNick)))
	if err != nil {
		return nil, err
	}
	return scanReminders(rows)
}

// CountRemindersFor returns how many reminders ownerNick has on network (for the per-nick cap).
func (d *Database) CountRemindersFor(network, ownerNick string) (int, error) {
	var n int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM reminders WHERE network = ? AND owner_fold = ?`,
		network, IRCCaseFoldNick(strings.TrimSpace(ownerNick))).Scan(&n)
	return n, err
}

// DeleteReminder removes a reminder on network if public_id exists and owner matches (IRC case fold).
func (d *Database) DeleteReminder(network, ownerNick, publicID string) (bool, error) {
	publicID = strings.TrimSpace(publicID)
	if publicID == "" {
		return false, nil
	}
	var storedOwner string
	err := d.db.QueryRow(`SELECT owner_nick FROM reminders WHERE public_id = ? AND network = ?`, publicID, network).Scan(&storedOwner)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if IRCCaseFoldNick(strings.TrimSpace(storedOwner)) != IRCCaseFoldNick(strings.TrimSpace(ownerNick)) {
		return false, nil
	}
	res, err := d.db.Exec(`DELETE FROM reminders WHERE public_id = ? AND network = ?`, publicID, network)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// GetReminder returns the reminder for publicID on network if it exists and ownerNick matches (IRC case fold).
func (d *Database) GetReminder(network, ownerNick, publicID string) (Reminder, bool, error) {
	publicID = strings.TrimSpace(publicID)
	var r Reminder
	if publicID == "" {
		return r, false, nil
	}
	var due sql.NullTime
	err := d.db.QueryRow(
		`SELECT public_id, network, owner_nick, note, created_at, due_at FROM reminders WHERE public_id = ? AND network = ?`,
		publicID, network,
	).Scan(&r.PublicID, &r.Network, &r.OwnerNick, &r.Note, &r.CreatedAt, &due)
	if due.Valid {
		r.DueAt = &due.Time
	}
	if err == sql.ErrNoRows {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	if IRCCaseFoldNick(strings.TrimSpace(r.OwnerNick)) != IRCCaseFoldNick(strings.TrimSpace(ownerNick)) {
		return r, false, nil
	}
	return r, true, nil
}

// ListReminders returns reminders for ownerNick on network, ordered by created_at ascending.
func (d *Database) ListReminders(network, ownerNick string) ([]Reminder, error) {
	rows, err := d.db.Query(`
		SELECT public_id, network, owner_nick, note, created_at, due_at FROM reminders
		WHERE network = ? AND owner_fold = ?
		ORDER BY created_at ASC`, network, IRCCaseFoldNick(strings.TrimSpace(ownerNick)))
	if err != nil {
		return nil, err
	}
	return scanReminders(rows)
}

// scanReminders reads a rows set of (public_id, network, owner_nick, note, created_at, due_at).
func scanReminders(rows *sql.Rows) ([]Reminder, error) {
	defer rows.Close()
	var list []Reminder
	for rows.Next() {
		var r Reminder
		var due sql.NullTime
		if err := rows.Scan(&r.PublicID, &r.Network, &r.OwnerNick, &r.Note, &r.CreatedAt, &due); err != nil {
			return nil, err
		}
		if due.Valid {
			r.DueAt = &due.Time
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// AddTell stores a message for toNick on network, delivered when that nick is next seen there.
func (d *Database) AddTell(network, fromNick, toNick, message string) (string, error) {
	fromNick = strings.TrimSpace(fromNick)
	toNick = strings.TrimSpace(toNick)
	message = strings.TrimSpace(message)
	if fromNick == "" || toNick == "" || message == "" {
		return "", fmt.Errorf("from, to and message required")
	}
	toFold := IRCCaseFoldNick(toNick)
	for range 8 {
		id, err := generateReminderPublicID()
		if err != nil {
			return "", err
		}
		_, err = d.db.Exec(
			`INSERT INTO tells (public_id, network, from_nick, to_fold, to_nick, message, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, network, fromNick, toFold, toNick, message, time.Now(),
		)
		if err == nil {
			return id, nil
		}
		if strings.Contains(err.Error(), "UNIQUE") {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("could not allocate unique tell id")
}

// PendingTellFolds returns the distinct case-folded nicks that have waiting tells on network.
func (d *Database) PendingTellFolds(network string) ([]string, error) {
	rows, err := d.db.Query(`SELECT DISTINCT to_fold FROM tells WHERE network = ?`, network)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var folds []string
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		folds = append(folds, f)
	}
	return folds, rows.Err()
}

// CountTellsFor returns how many undelivered tells are waiting for nick on network.
func (d *Database) CountTellsFor(network, nick string) (int, error) {
	var n int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM tells WHERE network = ? AND to_fold = ?`, network, IRCCaseFoldNick(strings.TrimSpace(nick))).Scan(&n)
	return n, err
}

// TakeTells returns and removes all pending tells for nick on network (delivery is one-shot).
func (d *Database) TakeTells(network, nick string) ([]Tell, error) {
	toFold := IRCCaseFoldNick(strings.TrimSpace(nick))
	tx, err := d.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`SELECT public_id, network, from_nick, to_nick, message, created_at FROM tells WHERE network = ? AND to_fold = ? ORDER BY created_at ASC`, network, toFold)
	if err != nil {
		return nil, err
	}
	var tells []Tell
	for rows.Next() {
		var t Tell
		if err := rows.Scan(&t.PublicID, &t.Network, &t.FromNick, &t.ToNick, &t.Message, &t.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		tells = append(tells, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(tells) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(`DELETE FROM tells WHERE network = ? AND to_fold = ?`, network, toFold); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return tells, nil
}

// RecordSeen upserts the last-seen record for s.Nick on s.Network, as of now unless s.LastSeen is
// set (action e.g. "message", "join", "part", "quit", "nick"). A login stays known while the host
// is the same, since not every line carries it.
func (d *Database) RecordSeen(s Seen) error {
	s.Nick = strings.TrimSpace(s.Nick)
	if s.Nick == "" {
		return nil
	}
	if s.LastSeen.IsZero() {
		s.LastSeen = time.Now()
	}
	_, err := d.db.Exec(`
		INSERT INTO seen (network, nick_fold, nick, channel, action, message, last_seen, account, user, host)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(network, nick_fold) DO UPDATE SET
			nick = excluded.nick, channel = excluded.channel,
			action = excluded.action, message = excluded.message, last_seen = excluded.last_seen,
			account = CASE WHEN excluded.account = '' AND excluded.host = seen.host THEN seen.account ELSE excluded.account END,
			user = excluded.user, host = excluded.host`,
		s.Network, IRCCaseFoldNick(s.Nick), s.Nick, s.Channel, s.Action, s.Message, s.LastSeen, s.Account, s.User, s.Host)
	return err
}

const seenColumns = `network, nick, channel, action, message, last_seen, account, user, host`

func scanSeen(row interface{ Scan(...any) error }) (s Seen, err error) {
	var channel, action, message sql.NullString
	err = row.Scan(&s.Network, &s.Nick, &channel, &action, &message, &s.LastSeen, &s.Account, &s.User, &s.Host)
	s.Channel, s.Action, s.Message = channel.String, action.String, message.String
	return s, err
}

// GetSeen returns the last-seen record for nick on network, if any.
func (d *Database) GetSeen(network, nick string) (Seen, bool, error) {
	s, err := scanSeen(d.db.QueryRow(`SELECT `+seenColumns+` FROM seen WHERE network = ? AND nick_fold = ?`,
		network, IRCCaseFoldNick(strings.TrimSpace(nick))))
	if err == sql.ErrNoRows {
		return Seen{}, false, nil
	}
	return s, err == nil, err
}

// SeenLike returns the other nicks on s.Network that share the login, host or ident of s. That
// alone doesn't make them the same person.
func (d *Database) SeenLike(s Seen) ([]Seen, error) {
	user := strings.TrimPrefix(s.User, "~")
	rows, err := d.db.Query(`SELECT `+seenColumns+` FROM seen WHERE network = ? AND nick_fold <> ? AND (
		(account <> '' AND account = ? COLLATE NOCASE) OR
		(host <> '' AND host = ? COLLATE NOCASE) OR
		(user <> '' AND LTRIM(user, '~') = ?))`,
		s.Network, IRCCaseFoldNick(s.Nick), s.Account, s.Host, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Seen
	for rows.Next() {
		o, err := scanSeen(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// BackfillLegacyNetwork attributes rows left with network = ” (bookmarks/seen/reminders/
// tells created before multi-network support, or by the schema-rebuild migrations that
// necessarily copied them in with an empty network) to defaultNetwork. Callers must only
// invoke this when the resolved default is unambiguous — i.e. exactly one IRC network is
// configured — since guessing wrong would misattribute another network's history; main.go
// enforces that gate.
//
// bookmarks and seen carry UNIQUE/PRIMARY KEY constraints on (network, ...), so a legacy row
// can collide with one already recorded under the real network name (e.g. activity that
// happened after upgrading to multi-network but before this backfill shipped). In that case
// the newer, already-correctly-attributed row wins and the orphaned legacy duplicate is
// dropped, rather than erroring out or clobbering fresher data.
func (d *Database) BackfillLegacyNetwork(defaultNetwork string) error {
	defaultNetwork = strings.TrimSpace(defaultNetwork)
	if defaultNetwork == "" {
		return fmt.Errorf("bookmarks: BackfillLegacyNetwork: empty defaultNetwork")
	}
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// tells/reminders have no per-network uniqueness constraint — a plain update is safe.
	if _, err := tx.Exec(`UPDATE tells SET network = ? WHERE network = ''`, defaultNetwork); err != nil {
		return fmt.Errorf("backfill tells: %w", err)
	}
	if _, err := tx.Exec(`UPDATE reminders SET network = ? WHERE network = ''`, defaultNetwork); err != nil {
		return fmt.Errorf("backfill reminders: %w", err)
	}
	// bookmarks: UNIQUE(network, url). Skip (leave at '') any legacy row whose URL is
	// already bookmarked under the real network, then drop the resulting orphans.
	if _, err := tx.Exec(`UPDATE OR IGNORE bookmarks SET network = ? WHERE network = ''`, defaultNetwork); err != nil {
		return fmt.Errorf("backfill bookmarks: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM bookmarks WHERE network = ''`); err != nil {
		return fmt.Errorf("backfill bookmarks (drop orphans): %w", err)
	}
	// seen: PRIMARY KEY (network, nick_fold). Same skip-then-drop treatment; the surviving
	// row is whichever was already recorded under the real network (necessarily the more
	// recent one, since it can only exist from post-upgrade activity).
	if _, err := tx.Exec(`UPDATE OR IGNORE seen SET network = ? WHERE network = ''`, defaultNetwork); err != nil {
		return fmt.Errorf("backfill seen: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM seen WHERE network = ''`); err != nil {
		return fmt.Errorf("backfill seen (drop orphans): %w", err)
	}
	return tx.Commit()
}

func (d *Database) Close() error {
	return d.db.Close()
}
