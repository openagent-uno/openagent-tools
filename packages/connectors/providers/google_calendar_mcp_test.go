package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func calendarMCPInvocation(t *testing.T, a *GoogleCalendarMCPAdapter, name, args string) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialOAuth2Bearer, "fixture-bearer", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range a.Operations() {
		if op.Name == name {
			return domain.Invocation{
				ID: "calendar-call", Principal: domain.Principal{WorkspaceID: "workspace-a", BoundConnectionID: "conn-a"},
				Connection: domain.Connection{ID: "conn-a", WorkspaceID: "workspace-a", Provider: a.Provider(),
					Capability: domain.Files, Enabled: true, Scopes: []string{oauth.GoogleCalendarEventsReadOnlyScope, oauth.GoogleCalendarListScope}},
				Operation: op, Arguments: json.RawMessage(args), Credential: credential,
			}
		}
	}
	t.Fatal("missing Calendar MCP operation")
	return domain.Invocation{}
}

func TestGoogleCalendarMCPReadsScopedCalendarMetadata(t *testing.T) {
	for _, tc := range []struct {
		op, input, tool string
		wireArgs        map[string]any
		payload, want   string
	}{
		{
			op: calendarMCPListCalendars, input: `{"page_size":2,"page_token":"opaque-cursor"}`, tool: "list_calendars",
			wireArgs: map[string]any{"pageSize": float64(2), "pageToken": "opaque-cursor"},
			payload:  `{"structuredContent":{"calendars":[{"id":"calendar@example.test","summary":"Team","timeZone":"Asia/Dubai","description":"drop-me"}],"nextPageToken":"cursor-2"}}`,
			want:     `{"calendars":[{"id":"calendar@example.test","summary":"Team","timeZone":"Asia/Dubai"}],"nextPageToken":"cursor-2"}`,
		},
		{
			op: calendarMCPListEvents, input: `{"calendar_id":"calendar@example.test","start_time":"2026-12-01T08:30:00","end_time":"2026-12-01T12:00:00","time_zone":"Asia/Dubai"}`, tool: "list_events",
			wireArgs: map[string]any{"calendarId": "calendar@example.test", "pageSize": float64(10), "startTime": "2026-12-01T08:30:00",
				"endTime": "2026-12-01T12:00:00", "timeZone": "Asia/Dubai"},
			payload: `{"content":[{"type":"text","text":"{\"events\":[{\"id\":\"evt-1\",\"summary\":\"Synthetic fixture-bearer\",\"start\":{\"date\":\"2026-12-01\"},\"end\":{\"date\":\"2026-12-02\"},\"status\":\"confirmed\",\"description\":\"drop-me\",\"attendees\":[{\"email\":\"drop@example.test\"}]}],\"defaultReminders\":[]}"}]}`,
			want:    `{"events":[{"end":{"date":"2026-12-02"},"id":"evt-1","start":{"date":"2026-12-01"},"status":"confirmed","summary":"Synthetic [REDACTED]"}]}`,
		},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			var calls int
			doer := driveMCPTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != GoogleCalendarMCPEndpoint || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-bearer" {
					t.Fatal("unexpected Calendar MCP destination or credential")
				}
				var message map[string]any
				if json.NewDecoder(r.Body).Decode(&message) != nil {
					t.Fatal("invalid JSON-RPC request")
				}
				headers := http.Header{"Content-Type": {"application/json"}}
				status, body := http.StatusOK, ""
				switch calls {
				case 1:
					params := message["params"].(map[string]any)
					if message["method"] != "initialize" || len(params["capabilities"].(map[string]any)) != 0 ||
						r.Header.Get("MCP-Session-Id") != "" {
						t.Fatal("unexpected or interactive MCP handshake")
					}
					headers.Set("MCP-Session-Id", "fixture-calendar-session")
					body = `{"jsonrpc":"2.0","id":"calendar-call:initialize","result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}}`
				case 2:
					if message["method"] != "notifications/initialized" || message["id"] != nil ||
						r.Header.Get("MCP-Session-Id") != "fixture-calendar-session" ||
						r.Header.Get("MCP-Protocol-Version") != "2025-06-18" {
						t.Fatal("session was not bound to the handshake")
					}
					status = http.StatusAccepted
				case 3:
					params := message["params"].(map[string]any)
					if message["method"] != "tools/call" || params["name"] != tc.tool ||
						!maps.Equal(params["arguments"].(map[string]any), tc.wireArgs) {
						t.Fatal("Calendar tool or arguments expanded")
					}
					body = fmt.Sprintf(`{"jsonrpc":"2.0","id":"calendar-call:call","result":%s}`, tc.payload)
				default:
					t.Fatal("Calendar invocation retried or fetched extra resources")
				}
				return &http.Response{StatusCode: status, Header: headers, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			adapter, err := NewGoogleCalendarMCPAdapter(&http.Client{Transport: doer})
			if err != nil {
				t.Fatal(err)
			}
			result, err := adapter.Invoke(context.Background(), calendarMCPInvocation(t, adapter, tc.op, tc.input))
			data, _ := json.Marshal(result.Data)
			if err != nil || calls != 3 || result.Attempts != 1 || string(data) != tc.want {
				t.Fatalf("unexpected Calendar result: %s, %v", data, err)
			}
		})
	}
}

func TestCalendarMCPRejectsOtherGrantsAndUnknownArguments(t *testing.T) {
	adapter, err := NewGoogleCalendarMCPAdapter(&http.Client{Transport: driveMCPTestTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("rejected Calendar invocation reached Google")
		return nil, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{
		`{"page_size":51}`, `{"page_token":"one","page_token":"two"}`, `{"page_token":"line\nnext"}`,
		`{"method":"create_event"}`, `{"start_time":"2026-12-10T09:00:00","end_time":"2026-12-10T08:00:00"}`,
		`{"start_time":"2026-12-10T09:00:00Z","time_zone":"Asia/Dubai"}`, `{"time_zone":"Local"}`,
	} {
		inv := calendarMCPInvocation(t, adapter, calendarMCPListEvents, args)
		if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrInvalidArguments) {
			t.Fatalf("invalid typed arguments accepted: %s, %v", args, err)
		}
	}
	inv := calendarMCPInvocation(t, adapter, calendarMCPListEvents, `{}`)
	inv.Connection.Provider = "google_calendar"
	inv.Connection.Scopes = []string{oauth.GoogleCalendarListScope, oauth.GoogleCalendarEventsScope}
	if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("the REST grant was accepted: %v", err)
	}
	inv.Connection.Provider = adapter.Provider()
	if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("broader Calendar consent was accepted: %v", err)
	}
	inv.Connection.Scopes = []string{oauth.GoogleCalendarEventsReadOnlyScope}
	if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrDenied) {
		t.Fatalf("partial Calendar MCP consent was accepted: %v", err)
	}
}

func TestCalendarMCPRejectsConsentAndSchemaDrift(t *testing.T) {
	call := calendarMCPCall{rows: "events", pageSize: 1}
	for _, raw := range []string{
		`{"isError":true,"content":[{"type":"text","text":"approval required"}]}`,
		`{"structuredContent":{"events":[]},"content":[{"type":"elicitation","text":"approve"}]}`,
		`{"structuredContent":{"events":[{"id":"valid"},{"id":"another"}]}}`,
		`{"structuredContent":{"events":[{"summary":"missing id"}]}}`,
		`{"structuredContent":{"events":[{"id":"valid","status":"unknown"}]}}`,
		`{"structuredContent":{"events":[{"id":"valid","start":{"date":"2026-12-01","dateTime":"2026-12-01T08:00:00Z"}}]}}`,
		`{"structuredContent":{"nextPageToken":{"value":"bad"}}}`,
		`{"structuredContent":{"unexpectedShape":[]}}`,
	} {
		decoded, err := decodeUniqueMCPJSON([]byte(raw), workspaceMCPMaxResponse)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := calendarMCPData(decoded.(map[string]any), call); err == nil {
			t.Fatalf("unexpected MCP consent or schema was accepted: %s", raw)
		}
	}
}
