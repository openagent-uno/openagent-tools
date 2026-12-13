package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	GoogleGmailMCPEndpoint = "https://gmailmcp.googleapis.com/mcp/v1self"
	gmailMCPSearch         = "outreach.gmail_mcp.threads.search"
	gmailMCPGetMessage     = "outreach.gmail_mcp.messages.get"
)

var gmailMCPResourceID = regexp.MustCompile("^[A-Za-z0-9_-]{1,256}$")
var errGmailMCPResult = errors.New("invalid Gmail MCP result")

type GoogleGmailMCPAdapter struct{ doer HTTPDoer }

func NewGoogleGmailMCPAdapter(doer HTTPDoer) (*GoogleGmailMCPAdapter, error) {
	if doer == nil {
		return nil, errors.New("Gmail MCP transport is required")
	}
	return &GoogleGmailMCPAdapter{doer: doer}, nil
}

func (*GoogleGmailMCPAdapter) Provider() string              { return oauth.GoogleGmailMCPProvider }
func (*GoogleGmailMCPAdapter) Capability() domain.Capability { return domain.Outreach }

func (a *GoogleGmailMCPAdapter) Operations() []domain.Operation {
	return []domain.Operation{
		a.operation(gmailMCPSearch, "search_threads", "Search Gmail threads and return recent message summaries.", "query", map[string]any{
			"query":      map[string]any{"type": "string", "minLength": 1, "maxLength": 512},
			"page_size":  map[string]any{"type": "integer", "minimum": 1, "maximum": 25},
			"page_token": map[string]any{"type": "string", "minLength": 1, "maxLength": 4096},
		}),
		a.operation(gmailMCPGetMessage, "get_message", "Read the plain text of a Gmail message by ID.", "message_id", map[string]any{
			"message_id": map[string]any{"type": "string", "pattern": gmailMCPResourceID.String()},
		}),
	}
}

func (a *GoogleGmailMCPAdapter) operation(name, remote, description, required string, properties map[string]any) domain.Operation {
	properties["connection_id"] = map[string]any{"type": "string"}
	properties["provider"] = map[string]any{"type": "string", "enum": []string{a.Provider()}}
	schema, _ := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{required}, "properties": properties,
	})
	return domain.Operation{
		Name: name, Description: description, Provider: a.Provider(), Capability: a.Capability(),
		Risk: domain.RiskRead, Mode: domain.OperationTyped, InputSchema: schema,
		RequiredScopes: []string{oauth.GoogleGmailMCPReadOnlyScope}, Retry: domain.RetryPolicy{MaxAttempts: 1},
		Preview: domain.ActionPreview{Method: http.MethodPost, Path: "/mcp/v1self#tools/call:" + remote, Summary: description},
	}
}

type gmailMCPCall struct {
	tool       string
	args       map[string]any
	operation  domain.Operation
	expectedID string
	pageSize   int
}

func (a *GoogleGmailMCPAdapter) prepare(inv domain.Invocation) (gmailMCPCall, error) {
	if inv.Connection.Provider != a.Provider() || inv.Operation.Provider != a.Provider() ||
		inv.Operation.Capability != a.Capability() || inv.Operation.Mode != domain.OperationTyped ||
		inv.Operation.Risk != domain.RiskRead ||
		inv.Connection.Validate(inv.Principal.WorkspaceID, a.Capability()) != nil {
		return gmailMCPCall{}, domain.ErrDenied
	}
	if scopes := inv.Connection.Scopes; len(scopes) != 1 || scopes[0] != oauth.GoogleGmailMCPReadOnlyScope {
		return gmailMCPCall{}, domain.ErrDenied
	}
	decoded, err := decodeUniqueMCPJSON(inv.Arguments, workspaceMCPMaxRequest)
	args, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return gmailMCPCall{}, domain.ErrInvalidArguments
	}
	if id, present := args["connection_id"]; present && id != inv.Connection.ID {
		return gmailMCPCall{}, domain.ErrDenied
	}
	if provider, present := args["provider"]; present && provider != a.Provider() {
		return gmailMCPCall{}, domain.ErrDenied
	}
	delete(args, "connection_id")
	delete(args, "provider")

	operations := a.Operations()
	switch inv.Operation.Name {
	case gmailMCPGetMessage:
		id, ok := args["message_id"].(string)
		if !ok || !gmailMCPResourceID.MatchString(id) || len(args) != 1 {
			return gmailMCPCall{}, domain.ErrInvalidArguments
		}
		return gmailMCPCall{tool: "get_message", operation: operations[1], expectedID: id,
			args: map[string]any{"messageId": id, "messageFormat": "PLAIN_TEXT"}}, nil
	case gmailMCPSearch:
		query, ok := args["query"].(string)
		if !ok || len(query) > 512 || strings.TrimSpace(query) == "" || strings.ContainsFunc(query, unicode.IsControl) {
			return gmailMCPCall{}, domain.ErrInvalidArguments
		}
		call := gmailMCPCall{tool: "search_threads", operation: operations[0], pageSize: 10,
			args: map[string]any{"query": query, "includeTrash": false, "view": "THREAD_VIEW_SUMMARY"}}
		for key, field := range args {
			switch key {
			case "query":
			case "page_size":
				number, ok := field.(json.Number)
				size, err := strconv.Atoi(string(number))
				if !ok || err != nil || size < 1 || size > 25 {
					return gmailMCPCall{}, domain.ErrInvalidArguments
				}
				call.pageSize = size
			case "page_token":
				token, ok := field.(string)
				if !ok || !validWorkspaceMCPPageToken(token) {
					return gmailMCPCall{}, domain.ErrInvalidArguments
				}
				call.args["pageToken"] = token
			default:
				return gmailMCPCall{}, domain.ErrInvalidArguments
			}
		}
		call.args["pageSize"] = call.pageSize
		return call, nil
	default:
		return gmailMCPCall{}, domain.ErrUnsupported
	}
}

func (a *GoogleGmailMCPAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	call, err := a.prepare(inv)
	return call.operation.Preview, err
}

func (a *GoogleGmailMCPAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	call, err := a.prepare(inv)
	if err != nil {
		return domain.Result{}, err
	}
	if !domain.ValidResourceID(inv.ID) {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := newWorkspaceMCPClient(GoogleGmailMCPEndpoint, a.doer, inv.Credential)
	result, err := client.invoke(ctx, inv.ID, call.tool, call.args)
	if err != nil {
		return domain.Result{}, err
	}
	object, err := workspaceMCPStructuredResult(result)
	if err != nil {
		return domain.Result{}, client.failure("provider_operation_error")
	}
	data, err := call.project(object)
	if err != nil {
		return domain.Result{}, client.failure("provider_operation_error")
	}
	return domain.Result{Data: data, ProviderStatus: client.status, ProviderID: client.providerID,
		Attempts: 1, RequestBytes: client.requestBytes, ResponseBytes: client.responseBytes,
		Metadata: map[string]string{"provider": a.Provider(), "protocol": "mcp", "remote_tool": call.tool}}, nil
}

func (call gmailMCPCall) project(object map[string]any) (map[string]any, error) {
	if call.expectedID != "" {
		message, err := gmailMCPMessage(object, true)
		if err != nil || message["id"] != call.expectedID {
			return nil, errGmailMCPResult
		}
		return message, nil
	}
	threads := []map[string]any{}
	if field, present := object["threads"]; present {
		rows, ok := field.([]any)
		if !ok || len(rows) > call.pageSize {
			return nil, errGmailMCPResult
		}
		for _, row := range rows {
			thread, ok := row.(map[string]any)
			id, _ := thread["id"].(string)
			if !ok || !gmailMCPResourceID.MatchString(id) {
				return nil, errGmailMCPResult
			}
			record := map[string]any{"id": id}
			if raw, present := thread["messages"]; present {
				messages, ok := raw.([]any)
				if !ok || len(messages) > 1 {
					return nil, errGmailMCPResult
				}
				if len(messages) == 1 {
					message, ok := messages[0].(map[string]any)
					if !ok {
						return nil, errGmailMCPResult
					}
					summary, err := gmailMCPMessage(message, false)
					if err != nil {
						return nil, err
					}
					record["messages"] = []map[string]any{summary}
				}
			}
			threads = append(threads, record)
		}
	}
	output := map[string]any{"threads": threads}
	if raw, present := object["nextPageToken"]; present {
		token, ok := raw.(string)
		if !ok || token != "" && !validWorkspaceMCPPageToken(token) {
			return nil, errGmailMCPResult
		}
		if token != "" {
			output["nextPageToken"] = token
		}
	}
	return output, nil
}

func gmailMCPMessage(input map[string]any, includeBody bool) (map[string]any, error) {
	id, _ := input["id"].(string)
	if !gmailMCPResourceID.MatchString(id) {
		return nil, errGmailMCPResult
	}
	output := map[string]any{"id": id}
	bounds := map[string]int{"threadId": 256, "subject": 8192, "sender": 2048, "date": 256, "snippet": 8192}
	if includeBody {
		bounds["plaintextBody"] = 256 << 10
	}
	for field, limit := range bounds {
		if raw, present := input[field]; present {
			value, ok := raw.(string)
			if !ok || len(value) > limit || strings.ContainsRune(value, 0) {
				return nil, errGmailMCPResult
			}
			output[field] = value
		}
	}
	return output, nil
}
