package providers

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const notionMCPPageGet = "files.notion_mcp.pages.get"

func newNotionMCPAdapter(doer HTTPDoer) (*oauthMCPReadAdapter, error) {
	if doer == nil {
		return nil, errors.New("Notion MCP transport is required")
	}
	adapter := &oauthMCPReadAdapter{
		provider: oauth.NotionMCPProvider, scope: oauth.NotionMCPScope,
		endpoint: oauth.NotionMCPResource, path: "/mcp", doer: doer,
	}
	adapter.tools = []workspaceMCPReadTool{adapter.tool(notionMCPPageGet, "notion-fetch",
		"Read the title of the Notion page selected when establishing this connection.",
		nil, map[string]any{}, compileNotionMCPPage)}
	return adapter, nil
}

// ValidNotionMCPConfig checks the trusted host's page selection before consent.
func ValidNotionMCPConfig(config json.RawMessage) bool {
	return notionMCPPageID(config) != ""
}

func notionMCPPageID(config json.RawMessage) string {
	value, err := decodeUniqueMCPJSON(config, workspaceMCPMaxRequest)
	object, ok := value.(map[string]any)
	if err != nil || !ok || len(object) != 1 {
		return ""
	}
	rawID, _ := object["page_id"].(string)
	return compactNotionMCPID(rawID)
}

func compactNotionMCPID(rawID string) string {
	if !notionIDPattern.MatchString(rawID) {
		return ""
	}
	return strings.ToLower(strings.ReplaceAll(rawID, "-", ""))
}

func compileNotionMCPPage(args map[string]any, connection domain.Connection) (workspaceMCPReadCall, error) {
	if len(args) != 0 {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	pageID := notionMCPPageID(connection.Config)
	if pageID == "" {
		return workspaceMCPReadCall{}, domain.ErrDenied
	}
	return workspaceMCPReadCall{
		args:    map[string]any{"id": pageID},
		project: func(value any) (any, error) { return projectNotionMCPPage(value, pageID) },
	}, nil
}

func projectNotionMCPPage(raw any, pageID string) (any, error) {
	page, _ := raw.(map[string]any)
	if _, providerError := page["error"]; providerError {
		return nil, errWorkspaceMCPReadResult
	}
	metadata, _ := page["metadata"].(map[string]any)
	title, _ := page["title"].(string)
	rawURL, _ := page["url"].(string)
	pageURL, err := url.Parse(rawURL)
	if err != nil || pageURL.Scheme != "https" || pageURL.User != nil ||
		(pageURL.Host != "www.notion.so" && pageURL.Host != "notion.so") ||
		pageURL.RawQuery != "" || pageURL.ForceQuery || strings.ContainsRune(rawURL, '#') ||
		metadata["type"] != "page" || len(title) > 2048 || strings.TrimSpace(title) == "" ||
		strings.ContainsFunc(title, unicode.IsControl) {
		return nil, errWorkspaceMCPReadResult
	}
	lastSegment := pageURL.Path[strings.LastIndexByte(pageURL.Path, '/')+1:]
	if lastSegment != pageID && !strings.HasSuffix(lastSegment, "-"+pageID) {
		return nil, errWorkspaceMCPReadResult
	}
	if rawID, present := page["id"]; present {
		reported, _ := rawID.(string)
		if compactNotionMCPID(reported) != pageID {
			return nil, errWorkspaceMCPReadResult
		}
	}
	return map[string]string{"page_id": pageID, "title": title}, nil
}
