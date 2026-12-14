package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const TodoistProjectOperation = "files.todoist.projects.get"

var todoistProjectID = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)

func ValidTodoistProjectID(id string) bool { return todoistProjectID.MatchString(id) }

func BoundTodoistProject(config json.RawMessage) string {
	raw, err := decodeUniqueMCPJSON(config, 128)
	values, ok := raw.(map[string]any)
	id, _ := values["project_id"].(string)
	if err != nil || !ok || len(values) != 1 || !ValidTodoistProjectID(id) {
		return ""
	}
	return id
}

type todoistAdapter struct{ *ReviewedBatchAdapter }

func todoistProjectOperation() domain.Operation {
	const description = "Read the name of the selected Todoist project."
	return domain.Operation{
		Name: TodoistProjectOperation, Description: description, Provider: oauth.TodoistProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema:    json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		RequiredScopes: []string{oauth.TodoistReadScope}, Retry: domain.RetryPolicy{MaxAttempts: 1},
		Preview: domain.ActionPreview{Method: http.MethodGet, Path: "/api/v1/projects/{project_id}", Summary: description},
	}
}

func (a *todoistAdapter) Operations() []domain.Operation {
	return append(a.ReviewedBatchAdapter.Operations(), todoistProjectOperation())
}

func (a *todoistAdapter) OperationsForConnection(connection domain.Connection) ([]domain.Operation, bool) {
	if slices.Equal(connection.Scopes, []string{oauth.TodoistReadScope}) && BoundTodoistProject(connection.Config) != "" {
		return []domain.Operation{todoistProjectOperation()}, true
	}
	return a.ReviewedBatchAdapter.Operations(), false
}

func todoistProject(inv domain.Invocation) (string, error) {
	if inv.Operation.Provider != oauth.TodoistProvider || inv.Operation.Capability != domain.Files ||
		inv.Operation.Risk != domain.RiskRead || inv.Operation.Mode != domain.OperationTyped ||
		inv.Connection.Provider != oauth.TodoistProvider || inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil ||
		!slices.Equal(inv.Connection.Scopes, []string{oauth.TodoistReadScope}) {
		return "", domain.ErrDenied
	}
	raw, err := decodeUniqueMCPJSON(inv.Arguments, 1024)
	args, ok := raw.(map[string]any)
	id := BoundTodoistProject(inv.Connection.Config)
	if err != nil || !ok || len(args) != 0 || id == "" {
		return "", domain.ErrInvalidArguments
	}
	return id, nil
}

func (a *todoistAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if inv.Operation.Name != TodoistProjectOperation {
		return a.ReviewedBatchAdapter.Preview(inv)
	}
	if _, err := todoistProject(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	return todoistProjectOperation().Preview, nil
}

func (a *todoistAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	if inv.Operation.Name != TodoistProjectOperation {
		return a.ReviewedBatchAdapter.Invoke(ctx, inv)
	}
	id, err := todoistProject(inv)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.todoist.com/api/v1/projects/"+id, nil)
	if err != nil {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/json")
	if err = inv.Credential.Apply(req.Header, "Authorization", "Bearer", time.Now().UTC()); err != nil {
		return domain.Result{}, domain.ErrDenied
	}
	// The reviewed batch adapter already owns a no-redirect fixed-origin transport.
	response, err := a.http.doer.Do(req)
	if err != nil || response == nil || response.Body == nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return domain.Result{}, &domain.ProviderError{Kind: "network_error", Attempts: 1}
	}
	defer response.Body.Close()
	fail := func(kind string) (domain.Result, error) {
		return domain.Result{}, &domain.ProviderError{Kind: kind, StatusCode: response.StatusCode, Attempts: 1}
	}
	if response.StatusCode != http.StatusOK {
		return fail("provider_error")
	}
	const limit = 64 << 10
	data, tooLarge, err := readBounded(response.Body, limit)
	if err != nil || tooLarge {
		return fail("invalid_response")
	}
	raw, err := decodeUniqueMCPJSON(data, limit)
	value, ok := raw.(map[string]any)
	name, _ := value["name"].(string)
	_, hasError := value["error"]
	_, hasErrors := value["errors"]
	if err != nil || !ok || hasError || hasErrors || value["id"] != id || len(name) > 2048 ||
		strings.TrimSpace(name) == "" || strings.ContainsFunc(name, unicode.IsControl) {
		return fail("invalid_response")
	}
	return domain.Result{Data: map[string]string{"name": name}, ProviderStatus: http.StatusOK, Attempts: 1}, nil
}
