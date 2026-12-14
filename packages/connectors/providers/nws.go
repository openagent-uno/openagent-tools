package providers

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	NWSProvider        = "nws"
	NWSObservationRead = "files.nws.observations.get_latest"
	nwsOrigin          = "https://api.weather.gov"
	nwsStationsPath    = "/stations/"
	nwsLatestPath      = "/observations/latest"
	nwsStationID       = "^[A-Z0-9]{3,8}$"
	nwsMaxBody         = 64 << 10
	nwsSummary         = "Read the latest reported conditions, measurement time and source for a public US weather station ID."
	nwsUserAgent       = "OpenAgent-Connector/1.0 (https://github.com/openagent-uno/openagent-tools)"
)

var nwsStationPattern = regexp.MustCompile(nwsStationID)

type nwsAdapter struct{ doer HTTPDoer }

func newNWSAdapter(doer HTTPDoer) *nwsAdapter {
	if client, ok := doer.(*http.Client); ok {
		doer = &http.Client{Transport: client.Transport, Timeout: client.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &nwsAdapter{doer: doer}
}

func (*nwsAdapter) Provider() string              { return NWSProvider }
func (*nwsAdapter) Capability() domain.Capability { return domain.Files }
func (*nwsAdapter) CredentialFree()               {}

func (*nwsAdapter) Operations() []domain.Operation {
	return []domain.Operation{{
		Name: NWSObservationRead, Description: nwsSummary, Provider: NWSProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"station_id":{"type":"string","pattern":"` + nwsStationID + `"}},"required":["station_id"],"additionalProperties":false}`),
		Retry:       domain.RetryPolicy{MaxAttempts: 1},
		Preview:     domain.ActionPreview{Method: http.MethodGet, Path: nwsStationsPath + "{station_id}" + nwsLatestPath, Summary: nwsSummary},
	}}
}

func nwsStation(inv domain.Invocation) (string, error) {
	if inv.Operation.Name != NWSObservationRead || inv.Operation.Provider != NWSProvider ||
		inv.Operation.Capability != domain.Files || inv.Operation.Mode != domain.OperationTyped ||
		inv.Operation.Risk != domain.RiskRead || inv.Connection.Provider != NWSProvider ||
		inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil || len(inv.Connection.Scopes) != 0 {
		return "", domain.ErrDenied
	}
	if len(inv.Connection.Config) != 0 {
		config, err := decodeUniqueMCPJSON(inv.Connection.Config, 1024)
		if fields, ok := config.(map[string]any); err != nil || !ok || len(fields) != 0 {
			return "", domain.ErrInvalidArguments
		}
	}
	value, err := decodeUniqueMCPJSON(inv.Arguments, 1024)
	args, _ := value.(map[string]any)
	station, _ := args["station_id"].(string)
	if err != nil || len(args) != 1 || !nwsStationPattern.MatchString(station) {
		return "", domain.ErrInvalidArguments
	}
	return station, nil
}

func (*nwsAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	station, err := nwsStation(inv)
	if err != nil {
		return domain.ActionPreview{}, err
	}
	return domain.ActionPreview{Method: http.MethodGet, Path: nwsStationsPath + station + nwsLatestPath, Summary: nwsSummary}, nil
}

func (a *nwsAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if !inv.Credential.IsNone() {
		return domain.Result{}, domain.ErrDenied
	}
	station, err := nwsStation(inv)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stationURL := nwsOrigin + nwsStationsPath + station
	sourceURL := stationURL + nwsLatestPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/geo+json")
	req.Header.Set("User-Agent", nwsUserAgent)
	failure := &domain.ProviderError{Attempts: 1}
	resp, err := a.doer.Do(req)
	if err != nil || resp == nil || resp.Body == nil {
		if ctx.Err() != nil {
			return domain.Result{}, ctx.Err()
		}
		failure.Kind = "network_error"
		return domain.Result{}, failure
	}
	defer resp.Body.Close()
	failure.StatusCode = resp.StatusCode
	if resp.StatusCode == http.StatusTooManyRequests {
		failure.Kind = "rate_limited"
		return domain.Result{}, failure
	}
	if resp.StatusCode != http.StatusOK {
		failure.Kind = "provider_error"
		return domain.Result{}, failure
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (mediaType != "application/geo+json" && mediaType != "application/json") {
		failure.Kind = "invalid_response"
		return domain.Result{}, failure
	}
	raw, tooLarge, err := readBounded(resp.Body, nwsMaxBody)
	failure.ResponseBytes = int64(len(raw))
	if err != nil || tooLarge {
		failure.Kind = "invalid_response"
		return domain.Result{}, failure
	}
	data, ok := projectNWSObservation(raw, station, stationURL, sourceURL)
	if !ok {
		failure.Kind = "invalid_response"
		return domain.Result{}, failure
	}
	return domain.Result{Data: data, ProviderStatus: resp.StatusCode, Attempts: 1, ResponseBytes: int64(len(raw))}, nil
}

type nwsObservation struct {
	StationID       string   `json:"station_id"`
	ObservedAt      string   `json:"observed_at"`
	SourceURL       string   `json:"source_url"`
	Conditions      string   `json:"conditions,omitempty"`
	TemperatureC    *float64 `json:"temperature_c,omitempty"`
	HumidityPercent *float64 `json:"humidity_percent,omitempty"`
	WindSpeedKMH    *float64 `json:"wind_speed_kmh,omitempty"`
}

func projectNWSObservation(raw []byte, station, stationURL, sourceURL string) (nwsObservation, bool) {
	value, err := decodeUniqueMCPJSON(raw, nwsMaxBody)
	feature, _ := value.(map[string]any)
	properties, _ := feature["properties"].(map[string]any)
	featureType, _ := feature["type"].(string)
	returnedStation, _ := properties["station"].(string)
	timestamp, _ := properties["timestamp"].(string)
	observedAt, timeErr := time.Parse(time.RFC3339, timestamp)
	if err != nil || featureType != "Feature" || returnedStation != stationURL || timeErr != nil || observedAt.IsZero() {
		return nwsObservation{}, false
	}
	conditions, _ := properties["textDescription"].(string)
	conditions = strings.TrimSpace(conditions)
	if len(conditions) > 160 || strings.ContainsFunc(conditions, unicode.IsControl) {
		conditions = ""
	}
	result := nwsObservation{StationID: station, ObservedAt: observedAt.UTC().Format(time.RFC3339Nano), SourceURL: sourceURL,
		Conditions: conditions, TemperatureC: nwsQuantity(properties["temperature"], "wmoUnit:degC"),
		HumidityPercent: nwsQuantity(properties["relativeHumidity"], "wmoUnit:percent"),
		WindSpeedKMH:    nwsQuantity(properties["windSpeed"], "wmoUnit:km_h-1")}
	if value := result.HumidityPercent; value != nil && (*value < 0 || *value > 100) {
		result.HumidityPercent = nil
	}
	if value := result.WindSpeedKMH; value != nil && *value < 0 {
		result.WindSpeedKMH = nil
	}
	return result, result.Conditions != "" || result.TemperatureC != nil || result.HumidityPercent != nil || result.WindSpeedKMH != nil
}

func nwsQuantity(raw any, expectedUnit string) *float64 {
	object, _ := raw.(map[string]any)
	unit, _ := object["unitCode"].(string)
	value, _ := object["value"].(json.Number)
	number, err := value.Float64()
	if unit != expectedUnit || err != nil {
		return nil
	}
	return &number
}
