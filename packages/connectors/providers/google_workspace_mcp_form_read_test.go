package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

type workspaceFormReadFixture struct {
	provider, endpoint, operation, tool string
	input, wire, result, output         string
}

func TestWorkspaceMCPFormTypedGoogleReads(t *testing.T) {
	for _, tc := range []workspaceFormReadFixture{
		{oauth.GoogleSheetsMCPProvider, "https://sheetsmcp.googleapis.com/mcp/v1", googleSheetsMCPValues, "get_values",
			`{"spreadsheet_id":"sheet_123","range":"Sheet1!A1"}`,
			`{"range":"Sheet1!A1","spreadsheetId":"sheet_123"}`,
			`{"range":"Sheet1!A1","values":[["Fixture"]],"link":"https://ignored.invalid"}`,
			`{"range":"Sheet1!A1","values":[["Fixture"]]}`},
		{oauth.GoogleTasksMCPProvider, "https://tasksmcp.googleapis.com/mcp/v1", googleTasksMCPLists, "list_task_lists",
			`{"page_size":2}`, `{"pageSize":2}`,
			`{"taskLists":[{"id":"~default","title":"Fixture","link":"https://ignored.invalid"}]}`,
			`{"taskLists":[{"id":"~default","title":"Fixture"}]}`},
		{oauth.GoogleTasksMCPProvider, "https://tasksmcp.googleapis.com/mcp/v1", googleTasksMCPTasks, "list_tasks",
			`{"task_list_id":"list_123","page_size":3,"page_token":"cursor"}`,
			`{"filter":{"taskListId":"list_123"},"pageSize":3,"pageToken":"cursor"}`,
			`{"tasks":[{"id":"task_1","taskListId":"list_123","title":"Fixture","link":"https://ignored.invalid"}]}`,
			`{"tasks":[{"id":"task_1","taskListId":"list_123","title":"Fixture"}]}`},
		{oauth.GoogleCalendarMCPProvider, "https://calendarmcp.googleapis.com/mcp/v1", calendarMCPListCalendars, "list_calendars",
			`{"page_size":2,"page_token":"cursor"}`, `{"pageSize":2,"pageToken":"cursor"}`,
			`{"calendars":[{"id":"calendar@example.test","summary":"Fixture","description":"drop-me"}]}`,
			`{"calendars":[{"id":"calendar@example.test","summary":"Fixture"}]}`},
		{oauth.GoogleCalendarMCPProvider, "https://calendarmcp.googleapis.com/mcp/v1", calendarMCPListEvents, "list_events",
			`{"calendar_id":"calendar@example.test","start_time":"2026-12-01T08:30:00","end_time":"2026-12-01T12:00:00","time_zone":"Asia/Dubai"}`,
			`{"calendarId":"calendar@example.test","endTime":"2026-12-01T12:00:00","pageSize":10,"startTime":"2026-12-01T08:30:00","timeZone":"Asia/Dubai"}`,
			`{"events":[{"id":"event-1","summary":"Fixture","description":"drop-me"}]}`,
			`{"events":[{"id":"event-1","summary":"Fixture"}]}`},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			remote, args, project := compileWorkspaceFormReadFixture(t, tc)
			var calls int
			client := googleWorkspaceFormFixtureFor(t, tc.provider, tc.endpoint, func(request workspaceFormFixtureRequest) (int, string, string, error) {
				calls++
				if request.Params.Name != tc.tool || string(request.Params.Arguments) != tc.wire {
					t.Fatal("stateless call changed the reviewed tool name or arguments")
				}
				var result string
				switch request.ID {
				case "read:call":
					if request.Params.RequestState != "" || len(request.Params.InputResponses) != 0 {
						t.Fatal("initial call supplied an approval answer")
					}
					result = formFixtureResult()
				case "read:decision":
					selection := request.Params.InputResponses[workspaceMCPChoice]
					if request.Params.RequestState != fixtureWorkspaceState || len(request.Params.InputResponses) != 1 ||
						selection.Action != "accept" || len(selection.Content) != 1 || selection.Content[workspaceMCPChoice] != "ALLOW_ONCE" {
						t.Fatal("retry changed the suspended request state or approved selection")
					}
					result = `{"resultType":"complete","structuredContent":` + tc.result + `}`
				default:
					t.Fatal("unexpected stateless call")
				}
				return http.StatusOK, "application/json", formFixtureRPC(request.ID, result), nil
			})
			ctx := context.Background()
			initial, err := client.invoke(ctx, "read", remote, args)
			if err != nil || initial.challenge == nil || initial.data != nil || calls != 1 {
				t.Fatalf("typed read did not stop for explicit approval: %v", err)
			}
			for _, decision := range []workspaceMCPFormDecision{"", "ALLOW_TOOL_ALWAYS"} {
				if _, err := client.resume(ctx, initial.challenge, decision); !errors.Is(err, domain.ErrDenied) || calls != 1 {
					t.Fatal("implicit or persistent choice reached Google")
				}
			}
			data, err := client.resume(ctx, initial.challenge, workspaceMCPAllowOnce)
			if err != nil || calls != 2 {
				t.Fatalf("one-time selection did not resume exactly once: %v", err)
			}
			result, err := project(data)
			if err != nil {
				t.Fatal(err)
			}
			output, err := json.Marshal(result)
			if err != nil || string(output) != tc.output {
				t.Fatalf("unexpected typed result: %s (%v)", output, err)
			}
			if _, err := client.resume(ctx, initial.challenge, workspaceMCPAllowOnce); !errors.Is(err, domain.ErrDenied) || calls != 2 {
				t.Fatal("one-time choice could be replayed")
			}
		})
	}
}

func compileWorkspaceFormReadFixture(t *testing.T, tc workspaceFormReadFixture) (string, map[string]any, func(any) (any, error)) {
	t.Helper()
	neverHTTP := &http.Client{Transport: driveMCPTestTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("typed compiler must run before network I/O")
		return nil, errors.New("unexpected HTTP")
	})}
	if tc.provider == oauth.GoogleCalendarMCPProvider {
		adapter, err := NewGoogleCalendarMCPAdapter(neverHTTP)
		if err != nil {
			t.Fatal(err)
		}
		inv := calendarMCPInvocation(t, adapter, tc.operation, tc.input)
		preview, err := adapter.Preview(inv)
		if err != nil || preview.Path != "/mcp/v1self#tools/call:"+tc.tool {
			t.Fatal("existing Calendar action preview changed")
		}
		wrongGrant := inv
		wrongGrant.Connection.Scopes = []string{oauth.GoogleCalendarEventsReadOnlyScope}
		if _, err := adapter.compile(wrongGrant); !errors.Is(err, domain.ErrDenied) {
			t.Fatal("Calendar compiler accepted incomplete grant")
		}
		call, err := adapter.compile(inv)
		if err != nil {
			t.Fatal(err)
		}
		return call.remote, call.args, func(value any) (any, error) {
			return calendarMCPData(map[string]any{"structuredContent": value}, call)
		}
	}

	adapter, err := newGoogleWorkspaceMCPReadAdapter(tc.provider, neverHTTP)
	if err != nil {
		t.Fatal(err)
	}
	inv := domain.Invocation{
		ID: "read", Principal: domain.Principal{WorkspaceID: "fixture"},
		Connection: domain.Connection{ID: "conn-fixture", WorkspaceID: "fixture", Provider: tc.provider,
			Capability: domain.Files, Enabled: true, Scopes: []string{adapter.scope}},
		Arguments: json.RawMessage(tc.input),
	}
	for _, op := range adapter.Operations() {
		if op.Name == tc.operation {
			inv.Operation = op
		}
	}
	preview, err := adapter.Preview(inv)
	if err != nil || preview.Path != "/mcp/v1self#tools/call:"+tc.tool {
		t.Fatal("existing Workspace action preview changed")
	}
	wrongGrant := inv
	wrongGrant.Connection.Scopes = []string{adapter.scope, "fixture-extra"}
	if _, _, err := adapter.compile(wrongGrant); !errors.Is(err, domain.ErrDenied) {
		t.Fatal("Workspace compiler accepted a broader grant")
	}
	tool, call, err := adapter.compile(inv)
	if err != nil {
		t.Fatal(err)
	}
	return tool.remote, call.args, call.project
}
