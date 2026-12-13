//go:build darwin || linux

package central

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

type workspaceInteractiveFixture struct {
	catalog, provider, host, operation, tool string
	local, changed, wire, response, expected string
	scopes                                   []string
	calls, discovery, starts, decisions      atomic.Int32
}

func (f *workspaceInteractiveFixture) roundTrip(req *http.Request) (*http.Response, error) {
	f.calls.Add(1)
	self := req.URL.String() == "https://"+f.host+"/mcp/v1self"
	if (!self && req.URL.String() != "https://"+f.host+"/mcp/v1") || req.Method != http.MethodPost ||
		req.Header.Get("Authorization") != "Bearer WORKSPACE-FIXTURE-ACCESS" || req.Header.Get("Cookie") != "" ||
		req.Header.Get("MCP-Session-Id") != "" {
		return nil, fmt.Errorf("unexpected Google fixture destination or credential")
	}
	var rpc struct {
		ID     string
		Method string
		Params struct {
			Name           string                     `json:"name"`
			Arguments      json.RawMessage            `json:"arguments"`
			RequestState   string                     `json:"requestState"`
			InputResponses map[string]json.RawMessage `json:"inputResponses"`
			Meta           map[string]json.RawMessage `json:"_meta"`
		}
	}
	if err := json.NewDecoder(req.Body).Decode(&rpc); err != nil {
		return nil, err
	}
	var result string
	switch {
	case self && rpc.Method == "initialize":
		result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
	case self && rpc.Method == "notifications/initialized":
		return googleQualificationResponse(req, http.StatusAccepted, ""), nil
	case self && rpc.Method == "tools/call":
		if rpc.Params.Name != f.tool || string(rpc.Params.Arguments) != f.wire || rpc.Params.RequestState != "" ||
			len(rpc.Params.InputResponses) != 0 || len(rpc.Params.Meta) != 0 {
			return nil, fmt.Errorf("legacy request changed")
		}
		result = `{"structuredContent":` + f.response + `}`
	case !self:
		if req.Header.Get("MCP-Protocol-Version") != "2026-07-28" ||
			string(rpc.Params.Meta["io.modelcontextprotocol/protocolVersion"]) != `"2026-07-28"` ||
			string(rpc.Params.Meta["io.modelcontextprotocol/clientCapabilities"]) != `{"elicitation":{"form":{}}}` {
			return nil, fmt.Errorf("unexpected stateless capability")
		}
		switch rpc.Method {
		case "server/discover":
			f.discovery.Add(1)
			result = `{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`
		case "tools/call":
			if rpc.Params.Name != f.tool || string(rpc.Params.Arguments) != f.wire {
				return nil, fmt.Errorf("typed arguments changed")
			}
			if before, start := strings.CutSuffix(rpc.ID, ":call"); start && rpc.Params.RequestState == "" && len(rpc.Params.InputResponses) == 0 {
				f.starts.Add(1)
				result = fmt.Sprintf(`{"resultType":"input_required","requestState":%q,"inputRequests":{"approval_choice":{"method":"elicitation/create","params":{"mode":"form","message":"Synthetic read","requestedSchema":{"type":"object","required":["approval_choice"],"properties":{"approval_choice":{"type":"string","title":"Allow the read?","enum":["ALLOW_ONCE","ALLOW_RESOURCE_ALWAYS","DENY_ONCE"],"enumNames":["Allow once","Always","Do not allow"]}}}}}}}`, "opaque-workspace-state-"+before)
			} else if before, decision := strings.CutSuffix(rpc.ID, ":decision"); decision &&
				rpc.Params.RequestState == "opaque-workspace-state-"+before && len(rpc.Params.InputResponses) == 1 {
				switch string(rpc.Params.InputResponses["approval_choice"]) {
				case `{"action":"accept","content":{"approval_choice":"ALLOW_ONCE"}}`:
					f.decisions.Add(1)
					result = `{"resultType":"complete","structuredContent":` + f.response + `}`
				case `{"action":"accept","content":{"approval_choice":"DENY_ONCE"}}`:
					f.decisions.Add(1)
					result = `{"resultType":"complete","isError":true}`
				default:
					return nil, fmt.Errorf("unrecognized decision")
				}
			} else {
				return nil, fmt.Errorf("call lacked the expected paused/decision binding")
			}
		default:
			return nil, fmt.Errorf("unexpected stateless method")
		}
	default:
		return nil, fmt.Errorf("unexpected self-mode method")
	}
	return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"result":%s}`, rpc.ID, result)), nil
}

func TestCentralWorkspaceInteractiveOAuthReads(t *testing.T) {
	for _, spec := range []*workspaceInteractiveFixture{
		{catalog: "google-sheets-mcp", provider: oauth.GoogleSheetsMCPProvider, host: "sheetsmcp.googleapis.com",
			operation: "files.google_sheets_mcp.values.get", tool: "get_values", local: `{"spreadsheet_id":"fixture_sheet","range":"A1"}`,
			changed: `{"spreadsheet_id":"other_sheet","range":"A1"}`, wire: `{"range":"A1","spreadsheetId":"fixture_sheet"}`,
			response: `{"range":"A1","values":[["fixture"]],"link":"https://discard.invalid"}`,
			expected: `{"range":"A1","values":[["fixture"]]}`, scopes: []string{oauth.GoogleSheetsMCPReadOnlyScope}},
		{catalog: "google-tasks-mcp", provider: oauth.GoogleTasksMCPProvider, host: "tasksmcp.googleapis.com",
			operation: "files.google_tasks_mcp.tasks.list", tool: "list_tasks", local: `{"task_list_id":"list_1","page_size":3}`,
			changed: `{"task_list_id":"other_list","page_size":3}`, wire: `{"filter":{"taskListId":"list_1"},"pageSize":3}`,
			response: `{"tasks":[{"id":"task_1","taskListId":"list_1","title":"fixture","link":"https://discard.invalid"}]}`,
			expected: `{"tasks":[{"id":"task_1","taskListId":"list_1","title":"fixture"}]}`, scopes: []string{oauth.GoogleTasksMCPReadOnlyScope}},
		{catalog: "google-calendar-mcp", provider: oauth.GoogleCalendarMCPProvider, host: "calendarmcp.googleapis.com",
			operation: "files.google_calendar_mcp.events.list", tool: "list_events", local: `{"calendar_id":"fixture@example.test","page_size":2}`,
			changed: `{"calendar_id":"other@example.test","page_size":2}`, wire: `{"calendarId":"fixture@example.test","pageSize":2}`,
			response: `{"events":[{"id":"event-1","summary":"fixture","description":"discard"}]}`,
			expected: `{"events":[{"id":"event-1","summary":"fixture"}]}`,
			scopes:   []string{oauth.GoogleCalendarListScope, oauth.GoogleCalendarEventsReadOnlyScope}},
	} {
		t.Run(spec.catalog, func(t *testing.T) {
			qualifyWorkspaceInteractiveRead(t, spec)
		})
	}
}

func qualifyWorkspaceInteractiveRead(t *testing.T, spec *workspaceInteractiveFixture) {
	t.Helper()
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		path := filepath.Join(root, "workspace-fixture-secret")
		if err := os.WriteFile(path, []byte("synthetic-workspace-app-secret"), 0600); err != nil {
			t.Fatal(err)
		}
		return oauth.Provider{ID: spec.provider, AppID: "workspace-fixture-app", ClientID: "workspace-fixture-client", SecretFile: path,
			AuthorizationURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
			RedirectURI: base + "/v1/oauth/" + spec.provider + "/callback", PKCE: true, Scopes: spec.scopes}
	})
	ctx := t.Context()
	scope := strings.Join(spec.scopes, " ")
	var exchanges atomic.Int32
	oauthProvider := f.config.Auth.Providers[spec.provider]
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != oauthProvider.TokenURL || req.Method != http.MethodPost || req.ParseForm() != nil ||
			req.Form.Get("grant_type") != "authorization_code" || req.Form.Get("client_id") != oauthProvider.ClientID ||
			req.Form.Get("client_secret") != "synthetic-workspace-app-secret" || req.Form.Get("code") != "fixture-code" ||
			req.Form.Get("code_verifier") == "" || req.Form.Get("redirect_uri") != oauthProvider.RedirectURI {
			return nil, fmt.Errorf("unexpected Workspace OAuth exchange")
		}
		exchanges.Add(1)
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"access_token":"WORKSPACE-FIXTURE-ACCESS","refresh_token":"WORKSPACE-FIXTURE-REFRESH","expires_in":3600,"token_type":"Bearer","scope":%q}`, scope)), nil
	})}
	newRuntime := func() *connectors.Runtime {
		runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(spec.roundTrip)})
		if err != nil {
			t.Fatal(err)
		}
		return runtime
	}
	runtime := newRuntime()
	if !runtime.SupportsElicitation(spec.provider) || runtime.SupportsElicitation(oauth.GoogleGmailMCPProvider) ||
		runtime.SupportsElicitation(oauth.GoogleDriveMCPProvider) {
		t.Fatal("interactive admission exceeded the three reviewed Workspace profiles")
	}
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, nil, f.config.Auth.Providers)...)
	rule := f.rule
	rule.ID, rule.CatalogID, rule.Revision = "workspace-form-fixture", spec.catalog, 3
	rule.ExpiresAt = f.now().Add(time.Minute)
	f.config.Executor = runtime
	f.config.Qualifications = []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	before := registry.Snapshot(f.now())
	private, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, spec.catalog)
	if err != nil || len(private.Connectors) != 1 {
		t.Fatalf("private registration unavailable: %v", err)
	}
	descriptor := private.Connectors[0]
	connection, err := f.client.Create(ctx, CreateRequest{CatalogID: spec.catalog, ContractSHA256: descriptor.ContractSHA256,
		Recipient: rule.Recipient, QualificationID: rule.ID, Operations: []string{spec.operation}})
	if err != nil || connection.Status != "pending" {
		t.Fatalf("private OAuth start failed: %v", err)
	}
	f.approveProvider(t, connection, oauthProvider, scope)
	connection, err = f.client.Connection(ctx, connection.ID, rule.Recipient)
	if err != nil || connection.Status != "connected" || exchanges.Load() != 1 {
		t.Fatalf("private OAuth setup failed: %v", err)
	}
	input := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256,
		GrantRevision: connection.GrantRevision, InvocationID: "legacy", Operation: spec.operation, Arguments: json.RawMessage(spec.local)}
	if result, err := f.client.Invoke(ctx, connection.ID, input); err != nil || !workspaceResultMatches(result, spec.expected) ||
		spec.discovery.Load() != 0 || spec.decisions.Load() != 0 {
		t.Fatalf("legacy self-mode changed: %v", err)
	}
	input.InvocationID, input.Elicitation = "fixture-read", ElicitationFormV1
	paused, err := f.client.Invoke(ctx, connection.ID, input)
	if err != nil || paused.Status != "pending" || paused.Elicitation == nil || paused.ResultAvailable ||
		spec.discovery.Load() != 1 || spec.starts.Load() != 1 || spec.decisions.Load() != 0 {
		t.Fatalf("Workspace read did not stop for the user's choice: %v", err)
	}
	form := paused.Elicitation
	if len(form.Options) != 2 || form.Options[0].ID != "allow-once" || !form.Options[0].Allows ||
		form.Options[1].ID != "deny-once" || form.Options[1].Allows {
		t.Fatal("unexpected Workspace choice projection")
	}
	wireResult, _ := json.Marshal(paused)
	if bytes.Contains(wireResult, []byte("opaque-workspace-state")) || bytes.Contains(wireResult, []byte("Always")) {
		t.Fatal("opaque state or persistent choice crossed the host boundary")
	}

	state, err := f.vault.View()
	if err != nil {
		t.Fatal(err)
	}
	record := state.Connections[connection.ID]
	wantScopes, actualScopes := slices.Clone(spec.scopes), slices.Clone(record.Binding.Scopes)
	slices.Sort(wantScopes)
	slices.Sort(actualScopes)
	if !slices.Equal(actualScopes, wantScopes) {
		t.Fatal("fixture did not install the exact reviewed scopes")
	}
	key := elicitationPrefix + connection.ID + ":" + input.InvocationID
	var pending pendingElicitation
	if !strict(state.Extensions[key], &pending) {
		t.Fatal("opaque state was not stored durably")
	}
	var operationIndex int
	for index, operation := range descriptor.Operations {
		if operation.Name == spec.operation {
			operationIndex = index
			break
		}
	}
	call, err := f.backend.Load().executionCall(record, descriptor, descriptor.Operations[operationIndex], input, state)
	if err != nil {
		t.Fatal(err)
	}
	calls := spec.calls.Load()
	allow := ElicitationDecision{Action: ElicitationAccept, OptionID: "allow-once"}
	for label, change := range map[string]func(*connectors.Call){
		"resource": func(call *connectors.Call) { call.Arguments = json.RawMessage(spec.changed) },
		"actor":    func(call *connectors.Call) { call.Binding.Principal.ActorID = "different-actor" },
		"scope": func(call *connectors.Call) {
			call.Binding.Connection.Scopes = append(slices.Clone(call.Binding.Connection.Scopes), "unreviewed-scope")
		},
	} {
		mutated := call
		change(&mutated)
		if _, err := runtime.ResumeInteractive(ctx, mutated, pending.State, allow); err == nil || spec.calls.Load() != calls {
			t.Fatalf("replacement %s reached Google through the existing continuation", label)
		}
	}
	request := DecideElicitationRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256,
		GrantRevision: connection.GrantRevision, ElicitationID: form.ID, Decision: allow}
	path := "/v1/execution/connections/" + connection.ID + "/invocations/" + input.InvocationID + "/decision"
	for _, field := range []string{"arguments", "scope", "resource", "credential", "request_state"} {
		injected := map[string]any{"recipient": request.Recipient, "contract_sha256": request.ContractSHA256,
			"grant_revision": request.GrantRevision, "elicitation_id": request.ElicitationID, "decision": request.Decision, field: "fixture-injection"}
		var result InvocationResult
		if err := f.client.call(ctx, http.MethodPost, path, injected, &result, true); err == nil || spec.calls.Load() != calls {
			t.Fatalf("forged %s entered the Workspace wire path", field)
		}
	}

	vaultPath := f.vault.path
	if err := f.vault.Close(); err != nil {
		t.Fatal(err)
	}
	f.vault = vaultTestOpen(t, vaultPath)
	f.config.Executor = newRuntime()
	f.replace(t, &f.rule, registry)
	done, err := f.client.DecideElicitation(ctx, connection.ID, input.InvocationID, request)
	if err != nil || !workspaceResultMatches(done, spec.expected) || spec.discovery.Load() != 1 ||
		spec.starts.Load() != 1 || spec.decisions.Load() != 1 {
		t.Fatalf("Workspace decision failed after reopening the vault and replacing the runtime: %v", err)
	}
	if _, err := f.client.DecideElicitation(ctx, connection.ID, input.InvocationID, request); err == nil || spec.calls.Load() != calls+1 {
		t.Fatal("decision replay reached Google")
	}
	input.InvocationID = "fixture-denial"
	paused, err = f.client.Invoke(ctx, connection.ID, input)
	if err != nil || paused.Elicitation == nil {
		t.Fatal("denial fixture did not pause")
	}
	request.ElicitationID = paused.Elicitation.ID
	request.Decision.OptionID = "deny-once"
	if result, err := f.client.DecideElicitation(ctx, connection.ID, input.InvocationID, request); err != nil ||
		result.Status != "failed" || result.ResultAvailable || spec.decisions.Load() != 2 || exchanges.Load() != 1 {
		t.Fatalf("explicit denial did not close the Workspace request: %v", err)
	}
	input.InvocationID = "fixture-disconnect"
	paused, err = f.client.Invoke(ctx, connection.ID, input)
	if err != nil || paused.Elicitation == nil {
		t.Fatalf("disconnect fixture did not pause: %v", err)
	}
	request.ElicitationID, request.Decision = paused.Elicitation.ID, allow
	calls = spec.calls.Load()
	if disconnected, err := f.client.Disconnect(ctx, connection.ID, rule.Recipient); err != nil || disconnected.Status != "disconnected" {
		t.Fatalf("fixture disconnect failed: %v", err)
	}
	if _, err := f.client.DecideElicitation(ctx, connection.ID, input.InvocationID, request); err == nil || spec.calls.Load() != calls {
		t.Fatal("a disconnected grant resumed at Google")
	}
	after := registry.Snapshot(f.now())
	if !bytes.Equal(before.Payload, after.Payload) || before.Signature != after.Signature {
		t.Fatal("interactive execution mutated public discovery")
	}
}

func workspaceResultMatches(result InvocationResult, expected string) bool {
	if result.Status != "succeeded" || !result.ResultAvailable || result.Result == nil || result.Elicitation != nil {
		return false
	}
	data, err := json.Marshal(result.Result.Data)
	return err == nil && string(data) == expected
}
