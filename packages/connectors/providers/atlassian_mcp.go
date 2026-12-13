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

const atlassianMCPIssueGet = "files.atlassian_mcp.issues.get"

var (
	atlassianCloudID  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	atlassianIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}-[1-9][0-9]{0,15}$`)
)

func newAtlassianMCPAdapter(doer HTTPDoer) (*oauthMCPReadAdapter, error) {
	if doer == nil {
		return nil, errors.New("Atlassian Rovo MCP transport is required")
	}
	adapter := &oauthMCPReadAdapter{
		provider: oauth.AtlassianMCPProvider, scope: oauth.AtlassianMCPReadScope,
		endpoint: oauth.AtlassianMCPResource, path: "/v2/mcp", doer: doer,
	}
	adapter.tools = []workspaceMCPReadTool{adapter.tool(atlassianMCPIssueGet, "getJiraIssue",
		"Read the summary of the Jira work item selected when establishing this connection.",
		nil, map[string]any{}, compileAtlassianMCPIssue)}
	return adapter, nil
}

// ValidAtlassianMCPConfig checks the trusted host's site and issue selection
// before any OAuth transaction is created. Calls cannot replace this binding.
func ValidAtlassianMCPConfig(config json.RawMessage) bool {
	_, _, ok := atlassianMCPTarget(config)
	return ok
}

func atlassianMCPTarget(config json.RawMessage) (string, string, bool) {
	value, err := decodeUniqueMCPJSON(config, workspaceMCPMaxRequest)
	object, ok := value.(map[string]any)
	if err != nil || !ok || len(object) != 2 {
		return "", "", false
	}
	cloudID, _ := object["cloud_id"].(string)
	key, _ := object["issue_key"].(string)
	return cloudID, key, atlassianCloudID.MatchString(cloudID) && atlassianIssueKey.MatchString(key)
}

func compileAtlassianMCPIssue(args map[string]any, connection domain.Connection) (workspaceMCPReadCall, error) {
	if len(args) != 0 {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	cloudID, key, ok := atlassianMCPTarget(connection.Config)
	if !ok {
		return workspaceMCPReadCall{}, domain.ErrDenied
	}
	return workspaceMCPReadCall{
		args:    map[string]any{"cloudId": cloudID, "issueIdOrKey": key, "fields": []string{"summary"}},
		project: func(value any) (any, error) { return projectAtlassianMCPIssue(value, key) },
	}, nil
}

func projectAtlassianMCPIssue(raw any, key string) (any, error) {
	envelope, _ := raw.(map[string]any)
	if _, providerError := envelope["error"]; providerError {
		return nil, errWorkspaceMCPReadResult
	}
	issue, _ := envelope["data"].(map[string]any)
	gotKey, _ := issue["key"].(string)
	fields, _ := issue["fields"].(map[string]any)
	summary, _ := fields["summary"].(string)
	if gotKey != key || len(summary) > 4096 || strings.TrimSpace(summary) == "" ||
		strings.ContainsFunc(summary, unicode.IsControl) {
		return nil, errWorkspaceMCPReadResult
	}
	return map[string]string{"key": key, "summary": summary}, nil
}
