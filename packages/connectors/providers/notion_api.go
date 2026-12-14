package providers

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const notionAPIResponseLimit = 128 << 10

func notionAPIManifest() Manifest {
	return Manifest{
		Provider: oauth.NotionAPIProvider, Capability: domain.Files, APIVersion: notionAPIVersion,
		OriginKind: OriginFixed, Origin: "https://api.notion.com", CredentialHeader: "Authorization", CredentialScheme: "Bearer",
		TypedOnly: true, MaxRequestBytes: 1024, MaxResponseBytes: notionAPIResponseLimit,
		Operations: []OperationManifest{{
			Name: "files.notion_api.pages.get", Description: "Read the identifier and title of the selected Notion page.",
			Risk: domain.RiskRead, Method: http.MethodGet, Path: "/v1/pages/{page_id}", Body: BodyNone, Retry: noRetry,
			FixedQuery:  map[string]string{"filter_properties": "title"},
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		}},
	}
}

// ValidNotionAPIPageID checks Notion's canonical UUID spelling.
func ValidNotionAPIPageID(id string) bool {
	return len(id) == 36 && notionIDPattern.MatchString(id) &&
		id == strings.ToLower(id) && id != "00000000-0000-0000-0000-000000000000"
}

// ValidNotionAPIConfig checks the exact page selection before consent.
func ValidNotionAPIConfig(raw json.RawMessage) bool { return notionAPIPageID(raw) != "" }

func notionAPIPageID(raw json.RawMessage) string {
	decoded, err := decodeUniqueMCPJSON(raw, 128)
	config, ok := decoded.(map[string]any)
	if err != nil || !ok || len(config) != 1 {
		return ""
	}
	id, _ := config["page_id"].(string)
	if !ValidNotionAPIPageID(id) {
		return ""
	}
	return id
}

func projectNotionAPIPage(raw []byte, id string) map[string]string {
	decoded, err := decodeUniqueMCPJSON(raw, notionAPIResponseLimit)
	page, ok := decoded.(map[string]any)
	if err != nil || !ok || !ValidNotionAPIPageID(id) || page["object"] != "page" || page["id"] != id {
		return nil
	}
	properties, _ := page["properties"].(map[string]any)
	var title string
	for _, value := range properties {
		property, _ := value.(map[string]any)
		if property["type"] != "title" || property["id"] != "title" {
			continue
		}
		parts, _ := property["title"].([]any)
		if title != "" || len(parts) < 1 || len(parts) > 100 {
			return nil
		}
		var joined strings.Builder
		for _, part := range parts {
			richText, _ := part.(map[string]any)
			text, ok := richText["plain_text"].(string)
			if !ok || joined.Len()+len(text) > 2048 || strings.ContainsFunc(text, unicode.IsControl) {
				return nil
			}
			joined.WriteString(text)
		}
		title = joined.String()
		if strings.TrimSpace(title) == "" {
			return nil
		}
	}
	if title == "" {
		return nil
	}
	return map[string]string{"id": id, "title": title}
}
