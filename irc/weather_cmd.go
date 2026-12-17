package irc

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"botIAask/weather"
)

// mIRC-style formatting (bold + fg/bg); see https://modern.ircdocs.horse/formatting.html
const (
	ircBold = "\x02"
	ircCol  = "\x03"
	ircEnd  = "\x03" // reset color
	// 16-color: 1=black bg for both; 4=red fg (max), 12=light blue fg (min)
	ircMaxTemp = ircCol + "04,01" // red on black
	ircMinTemp = ircCol + "12,01" // blue on black
	// Semaphore / heat colors for progress bars
	ircGreen      = ircCol + "03,01" // green on black (dewpoint comfortable / cool temps)
	ircYellow     = ircCol + "08,01" // yellow on black (dewpoint slightly muggy / warm temps)
	ircOrange     = ircCol + "07,01" // orange on black (dewpoint muggy / hot temps)
	ircRed        = ircCol + "04,01" // red on black (dewpoint oppressive / very hot)
	ircLightBlue  = ircCol + "12,01" // light-blue on black (freezing)
	ircLightCyan  = ircCol + "11,01" // light-cyan on black (cold)
	ircLightGreen = ircCol + "09,01" // light-green on black (cool/mild)
	ircGray       = ircCol + "14,01" // gray on black (bar track/empty)
)

var weatherHTTP = &http.Client{Timeout: 22 * time.Second}

func ircBoldLabel(s string) string {
	return ircBold + s + ircBold
}

// toUnit converts a °C value for display: °F when fahr is set (colors and bars stay keyed to °C).
func toUnit(c float64, fahr bool) float64 {
	if fahr {
		return c*9/5 + 32
	}
	return c
}

// unitSuffix is "°F" or "°C".
func unitSuffix(fahr bool) string {
	if fahr {
		return "°F"
	}
	return "°C"
}

// ircFormatMaxTemp wraps a max value (given in °C) with red-on-black; includes degree sign inside the color block.
func ircFormatMaxTemp(v float64, fahr bool) string {
	return ircMaxTemp + fmt.Sprintf("%.0f°", toUnit(v, fahr)) + ircEnd
}

// ircFormatMinTemp wraps a min value (given in °C) with blue-on-black.
func ircFormatMinTemp(v float64, fahr bool) string {
	return ircMinTemp + fmt.Sprintf("%.0f°", toUnit(v, fahr)) + ircEnd
}

// dewPointC is the Magnus formula (Alduchov–Eskridge constants), accurate to ~0.4°C
// over -40…50°C at any RH (the old T-(100-RH)/5 rule drifts badly below 50% RH).
func dewPointC(tempC float64, humidity int) float64 {
	const b, c = 17.625, 243.04
	g := math.Log(float64(humidity)/100) + b*tempC/(c+tempC)
	return c * g / (b - g)
}

// barCells rounds pct (0–100) to the nearest of width cells.
func barCells(pct, width int) int {
	return (pct*width + 50) / 100
}

// humidityBar returns a visual progress bar colored by dewpoint (comfort level).
func humidityBar(humidity int, tempC float64, fahr bool) string {
	const width = 10
	dew := dewPointC(tempC, humidity)

	var color string
	switch {
	case dew < 10:
		color = ircGreen
	case dew < 16:
		color = ircYellow
	case dew < 21:
		color = ircOrange
	default:
		color = ircRed
	}

	filled := barCells(humidity, width)
	bar := "[" + color + strings.Repeat("▓", filled) + ircEnd +
		ircGray + strings.Repeat("░", width-filled) + ircEnd + "]"

	return fmt.Sprintf("%s %d%% dew %.0f%s", bar, humidity, toUnit(dew, fahr), unitSuffix(fahr))
}

// tempBar returns a visual progress bar showing current temp within today's min/max range,
// colored by absolute temperature (heat scale).
func tempBar(tempC, minC, maxC float64, fahr bool) string {
	const width = 10
	span := maxC - minC
	var pct int
	if span > 0 {
		pct = int(math.Round((tempC - minC) / span * 100))
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}

	var color string
	switch {
	case tempC < 0:
		color = ircLightBlue
	case tempC < 10:
		color = ircLightCyan
	case tempC < 20:
		color = ircLightGreen
	case tempC < 28:
		color = ircYellow
	case tempC < 35:
		color = ircOrange
	default:
		color = ircRed
	}

	filled := barCells(pct, width)
	bar := "[" + color + strings.Repeat("▓", filled) + ircEnd +
		ircGray + strings.Repeat("░", width-filled) + ircEnd + "]"

	return fmt.Sprintf("%s %.0f%s (↓%.0f° ↑%.0f°)", bar, toUnit(tempC, fahr), unitSuffix(fahr), toUnit(minC, fahr), toUnit(maxC, fahr))
}

// fetchWeather is FetchSnapshot with the command's deadline; snap is non-nil when err is nil.
func fetchWeather(query string) (*weather.Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return weather.FetchSnapshot(ctx, weatherHTTP, query)
}

// weatherError is the user-facing reason for a failed fetchWeather.
func weatherError(snap *weather.Snapshot, err error) string {
	switch {
	case err != nil:
		return err.Error()
	case snap.Message != "":
		return snap.Message
	}
	return "unavailable"
}

// handleWeatherCommand fetches a forecast for query (e.g. "Barcelona, Spain") via Open-Meteo;
// fahr shows temperatures in °F.
func (b *ircNetwork) handleWeatherCommand(target, sender, query string, fahr bool) {
	snap, err := fetchWeather(query)
	if err != nil || !snap.OK {
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: Weather: %s", sender, weatherError(snap, err))))
		return
	}
	line1, line2 := formatWeatherIRCLines(snap, weatherTextBudget(b.netCfg().Nickname, target), fahr)
	if line2 != "" {
		b.sendPrivmsg(target, b.sanitize(line1))
		b.sendPrivmsg(target, b.sanitize(line2))
	} else {
		b.sendPrivmsg(target, b.sanitize(line1))
	}
}

// weatherIcon is a condition symbol for an IconKind; BMP text-presentation glyphs where
// one exists (3 bytes, single-width in terminals), emoji only for fog/partly/thunder.
func weatherIcon(kind string) string {
	switch kind {
	case "clear":
		return "☀"
	case "night_clear":
		return "☾"
	case "partly":
		return "⛅"
	case "cloud":
		return "☁"
	case "fog":
		return "🌫"
	case "rain", "shower":
		return "☂"
	case "snow":
		return "❄"
	case "thunder":
		return "⚡"
	}
	return ""
}

// weatherTextBudget is the PRIVMSG text bytes that survive relay: the server prepends
// ":nick!user@host PRIVMSG target :" and caps the line at 512 incl. CRLF. We don't know
// our user@host, so assume the worst (10-byte ident, 63-byte host).
func weatherTextBudget(nick, target string) int {
	n := 512 - len("\r\n:!@ PRIVMSG  :") - len(nick) - 10 - 63 - len(target)
	return min(n, ircTextBudget)
}

func formatWeatherIRCLines(s *weather.Snapshot, budget int, fahr bool) (line1, line2 string) {
	if s == nil || s.Current == nil {
		return "\x0303,01[WEATHER]\x03 —", ""
	}
	c := s.Current
	var tempStr string
	if len(s.Daily) > 0 {
		tempStr = tempBar(c.TempC, s.Daily[0].MinC, s.Daily[0].MaxC, fahr)
	} else {
		tempStr = fmt.Sprintf("%.0f%s", toUnit(c.TempC, fahr), unitSuffix(fahr))
	}
	summary := c.Summary
	if ic := weatherIcon(c.Icon); ic != "" {
		summary = ic + " " + summary
	}
	cur := fmt.Sprintf(
		"\x0303,01[WEATHER]\x03 %s — %s %s · %s %.0f km/h",
		s.Location, tempStr, summary, ircBoldLabel("wind"), c.WindKmh,
	)
	if math.Abs(c.ApparentC-c.TempC) >= 0.5 {
		cur += fmt.Sprintf(" · %s %.0f%s", ircBoldLabel("feels"), toUnit(c.ApparentC, fahr), unitSuffix(fahr))
	}
	if c.Humidity > 0 && c.Humidity <= 100 {
		cur += " · " + ircBoldLabel("humidity") + " " + humidityBar(c.Humidity, c.TempC, fahr)
	}
	if len(s.Daily) == 0 {
		return cur, ""
	}
	// Prefer one line: 5-day forecast, then 3-day; only split if even 3 days won't fit.
	for _, n := range []int{5, 3} {
		if full := cur + " | " + dailyForecast(s.Daily, n, fahr); len(full) <= budget {
			return full, ""
		}
	}
	return cur, dailyForecast(s.Daily, 5, fahr)
}

// dailyForecast renders up to n days as "Nd: Mon ☀24°/15° · …" (max red, min blue).
func dailyForecast(days []weather.Day, n int, fahr bool) string {
	days = days[:min(n, len(days))]
	var sb strings.Builder
	for i, d := range days {
		if i > 0 {
			sb.WriteString(" · ")
		}
		day := strings.TrimSpace(d.Weekday)
		if day == "" {
			day = d.Date
		}
		sb.WriteString(day)
		sb.WriteString(" ")
		sb.WriteString(weatherIcon(d.Icon))
		sb.WriteString(ircFormatMaxTemp(d.MaxC, fahr))
		sb.WriteString("/")
		sb.WriteString(ircFormatMinTemp(d.MinC, fahr))
	}
	return ircBoldLabel(fmt.Sprintf("%dd:", len(days))) + " " + sb.String()
}

// weatherQuery is a parsed "!weather" argument string.
type weatherQuery struct {
	place    string
	unit     string // "f", "c", or "" for the sender's saved unit
	set, del bool
}

// weatherArgs splits "!weather" arguments into the place and the -f / -c / -set / -del flags,
// accepted before or after the place.
func weatherArgs(args string) (q weatherQuery) {
	var keep []string
	for _, f := range strings.Fields(args) {
		switch l := strings.ToLower(f); l {
		case "-f", "-c":
			q.unit = l[1:]
		case "-set":
			q.set = true
		case "-del":
			q.del = true
		default:
			keep = append(keep, f)
		}
	}
	q.place = strings.Join(keep, " ")
	return q
}

// handleWeatherArgs runs "!weather": -set / -del manage the sender's saved city and unit
// (keyed by network and nick, like !tell), otherwise it shows the forecast, filling the
// place and unit from what was saved.
func (b *ircNetwork) handleWeatherArgs(target, sender, args string) {
	q := weatherArgs(args)
	reply := func(format string, a ...any) {
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: ", sender)+fmt.Sprintf(format, a...)))
	}
	usage := func() {
		reply("Usage: %[1]sweather [-f|-c] <place> — save yours with %[1]sweather -set <city> (then just %[1]sweather)", b.pfx())
	}

	var city string
	var fahr bool
	if b.bookmarksDB != nil {
		var err error
		if city, fahr, err = b.bookmarksDB.GetWeatherPref(b.name, sender); err != nil {
			log.Printf("irc[%s]: weather pref: %v", b.name, err)
			if q.set { // don't overwrite what we couldn't read
				reply("Weather: could not save, try again")
				return
			}
		}
	}
	if q.unit != "" {
		fahr = q.unit == "f"
	}

	switch {
	case (q.set || q.del) && b.bookmarksDB == nil:
		reply("Weather: saving is not available")
	case q.del:
		if err := b.bookmarksDB.DeleteWeatherPref(b.name, sender); err != nil {
			log.Printf("irc[%s]: weather pref: %v", b.name, err)
			reply("Weather: could not delete, try again")
			return
		}
		reply("Weather: forgot your city and unit")
	case q.set:
		if q.place == "" && q.unit == "" {
			usage()
			return
		}
		shown := city
		if q.place != "" {
			// Look it up first, so a typo or the wrong namesake shows up now.
			snap, err := fetchWeather(q.place)
			if err != nil || !snap.OK {
				reply("Weather: not saved: %s", weatherError(snap, err))
				return
			}
			city, shown = q.place, snap.Location
		}
		if err := b.bookmarksDB.SetWeatherPref(b.name, sender, city, fahr); err != nil {
			log.Printf("irc[%s]: weather pref: %v", b.name, err)
			reply("Weather: could not save, try again")
			return
		}
		if shown == "" {
			reply("Saved: %s", unitSuffix(fahr))
		} else {
			reply("Saved: %s (%s)", shown, unitSuffix(fahr))
		}
	default:
		place := q.place
		if place == "" {
			place = city
		}
		if place == "" {
			usage()
			return
		}
		b.handleWeatherCommand(target, sender, place, fahr)
	}
}
