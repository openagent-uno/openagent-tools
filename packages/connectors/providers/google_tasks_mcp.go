package providers

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

func (a *oauthMCPReadAdapter) tasksTools() []workspaceMCPReadTool {
	pageSize := map[string]any{"type": "integer", "minimum": 1, "maximum": 100}
	return []workspaceMCPReadTool{
		a.tool(googleTasksMCPLists, "list_task_lists", "Read the connected account's task lists.", nil,
			map[string]any{"page_size": pageSize}, compileTasksMCPLists),
		a.tool(googleTasksMCPTasks, "list_tasks", "Read open tasks in a task list by its MCP ID or ~default.",
			[]string{"task_list_id"}, map[string]any{
				"task_list_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 1024},
				"page_size":    pageSize,
				"page_token":   map[string]any{"type": "string", "minLength": 1, "maxLength": 4096},
			}, compileTasksMCPTasks),
	}
}

func tasksMCPPageSize(args map[string]any) (int, error) {
	if raw, present := args["page_size"]; present {
		value, _ := raw.(json.Number)
		size, err := strconv.Atoi(string(value))
		if err != nil || size < 1 || size > 100 {
			return 0, domain.ErrInvalidArguments
		}
		delete(args, "page_size")
		return size, nil
	}
	return 100, nil
}

func compileTasksMCPLists(args map[string]any, _ domain.Connection) (workspaceMCPReadCall, error) {
	size, err := tasksMCPPageSize(args)
	if err != nil || len(args) != 0 {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	return workspaceMCPReadCall{
		args: map[string]any{"pageSize": size}, project: func(value any) (any, error) {
			return projectTasksMCPPage(value, size, "", true)
		},
	}, nil
}

func compileTasksMCPTasks(args map[string]any, _ domain.Connection) (workspaceMCPReadCall, error) {
	size, err := tasksMCPPageSize(args)
	list, _ := args["task_list_id"].(string)
	if err != nil || !validTasksMCPID(list) {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	wire := map[string]any{"pageSize": size, "filter": map[string]any{"taskListId": list}}
	for key, value := range args {
		switch key {
		case "task_list_id":
		case "page_token":
			token, _ := value.(string)
			if !validWorkspaceMCPPageToken(token) {
				return workspaceMCPReadCall{}, domain.ErrInvalidArguments
			}
			wire["pageToken"] = token
		default:
			return workspaceMCPReadCall{}, domain.ErrInvalidArguments
		}
	}
	return workspaceMCPReadCall{
		args: wire, project: func(value any) (any, error) {
			return projectTasksMCPPage(value, size, list, false)
		},
	}, nil
}

func validTasksMCPID(value string) bool {
	return len(value) > 0 && len(value) <= 1024 &&
		!strings.ContainsFunc(value, func(r rune) bool { return r < 0x21 || r > 0x7e })
}

func projectTasksMCPPage(value any, size int, list string, listCatalog bool) (any, error) {
	fields, ok := value.(map[string]any)
	if !ok {
		return nil, errWorkspaceMCPReadResult
	}
	itemsKey := "tasks"
	out := map[string]any{}
	if listCatalog {
		itemsKey = "taskLists"
		if raw, present := fields["hasMoreItems"]; present {
			flag, ok := raw.(bool)
			if !ok {
				return nil, errWorkspaceMCPReadResult
			}
			out["hasMoreItems"] = flag
		}
	} else if raw, present := fields["nextPageToken"]; present {
		token, ok := raw.(string)
		if !ok || (token != "" && !validWorkspaceMCPPageToken(token)) {
			return nil, errWorkspaceMCPReadResult
		}
		if token != "" {
			out["nextPageToken"] = token
		}
	}
	items := []map[string]any{}
	if raw, present := fields[itemsKey]; present {
		rows, ok := raw.([]any)
		if !ok || len(rows) > size {
			return nil, errWorkspaceMCPReadResult
		}
		for _, row := range rows {
			item, err := projectTasksMCPItem(row, list, listCatalog)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
	}
	out[itemsKey] = items
	return out, nil
}

func projectTasksMCPItem(raw any, list string, listCatalog bool) (map[string]any, error) {
	fields, ok := raw.(map[string]any)
	id, _ := fields["id"].(string)
	if !ok || !validTasksMCPID(id) {
		return nil, errWorkspaceMCPReadResult
	}
	out := map[string]any{"id": id}
	stringsToProject := []string{"title", "lastModified"}
	if !listCatalog {
		stringsToProject = append(stringsToProject, "description", "scheduledDate", "deadlineDate")
		if raw, present := fields["taskListId"]; present {
			actual, _ := raw.(string)
			if !validTasksMCPID(actual) || (list != "~default" && actual != list) {
				return nil, errWorkspaceMCPReadResult
			}
			out["taskListId"] = actual
		}
	}
	for _, key := range stringsToProject {
		if raw, present := fields[key]; present {
			text, ok := raw.(string)
			if !ok || len(text) > 16<<10 || strings.ContainsRune(text, 0) {
				return nil, errWorkspaceMCPReadResult
			}
			out[key] = text
		}
	}
	return out, nil
}
