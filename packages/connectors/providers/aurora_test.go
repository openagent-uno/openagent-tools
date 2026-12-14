package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const auroraWesternCell = `{"latitude":64.5,"longitude":-18.5}`

func auroraGridFixture() string {
	var output strings.Builder
	output.WriteString(`{"Observation Time":"2026-12-14T04:32:00Z","Forecast Time":"2026-12-14T05:38:00Z","Data Format":"[Longitude, Latitude, Aurora]","type":"FeatureCollection","coordinates":[`)
	for lon := 0; lon < 360; lon++ {
		for lat := -90; lat <= 90; lat++ {
			if lon != 0 || lat != -90 {
				output.WriteByte(',')
			}
			fmt.Fprintf(&output, "[%d,%d,%d]", lon, lat, (lon+lat+90)%101)
		}
	}
	output.WriteString(`]}`)
	return output.String()
}

func auroraInvocation(t *testing.T, adapter *auroraAdapter, args string) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Invocation{ID: "aurora-fixture", Principal: domain.Principal{WorkspaceID: "fixture-workspace"},
		Connection: domain.Connection{ID: "fixture-connection", WorkspaceID: "fixture-workspace", Capability: domain.Files,
			Provider: AuroraProvider, Enabled: true},
		Credential: credential, Operation: adapter.Operations()[0], Arguments: json.RawMessage(args)}
}

func TestAuroraProjectsDifferentCellsFromOneAnonymousFetch(t *testing.T) {
	body := auroraGridFixture()
	calls := 0
	adapter := newAuroraAdapter(doerFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodGet || req.URL.String() != auroraOrigin+auroraPath || req.Body != nil ||
			req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Header.Get("Accept") != "application/json" {
			t.Fatalf("unexpected provider request: %s %s", req.Method, req.URL)
		}
		return jsonResponse(http.StatusOK, body, map[string]string{"Cache-Control": "public, max-age=60", "Age": "25"}), nil
	}))
	west := auroraInvocation(t, adapter, auroraWesternCell)
	preview, err := adapter.Preview(west)
	if err != nil || preview.Path != auroraPath || calls != 0 {
		t.Fatalf("unexpected provider preview: %+v, %v", preview, err)
	}
	result, err := adapter.Invoke(t.Context(), west)
	if err != nil || result.Attempts != 1 || result.ResponseBytes != int64(len(body)) || result.ProviderStatus != http.StatusOK {
		t.Fatalf("western lookup failed: %+v, %v", result, err)
	}
	forecast, ok := result.Data.(auroraForecast)
	if !ok || forecast.Longitude != 342 || forecast.Latitude != 65 || forecast.ModelValue != (342+65+90)%101 ||
		forecast.Observation.Format(time.RFC3339) != "2026-12-14T04:32:00Z" ||
		forecast.Forecast.Format(time.RFC3339) != "2026-12-14T05:38:00Z" || forecast.FetchedAt.IsZero() ||
		forecast.SourceURL != auroraSource || !strings.Contains(forecast.Attribution, "NOAA") || forecast.Projection == "" {
		t.Fatalf("unexpected provider projection: %+v", forecast)
	}
	east := auroraInvocation(t, adapter, `{"latitude":71,"longitude":25}`)
	cached, err := adapter.Invoke(t.Context(), east)
	if err != nil || calls != 1 || cached.Attempts != 0 || cached.ResponseBytes != 0 {
		t.Fatalf("other cell made another request: %+v, %v, calls %d", cached, err, calls)
	}
	other := cached.Data.(auroraForecast)
	if other.Latitude != 71 || other.Longitude != 25 || other.ModelValue != (25+71+90)%101 || !other.FetchedAt.Equal(forecast.FetchedAt) {
		t.Fatalf("unexpected other cell: %+v", other)
	}
	for _, args := range []string{`{"latitude":90.1,"longitude":0}`, `{"latitude":0,"longitude":-180.1}`, `{"latitude":0,"latitude":1,"longitude":0}`,
		`{"latitude":0,"longitude":0,"url":"https://example.org/"}`, `{"latitude":0}`, `{"latitude":0,"longitude":"0"}`} {
		tampered := auroraInvocation(t, adapter, args)
		if _, err := adapter.Invoke(t.Context(), tampered); !errors.Is(err, domain.ErrInvalidArguments) || calls != 1 {
			t.Fatalf("malformed read reached provider: %s, %v", args, err)
		}
	}
	west.Connection.Scopes = []string{"unrelated"}
	if _, err := adapter.Invoke(t.Context(), west); !errors.Is(err, domain.ErrDenied) || calls != 1 {
		t.Fatalf("scoped connection reached provider: %v", err)
	}
}

func TestAuroraSingleFetchRespectsExpiryAndCanceledWaiter(t *testing.T) {
	body := auroraGridFixture()
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		adapter := newAuroraAdapter(doerFunc(func(req *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-release
			}
			return jsonResponse(http.StatusOK, body, map[string]string{
				"Cache-Control": "max-age=60", "Age": "30", "Date": time.Now().Add(-35 * time.Second).UTC().Format(http.TimeFormat),
			}), nil
		}))
		first := auroraInvocation(t, adapter, auroraWesternCell)
		second := auroraInvocation(t, adapter, `{"latitude":-10,"longitude":40}`)
		type outcome struct {
			result domain.Result
			err    error
		}
		invoke := func(ctx context.Context, inv domain.Invocation) <-chan outcome {
			done := make(chan outcome, 1)
			go func() {
				result, err := adapter.Invoke(ctx, inv)
				done <- outcome{result: result, err: err}
			}()
			return done
		}
		original := invoke(t.Context(), first)
		<-started
		coalesced := invoke(t.Context(), second)
		ctx, cancel := context.WithCancel(t.Context())
		canceled := invoke(ctx, first)
		synctest.Wait()
		cancel()
		if current := <-canceled; !errors.Is(current.err, context.Canceled) || calls.Load() != 1 {
			t.Fatalf("canceled waiter escaped one-fetch path: %v (%d requests)", current.err, calls.Load())
		}
		close(release)
		if current := <-original; current.err != nil || current.result.Attempts != 1 {
			t.Fatalf("original fetch failed: %+v", current)
		}
		if current := <-coalesced; current.err != nil || current.result.Attempts != 0 || calls.Load() != 1 {
			t.Fatalf("coalescing failed: %+v", current)
		}
		time.Sleep(24 * time.Second)
		if result, err := adapter.Invoke(t.Context(), first); err != nil || result.Attempts != 0 || calls.Load() != 1 {
			t.Fatalf("fresh grid was fetched again: %v", err)
		}
		time.Sleep(time.Second)
		if result, err := adapter.Invoke(t.Context(), first); err != nil || result.Attempts != 1 || calls.Load() != 2 {
			t.Fatalf("expired grid was reused: %v", err)
		}
	})
}

func TestAuroraRejectsMalformedAndOversizedGrids(t *testing.T) {
	body := auroraGridFixture()
	for name, invalid := range map[string]string{
		"duplicate-root": strings.Replace(body, `"coordinates":`, `"type":"duplicate","coordinates":`, 1),
		"duplicate-cell": strings.Replace(body, "[0,-89,1]", "[0,-90,0]", 1),
		"missing-cell":   strings.Replace(body, ",[0,-89,1]", "", 1),
		"null-value":     strings.Replace(body, "[0,-89,1]", "[0,-89,null]", 1),
		"string-value":   strings.Replace(body, "[0,-89,1]", `[0,-89,"1"]`, 1),
		"too-high-value": strings.Replace(body, "[0,-89,1]", "[0,-89,101]", 1),
		"too-many":       strings.Replace(body, "[0,-89,1]", "[0,-89,1,2]", 1),
		"trailing-json":  body + "{}",
		"reversed-times": strings.Replace(body, "05:38:00Z", "03:38:00Z", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := parseAuroraGrid([]byte(invalid)); ok {
				t.Fatal("accepted malformed grid")
			}
		})
	}
	adapter := newAuroraAdapter(doerFunc(func(*http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, strings.Repeat(" ", auroraMaxBody+1), nil), nil
	}))
	_, err := adapter.Invoke(t.Context(), auroraInvocation(t, adapter, auroraWesternCell))
	var providerErr *domain.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != "invalid_response" || providerErr.ResponseBytes != auroraMaxBody+1 {
		t.Fatalf("oversize response was not rejected within the cap: %v, %+v", err, providerErr)
	}
}

func TestAuroraCacheDirectives(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, test := range []struct {
		control string
		age     string
		want    time.Duration
	}{
		{"public, max-age=600", "26", 34 * time.Second},
		{"max-age=50", "26", 24 * time.Second},
		{"max-age=15", "26", 0},
		{"max-age=15, max-age=60", "", 0},
		{"max-age=60, no-store", "", 0},
		{"max-age=60, no-cache", "", 0},
		{"max-age=60, private", "", 0},
		{"max-age=60", "invalid", 0},
		{"public", "", 0},
	} {
		headers := http.Header{"Cache-Control": {test.control}, "Date": {now.Format(http.TimeFormat)}, "Age": {test.age}}
		if got := auroraTTL(headers, now); got != test.want {
			t.Errorf("cache %q age %q: got %s, want %s", test.control, test.age, got, test.want)
		}
	}
}

func TestAuroraNoStoreDoesNotSatisfyAnotherRead(t *testing.T) {
	body := auroraGridFixture()
	var calls atomic.Int32
	adapter := newAuroraAdapter(doerFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return jsonResponse(http.StatusOK, body, map[string]string{"Cache-Control": "max-age=60, no-store"}), nil
	}))
	for _, args := range []string{auroraWesternCell, `{"latitude":71,"longitude":25}`} {
		result, err := adapter.Invoke(t.Context(), auroraInvocation(t, adapter, args))
		if err != nil || result.Attempts != 1 {
			t.Fatalf("no-store data satisfied another read: %+v, %v", result, err)
		}
	}
	if calls.Load() != 2 || adapter.cache != nil {
		t.Fatalf("no-store grid retained: %d requests, cache retained=%t", calls.Load(), adapter.cache != nil)
	}
}
