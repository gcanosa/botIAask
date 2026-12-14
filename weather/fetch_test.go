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
