package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	googleSheetsMCPEndpoint = "https://sheetsmcp.googleapis.com/mcp/v1self"
	googleTasksMCPEndpoint  = "https://tasksmcp.googleapis.com/mcp/v1self"
	googleSheetsMCPValues   = "files.google_sheets_mcp.values.get"
	googleTasksMCPLists     = "files.google_tasks_mcp.task_lists.list"
	googleTasksMCPTasks     = "files.google_tasks_mcp.tasks.list"
)

var errWorkspaceMCPReadResult = errors.New("invalid MCP read result")

type workspaceMCPReadTool struct {
	operation domain.Operation
	remote    string
	compile   func(map[string]any, domain.Connection) (workspaceMCPReadCall, error)
}

type workspaceMCPReadCall struct {
	args    map[string]any
	project func(any) (any, error)
}

type oauthMCPReadAdapter struct {
	provider, scope, endpoint, path string
	initialProtocol                 string
	doer                            HTTPDoer
	tools                           []workspaceMCPReadTool
}

type googleWorkspaceMCPReadAdapter struct{ *oauthMCPReadAdapter }

func newGoogleWorkspaceMCPReadAdapter(provider string, doer HTTPDoer) (*googleWorkspaceMCPReadAdapter, error) {
	if doer == nil {
		return nil, errors.New("Google Workspace MCP transport is required")
	}
	a := &oauthMCPReadAdapter{provider: provider, path: "/mcp/v1self", doer: doer}
	switch provider {
	case oauth.GoogleSheetsMCPProvider:
		a.scope, a.endpoint = oauth.GoogleSheetsMCPReadOnlyScope, googleSheetsMCPEndpoint
		a.tools = a.sheetsTools()
	case oauth.GoogleTasksMCPProvider:
		a.scope, a.endpoint = oauth.GoogleTasksMCPReadOnlyScope, googleTasksMCPEndpoint
		a.tools = a.tasksTools()
	default:
		return nil, domain.ErrUnsupported
	}
	return &googleWorkspaceMCPReadAdapter{a}, nil
}

func (a *oauthMCPReadAdapter) Provider() string            { return a.provider }
func (*oauthMCPReadAdapter) Capability() domain.Capability { return domain.Files }

func (a *oauthMCPReadAdapter) Operations() []domain.Operation {
	operations := make([]domain.Operation, 0, len(a.tools))
	for _, tool := range a.tools {
		operation := tool.operation
		operation.InputSchema = append(json.RawMessage(nil), operation.InputSchema...)
		operation.RequiredScopes = append([]string(nil), operation.RequiredScopes...)
		operations = append(operations, operation)
	}
	return operations
}

func (a *oauthMCPReadAdapter) tool(name, remote, description string, required []string, properties map[string]any, compile func(map[string]any, domain.Connection) (workspaceMCPReadCall, error)) workspaceMCPReadTool {
	properties["connection_id"] = map[string]any{"type": "string"}
	properties["provider"] = map[string]any{"type": "string", "enum": []string{a.provider}}
	schema := map[string]any{"type": "object", "additionalProperties": false, "properties": properties}
	if len(required) != 0 {
		schema["required"] = required
	}
	data, _ := json.Marshal(schema)
	return workspaceMCPReadTool{remote: remote, compile: compile, operation: domain.Operation{
		Name: name, Description: description, Provider: a.provider, Capability: domain.Files,
		Risk: domain.RiskRead, Mode: domain.OperationTyped, InputSchema: data,
		RequiredScopes: []string{a.scope}, Retry: domain.RetryPolicy{MaxAttempts: 1},
		Preview: domain.ActionPreview{Method: http.MethodPost, Path: a.path + "#tools/call:" + remote, Summary: description},
	}}
}

func (a *oauthMCPReadAdapter) compile(inv domain.Invocation) (workspaceMCPReadTool, workspaceMCPReadCall, error) {
	scopes := inv.Connection.Scopes
	if inv.Connection.Provider != a.provider || inv.Operation.Provider != a.provider ||
		inv.Operation.Capability != domain.Files || inv.Operation.Mode != domain.OperationTyped ||
		inv.Operation.Risk != domain.RiskRead || inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil ||
		len(scopes) != 1 || scopes[0] != a.scope {
		return workspaceMCPReadTool{}, workspaceMCPReadCall{}, domain.ErrDenied
	}
	decoded, err := decodeUniqueMCPJSON(inv.Arguments, workspaceMCPMaxRequest)
	args, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return workspaceMCPReadTool{}, workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	if id, present := args["connection_id"]; present && id != inv.Connection.ID {
		return workspaceMCPReadTool{}, workspaceMCPReadCall{}, domain.ErrDenied
	}
	if provider, present := args["provider"]; present && provider != a.provider {
		return workspaceMCPReadTool{}, workspaceMCPReadCall{}, domain.ErrDenied
	}
	delete(args, "connection_id")
	delete(args, "provider")
	for _, tool := range a.tools {
		if tool.operation.Name == inv.Operation.Name {
			call, err := tool.compile(args, inv.Connection)
			return tool, call, err
		}
	}
	return workspaceMCPReadTool{}, workspaceMCPReadCall{}, domain.ErrUnsupported
}

func (a *oauthMCPReadAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	tool, _, err := a.compile(inv)
	return tool.operation.Preview, err
}

func (a *oauthMCPReadAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	tool, call, err := a.compile(inv)
	if err != nil {
		return domain.Result{}, err
	}
	if !domain.ValidResourceID(inv.ID) {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	if err := inv.Credential.WithSecret(time.Now(), func(kind domain.CredentialKind, _ []byte) error {
		if kind != domain.CredentialOAuth2Bearer {
			return domain.ErrDenied
		}
		return nil
	}); err != nil {
		return domain.Result{}, &domain.ProviderError{Kind: "credential_error", Attempts: 1}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := newWorkspaceMCPClient(a.endpoint, a.doer, inv.Credential)
	if a.initialProtocol != "" {
		client.protocol = a.initialProtocol
	}
	result, err := client.invoke(ctx, inv.ID, tool.remote, call.args)
	if err != nil {
		return domain.Result{}, err
	}
	data, err := workspaceMCPData(result)
	if err == nil {
		data, err = call.project(data)
	}
	if err != nil {
		return domain.Result{}, client.failure("provider_operation_error")
	}
	return domain.Result{
		Data: data, ProviderID: client.providerID, ProviderStatus: client.status, Attempts: 1,
		RequestBytes: client.requestBytes, ResponseBytes: client.responseBytes,
		Metadata: map[string]string{"provider": a.provider, "protocol": "mcp", "remote_tool": tool.remote},
	}, nil
}
