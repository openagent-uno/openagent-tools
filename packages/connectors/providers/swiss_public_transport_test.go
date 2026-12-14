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

const swissPublicRouteArgs = `{"from_id":"8501120","to_id":"8501008"}`

func swissTransportFixture(when time.Time) string {
	const providerTime = "2006-01-02T15:04:05-0700"
	return fmt.Sprintf(`{"connections":[{"from":{"station":{"id":"8501120","name":"Lausanne"},"departure":%q,"platform":"8"},"to":{"station":{"id":"8501008","name":"Genève"},"arrival":%q},"transfers":0,"products":["RE33"],"geometry":"fixture must not be projected"}]}`,
		when.Format(providerTime), when.Add(51*time.Minute).Format(providerTime))
}

func swissTransportInvocation(t *testing.T, adapter *swissPublicTransportAdapter) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Invocation{ID: "fixture-connections", Principal: domain.Principal{WorkspaceID: "fixture-workspace"},
		Connection: domain.Connection{ID: "fixture-connection", WorkspaceID: "fixture-workspace", Capability: domain.Files,
			Provider: SwissPublicTransportProvider, Enabled: true},
		Credential: credential, Operation: adapter.Operations()[0], Arguments: json.RawMessage(swissPublicRouteArgs)}
}

func TestSwissPublicTransportProjectsOnlyVerifiedStationsAndTimetableFields(t *testing.T) {
	when := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	calls := 0
	adapter := newSwissPublicTransportAdapter(doerFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		query := req.URL.Query()
		fields := query["fields[]"]
		if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "transport.opendata.ch" ||
			req.URL.Path != swissConnectionsPath || req.Body != nil || req.Header.Get("Authorization") != "" ||
			req.Header.Get("Cookie") != "" || req.Header.Get("Cache-Control") != "" ||
			query.Get("from") != "8501120" || query.Get("to") != "8501008" || query.Get("limit") != "3" ||
			query.Get("transportations[]") != "train" || len(query) != 5 || len(fields) != 9 ||
			strings.Contains(strings.Join(fields, ","), "geometry") {
			t.Fatalf("unexpected transport request: %s %s", req.Method, req.URL)
		}
		return jsonResponse(http.StatusOK, swissTransportFixture(when), nil), nil
	}))
	inv := swissTransportInvocation(t, adapter)
	if preview, err := adapter.Preview(inv); err != nil || preview.Path != swissConnectionsPath || calls != 0 {
		t.Fatalf("unexpected preview: %+v, %v", preview, err)
	}
	result, err := adapter.Invoke(t.Context(), inv)
	if err != nil || result.ProviderStatus != 200 || result.Attempts != 1 || calls != 1 {
		t.Fatalf("typed route failed: %v, calls %d", err, calls)
	}
	raw, ok := result.Data.(json.RawMessage)
	var report swissTransportReport
	if !ok || json.Unmarshal(raw, &report) != nil || len(report.Connections) != 1 ||
		report.FromID != "8501120" || report.ToID != "8501008" || report.FetchedAt.IsZero() ||
		report.SourceURL != "https://opentransportdata.swiss/" || report.Projection == "" ||
		!strings.Contains(report.Attribution, "opentransportdata.swiss") || strings.Contains(string(raw), "geometry") {
		t.Fatalf("unexpected public timetable payload %s", raw)
	}
	row := report.Connections[0]
	if row.From != "Lausanne" || row.To != "Genève" || !row.Departure.Equal(when) ||
		!row.Arrival.Equal(when.Add(51*time.Minute)) || row.Platform != "8" ||
		len(row.Products) != 1 || row.Products[0] != "RE33" {
		t.Fatalf("unexpected timetable fields %+v", row)
	}
	raw[0] = 'x'
	cached, err := adapter.Invoke(t.Context(), inv)
	if err != nil || cached.Attempts != 0 || cached.ResponseBytes != 0 || calls != 1 ||
		!json.Valid(cached.Data.(json.RawMessage)) {
		t.Fatal("cached result was refetched, shared as mutable data or miscounted")
	}
}

func TestSwissPublicTransportCoalescesAndExpiresRepeatedLookups(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		adapter := newSwissPublicTransportAdapter(doerFunc(func(req *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				close(started)
				<-release
			}
			return jsonResponse(http.StatusOK, swissTransportFixture(time.Now().Add(time.Hour)), nil), nil
		}))
		inv := swissTransportInvocation(t, adapter)
		type outcome struct {
			result domain.Result
			err    error
		}
		first, shared, cancelled := make(chan outcome, 1), make(chan outcome, 1), make(chan outcome, 1)
		invoke := func(ctx context.Context, output chan<- outcome) {
			result, err := adapter.Invoke(ctx, inv)
			output <- outcome{result: result, err: err}
		}
		go invoke(t.Context(), first)
		<-started
		go invoke(t.Context(), shared)
		wait, cancel := context.WithCancel(t.Context())
		defer cancel()
		go invoke(wait, cancelled)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatal("concurrent identical route invoked the provider twice")
		}
		cancel()
		if out := <-cancelled; !errors.Is(out.err, context.Canceled) {
			t.Fatalf("cancelled follower returned %v", out.err)
		}
		close(release)
		if one, two := <-first, <-shared; one.err != nil || two.err != nil || one.result.Attempts != 1 || two.result.Attempts != 0 {
			t.Fatalf("incorrect shared read: first %v, second %v", one.err, two.err)
		}
		time.Sleep(swissTransportFreshness + time.Second)
		if result, err := adapter.Invoke(t.Context(), inv); err != nil || result.Attempts != 1 || calls.Load() != 2 {
			t.Fatalf("expired transport result was reused: %v", err)
		}
	})
}

func TestSwissPublicTransportRejectsUnboundInputsAndMismatchedStations(t *testing.T) {
	adapter := newSwissPublicTransportAdapter(doerFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid input reached the transport provider")
		return nil, nil
	}))
	for _, args := range []string{
		`{"from_id":"8501120","to_id":"8501008&limit=100"}`,
		`{"from_id":"8501120","to_id":"8501120"}`,
		`{"from_id":"8501120","to_id":"8501008","date":"2026-12-15"}`,
		`{"from_id":"8501120","from_id":"8501120","to_id":"8501008"}`,
	} {
		inv := swissTransportInvocation(t, adapter)
		inv.Arguments = json.RawMessage(args)
		if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrInvalidArguments) {
			t.Fatalf("invalid route accepted: %v", err)
		}
	}
	inv := swissTransportInvocation(t, adapter)
	inv.Credential = domain.Credential{}
	if _, err := adapter.Invoke(t.Context(), inv); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("credentialed route accepted: %v", err)
	}
	pair := swissStationPair{from: "8501120", to: "8501008"}
	changed := strings.Replace(swissTransportFixture(time.Now()), `"id":"8501008"`, `"id":"8501007"`, 1)
	if _, ok := projectSwissConnections([]byte(changed), pair); ok {
		t.Fatal("a journey for a different station was exposed")
	}
	if report, ok := projectSwissConnections([]byte(`{"connections":[]}`), pair); !ok || report.Connections == nil ||
		len(report.Connections) != 0 {
		t.Fatal("an empty, valid provider response was lost")
	}
}
