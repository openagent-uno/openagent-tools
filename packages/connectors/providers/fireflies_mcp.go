package providers

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const firefliesMCPTranscriptGet = "files.fireflies_mcp.transcripts.get"

func newFirefliesMCPAdapter(doer HTTPDoer) (*oauthMCPReadAdapter, error) {
	if doer == nil {
		return nil, errors.New("Fireflies MCP transport is required")
	}
	adapter := &oauthMCPReadAdapter{
		provider: oauth.FirefliesMCPProvider, scope: oauth.FirefliesMCPReadScope,
		endpoint: oauth.FirefliesMCPResource, path: "/mcp", doer: doer,
	}
	adapter.tools = []workspaceMCPReadTool{adapter.tool(firefliesMCPTranscriptGet, "get_transcript",
		"Read the title of the Fireflies transcript selected for this connection.",
		nil, map[string]any{}, compileFirefliesMCPTranscript)}
	return adapter, nil
}

// ValidFirefliesMCPConfig verifies the broker's exact transcript selection.
func ValidFirefliesMCPConfig(config json.RawMessage) bool {
	return firefliesMCPTranscriptID(config) != ""
}

func firefliesMCPTranscriptID(config json.RawMessage) string {
	value, err := decodeUniqueMCPJSON(config, 512)
	object, ok := value.(map[string]any)
	if err != nil || !ok || len(object) != 1 {
		return ""
	}
	id, _ := object["transcript_id"].(string)
	if !domain.ValidResourceID(id) {
		return ""
	}
	return id
}

func compileFirefliesMCPTranscript(args map[string]any, connection domain.Connection) (workspaceMCPReadCall, error) {
	id := firefliesMCPTranscriptID(connection.Config)
	if len(args) != 0 || id == "" {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	return workspaceMCPReadCall{
		args: map[string]any{"transcriptId": id},
		project: func(value any) (any, error) {
			return projectFirefliesMCPTranscript(value, id)
		},
	}, nil
}

func projectFirefliesMCPTranscript(value any, expectedID string) (any, error) {
	transcript, _ := value.(map[string]any)
	if _, hasError := transcript["error"]; hasError {
		return nil, errWorkspaceMCPReadResult
	}
	if _, hasErrors := transcript["errors"]; hasErrors {
		return nil, errWorkspaceMCPReadResult
	}
	if wrapped, ok := transcript["data"]; ok {
		data, _ := wrapped.(map[string]any)
		transcript, _ = data["transcript"].(map[string]any)
	}
	id, _ := transcript["id"].(string)
	title, _ := transcript["title"].(string)
	if id == "" || id != expectedID || strings.TrimSpace(title) == "" ||
		len(title) > 1024 || strings.ContainsFunc(title, unicode.IsControl) {
		return nil, errWorkspaceMCPReadResult
	}
	return map[string]string{"id": id, "title": title}, nil
}
