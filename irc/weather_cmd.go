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

// degrees is a value given in °C as "19°", in the display unit.
func degrees(c float64, fahr bool) string {
	return fmt.Sprintf("%d°", int(math.Round(toUnit(c, fahr)))) // int: no "-0°"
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

// colorBar is a 10-cell progress bar, "[▓▓▓░░░░░░░]", with the filled part in color.
func colorBar(pct int, color string) string {
	const width = 10
	filled := barCells(pct, width)
	return "[" + color + strings.Repeat("▓", filled) + ircGray + strings.Repeat("░", width-filled) + ircEnd + "]"
}

// dewColor grades comfort by dew point.
func dewColor(dew float64) string {
	switch {
	case dew < 10:
		return ircGreen
	case dew < 16:
		return ircYellow
	case dew < 21:
		return ircOrange
	}
	return ircRed
}

// heatColor grades an absolute temperature.
func heatColor(tempC float64) string {
	switch {
	case tempC < 0:
		return ircLightBlue
	case tempC < 10:
		return ircLightCyan
	case tempC < 20:
		return ircLightGreen
	case tempC < 28:
		return ircYellow
	case tempC < 35:
		return ircOrange
	}
	return ircRed
}

// tempBar shows the current temperature within today's min/max range, colored by heat.
func tempBar(tempC, minC, maxC float64, fahr bool) string {
	pct := 0
	if span := maxC - minC; span > 0 {
		pct = min(max(int(math.Round((tempC-minC)/span*100)), 0), 100)
	}
	return fmt.Sprintf("%s %s (↓%s ↑%s)", colorBar(pct, heatColor(tempC)), boldTemp(tempC, fahr), degrees(minC, fahr), degrees(maxC, fahr))
}

// boldTemp is the current temperature with its unit, "19°C".
func boldTemp(tempC float64, fahr bool) string {
	return ircBoldLabel(strings.TrimSuffix(degrees(tempC, fahr), "°") + unitSuffix(fahr))
}

// chance is "rain 33%", or "snow 33%" when it is freezing, colored by likelihood.
func chance(pop int, icon string, tempC float64) string {
	color := ircGray
	switch {
	case pop >= 60:
		color = ircLightBlue
	case pop >= likelyPoP:
		color = ircLightCyan
	}
	return fmt.Sprintf("%s %s%d%%%s", wetWord(icon, tempC), color, pop, ircEnd)
}

// likelyPoP is the precipitation chance (%) from which an hour mentions it.
const likelyPoP = 20

func wetWord(icon string, tempC float64) string {
	if icon == "snow" || tempC <= 0 {
		return "snow"
	}
	return "rain"
}

// windFrom turns the direction the wind comes from into an arrow pointing where it blows to and
// the name of the direction: 315 is "↘", "NW".
func windFrom(deg float64) (arrow, name string) {
	i := (int(math.Round(deg/45))%8 + 8) % 8
	return [...]string{"↓", "↙", "←", "↖", "↑", "↗", "→", "↘"}[i],
		[...]string{"N", "NE", "E", "SE", "S", "SW", "W", "NW"}[i]
}

// windSpeed is the number alone, colored from strong (50 km/h) up.
func windSpeed(kmh float64) string {
	v := fmt.Sprintf("%.0f", kmh)
	switch {
	case kmh >= 75:
		return ircRed + v + ircEnd
	case kmh >= 50:
		return ircOrange + v + ircEnd
	}
	return v
}

// sunTimes is "sun 08:17–17:30", or "" when unknown.
func sunTimes(d weather.Day) string {
	const day = len("2006-01-02T")
	if len(d.Sunrise) != day+5 || len(d.Sunset) != day+5 {
		return ""
	}
	switch up, down := d.Sunrise[day:], d.Sunset[day:]; {
	case d.Sunrise == d.Sunset:
		return "polar night"
	case up == down:
		return "midnight sun"
	default:
		return ircBoldLabel("sun") + " " + up + "–" + down
	}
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

// handleWeatherCommand looks up query (e.g. "Barcelona, Spain") on Open-Meteo and answers with the
// weather now, or with the days ahead; fahr shows temperatures in °F.
func (b *ircNetwork) handleWeatherCommand(target, sender, query string, fahr, forecast bool) {
	snap, err := fetchWeather(query)
	if err != nil || !snap.OK {
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: Weather: %s", sender, weatherError(snap, err))))
		return
	}
	budget := weatherTextBudget(b.netCfg().Nickname, target)
	line := formatWeatherNow(snap, budget, fahr, b.pfx())
	if forecast {
		line = formatForecast(snap, budget, fahr)
	}
	b.sendPrivmsg(target, b.sanitize(line))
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

// formatWeatherNow renders "!weather" as one line: the conditions now and 4, 8 and 16 hours ahead.
// Over budget it leaves out, in this order: the !f hint, gusts, dew point, visibility, pressure.
func formatWeatherNow(s *weather.Snapshot, budget int, fahr bool, pfx string) string {
	const tag = "\x0303,01[WEATHER]\x03 "
	if s == nil || s.Current == nil {
		return tag + "—"
	}
	c := s.Current
	var line string
	for drop := 0; drop <= 5; drop++ {
		summary := c.Summary
		if ic := weatherIcon(c.Icon); ic != "" {
			summary = ic + " " + summary
		}
		temp, sun := boldTemp(c.TempC, fahr), ""
		if len(s.Daily) > 0 {
			temp = tempBar(c.TempC, s.Daily[0].MinC, s.Daily[0].MaxC, fahr)
			sun = sunTimes(s.Daily[0])
		}
		parts := []string{summary + " " + temp}
		if math.Abs(c.ApparentC-c.TempC) >= 0.5 {
			parts = append(parts, ircBoldLabel("feels")+" "+degrees(c.ApparentC, fahr))
		}
		if c.PrecipMM >= 0.1 {
			parts = append(parts, fmt.Sprintf("%s %s%.1f mm%s", ircBoldLabel(wetWord(c.Icon, c.TempC)), ircLightCyan, c.PrecipMM, ircEnd))
		}
		if c.Humidity > 0 && c.Humidity <= 100 {
			dew := dewPointC(c.TempC, c.Humidity)
			hum := fmt.Sprintf("%s %s %d%%", ircBoldLabel("humidity"), colorBar(c.Humidity, dewColor(dew)), c.Humidity)
			if drop < 3 {
				hum += " dew " + degrees(dew, fahr)
			}
			parts = append(parts, hum)
		}
		arrow, from := windFrom(c.WindDeg)
		wind := fmt.Sprintf("%s %s %s %s km/h", ircBoldLabel("wind"), arrow, from, windSpeed(c.WindKmh))
		if drop < 2 && c.GustKmh > 0 {
			wind += ", gusts " + windSpeed(c.GustKmh)
		}
		parts = append(parts, wind)
		if v := c.VisibilityM; v != nil && drop < 4 {
			vis := fmt.Sprintf("%.0f km", *v/1000)
			if *v < 5000 {
				vis = fmt.Sprintf("%s%.1f km%s", ircOrange, *v/1000, ircEnd)
			}
			parts = append(parts, ircBoldLabel("vis")+" "+vis)
		}
		if c.PressureHPa > 0 && drop < 5 {
			parts = append(parts, fmt.Sprintf("%.0f hPa", c.PressureHPa))
		}
		if sun != "" {
			parts = append(parts, sun)
		}
		line = tag + s.Location + " — " + strings.Join(parts, " · ")

		var later []string
		for _, h := range []int{4, 8, 16} {
			if h >= len(s.Hours) {
				break
			}
			x := s.Hours[h]
			step := fmt.Sprintf("%s %s%s%s%s", ircBoldLabel(fmt.Sprintf("+%dh", h)), weatherIcon(x.Icon), heatColor(x.TempC), degrees(x.TempC, fahr), ircEnd)
			if x.PoP >= likelyPoP {
				step += " " + chance(x.PoP, x.Icon, x.TempC)
			}
			later = append(later, step)
		}
		if len(later) > 0 {
			line += " | " + strings.Join(later, " · ")
		}
		if drop < 1 {
			line += " | 5d: " + pfx + "f"
		}
		if len(line) <= budget {
			break
		}
	}
	return line
}

// formatForecast renders "!forecast" as one line of up to 5 days, "Thu ☀24°/13° rain 0% wind ↘11"
// (max red, min blue, strongest wind), with fewer days when they don't fit the budget.
func formatForecast(s *weather.Snapshot, budget int, fahr bool) string {
	line := "\x0303,01[FORECAST]\x03 "
	if s == nil || len(s.Daily) == 0 {
		return line + "—"
	}
	line += s.Location + " — "
	for i, d := range s.Daily[:min(5, len(s.Daily))] {
		day, sep := d.Weekday, " | "
		if i == 0 {
			day, sep = "Today", ""
		}
		arrow, _ := windFrom(d.WindDeg)
		part := fmt.Sprintf("%s%s %s%s%s%s/%s%s%s %s wind %s%s", sep, ircBoldLabel(day), weatherIcon(d.Icon),
			ircMaxTemp, degrees(d.MaxC, fahr), ircEnd, ircMinTemp, degrees(d.MinC, fahr), ircEnd,
			chance(d.PoP, d.Icon, d.MaxC), arrow, windSpeed(d.WindKmh))
		if i > 0 && len(line)+len(part) > budget {
			return line
		}
		line += part
	}
	if units := " | " + unitSuffix(fahr) + ", km/h"; len(line)+len(units) <= budget {
		line += units
	}
	return line
}

// weatherQuery is a parsed "!weather" or "!forecast" argument string.
type weatherQuery struct {
	place    string
	unit     string // "f", "c", or "" for the sender's saved unit
	set, del bool
}

// weatherArgs splits "!weather" and "!forecast" arguments into the place and the -f / -c / -set / -del flags,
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

// handleWeatherArgs runs "!weather" and, with forecast set, "!forecast". Both share the sender's
// saved city and unit (keyed by network and nick, like !tell): -set / -del manage them, otherwise
// they fill in the place and unit that were not given.
func (b *ircNetwork) handleWeatherArgs(target, sender, args string, forecast bool) {
	q := weatherArgs(args)
	reply := func(format string, a ...any) {
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: ", sender)+fmt.Sprintf(format, a...)))
	}
	usage := func() {
		name := "weather"
		if forecast {
			name = "forecast"
		}
		reply("Usage: %[1]s%[2]s [-f|-c] <place> — save yours with %[1]sweather -set <city> (then just %[1]sw or %[1]sf)", b.pfx(), name)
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
			reply("Saved: %[1]s, used by %[2]sw and %[2]sf", unitSuffix(fahr), b.pfx())
		} else {
			reply("Saved: %[1]s (%[2]s), used by %[3]sw and %[3]sf", shown, unitSuffix(fahr), b.pfx())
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
		b.handleWeatherCommand(target, sender, place, fahr, forecast)
	}
}
