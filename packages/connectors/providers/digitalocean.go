package providers

import (
	"bytes"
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

const DigitalOceanProjectOperation = "files.digitalocean.projects.get"

var digitalOceanProjectID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func ValidDigitalOceanProjectID(id string) bool { return digitalOceanProjectID.MatchString(id) }

func boundDigitalOceanProject(config json.RawMessage) string {
	value, err := decodeUniqueMCPJSON(config, 128)
	fields, ok := value.(map[string]any)
	id, _ := fields["project_id"].(string)
	if err != nil || !ok || len(fields) != 1 || !ValidDigitalOceanProjectID(id) {
		return ""
	}
	return id
}

type digitalOceanAdapter struct{ *ReviewedBatchAdapter }

func digitalOceanProjectOperation() domain.Operation {
	const description = "Read the identifier and name of the selected DigitalOcean project."
	return domain.Operation{
		Name: DigitalOceanProjectOperation, Description: description, Provider: oauth.DigitalOceanProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema:    json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		RequiredScopes: []string{oauth.DigitalOceanProjectScope}, Retry: domain.RetryPolicy{MaxAttempts: 1},
		Preview: domain.ActionPreview{Method: http.MethodGet, Path: "/v2/projects/{project_id}", Summary: description},
	}
}

func (a *digitalOceanAdapter) Operations() []domain.Operation {
	return append(a.ReviewedBatchAdapter.Operations(), digitalOceanProjectOperation())
}

func (a *digitalOceanAdapter) OperationsForConnection(connection domain.Connection) ([]domain.Operation, bool) {
	if len(connection.Config) == 0 || bytes.Equal(bytes.TrimSpace(connection.Config), []byte("{}")) {
		return a.ReviewedBatchAdapter.Operations(), false
	}
	if slices.Equal(connection.Scopes, []string{oauth.DigitalOceanProjectScope}) && boundDigitalOceanProject(connection.Config) != "" {
		return []domain.Operation{digitalOceanProjectOperation()}, true
	}
	return nil, true
}

func digitalOceanProject(inv domain.Invocation) (string, error) {
	if inv.ID == "" || inv.Operation.Provider != oauth.DigitalOceanProvider || inv.Operation.Capability != domain.Files ||
		inv.Operation.Risk != domain.RiskRead || inv.Operation.Mode != domain.OperationTyped ||
		inv.Connection.Provider != oauth.DigitalOceanProvider || inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil ||
		inv.Principal.BoundConnectionID != inv.Connection.ID || !slices.Contains(inv.Principal.ToolScope, DigitalOceanProjectOperation) ||
		!slices.Equal(inv.Connection.Scopes, []string{oauth.DigitalOceanProjectScope}) {
		return "", domain.ErrDenied
	}
	value, err := decodeUniqueMCPJSON(inv.Arguments, 128)
	args, ok := value.(map[string]any)
	id := boundDigitalOceanProject(inv.Connection.Config)
	if err != nil || !ok || len(args) != 0 || id == "" {
		return "", domain.ErrInvalidArguments
	}
	return id, nil
}

func (a *digitalOceanAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if inv.Operation.Name != DigitalOceanProjectOperation {
		return a.ReviewedBatchAdapter.Preview(inv)
	}
	if _, err := digitalOceanProject(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	return digitalOceanProjectOperation().Preview, nil
}

func (a *digitalOceanAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	private := inv.Operation.Name == DigitalOceanProjectOperation
	if err := inv.Credential.WithSecret(time.Now().UTC(), func(kind domain.CredentialKind, _ []byte) error {
		if (kind == domain.CredentialOAuth2Bearer) != private {
			return domain.ErrDenied
		}
		return nil
	}); err != nil {
		return domain.Result{}, domain.ErrDenied
	}
	if !private {
		return a.ReviewedBatchAdapter.Invoke(ctx, inv)
	}
	id, err := digitalOceanProject(inv)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.digitalocean.com/v2/projects/"+id, nil)
	if err != nil {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	req.Header.Set("Accept", "application/json")
	if err := inv.Credential.Apply(req.Header, "Authorization", "Bearer", time.Now().UTC()); err != nil {
		return domain.Result{}, domain.ErrDenied
	}
	// Use the reviewed adapter's fixed-origin transport with redirects disabled.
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
	body, tooLarge, err := readBounded(response.Body, limit)
	if err != nil || tooLarge {
		return fail("invalid_response")
	}
	value, err := decodeUniqueMCPJSON(body, limit)
	envelope, ok := value.(map[string]any)
	project, _ := envelope["project"].(map[string]any)
	name, _ := project["name"].(string)
	_, hasError := envelope["error"]
	_, hasErrors := envelope["errors"]
	if err != nil || !ok || hasError || hasErrors || project["id"] != id || len(name) > 1024 ||
		strings.TrimSpace(name) == "" || strings.ContainsFunc(name, unicode.IsControl) {
		return fail("invalid_response")
	}
	return domain.Result{Data: map[string]string{"id": id, "name": name}, ProviderStatus: http.StatusOK, Attempts: 1}, nil
}
