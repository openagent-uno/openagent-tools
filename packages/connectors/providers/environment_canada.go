package providers

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	EnvironmentCanadaProvider         = "environment-canada"
	EnvironmentCanadaObservationRead  = "files.environment_canada.observations.get_latest"
	environmentCanadaOrigin           = "https://api.weather.gc.ca"
	environmentCanadaItemsPath        = "/collections/citypageweather-realtime/items"
	environmentCanadaCityID           = "^[a-z]{2,4}-[0-9]{1,6}$"
	environmentCanadaMaxBody          = 48 << 10
	environmentCanadaSummary          = "Read the latest reported conditions for one public Canadian GeoMet City Page ID."
	environmentCanadaLicence          = "https://eccc-msc.github.io/open-data/licence/readme_en/"
	environmentCanadaObservationProps = "identifier,name.en,currentConditions.timestamp.en,currentConditions.condition.en," +
		"currentConditions.station.code.en,currentConditions.station.value.en," +
		"currentConditions.temperature.value.en,currentConditions.temperature.units.en," +
		"currentConditions.relativeHumidity.value.en,currentConditions.relativeHumidity.units.en," +
		"currentConditions.wind.speed.value.en,currentConditions.wind.speed.units.en"
)

var environmentCanadaCityPattern = regexp.MustCompile(environmentCanadaCityID)

type environmentCanadaAdapter struct{ doer HTTPDoer }

func newEnvironmentCanadaAdapter(doer HTTPDoer) *environmentCanadaAdapter {
	if client, ok := doer.(*http.Client); ok {
		doer = &http.Client{Transport: client.Transport, Timeout: client.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &environmentCanadaAdapter{doer: doer}
}

func (*environmentCanadaAdapter) Provider() string              { return EnvironmentCanadaProvider }
func (*environmentCanadaAdapter) Capability() domain.Capability { return domain.Files }
func (*environmentCanadaAdapter) CredentialFree()               {}

func (*environmentCanadaAdapter) Operations() []domain.Operation {
	return []domain.Operation{{
		Name: EnvironmentCanadaObservationRead, Description: environmentCanadaSummary, Provider: EnvironmentCanadaProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"city_id":{"type":"string","pattern":"` + environmentCanadaCityID + `"}},"required":["city_id"],"additionalProperties":false}`),
		Retry:       domain.RetryPolicy{MaxAttempts: 1},
		Preview:     domain.ActionPreview{Method: http.MethodGet, Path: environmentCanadaItemsPath, Summary: environmentCanadaSummary},
	}}
}

func environmentCanadaCity(inv domain.Invocation) (string, error) {
	if inv.Operation.Name != EnvironmentCanadaObservationRead || inv.Operation.Provider != EnvironmentCanadaProvider ||
		inv.Operation.Capability != domain.Files || inv.Operation.Risk != domain.RiskRead ||
		inv.Operation.Mode != domain.OperationTyped || inv.Connection.Provider != EnvironmentCanadaProvider ||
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
	city, _ := args["city_id"].(string)
	if err != nil || len(args) != 1 || !environmentCanadaCityPattern.MatchString(city) {
		return "", domain.ErrInvalidArguments
	}
	return city, nil
}

func (*environmentCanadaAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if _, err := environmentCanadaCity(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	return domain.ActionPreview{Method: http.MethodGet, Path: environmentCanadaItemsPath, Summary: environmentCanadaSummary}, nil
}

func (a *environmentCanadaAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if !inv.Credential.IsNone() {
		return domain.Result{}, domain.ErrDenied
	}
	city, err := environmentCanadaCity(inv)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	query := url.Values{
		"identifier": {city}, "limit": {"1"}, "f": {"json"}, "properties": {environmentCanadaObservationProps},
	}
	source := environmentCanadaOrigin + environmentCanadaItemsPath + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/geo+json")
	req.Header.Set("User-Agent", "OpenAgent-Connector/1.0 (https://github.com/openagent-uno/openagent-tools)")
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
	failure.Kind = "invalid_response"
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (media != "application/geo+json" && media != "application/json") {
		return domain.Result{}, failure
	}
	body, tooLarge, err := readBounded(resp.Body, environmentCanadaMaxBody)
	failure.ResponseBytes = int64(len(body))
	if err != nil || tooLarge {
		return domain.Result{}, failure
	}
	data, found, valid := projectEnvironmentCanadaObservation(body, city)
	if !valid {
		return domain.Result{}, failure
	}
	if !found {
		return domain.Result{}, domain.ErrNotFound
	}
	data.SourceURL = environmentCanadaOrigin + environmentCanadaItemsPath + "/" + city
	data.Attribution = "Data Source: Environment and Climate Change Canada"
	data.LicenceURL = environmentCanadaLicence
	return domain.Result{Data: data, ProviderStatus: resp.StatusCode, Attempts: 1, ResponseBytes: int64(len(body))}, nil
}

type environmentCanadaObservation struct {
	CityID          string    `json:"city_id"`
	City            string    `json:"city"`
	ObservedAt      time.Time `json:"observed_at"`
	Station         string    `json:"station,omitempty"`
	StationCode     string    `json:"station_code,omitempty"`
	Conditions      string    `json:"conditions,omitempty"`
	TemperatureC    *float64  `json:"temperature_c,omitempty"`
	HumidityPercent *float64  `json:"humidity_percent,omitempty"`
	WindSpeedKMH    *float64  `json:"wind_speed_kmh,omitempty"`
	SourceURL       string    `json:"source_url"`
	Attribution     string    `json:"attribution"`
	LicenceURL      string    `json:"licence_url"`
}

func projectEnvironmentCanadaObservation(raw []byte, city string) (environmentCanadaObservation, bool, bool) {
	value, err := decodeUniqueMCPJSON(raw, environmentCanadaMaxBody)
	doc, _ := value.(map[string]any)
	kind, _ := doc["type"].(string)
	features, isArray := doc["features"].([]any)
	matched, _ := doc["numberMatched"].(json.Number)
	returned, _ := doc["numberReturned"].(json.Number)
	if err != nil || kind != "FeatureCollection" || !isArray {
		return environmentCanadaObservation{}, false, false
	}
	if len(features) == 0 && matched == "0" && returned == "0" {
		return environmentCanadaObservation{}, false, true
	}
	if len(features) != 1 || matched != "1" || returned != "1" {
		return environmentCanadaObservation{}, false, false
	}
	feature, _ := features[0].(map[string]any)
	props, _ := feature["properties"].(map[string]any)
	kind, _ = feature["type"].(string)
	featureID, _ := feature["id"].(string)
	identifier, _ := props["identifier"].(string)
	current, _ := props["currentConditions"].(map[string]any)
	station, _ := current["station"].(map[string]any)
	wind, _ := current["wind"].(map[string]any)
	observedAt, err := time.Parse(time.RFC3339, environmentCanadaEnglish(current["timestamp"], 64))
	name := environmentCanadaEnglish(props["name"], 160)
	if kind != "Feature" || featureID != city || identifier != city || err != nil || observedAt.IsZero() || name == "" {
		return environmentCanadaObservation{}, false, false
	}
	data := environmentCanadaObservation{
		CityID: city, City: name, ObservedAt: observedAt.UTC(),
		Station: environmentCanadaEnglish(station["value"], 160), StationCode: environmentCanadaEnglish(station["code"], 24),
		Conditions:      environmentCanadaEnglish(current["condition"], 160),
		TemperatureC:    environmentCanadaMetric(current["temperature"], "C"),
		HumidityPercent: environmentCanadaMetric(current["relativeHumidity"], "%"),
		WindSpeedKMH:    environmentCanadaMetric(wind["speed"], "km/h"),
	}
	if v := data.HumidityPercent; v != nil && (*v < 0 || *v > 100) {
		data.HumidityPercent = nil
	}
	if v := data.WindSpeedKMH; v != nil && *v < 0 {
		data.WindSpeedKMH = nil
	}
	hasConditions := data.Conditions != "" || data.TemperatureC != nil || data.HumidityPercent != nil || data.WindSpeedKMH != nil
	return data, true, hasConditions
}

func environmentCanadaEnglish(value any, maximum int) string {
	values, _ := value.(map[string]any)
	text, _ := values["en"].(string)
	text = strings.TrimSpace(text)
	if len(text) > maximum || strings.ContainsFunc(text, unicode.IsControl) {
		return ""
	}
	return text
}

func environmentCanadaMetric(value any, unit string) *float64 {
	object, _ := value.(map[string]any)
	locale, _ := object["value"].(map[string]any)
	n, _ := locale["en"].(json.Number)
	number, err := n.Float64()
	if err != nil || environmentCanadaEnglish(object["units"], 8) != unit {
		return nil
	}
	return &number
}
