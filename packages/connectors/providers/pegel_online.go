package providers

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	PegelOnlineID       = "pegel-online"
	PegelOnlineProvider = "pegel_online"
	PegelOnlineRead     = "files.pegel_online.water_level.get"
	pegelOnlineOrigin   = "https://pegelonline.wsv.de"
	pegelOnlinePath     = "/webservices/rest-api/v2/stations/"
	pegelOnlineSeries   = "/W.json?includeCurrentMeasurement=true"
	pegelOnlineBounds   = 16 << 10
	pegelOnlineSummary  = "Read the latest reported water level, unit and measurement timestamp for a public PEGELONLINE station UUID."
	pegelOnlineUUID     = "^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$"
)

var pegelOnlineStationPattern = regexp.MustCompile(pegelOnlineUUID)

type PegelOnlineAdapter struct{ doer HTTPDoer }

// NewPegelOnlineAdapter creates an explicit host-owned, anonymous WSV adapter.
// Its default transport ignores proxy configuration and follows no redirects.
func NewPegelOnlineAdapter() *PegelOnlineAdapter {
	return newPegelOnlineAdapter(secureHTTPDoer())
}

func newPegelOnlineAdapter(doer HTTPDoer) *PegelOnlineAdapter {
	if client, ok := doer.(*http.Client); ok {
		doer = &http.Client{Transport: client.Transport, Timeout: client.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &PegelOnlineAdapter{doer: doer}
}

func (*PegelOnlineAdapter) Provider() string              { return PegelOnlineProvider }
func (*PegelOnlineAdapter) Capability() domain.Capability { return domain.Files }
func (*PegelOnlineAdapter) CredentialFree()               {}

func (*PegelOnlineAdapter) Operations() []domain.Operation {
	return []domain.Operation{{
		Name: PegelOnlineRead, Description: pegelOnlineSummary, Provider: PegelOnlineProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"station_id":{"type":"string","pattern":"` + pegelOnlineUUID + `"}},"required":["station_id"],"additionalProperties":false}`),
		Retry:       domain.RetryPolicy{MaxAttempts: 1},
		Preview:     domain.ActionPreview{Method: http.MethodGet, Path: pegelOnlinePath + "{station_id}" + pegelOnlineSeries, Summary: pegelOnlineSummary},
	}}
}

func pegelOnlineStation(inv domain.Invocation) (string, error) {
	if inv.Operation.Name != PegelOnlineRead || inv.Operation.Provider != PegelOnlineProvider ||
		inv.Operation.Capability != domain.Files || inv.Operation.Mode != domain.OperationTyped ||
		inv.Operation.Risk != domain.RiskRead || inv.Connection.Provider != PegelOnlineProvider ||
		inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil || inv.ID == "" || len(inv.ID) > 256 {
		return "", domain.ErrDenied
	}
	config, err := decodeArguments(inv.Connection.Config, 1024)
	if err != nil || len(config) != 0 {
		return "", domain.ErrInvalidArguments
	}
	args, err := decodeArguments(inv.Arguments, 1024)
	var station string
	if err != nil || len(args) != 1 || json.Unmarshal(args["station_id"], &station) != nil ||
		!pegelOnlineStationPattern.MatchString(station) || station == "00000000-0000-0000-0000-000000000000" {
		return "", domain.ErrInvalidArguments
	}
	return strings.ToLower(station), nil
}

func (*PegelOnlineAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	station, err := pegelOnlineStation(inv)
	if err != nil {
		return domain.ActionPreview{}, err
	}
	return domain.ActionPreview{Method: http.MethodGet, Path: pegelOnlinePath + station + pegelOnlineSeries, Summary: pegelOnlineSummary}, nil
}

func (a *PegelOnlineAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if !inv.Credential.IsNone() {
		return domain.Result{}, domain.ErrDenied
	}
	station, err := pegelOnlineStation(inv)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, pegelOnlineOrigin+pegelOnlinePath+station+pegelOnlineSeries, nil)
	if err != nil {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "OpenAgent-Connector/1.0")
	response, err := a.doer.Do(request)
	if err != nil || response == nil || response.Body == nil {
		if ctx.Err() != nil {
			return domain.Result{}, ctx.Err()
		}
		return domain.Result{}, &domain.ProviderError{Kind: "network_error", Attempts: 1}
	}
	defer response.Body.Close()
	fail := func(kind string, size int) (domain.Result, error) {
		return domain.Result{}, &domain.ProviderError{Kind: kind, StatusCode: response.StatusCode, Attempts: 1, ResponseBytes: int64(size)}
	}
	if response.StatusCode == http.StatusTooManyRequests {
		return fail("rate_limited", 0)
	}
	if response.StatusCode != http.StatusOK {
		return fail("provider_error", 0)
	}
	body, tooLarge, err := readBounded(response.Body, pegelOnlineBounds)
	if err != nil {
		if ctx.Err() != nil {
			return domain.Result{}, ctx.Err()
		}
		return fail("response_error", len(body))
	}
	if tooLarge {
		return fail("response_too_large", len(body))
	}
	decoded, err := decodeUniqueMCPJSON(body, pegelOnlineBounds)
	series, _ := decoded.(map[string]any)
	measurement, _ := series["currentMeasurement"].(map[string]any)
	unit, _ := series["unit"].(string)
	value, _ := measurement["value"].(json.Number)
	timestamp, _ := measurement["timestamp"].(string)
	number, valueErr := value.Float64()
	_, timestampErr := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil || series["shortname"] != "W" || (unit != "cm" && unit != "m" && unit != "mm") ||
		valueErr != nil || math.IsInf(number, 0) || math.IsNaN(number) || timestampErr != nil {
		return fail("invalid_response", len(body))
	}
	return domain.Result{
		Data:           map[string]any{"station_id": station, "value": value, "unit": unit, "timestamp": timestamp},
		ProviderStatus: response.StatusCode, Attempts: 1, ResponseBytes: int64(len(body)),
	}, nil
}
