package central

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	elicitationPrefix       = "invocation-elicitation-v1:"
	elicitationLifetime     = 10 * time.Minute
	maxElicitationArguments = 16 << 10
	maxElicitationState     = 32 << 10
	maxPendingElicitations  = 128
)

// Keep the encrypted continuation separate from the existing journal shape so
// earlier readers can open the vault. The journal retains the spent marker.
type pendingElicitation struct {
	Installation string          `json:"installation"`
	ConnectionID string          `json:"connection_id"`
	Scopes       []string        `json:"scopes"`
	Request      InvokeRequest   `json:"request"`
	Form         ElicitationForm `json:"form"`
	State        []byte          `json:"state"`
}

func (pendingElicitation) String() string   { return "[redacted pending elicitation]" }
func (pendingElicitation) GoString() string { return "[redacted pending elicitation]" }

func (pending pendingElicitation) matches(record CredentialRecord, invocation InvocationRecord, key string, now time.Time) bool {
	return invocation.Status == "pending" && invocation.ConnectionID == pending.ConnectionID &&
		invocation.Operation == pending.Request.Operation && invocation.BodySHA256 == invocationBodyHash(pending.Request) &&
		record.Installation == pending.Installation && record.Public.Status == "connected" &&
		record.Public.ID == pending.ConnectionID && key == record.Public.ID+":"+pending.Request.InvocationID &&
		record.Public.Recipient == pending.Request.Recipient && record.Public.ContractSHA256 == pending.Request.ContractSHA256 &&
		record.Public.GrantRevision == pending.Request.GrantRevision && slices.Equal(record.Binding.Scopes, pending.Scopes) &&
		slices.Contains(record.Public.Operations, pending.Request.Operation) &&
		pending.Request.Elicitation == ElicitationFormV1 && pending.Form.valid() && now.Before(pending.Form.ExpiresAt) &&
		len(pending.State) > 0 && len(pending.State) <= maxElicitationState
}

func validPendingElicitation(state VaultState, record CredentialRecord, invocation InvocationRecord, key string, now time.Time) (pendingElicitation, bool) {
	var pending pendingElicitation
	valid := strict(state.Extensions[elicitationPrefix+key], &pending) && pending.matches(record, invocation, key, now)
	return pending, valid
}

func pruneElicitations(state *VaultState, now time.Time, disconnected string) bool {
	var changed bool
	for extension, raw := range state.Extensions {
		key, ok := strings.CutPrefix(extension, elicitationPrefix)
		if !ok {
			continue
		}
		inv := state.Invocations[key]
		var pending pendingElicitation
		if strict(raw, &pending) && pending.ConnectionID != disconnected &&
			pending.matches(state.Connections[pending.ConnectionID], inv, key, now) {
			continue
		}
		if inv.Status == "pending" {
			inv.Status = "failed"
			state.Invocations[key] = inv
		}
		delete(state.Extensions, extension)
		changed = true
	}
	return changed
}

func elicitationCount(state *VaultState) int {
	count := 0
	for key := range state.Extensions {
		if strings.HasPrefix(key, elicitationPrefix) {
			count++
		}
	}
	return count
}

func (s *Server) withExecutionGrant(i auth.Installation, record CredentialRecord, d Descriptor, change func() error) error {
	if d.Item.Auth == "oauth" {
		return s.config.Auth.WithCentralToken(i, d.Item.Provider, record.Token, change)
	}
	return s.config.Auth.WithCentralInstallation(i, change)
}

func (s *Server) suspendInvocation(i auth.Installation, record CredentialRecord, d Descriptor, input InvokeRequest, call connectors.Call, challenge *ElicitationChallenge) (InvocationResult, error) {
	result := InvocationResult{InvocationID: input.InvocationID, Status: "pending"}
	if len(challenge.State) == 0 || len(challenge.State) > maxElicitationState {
		return InvocationResult{}, auth.ErrDenied
	}
	now := s.now().UTC()
	form := ElicitationForm{ID: randomHandle(), Message: challenge.Message, Question: challenge.Question,
		Options: slices.Clone(challenge.Options), ExpiresAt: now.Add(elicitationLifetime)}
	if !challenge.ExpiresAt.IsZero() && challenge.ExpiresAt.Before(form.ExpiresAt) {
		form.ExpiresAt = challenge.ExpiresAt.UTC()
	}
	if !form.valid() || !now.Before(form.ExpiresAt) {
		return InvocationResult{}, auth.ErrDenied
	}
	form.Message = string(redactExecutionValue([]byte(form.Message), call.Credential, record.Token.RefreshToken))
	form.Question = string(redactExecutionValue([]byte(form.Question), call.Credential, record.Token.RefreshToken))
	for index, option := range form.Options {
		if option.ID != string(redactExecutionValue([]byte(option.ID), call.Credential, record.Token.RefreshToken)) {
			return InvocationResult{}, auth.ErrDenied
		}
		form.Options[index].Label = string(redactExecutionValue([]byte(option.Label), call.Credential, record.Token.RefreshToken))
	}
	if !form.valid() {
		return InvocationResult{}, auth.ErrDenied
	}
	pending := pendingElicitation{Installation: i.ID, ConnectionID: record.Public.ID, Scopes: record.Binding.Scopes,
		Request: input, Form: form, State: challenge.State}
	data, err := json.Marshal(pending)
	if err != nil {
		return InvocationResult{}, err
	}
	key := record.Public.ID + ":" + input.InvocationID
	err = s.withExecutionGrant(i, record, d, func() error {
		return s.config.Vault.Update(func(state *VaultState) error {
			current := state.Connections[record.Public.ID]
			if _, err := s.current(current); err != nil {
				return err
			}
			pruneElicitations(state, s.now(), "")
			inv := state.Invocations[key]
			if inv.Status != "running" || elicitationCount(state) >= maxPendingElicitations {
				return auth.ErrDenied
			}
			inv.Status = "pending"
			if !pending.matches(current, inv, key, s.now()) || current.Token.AccessToken != record.Token.AccessToken {
				return auth.ErrDenied
			}
			if state.Extensions == nil {
				state.Extensions = make(map[string]json.RawMessage)
			}
			state.Invocations[key] = inv
			state.Extensions[elicitationPrefix+key] = data
			return nil
		})
	})
	if err != nil {
		return InvocationResult{}, err
	}
	result.Elicitation = &form
	return result, nil
}

func (s *Server) pendingInvocation(i auth.Installation, record CredentialRecord, d Descriptor, id string) (InvocationResult, error) {
	result := InvocationResult{InvocationID: id, Status: "failed"}
	key := record.Public.ID + ":" + id
	err := s.withExecutionGrant(i, record, d, func() error {
		state, err := s.config.Vault.View()
		if err != nil {
			return err
		}
		current := state.Connections[record.Public.ID]
		if _, err := s.current(current); err != nil {
			return err
		}
		inv, exists := state.Invocations[key]
		if !exists || current.Installation != i.ID || current.Public.Recipient != record.Public.Recipient {
			return auth.ErrDenied
		}
		if inv.Status != "pending" {
			result.Status = inv.Status
			return nil
		}
		if pending, ok := validPendingElicitation(state, current, inv, key, s.now()); ok {
			result.Status = "pending"
			result.Elicitation = &pending.Form
		}
		return nil
	})
	return result, err
}

func (s *Server) decideElicitation(ctx context.Context, i auth.Installation, id, invocationID string, input DecideElicitationRequest) (InvocationResult, error) {
	executor, ok := s.config.Executor.(ElicitationExecutor)
	if !ok || !input.Decision.Valid() {
		return InvocationResult{}, auth.ErrDenied
	}
	record, err := s.record(i, id, input.Recipient)
	if err != nil {
		return InvocationResult{}, err
	}
	d, err := s.current(record)
	if err != nil || record.Public.Status != "connected" || input.ContractSHA256 != record.Public.ContractSHA256 ||
		input.GrantRevision != record.Public.GrantRevision || !executorSupportsElicitation(executor, d.Item.Provider) {
		return InvocationResult{}, auth.ErrDenied
	}
	state, err := s.config.Vault.View()
	if err != nil {
		return InvocationResult{}, err
	}
	key := id + ":" + invocationID
	extension := elicitationPrefix + key
	raw := state.Extensions[extension]
	var pending pendingElicitation
	if !strict(raw, &pending) || !pending.matches(record, state.Invocations[key], key, s.now()) ||
		pending.Form.ID != input.ElicitationID {
		return InvocationResult{}, auth.ErrDenied
	}
	allows, valid := pending.Form.authorize(input.Decision)
	if !valid {
		return InvocationResult{}, auth.ErrDenied
	}
	var selected *domain.Operation
	for _, op := range d.Operations {
		if op.Name == pending.Request.Operation && op.Risk == domain.RiskRead && op.Mode == domain.OperationTyped {
			selected = &op
			break
		}
	}
	if selected == nil || record.Public.QualificationID != "" &&
		!s.qualifications[record.Public.CatalogID].admission.permitsArguments(pending.Request.Arguments) {
		return InvocationResult{}, auth.ErrDenied
	}
	call, err := s.executionCall(record, d, *selected, pending.Request, state)
	if err != nil {
		return InvocationResult{}, err
	}

	err = s.withExecutionGrant(i, record, d, func() error {
		return s.config.Vault.Update(func(next *VaultState) error {
			current := next.Connections[id]
			if _, err := s.current(current); err != nil {
				return err
			}
			inv := next.Invocations[key]
			if ctx.Err() != nil || !pending.matches(current, inv, key, s.now()) ||
				current.Token.AccessToken != record.Token.AccessToken || !bytes.Equal(next.Extensions[extension], raw) {
				return auth.ErrDenied
			}
			// Commit the single-use claim before making any provider request.
			inv.Status = "running"
			next.Invocations[key] = inv
			delete(next.Extensions, extension)
			return nil
		})
	})
	if err != nil {
		return InvocationResult{}, err
	}
	value, providerErr := executor.ResumeInteractive(ctx, call, pending.State, input.Decision)
	if !allows && providerErr == nil {
		providerErr = errors.New("elicitation declined")
	}
	return s.finishInvocation(i, record, d, *selected, pending.Request, call, value, providerErr)
}
