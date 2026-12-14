package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	workspaceMCPProtocol    = "2025-06-18"
	workspaceMCPMaxRequest  = 32 << 10
	workspaceMCPMaxResponse = 1 << 20
)

// The fallback uses a session for one invocation and credential.
type workspaceMCPClient struct {
	endpoint                    string
	doer                        HTTPDoer
	credential                  domain.Credential
	protocol                    string
	session                     string
	requestBytes, responseBytes int64
	status                      int
	providerID                  string
}

func newWorkspaceMCPClient(endpoint string, doer HTTPDoer, credential domain.Credential) workspaceMCPClient {
	if client, ok := doer.(*http.Client); ok {
		copy := *client
		copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		copy.Jar = nil
		doer = &copy
	}
	return workspaceMCPClient{endpoint: endpoint, doer: doer, credential: credential, protocol: workspaceMCPProtocol}
}

func (c *workspaceMCPClient) failure(kind string) error {
	return &domain.ProviderError{Kind: kind, StatusCode: c.status, ProviderID: c.providerID,
		Attempts: 1, RequestBytes: c.requestBytes, ResponseBytes: c.responseBytes}
}

func (c *workspaceMCPClient) call(ctx context.Context, method, id string, params map[string]any) (map[string]any, error) {
	data, contentType, err := c.post(ctx, method, id, params)
	if err != nil {
		return nil, err
	}
	if id == "" {
		if len(bytes.TrimSpace(data)) != 0 {
			return nil, c.failure("provider_protocol_error")
		}
		return nil, nil
	}
	result, err := workspaceMCPResult(c.credential.Redact(data), contentType, id)
	if err != nil {
		return nil, c.failure("provider_protocol_error")
	}
	return result, nil
}

func (c *workspaceMCPClient) post(ctx context.Context, method, id string, params map[string]any) ([]byte, string, error) {
	payload := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != "" {
		payload["id"] = id
	}
	if params != nil {
		payload["params"] = params
	}
	body, err := json.Marshal(payload)
	if err != nil || len(body) > workspaceMCPMaxRequest {
		return nil, "", domain.ErrInvalidArguments
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, "", c.failure("provider_protocol_error")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if method != "initialize" {
		req.Header.Set("MCP-Protocol-Version", c.protocol)
	}
	if c.session != "" {
		req.Header.Set("MCP-Session-Id", c.session)
	}
	if c.credential.Apply(req.Header, "Authorization", "Bearer", time.Now()) != nil {
		return nil, "", c.failure("credential_error")
	}

	c.requestBytes += int64(len(body))
	response, err := c.doer.Do(req)
	if err != nil || response == nil || response.Body == nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return nil, "", c.failure("network_error")
	}
	defer response.Body.Close()
	modern := c.protocol == workspaceMCPFormProtocol
	c.status = response.StatusCode
	if !modern {
		c.providerID = providerRequestID(response.Header)
	}
	if c.status >= 300 && c.status < 400 || response.Request != nil &&
		(response.Request.URL == nil || response.Request.URL.String() != c.endpoint) {
		return nil, "", c.failure("provider_redirect_error")
	}
	if c.status == http.StatusUnauthorized || c.status == http.StatusForbidden {
		return nil, "", errors.Join(domain.ErrProviderPermission, c.failure("provider_error"))
	}
	// Modern MCP can carry its version and capability errors on HTTP 400.
	if (c.status < 200 || c.status >= 300) && !(modern && c.status == http.StatusBadRequest) {
		return nil, "", c.failure("provider_error")
	}
	data, oversized, err := readBounded(response.Body, workspaceMCPMaxResponse)
	c.responseBytes += int64(len(data))
	if err != nil || oversized {
		return nil, "", c.failure("response_error")
	}

	session := caseInsensitiveHeader(response.Header, "MCP-Session-Id")
	if (modern && session != "") || len(session) > 256 || strings.ContainsFunc(session, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		return nil, "", c.failure("provider_protocol_error")
	}
	if method == "initialize" {
		c.session = session
	} else if session != "" && session != c.session {
		return nil, "", c.failure("provider_protocol_error")
	}
	return data, response.Header.Get("Content-Type"), nil
}

func workspaceMCPResult(body []byte, contentType, id string) (map[string]any, error) {
	rpc, err := workspaceMCPEnvelope(body, contentType, id, false)
	if err != nil || rpc["error"] != nil {
		return nil, errWorkspaceMCPResponse
	}
	result, ok := rpc["result"].(map[string]any)
	if !ok {
		return nil, errWorkspaceMCPResponse
	}
	return result, nil
}

var errWorkspaceMCPResponse = errors.New("unexpected Workspace MCP response")

func workspaceMCPEnvelope(body []byte, contentType, id string, multiline bool) (map[string]any, error) {
	invalid := errWorkspaceMCPResponse
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, invalid
	}
	if mediaType == "text/event-stream" {
		// A read uses one server response. A second frame, including
		// elicitation/create followed by a successful-looking result, fails.
		var response []byte
		var received, ended bool
		for _, line := range bytes.Split(body, []byte{'\n'}) {
			line = bytes.TrimSpace(line)
			switch {
			case len(line) == 0:
				ended = received
			case line[0] == ':',
				bytes.Equal(line, []byte("event: message")), bytes.Equal(line, []byte("event:message")),
				bytes.HasPrefix(line, []byte("id:")):
				continue
			case !ended && (!received || multiline) && bytes.HasPrefix(line, []byte("data:")):
				if received {
					response = append(response, '\n')
				}
				received = true
				response = append(response, bytes.TrimSpace(line[len("data:"):])...)
			default:
				return nil, invalid
			}
		}
		body = response
	} else if mediaType != "application/json" {
		return nil, invalid
	}
	wire, err := decodeUniqueMCPJSON(body, workspaceMCPMaxResponse)
	rpc, ok := wire.(map[string]any)
	if err != nil || !ok || rpc["jsonrpc"] != "2.0" || rpc["id"] != id {
		return nil, invalid
	}
	for key := range rpc {
		if key != "jsonrpc" && key != "id" && key != "result" && key != "error" {
			return nil, invalid
		}
	}
	return rpc, nil
}

func (c *workspaceMCPClient) invoke(ctx context.Context, id, tool string, args map[string]any) (map[string]any, error) {
	if err := c.credential.WithSecret(time.Now(), func(kind domain.CredentialKind, _ []byte) error {
		if kind != domain.CredentialOAuth2Bearer {
			return domain.ErrDenied
		}
		return nil
	}); err != nil {
		return nil, c.failure("credential_error")
	}
	init, err := c.call(ctx, "initialize", id+":initialize", map[string]any{
		"protocolVersion": c.protocol, "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "OpenAgent", "version": "1"},
	})
	if err != nil {
		return nil, err
	}
	version, _ := init["protocolVersion"].(string)
	switch version {
	case "2025-03-26", "2025-06-18", "2025-11-25":
		c.protocol = version
	default:
		return nil, c.failure("provider_protocol_error")
	}
	if _, err := c.call(ctx, "notifications/initialized", "", nil); err != nil {
		return nil, err
	}
	return c.call(ctx, "tools/call", id+":call", map[string]any{"name": tool, "arguments": args})
}

func validWorkspaceMCPPageToken(token string) bool {
	return len(token) > 0 && len(token) <= 4096 &&
		!strings.ContainsFunc(token, func(r rune) bool { return r < 0x21 || r > 0x7e })
}

var errWorkspaceMCPData = errors.New("unexpected MCP tool output")

// Workspace MCP tool data arrives as structured content or one JSON text block.
// A structured response can also contain text for legacy clients. Never expose
// that text or accept another content type, including provider interactions.
func workspaceMCPData(result map[string]any) (any, error) {
	for key, value := range result {
		if key != "content" && key != "structuredContent" && !(key == "isError" && value == false) {
			return nil, errWorkspaceMCPData
		}
	}
	value, structured := result["structuredContent"]
	raw, present := result["content"]
	if !present && structured {
		return value, nil
	}
	blocks, ok := raw.([]any)
	if !ok || !structured && len(blocks) != 1 {
		return nil, errWorkspaceMCPData
	}
	for _, rawBlock := range blocks {
		block, ok := rawBlock.(map[string]any)
		body, text := block["text"].(string)
		if !ok || block["type"] != "text" || !text {
			return nil, errWorkspaceMCPData
		}
		if !structured {
			return decodeUniqueMCPJSON([]byte(body), workspaceMCPMaxResponse)
		}
	}
	return value, nil
}

func workspaceMCPStructuredResult(result map[string]any) (map[string]any, error) {
	value, err := workspaceMCPData(result)
	if object, ok := value.(map[string]any); err == nil && ok {
		return object, nil
	}
	return nil, errWorkspaceMCPData
}
