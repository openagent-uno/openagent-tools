package providers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const smhiForecastFixture = `{
  "createdTime":"2026-12-14T03:18:37Z",
  "referenceTime":"2026-12-14T03:00:00Z",
  "geometry":{"type":"Point","coordinates":[16.158,58.5812]},
  "timeSeries":[{"time":"2026-12-14T04:00:00Z","data":{"air_temperature":-2.3,"wind_speed":2.6,
    "symbol_code":6,"humidity_not_requested":50}}],
  "unprojected":"fixture"
}`

func smhiInvocation(t *testing.T, adapter *smhiAdapter) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Invocation{ID: "fixture-forecast", Principal: domain.Principal{WorkspaceID: "fixture-workspace"},
		Connection: domain.Connection{ID: "fixture-connection", WorkspaceID: "fixture-workspace",
			Provider: SMHIProvider, Capability: domain.Files, Enabled: true, Config: json.RawMessage(`{}`)},
		Credential: credential, Operation: adapter.Operations()[0],
		Arguments: json.RawMessage(`{"latitude":58.5812,"longitude":16.158}`)}
}

func TestSMHIReadsOnePublicPointWithoutCredentials(t *testing.T) {
	calls := 0
	adapter := newSMHIAdapter(doerFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		params := req.URL.Query()
		if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "opendata-download-metfcst.smhi.se" ||
			req.URL.Path != smhiPointPath+"/lon/16.158/lat/58.5812/data.json" ||
			req.Body != nil || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" ||
			req.Header.Get("Cache-Control") != "" || len(params) != 2 || params.Get("timeseries") != "1" ||
			params.Get("parameters") != "air_temperature,wind_speed,symbol_code" {
			t.Fatalf("unexpected forecast request: %s %s", req.Method, req.URL)
		}
		return jsonResponse(http.StatusOK, smhiForecastFixture, nil), nil
	}))
	inv := smhiInvocation(t, adapter)
	if preview, err := adapter.Preview(inv); err != nil || calls != 0 || preview.Path != smhiPreviewPath {
		t.Fatalf("invalid forecast preview: %v, %v", preview, err)
	}
	reply, err := adapter.Invoke(t.Context(), inv)
	if err != nil || calls != 1 || reply.Attempts != 1 {
		t.Fatalf("expected exactly one forecast request: %v", err)
	}
	got, ok := reply.Data.(smhiForecast)
	if !ok || got.TemperatureC == nil || *got.TemperatureC != -2.3 || got.WindSpeedMS == nil || *got.WindSpeedMS != 2.6 ||
		got.SymbolCode == nil || *got.SymbolCode != 6 || got.ValidAt.Format("2006-01-02T15:04:05Z") != "2026-12-14T04:00:00Z" ||
		got.SourceURL != smhiSource || got.Attribution != "Data Source: SMHI" || got.LicenceURL != smhiLicence || got.Changes == "" {
		t.Fatalf("incorrect typed forecast: %+v", got)
	}
	data, _ := json.Marshal(got)
	for _, raw := range []string{"geometry", "16.158", "humidity", "unprojected"} {
		if strings.Contains(string(data), raw) {
			t.Fatalf("response exposed unselected data: %s", raw)
		}
	}
}

func TestSMHIRejectsInvalidInputBeforeAnyRequest(t *testing.T) {
	adapter := newSMHIAdapter(doerFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid invocation reached the provider")
		return nil, nil
	}))
	for _, input := range []string{
		`{"latitude":91,"longitude":16}`, `{"latitude":58,"longitude":-181}`,
		`{"latitude":null,"longitude":16}`, `{"latitude":"58/path","longitude":16}`,
		`{"latitude":58,"longitude":16e999}`,
		`{"latitude":58,"latitude":59,"longitude":16}`, `{"latitude":58,"longitude":16,"parameters":"other"}`,
		`{"latitude":58,"longitude":16}{}`,
	} {
		inv := smhiInvocation(t, adapter)
		inv.Arguments = json.RawMessage(input)
		if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrInvalidArguments) {
			t.Fatalf("invalid forecast arguments accepted: %v", err)
		}
	}
	inv := smhiInvocation(t, adapter)
	inv.Connection.Config = json.RawMessage(`{"url":"https://example.com"}`)
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrInvalidArguments) {
		t.Fatalf("unexpected config accepted: %v", err)
	}
	inv = smhiInvocation(t, adapter)
	inv.Credential = domain.Credential{}
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("implicit credential accepted: %v", err)
	}
}

func TestSMHIRejectsMalformedOrEmptyForecastAndOmitsMissingValues(t *testing.T) {
	for _, payload := range []string{
		`{"timeSeries":[]}`,
		strings.Replace(smhiForecastFixture, `"time":`, `"time":"duplicate","time":`, 1),
		strings.Replace(smhiForecastFixture, "2026-12-14T04:00:00Z", "invalid", 1),
		strings.Replace(smhiForecastFixture, "2026-12-14T04:00:00Z", "2026-12-14T02:00:00Z", 1),
		strings.Replace(smhiForecastFixture, "2.6", "1e999", 1),
		strings.NewReplacer("-2.3", "9999", "2.6", "-1", "symbol_code\":6", "symbol_code\":30").Replace(smhiForecastFixture),
	} {
		if _, valid := projectSMHIForecast([]byte(payload)); valid {
			t.Fatal("malformed or empty forecast was accepted")
		}
	}
	partial := strings.NewReplacer("-2.3", "9999", "2.6", "-1", "symbol_code\":6", "symbol_code\":7").Replace(smhiForecastFixture)
	if got, valid := projectSMHIForecast([]byte(partial)); !valid || got.TemperatureC != nil ||
		got.WindSpeedMS != nil || got.SymbolCode == nil || *got.SymbolCode != 7 {
		t.Fatalf("missing values were not omitted: %+v", got)
	}
}

func TestSMHIResponseBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		response   *http.Response
	}{
		{"body exceeds limit", "invalid_response", jsonResponse(http.StatusOK, strings.Repeat(" ", smhiMaxBody+1), nil)},
		{"missing body", "network_error", &http.Response{StatusCode: http.StatusOK}},
		{"not JSON", "invalid_response", jsonResponse(http.StatusOK, smhiForecastFixture, map[string]string{"Content-Type": "text/html"})},
		{"redirect", "provider_error", jsonResponse(http.StatusFound, "", map[string]string{"Location": "https://example.com"})},
		{"rate limit", "rate_limited", jsonResponse(http.StatusTooManyRequests, "", nil)},
		{"outside coverage", "", jsonResponse(http.StatusNotFound, "", nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			adapter := newSMHIAdapter(doerFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return tc.response, nil
			}))
			_, err := adapter.Invoke(t.Context(), smhiInvocation(t, adapter))
			if calls != 1 {
				t.Fatal("forecast response triggered a retry")
			}
			var failure *domain.ProviderError
			if tc.kind == "" {
				if !errors.Is(err, domain.ErrNotFound) {
					t.Fatalf("outside coverage not classified as not found: %v", err)
				}
			} else if !errors.As(err, &failure) || failure.Kind != tc.kind {
				t.Fatalf("unexpected failure kind: %v", err)
			}
		})
	}
}

func TestSMHIClientDoesNotFollowRedirects(t *testing.T) {
	calls := 0
	transport := usgsFixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "opendata-download-metfcst.smhi.se" {
			t.Fatal("forecast redirect left the provider origin")
		}
		return jsonResponse(http.StatusFound, "", map[string]string{"Location": "https://example.com"}), nil
	})
	adapter := newSMHIAdapter(&http.Client{Transport: transport})
	_, err := adapter.Invoke(t.Context(), smhiInvocation(t, adapter))
	var failure *domain.ProviderError
	if calls != 1 || !errors.As(err, &failure) || failure.StatusCode != http.StatusFound {
		t.Fatalf("expected one response and no redirect, got %d, %v", calls, err)
	}
}
