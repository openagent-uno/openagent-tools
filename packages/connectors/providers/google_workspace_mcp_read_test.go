package providers

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestGoogleSheetsAndTasksMCPReadContracts(t *testing.T) {
	tests := []struct {
		provider, scope, endpoint, operation, remote string
		input, wire, response, output                string
	}{
		{oauth.GoogleSheetsMCPProvider, oauth.GoogleSheetsMCPReadOnlyScope, googleSheetsMCPEndpoint,
			googleSheetsMCPValues, "get_values", `{"spreadsheet_id":"sheet_123","range":"'Budget 2027'!A1:B2"}`,
			`{"range":"'Budget 2027'!A1:B2","spreadsheetId":"sheet_123"}`,
			`{"structuredContent":{"range":"'Budget 2027'!A1:B2","values":[["Fees",12.5],[true,null]],"link":"https://ignored.invalid"}}`,
			`{"range":"'Budget 2027'!A1:B2","values":[["Fees",12.5],[true,null]]}`},
		{oauth.GoogleTasksMCPProvider, oauth.GoogleTasksMCPReadOnlyScope, googleTasksMCPEndpoint,
			googleTasksMCPLists, "list_task_lists", `{"page_size":2}`, `{"pageSize":2}`,
			`{"structuredContent":{"taskLists":[{"id":"~default","title":"My Tasks"}],"hasMoreItems":true}}`,
			`{"hasMoreItems":true,"taskLists":[{"id":"~default","title":"My Tasks"}]}`},
		{oauth.GoogleTasksMCPProvider, oauth.GoogleTasksMCPReadOnlyScope, googleTasksMCPEndpoint,
			googleTasksMCPTasks, "list_tasks", `{"task_list_id":"list_123","page_size":3,"page_token":"cursor"}`,
			`{"filter":{"taskListId":"list_123"},"pageSize":3,"pageToken":"cursor"}`,
			`{"structuredContent":{"tasks":[{"id":"task_1","taskListId":"list_123","title":"Call","link":"https://ignored.invalid"}],"nextPageToken":"next"}}`,
			`{"nextPageToken":"next","tasks":[{"id":"task_1","taskListId":"list_123","title":"Call"}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.remote, func(t *testing.T) {
			calls := 0
			fixture := workspaceMCPFixtureTransport(t, &calls, tc.endpoint, func(params map[string]any) (string, string) {
				wire, _ := json.Marshal(params["arguments"])
				if params["name"] != tc.remote || string(wire) != tc.wire {
					t.Fatalf("unexpected typed request %s", wire)
				}
				return "application/json", `{"jsonrpc":"2.0","id":"test-call:call","result":` + tc.response + `}`
			})
			adapter, err := newGoogleWorkspaceMCPReadAdapter(tc.provider, fixture)
			if err != nil {
				t.Fatal(err)
			}
			credential, err := domain.NewCredential(domain.CredentialOAuth2Bearer, "fixture-bearer", "", "", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			var op domain.Operation
			for _, candidate := range adapter.Operations() {
				if candidate.Name == tc.operation {
					op = candidate
				}
			}
			inv := domain.Invocation{
				ID: "test-call", Principal: domain.Principal{WorkspaceID: "workspace-a"},
				Connection: domain.Connection{ID: "conn-a", WorkspaceID: "workspace-a", Provider: tc.provider,
					Capability: domain.Files, Enabled: true, Scopes: []string{tc.scope, "fixture-extra"}},
				Operation: op, Arguments: json.RawMessage(tc.input), Credential: credential,
			}
			if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrDenied) || calls != 0 {
				t.Fatal("unexpected grant reached upstream")
			}
			inv.Connection.Scopes = []string{tc.scope}
			result, err := adapter.Invoke(context.Background(), inv)
			output, _ := json.Marshal(result.Data)
			if err != nil || calls != 3 || string(output) != tc.output {
				t.Fatalf("unexpected result %s: %v", output, err)
			}
		})
	}
}
