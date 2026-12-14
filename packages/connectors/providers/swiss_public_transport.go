package providers

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	SwissPublicTransportProvider = "swiss-public-transport"
	SwissPublicTransportRead     = "files.swiss_public_transport.connections.list"
	swissTransportOrigin         = "https://transport.opendata.ch"
	swissConnectionsPath         = "/v1/connections"
	swissStopID                  = "^85[0-9]{5}$"
	swissTransportMaxBody        = 32 << 10
	swissTransportMaxRoutes      = 128
	swissTransportFreshness      = 25 * time.Second
	swissTransportSummary        = "Read the next scheduled train connections between two public Swiss station IDs."
)

var swissStopIDPattern = regexp.MustCompile(swissStopID)

type swissStationPair struct{ from, to string }

type swissRouteRead struct {
	ready   chan struct{}
	expires time.Time
	result  domain.Result
	err     error
}

type swissPublicTransportAdapter struct {
	doer HTTPDoer
	mu   sync.Mutex
	read map[swissStationPair]*swissRouteRead
}

func newSwissPublicTransportAdapter(doer HTTPDoer) *swissPublicTransportAdapter {
	if client, ok := doer.(*http.Client); ok {
		doer = &http.Client{Transport: client.Transport, Timeout: client.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &swissPublicTransportAdapter{doer: doer, read: make(map[swissStationPair]*swissRouteRead)}
}

func (*swissPublicTransportAdapter) Provider() string              { return SwissPublicTransportProvider }
func (*swissPublicTransportAdapter) Capability() domain.Capability { return domain.Files }
func (*swissPublicTransportAdapter) CredentialFree()               {}

func (*swissPublicTransportAdapter) Operations() []domain.Operation {
	return []domain.Operation{{
		Name: SwissPublicTransportRead, Description: swissTransportSummary, Provider: SwissPublicTransportProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"from_id":{"type":"string","pattern":"` + swissStopID +
			`"},"to_id":{"type":"string","pattern":"` + swissStopID + `"}},"required":["from_id","to_id"],"additionalProperties":false}`),
		Retry:   domain.RetryPolicy{MaxAttempts: 1},
		Preview: domain.ActionPreview{Method: http.MethodGet, Path: swissConnectionsPath, Summary: swissTransportSummary},
	}}
}

func swissTransportStations(inv domain.Invocation) (swissStationPair, error) {
	if inv.Operation.Name != SwissPublicTransportRead || inv.Operation.Provider != SwissPublicTransportProvider ||
		inv.Operation.Capability != domain.Files || inv.Operation.Risk != domain.RiskRead ||
		inv.Operation.Mode != domain.OperationTyped || inv.Connection.Provider != SwissPublicTransportProvider ||
		inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil || len(inv.Connection.Scopes) != 0 {
		return swissStationPair{}, domain.ErrDenied
	}
	if len(inv.Connection.Config) != 0 {
		config, err := decodeUniqueMCPJSON(inv.Connection.Config, 1024)
		if fields, ok := config.(map[string]any); err != nil || !ok || len(fields) != 0 {
			return swissStationPair{}, domain.ErrInvalidArguments
		}
	}
	value, err := decodeUniqueMCPJSON(inv.Arguments, 1024)
	args, _ := value.(map[string]any)
	from, _ := args["from_id"].(string)
	to, _ := args["to_id"].(string)
	if err != nil || len(args) != 2 || !swissStopIDPattern.MatchString(from) || !swissStopIDPattern.MatchString(to) || from == to {
		return swissStationPair{}, domain.ErrInvalidArguments
	}
	return swissStationPair{from: from, to: to}, nil
}

func (*swissPublicTransportAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if _, err := swissTransportStations(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	return domain.ActionPreview{Method: http.MethodGet, Path: swissConnectionsPath, Summary: swissTransportSummary}, nil
}

func (a *swissPublicTransportAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if !inv.Credential.IsNone() {
		return domain.Result{}, domain.ErrDenied
	}
	pair, err := swissTransportStations(inv)
	if err != nil {
		return domain.Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	read, ready, leader := a.acquire(pair, time.Now())
	if read == nil {
		return domain.Result{}, &domain.ProviderError{Kind: "busy"}
	}
	if !leader {
		if ready != nil {
			select {
			case <-ready:
			case <-ctx.Done():
				return domain.Result{}, ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			return domain.Result{}, err
		}
		if read.err != nil {
			return domain.Result{}, read.err
		}
		cached := read.result
		cached.Attempts, cached.ResponseBytes = 0, 0
		cached.Data = slices.Clone(cached.Data.(json.RawMessage))
		return cached, nil
	}

	report, bytes, err := a.fetchRoute(ctx, pair)
	var result domain.Result
	if err == nil {
		var raw []byte
		raw, err = json.Marshal(report)
		result = domain.Result{Data: json.RawMessage(raw), ProviderStatus: http.StatusOK, Attempts: 1, ResponseBytes: bytes}
	}
	a.mu.Lock()
	read.result, read.err = result, err
	read.expires = report.FetchedAt.Add(swissTransportFreshness)
	for _, row := range report.Connections {
		if row.Departure.Before(read.expires) {
			read.expires = row.Departure
		}
	}
	if err != nil {
		delete(a.read, pair)
	}
	close(read.ready)
	read.ready = nil
	a.mu.Unlock()
	if err != nil {
		return domain.Result{}, err
	}
	result.Data = slices.Clone(result.Data.(json.RawMessage))
	return result, nil
}

func (a *swissPublicTransportAdapter) acquire(pair swissStationPair, now time.Time) (*swissRouteRead, <-chan struct{}, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if item := a.read[pair]; item != nil {
		if item.ready != nil || now.Before(item.expires) {
			return item, item.ready, false
		}
		delete(a.read, pair)
	}
	if len(a.read) == swissTransportMaxRoutes {
		var oldestPair swissStationPair
		var oldest *swissRouteRead
		for candidate, item := range a.read {
			if item.ready == nil && (oldest == nil || item.expires.Before(oldest.expires)) {
				oldestPair, oldest = candidate, item
			}
		}
		if oldest == nil {
			return nil, nil, false
		}
		delete(a.read, oldestPair)
	}
	item := &swissRouteRead{ready: make(chan struct{})}
	a.read[pair] = item
	return item, nil, true
}

func (a *swissPublicTransportAdapter) fetchRoute(ctx context.Context, pair swissStationPair) (swissTransportReport, int64, error) {
	query := url.Values{
		"from": {pair.from}, "to": {pair.to}, "limit": {"3"}, "transportations[]": {"train"},
		"fields[]": {
			"connections/from/station/id", "connections/from/station/name",
			"connections/to/station/id", "connections/to/station/name",
			"connections/from/departure", "connections/to/arrival",
			"connections/from/platform", "connections/transfers", "connections/products",
		},
	}
	endpoint := swissTransportOrigin + swissConnectionsPath + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return swissTransportReport{}, 0, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "OpenAgent-Connector/1.0 (https://github.com/openagent-uno/openagent-tools)")
	failure := &domain.ProviderError{Attempts: 1}
	resp, err := a.doer.Do(req)
	if err != nil || resp == nil || resp.Body == nil {
		if ctx.Err() != nil {
			return swissTransportReport{}, 0, ctx.Err()
		}
		failure.Kind = "network_error"
		return swissTransportReport{}, 0, failure
	}
	defer resp.Body.Close()
	failure.StatusCode = resp.StatusCode
	if resp.StatusCode == http.StatusTooManyRequests {
		failure.Kind = "rate_limited"
		return swissTransportReport{}, 0, failure
	}
	if resp.StatusCode != http.StatusOK {
		failure.Kind = "provider_error"
		return swissTransportReport{}, 0, failure
	}
	failure.Kind = "invalid_response"
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return swissTransportReport{}, 0, failure
	}
	raw, tooLarge, err := readBounded(resp.Body, swissTransportMaxBody)
	failure.ResponseBytes = int64(len(raw))
	if err != nil || tooLarge {
		return swissTransportReport{}, 0, failure
	}
	report, ok := projectSwissConnections(raw, pair)
	if !ok {
		return swissTransportReport{}, 0, failure
	}
	report.FetchedAt = time.Now().UTC()
	return report, failure.ResponseBytes, nil
}

type swissTransportReport struct {
	FromID      string            `json:"from_id"`
	ToID        string            `json:"to_id"`
	FetchedAt   time.Time         `json:"fetched_at"`
	SourceURL   string            `json:"source_url"`
	Attribution string            `json:"attribution"`
	Projection  string            `json:"projection"`
	TermsURL    string            `json:"terms_url"`
	Connections []swissConnection `json:"connections"`
}

type swissConnection struct {
	From      string    `json:"from_station"`
	To        string    `json:"to_station"`
	Departure time.Time `json:"scheduled_departure"`
	Arrival   time.Time `json:"scheduled_arrival"`
	Platform  string    `json:"departure_platform,omitempty"`
	Transfers int64     `json:"transfers"`
	Products  []string  `json:"products"`
}

func projectSwissConnections(raw []byte, pair swissStationPair) (swissTransportReport, bool) {
	value, err := decodeUniqueMCPJSON(raw, swissTransportMaxBody)
	body, _ := value.(map[string]any)
	rows, isArray := body["connections"].([]any)
	if err != nil || !isArray || len(rows) > 24 {
		return swissTransportReport{}, false
	}
	report := swissTransportReport{FromID: pair.from, ToID: pair.to, SourceURL: "https://opentransportdata.swiss/",
		Attribution: "Timetable data: opentransportdata.swiss, via Transport API by Opendata.ch",
		Projection:  "Selected timetable fields and UTC times by OpenAgent",
		TermsURL:    "https://opentransportdata.swiss/en/terms-of-use/", Connections: make([]swissConnection, 0, min(len(rows), 3))}
	for _, rawRow := range rows {
		row, ok := swissTransportConnection(rawRow, pair)
		if !ok {
			return swissTransportReport{}, false
		}
		if len(report.Connections) < 3 {
			report.Connections = append(report.Connections, row)
		}
	}
	return report, true
}

func swissTransportConnection(value any, pair swissStationPair) (swissConnection, bool) {
	row, _ := value.(map[string]any)
	start, _ := row["from"].(map[string]any)
	end, _ := row["to"].(map[string]any)
	from, _ := start["station"].(map[string]any)
	to, _ := end["station"].(map[string]any)
	origin, _ := from["id"].(string)
	destination, _ := to["id"].(string)
	departure, arrival := swissTransportTime(start["departure"]), swissTransportTime(end["arrival"])
	fromName, toName := swissTransportText(from["name"], 160), swissTransportText(to["name"], 160)
	products, _ := row["products"].([]any)
	transfers, _ := row["transfers"].(json.Number)
	changes, numberErr := transfers.Int64()
	if origin != pair.from || destination != pair.to || departure.IsZero() || !arrival.After(departure) ||
		fromName == "" || toName == "" || numberErr != nil || changes < 0 || changes > 12 ||
		len(products) == 0 || len(products) > 13 {
		return swissConnection{}, false
	}
	connection := swissConnection{From: fromName, To: toName, Departure: departure.UTC(), Arrival: arrival.UTC(),
		Platform: swissTransportText(start["platform"], 24), Transfers: changes, Products: make([]string, 0, len(products))}
	for _, entry := range products {
		train := swissTransportText(entry, 40)
		if train == "" {
			return swissConnection{}, false
		}
		connection.Products = append(connection.Products, train)
	}
	return connection, true
}

func swissTransportTime(value any) time.Time {
	text, _ := value.(string)
	parsed, err := time.Parse("2006-01-02T15:04:05-0700", text)
	if err != nil {
		parsed, _ = time.Parse(time.RFC3339, text)
	}
	return parsed
}

func swissTransportText(value any, maximum int) string {
	text, _ := value.(string)
	text = strings.TrimSpace(text)
	if len(text) > maximum || strings.ContainsFunc(text, unicode.IsControl) {
		return ""
	}
	return text
}
