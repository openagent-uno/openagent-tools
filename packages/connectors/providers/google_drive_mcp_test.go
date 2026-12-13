package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

type driveMCPTestTransport func(*http.Request) (*http.Response, error)

func (receiver driveMCPTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return receiver(req)
}

func driveMCPInvocation(t *testing.T, adapter *GoogleDriveMCPAdapter, operation, raw string) domain.Invocation {
	t.Helper()
	credential, err := domain.NewCredential(domain.CredentialOAuth2Bearer, "fixture-bearer", "", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range adapter.Operations() {
		if op.Name == operation {
			return domain.Invocation{
				ID: "test-call", Principal: domain.Principal{WorkspaceID: "workspace-a"},
				Connection: domain.Connection{ID: "conn-a", WorkspaceID: "workspace-a",
					Provider: oauth.GoogleDriveMCPProvider, Capability: domain.Files, Enabled: true,
					Scopes: []string{oauth.GoogleDriveMCPReadOnlyScope}},
				Operation: op, Arguments: json.RawMessage(raw), Credential: credential,
			}
		}
	}
	t.Fatal("missing operation")
	return domain.Invocation{}
}

func driveMCPFixture(t *testing.T, status *int, tool func(req map[string]any) (string, string)) *GoogleDriveMCPAdapter {
	t.Helper()
	adapter, err := NewGoogleDriveMCPAdapter(workspaceMCPFixtureTransport(t, status, GoogleDriveMCPEndpoint, tool))
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}

func workspaceMCPFixtureTransport(t *testing.T, status *int, endpoint string, tool func(req map[string]any) (string, string)) *http.Client {
	t.Helper()
	transport := driveMCPTestTransport(func(request *http.Request) (*http.Response, error) {
		(*status)++
		if request.URL.String() != endpoint || request.Method != http.MethodPost ||
			request.Header.Get("Authorization") != "Bearer fixture-bearer" {
			t.Fatal("unexpected request binding")
		}
		var message map[string]any
		if json.NewDecoder(request.Body).Decode(&message) != nil {
			t.Fatal("unexpected request payload")
		}
		headers := make(http.Header)
		contentType, body := "application/json", ""
		code := http.StatusOK
		switch message["method"] {
		case "initialize":
			if *status != 1 || request.Header.Get("MCP-Session-Id") != "" ||
				len(message["params"].(map[string]any)["capabilities"].(map[string]any)) != 0 {
				t.Fatal("unexpected handshake")
			}
			headers.Set("MCP-Session-Id", "fixture-session")
			body = `{"jsonrpc":"2.0","id":"test-call:initialize","result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}}`
		case "notifications/initialized":
			if *status != 2 || request.Header.Get("MCP-Session-Id") != "fixture-session" ||
				request.Header.Get("MCP-Protocol-Version") != "2025-06-18" {
				t.Fatal("unexpected session negotiation")
			}
			code = http.StatusAccepted
		case "tools/call":
			if *status != 3 || request.Header.Get("MCP-Session-Id") != "fixture-session" {
				t.Fatal("unexpected call session")
			}
			contentType, body = tool(message["params"].(map[string]any))
		default:
			t.Fatalf("unapproved MCP method: %s", message["method"])
		}
		headers.Set("Content-Type", contentType)
		return &http.Response{StatusCode: code, Header: headers, Request: request, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	return &http.Client{Transport: transport}
}

func TestGoogleDriveMCPProjectsBoundedMetadata(t *testing.T) {
	tests := []struct {
		name, operation, args, tool, remoteKey, remoteValue, body, want string
	}{
		{"search", driveMCPSearch, `{"name_contains":"budget' \\ Q4","page_size":2,"page_token":"opaque-cursor"}`,
			"search_files", "query", `title contains 'budget\' \\ Q4' and trashed = false`,
			`{"structuredContent":{"files":[{"id":"file_1","title":"Quarterly budget","owner":"private-metadata","contentSnippet":"discard-me","viewUrl":"https://ignore.invalid"}],"nextPageToken":"cursor-2"}}`,
			`{"files":[{"id":"file_1","title":"Quarterly budget"}],"nextPageToken":"cursor-2"}`},
		{"get", driveMCPGet, `{"file_id":"file_1"}`, "get_file_metadata", "fileId", "file_1",
			`{"content":[{"type":"text","text":"{\"id\":\"file_1\",\"title\":\"file with fixture-bearer\",\"mimeType\":\"application/pdf\",\"resourceUri\":\"mcp://ignore\"}"}]}`,
			`{"id":"file_1","title":"file with [REDACTED]","mimeType":"application/pdf"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			adapter := driveMCPFixture(t, &calls, func(params map[string]any) (string, string) {
				args := params["arguments"].(map[string]any)
				if params["name"] != tc.tool || args["excludeContentSnippets"] != true ||
					args[tc.remoteKey] != tc.remoteValue {
					t.Fatalf("unexpected bounded tool request: %v", params)
				}
				if tc.name == "search" && (args["pageSize"] != float64(2) || args["pageToken"] != "opaque-cursor") {
					t.Fatalf("unexpected paging: %v", args)
				}
				response := fmt.Sprintf(`{"jsonrpc":"2.0","id":"test-call:call","result":%s}`, tc.body)
				if tc.name == "search" {
					return "text/event-stream", ": keep-alive\r\nevent: message\r\ndata: " + response + "\r\n\r\n"
				}
				return "application/json", response
			})
			inv := driveMCPInvocation(t, adapter, tc.operation, tc.args)
			preview, err := adapter.Preview(inv)
			if err != nil || calls != 0 || !strings.HasSuffix(preview.Path, tc.tool) {
				t.Fatalf("unexpected preview or premature I/O: %v", err)
			}
			result, err := adapter.Invoke(context.Background(), inv)
			body, _ := json.Marshal(result.Data)
			if err != nil || calls != 3 || string(body) != tc.want {
				t.Fatalf("unexpected invocation: %s, %v, %d calls", body, err, calls)
			}
		})
	}
}

func TestGoogleDriveMCPRejectsConfirmationAndResponsesOutsideTheBoundRead(t *testing.T) {
	const response = `{"jsonrpc":"2.0","id":"test-call:call","result":{"structuredContent":{"id":"file_1","title":"document"}}}`
	const elicitation = `{"jsonrpc":"2.0","id":"confirmation","method":"elicitation/create","params":{"message":"Approve the action"}}`
	tests := []struct{ name, mime, body string }{
		{"confirmation", "application/json", elicitation},
		{"confirmation then response", "text/event-stream", "data: " + elicitation + "\n\ndata: " + response + "\n\n"},
		{"response then confirmation", "text/event-stream", "data: " + response + "\n\ndata: " + elicitation + "\n\n"},
		{"redirect event", "text/event-stream", "event: endpoint\ndata: https://outside.invalid/\n\n"},
		{"duplicate identity key", "application/json", `{"jsonrpc":"2.0","id":"test-call:call","result":{"structuredContent":{"id":"file_2","id":"file_1"}}}`},
		{"wrong file", "application/json", `{"jsonrpc":"2.0","id":"test-call:call","result":{"structuredContent":{"id":"file_2"}}}`},
		{"application error", "application/json", `{"jsonrpc":"2.0","id":"test-call:call","result":{"isError":true,"structuredContent":{"id":"file_1"}}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			adapter := driveMCPFixture(t, &calls, func(map[string]any) (string, string) {
				return tc.mime, tc.body
			})
			inv := driveMCPInvocation(t, adapter, driveMCPGet, `{"file_id":"file_1"}`)
			result, err := adapter.Invoke(context.Background(), inv)
			var providerErr *domain.ProviderError
			if !errors.As(err, &providerErr) || calls != 3 || result.Data != nil {
				t.Fatalf("unexpected completion or approval action: %v, %d calls", err, calls)
			}
		})
	}
}

func TestGoogleDriveMCPRejectsLegacyBindingAndDoesNotFollowRedirect(t *testing.T) {
	calls := 0
	adapter, err := NewGoogleDriveMCPAdapter(&http.Client{Transport: driveMCPTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.String() != GoogleDriveMCPEndpoint {
			t.Fatal("redirected request to an unbound endpoint")
		}
		header := make(http.Header)
		header.Set("Location", "https://drivemcp.googleapis.com/other")
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Header: header,
			Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	inv := driveMCPInvocation(t, adapter, driveMCPGet, `{"file_id":"file_1"}`)
	legacy := inv
	legacy.Connection.Provider = "google_drive"
	if _, err := adapter.Invoke(context.Background(), legacy); !errors.Is(err, domain.ErrDenied) || calls != 0 {
		t.Fatalf("legacy grant reused: %v", err)
	}
	broad := inv
	broad.Connection.Scopes = []string{oauth.GoogleDriveMCPReadOnlyScope, "https://www.googleapis.com/auth/drive"}
	if _, err := adapter.Invoke(context.Background(), broad); !errors.Is(err, domain.ErrDenied) || calls != 0 {
		t.Fatalf("broader grant admitted: %v", err)
	}
	unbound := inv
	unbound.Arguments = json.RawMessage(`{"file_id":"file_1","url":"https://outside.invalid"}`)
	if _, err := adapter.Invoke(context.Background(), unbound); !errors.Is(err, domain.ErrInvalidArguments) || calls != 0 {
		t.Fatalf("generic destination admitted: %v", err)
	}
	_, err = adapter.Invoke(context.Background(), inv)
	var providerErr *domain.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Kind != "provider_redirect_error" || calls != 1 {
		t.Fatalf("redirect followed or incorrectly classified: %v, %d calls", err, calls)
	}
}
