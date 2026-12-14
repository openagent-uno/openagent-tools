package providers

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	USGSEarthquakesProvider = "usgs-earthquakes-feed"
	USGSEarthquakesRead     = "files.usgs_earthquakes.events.list"
	usgsEarthquakesOrigin   = "https://earthquake.usgs.gov"
	usgsEarthquakesPath     = "/earthquakes/feed/v1.0/summary/4.5_day.geojson"
	usgsEarthquakesMaxBody  = 256 << 10
	usgsEarthquakesMaxItems = 20
)

type usgsEarthquakesAdapter struct{ doer HTTPDoer }

func newUSGSEarthquakesAdapter(doer HTTPDoer) *usgsEarthquakesAdapter {
	if client, ok := doer.(*http.Client); ok {
		copy := *client
		copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		copy.Jar = nil
		doer = &copy
	}
	return &usgsEarthquakesAdapter{doer: doer}
}

func (*usgsEarthquakesAdapter) Provider() string              { return USGSEarthquakesProvider }
func (*usgsEarthquakesAdapter) Capability() domain.Capability { return domain.Files }
func (*usgsEarthquakesAdapter) CredentialFree()               {}

func (a *usgsEarthquakesAdapter) Operations() []domain.Operation {
	const description = "Read up to 20 worldwide magnitude 4.5+ earthquake records from the past day in the USGS summary feed."
	return []domain.Operation{{
		Name: USGSEarthquakesRead, Provider: a.Provider(), Capability: a.Capability(),
		Description: description, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
		Retry:       domain.RetryPolicy{MaxAttempts: 1},
		Preview:     domain.ActionPreview{Method: http.MethodGet, Path: usgsEarthquakesPath, Summary: description},
	}}
}

func (a *usgsEarthquakesAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if inv.Operation.Name != USGSEarthquakesRead || inv.Operation.Provider != a.Provider() ||
		inv.Operation.Capability != a.Capability() || inv.Operation.Mode != domain.OperationTyped ||
		inv.Operation.Risk != domain.RiskRead || inv.Connection.Provider != a.Provider() ||
		inv.Connection.Validate(inv.Principal.WorkspaceID, a.Capability()) != nil || len(inv.Connection.Scopes) != 0 {
		return domain.ActionPreview{}, domain.ErrDenied
	}
	for _, raw := range []json.RawMessage{inv.Arguments, inv.Connection.Config} {
		if len(raw) == 0 {
			continue
		}
		decoded, err := decodeUniqueMCPJSON(raw, 1024)
		object, ok := decoded.(map[string]any)
		if err != nil || !ok || len(object) != 0 {
			return domain.ActionPreview{}, domain.ErrInvalidArguments
		}
	}
	return a.Operations()[0].Preview, nil
}

func (a *usgsEarthquakesAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if _, err := a.Preview(inv); err != nil {
		return domain.Result{}, err
	}
	if !inv.Credential.IsNone() {
		return domain.Result{}, domain.ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, usgsEarthquakesOrigin+usgsEarthquakesPath, nil)
	if err != nil {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/geo+json, application/json")
	req.Header.Set("User-Agent", "OpenAgent-Connector/1.0")
	failure := &domain.ProviderError{Attempts: 1}
	resp, err := a.doer.Do(req)
	if err != nil || resp == nil || resp.Body == nil {
		failure.Kind = "network_error"
		return domain.Result{}, failure
	}
	defer resp.Body.Close()
	failure.StatusCode = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		failure.Kind = "provider_error"
		return domain.Result{}, failure
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/json" && mediaType != "application/geo+json") {
		failure.Kind = "invalid_response"
		return domain.Result{}, failure
	}
	raw, tooLarge, err := readBounded(resp.Body, usgsEarthquakesMaxBody)
	failure.ResponseBytes = int64(len(raw))
	if err != nil || tooLarge {
		failure.Kind = "invalid_response"
		return domain.Result{}, failure
	}
	data, ok := projectUSGSEarthquakes(raw)
	if !ok {
		failure.Kind = "invalid_response"
		return domain.Result{}, failure
	}
	return domain.Result{Data: data, ProviderStatus: resp.StatusCode, Attempts: 1, ResponseBytes: failure.ResponseBytes}, nil
}

type usgsEarthquake struct {
	ID         string  `json:"id"`
	TimeUnixMS int64   `json:"time_unix_ms"`
	Magnitude  float64 `json:"magnitude"`
	Place      string  `json:"place,omitempty"`
}

type usgsEarthquakesSummary struct {
	GeneratedUnixMS int64            `json:"generated_unix_ms"`
	Events          []usgsEarthquake `json:"events"`
}

func projectUSGSEarthquakes(raw []byte) (usgsEarthquakesSummary, bool) {
	var data usgsEarthquakesSummary
	decoded, err := decodeUniqueMCPJSON(raw, usgsEarthquakesMaxBody)
	root, _ := decoded.(map[string]any)
	metadata, _ := root["metadata"].(map[string]any)
	features, hasFeatures := root["features"].([]any)
	generated, _ := metadata["generated"].(json.Number)
	generatedMS, timeErr := generated.Int64()
	count, _ := metadata["count"].(json.Number)
	featureCount, countErr := count.Int64()
	if err != nil || root["type"] != "FeatureCollection" || metadata["status"] != json.Number("200") ||
		!hasFeatures || timeErr != nil || generatedMS <= 0 || countErr != nil || featureCount != int64(len(features)) {
		return data, false
	}
	events := make([]usgsEarthquake, 0, len(features))
	for _, value := range features {
		feature, _ := value.(map[string]any)
		properties, _ := feature["properties"].(map[string]any)
		kind, _ := properties["type"].(string)
		if feature["type"] != "Feature" || kind == "" {
			return data, false
		}
		if kind != "earthquake" {
			continue
		}
		id, _ := feature["id"].(string)
		eventTime, _ := properties["time"].(json.Number)
		eventMS, timeErr := eventTime.Int64()
		magnitude, _ := properties["mag"].(json.Number)
		mag, magErr := magnitude.Float64()
		if !domain.ValidResourceID(id) || timeErr != nil || eventMS <= 0 || magErr != nil || mag < 4.5 {
			return data, false
		}
		place, _ := properties["place"].(string)
		if len(place) > 256 || strings.ContainsFunc(place, unicode.IsControl) {
			place = ""
		}
		events = append(events, usgsEarthquake{ID: id, TimeUnixMS: eventMS, Magnitude: mag, Place: place})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].TimeUnixMS > events[j].TimeUnixMS })
	if len(events) > usgsEarthquakesMaxItems {
		events = events[:usgsEarthquakesMaxItems]
	}
	return usgsEarthquakesSummary{GeneratedUnixMS: generatedMS, Events: events}, true
}
