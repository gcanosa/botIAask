package weather

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"botIAask/internal/httpx"
	"botIAask/internal/ttlcache"
)

const userAgent = "botIAask/weather (+https://github.com/)"

// attemptTimeout bounds one HTTP attempt, so a stalled TLS handshake leaves room for the retry
// inside the callers' 20s budget.
const attemptTimeout = 5 * time.Second

// geoCache remembers resolved places (they don't move), keyed by the lower-cased query.
var geoCache = ttlcache.Cache[string, *LocationLabel]{TTL: 30 * 24 * time.Hour, Max: 500}

// getJSON GETs u into v, retrying once on a network error (not on an HTTP error status).
func getJSON(ctx context.Context, client *http.Client, what, u string, v any) error {
	retry, err := getJSONOnce(ctx, client, what, u, v)
	if retry && ctx.Err() == nil {
		log.Printf("weather: %s: %v (retrying)", what, err)
		_, err = getJSONOnce(ctx, client, what, u, v)
	}
	return err
}

func getJSONOnce(ctx context.Context, client *http.Client, what, u string, v any) (retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, attemptTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", userAgent)
	res, err := client.Do(req)
	if err != nil {
		return true, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return false, fmt.Errorf("%s: %s: %s", what, res.Status, strings.TrimSpace(string(b)))
	}
	err = httpx.DecodeJSON(res.Body, httpx.MaxBody, v)
	return err != nil, err
}

// unavailable logs the real error and returns a snapshot with a message fit for users.
func unavailable(err error) *Snapshot {
	log.Printf("weather: %v", err)
	return &Snapshot{OK: false, Message: "service temporarily unavailable, try again", Attribution: "open-meteo.com"}
}

// LocationLabel is a resolved place name for display.
type LocationLabel struct {
	Display   string
	Latitude  float64
	Longitude float64
}

// Current is right-now conditions.
type Current struct {
	TempC     float64 `json:"temp_c"`
	ApparentC float64 `json:"apparent_c"`
	Code      int     `json:"code"`
	Summary   string  `json:"summary"`
	Icon      string  `json:"icon"`
	WindKmh   float64 `json:"wind_kmh"`
	Humidity  int     `json:"humidity"`
	IsDay     int     `json:"is_day"`

	WindDeg     float64  `json:"wind_deg"` // where it blows from, 0 = north
	GustKmh     float64  `json:"gust_kmh"`
	PrecipMM    float64  `json:"precip_mm"`
	PressureHPa float64  `json:"pressure_hpa"`           // 0 = unknown
	VisibilityM *float64 `json:"visibility_m,omitempty"` // nil = unknown
}

// Hour is one step of the hourly forecast.
type Hour struct {
	TempC float64
	Icon  string
	PoP   int
}

// Day is one calendar row in the daily forecast.
type Day struct {
	Date    string  `json:"date"`
	Weekday string  `json:"weekday"`
	Code    int     `json:"code"`
	Summary string  `json:"summary"`
	Icon    string  `json:"icon"`
	MaxC    float64 `json:"max_c"`
	MinC    float64 `json:"min_c"`
	PoP     int     `json:"pop"`
	WindKmh float64 `json:"wind_kmh"`
	WindDeg float64 `json:"wind_deg"`
	// Local "2006-01-02T15:04". Polar night: both are the day's midnight; midnight sun: sunset is
	// the next midnight.
	Sunrise string `json:"sunrise,omitempty"`
	Sunset  string `json:"sunset,omitempty"`
}

// Snapshot is the API payload for the web panel.
type Snapshot struct {
	OK          bool     `json:"ok"`
	Message     string   `json:"message,omitempty"`
	Location    string   `json:"location,omitempty"`
	Timezone    string   `json:"timezone,omitempty"`
	FetchedAt   string   `json:"fetched_at,omitempty"`
	Current     *Current `json:"current,omitempty"`
	Daily       []Day    `json:"daily,omitempty"`
	Hours       []Hour   `json:"-"` // IRC only; Hours[n] is n hours from now
	Attribution string   `json:"attribution"`
}

// FetchSnapshot resolves query (e.g. "Barcelona, Spain") and loads forecast from Open-Meteo.
func FetchSnapshot(ctx context.Context, client *http.Client, query string) (*Snapshot, error) {
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	q := strings.TrimSpace(query)
	if q == "" {
		return &Snapshot{OK: false, Message: "location is empty", Attribution: "open-meteo.com"}, nil
	}

	key := strings.ToLower(q)
	loc, ok := geoCache.Get(key)
	if !ok {
		var err error
		if loc, err = geocode(ctx, client, q); err != nil {
			return unavailable(err), nil
		}
	}
	if loc == nil {
		return &Snapshot{OK: false, Message: "place not found", Attribution: "open-meteo.com"}, nil
	}
	geoCache.Put(key, loc)

	snap, err := forecast(ctx, client, loc)
	if err != nil {
		return unavailable(err), nil
	}
	return snap, nil
}

type geoPlace struct {
	Name        string  `json:"name"`
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
	Country     string  `json:"country"`
	CountryCode string  `json:"country_code"`
	Admin1      string  `json:"admin1"`
}

type geoResp struct {
	Results []geoPlace `json:"results"`
}

// geoAlias maps country spellings Open-Meteo's search does not know to ISO codes.
// ponytail: four common ones; add more when someone hits another.
var geoAlias = map[string]string{"czech republic": "cz", "uk": "gb", "usa": "us", "turkey": "tr"}

// preferHint moves the first place whose country, country code or region equals one of the
// comma-separated parts of hint to the front.
func preferHint(res []geoPlace, hint string) {
	for _, part := range strings.Split(hint, ",") {
		h := strings.ToLower(strings.TrimSpace(part))
		if a, ok := geoAlias[h]; ok {
			h = a
		}
		for i, r := range res {
			if strings.EqualFold(r.Country, h) || strings.EqualFold(r.CountryCode, h) || strings.EqualFold(r.Admin1, h) {
				res[0], res[i] = res[i], res[0]
				return
			}
		}
	}
}

func geoSearch(ctx context.Context, client *http.Client, name string, count int) ([]geoPlace, error) {
	u := "https://geocoding-api.open-meteo.com/v1/search?" + url.Values{
		"name":     {name},
		"count":    {strconv.Itoa(count)},
		"language": {"en"},
	}.Encode()
	var g geoResp
	if err := getJSON(ctx, client, "geocoding", u, &g); err != nil {
		return nil, err
	}
	return g.Results, nil
}

func geocode(ctx context.Context, client *http.Client, name string) (*LocationLabel, error) {
	results, err := geoSearch(ctx, client, name, 1)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		// The search only understands some "City, Qualifier" forms ("Berlin, Germany" works,
		// "Prague, Czech Republic" does not: it knows the country as "Czechia"). Retry on the
		// city alone and let the qualifier pick among the candidates.
		city, hint, ok := strings.Cut(name, ",")
		if !ok {
			return nil, nil
		}
		if results, err = geoSearch(ctx, client, strings.TrimSpace(city), 10); err != nil || len(results) == 0 {
			return nil, err
		}
		preferHint(results, hint)
	}
	r := results[0]
	var display string
	if r.Country != "" {
		if r.Admin1 != "" && r.Admin1 != r.Name {
			display = r.Name + ", " + r.Admin1 + ", " + r.Country
		} else {
			display = r.Name + ", " + r.Country
		}
	} else {
		display = r.Name
	}
	return &LocationLabel{
		Display:   display,
		Latitude:  r.Latitude,
		Longitude: r.Longitude,
	}, nil
}

type fcResp struct {
	Timezone     string            `json:"timezone"`
	Current      fcCurrent         `json:"current"`
	CurrentUnits map[string]string `json:"current_units"`
	Daily        fcDaily           `json:"daily"`
	DailyUnits   map[string]string `json:"daily_units"`
	Hourly       fcHourly          `json:"hourly"`
}

type fcCurrent struct {
	Temperature2m       *float64 `json:"temperature_2m"`
	ApparentTemperature *float64 `json:"apparent_temperature"`
	RelativeHumidity2m  *int     `json:"relative_humidity_2m"`
	WeatherCode         *int     `json:"weather_code"`
	WindSpeed10m        *float64 `json:"wind_speed_10m"`
	IsDay               *int     `json:"is_day"`
	WindDirection10m    float64  `json:"wind_direction_10m"`
	WindGusts10m        float64  `json:"wind_gusts_10m"`
	Precipitation       float64  `json:"precipitation"`
	PressureMSL         float64  `json:"pressure_msl"`
	Visibility          *float64 `json:"visibility"`
}

type fcHourly struct {
	Temperature2m     []float64 `json:"temperature_2m"`
	WeatherCode       []int     `json:"weather_code"`
	IsDay             []int     `json:"is_day"`
	PrecipitationProb []int     `json:"precipitation_probability"`
}

type fcDaily struct {
	Time                 []string  `json:"time"`
	WeatherCode          []int     `json:"weather_code"`
	Temperature2mMax     []float64 `json:"temperature_2m_max"`
	Temperature2mMin     []float64 `json:"temperature_2m_min"`
	PrecipitationProbMax []int     `json:"precipitation_probability_max"`
	WindSpeed10mMax      []float64 `json:"wind_speed_10m_max"`
	WindDirection10m     []float64 `json:"wind_direction_10m_dominant"`
	Sunrise              []string  `json:"sunrise"`
	Sunset               []string  `json:"sunset"`
}

// at is s[i], or the zero value when Open-Meteo sent fewer entries.
func at[T any](s []T, i int) (v T) {
	if i < len(s) {
		v = s[i]
	}
	return v
}

// iconAt is IconKind with the moon for a clear night.
func iconAt(code, isDay int) string {
	if k := IconKind(code); k != "clear" || isDay != 0 {
		return k
	}
	return "night_clear"
}

func forecast(ctx context.Context, client *http.Client, loc *LocationLabel) (*Snapshot, error) {
	v := url.Values{}
	v.Set("latitude", formatCoord(loc.Latitude))
	v.Set("longitude", formatCoord(loc.Longitude))
	v.Set("timezone", "auto")
	v.Set("wind_speed_unit", "kmh")
	v.Set("forecast_days", "5")
	v.Set("current", strings.Join([]string{
		"temperature_2m", "apparent_temperature", "relative_humidity_2m", "weather_code", "wind_speed_10m", "is_day",
		"wind_direction_10m", "wind_gusts_10m", "precipitation", "pressure_msl", "visibility",
	}, ","))
	v.Set("daily", strings.Join([]string{
		"weather_code", "temperature_2m_max", "temperature_2m_min", "precipitation_probability_max",
		"wind_speed_10m_max", "wind_direction_10m_dominant", "sunrise", "sunset",
	}, ","))
	v.Set("forecast_hours", "17") // now … +16h
	v.Set("hourly", "temperature_2m,weather_code,is_day,precipitation_probability")
	u := "https://api.open-meteo.com/v1/forecast?" + v.Encode()
	var raw fcResp
	if err := getJSON(ctx, client, "forecast", u, &raw); err != nil {
		return nil, err
	}
	locName := strings.TrimSpace(loc.Display)
	tzName := raw.Timezone
	locTZ, err := time.LoadLocation(tzName)
	if err != nil {
		locTZ = time.UTC
		tzName = "UTC"
	}

	var cur Current
	if raw.Current.Temperature2m != nil {
		cur.TempC = *raw.Current.Temperature2m
	}
	if raw.Current.ApparentTemperature != nil {
		cur.ApparentC = *raw.Current.ApparentTemperature
	} else {
		cur.ApparentC = cur.TempC
	}
	if raw.Current.RelativeHumidity2m != nil {
		cur.Humidity = *raw.Current.RelativeHumidity2m
	}
	if raw.Current.WeatherCode != nil {
		cur.Code = *raw.Current.WeatherCode
	}
	if raw.Current.WindSpeed10m != nil {
		cur.WindKmh = *raw.Current.WindSpeed10m
	}
	if raw.Current.IsDay != nil {
		cur.IsDay = *raw.Current.IsDay
	}
	cur.Summary = WMOCodeSummary(cur.Code)
	cur.Icon = iconAt(cur.Code, cur.IsDay)
	cur.WindDeg = raw.Current.WindDirection10m
	cur.GustKmh = raw.Current.WindGusts10m
	cur.PrecipMM = raw.Current.Precipitation
	cur.PressureHPa = raw.Current.PressureMSL
	cur.VisibilityM = raw.Current.Visibility

	hours := make([]Hour, 0, len(raw.Hourly.Temperature2m))
	for i, t := range raw.Hourly.Temperature2m {
		hours = append(hours, Hour{
			TempC: t,
			Icon:  iconAt(at(raw.Hourly.WeatherCode, i), at(raw.Hourly.IsDay, i)),
			PoP:   at(raw.Hourly.PrecipitationProb, i),
		})
	}

	days := make([]Day, 0, len(raw.Daily.Time))
	for i := range raw.Daily.Time {
		if i >= len(raw.Daily.WeatherCode) || i >= len(raw.Daily.Temperature2mMax) || i >= len(raw.Daily.Temperature2mMin) {
			break
		}
		dateStr := raw.Daily.Time[i]
		t, err := time.ParseInLocation("2006-01-02", dateStr, locTZ)
		if err != nil {
			t = time.Now()
		}
		code := raw.Daily.WeatherCode[i]
		days = append(days, Day{
			Date:    dateStr,
			Weekday: t.Format("Mon"),
			Code:    code,
			Summary: WMOCodeSummary(code),
			Icon:    IconKind(code),
			MaxC:    raw.Daily.Temperature2mMax[i],
			MinC:    raw.Daily.Temperature2mMin[i],
			PoP:     at(raw.Daily.PrecipitationProbMax, i),
			WindKmh: at(raw.Daily.WindSpeed10mMax, i),
			WindDeg: at(raw.Daily.WindDirection10m, i),
			Sunrise: at(raw.Daily.Sunrise, i),
			Sunset:  at(raw.Daily.Sunset, i),
		})
	}

	out := &Snapshot{
		OK:          true,
		Location:    locName,
		Timezone:    tzName,
		FetchedAt:   time.Now().UTC().Format(time.RFC3339),
		Current:     &cur,
		Daily:       days,
		Hours:       hours,
		Attribution: "open-meteo.com",
	}
	return out, nil
}

func formatCoord(f float64) string {
	return strconv.FormatFloat(f, 'f', 4, 64)
}
