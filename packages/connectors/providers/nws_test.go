package providers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const nwsFixture = `{"type":"Feature","geometry":{"type":"Point","coordinates":[-122.31,47.45]},"properties":{"station":"https://api.weather.gov/stations/KSEA","timestamp":"2026-12-14T01:30:00+00:00","textDescription":"Light Rain","temperature":{"unitCode":"wmoUnit:degC","value":7},"relativeHumidity":{"unitCode":"wmoUnit:percent","value":93},"windSpeed":{"unitCode":"wmoUnit:km_h-1","value":5.5},"extra":"fixture-only"}}`

func nwsFixtureInvocation(t *testing.T, adapter *nwsAdapter) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Invocation{ID: "fixture-invocation", Principal: domain.Principal{WorkspaceID: "fixture-workspace"},
		Connection: domain.Connection{ID: "fixture-connection", WorkspaceID: "fixture-workspace", Capability: domain.Files, Provider: NWSProvider, Enabled: true},
		Credential: credential, Operation: adapter.Operations()[0], Arguments: json.RawMessage(`{"station_id":"KSEA"}`)}
}

func TestNWSReturnsOnlyTypedStationConditions(t *testing.T) {
	const endpoint = "https://api.weather.gov/stations/KSEA/observations/latest"
	calls := 0
	adapter := newNWSAdapter(doerFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodGet || request.URL.String() != endpoint || request.Body != nil ||
			request.Header.Get("Authorization") != "" || request.Header.Get("Cookie") != "" ||
			request.Header.Get("Accept") != "application/geo+json" || request.Header.Get("User-Agent") != nwsUserAgent {
			t.Fatalf("unexpected NWS request: %s %s", request.Method, request.URL)
		}
		return jsonResponse(http.StatusOK, nwsFixture, nil), nil
	}))
	inv := nwsFixtureInvocation(t, adapter)
	preview, err := adapter.Preview(inv)
	if err != nil || preview.Path != "/stations/KSEA/observations/latest" || calls != 0 {
		t.Fatalf("unexpected preview: %+v, %v, calls %d", preview, err, calls)
	}
	result, err := adapter.Invoke(t.Context(), inv)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result.Data)
	const expected = `{"station_id":"KSEA","observed_at":"2026-12-14T01:30:00Z","source_url":"https://api.weather.gov/stations/KSEA/observations/latest","conditions":"Light Rain","temperature_c":7,"humidity_percent":93,"wind_speed_kmh":5.5}`
	if err != nil || string(encoded) != expected || calls != 1 || result.ProviderStatus != http.StatusOK {
		t.Fatalf("unexpected NWS projection or calls: %s, %v, %d", encoded, err, calls)
	}
}

func TestNWSRejectsInvalidTargetsAndCredentialedReads(t *testing.T) {
	adapter := newNWSAdapter(doerFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid request reached the provider")
		return nil, nil
	}))
	for _, raw := range []string{
		`{}`, `{"station_id":"KSEA%2fKPDX"}`, `{"station_id":"KSEA/../KPDX"}`,
		`{"station_id":"KSEA","station_id":"KPDX"}`, `{"station_id":"KSEA","origin":"https://example.invalid"}`,
	} {
		inv := nwsFixtureInvocation(t, adapter)
		inv.Arguments = json.RawMessage(raw)
		if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrInvalidArguments) {
			t.Errorf("invalid NWS input accepted: %s, %v", raw, err)
		}
	}
	inv := nwsFixtureInvocation(t, adapter)
	inv.Credential = domain.Credential{}
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("credentialed request was not denied: %v", err)
	}
	inv = nwsFixtureInvocation(t, adapter)
	inv.Connection.WorkspaceID = "foreign-workspace"
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("foreign workspace was not denied: %v", err)
	}
}

func TestNWSResponseRequiresMatchingStationAndReportsPartialObservations(t *testing.T) {
	const stationURL = nwsOrigin + "/stations/KSEA"
	render := func(body string) (nwsObservation, bool) {
		return projectNWSObservation([]byte(body), "KSEA", stationURL, stationURL+nwsLatestPath)
	}
	if _, ok := render(strings.Replace(nwsFixture, "/stations/KSEA", "/stations/KPDX", 1)); ok {
		t.Fatal("a response from a different station was exposed")
	}
	if _, ok := render(strings.Replace(nwsFixture, "2026-12-14T01:30:00+00:00", "unknown", 1)); ok {
		t.Fatal("an invalid observation timestamp was exposed")
	}
	partial := strings.Replace(nwsFixture, `"value":7`, `"value":null`, 1)
	partial = strings.Replace(partial, `"unitCode":"wmoUnit:percent"`, `"unitCode":"wmoUnit:degC"`, 1)
	got, ok := render(partial)
	if !ok || got.TemperatureC != nil || got.HumidityPercent != nil || got.WindSpeedKMH == nil || *got.WindSpeedKMH != 5.5 {
		t.Fatalf("missing or mismatched quantities were not omitted: %+v", got)
	}
}
