package connectors

import (
	"context"
	"errors"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

// SupportsElicitation reports whether the installed adapter has an interactive
// transport. Hosts may use it to decline opt-in before attempting OAuth refresh.
func (r *Runtime) SupportsElicitation(provider string) bool {
	adapter, ok := r.adapters[provider].(domain.ElicitationAdapter)
	return ok && adapter.ElicitationAvailable()
}

func (r *Runtime) interactiveInvocation(call Call) (domain.ElicitationAdapter, domain.Invocation, error) {
	inv, err := r.prepareInvocation(call)
	if err != nil {
		return nil, domain.Invocation{}, err
	}
	adapter, ok := r.adapters[inv.Connection.Provider].(domain.ElicitationAdapter)
	if !ok || !adapter.ElicitationAvailable() || inv.Operation.Mode != domain.OperationTyped || inv.Operation.Risk != domain.RiskRead ||
		inv.Principal.ActorID == "" || inv.Principal.BoundConnectionID != inv.Connection.ID {
		return nil, domain.Invocation{}, domain.ErrDenied
	}
	return adapter, inv, nil
}

// InvokeInteractive starts a typed, host-admitted read with optional
// suspension. Invoke remains the entry point for ordinary adapter execution.
func (r *Runtime) InvokeInteractive(ctx context.Context, call Call) (domain.Result, *domain.ElicitationChallenge, error) {
	adapter, inv, err := r.interactiveInvocation(call)
	if err != nil {
		return domain.Result{}, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	result, form, err := adapter.InvokeInteractive(ctx, inv)
	if err != nil {
		return domain.Result{}, nil, errors.New("connector provider request failed")
	}
	return result, form, nil
}

// ResumeInteractive resumes a host's already claimed continuation. The
// authenticated host must durably claim it before calling this entry point.
func (r *Runtime) ResumeInteractive(ctx context.Context, call Call, state []byte, decision domain.ElicitationDecision) (domain.Result, error) {
	if len(state) == 0 || !decision.Valid() {
		return domain.Result{}, domain.ErrDenied
	}
	adapter, inv, err := r.interactiveInvocation(call)
	if err != nil {
		return domain.Result{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	result, err := adapter.ResumeInteractive(ctx, inv, state, decision)
	if err != nil {
		return domain.Result{}, errors.New("connector provider request failed")
	}
	return result, nil
}
