package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	GoogleDriveMCPEndpoint = "https://drivemcp.googleapis.com/mcp/v1self"
	driveMCPSearch         = "files.google_drive_mcp.search"
	driveMCPGet            = "files.google_drive_mcp.files.get"
)

var driveMCPFileID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

type GoogleDriveMCPAdapter struct{ doer HTTPDoer }

// NewGoogleDriveMCPAdapter uses the official fixed self-mode endpoint. A host
// supplies trusted transport, never a destination or MCP tool name.
func NewGoogleDriveMCPAdapter(doer HTTPDoer) (*GoogleDriveMCPAdapter, error) {
	if doer == nil {
		return nil, errors.New("Google Drive MCP transport is required")
	}
	return &GoogleDriveMCPAdapter{doer: doer}, nil
}

func (*GoogleDriveMCPAdapter) Provider() string              { return oauth.GoogleDriveMCPProvider }
func (*GoogleDriveMCPAdapter) Capability() domain.Capability { return domain.Files }

func (a *GoogleDriveMCPAdapter) Operations() []domain.Operation {
	return []domain.Operation{
		a.operation(driveMCPSearch, "search_files", "Find Drive files by title and return file metadata.", "name_contains", map[string]any{
			"name_contains": map[string]any{"type": "string", "minLength": 1, "maxLength": 512},
			"page_size":     map[string]any{"type": "integer", "minimum": 1, "maximum": 50},
			"page_token":    map[string]any{"type": "string", "minLength": 1, "maxLength": 4096},
		}),
		a.operation(driveMCPGet, "get_file_metadata", "Read metadata for an exact Drive file ID.", "file_id", map[string]any{
			"file_id": map[string]any{"type": "string", "pattern": driveMCPFileID.String()},
		}),
	}
}

func (a *GoogleDriveMCPAdapter) operation(name, remote, description, required string, properties map[string]any) domain.Operation {
	properties["connection_id"] = map[string]any{"type": "string"}
	properties["provider"] = map[string]any{"type": "string", "enum": []string{a.Provider()}}
	schema, _ := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": properties, "required": []string{required},
	})
	return domain.Operation{
		Name: name, Description: description, Provider: a.Provider(), Capability: a.Capability(),
		Risk: domain.RiskRead, Mode: domain.OperationTyped, InputSchema: schema,
		RequiredScopes: []string{oauth.GoogleDriveMCPReadOnlyScope}, Retry: domain.RetryPolicy{MaxAttempts: 1},
		Preview: domain.ActionPreview{Method: http.MethodPost, Path: "/mcp/v1self#tools/call:" + remote, Summary: description},
	}
}

type driveMCPCall struct {
	remote   string
	args     map[string]any
	pageSize int
	fileID   string
}

func (a *GoogleDriveMCPAdapter) compile(inv domain.Invocation) (driveMCPCall, error) {
	if inv.Connection.Provider != a.Provider() || inv.Operation.Provider != a.Provider() ||
		inv.Operation.Capability != a.Capability() || inv.Operation.Mode != domain.OperationTyped ||
		inv.Operation.Risk != domain.RiskRead ||
		inv.Connection.Validate(inv.Principal.WorkspaceID, a.Capability()) != nil {
		return driveMCPCall{}, domain.ErrDenied
	}
	scopes := inv.Connection.Scopes
	if len(scopes) != 1 || scopes[0] != oauth.GoogleDriveMCPReadOnlyScope {
		return driveMCPCall{}, domain.ErrDenied
	}
	decoded, err := decodeUniqueMCPJSON(inv.Arguments, workspaceMCPMaxRequest)
	args, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return driveMCPCall{}, domain.ErrInvalidArguments
	}
	if id, present := args["connection_id"]; present && id != inv.Connection.ID {
		return driveMCPCall{}, domain.ErrDenied
	}
	if provider, present := args["provider"]; present && provider != a.Provider() {
		return driveMCPCall{}, domain.ErrDenied
	}
	delete(args, "connection_id")
	delete(args, "provider")
	call := driveMCPCall{args: map[string]any{"excludeContentSnippets": true}}
	switch inv.Operation.Name {
	case driveMCPGet:
		id, ok := args["file_id"].(string)
		if !ok || !driveMCPFileID.MatchString(id) || len(args) != 1 {
			return driveMCPCall{}, domain.ErrInvalidArguments
		}
		call.remote, call.fileID = "get_file_metadata", id
		call.args["fileId"] = id
	case driveMCPSearch:
		title, ok := args["name_contains"].(string)
		if !ok || len(title) > 512 || strings.TrimSpace(title) == "" || strings.ContainsFunc(title, unicode.IsControl) {
			return driveMCPCall{}, domain.ErrInvalidArguments
		}
		// The caller supplies a title, not Drive query syntax.
		escaped := strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(title)
		call.remote, call.pageSize = "search_files", 20
		call.args["query"] = "title contains '" + escaped + "' and trashed = false"
		for name, value := range args {
			switch name {
			case "name_contains":
			case "page_size":
				number, ok := value.(json.Number)
				size, err := strconv.Atoi(string(number))
				if !ok || err != nil || size < 1 || size > 50 {
					return driveMCPCall{}, domain.ErrInvalidArguments
				}
				call.pageSize = size
			case "page_token":
				token, ok := value.(string)
				if !ok || !validDriveMCPPageToken(token) {
					return driveMCPCall{}, domain.ErrInvalidArguments
				}
				call.args["pageToken"] = token
			default:
				return driveMCPCall{}, domain.ErrInvalidArguments
			}
		}
		call.args["pageSize"] = call.pageSize
	default:
		return driveMCPCall{}, domain.ErrUnsupported
	}
	return call, nil
}

func validDriveMCPPageToken(token string) bool {
	return len(token) > 0 && len(token) <= 4096 &&
		!strings.ContainsFunc(token, func(r rune) bool { return r < 0x21 || r > 0x7e })
}

func (a *GoogleDriveMCPAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if _, err := a.compile(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	for _, operation := range a.Operations() {
		if operation.Name == inv.Operation.Name {
			return operation.Preview, nil
		}
	}
	return domain.ActionPreview{}, domain.ErrUnsupported
}

func (a *GoogleDriveMCPAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	call, err := a.compile(inv)
	if err != nil {
		return domain.Result{}, err
	}
	if !domain.ValidResourceID(inv.ID) {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	err = inv.Credential.WithSecret(time.Now(), func(kind domain.CredentialKind, _ []byte) error {
		if kind != domain.CredentialOAuth2Bearer {
			return domain.ErrDenied
		}
		return nil
	})
	if err != nil {
		return domain.Result{}, &domain.ProviderError{Kind: "credential_error", Attempts: 1}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := newWorkspaceMCPClient(GoogleDriveMCPEndpoint, a.doer, inv.Credential)
	result, err := client.invoke(ctx, inv.ID, call.remote, call.args)
	if err != nil {
		return domain.Result{}, err
	}
	data, err := driveMCPData(result, call)
	if err != nil {
		return domain.Result{}, client.failure("provider_operation_error")
	}
	return domain.Result{
		Data: data, ProviderID: client.providerID, ProviderStatus: client.status, Attempts: 1,
		RequestBytes: client.requestBytes, ResponseBytes: client.responseBytes,
		Metadata: map[string]string{"provider": a.Provider(), "protocol": "mcp", "remote_tool": call.remote},
	}, nil
}

var errDriveMCPResult = errors.New("invalid Drive MCP result")

type driveMCPFile struct {
	ID           string `json:"id"`
	Title        string `json:"title,omitempty"`
	MIMEType     string `json:"mimeType,omitempty"`
	ModifiedTime string `json:"modifiedTime,omitempty"`
}

func projectDriveMCPFile(value any) (driveMCPFile, error) {
	fields, ok := value.(map[string]any)
	id, _ := fields["id"].(string)
	if !ok || !driveMCPFileID.MatchString(id) {
		return driveMCPFile{}, errDriveMCPResult
	}
	file := driveMCPFile{ID: id}
	for name, field := range map[string]*string{"title": &file.Title, "mimeType": &file.MIMEType, "modifiedTime": &file.ModifiedTime} {
		raw, present := fields[name]
		if !present {
			continue
		}
		text, ok := raw.(string)
		if !ok || len(text) > 2048 || strings.ContainsRune(text, 0) {
			return driveMCPFile{}, errDriveMCPResult
		}
		*field = text
	}
	return file, nil
}

func driveMCPData(result map[string]any, call driveMCPCall) (any, error) {
	for key, value := range result {
		if key != "content" && key != "structuredContent" && !(key == "isError" && value == false) {
			return nil, errDriveMCPResult
		}
	}
	value, structured := result["structuredContent"]
	if !structured {
		content, ok := result["content"].([]any)
		if !ok || len(content) != 1 {
			return nil, errDriveMCPResult
		}
		block, ok := content[0].(map[string]any)
		text, textOK := block["text"].(string)
		if !ok || block["type"] != "text" || !textOK {
			return nil, errDriveMCPResult
		}
		var err error
		value, err = decodeUniqueMCPJSON([]byte(text), workspaceMCPMaxResponse)
		if err != nil {
			return nil, errDriveMCPResult
		}
	}
	if call.fileID != "" {
		file, err := projectDriveMCPFile(value)
		if err != nil || file.ID != call.fileID {
			return nil, errDriveMCPResult
		}
		return file, nil
	}
	page, ok := value.(map[string]any)
	if !ok {
		return nil, errDriveMCPResult
	}
	files := []driveMCPFile{}
	out := map[string]any{}
	for key, field := range page {
		switch key {
		case "files":
			rows, ok := field.([]any)
			if !ok || len(rows) > call.pageSize {
				return nil, errDriveMCPResult
			}
			for _, row := range rows {
				file, err := projectDriveMCPFile(row)
				if err != nil {
					return nil, err
				}
				files = append(files, file)
			}
		case "nextPageToken":
			token, ok := field.(string)
			if !ok || (token != "" && !validDriveMCPPageToken(token)) {
				return nil, errDriveMCPResult
			}
			if token != "" {
				out["nextPageToken"] = token
			}
		default:
			return nil, errDriveMCPResult
		}
	}
	out["files"] = files
	return out, nil
}
