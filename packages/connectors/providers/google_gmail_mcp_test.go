package providers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestGoogleGmailMCPReadsOnlyTheBoundPlainTextMessage(t *testing.T) {
	var requests, calls int
	transport := driveMCPTestTransport(func(request *http.Request) (*http.Response, error) {
		requests++
		if request.URL.String() != GoogleGmailMCPEndpoint || request.Header.Get("Authorization") != "Bearer synthetic-gmail-token" {
			t.Fatal("unexpected Gmail authority or header")
		}
		var rpc struct {
			ID     string
			Method string
			Params struct {
				Name      string
				Arguments map[string]any
			}
		}
		if err := json.NewDecoder(request.Body).Decode(&rpc); err != nil {
			t.Fatal(err)
		}
		status := http.StatusOK
		body := ""
		switch rpc.Method {
		case "initialize":
			body = `{"jsonrpc":"2.0","id":"call-a:initialize","result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}}`
		case "notifications/initialized":
			status = http.StatusAccepted
		case "tools/call":
			calls++
			if rpc.Params.Name != "get_message" || rpc.Params.Arguments["messageId"] != "fixture-message" ||
				rpc.Params.Arguments["messageFormat"] != "PLAIN_TEXT" || len(rpc.Params.Arguments) != 2 {
				t.Fatal("unexpected Gmail tool call")
			}
			if calls == 1 {
				body = `{"jsonrpc":"2.0","id":"call-a:call","result":{"structuredContent":{"id":"fixture-message","plainText":"ignored","plaintextBody":"hello","htmlBody":"blocked","attachmentIds":["hidden"],"raw":"hidden"}}}`
			} else {
				body = `{"jsonrpc":"2.0","id":"call-a:call","result":{"structuredContent":{"id":"wrong-message","plaintextBody":"private"}}}`
			}
		default:
			t.Fatal("unexpected MCP method")
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
			Request: request, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	adapter, err := NewGoogleGmailMCPAdapter(&http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	credential, err := domain.NewCredential(domain.CredentialOAuth2Bearer, "synthetic-gmail-token", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	operation := adapter.Operations()[1]
	inv := domain.Invocation{
		ID: "call-a", Principal: domain.Principal{WorkspaceID: "workspace-a"}, Operation: operation, Credential: credential,
		Arguments: json.RawMessage(`{"message_id":"fixture-message"}`),
		Connection: domain.Connection{ID: "conn-a", WorkspaceID: "workspace-a", Provider: adapter.Provider(),
			Capability: adapter.Capability(), Enabled: true, Scopes: []string{oauth.GoogleGmailMCPReadOnlyScope}},
	}
	result, err := adapter.Invoke(context.Background(), inv)
	if err != nil {
		t.Fatal(err)
	}
	message := result.Data.(map[string]any)
	if len(message) != 2 || message["id"] != "fixture-message" || message["plaintextBody"] != "hello" {
		t.Fatalf("unexpected Gmail projection: %v", message)
	}
	if _, err := adapter.Invoke(context.Background(), inv); err == nil {
		t.Fatal("accepted a different message ID")
	}
	inv.Connection.Provider = "gmail"
	if _, err := adapter.Invoke(context.Background(), inv); !errors.Is(err, domain.ErrDenied) || requests != 6 {
		t.Fatalf("legacy grant reached Gmail MCP: %v, requests=%d", err, requests)
	}
}

func TestGoogleGmailMCPSearchBoundsAndProjectsTheSummary(t *testing.T) {
	adapter := &GoogleGmailMCPAdapter{}
	inv := domain.Invocation{
		Principal: domain.Principal{WorkspaceID: "workspace-a"}, Operation: adapter.Operations()[0],
		Arguments: json.RawMessage(`{"query":"from:fixture@example.invalid","page_size":1}`),
		Connection: domain.Connection{ID: "conn-a", WorkspaceID: "workspace-a", Provider: adapter.Provider(),
			Capability: adapter.Capability(), Enabled: true, Scopes: []string{oauth.GoogleGmailMCPReadOnlyScope}},
	}
	call, err := adapter.prepare(inv)
	if err != nil || call.tool != "search_threads" || call.args["view"] != "THREAD_VIEW_SUMMARY" || call.args["includeTrash"] != false {
		t.Fatalf("search descriptor: %+v %v", call, err)
	}
	row := map[string]any{"id": "thread-1", "messages": []any{map[string]any{
		"id": "message-1", "subject": "fixture", "plaintextBody": "private",
	}}}
	page, err := call.project(map[string]any{"threads": []any{row}, "nextPageToken": "opaque"})
	if err != nil {
		t.Fatal(err)
	}
	message := page["threads"].([]map[string]any)[0]["messages"].([]map[string]any)[0]
	if len(message) != 2 || message["subject"] != "fixture" || page["nextPageToken"] != "opaque" {
		t.Fatalf("unexpected summary: %v", page)
	}
	if _, err := call.project(map[string]any{"threads": []any{row, row}}); err == nil {
		t.Fatal("accepted more threads than requested")
	}
}
