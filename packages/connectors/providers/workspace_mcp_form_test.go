package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const fixtureWorkspaceState = "opaque <state>\nwith \"quotes\""

type workspaceFormFixtureRequest struct {
	ID     string
	Method string
	Params struct {
		Name           string          `json:"name"`
		Arguments      json.RawMessage `json:"arguments"`
		RequestState   string          `json:"requestState"`
		InputResponses map[string]struct {
			Action  string
			Content map[string]string
		} `json:"inputResponses"`
		Meta map[string]any `json:"_meta"`
	}
}

const workspaceFormFixtureBody = `{
 "resultType":"input_required",
 "requestState":%s,
 "inputRequests":{"approval_choice":{"method":"elicitation/create",
   "params":{"mode":"form","message":"Review fixture-bearer","requestedSchema":{
    "type":"object","required":["approval_choice"],
    "properties":{"approval_choice":{"type":"string","title":"Allow the read?",
    "enum":["ALLOW_ONCE","ALLOW_TOOL_ALWAYS","DENY_ONCE"],
    "enumNames":["Allow once","Always allow","Don't allow"]}}}}}}}`

func formFixtureResult() string {
	state, _ := json.Marshal(fixtureWorkspaceState)
	return fmt.Sprintf(workspaceFormFixtureBody, state)
}

func formFixtureRPC(id, result string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"result":%s}`, id, result)
}

func formFixtureSSE(message string) string {
	return "data: " + strings.ReplaceAll(message, "\n", "\ndata: ") + "\n\n"
}

func googleWorkspaceFormFixture(t *testing.T, handle func(workspaceFormFixtureRequest) (int, string, string, error)) *workspaceMCPFormClient {
	t.Helper()
	return googleWorkspaceFormFixtureFor(t, oauth.GoogleDriveMCPProvider, "https://drivemcp.googleapis.com/mcp/v1", handle)
}

func googleWorkspaceFormFixtureFor(t *testing.T, provider, endpoint string, handle func(workspaceFormFixtureRequest) (int, string, string, error)) *workspaceMCPFormClient {
	t.Helper()
	doer := &http.Client{Transport: driveMCPTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.String() != endpoint ||
			request.Method != http.MethodPost ||
			request.Header.Get("Authorization") != "Bearer fixture-bearer" ||
			request.Header.Get("Accept") != "application/json, text/event-stream" ||
			request.Header.Get("Content-Type") != "application/json" ||
			request.Header.Get("MCP-Protocol-Version") != "2026-07-28" ||
			request.Header.Get("MCP-Session-Id") != "" || request.Header.Get("Cookie") != "" {
			t.Error("unexpected stateless request binding")
			return nil, errors.New("unexpected request binding")
		}
		var message workspaceFormFixtureRequest
		if json.NewDecoder(request.Body).Decode(&message) != nil {
			t.Error("invalid JSON-RPC request")
			return nil, errors.New("invalid JSON-RPC request")
		}
		meta := message.Params.Meta
		info, _ := meta["io.modelcontextprotocol/clientInfo"].(map[string]any)
		caps, _ := meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any)
		elicitation, _ := caps["elicitation"].(map[string]any)
		_, form := elicitation["form"].(map[string]any)
		if len(meta) != 3 || meta["io.modelcontextprotocol/protocolVersion"] != "2026-07-28" ||
			info["name"] != "OpenAgent" || !form || len(elicitation) != 1 {
			t.Error("unexpected stateless capability metadata")
			return nil, errors.New("unexpected capability metadata")
		}
		if message.Method == "server/discover" {
			body := formFixtureRPC(message.ID, `{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Request: request, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		if message.Method != "tools/call" {
			t.Errorf("unexpected method %q", message.Method)
			return nil, errors.New("unexpected method")
		}
		status, contentType, body, err := handle(message)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}},
			Request: request, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	credential, err := domain.NewCredential(domain.CredentialOAuth2Bearer, "fixture-bearer", "Authorization", "Bearer", "fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := newWorkspaceMCPFormClient(provider, doer, credential)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestWorkspaceMCPFormResumesOnlyOnceWithFrozenArguments(t *testing.T) {
	var firstArguments json.RawMessage
	var retries atomic.Int32
	client := googleWorkspaceFormFixture(t, func(request workspaceFormFixtureRequest) (int, string, string, error) {
		if request.Params.Name != "search_files" {
			t.Error("wrong typed tool")
		}
		switch request.ID {
		case "read:call":
			if request.Params.RequestState != "" || len(request.Params.InputResponses) != 0 {
				t.Error("initial call already included a decision")
			}
			firstArguments = request.Params.Arguments
			return http.StatusOK, "text/event-stream",
				"event: message\n" + formFixtureSSE(formFixtureRPC(request.ID, formFixtureResult())), nil
		case "read:decision":
			retries.Add(1)
			selection := request.Params.InputResponses[workspaceMCPChoice]
			if request.Params.RequestState != fixtureWorkspaceState || !bytes.Equal(firstArguments, request.Params.Arguments) ||
				len(request.Params.InputResponses) != 1 || selection.Action != "accept" ||
				selection.Content[workspaceMCPChoice] != "ALLOW_ONCE" {
				t.Error("retry changed its call, state or approved decision")
			}
			return http.StatusOK, "application/json", formFixtureRPC(request.ID,
				`{"resultType":"complete","structuredContent":{"value":"fixture-bearer"}}`), nil
		default:
			t.Error("unexpected request identifier")
			return 0, "", "", errors.New("unexpected request")
		}
	})
	arguments := map[string]any{"query": "name contains 'fixture'"}
	initial, err := client.invoke(context.Background(), "read", "search_files", arguments)
	if err != nil || initial.challenge == nil || initial.data != nil || retries.Load() != 0 {
		t.Fatalf("initial call did not pause: %v", err)
	}
	if initial.challenge.prompt.message != "Review [REDACTED]" || initial.challenge.prompt.question != "Allow the read?" ||
		len(initial.challenge.prompt.options) != 2 {
		t.Fatal("unexpected decision presentation")
	}
	arguments["query"] = "different query"
	if _, err := client.resume(context.Background(), initial.challenge, "ALLOW_TOOL_ALWAYS"); !errors.Is(err, domain.ErrDenied) {
		t.Fatal("persistent choice was accepted")
	}
	other := *client
	if _, err := other.resume(context.Background(), initial.challenge, workspaceMCPAllowOnce); !errors.Is(err, domain.ErrDenied) {
		t.Fatal("a second client instance accepted the challenge")
	}
	var wg sync.WaitGroup
	var successes atomic.Int32
	for range 2 {
		wg.Go(func() {
			result, err := client.resume(context.Background(), initial.challenge, workspaceMCPAllowOnce)
			if err != nil {
				if !errors.Is(err, domain.ErrDenied) {
					t.Errorf("unexpected retry error: %v", err)
				}
				return
			}
			if object, _ := result.(map[string]any); object["value"] != "[REDACTED]" {
				t.Error("provider credential escaped the result projection")
			}
			successes.Add(1)
		})
	}
	wg.Wait()
	if retries.Load() != 1 || successes.Load() != 1 {
		t.Fatal("one user decision did not produce exactly one network retry")
	}
}

func TestWorkspaceMCPFormRejectsUnexpectedInteraction(t *testing.T) {
	for _, fixture := range []struct {
		name string
		edit func(string) string
		sse  bool
	}{
		{"url mode", func(raw string) string { return strings.Replace(raw, `"mode":"form"`, `"mode":"url"`, 1) }, false},
		{"case variant field", func(raw string) string { return strings.Replace(raw, `"mode":"form"`, `"mode":"url","MODE":"form"`, 1) }, false},
		{"unexpected schema field", func(raw string) string {
			return strings.Replace(raw, `"title":"Allow`, `"format":"password","title":"Allow`, 1)
		}, false},
		{"unknown decision", func(raw string) string { return strings.Replace(raw, "ALLOW_TOOL_ALWAYS", "ALLOW_UNKNOWN", 1) }, false},
		{"second input", func(raw string) string {
			return strings.Replace(raw, `"inputRequests":{`, `"inputRequests":{"extra":{"method":"sampling/createMessage"},`, 1)
		}, false},
		{"duplicate state", func(raw string) string {
			return strings.Replace(raw, `"requestState":`, `"requestState":"wrong","requestState":`, 1)
		}, false},
		{"credential in state", func(raw string) string { return strings.Replace(raw, "opaque ", "fixture-bearer ", 1) }, false},
		{"standalone request", func(string) string {
			return formFixtureSSE(`{"jsonrpc":"2.0","id":"read:call","method":"elicitation/create","params":{}}`)
		}, true},
		{"extra frame", func(raw string) string {
			return formFixtureSSE(formFixtureRPC("read:call", raw)) +
				formFixtureSSE(formFixtureRPC("read:call", `{"resultType":"complete","structuredContent":{}}`))
		}, true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			calls := 0
			client := googleWorkspaceFormFixture(t, func(request workspaceFormFixtureRequest) (int, string, string, error) {
				calls++
				raw := fixture.edit(formFixtureResult())
				if fixture.sse {
					return http.StatusOK, "text/event-stream", raw, nil
				}
				return http.StatusOK, "application/json", formFixtureRPC(request.ID, raw), nil
			})
			outcome, err := client.invoke(t.Context(), "read", "search_files", map[string]any{})
			if err == nil || outcome.challenge != nil || outcome.data != nil || calls != 1 {
				t.Fatal("unexpected interaction caused a continuation or retry")
			}
		})
	}
}

func TestWorkspaceMCPFormDenialNeverReturnsToolData(t *testing.T) {
	for _, decision := range []workspaceMCPFormDecision{workspaceMCPDenyOnce, workspaceMCPDecline, workspaceMCPCancel} {
		t.Run(string(decision), func(t *testing.T) {
			client := googleWorkspaceFormFixture(t, func(request workspaceFormFixtureRequest) (int, string, string, error) {
				result := formFixtureResult()
				if request.ID == "read:decision" {
					response := request.Params.InputResponses[workspaceMCPChoice]
					if decision == workspaceMCPDenyOnce && (response.Action != "accept" || response.Content[workspaceMCPChoice] != "DENY_ONCE") ||
						decision != workspaceMCPDenyOnce && (response.Action != string(decision) || response.Content != nil) {
						t.Error("invalid negative decision wire")
					}
					result = `{"resultType":"complete","isError":true,"content":[{"type":"text","text":"Private provider error"}]}`
				}
				return http.StatusOK, "application/json", formFixtureRPC(request.ID, result), nil
			})
			initial, err := client.invoke(t.Context(), "read", "search_files", map[string]any{})
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.resume(t.Context(), initial.challenge, decision)
			var providerErr *domain.ProviderError
			if result != nil || !errors.As(err, &providerErr) || providerErr.Kind != "provider_confirmation_denied" {
				t.Fatal("negative decision returned data or the wrong status")
			}
		})
	}
}

func TestWorkspaceMCPFormDoesNotRetryUnknownOutcome(t *testing.T) {
	var retries int
	client := googleWorkspaceFormFixture(t, func(request workspaceFormFixtureRequest) (int, string, string, error) {
		if request.ID == "read:decision" {
			retries++
			return 0, "", "", errors.New("lost response")
		}
		return http.StatusOK, "application/json", formFixtureRPC(request.ID, formFixtureResult()), nil
	})
	initial, err := client.invoke(t.Context(), "read", "search_files", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	originalExpiry := initial.challenge.expires
	initial.challenge.expires = time.Now().Add(-time.Second)
	if _, err := client.resume(t.Context(), initial.challenge, workspaceMCPAllowOnce); !errors.Is(err, domain.ErrDenied) || retries != 0 {
		t.Fatal("expired challenge reached the provider")
	}
	initial.challenge.expires = originalExpiry
	if _, err := client.resume(t.Context(), initial.challenge, workspaceMCPAllowOnce); err == nil {
		t.Fatal("lost response was treated as success")
	}
	if _, err := client.resume(t.Context(), initial.challenge, workspaceMCPAllowOnce); !errors.Is(err, domain.ErrDenied) || retries != 1 {
		t.Fatal("uncertain outcome triggered a replay")
	}
}

func TestWorkspaceMCPFormRequiresCompatibleDiscovery(t *testing.T) {
	client := googleWorkspaceFormFixture(t, func(workspaceFormFixtureRequest) (int, string, string, error) {
		t.Fatal("tool invoked without compatible discovery")
		return 0, "", "", nil
	})
	requests := 0
	client.transport.doer.(*http.Client).Transport = driveMCPTestTransport(func(request *http.Request) (*http.Response, error) {
		requests++
		var message workspaceFormFixtureRequest
		if err := json.NewDecoder(request.Body).Decode(&message); err != nil || message.Method != "server/discover" {
			t.Fatal("tool invoked without compatible discovery")
		}
		body := formFixtureRPC(message.ID, `{"resultType":"complete","supportedVersions":["2025-06-18"],"capabilities":{"tools":{}}}`)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Request: request, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	result, err := client.invoke(t.Context(), "read", "search_files", map[string]any{})
	var providerErr *domain.ProviderError
	if result.challenge != nil || result.data != nil || !errors.As(err, &providerErr) ||
		providerErr.Kind != "provider_mcp_version_unsupported" || requests != 1 {
		t.Fatal("incompatible discovery reached tools/call or fallback")
	}
}

func TestWorkspaceMCPFormOnlyRequiresADecisionWhenChallenged(t *testing.T) {
	calls := 0
	client := googleWorkspaceFormFixture(t, func(request workspaceFormFixtureRequest) (int, string, string, error) {
		calls++
		result := `{"resultType":"complete","structuredContent":{"files":[]}}`
		if request.ID != "direct:call" {
			result = formFixtureResult()
		}
		return http.StatusOK, "application/json", formFixtureRPC(request.ID, result), nil
	})
	direct, err := client.invoke(t.Context(), "direct", "search_files", map[string]any{})
	if err != nil || direct.challenge != nil || direct.data == nil || calls != 1 {
		t.Fatal("direct completion requested another wire round")
	}
	initial, err := client.invoke(t.Context(), "read", "search_files", map[string]any{})
	if err != nil || initial.challenge == nil || calls != 2 {
		t.Fatal("first challenge did not pause")
	}
	if data, err := client.resume(t.Context(), initial.challenge, workspaceMCPAllowOnce); data != nil || err == nil || calls != 3 {
		t.Fatal("second challenge escaped the one-decision limit")
	}
	if _, err := client.resume(t.Context(), initial.challenge, workspaceMCPAllowOnce); !errors.Is(err, domain.ErrDenied) || calls != 3 {
		t.Fatal("second challenge reopened a consumed decision")
	}
}

func TestWorkspaceMCPFormRejectsCompatibilityAndAdminErrors(t *testing.T) {
	for _, fixture := range []struct {
		wire string
		code int
		kind string
	}{
		{`{"jsonrpc":"2.0","id":"read:call","error":{"code":-32021,"message":"private"}}`, 400, "provider_confirmation_unsupported"},
		{`{"jsonrpc":"2.0","id":"read:call","error":{"code":-32022,"message":"private"}}`, 400, "provider_mcp_version_unsupported"},
		{formFixtureRPC("read:call", `{"resultType":"complete","isError":true,"_meta":{"google.com/error":{"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","domain":"mcp.googleapis.com","reason":"AdminPolicyBlock"}]}}}`),
			http.StatusOK, "provider_admin_policy_block"},
	} {
		t.Run(fixture.kind, func(t *testing.T) {
			calls := 0
			client := googleWorkspaceFormFixture(t, func(workspaceFormFixtureRequest) (int, string, string, error) {
				calls++
				return fixture.code, "application/json", fixture.wire, nil
			})
			result, err := client.invoke(t.Context(), "read", "search_files", map[string]any{})
			var providerErr *domain.ProviderError
			if result.challenge != nil || result.data != nil || !errors.As(err, &providerErr) || providerErr.Kind != fixture.kind || calls != 1 {
				t.Fatal("provider policy or compatibility failure triggered fallback")
			}
		})
	}
}
