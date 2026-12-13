package providers

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

func (a *oauthMCPReadAdapter) sheetsTools() []workspaceMCPReadTool {
	return []workspaceMCPReadTool{a.tool(googleSheetsMCPValues, "get_values",
		"Read cell values from a spreadsheet ID and an A1 or R1C1 range.",
		[]string{"spreadsheet_id", "range"}, map[string]any{
			"spreadsheet_id": map[string]any{"type": "string", "pattern": driveMCPFileID.String()},
			"range":          map[string]any{"type": "string", "minLength": 1, "maxLength": 512},
		}, compileSheetsMCPValues)}
}

func compileSheetsMCPValues(args map[string]any, _ domain.Connection) (workspaceMCPReadCall, error) {
	id, _ := args["spreadsheet_id"].(string)
	selection, _ := args["range"].(string)
	if len(args) != 2 || !driveMCPFileID.MatchString(id) || !validSheetsMCPRange(selection) {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	return workspaceMCPReadCall{
		args: map[string]any{"spreadsheetId": id, "range": selection}, project: projectSheetsMCPValues,
	}, nil
}

func validSheetsMCPRange(raw string) bool {
	return len(raw) <= 512 && strings.TrimSpace(raw) != "" && !strings.ContainsFunc(raw, unicode.IsControl)
}

func projectSheetsMCPValues(value any) (any, error) {
	fields, ok := value.(map[string]any)
	selection, _ := fields["range"].(string)
	if !ok || !validSheetsMCPRange(selection) {
		return nil, errWorkspaceMCPReadResult
	}
	rows := []any{}
	if wire, present := fields["values"]; present {
		rows, ok = wire.([]any)
		const maxCells = 10_000
		if !ok || len(rows) > maxCells {
			return nil, errWorkspaceMCPReadResult
		}
		cells := 0
		for _, rawRow := range rows {
			row, ok := rawRow.([]any)
			cells += len(row)
			if !ok || cells > maxCells {
				return nil, errWorkspaceMCPReadResult
			}
			for _, cell := range row {
				switch cell.(type) {
				case nil, string, bool, json.Number:
				default:
					return nil, errWorkspaceMCPReadResult
				}
			}
		}
	}
	return map[string]any{"range": selection, "values": rows}, nil
}
