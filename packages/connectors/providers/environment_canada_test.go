package providers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const environmentCanadaFixture = `{
  "type":"FeatureCollection","numberMatched":1,"numberReturned":1,"features":[{
    "type":"Feature","id":"on-128","geometry":{"type":"Point","coordinates":[-79.39,43.63]},
    "properties":{"identifier":"on-128","name":{"en":"Toronto Island"},"currentConditions":{
      "timestamp":{"en":"2026-12-14T02:36:00Z"},"station":{"code":{"en":"ytz"},"value":{"en":"Toronto City Centre Airport"}},
      "condition":{"en":"Light Rain"},"temperature":{"units":{"en":"C"},"value":{"en":7.2}},
      "relativeHumidity":{"units":{"en":"%"},"value":{"en":96}},"wind":{"speed":{"units":{"en":"km/h"},"value":{"en":9}}}
    },"warnings":[{"message":"fixture must not be projected"}]}
  }]
}`

func environmentCanadaFixtureInvocation(t *testing.T, a *environmentCanadaAdapter) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Invocation{ID: "fixture-observation", Principal: domain.Principal{WorkspaceID: "fixture-workspace"},
		Connection: domain.Connection{ID: "fixture-connection", WorkspaceID: "fixture-workspace", Capability: domain.Files,
			Provider: EnvironmentCanadaProvider, Enabled: true},
		Credential: credential, Operation: a.Operations()[0], Arguments: json.RawMessage(`{"city_id":"on-128"}`)}
}

func TestEnvironmentCanadaReadsOnlySelectedCityObservation(t *testing.T) {
	calls := 0
	adapter := newEnvironmentCanadaAdapter(doerFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		query := req.URL.Query()
		if req.Method != http.MethodGet || req.URL.Host != "api.weather.gc.ca" || req.URL.Scheme != "https" ||
			req.URL.Path != environmentCanadaItemsPath || req.Body != nil || req.Header.Get("Authorization") != "" ||
			req.Header.Get("Cookie") != "" || req.Header.Get("Cache-Control") != "" || req.Header.Get("User-Agent") == "" ||
			len(query) != 4 || query.Get("identifier") != "on-128" || query.Get("limit") != "1" ||
			query.Get("f") != "json" || query.Get("properties") != environmentCanadaObservationProps {
			t.Fatalf("unexpected ECCC request: %s %s", req.Method, req.URL)
		}
		return jsonResponse(http.StatusOK, environmentCanadaFixture, nil), nil
	}))
	inv := environmentCanadaFixtureInvocation(t, adapter)
	if preview, err := adapter.Preview(inv); err != nil || preview.Path != environmentCanadaItemsPath || calls != 0 {
		t.Fatalf("invalid preview %v, %v", preview, err)
	}
	result, err := adapter.Invoke(t.Context(), inv)
	if err != nil || calls != 1 || result.ProviderStatus != http.StatusOK || result.Attempts != 1 {
		t.Fatalf("observation did not run once: %+v, %v", result, err)
	}
	got, ok := result.Data.(environmentCanadaObservation)
	if !ok || got.CityID != "on-128" || got.City != "Toronto Island" || got.StationCode != "ytz" ||
		got.ObservedAt.Format("2006-01-02T15:04:05Z") != "2026-12-14T02:36:00Z" ||
		got.LicenceURL != environmentCanadaLicence || got.Attribution != "Data Source: Environment and Climate Change Canada" ||
		got.SourceURL != "https://api.weather.gc.ca/collections/citypageweather-realtime/items/on-128" ||
		got.TemperatureC == nil || *got.TemperatureC != 7.2 || got.HumidityPercent == nil || *got.HumidityPercent != 96 ||
		got.WindSpeedKMH == nil || *got.WindSpeedKMH != 9 {
		t.Fatalf("unexpected observation data: %+v", got)
	}
	serialized, _ := json.Marshal(got)
	if strings.Contains(string(serialized), "warnings") || strings.Contains(string(serialized), "geometry") {
		t.Fatal("the report leaked data beyond the selected conditions")
	}
}

func TestEnvironmentCanadaRejectsUnboundOrAmbiguousRequests(t *testing.T) {
	adapter := newEnvironmentCanadaAdapter(doerFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid request reached the provider")
		return nil, nil
	}))
	for _, args := range []string{
		`{"city_id":"on-128&limit=10"}`, `{"city_id":"../on-128"}`, `{"city_id":"on-128","city_id":"on-143"}`,
		`{"city_id":"on-128","latitude":43.63}`,
	} {
		inv := environmentCanadaFixtureInvocation(t, adapter)
		inv.Arguments = json.RawMessage(args)
		if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrInvalidArguments) {
			t.Fatalf("invalid city input allowed: %v", err)
		}
	}
	inv := environmentCanadaFixtureInvocation(t, adapter)
	inv.Credential = domain.Credential{}
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("non-empty credential type allowed: %v", err)
	}
	for _, body := range []string{
		strings.Replace(environmentCanadaFixture, `"identifier":"on-128"`, `"identifier":"on-143"`, 1),
		strings.Replace(environmentCanadaFixture, `"id":"on-128"`, `"id":"on-128","id":"on-128"`, 1),
		strings.Replace(environmentCanadaFixture, `"numberMatched":1`, `"numberMatched":2`, 1),
		strings.Replace(environmentCanadaFixture, "2026-12-14T02:36:00Z", "unknown", 1),
	} {
		if _, _, valid := projectEnvironmentCanadaObservation([]byte(body), "on-128"); valid {
			t.Fatal("ambiguous, mismatched or untimed data was accepted")
		}
	}
	mismatch := strings.Replace(environmentCanadaFixture, `"en":"C"`, `"en":"F"`, 1)
	if report, found, valid := projectEnvironmentCanadaObservation([]byte(mismatch), "on-128"); !valid || !found ||
		report.TemperatureC != nil || report.WindSpeedKMH == nil {
		t.Fatal("a partial observation did not omit mismatched units")
	}
	empty := []byte(`{"type":"FeatureCollection","numberMatched":0,"numberReturned":0,"features":[]}`)
	if _, found, valid := projectEnvironmentCanadaObservation(empty, "on-128"); !valid || found {
		t.Fatal("an unknown city was not distinguished from invalid provider data")
	}
}
