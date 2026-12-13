package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	workspaceMCPContinuationVersion = 1
	workspaceMCPContinuationLimit   = 20 << 10
	workspaceMCPAllowOption         = "allow-once"
	workspaceMCPDenyOption          = "deny-once"
)

// workspaceMCPReadContinuation encodes only the provider's continuation and a
// digest over the approved typed request. The destination, credentials and
// arguments always come from the current host-admitted invocation.
type workspaceMCPReadContinuation struct {
	Version      int       `json:"version"`
	Binding      string    `json:"binding_sha256"`
	RequestState string    `json:"request_state"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type workspaceMCPInteractiveRead struct {
	doer   *http.Client
	remote string
	call   workspaceMCPReadCall
}

func workspaceMCPFormHTTP(doer HTTPDoer) (*http.Client, bool) {
	client, ok := doer.(*http.Client)
	return client, ok && client != nil
}

func workspaceMCPReadBinding(inv domain.Invocation, remote string, args json.RawMessage) string {
	data, _ := json.Marshal(struct {
		Provider, Operation, Tool, Invocation, Connection, Workspace, Actor string
		Scopes                                                              []string
		Arguments                                                           json.RawMessage
	}{
		Provider: inv.Connection.Provider, Operation: inv.Operation.Name, Tool: remote,
		Invocation: inv.ID, Connection: inv.Connection.ID, Workspace: inv.Principal.WorkspaceID,
		Actor: inv.Principal.ActorID, Scopes: inv.Connection.Scopes, Arguments: args,
	})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func workspaceMCPOption(decision workspaceMCPFormDecision) (id string, allows bool) {
	switch decision {
	case workspaceMCPAllowOnce:
		return workspaceMCPAllowOption, true
	case workspaceMCPDenyOnce:
		return workspaceMCPDenyOption, false
	default:
		return "", false
	}
}

func workspaceMCPProviderDecision(decision domain.ElicitationDecision) (workspaceMCPFormDecision, error) {
	if !decision.Valid() {
		return "", domain.ErrDenied
	}
	switch decision.Action {
	case domain.ElicitationAccept:
		switch decision.OptionID {
		case workspaceMCPAllowOption:
			return workspaceMCPAllowOnce, nil
		case workspaceMCPDenyOption:
			return workspaceMCPDenyOnce, nil
		}
	case domain.ElicitationDecline:
		return workspaceMCPDecline, nil
	case domain.ElicitationCancel:
		return workspaceMCPCancel, nil
	}
	return "", domain.ErrDenied
}

func (read workspaceMCPInteractiveRead) invoke(ctx context.Context, inv domain.Invocation) (domain.Result, *domain.ElicitationChallenge, error) {
	client, err := newWorkspaceMCPFormClient(inv.Connection.Provider, read.doer, inv.Credential)
	if err != nil {
		return domain.Result{}, nil, err
	}
	outcome, err := client.invoke(ctx, inv.ID, read.remote, read.call.args)
	if err != nil {
		return domain.Result{}, nil, err
	}
	if outcome.challenge == nil {
		result, err := read.project(inv, outcome.data)
		return result, nil, err
	}
	challenge := outcome.challenge
	form := &domain.ElicitationChallenge{
		Message: challenge.prompt.message, Question: challenge.prompt.question, ExpiresAt: challenge.expires.UTC(),
	}
	for _, option := range challenge.prompt.options {
		id, allows := workspaceMCPOption(option.decision)
		if id == "" {
			return domain.Result{}, nil, domain.ErrDenied
		}
		form.Options = append(form.Options, domain.ElicitationOption{ID: id, Label: option.label, Allows: allows})
	}
	form.State, err = json.Marshal(workspaceMCPReadContinuation{
		Version: workspaceMCPContinuationVersion, Binding: workspaceMCPReadBinding(inv, read.remote, challenge.arguments),
		RequestState: challenge.state, ExpiresAt: form.ExpiresAt,
	})
	if err != nil || len(form.State) > workspaceMCPContinuationLimit {
		return domain.Result{}, nil, domain.ErrDenied
	}
	return domain.Result{}, form, nil
}

func (read workspaceMCPInteractiveRead) resume(ctx context.Context, inv domain.Invocation, encoded []byte, decision domain.ElicitationDecision) (domain.Result, error) {
	providerDecision, err := workspaceMCPProviderDecision(decision)
	if err != nil {
		return domain.Result{}, err
	}
	object, err := decodeUniqueMCPJSON(encoded, workspaceMCPContinuationLimit)
	if err != nil || workspaceMCPFormObject(object, "version", "binding_sha256", "request_state", "expires_at") == nil {
		return domain.Result{}, domain.ErrDenied
	}
	var state workspaceMCPReadContinuation
	now := time.Now()
	if json.Unmarshal(encoded, &state) != nil || state.Version != workspaceMCPContinuationVersion ||
		!now.Before(state.ExpiresAt) || now.Add(workspaceMCPFormLifetime).Before(state.ExpiresAt) {
		return domain.Result{}, domain.ErrDenied
	}
	args, err := freezeWorkspaceMCPFormArguments(read.call.args)
	if err != nil || state.Binding != workspaceMCPReadBinding(inv, read.remote, args) {
		return domain.Result{}, domain.ErrDenied
	}
	client, err := newWorkspaceMCPFormClient(inv.Connection.Provider, read.doer, inv.Credential)
	if err != nil {
		return domain.Result{}, err
	}
	if !client.validState(state.RequestState) {
		return domain.Result{}, domain.ErrDenied
	}
	// Central has already consumed the durable record. Rebuilding the original
	// wire request must not perform discovery or submit an initial call again.
	data, err := client.resume(ctx, &workspaceMCPFormChallenge{
		client: client, id: inv.ID, tool: read.remote, arguments: args,
		state: state.RequestState, expires: state.ExpiresAt, spent: new(atomic.Bool),
	}, providerDecision)
	if err != nil {
		return domain.Result{}, err
	}
	return read.project(inv, data)
}

func (read workspaceMCPInteractiveRead) project(inv domain.Invocation, data any) (domain.Result, error) {
	projected, err := read.call.project(data)
	if err != nil {
		return domain.Result{}, &domain.ProviderError{Kind: "provider_operation_error", Attempts: 1}
	}
	return domain.Result{
		Data: projected, Attempts: 1,
		Metadata: map[string]string{"provider": inv.Connection.Provider, "protocol": "mcp", "remote_tool": read.remote},
	}, nil
}

func (a *googleWorkspaceMCPReadAdapter) ElicitationAvailable() bool {
	_, ok := workspaceMCPFormHTTP(a.doer)
	return ok
}

func (a *googleWorkspaceMCPReadAdapter) interactiveRead(inv domain.Invocation) (workspaceMCPInteractiveRead, error) {
	tool, call, err := a.compile(inv)
	client, _ := workspaceMCPFormHTTP(a.doer)
	return workspaceMCPInteractiveRead{doer: client, remote: tool.remote, call: call}, err
}

func (a *googleWorkspaceMCPReadAdapter) InvokeInteractive(ctx context.Context, inv domain.Invocation) (domain.Result, *domain.ElicitationChallenge, error) {
	read, err := a.interactiveRead(inv)
	if err != nil {
		return domain.Result{}, nil, err
	}
	return read.invoke(ctx, inv)
}

func (a *googleWorkspaceMCPReadAdapter) ResumeInteractive(ctx context.Context, inv domain.Invocation, state []byte, decision domain.ElicitationDecision) (domain.Result, error) {
	read, err := a.interactiveRead(inv)
	if err != nil {
		return domain.Result{}, err
	}
	return read.resume(ctx, inv, state, decision)
}

func (a *GoogleCalendarMCPAdapter) ElicitationAvailable() bool {
	_, ok := workspaceMCPFormHTTP(a.doer)
	return ok
}

func (a *GoogleCalendarMCPAdapter) interactiveRead(inv domain.Invocation) (workspaceMCPInteractiveRead, error) {
	call, err := a.compile(inv)
	client, _ := workspaceMCPFormHTTP(a.doer)
	return workspaceMCPInteractiveRead{doer: client, remote: call.remote, call: workspaceMCPReadCall{
		args: call.args, project: func(value any) (any, error) {
			return calendarMCPData(map[string]any{"structuredContent": value}, call)
		},
	}}, err
}

func (a *GoogleCalendarMCPAdapter) InvokeInteractive(ctx context.Context, inv domain.Invocation) (domain.Result, *domain.ElicitationChallenge, error) {
	read, err := a.interactiveRead(inv)
	if err != nil {
		return domain.Result{}, nil, err
	}
	return read.invoke(ctx, inv)
}

func (a *GoogleCalendarMCPAdapter) ResumeInteractive(ctx context.Context, inv domain.Invocation, state []byte, decision domain.ElicitationDecision) (domain.Result, error) {
	read, err := a.interactiveRead(inv)
	if err != nil {
		return domain.Result{}, err
	}
	return read.resume(ctx, inv, state, decision)
}
