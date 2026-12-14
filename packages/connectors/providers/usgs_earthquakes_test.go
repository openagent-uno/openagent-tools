package providers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const usgsFixture = `{
	"type": "FeatureCollection",
	"metadata": {"generated": 1797207360000, "status": 200, "count": 3},
	"features": [
		{"id":"older","type":"Feature","properties":{"type":"earthquake","time":1797199791000,"mag":4.5,"place":null}},
		{"id":"newer","type":"Feature","properties":{"type":"earthquake","time":1797200791000,"mag":5.2,"place":"Public location","detail":"https://example.invalid/ignored"},"geometry":{"type":"Point","coordinates":[1,2,3]}},
		{"id":"other","type":"Feature","properties":{"type":"explosion","time":1797200792000,"mag":5.0}}
	]
}`

type usgsFixtureTransport func(*http.Request) (*http.Response, error)

func (r usgsFixtureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return r(request)
}

func usgsFixtureInvocation(t *testing.T, adapter *usgsEarthquakesAdapter) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Invocation{
		Operation: adapter.Operations()[0], Arguments: json.RawMessage(`{}`), Credential: credential,
		Principal: domain.Principal{WorkspaceID: "fixture-workspace", ActorID: "fixture-owner"},
		Connection: domain.Connection{
			ID: "fixture-connection", WorkspaceID: "fixture-workspace", Provider: USGSEarthquakesProvider,
			Capability: domain.Files, Enabled: true, Config: json.RawMessage(`{}`),
		},
	}
}

func TestUSGSEarthquakesFixedAnonymousRead(t *testing.T) {
	var requests int
	client := &http.Client{Transport: usgsFixtureTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.Method != http.MethodGet || req.URL.String() != usgsEarthquakesOrigin+usgsEarthquakesPath || req.Body != nil ||
			req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			t.Fatal("provider received a request outside the anonymous feed contract")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/geo+json"}},
			Body: io.NopCloser(strings.NewReader(usgsFixture))}, nil
	})}
	adapter := newUSGSEarthquakesAdapter(client)
	inv := usgsFixtureInvocation(t, adapter)
	preview, err := adapter.Preview(inv)
	if err != nil || preview.Method != "GET" || preview.Path != usgsEarthquakesPath || requests != 0 {
		t.Fatalf("unexpected preview: %v, %v", preview, err)
	}
	result, err := adapter.Invoke(t.Context(), inv)
	if err != nil || requests != 1 || result.ResponseBytes != int64(len(usgsFixture)) || result.ProviderStatus != 200 {
		t.Fatalf("feed did not return via one bounded request: %v", err)
	}
	encoded, err := json.Marshal(result.Data)
	const expected = `{"generated_unix_ms":1797207360000,"events":[{"id":"newer","time_unix_ms":1797200791000,"magnitude":5.2,"place":"Public location"},{"id":"older","time_unix_ms":1797199791000,"magnitude":4.5}]}`
	if err != nil || string(encoded) != expected {
		t.Fatalf("unexpected public projection: %s, %v", encoded, err)
	}
	inv.Arguments = json.RawMessage(`{"url":"https://example.invalid/"}`)
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrInvalidArguments) || requests != 1 {
		t.Fatal("request arguments could select a destination")
	}
	inv.Arguments = json.RawMessage(`{}`)
	inv.Connection.Config = json.RawMessage(`{"path":"/other"}`)
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrInvalidArguments) || requests != 1 {
		t.Fatal("connection configuration could select a destination")
	}
	inv.Connection.Config = json.RawMessage(`{}`)
	inv.Credential = domain.Credential{}
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrDenied) || requests != 1 {
		t.Fatal("anonymous operation accepted an implicit credential")
	}
}

func TestUSGSEarthquakesRejectsRedirectAndOversizedOrInvalidFeed(t *testing.T) {
	for _, test := range []struct {
		name, body, mediaType, errorKind string
		status                           int
	}{
		{"redirect", "", "application/json", "provider_error", 302},
		{"oversized", strings.Repeat(" ", usgsEarthquakesMaxBody+1), "application/json", "invalid_response", 200},
		{"wrong media", usgsFixture, "text/html", "invalid_response", 200},
		{"duplicate count", strings.Replace(usgsFixture, `"count": 3`, `"count": 2, "count": 3`, 1), "application/json", "invalid_response", 200},
		{"wrong count", strings.Replace(usgsFixture, `"count": 3`, `"count": 2`, 1), "application/json", "invalid_response", 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: usgsFixtureTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: test.status, Header: http.Header{
					"Content-Type": {test.mediaType}, "Location": {"https://example.invalid/redirect"},
				}, Body: io.NopCloser(strings.NewReader(test.body))}, nil
			})}
			adapter := newUSGSEarthquakesAdapter(client)
			_, err := adapter.Invoke(t.Context(), usgsFixtureInvocation(t, adapter))
			var providerErr *domain.ProviderError
			if !errors.As(err, &providerErr) || providerErr.Kind != test.errorKind || calls != 1 || client.CheckRedirect != nil {
				t.Fatalf("transport contract was not enforced: %v, %d requests", err, calls)
			}
		})
	}
}

func TestUSGSEarthquakesBoundsProjectionAndPreservesEmptyFeed(t *testing.T) {
	count := usgsEarthquakesMaxItems + 2
	features := make([]string, 0, count)
	for i := 0; i < count; i++ {
		features = append(features, fmt.Sprintf(`{"id":"event%d","type":"Feature","properties":{"type":"earthquake","time":%d,"mag":4.5}}`,
			i, 1797200791000+i))
	}
	summary := func(news []string) []byte {
		return []byte(fmt.Sprintf(`{"type":"FeatureCollection","metadata":{"generated":1797207360000,"status":200,"count":%d},"features":[%s]}`,
			len(news), strings.Join(news, ",")))
	}
	got, ok := projectUSGSEarthquakes(summary(features))
	if !ok || len(got.Events) != usgsEarthquakesMaxItems ||
		got.Events[0].ID != fmt.Sprintf("event%d", count-1) || got.Events[len(got.Events)-1].ID != "event2" {
		t.Fatal("projection did not cap results after sorting by event time")
	}
	empty, ok := projectUSGSEarthquakes(summary(nil))
	if !ok || empty.Events == nil || len(empty.Events) != 0 {
		t.Fatal("a valid empty feed must produce an empty array")
	}
}
