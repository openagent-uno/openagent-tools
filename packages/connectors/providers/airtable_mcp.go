package providers

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	airtableMCPEndpoint  = oauth.AirtableMCPResource + "/mcp"
	airtableMCPTables    = "files.airtable_mcp.tables.list"
	airtableMCPMaxTables = 128
	airtableMCPMaxFields = 256
)

var (
	airtableMCPBaseID  = regexp.MustCompile(`^app[A-Za-z0-9]{14}$`)
	airtableMCPTableID = regexp.MustCompile(`^tbl[A-Za-z0-9]{14}$`)
	airtableMCPFieldID = regexp.MustCompile(`^fld[A-Za-z0-9]{14}$`)
)

func newAirtableMCPAdapter(doer HTTPDoer) (*oauthMCPReadAdapter, error) {
	if doer == nil {
		return nil, errors.New("Airtable MCP transport is required")
	}
	adapter := &oauthMCPReadAdapter{
		provider: oauth.AirtableMCPProvider, scope: oauth.AirtableMCPReadScope,
		endpoint: airtableMCPEndpoint, path: "/mcp", initialProtocol: "2025-11-25", doer: doer,
	}
	adapter.tools = []workspaceMCPReadTool{adapter.tool(airtableMCPTables, "list_tables_for_base",
		"Read table and field metadata for the Airtable base selected for this connection.",
		nil, map[string]any{}, compileAirtableMCPTables)}
	return adapter, nil
}

// ValidAirtableMCPConfig checks the exact base selection from the trusted host.
func ValidAirtableMCPConfig(config json.RawMessage) bool {
	return boundAirtableMCPBase(config) != ""
}

func boundAirtableMCPBase(config json.RawMessage) string {
	value, err := decodeUniqueMCPJSON(config, 512)
	object, ok := value.(map[string]any)
	if err != nil || !ok || len(object) != 1 {
		return ""
	}
	id, _ := object["base_id"].(string)
	if !airtableMCPBaseID.MatchString(id) {
		return ""
	}
	return id
}

func compileAirtableMCPTables(args map[string]any, connection domain.Connection) (workspaceMCPReadCall, error) {
	if len(args) != 0 {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	base := boundAirtableMCPBase(connection.Config)
	if base == "" {
		return workspaceMCPReadCall{}, domain.ErrDenied
	}
	return workspaceMCPReadCall{args: map[string]any{"baseId": base}, project: projectAirtableMCPTables}, nil
}

type airtableMCPField struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type airtableMCPTable struct {
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	PrimaryFieldID string             `json:"primaryFieldId"`
	Fields         []airtableMCPField `json:"fields"`
}

func airtableMCPResultObject(raw any, allowed ...string) map[string]any {
	object, _ := raw.(map[string]any)
	for name, value := range object {
		if !slices.Contains(allowed, name) {
			return nil
		}
		if _, ok := value.(string); name == "description" && !ok {
			return nil
		}
	}
	return object
}

func validAirtableMCPLabel(text string, limit int) bool {
	return strings.TrimSpace(text) != "" && len(text) <= limit && !strings.ContainsFunc(text, unicode.IsControl)
}

// Project the declared schema. The response does not carry a base ID, so
// authority comes from the bound request and the fixed provider endpoint.
func projectAirtableMCPTables(raw any) (any, error) {
	result := airtableMCPResultObject(raw, "tables")
	values, ok := result["tables"].([]any)
	if !ok || len(values) > airtableMCPMaxTables {
		return nil, errWorkspaceMCPReadResult
	}
	tables := make([]airtableMCPTable, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		object := airtableMCPResultObject(value, "id", "name", "primaryFieldId", "fields", "description")
		id, _ := object["id"].(string)
		name, _ := object["name"].(string)
		primary, _ := object["primaryFieldId"].(string)
		if seen[id] || !airtableMCPTableID.MatchString(id) || !airtableMCPFieldID.MatchString(primary) || !validAirtableMCPLabel(name, 512) {
			return nil, errWorkspaceMCPReadResult
		}
		fields, err := projectAirtableMCPFields(object["fields"])
		if err != nil {
			return nil, err
		}
		seen[id] = true
		tables = append(tables, airtableMCPTable{ID: id, Name: name, PrimaryFieldID: primary, Fields: fields})
	}
	return map[string][]airtableMCPTable{"tables": tables}, nil
}

func projectAirtableMCPFields(raw any) ([]airtableMCPField, error) {
	values, ok := raw.([]any)
	if !ok || len(values) > airtableMCPMaxFields {
		return nil, errWorkspaceMCPReadResult
	}
	fields := make([]airtableMCPField, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		object := airtableMCPResultObject(value, "id", "name", "type", "description")
		id, _ := object["id"].(string)
		name, _ := object["name"].(string)
		kind, _ := object["type"].(string)
		if seen[id] || !airtableMCPFieldID.MatchString(id) || !validAirtableMCPLabel(name, 512) || !validAirtableMCPLabel(kind, 128) {
			return nil, errWorkspaceMCPReadResult
		}
		seen[id] = true
		fields = append(fields, airtableMCPField{ID: id, Name: name, Type: kind})
	}
	return fields, nil
}
