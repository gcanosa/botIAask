package bookmarks

import (
	"database/sql"
	"errors"
	"strings"
)

// GetWeatherPref returns nick's saved !weather city and unit on network; "" / false if none.
func (d *Database) GetWeatherPref(network, nick string) (city string, fahr bool, err error) {
	err = d.db.QueryRow(`SELECT city, fahr FROM weather_prefs WHERE network = ? AND nick_fold = ?`,
		network, IRCCaseFoldNick(strings.TrimSpace(nick))).Scan(&city, &fahr)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return city, fahr, err
}

// SetWeatherPref saves nick's default city ("" = unit only) and unit.
func (d *Database) SetWeatherPref(network, nick, city string, fahr bool) error {
	_, err := d.db.Exec(`
		INSERT INTO weather_prefs (network, nick_fold, city, fahr) VALUES (?, ?, ?, ?)
		ON CONFLICT(network, nick_fold) DO UPDATE SET city = excluded.city, fahr = excluded.fahr`,
		network, IRCCaseFoldNick(strings.TrimSpace(nick)), city, fahr)
	return err
}

// DeleteWeatherPref forgets nick's saved city and unit.
func (d *Database) DeleteWeatherPref(network, nick string) error {
	_, err := d.db.Exec(`DELETE FROM weather_prefs WHERE network = ? AND nick_fold = ?`,
		network, IRCCaseFoldNick(strings.TrimSpace(nick)))
	return err
}
