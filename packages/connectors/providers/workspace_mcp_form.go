package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	workspaceMCPFormProtocol = "2026-07-28"
	workspaceMCPChoice       = "approval_choice"
	workspaceMCPFormLifetime = 10 * time.Minute
)

type workspaceMCPFormDecision string

const (
	workspaceMCPAllowOnce workspaceMCPFormDecision = "ALLOW_ONCE"
	workspaceMCPDenyOnce  workspaceMCPFormDecision = "DENY_ONCE"
	workspaceMCPDecline   workspaceMCPFormDecision = "decline"
	workspaceMCPCancel    workspaceMCPFormDecision = "cancel"
)

type workspaceMCPFormOption struct {
	decision workspaceMCPFormDecision
	label    string
}

type workspaceMCPFormPrompt struct {
	message  string
	question string
	options  []workspaceMCPFormOption
}

// The challenge is private to the transport caller. Only prompt can be
// presented to a user. Never log the state or place it in a tool result.
type workspaceMCPFormChallenge struct {
	client    *workspaceMCPFormClient
	id        string
	tool      string
	arguments json.RawMessage
	state     string
	prompt    workspaceMCPFormPrompt
	expires   time.Time
	spent     *atomic.Bool
}

func (*workspaceMCPFormChallenge) String() string   { return "[Workspace MCP confirmation]" }
func (*workspaceMCPFormChallenge) GoString() string { return "[Workspace MCP confirmation]" }

type workspaceMCPFormOutcome struct {
	data      any
	challenge *workspaceMCPFormChallenge
}

// This opt-in transport is separate from provider registration and the
// existing self-mode adapters. Its caller must already have authorized and
// compiled the typed provider operation and must collect the user's decision.
type workspaceMCPFormClient struct {
	transport workspaceMCPClient
}

func newWorkspaceMCPFormClient(provider string, doer *http.Client, credential domain.Credential) (*workspaceMCPFormClient, error) {
	var selfEndpoint string
	switch provider {
	case oauth.GoogleDriveMCPProvider:
		selfEndpoint = GoogleDriveMCPEndpoint
	case oauth.GoogleGmailMCPProvider:
		selfEndpoint = GoogleGmailMCPEndpoint
	case oauth.GoogleCalendarMCPProvider:
		selfEndpoint = GoogleCalendarMCPEndpoint
	case oauth.GoogleSheetsMCPProvider:
		selfEndpoint = googleSheetsMCPEndpoint
	case oauth.GoogleTasksMCPProvider:
		selfEndpoint = googleTasksMCPEndpoint
	default:
		return nil, domain.ErrUnsupported
	}
	if doer == nil {
		return nil, domain.ErrInvalidArguments
	}
	if err := credential.WithSecret(time.Now(), func(kind domain.CredentialKind, _ []byte) error {
		if kind != domain.CredentialOAuth2Bearer {
			return domain.ErrDenied
		}
		return nil
	}); err != nil {
		return nil, domain.ErrDenied
	}
	transport := newWorkspaceMCPClient(strings.TrimSuffix(selfEndpoint, "self"), doer, credential)
	transport.protocol = workspaceMCPFormProtocol
	return &workspaceMCPFormClient{transport: transport}, nil
}

func (c *workspaceMCPFormClient) request(ctx context.Context, id, method string, params map[string]any) (map[string]any, error) {
	params["_meta"] = map[string]any{
		"io.modelcontextprotocol/protocolVersion": workspaceMCPFormProtocol,
		"io.modelcontextprotocol/clientInfo":      map[string]string{"name": "OpenAgent", "version": "1"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{
			"elicitation": map[string]any{"form": struct{}{}},
		},
	}
	// Request diagnostics are local to this POST even when independent
	// invocations share a client.
	transport := c.transport
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, contentType, err := transport.post(ctx, method, id, params)
	if err != nil {
		return nil, err
	}
	rpc, err := workspaceMCPEnvelope(body, contentType, id, true)
	if err != nil {
		return nil, transport.failure("provider_protocol_error")
	}
	if rawError, present := rpc["error"]; present {
		wireError, ok := rawError.(map[string]any)
		_, hasResult := rpc["result"]
		if !ok || hasResult {
			return nil, transport.failure("provider_protocol_error")
		}
		switch wireError["code"] {
		case json.Number("-32021"):
			return nil, transport.failure("provider_confirmation_unsupported")
		case json.Number("-32022"):
			return nil, transport.failure("provider_mcp_version_unsupported")
		default:
			return nil, transport.failure("provider_operation_error")
		}
	}
	result, ok := rpc["result"].(map[string]any)
	if !ok || transport.status != http.StatusOK {
		return nil, transport.failure("provider_protocol_error")
	}
	return result, nil
}

func (c *workspaceMCPFormClient) discover(ctx context.Context, id string) error {
	result, err := c.request(ctx, id, "server/discover", map[string]any{})
	if err != nil {
		return err
	}
	versions, _ := result["supportedVersions"].([]any)
	capabilities, _ := result["capabilities"].(map[string]any)
	_, toolsSupported := capabilities["tools"].(map[string]any)
	if result["resultType"] != "complete" || !toolsSupported {
		return errWorkspaceMCPResponse
	}
	for _, version := range versions {
		if version == workspaceMCPFormProtocol {
			return nil
		}
	}
	return &domain.ProviderError{Kind: "provider_mcp_version_unsupported", Attempts: 1}
}

func (c *workspaceMCPFormClient) invoke(ctx context.Context, id, tool string, arguments map[string]any) (workspaceMCPFormOutcome, error) {
	if !domain.ValidResourceID(id) || !domain.ValidResourceID(tool) {
		return workspaceMCPFormOutcome{}, domain.ErrInvalidArguments
	}
	frozen, err := freezeWorkspaceMCPFormArguments(arguments)
	if err != nil {
		return workspaceMCPFormOutcome{}, err
	}
	if err := c.discover(ctx, id+":discover"); err != nil {
		return workspaceMCPFormOutcome{}, err
	}
	result, err := c.request(ctx, id+":call", "tools/call", map[string]any{
		"name": tool, "arguments": json.RawMessage(frozen),
	})
	if err != nil {
		return workspaceMCPFormOutcome{}, err
	}
	if result["resultType"] == "input_required" {
		prompt, state, err := c.form(result)
		if err != nil {
			return workspaceMCPFormOutcome{}, err
		}
		return workspaceMCPFormOutcome{challenge: &workspaceMCPFormChallenge{
			client: c, id: id, tool: tool, arguments: frozen, state: state, prompt: prompt,
			expires: time.Now().Add(workspaceMCPFormLifetime), spent: new(atomic.Bool),
		}}, nil
	}
	data, err := c.completed(result)
	if err != nil {
		return workspaceMCPFormOutcome{}, err
	}
	return workspaceMCPFormOutcome{data: data}, nil
}

func freezeWorkspaceMCPFormArguments(arguments map[string]any) (json.RawMessage, error) {
	data, err := json.Marshal(arguments)
	if arguments == nil || err != nil {
		return nil, domain.ErrInvalidArguments
	}
	if _, err := decodeUniqueMCPJSON(data, 8<<10); err != nil {
		return nil, domain.ErrInvalidArguments
	}
	return data, nil
}

func workspaceMCPFormObject(value any, keys ...string) map[string]any {
	object, _ := value.(map[string]any)
	for key := range object {
		if !slices.Contains(keys, key) {
			return nil
		}
	}
	return object
}

func (c *workspaceMCPFormClient) form(result map[string]any) (workspaceMCPFormPrompt, string, error) {
	invalid := errWorkspaceMCPResponse
	var prompt workspaceMCPFormPrompt
	if workspaceMCPFormObject(result, "resultType", "requestState", "inputRequests", "_meta") == nil ||
		result["resultType"] != "input_required" {
		return prompt, "", invalid
	}
	state, _ := result["requestState"].(string)
	if !c.validState(state) {
		return prompt, "", invalid
	}
	inputs := workspaceMCPFormObject(result["inputRequests"], workspaceMCPChoice)
	form := workspaceMCPFormObject(inputs[workspaceMCPChoice], "method", "params", "_meta")
	params := workspaceMCPFormObject(form["params"], "mode", "message", "requestedSchema", "_meta")
	if form["method"] != "elicitation/create" || params["mode"] != "form" {
		return prompt, "", invalid
	}
	schema := workspaceMCPFormObject(params["requestedSchema"], "type", "properties", "required", "additionalProperties")
	if additional, present := schema["additionalProperties"]; present && additional != false {
		return prompt, "", invalid
	}
	required, _ := schema["required"].([]any)
	fields := workspaceMCPFormObject(schema["properties"], workspaceMCPChoice)
	property := workspaceMCPFormObject(fields[workspaceMCPChoice], "type", "title", "enum", "enumNames")
	if schema["type"] != "object" || len(required) != 1 || required[0] != workspaceMCPChoice || property["type"] != "string" {
		return prompt, "", invalid
	}
	choices, _ := property["enum"].([]any)
	labels, _ := property["enumNames"].([]any)
	if len(choices) != len(labels) || len(choices) > 6 {
		return prompt, "", invalid
	}
	seen := map[string]bool{}
	for index, choice := range choices {
		code, _ := choice.(string)
		label, _ := labels[index].(string)
		if seen[code] || !workspaceMCPValidFormText(label, 256, false) {
			return prompt, "", invalid
		}
		seen[code] = true
		switch decision := workspaceMCPFormDecision(code); decision {
		case workspaceMCPAllowOnce, workspaceMCPDenyOnce:
			prompt.options = append(prompt.options, workspaceMCPFormOption{decision, c.formText(label)})
		case "ALLOW_AUDIENCE_ALWAYS", "ALLOW_TOOL_ALWAYS", "ALLOW_RESOURCE_ALWAYS", "ALLOW_OWNER_ALWAYS":
			// Persistent approvals are outside the one-time flow.
		default:
			return prompt, "", invalid
		}
	}
	message, _ := params["message"].(string)
	question, _ := property["title"].(string)
	if !seen[string(workspaceMCPAllowOnce)] || !seen[string(workspaceMCPDenyOnce)] ||
		!workspaceMCPValidFormText(message, 4096, true) || !workspaceMCPValidFormText(question, 512, false) {
		return prompt, "", invalid
	}
	prompt.message = c.formText(message)
	prompt.question = c.formText(question)
	return prompt, state, nil
}

func (c *workspaceMCPFormClient) validState(state string) bool {
	encoded, _ := json.Marshal(state)
	return state != "" && len(encoded) <= 16<<10 && bytes.Equal(encoded, c.transport.credential.Redact(encoded))
}

func workspaceMCPValidFormText(value string, limit int, multiline bool) bool {
	return len(value) <= limit && strings.TrimSpace(value) != "" && !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\r' || r == '\t'))
	})
}

func (c *workspaceMCPFormClient) formText(value string) string {
	return string(c.transport.credential.Redact([]byte(value)))
}

// resume is called only after the host has obtained a trusted user decision.
// It reserves the single retry before any provider I/O, including on failure.
func (c *workspaceMCPFormClient) resume(ctx context.Context, challenge *workspaceMCPFormChallenge, decision workspaceMCPFormDecision) (any, error) {
	if challenge == nil || challenge.client != c || challenge.spent == nil || !time.Now().Before(challenge.expires) {
		return nil, domain.ErrDenied
	}
	response := map[string]any{}
	switch decision {
	case workspaceMCPAllowOnce, workspaceMCPDenyOnce:
		response["action"] = "accept"
		response["content"] = map[string]workspaceMCPFormDecision{workspaceMCPChoice: decision}
	case workspaceMCPDecline, workspaceMCPCancel:
		response["action"] = decision
	default:
		return nil, domain.ErrDenied
	}
	if !challenge.spent.CompareAndSwap(false, true) {
		return nil, domain.ErrDenied
	}
	params := map[string]any{
		"name": challenge.tool, "arguments": challenge.arguments, "requestState": challenge.state,
		"inputResponses": map[string]any{workspaceMCPChoice: response},
	}
	challenge.state = ""
	challenge.arguments = nil
	result, err := c.request(ctx, challenge.id+":decision", "tools/call", params)
	if err != nil {
		return nil, err
	}
	if decision != workspaceMCPAllowOnce {
		if result["resultType"] == "complete" && result["isError"] == true {
			return nil, &domain.ProviderError{Kind: "provider_confirmation_denied", Attempts: 1}
		}
		return nil, errWorkspaceMCPResponse
	}
	return c.completed(result)
}

func (c *workspaceMCPFormClient) completed(result map[string]any) (any, error) {
	if result["resultType"] != "complete" {
		return nil, errWorkspaceMCPResponse
	}
	if result["isError"] == true {
		kind := "provider_operation_error"
		metadata, _ := result["_meta"].(map[string]any)
		googleError, _ := metadata["google.com/error"].(map[string]any)
		details, _ := googleError["details"].([]any)
		for _, value := range details {
			detail, _ := value.(map[string]any)
			if detail["domain"] == "mcp.googleapis.com" && detail["@type"] == "type.googleapis.com/google.rpc.ErrorInfo" {
				switch detail["reason"] {
				case "UserDeniedAction":
					kind = "provider_confirmation_denied"
				case "AdminPolicyBlock":
					kind = "provider_admin_policy_block"
				}
			}
		}
		return nil, &domain.ProviderError{Kind: kind, Attempts: 1}
	}
	delete(result, "resultType")
	delete(result, "_meta")
	data, err := workspaceMCPData(result)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, errWorkspaceMCPResponse
	}
	return decodeUniqueMCPJSON(c.transport.credential.Redact(raw), workspaceMCPMaxResponse)
}
