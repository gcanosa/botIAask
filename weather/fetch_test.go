package weather

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// One network error per host is retried, a resolved city is not geocoded again, and a lasting
// failure never shows the raw URL to users.
func TestFetchRetriesAndCachesCity(t *testing.T) {
	calls := map[string]int{}
	down := false
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		calls[r.URL.Host]++
		if down || calls[r.URL.Host] == 1 {
			return nil, errors.New("TLS handshake timeout")
		}
		body := `{"timezone":"UTC","current":{"temperature_2m":21}}`
		if strings.HasPrefix(r.URL.Host, "geocoding") {
			body = `{"results":[{"name":"Testville","latitude":1,"longitude":2,"country":"Nowhere"}]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	for _, q := range []string{"Testville", " testville "} {
		snap, err := FetchSnapshot(context.Background(), client, q)
		if err != nil || !snap.OK || snap.Current.TempC != 21 {
			t.Fatalf("%q: %+v %v", q, snap, err)
		}
	}
	if n := calls["geocoding-api.open-meteo.com"]; n != 2 {
		t.Fatalf("geocoding calls = %d, want 2 (failure + retry, then cached)", n)
	}

	down = true
	snap, err := FetchSnapshot(context.Background(), client, "Elsewhere")
	if err != nil || snap.OK || strings.Contains(snap.Message, "http") {
		t.Fatalf("down: %+v %v", snap, err)
	}
	if n := calls["geocoding-api.open-meteo.com"]; n != 4 {
		t.Fatalf("geocoding calls = %d, want 4 (exactly one retry)", n)
	}
}

// Open-Meteo sends null for what a place has no data for, and may send short lists.
func TestForecastParsesHoursAndGaps(t *testing.T) {
	client := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		body := `{"timezone":"Europe/Madrid","current":{"temperature_2m":9.3,"weather_code":0,"is_day":0,"visibility":null,"pressure_msl":1014.4},
			"hourly":{"temperature_2m":[9.3,8.6],"weather_code":[0,3],"is_day":[1],"precipitation_probability":[null,40]},
			"daily":{"time":["2026-12-30","2026-12-31"],"weather_code":[3,3],"temperature_2m_max":[15,14],"temperature_2m_min":[6,7],
				"sunrise":["2026-12-30T08:17"],"sunset":["2026-12-30T17:30"],"wind_speed_10m_max":[11.9,18.3]}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})}
	s, err := forecast(context.Background(), client, &LocationLabel{Display: "X"})
	if err != nil {
		t.Fatal(err)
	}
	if c := s.Current; c.Icon != "night_clear" || c.VisibilityM != nil || c.PressureHPa != 1014.4 {
		t.Errorf("current %+v", c)
	}
	if len(s.Hours) != 2 || s.Hours[0] != (Hour{9.3, "clear", 0}) || s.Hours[1] != (Hour{8.6, "cloud", 40}) {
		t.Errorf("hours %+v", s.Hours)
	}
	if len(s.Daily) != 2 || s.Daily[0].Sunset != "2026-12-30T17:30" || s.Daily[1].Sunset != "" || s.Daily[1].WindKmh != 18.3 {
		t.Errorf("daily %+v", s.Daily)
	}
}
