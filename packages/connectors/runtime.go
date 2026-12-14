package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

// Runtime receives already authorized host bindings. Tool arguments never select a credential.
type Runtime struct {
	adapters map[string]domain.Adapter
	entries  map[string]CatalogEntry
}

// NewRuntimeWithCatalog installs trusted server-side adapters and descriptors.
// Remote callers cannot register code or supply a replacement catalog. Existing
// NewRuntime callers retain the compiled catalog and operation contracts.
func NewRuntimeWithCatalog(entries []CatalogEntry, adapters []domain.Adapter) (*Runtime, error) {
	r := &Runtime{adapters: map[string]domain.Adapter{}, entries: map[string]CatalogEntry{}}
	for _, a := range adapters {
		if a == nil || a.Provider() == "" || r.adapters[a.Provider()] != nil {
			return nil, errors.New("invalid adapter registry")
		}
		for _, op := range a.Operations() {
			if op.Validate() != nil || op.Provider != a.Provider() || op.Capability != a.Capability() {
				return nil, errors.New("invalid adapter operation")
			}
		}
		r.adapters[a.Provider()] = a
	}
	for _, entry := range entries {
		if entry.ID == "" || r.entries[entry.ID].ID != "" {
			return nil, errors.New("invalid connector registry")
		}
		// Clone slices and raw schemas so the installed registry cannot drift when
		// a caller later edits its construction input.
		data, err := json.Marshal(entry)
		if err != nil {
			return nil, errors.New("invalid connector registry")
		}
		var copy CatalogEntry
		if json.Unmarshal(data, &copy) != nil {
			return nil, errors.New("invalid connector registry")
		}
		r.entries[copy.ID] = copy
	}
	return r, nil
}

// Operations returns secret-free descriptions from the actual executing
// adapters, never caller-supplied tool definitions.
func (r *Runtime) Operations(provider string) []domain.Operation {
	a := r.adapters[provider]
	if a == nil {
		return nil
	}
	var out []domain.Operation
	for _, op := range a.Operations() {
		if op.InternalOnly {
			continue
		}
		data, _ := json.Marshal(op)
		var copy domain.Operation
		if json.Unmarshal(data, &copy) == nil {
			out = append(out, copy)
		}
	}
	return out
}

func NewRuntime(client providers.HTTPDoer) (*Runtime, error) {
	if client == nil {
		return NewRuntimeWithCatalog(compiledCatalog(), providers.Catalog())
	}
	adapters, err := providers.CatalogWithDoer(client)
	if err != nil {
		return nil, err
	}
	return NewRuntimeWithCatalog(compiledCatalog(), adapters)
}

type Binding struct {
	CatalogID  string            `json:"catalog_id"`
	Connection domain.Connection `json:"connection"`
	Principal  domain.Principal  `json:"principal"`
	AllowWrite bool              `json:"allow_write"`
}
type Call struct {
	Binding        Binding           `json:"binding"`
	Tool           string            `json:"tool"`
	Arguments      json.RawMessage   `json:"arguments"`
	Credential     domain.Credential `json:"credential"`
	InvocationID   string            `json:"invocation_id"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
}

func (r *Runtime) Tools(binding Binding) ([]domain.Operation, error) {
	item, ok := r.entries[binding.CatalogID]
	if !ok || !item.Available || item.NativeKind != "" || item.Provider != binding.Connection.Provider || item.Capability != string(binding.Connection.Capability) {
		return nil, domain.ErrDenied
	}
	if binding.Connection.Validate(binding.Principal.WorkspaceID, binding.Connection.Capability) != nil {
		return nil, domain.ErrDenied
	}
	adapter := r.adapters[item.Provider]
	if adapter == nil {
		return nil, domain.ErrUnsupported
	}
	allowed := map[string]bool{}
	for _, tool := range item.ReadTools {
		allowed[tool] = true
	}
	if binding.AllowWrite {
		for _, tool := range item.AgentTools {
			allowed[tool] = true
		}
	}
	tools := []domain.Operation{}
	var operations []domain.Operation
	var bound bool
	if policy, ok := adapter.(domain.ConnectionOperationPolicy); ok {
		operations, bound = policy.OperationsForConnection(binding.Connection)
	} else {
		operations = adapter.Operations()
	}
	if bound && binding.Principal.BoundConnectionID != binding.Connection.ID {
		return nil, domain.ErrDenied
	}
	for _, tool := range operations {
		admitted := allowed[tool.Name]
		if bound {
			admitted = tool.Mode == domain.OperationTyped && tool.Risk == domain.RiskRead &&
				slices.Contains(binding.Principal.ToolScope, tool.Name)
		}
		scopesGranted := domain.GrantsScopes(binding.Connection.Scopes, tool.RequiredScopes)
		if policy, ok := adapter.(domain.OperationScopePolicy); ok {
			scopesGranted = policy.OperationScopesGranted(binding.Connection.Scopes, tool.Name)
		}
		if admitted && !tool.InternalOnly && scopesGranted {
			tools = append(tools, tool)
		}
	}
	return tools, nil
}
func (r *Runtime) prepareInvocation(call Call) (domain.Invocation, error) {
	tools, err := r.Tools(call.Binding)
	if err != nil {
		return domain.Invocation{}, err
	}
	var selected *domain.Operation
	for _, tool := range tools {
		if tool.Name == call.Tool {
			copy := tool
			selected = &copy
			break
		}
	}
	if selected == nil {
		return domain.Invocation{}, domain.ErrDenied
	}
	item := r.entries[call.Binding.CatalogID]
	_, credentialFree := r.adapters[item.Provider].(domain.CredentialFreeAdapter)
	if item.Auth == "none" {
		if !credentialFree || !call.Credential.IsNone() {
			return domain.Invocation{}, domain.ErrDenied
		}
	} else if call.Credential.IsNone() {
		return domain.Invocation{}, domain.ErrDenied
	}
	if call.InvocationID == "" || len(call.InvocationID) > 256 {
		return domain.Invocation{}, domain.ErrInvalidArguments
	}
	if len(call.Arguments) == 0 {
		call.Arguments = json.RawMessage(`{}`)
	}
	var arguments map[string]json.RawMessage
	if json.Unmarshal(call.Arguments, &arguments) != nil || arguments == nil {
		return domain.Invocation{}, domain.ErrInvalidArguments
	}
	if raw, exists := arguments["connection_id"]; exists {
		var id string
		if json.Unmarshal(raw, &id) != nil || id != call.Binding.Connection.ID {
			return domain.Invocation{}, domain.ErrDenied
		}
	}
	return domain.Invocation{ID: call.InvocationID, Principal: call.Binding.Principal, Connection: call.Binding.Connection,
		Credential: call.Credential, Operation: *selected, Arguments: call.Arguments, RequestedAt: time.Now().UTC(), Idempotency: call.IdempotencyKey}, nil
}

func (r *Runtime) Invoke(ctx context.Context, call Call) (domain.Result, error) {
	inv, err := r.prepareInvocation(call)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	result, err := r.adapters[inv.Connection.Provider].Invoke(ctx, inv)
	if err != nil {
		if safe := calendarMailFailure(call.Binding.Connection.Provider, err); safe != nil {
			return domain.Result{}, safe
		}
		return domain.Result{}, errors.New("connector provider request failed")
	}
	return result, nil
}

// Only the reviewed calendar/mail, Microsoft files and Postiz contracts expose these finite signals.
// Copy just the class and HTTP status: wrapped messages, request identifiers,
// byte counts and the provider's original error object never cross this boundary.
func calendarMailFailure(provider string, err error) *domain.ProviderError {
	if provider != "google_calendar" && provider != "outlook_mail" && provider != "outlook_calendar" && provider != "onedrive" && provider != "sharepoint" && provider != "postiz" {
		return nil
	}
	var failure *domain.ProviderError
	if !errors.As(err, &failure) || failure == nil {
		return nil
	}
	if provider == "postiz" && failure.Kind != "provider_error" && failure.Kind != "rate_limited" && failure.Kind != "network_error" {
		return nil
	}
	valid := false
	switch failure.Kind {
	case "sync_reset_required", "resource_gone":
		valid = failure.StatusCode == 410
	case "version_conflict":
		valid = failure.StatusCode == 412
	case "rate_limited":
		valid = failure.StatusCode == 429
	case "provider_permission":
		valid = failure.StatusCode == 401 || failure.StatusCode == 403
	case "network_error":
		valid = failure.StatusCode == 0
	case "invalid_response", "provider_error":
		valid = failure.StatusCode >= 100 && failure.StatusCode <= 599
	}
	if !valid {
		return nil
	}
	return &domain.ProviderError{Kind: failure.Kind, StatusCode: failure.StatusCode}
}
