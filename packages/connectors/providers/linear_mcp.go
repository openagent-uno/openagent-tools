package providers

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const linearMCPIssue = "files.linear_mcp.issues.get"

var linearIssueIdentifier = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,15}-[1-9][0-9]{0,14}$`)
var linearIssueUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func newLinearMCPAdapter(doer HTTPDoer) (*oauthMCPReadAdapter, error) {
	if doer == nil {
		return nil, errors.New("Linear MCP transport is required")
	}
	adapter := &oauthMCPReadAdapter{
		provider: oauth.LinearMCPProvider, scope: oauth.LinearMCPReadScope,
		endpoint: oauth.LinearMCPResource, path: "/mcp/readonly", doer: doer,
	}
	adapter.tools = []workspaceMCPReadTool{adapter.tool(linearMCPIssue, "get_issue",
		"Read the identifier and title of the Linear issue selected for this connection.",
		nil, map[string]any{}, compileLinearMCPIssue)}
	return adapter, nil
}

// ValidLinearMCPConfig checks the trusted host's exact issue selection before consent.
func ValidLinearMCPConfig(config json.RawMessage) bool {
	return boundLinearMCPIssue(config) != ""
}

func boundLinearMCPIssue(raw json.RawMessage) string {
	decoded, err := decodeUniqueMCPJSON(raw, 512)
	object, ok := decoded.(map[string]any)
	if err != nil || !ok || len(object) != 1 {
		return ""
	}
	id, _ := object["issue_id"].(string)
	return normalizedLinearMCPIssue(id)
}

func normalizedLinearMCPIssue(id string) string {
	if linearIssueIdentifier.MatchString(id) && !strings.HasPrefix(id, "P-") {
		return id
	}
	lower := strings.ToLower(id)
	if linearIssueUUID.MatchString(lower) && lower != "00000000-0000-0000-0000-000000000000" {
		return lower
	}
	return ""
}

func compileLinearMCPIssue(args map[string]any, connection domain.Connection) (workspaceMCPReadCall, error) {
	if len(args) != 0 {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	issueID := boundLinearMCPIssue(connection.Config)
	if issueID == "" {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	return workspaceMCPReadCall{
		args: map[string]any{"id": issueID, "fields": []string{"title"}},
		project: func(value any) (any, error) {
			return projectLinearMCPIssue(value, issueID)
		},
	}, nil
}

// Linear did not publish an outputSchema for this tool. Recognize only the
// exact, minimal candidate object; an unverified response shape fails closed.
func projectLinearMCPIssue(raw any, issueID string) (any, error) {
	object, ok := raw.(map[string]any)
	if !ok || len(object) != 2 {
		return nil, errWorkspaceMCPReadResult
	}
	id, _ := object["id"].(string)
	title, _ := object["title"].(string)
	if issueID == "" || normalizedLinearMCPIssue(id) != issueID || strings.TrimSpace(title) == "" ||
		len(title) > 1024 || strings.ContainsFunc(title, unicode.IsControl) {
		return nil, errWorkspaceMCPReadResult
	}
	return map[string]string{"id": issueID, "title": title}, nil
}
