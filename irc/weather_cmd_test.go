package irc

import (
	"io"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"botIAask/bookmarks"
	"botIAask/config"
	"botIAask/weather"
)

func TestDewPointMagnus(t *testing.T) {
	for _, c := range []struct {
		t    float64
		rh   int
		want float64
	}{{21, 80, 17.4}, {30, 20, 4.6}, {0, 100, 0}} {
		if got := dewPointC(c.t, c.rh); math.Abs(got-c.want) > 0.3 {
			t.Errorf("dew(%v,%d)=%.1f want %.1f", c.t, c.rh, got, c.want)
		}
	}
}

func TestBarCellsRounds(t *testing.T) {
	for pct, want := range map[int]int{0: 0, 4: 0, 5: 1, 67: 7, 91: 9, 95: 10, 100: 10} {
		if got := barCells(pct, 10); got != want {
			t.Errorf("barCells(%d)=%d want %d", pct, got, want)
		}
	}
}

func testSnapshot() *weather.Snapshot {
	vis := 660.0
	s := &weather.Snapshot{
		Location: "Bergen, Vestland, Norway",
		Current: &weather.Current{TempC: 3.3, ApparentC: -0.3, Humidity: 85, Summary: "Rain", Icon: "rain", WindKmh: 22, WindDeg: 129,
			GustKmh: 52, PrecipMM: 0.3, PressureHPa: 985.8, VisibilityM: &vis},
		Hours: make([]weather.Hour, 17),
	}
	s.Hours[4] = weather.Hour{TempC: 2, Icon: "rain", PoP: 80}
	s.Hours[8] = weather.Hour{TempC: -3, Icon: "cloud", PoP: 30}
	s.Hours[16] = weather.Hour{TempC: 5, Icon: "night_clear", PoP: 19}
	for _, d := range []string{"Wed", "Thu", "Fri", "Sat", "Sun", "Mon"} {
		s.Daily = append(s.Daily, weather.Day{Weekday: d, Icon: "clear", MaxC: 5, MinC: 2, WindKmh: 18, WindDeg: 315,
			Sunrise: "2026-12-30T09:45", Sunset: "2026-12-30T15:36"})
	}
	return s
}

var ircCodes = regexp.MustCompile("\x02|\x03(\\d\\d,\\d\\d)?")

func TestWeatherNow(t *testing.T) {
	s := testSnapshot()
	full := formatWeatherNow(s, 1000, false, "!")
	want := "[WEATHER] Bergen, Vestland, Norway — ☂ Rain [▓▓▓▓░░░░░░] 3°C (↓2° ↑5°) · feels 0° · rain 0.3 mm · " +
		"humidity [▓▓▓▓▓▓▓▓▓░] 85% dew 1° · wind ↖ SE 22 km/h, gusts 52 · vis 0.7 km · 986 hPa · sun 09:45–15:36 | " +
		"+4h ☂2° rain 80% · +8h ☁-3° snow 30% · +16h ☾5° | 5d: !f"
	if got := ircCodes.ReplaceAllString(full, ""); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	// Each step down leaves out one more thing; bars, sun and the later hours always stay.
	line := full
	for _, gone := range []string{"!f", "gusts", "dew", "vis", "hPa"} {
		if !strings.Contains(line, gone) {
			t.Errorf("%q left out too early: %q", gone, line)
		}
		budget := len(line) - 1
		if line = formatWeatherNow(s, budget, false, "!"); strings.Contains(line, gone) || len(line) > budget {
			t.Errorf("budget %d: %q still in %q", budget, gone, line)
		}
	}
	for _, keep := range []string{"▓", "09:45–15:36", "+16h"} {
		if !strings.Contains(line, keep) {
			t.Errorf("%q missing in %q", keep, line)
		}
	}
	// Everything switched on at once is over the real budget: it must still end up as one line.
	b := weatherTextBudget("botIAask", "#chan")
	if got := formatWeatherNow(s, b, false, "!"); b < 350 || b > ircTextBudget || len(got) > b {
		t.Errorf("budget %d, line %d", b, len(got))
	}
}

func TestForecast(t *testing.T) {
	s := testSnapshot()
	s.Daily[1] = weather.Day{Weekday: "Thu", Icon: "thunder", MaxC: -0.4, MinC: -6, PoP: 47, WindKmh: 60, WindDeg: 360}
	full := formatForecast(s, 1000, false)
	want := "[FORECAST] Bergen, Vestland, Norway — Today ☀5°/2° rain 0% wind ↘18 | Thu ⚡0°/-6° snow 47% wind ↓60 | " +
		"Fri ☀5°/2° rain 0% wind ↘18 | Sat ☀5°/2° rain 0% wind ↘18 | Sun ☀5°/2° rain 0% wind ↘18 | °C, km/h"
	if got := ircCodes.ReplaceAllString(full, ""); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	for _, b := range []int{len(full) - 1, len(full) - 30, 150} {
		if got := formatForecast(s, b, false); len(got) > b || !strings.Contains(got, "Today") || strings.Contains(got, "km/h") {
			t.Errorf("budget %d: %d bytes %q", b, len(got), got)
		}
	}
}

func TestSunTimesAndWind(t *testing.T) {
	for want, d := range map[string]weather.Day{
		"polar night":  {Sunrise: "2026-12-30T00:00", Sunset: "2026-12-30T00:00"},
		"midnight sun": {Sunrise: "2026-12-31T00:00", Sunset: "2027-01-01T00:00"},
		"":             {Sunrise: "x"},
	} {
		if got := sunTimes(d); got != want {
			t.Errorf("sunTimes(%+v) = %q, want %q", d, got, want)
		}
	}
	for deg, want := range map[float64]string{0: "↓ N", 22: "↓ N", 23: "↙ NE", 270: "→ W", 359: "↓ N", -90: "→ W"} {
		if a, n := windFrom(deg); a+" "+n != want {
			t.Errorf("windFrom(%v) = %s %s, want %s", deg, a, n, want)
		}
	}
}

func TestWeatherFahrenheit(t *testing.T) {
	for in, want := range map[string]weatherQuery{
		" -f New York ":       {place: "New York", unit: "f"},
		"Barcelona, Spain -F": {place: "Barcelona, Spain", unit: "f"},
		"Paris":               {place: "Paris"},
		"-set -c Sete":        {place: "Sete", unit: "c", set: true},
		"-DEL":                {del: true},
	} {
		if got := weatherArgs(in); got != want {
			t.Errorf("weatherArgs(%q) = %+v want %+v", in, got, want)
		}
	}
	s := &weather.Snapshot{
		Location: "X",
		Current:  &weather.Current{TempC: 20, ApparentC: 25, Humidity: 50, Summary: "Clear"},
		Daily:    []weather.Day{{Weekday: "Mon", MaxC: 30, MinC: 10}},
	}
	now, days := formatWeatherNow(s, 1000, true, "!"), formatForecast(s, 1000, true)
	for _, want := range []string{"68°F", "(↓50° ↑86°)", "feels\x02 77°"} {
		if !strings.Contains(now, want) {
			t.Errorf("missing %q in %q", want, now)
		}
	}
	for _, want := range []string{"86°", "50°", "°F, km/h"} {
		if !strings.Contains(days, want) {
			t.Errorf("missing %q in %q", want, days)
		}
	}
	if strings.Contains(now+days, "°C") {
		t.Errorf("°C left in %q %q", now, days)
	}
}

type fakeMeteo struct{}

func (fakeMeteo) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"timezone":"UTC","current":{"temperature_2m":20},
		"daily":{"time":["2026-12-30"],"weather_code":[0],"temperature_2m_max":[30],"temperature_2m_min":[10]}}`
	if strings.HasPrefix(r.URL.Host, "geocoding") {
		body = `{"results":[]}`
		if name := r.URL.Query().Get("name"); name != "Nowhereville" {
			body = `{"results":[{"name":"` + name + `","country":"Testland"}]}`
		}
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestWeatherSavedCity(t *testing.T) {
	old := weatherHTTP
	weatherHTTP = &http.Client{Transport: fakeMeteo{}}
	defer func() { weatherHTTP = old }()

	n, out := newCaptureNetwork(t, &config.Config{})
	db, err := bookmarks.NewDatabase(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	n.bookmarksDB = db

	for _, c := range []struct{ nick, args, want string }{ // args after "f:" are for !forecast
		{"Ann", "", "Usage:"},
		{"Ann", "-set", "Usage:"},
		{"Ann", "-set Nowhereville", "not saved: place not found"},
		{"Ann", "-set -f", "Saved: °F"},
		{"Ann", "-set Prefville", "Saved: Prefville, Testland (°F)"},
		{"ann", "", "68°F"},                // nick is case-folded
		{"Ann", "-c", "20°C"},              // one-off unit
		{"Ann", "Otherton", "68°F"},        // saved unit applies to any place
		{"Ann", "", "Prefville, Testland"}, // lookups don't change the saved city
		{"Ann", "-set -c", "Saved: Prefville (°C)"},
		{"Ann", "f:", "[FORECAST]\x03 Prefville, Testland"}, // the same saved city
		{"Ann", "f:-f", "86°"},
		{"Bob", "", "Usage: !weather"},
		{"Bob", "f:", "Usage: !forecast"},
		{"Ann", "-del", "forgot"},
		{"Ann", "", "Usage:"},
	} {
		before := len(out.all())
		args, forecast := strings.CutPrefix(c.args, "f:")
		n.handleWeatherArgs("#chan", c.nick, args, forecast)
		got := strings.Join(out.all()[before:], "\n")
		if !strings.Contains(got, c.want) {
			t.Errorf("%s %q: got %q, want %q", c.nick, c.args, got, c.want)
		}
	}
}
