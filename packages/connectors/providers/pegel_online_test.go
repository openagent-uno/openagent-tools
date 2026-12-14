package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const pegelFixtureStation = "d2d025a2-e691-4986-b9c4-923e7f1a47c3"
const pegelFixtureResponse = `{"shortname":"W","longname":"WASSERSTAND","unit":"cm","equidistance":15,"currentMeasurement":{"timestamp":"2026-12-14T01:30:00+01:00","value":96.0,"stateMnwMhw":"normal","stateNswHsw":"unknown"},"metadata":{"unused":"fixture-only"}}`

func pegelFixtureInvocation(t *testing.T, adapter *PegelOnlineAdapter) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Invocation{
		ID: "inv-1", Principal: domain.Principal{WorkspaceID: "workspace-1"},
		Connection: domain.Connection{ID: "connection-1", WorkspaceID: "workspace-1", Capability: domain.Files, Provider: adapter.Provider(), Enabled: true},
		Credential: credential, Operation: adapter.Operations()[0],
		Arguments: json.RawMessage(`{"station_id":"` + strings.ToUpper(pegelFixtureStation) + `"}`),
	}
}

func TestPegelOnlineProjectsOnePublicMeasurementFromTheFixedSeries(t *testing.T) {
	const path = pegelOnlinePath + pegelFixtureStation + pegelOnlineSeries
	calls := 0
	adapter := &PegelOnlineAdapter{doer: doerFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodGet || request.URL.String() != pegelOnlineOrigin+path || request.Body != nil ||
			request.Header.Get("Authorization") != "" || request.Header.Get("Cookie") != "" || request.Header.Get("Accept") != "application/json" {
			t.Fatalf("unexpected PEGELONLINE request: %s %s", request.Method, request.URL)
		}
		return jsonResponse(http.StatusOK, pegelFixtureResponse, nil), nil
	})}
	inv := pegelFixtureInvocation(t, adapter)
	preview, err := adapter.Preview(inv)
	if err != nil || preview.Method != http.MethodGet || preview.Path != path || calls != 0 {
		t.Fatalf("unexpected preview: %+v, %v, calls %d", preview, err, calls)
	}
	result, err := adapter.Invoke(context.Background(), inv)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"station_id": pegelFixtureStation, "timestamp": "2026-12-14T01:30:00+01:00", "value": json.Number("96.0"), "unit": "cm"}
	if !reflect.DeepEqual(result.Data, want) || calls != 1 || result.Attempts != 1 || result.ProviderStatus != http.StatusOK {
		t.Fatalf("unexpected result or transport calls: %+v, calls %d", result, calls)
	}
}

func TestPegelOnlineRejectsForeignBindingsAndNonUUIDInputBeforeTransport(t *testing.T) {
	adapter := &PegelOnlineAdapter{doer: doerFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid invocation reached the provider")
		return nil, nil
	})}
	for _, raw := range []string{
		`{}`, `{"station_id":"KETZIN"}`, `{"station_id":"00000000-0000-0000-0000-000000000000"}`,
		`{"station_id":"` + pegelFixtureStation + `/../station"}`, `{"station_id":"` + pegelFixtureStation + `%2fW"}`,
		`{"station_id":"` + pegelFixtureStation + `","url":"http://example.org/"}`,
		`{"station_id":"` + pegelFixtureStation + `","station_id":"` + pegelFixtureStation + `"}`,
	} {
		inv := pegelFixtureInvocation(t, adapter)
		inv.Arguments = json.RawMessage(raw)
		if _, err := adapter.Preview(inv); !errors.Is(err, domain.ErrInvalidArguments) {
			t.Errorf("preview %s: %v", raw, err)
		}
		if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrInvalidArguments) {
			t.Errorf("invoke %s: %v", raw, err)
		}
	}
	for _, mutate := range []func(*domain.Invocation){
		func(inv *domain.Invocation) { inv.Credential = domain.Credential{} },
		func(inv *domain.Invocation) { inv.Operation.Risk = domain.RiskWrite },
		func(inv *domain.Invocation) { inv.Connection.WorkspaceID = "foreign-workspace" },
		func(inv *domain.Invocation) { inv.Connection.Provider = "foreign-provider" },
	} {
		inv := pegelFixtureInvocation(t, adapter)
		mutate(&inv)
		if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrDenied) {
			t.Errorf("foreign invocation was not denied: %v", err)
		}
	}
	inv := pegelFixtureInvocation(t, adapter)
	inv.Connection.Config = json.RawMessage(`{"origin":"http://example.org"}`)
	if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrInvalidArguments) {
		t.Errorf("connection-supplied origin was not rejected: %v", err)
	}
}

func TestPegelOnlineFailsClosedForUnusableResponsesWithoutRetry(t *testing.T) {
	for _, tc := range []struct {
		name, body, kind string
		status           int
	}{
		{"removed station", `{"error":"unknown station"}`, "provider_error", http.StatusNotFound},
		{"redirect", "", "provider_error", http.StatusFound},
		{"rate limit", "", "rate_limited", http.StatusTooManyRequests},
		{"oversize", strings.Repeat("0", pegelOnlineBounds+1), "response_too_large", http.StatusOK},
		{"missing unit", strings.Replace(pegelFixtureResponse, `"unit":"cm",`, "", 1), "invalid_response", http.StatusOK},
		{"wrong series", strings.Replace(pegelFixtureResponse, `"shortname":"W"`, `"shortname":"Q"`, 1), "invalid_response", http.StatusOK},
		{"no measurement", `{"shortname":"W","unit":"cm","currentMeasurement":null}`, "invalid_response", http.StatusOK},
		{"quoted number", strings.Replace(pegelFixtureResponse, "96.0", `"96.0"`, 1), "invalid_response", http.StatusOK},
		{"positive overflow", strings.Replace(pegelFixtureResponse, `"value":96.0`, `"value":1e999`, 1), "invalid_response", http.StatusOK},
		{"negative overflow", strings.Replace(pegelFixtureResponse, `"value":96.0`, `"value":-1e999`, 1), "invalid_response", http.StatusOK},
		{"duplicate value", strings.Replace(pegelFixtureResponse, `"value":96.0`, `"value":0,"value":96.0`, 1), "invalid_response", http.StatusOK},
		{"no timezone", strings.Replace(pegelFixtureResponse, "+01:00", "", 1), "invalid_response", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			adapter := &PegelOnlineAdapter{doer: doerFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return jsonResponse(tc.status, tc.body, nil), nil
			})}
			result, err := adapter.Invoke(context.Background(), pegelFixtureInvocation(t, adapter))
			var providerErr *domain.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Kind != tc.kind || providerErr.Attempts != 1 || calls != 1 || result.Data != nil {
				t.Fatalf("result %+v, error %v, calls %d", result, err, calls)
			}
		})
	}
}

func TestPegelOnlineRejectsNilResponseBodyWithoutRetry(t *testing.T) {
	calls := 0
	adapter := &PegelOnlineAdapter{doer: doerFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK}, nil
	})}
	result, err := adapter.Invoke(context.Background(), pegelFixtureInvocation(t, adapter))
	var providerErr *domain.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != "network_error" || providerErr.Attempts != 1 || calls != 1 || result.Data != nil {
		t.Fatalf("result %+v, error %v, calls %d", result, err, calls)
	}
}

func TestPegelOnlineTransportFollowsNoRedirect(t *testing.T) {
	adapter := NewPegelOnlineAdapter()
	client := adapter.doer.(*http.Client)
	if client.Transport.(*http.Transport).Proxy != nil || client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("default WSV transport must reject redirects and implicit proxies")
	}
	injected := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	if newPegelOnlineAdapter(injected).doer.(*http.Client).CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("injected HTTP client enabled redirects for PEGELONLINE")
	}
}
