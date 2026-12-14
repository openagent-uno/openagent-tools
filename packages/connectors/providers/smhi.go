package providers

import (
	"context"
	"encoding/json"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	SMHIProvider     = "smhi"
	SMHIForecastRead = "files.smhi.forecast.get_point"
	smhiOrigin       = "https://opendata-download-metfcst.smhi.se"
	smhiPointPath    = "/api/category/snow1g/version/1/geotype/point"
	smhiPreviewPath  = smhiPointPath + "/lon/{longitude}/lat/{latitude}/data.json"
	smhiParameters   = "air_temperature,wind_speed,symbol_code"
	smhiMaxBody      = 16 << 10
	smhiSummary      = "Read one forecast step for a specified public point in the SMHI forecast area."
	smhiSource       = "https://opendata.smhi.se/metfcst/snow1gv1"
	smhiLicence      = "https://creativecommons.org/licenses/by/4.0/"
)

type smhiAdapter struct{ doer HTTPDoer }

func newSMHIAdapter(doer HTTPDoer) *smhiAdapter {
	if client, ok := doer.(*http.Client); ok {
		doer = &http.Client{Transport: client.Transport, Timeout: client.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &smhiAdapter{doer: doer}
}

func (*smhiAdapter) Provider() string              { return SMHIProvider }
func (*smhiAdapter) Capability() domain.Capability { return domain.Files }
func (*smhiAdapter) CredentialFree()               {}

func (*smhiAdapter) Operations() []domain.Operation {
	return []domain.Operation{{
		Name: SMHIForecastRead, Description: smhiSummary, Provider: SMHIProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"latitude":{"type":"number","minimum":-90,"maximum":90},"longitude":{"type":"number","minimum":-180,"maximum":180}},"required":["latitude","longitude"],"additionalProperties":false}`),
		Retry:       domain.RetryPolicy{MaxAttempts: 1},
		Preview:     domain.ActionPreview{Method: http.MethodGet, Path: smhiPreviewPath, Summary: smhiSummary},
	}}
}

func smhiPoint(inv domain.Invocation) (lat, lon string, err error) {
	if inv.Operation.Name != SMHIForecastRead || inv.Operation.Provider != SMHIProvider ||
		inv.Operation.Capability != domain.Files || inv.Operation.Risk != domain.RiskRead ||
		inv.Operation.Mode != domain.OperationTyped || inv.Connection.Provider != SMHIProvider ||
		inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil || len(inv.Connection.Scopes) != 0 {
		return "", "", domain.ErrDenied
	}
	if len(inv.Connection.Config) != 0 {
		config, err := decodeUniqueMCPJSON(inv.Connection.Config, 1024)
		if fields, ok := config.(map[string]any); err != nil || !ok || len(fields) != 0 {
			return "", "", domain.ErrInvalidArguments
		}
	}
	value, err := decodeUniqueMCPJSON(inv.Arguments, 1024)
	args, _ := value.(map[string]any)
	lat = smhiCoordinate(args["latitude"], 90)
	lon = smhiCoordinate(args["longitude"], 180)
	if err != nil || len(args) != 2 || lat == "" || lon == "" {
		return "", "", domain.ErrInvalidArguments
	}
	return lat, lon, nil
}

func smhiCoordinate(value any, limit float64) string {
	number, ok := value.(json.Number)
	if !ok {
		return ""
	}
	coordinate, err := number.Float64()
	if err != nil || math.IsNaN(coordinate) || math.IsInf(coordinate, 0) || math.Abs(coordinate) > limit {
		return ""
	}
	rendered := strings.TrimRight(strings.TrimRight(strconv.FormatFloat(coordinate, 'f', 6, 64), "0"), ".")
	if rendered == "-0" {
		return "0"
	}
	return rendered
}

func (*smhiAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if _, _, err := smhiPoint(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	return domain.ActionPreview{Method: http.MethodGet, Path: smhiPreviewPath, Summary: smhiSummary}, nil
}

func (a *smhiAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if !inv.Credential.IsNone() {
		return domain.Result{}, domain.ErrDenied
	}
	lat, lon, err := smhiPoint(inv)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	query := url.Values{"timeseries": {"1"}, "parameters": {smhiParameters}}
	endpoint := smhiOrigin + smhiPointPath + "/lon/" + lon + "/lat/" + lat + "/data.json?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/json")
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
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return domain.Result{}, domain.ErrNotFound
	case http.StatusTooManyRequests:
		failure.Kind = "rate_limited"
		return domain.Result{}, failure
	default:
		failure.Kind = "provider_error"
		return domain.Result{}, failure
	}
	failure.Kind = "invalid_response"
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return domain.Result{}, failure
	}
	body, tooLarge, err := readBounded(resp.Body, smhiMaxBody)
	failure.ResponseBytes = int64(len(body))
	if err != nil || tooLarge {
		return domain.Result{}, failure
	}
	data, valid := projectSMHIForecast(body)
	if !valid {
		return domain.Result{}, failure
	}
	return domain.Result{Data: data, ProviderStatus: resp.StatusCode, Attempts: 1, ResponseBytes: int64(len(body))}, nil
}

type smhiForecast struct {
	CreatedAt    time.Time `json:"created_at"`
	ReferenceAt  time.Time `json:"reference_at"`
	ValidAt      time.Time `json:"valid_at"`
	TemperatureC *float64  `json:"temperature_c,omitempty"`
	WindSpeedMS  *float64  `json:"wind_speed_m_s,omitempty"`
	SymbolCode   *int      `json:"symbol_code,omitempty"`
	SourceURL    string    `json:"source_url"`
	Attribution  string    `json:"attribution"`
	LicenceURL   string    `json:"licence_url"`
	Changes      string    `json:"changes"`
}

func projectSMHIForecast(raw []byte) (smhiForecast, bool) {
	value, err := decodeUniqueMCPJSON(raw, smhiMaxBody)
	doc, _ := value.(map[string]any)
	series, _ := doc["timeSeries"].([]any)
	if err != nil || len(series) != 1 {
		return smhiForecast{}, false
	}
	step, _ := series[0].(map[string]any)
	data, _ := step["data"].(map[string]any)
	out := smhiForecast{
		CreatedAt: smhiTimestamp(doc["createdTime"]), ReferenceAt: smhiTimestamp(doc["referenceTime"]), ValidAt: smhiTimestamp(step["time"]),
		TemperatureC: smhiMeasurement(data["air_temperature"]),
		WindSpeedMS:  smhiMeasurement(data["wind_speed"]),
		SourceURL:    smhiSource, Attribution: "Data Source: SMHI", LicenceURL: smhiLicence,
		Changes: "Selected fields from one forecast step. Timestamps normalized to UTC.",
	}
	if out.CreatedAt.IsZero() || out.ReferenceAt.IsZero() || out.ValidAt.IsZero() ||
		out.CreatedAt.Before(out.ReferenceAt) || out.ValidAt.Before(out.ReferenceAt) {
		return smhiForecast{}, false
	}
	if out.WindSpeedMS != nil && *out.WindSpeedMS < 0 {
		out.WindSpeedMS = nil
	}
	if symbol := smhiMeasurement(data["symbol_code"]); symbol != nil && *symbol >= 1 && *symbol <= 27 && math.Trunc(*symbol) == *symbol {
		code := int(*symbol)
		out.SymbolCode = &code
	}
	return out, out.TemperatureC != nil || out.WindSpeedMS != nil || out.SymbolCode != nil
}

func smhiTimestamp(value any) time.Time {
	text, _ := value.(string)
	timestamp, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}
	}
	return timestamp.UTC()
}

func smhiMeasurement(value any) *float64 {
	number, ok := value.(json.Number)
	if !ok {
		return nil
	}
	amount, err := number.Float64()
	if err != nil || math.IsNaN(amount) || math.IsInf(amount, 0) || amount == 9999 {
		return nil
	}
	return &amount
}
