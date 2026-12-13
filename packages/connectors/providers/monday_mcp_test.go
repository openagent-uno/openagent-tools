package providers

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestMondayMCPBoardReadProjectsTheExactRequestedBoard(t *testing.T) {
	calls := 0
	response := `{"board":{"id":"123","name":"Fixture board","columns":[{"id":"status","title":"Status","type":"status","settings":{"hidden":true}}],"groups":[{"id":"planning","title":"Planning"}],"owners":[{"name":"Not projected"}],"views":[]}}`
	fixture := workspaceMCPFixtureTransport(t, &calls, oauth.MondayMCPResource, func(params map[string]any) (string, string) {
		wire, _ := json.Marshal(params["arguments"])
		if params["name"] != "get_board_info" || string(wire) != `{"boardId":123,"filters":{"columns":{"only":true}}}` {
			t.Fatalf("unexpected documented request %s", wire)
		}
		content, _ := json.Marshal(response)
		return "application/json", `{"jsonrpc":"2.0","id":"test-call:call","result":{"content":[{"type":"text","text":` + string(content) + `}]}}`
	})
	adapter, err := newMondayMCPAdapter(fixture)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := domain.NewCredential(domain.CredentialOAuth2Bearer, "fixture-bearer", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	inv := domain.Invocation{
		ID: "test-call", Principal: domain.Principal{WorkspaceID: "workspace-a"},
		Connection: domain.Connection{ID: "conn-a", WorkspaceID: "workspace-a", Provider: oauth.MondayMCPProvider,
			Capability: domain.Files, Enabled: true, Scopes: []string{oauth.MondayMCPReadScope, "boards:write"}},
		Operation: adapter.Operations()[0], Arguments: json.RawMessage(`{"board_id":123}`), Credential: credential,
	}
	if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrDenied) || calls != 0 {
		t.Fatal("a wider token reached the provider")
	}
	inv.Connection.Scopes = []string{oauth.MondayMCPReadScope}
	result, err := adapter.Invoke(context.Background(), inv)
	body, _ := json.Marshal(result.Data)
	if err != nil || calls != 3 || string(body) != `{"columns":[{"id":"status","title":"Status","type":"status"}],"groups":[{"id":"planning","title":"Planning"}],"id":"123","name":"Fixture board"}` {
		t.Fatalf("unexpected read result %s: %v", body, err)
	}
	calls, response = 0, `{"board":{"id":"124","name":"Other board","columns":[],"groups":[]}}`
	if _, err := adapter.Invoke(context.Background(), inv); err == nil {
		t.Fatal("mismatched board was returned")
	}
}
