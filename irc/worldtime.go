package irc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // zone data in the binary: slim container images may not ship /usr/share/zoneinfo

	"botIAask/internal/httpx"
	"botIAask/internal/ttlcache"
	"botIAask/meta"
)

// worldTimeCities is west→east. Each IANA location appears at most once; labels are the display names.
var worldTimeCities = []struct {
	Label    string
	Location string
}{
	{"Honolulu", "Pacific/Honolulu"},
	{"Los Angeles", "America/Los_Angeles"},
	{"Chicago", "America/Chicago"},
	{"New York", "America/New_York"},
	{"Mexico City", "America/Mexico_City"},
	{"São Paulo", "America/Sao_Paulo"},
	{"Buenos Aires", "America/Argentina/Buenos_Aires"},
	{"London", "Europe/London"},
	{"Barcelona", "Europe/Madrid"},
	{"Dubai", "Asia/Dubai"},
	{"Mumbai", "Asia/Kolkata"},
	{"Singapore", "Asia/Singapore"},
	{"Shanghai", "Asia/Shanghai"},
	{"Tokyo", "Asia/Tokyo"},
	{"Sydney", "Australia/Sydney"},
	{"Auckland", "Pacific/Auckland"},
}

// worldTimeZones loads each distinct zone once (zoneinfo is parsed from disk on every LoadLocation);
// zones that fail to load are left out.
var worldTimeZones = sync.OnceValue(func() []struct {
	label string
	loc   *time.Location
} {
	var out []struct {
		label string
		loc   *time.Location
	}
	seen := make(map[string]struct{})
	for _, c := range worldTimeCities {
		if _, dup := seen[c.Location]; dup {
			continue
		}
		seen[c.Location] = struct{}{}
		if loc, err := time.LoadLocation(c.Location); err == nil {
			out = append(out, struct {
				label string
				loc   *time.Location
			}{c.Label, loc})
		}
	}
	return out
})

// handleTimeCommand shows current local times for major world cities, one per IANA zone.
func (b *ircNetwork) handleTimeCommand(target string) {
	now := time.Now()
	// Wrap only between cities, so a city is never split across two lines.
	const tag = "\x0303,01[TIME]\x03"
	var lines []string
	cur := tag
	for _, c := range worldTimeZones() {
		entry := fmt.Sprintf("%s %s%s%s", ircBoldLabel(c.label), ircYellow, now.In(c.loc).Format("Mon 2 15:04 MST"), ircEnd)
		switch {
		case cur == tag: // first city sits right after the tag
			cur += " " + entry
		case len(cur)+len(" · ")+len(entry) > ircTextBudget:
			lines = append(lines, cur)
			cur = entry
		default:
			cur += " · " + entry
		}
	}
	lines = append(lines, cur)
	for _, line := range lines {
		b.sendPrivmsg(target, b.sanitize(line))
	}
}

// Places are geocoded by Nominatim (fallback: Open-Meteo geocoding, which gives cities an IANA zone);
// any place without a zone is resolved through Open-Meteo's forecast endpoint's timezone=auto.
// ponytail: a multi-zone country/state (US, Russia, Brazil) shows its centroid's zone; name a city for others.
var (
	timeGeoAPI = "https://geocoding-api.open-meteo.com"
	timeTZAPI  = "https://api.open-meteo.com"
)

// timePlaceCache maps a lowered query to its display label and IANA zone (places don't move).
var timePlaceCache = ttlcache.Cache[string, [2]string]{TTL: 24 * time.Hour, Max: 512}

var errTimeNoPlace = errors.New("not found")

func timeGetJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", meta.Name+"/"+meta.Version+" (IRC bot)")
	resp, err := weatherHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return httpx.DecodeJSON(resp.Body, httpx.MaxBody, v)
}

// resolveTimePlace returns a display label and IANA zone name for a city or country.
func resolveTimePlace(ctx context.Context, query string) (label, zone string, err error) {
	key := strings.ToLower(query)
	if v, ok := timePlaceCache.Get(key); ok {
		return v[0], v[1], nil
	}
	// Nominatim (as !map) first: it ranks by importance and knows states/regions, while Open-Meteo has
	// no states and its top hit can be a hamlet ("Texas" → Colfax, WV; "California" → a Missouri town).
	// Open-Meteo is the fallback when Nominatim's 1 req/s budget is spent or it fails.
	var lat, lon string
	if name, nlat, nlon, _, ok, err := geocode(ctx, query); ok && err == nil {
		// "Barcelona, Barcelonès, Barcelona, Catalonia, Spain" → place, region, country
		if parts := strings.Split(name, ", "); len(parts) > 3 {
			name = strings.Join([]string{parts[0], parts[len(parts)-2], parts[len(parts)-1]}, ", ")
		}
		label, lat, lon = cutRunes(name, 120), nlat, nlon
	} else {
		var g struct {
			Results []struct {
				Name      string  `json:"name"`
				Admin1    string  `json:"admin1"`
				Country   string  `json:"country"`
				Timezone  string  `json:"timezone"`
				Latitude  float64 `json:"latitude"`
				Longitude float64 `json:"longitude"`
			} `json:"results"`
		}
		u := timeGeoAPI + "/v1/search?" + url.Values{"name": {query}, "count": {"1"}, "language": {"en"}}.Encode()
		if err := timeGetJSON(ctx, u, &g); err != nil {
			return "", "", err
		}
		if len(g.Results) == 0 {
			return "", "", errTimeNoPlace
		}
		r := g.Results[0]
		label = r.Name
		for _, part := range []string{r.Admin1, r.Country} {
			if part != "" && part != r.Name && !strings.HasSuffix(label, ", "+part) {
				label += ", " + part
			}
		}
		zone, lat, lon = r.Timezone, fmt.Sprint(r.Latitude), fmt.Sprint(r.Longitude)
	}
	if zone == "" {
		var f struct {
			Timezone string `json:"timezone"`
		}
		u := timeTZAPI + "/v1/forecast?" + url.Values{"latitude": {lat}, "longitude": {lon}, "timezone": {"auto"}}.Encode()
		if err := timeGetJSON(ctx, u, &f); err != nil {
			return "", "", err
		}
		zone = f.Timezone
	}
	if zone == "" {
		return "", "", errTimeNoPlace
	}
	timePlaceCache.Put(key, [2]string{label, zone})
	return label, zone, nil
}

// zoneHours holds the common zone abbreviations as hours from UTC. They are literal: EST is UTC-5 in
// July too. One with several meanings gets the best known: BST British, CST US Central, IST India.
var zoneHours = map[string]float64{
	"UTC": 0, "GMT": 0, "WET": 0, "BST": 1, "CET": 1, "CEST": 2, "EET": 2, "EEST": 3, "MSK": 3,
	"HST": -10, "AKST": -9, "AKDT": -8, "PST": -8, "PDT": -7, "MST": -7, "MDT": -6, "CST": -6, "CDT": -5,
	"EST": -5, "EDT": -4, "ART": -3, "BRT": -3,
	"IST": 5.5, "SGT": 8, "HKT": 8, "AWST": 8, "JST": 9, "KST": 9, "ACST": 9.5, "AEST": 10, "AEDT": 11,
	"NZST": 12, "NZDT": 13,
}

var (
	// timeOffset matches anything that starts like an offset; the hours stay empty when the rest is wrong.
	timeOffset = regexp.MustCompile(`^(?:UTC|GMT)?([+-])(?:(\d{1,2})(?::?([0-5]\d))?$)?`)
	zoneWord   = regexp.MustCompile(`(^|[/_])[a-z]`)

	errTimeOffset = errors.New("offsets go from UTC-12 to UTC+14, e.g. utc+6, gmt-3, utc+5:30")
)

// parseTimeZone reads an offset ("utc+6", "gmt -3", "+5:30"), an abbreviation ("est") or an IANA name
// ("europe/madrid"). A nil location without an error means the query is something else: a place.
func parseTimeZone(query string) (*time.Location, error) {
	q := strings.ToUpper(strings.Join(strings.Fields(query), ""))
	if h, ok := zoneHours[q]; ok {
		return time.FixedZone(q, int(h*3600)), nil
	}
	if m := timeOffset.FindStringSubmatch(q); m != nil {
		h, err := strconv.Atoi(m[2])
		mins, _ := strconv.Atoi(m[3]) // absent = 0
		off := h*60 + mins
		if m[1] == "-" {
			off = -off
		}
		if err != nil || off < -12*60 || off > 14*60 {
			return nil, errTimeOffset
		}
		return time.FixedZone(fmt.Sprintf("UTC%s%02d:%02d", m[1], h, mins), off*60), nil
	}
	if strings.Contains(query, "/") {
		// Zone names are case-sensitive. ponytail: an odd one in lower case (port-au-prince) goes on as a place.
		name := strings.ReplaceAll(query, " ", "_")
		for _, n := range []string{zoneWord.ReplaceAllStringFunc(strings.ToLower(name), strings.ToUpper), name} {
			if loc, err := time.LoadLocation(n); err == nil {
				return loc, nil
			}
		}
	}
	return nil, nil
}

// handleTimePlaceCommand answers !time <city|country|zone> with the local time and zone there.
func (b *ircNetwork) handleTimePlaceCommand(target, sender, query string) {
	if loc, err := parseTimeZone(query); err != nil {
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: Time: %v", sender, err)))
		return
	} else if loc != nil {
		now := time.Now().In(loc)
		label := loc.String()
		if !strings.HasPrefix(label, "UTC") {
			label += now.Format(" (UTC-07:00)")
		}
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("\x0303,01[TIME]\x03 🕒 %s · %s%s%s%s",
			ircBoldLabel(label), ircBold, ircYellow, now.Format("Mon 2 Jan 15:04:05 2006"), ircEnd+ircBold)))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	label, zone, err := resolveTimePlace(ctx, query)
	var loc *time.Location
	if err == nil {
		loc, err = time.LoadLocation(zone)
	}
	switch {
	case errors.Is(err, errTimeNoPlace):
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: Time: no place found for %q", sender, query)))
		return
	case err != nil:
		b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("@%s: Time: lookup failed: %v", sender, err)))
		return
	}
	now := time.Now().In(loc)
	// bold place · bold yellow clock · light-cyan zone (same palette as !weather)
	b.sendPrivmsg(target, b.sanitize(fmt.Sprintf("\x0303,01[TIME]\x03 🕒 %s · %s%s%s%s · %s%s (UTC%s)%s",
		ircBoldLabel(label), ircBold, ircYellow, now.Format("Mon 2 Jan 15:04:05 MST 2006"), ircEnd+ircBold,
		ircLightCyan, zone, now.Format("-07:00"), ircEnd)))
}
