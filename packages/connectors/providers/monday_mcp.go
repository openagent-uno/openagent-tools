package providers

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	mondayMCPBoard                  = "files.monday_mcp.boards.get"
	maxMondayMCPID            int64 = 9_007_199_254_740_991 // The provider's input is a JavaScript number.
	mondayMCPBoardDescription       = "Read the name, groups and column definitions of a monday.com board by numeric ID."
)

func newMondayMCPAdapter(doer HTTPDoer) (*oauthMCPReadAdapter, error) {
	if doer == nil {
		return nil, errors.New("monday.com MCP transport is required")
	}
	a := &oauthMCPReadAdapter{
		provider: oauth.MondayMCPProvider, scope: oauth.MondayMCPReadScope,
		endpoint: oauth.MondayMCPResource, path: "/mcp", doer: doer,
	}
	a.tools = []workspaceMCPReadTool{mondayMCPBoardTool(a)}
	return a, nil
}

// MondayMCPBoardOperation describes the same read for either explicit
// private arguments or a board selected by the authenticated host at setup.
func MondayMCPBoardOperation(operation domain.Operation, hostSelected bool) domain.Operation {
	if operation.Provider != oauth.MondayMCPProvider || operation.Name != mondayMCPBoard {
		return operation
	}
	if hostSelected {
		operation.Description = "Read the name, groups and column definitions of the monday.com board selected at setup."
		operation.Preview.Summary = operation.Description
		operation.InputSchema = json.RawMessage(`{"additionalProperties":false,"properties":{},"type":"object"}`)
		return operation
	}
	adapter := oauthMCPReadAdapter{provider: oauth.MondayMCPProvider, scope: oauth.MondayMCPReadScope, path: "/mcp"}
	return mondayMCPBoardTool(&adapter).operation
}

func mondayMCPBoardTool(adapter *oauthMCPReadAdapter) workspaceMCPReadTool {
	return adapter.tool(mondayMCPBoard, "get_board_info", mondayMCPBoardDescription,
		[]string{"board_id"}, map[string]any{
			"board_id": map[string]any{"type": "integer", "minimum": 1, "maximum": maxMondayMCPID},
		}, compileMondayMCPBoard)
}

func compileMondayMCPBoard(args map[string]any, _ domain.Connection) (workspaceMCPReadCall, error) {
	raw, _ := args["board_id"].(json.Number)
	id, err := strconv.ParseInt(string(raw), 10, 64)
	if len(args) != 1 || err != nil || id < 1 || id > maxMondayMCPID {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	return workspaceMCPReadCall{
		args:    map[string]any{"boardId": id, "filters": map[string]any{"columns": map[string]bool{"only": true}}},
		project: func(value any) (any, error) { return projectMondayMCPBoard(value, strconv.FormatInt(id, 10)) },
	}, nil
}

func projectMondayMCPBoard(value any, id string) (any, error) {
	result, _ := value.(map[string]any)
	board, _ := result["board"].(map[string]any)
	name, _ := board["name"].(string)
	if board["id"] != id || !validMondayMCPText(name) {
		return nil, errWorkspaceMCPReadResult
	}
	out := map[string]any{"id": id, "name": name}
	for _, collection := range []string{"columns", "groups"} {
		rows, ok := board[collection].([]any)
		if !ok || len(rows) > 500 {
			return nil, errWorkspaceMCPReadResult
		}
		items := make([]map[string]string, 0, len(rows))
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			itemID, _ := row["id"].(string)
			title, _ := row["title"].(string)
			if !validMondayMCPText(itemID) || !validMondayMCPText(title) {
				return nil, errWorkspaceMCPReadResult
			}
			item := map[string]string{"id": itemID, "title": title}
			if collection == "columns" {
				kind, _ := row["type"].(string)
				if !validMondayMCPText(kind) {
					return nil, errWorkspaceMCPReadResult
				}
				item["type"] = kind
			}
			items = append(items, item)
		}
		out[collection] = items
	}
	return out, nil
}

func validMondayMCPText(value string) bool {
	return value != "" && len(value) <= 2048 && !strings.ContainsRune(value, 0)
}
