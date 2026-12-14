package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	AuroraProvider     = "aurora"
	AuroraForecastRead = "files.aurora.forecast.get_cell"
	auroraOrigin       = "https://services.swpc.noaa.gov"
	auroraPath         = "/json/ovation_aurora_latest.json"
	auroraSource       = "https://www.spaceweather.gov/products/aurora-30-minute-forecast"
	auroraSummary      = "Read the raw NOAA OVATION forecast value for the nearest whole-degree grid cell."
	auroraMaxBody      = 1536 << 10
	auroraCellCount    = 360 * 181
	auroraMaxTTL       = 60 * time.Second
)

type auroraGrid struct {
	values      [auroraCellCount]uint8
	observation time.Time
	forecast    time.Time
	fetched     time.Time
	expires     time.Time
}

type auroraFetch struct {
	ready chan struct{}
	err   error
}

type auroraAdapter struct {
	doer   HTTPDoer
	mu     sync.Mutex
	cache  *auroraGrid
	active *auroraFetch
}

func newAuroraAdapter(doer HTTPDoer) *auroraAdapter {
	if client, ok := doer.(*http.Client); ok {
		doer = &http.Client{Transport: client.Transport, Timeout: client.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &auroraAdapter{doer: doer}
}

func (*auroraAdapter) Provider() string              { return AuroraProvider }
func (*auroraAdapter) Capability() domain.Capability { return domain.Files }
func (*auroraAdapter) CredentialFree()               {}

func (*auroraAdapter) Operations() []domain.Operation {
	return []domain.Operation{{
		Name: AuroraForecastRead, Description: auroraSummary, Provider: AuroraProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"latitude":{"type":"number","minimum":-90,"maximum":90},"longitude":{"type":"number","minimum":-180,"maximum":180}},"required":["latitude","longitude"],"additionalProperties":false}`),
		Retry:       domain.RetryPolicy{MaxAttempts: 1},
		Preview:     domain.ActionPreview{Method: http.MethodGet, Path: auroraPath, Summary: auroraSummary},
	}}
}

type auroraCell struct{ lat, lon int }

func auroraForecastCell(inv domain.Invocation) (auroraCell, error) {
	if inv.Operation.Name != AuroraForecastRead || inv.Operation.Provider != AuroraProvider ||
		inv.Operation.Capability != domain.Files || inv.Operation.Risk != domain.RiskRead || inv.Operation.Mode != domain.OperationTyped ||
		inv.Connection.Provider != AuroraProvider || inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil ||
		len(inv.Connection.Scopes) != 0 {
		return auroraCell{}, domain.ErrDenied
	}
	if len(inv.Connection.Config) != 0 {
		config, err := decodeUniqueMCPJSON(inv.Connection.Config, 1024)
		if fields, ok := config.(map[string]any); err != nil || !ok || len(fields) != 0 {
			return auroraCell{}, domain.ErrInvalidArguments
		}
	}
	raw, err := decodeUniqueMCPJSON(inv.Arguments, 1024)
	fields, _ := raw.(map[string]any)
	lat, latOK := auroraWholeDegree(fields["latitude"], 90)
	lon, lonOK := auroraWholeDegree(fields["longitude"], 180)
	if err != nil || len(fields) != 2 || !latOK || !lonOK {
		return auroraCell{}, domain.ErrInvalidArguments
	}
	return auroraCell{lat: lat, lon: (lon + 360) % 360}, nil
}

func auroraWholeDegree(value any, limit float64) (int, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	point, err := number.Float64()
	if err != nil || math.IsNaN(point) || math.IsInf(point, 0) || math.Abs(point) > limit {
		return 0, false
	}
	// Match the forecast grid's established JavaScript clients at half-degrees.
	return int(math.Floor(point + 0.5)), true
}

func (*auroraAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if _, err := auroraForecastCell(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	return domain.ActionPreview{Method: http.MethodGet, Path: auroraPath, Summary: auroraSummary}, nil
}

type auroraForecast struct {
	Longitude   int       `json:"grid_longitude"`
	Latitude    int       `json:"grid_latitude"`
	ModelValue  uint8     `json:"model_value"`
	Observation time.Time `json:"observation_time"`
	Forecast    time.Time `json:"forecast_time"`
	FetchedAt   time.Time `json:"fetched_at"`
	SourceURL   string    `json:"source_url"`
	Attribution string    `json:"attribution"`
	Projection  string    `json:"projection"`
}

func (a *auroraAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if !inv.Credential.IsNone() {
		return domain.Result{}, domain.ErrDenied
	}
	cell, err := auroraForecastCell(inv)
	if err != nil {
		return domain.Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	grid, responseBytes, err := a.getGrid(ctx)
	if err != nil {
		return domain.Result{}, err
	}
	attempts := 0
	if responseBytes > 0 {
		attempts = 1
	}
	data := auroraForecast{
		Longitude: cell.lon, Latitude: cell.lat, ModelValue: grid.values[auroraGridIndex(cell.lon, cell.lat)],
		Observation: grid.observation, Forecast: grid.forecast, FetchedAt: grid.fetched,
		SourceURL: auroraSource, Attribution: "NOAA Space Weather Prediction Center OVATION forecast",
		Projection: "OpenAgent selects a single forecast cell and preserves its published value.",
	}
	return domain.Result{Data: data, ProviderStatus: http.StatusOK, Attempts: attempts, ResponseBytes: responseBytes}, nil
}

func (a *auroraAdapter) getGrid(ctx context.Context) (*auroraGrid, int64, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		a.mu.Lock()
		if a.cache != nil && time.Now().Before(a.cache.expires) {
			grid := a.cache
			a.mu.Unlock()
			return grid, 0, nil
		}
		if a.active == nil {
			active := &auroraFetch{ready: make(chan struct{})}
			a.active = active
			a.mu.Unlock()

			grid, size, err := a.fetchGrid(ctx)
			a.mu.Lock()
			active.err = err
			a.cache, a.active = nil, nil
			if grid != nil && time.Now().Before(grid.expires) {
				a.cache = grid
			}
			close(active.ready)
			a.mu.Unlock()
			return grid, size, err
		}
		active := a.active
		a.mu.Unlock()
		select {
		case <-active.ready:
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			if active.err != nil {
				return nil, 0, active.err
			}
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
	}
}

func (a *auroraAdapter) fetchGrid(ctx context.Context) (*auroraGrid, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, auroraOrigin+auroraPath, nil)
	if err != nil {
		return nil, 0, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "OpenAgent-Connector/1.0 (https://github.com/openagent-uno/openagent-tools)")
	failure := &domain.ProviderError{Attempts: 1}
	resp, err := a.doer.Do(req)
	if err != nil || resp == nil || resp.Body == nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		failure.Kind = "network_error"
		return nil, 0, failure
	}
	defer resp.Body.Close()
	failure.StatusCode = resp.StatusCode
	if resp.StatusCode == http.StatusTooManyRequests {
		failure.Kind = "rate_limited"
		return nil, 0, failure
	}
	if resp.StatusCode != http.StatusOK {
		failure.Kind = "provider_error"
		return nil, 0, failure
	}
	failure.Kind = "invalid_response"
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return nil, 0, failure
	}
	raw, tooLarge, err := readBounded(resp.Body, auroraMaxBody)
	failure.ResponseBytes = int64(len(raw))
	if err != nil || tooLarge {
		return nil, 0, failure
	}
	grid, ok := parseAuroraGrid(raw)
	if !ok {
		return nil, 0, failure
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	grid.fetched = time.Now().UTC()
	grid.expires = grid.fetched.Add(auroraTTL(resp.Header, grid.fetched))
	return grid, failure.ResponseBytes, nil
}

func auroraTTL(headers http.Header, fetched time.Time) time.Duration {
	var maxAge time.Duration
	var hasMaxAge bool
	for _, header := range headers.Values("Cache-Control") {
		for _, raw := range strings.Split(header, ",") {
			name, value, _ := strings.Cut(strings.ToLower(strings.TrimSpace(raw)), "=")
			switch name {
			case "no-store", "no-cache", "private":
				return 0
			case "max-age":
				seconds, err := strconv.ParseInt(strings.Trim(value, "\""), 10, 64)
				if hasMaxAge || err != nil || seconds <= 0 {
					return 0
				}
				hasMaxAge = true
				maxAge = time.Duration(min(seconds, int64(auroraMaxTTL/time.Second))) * time.Second
			}
		}
	}
	var age time.Duration
	if raw := headers.Get("Age"); raw != "" {
		seconds, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || seconds < 0 || seconds >= int64(auroraMaxTTL/time.Second) {
			return 0
		}
		age = time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(headers.Get("Date")); err == nil {
		age = max(age, fetched.Sub(date))
	}
	return max(0, maxAge-age)
}

func auroraGridIndex(lon, lat int) int { return lon*181 + lat + 90 }

func parseAuroraGrid(raw []byte) (*auroraGrid, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	grid := new(auroraGrid)
	var fields = make(map[string]bool, 5)
	var format, observed, predicted, kind string
	for decoder.More() {
		token, err := decoder.Token()
		key, _ := token.(string)
		if err != nil || fields[key] {
			return nil, false
		}
		fields[key] = true
		switch key {
		case "Data Format":
			err = decoder.Decode(&format)
		case "Observation Time":
			err = decoder.Decode(&observed)
		case "Forecast Time":
			err = decoder.Decode(&predicted)
		case "type":
			err = decoder.Decode(&kind)
		case "coordinates":
			if !parseAuroraCoordinates(decoder, grid) {
				return nil, false
			}
		default:
			return nil, false
		}
		if err != nil {
			return nil, false
		}
	}
	if close, err := decoder.Token(); err != nil || close != json.Delim('}') || len(fields) != 5 || !fields["coordinates"] ||
		format != "[Longitude, Latitude, Aurora]" || kind == "" {
		return nil, false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false
	}
	at, atErr := time.Parse(time.RFC3339, observed)
	forecast, forecastErr := time.Parse(time.RFC3339, predicted)
	if atErr != nil || forecastErr != nil || at.IsZero() || forecast.Before(at) {
		return nil, false
	}
	grid.observation, grid.forecast = at.UTC(), forecast.UTC()
	return grid, true
}

func parseAuroraCoordinates(decoder *json.Decoder, grid *auroraGrid) bool {
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return false
	}
	var seen [auroraCellCount]bool
	triplet := make([]*int, 3)
	count := 0
	for decoder.More() {
		if count == auroraCellCount || decoder.Decode(&triplet) != nil || len(triplet) != 3 ||
			triplet[0] == nil || triplet[1] == nil || triplet[2] == nil {
			return false
		}
		lon, lat, value := *triplet[0], *triplet[1], *triplet[2]
		if lon < 0 || lon >= 360 || lat < -90 || lat > 90 || value < 0 || value > 100 {
			return false
		}
		index := auroraGridIndex(lon, lat)
		if seen[index] {
			return false
		}
		seen[index] = true
		grid.values[index] = uint8(value)
		count++
	}
	token, err := decoder.Token()
	return err == nil && token == json.Delim(']') && count == auroraCellCount
}
