package irc

import (
	"io"
	"math"
	"net/http"
	"path/filepath"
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

func TestWeatherFallsBackTo3Days(t *testing.T) {
	s := &weather.Snapshot{
		Location: "Barcelona, Catalonia, Spain",
		Current:  &weather.Current{TempC: 21, ApparentC: 24, Humidity: 80, WindKmh: 3, Summary: "Partly cloudy", Icon: "partly"},
	}
	for _, d := range []string{"Mon", "Tue", "Wed", "Thu", "Fri"} {
		s.Daily = append(s.Daily, weather.Day{Weekday: d, Icon: "clear", MaxC: 24, MinC: 15})
	}
	full, _ := formatWeatherIRCLines(s, 1000, false)
	if !strings.Contains(full, "5d:") || strings.Contains(full, "open-meteo") {
		t.Fatalf("roomy budget: %q", full)
	}
	l1, l2 := formatWeatherIRCLines(s, len(full)-1, false)
	if l2 != "" || !strings.Contains(l1, "3d:") || len(l1) >= len(full) {
		t.Fatalf("tight budget: %q / %q", l1, l2)
	}
	l1, l2 = formatWeatherIRCLines(s, 100, false)
	if l2 == "" || !strings.Contains(l2, "5d:") {
		t.Fatalf("tiny budget should split: %q / %q", l1, l2)
	}
	if b := weatherTextBudget("botIAask", "#chan"); b < 350 || b > ircTextBudget {
		t.Fatalf("budget %d", b)
	}
	t.Logf("budget=%d len5=%d len3=%d\n%s", weatherTextBudget("botIAask", "#chan"), len(full), len(l1), full)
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
	l, _ := formatWeatherIRCLines(s, 1000, true)
	for _, want := range []string{"68°F", "(↓50° ↑86°)", "77°F", "86°", "50°"} {
		if !strings.Contains(l, want) {
			t.Errorf("missing %q in %q", want, l)
		}
	}
	if strings.Contains(l, "°C") {
		t.Errorf("°C left in %q", l)
	}
}

type fakeMeteo struct{}

func (fakeMeteo) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"timezone":"UTC","current":{"temperature_2m":20}}`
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

	for _, c := range []struct{ nick, args, want string }{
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
		{"Bob", "", "Usage:"},
		{"Ann", "-del", "forgot"},
		{"Ann", "", "Usage:"},
	} {
		before := len(out.all())
		n.handleWeatherArgs("#chan", c.nick, c.args)
		got := strings.Join(out.all()[before:], "\n")
		if !strings.Contains(got, c.want) {
			t.Errorf("%s %q: got %q, want %q", c.nick, c.args, got, c.want)
		}
	}
}

func TestWeatherAlias(t *testing.T) {
	n, out := newEventNetwork(t)
	for i, msg := range []string{"!weather", "!w", "!w -f"} {
		fire(n, "ann!u@h", "PRIVMSG", "#chan", msg)
		waitFor(t, msg, func() bool { return count(out, "weather [-f|-c] <place>") == i+1 })
	}
	fire(n, "ann!u@h", "PRIVMSG", "#chan", "!wiki")
	waitFor(t, "!wiki", has(out, "wiki"))
	if count(out, "weather [-f|-c] <place>") != 3 {
		t.Fatalf("!wiki was taken for !w: %v", out.all())
	}
}
