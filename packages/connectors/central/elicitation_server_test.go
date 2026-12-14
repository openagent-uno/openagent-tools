//go:build darwin || linux

package central

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	fixtureContinuation = "opaque-provider-continuation-fixture"
	fixtureElicitArgs   = `{"text":"keep original typed arguments"}`
)

type elicitationTestExecutor struct {
	Executor
	starts  atomic.Int32
	resumes atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (e *elicitationTestExecutor) InvokeInteractive(ctx context.Context, call connectors.Call) (domain.Result, *ElicitationChallenge, error) {
	e.starts.Add(1)
	if call.InvocationID == "direct" {
		result, err := e.Invoke(ctx, call)
		return result, nil, err
	}
	if call.InvocationID == "invalid" {
		return domain.Result{}, &ElicitationChallenge{Message: "Invalid form"}, nil
	}
	if string(call.Arguments) != fixtureElicitArgs {
		return domain.Result{}, nil, errors.New("unexpected start")
	}
	// An executor can use the buffer it received without changing persisted arguments.
	call.Arguments[0] = 'X'
	return domain.Result{}, &ElicitationChallenge{
		Message: "Confirm a synthetic read", Question: "Continue?", State: []byte(fixtureContinuation),
		Options: []ElicitationOption{{ID: "once", Label: "Allow once", Allows: true}, {ID: "no", Label: "Don't allow"}},
	}, nil
}

func (e *elicitationTestExecutor) ResumeInteractive(ctx context.Context, call connectors.Call, state []byte, decision ElicitationDecision) (domain.Result, error) {
	e.resumes.Add(1)
	if string(state) != fixtureContinuation || string(call.Arguments) != fixtureElicitArgs ||
		call.Binding.Principal.BoundConnectionID != call.Binding.Connection.ID || call.Binding.Principal.ActorID != "owner" {
		return domain.Result{}, errors.New("unexpected continuation binding")
	}
	if e.entered != nil {
		close(e.entered)
		<-e.release
	}
	// A denial/cancellation must suppress data even if a provider returns it.
	return e.Invoke(ctx, call)
}

func (f *centralServerFixture) useElicitationExecutor(t *testing.T, e *elicitationTestExecutor) *Server {
	t.Helper()
	if e.Executor == nil {
		e.Executor = f.backend.Load().config.Executor
	}
	server, err := NewServer(Config{Auth: f.broker, Vault: f.vault, Registry: fixtureRegistry(t, f.key, 1, f.descriptor), Executor: e})
	if err != nil {
		t.Fatal(err)
	}
	f.backend.Store(server)
	return server
}

func startElicitation(t *testing.T, f *centralServerFixture, connection Connection, id string) (InvokeRequest, DecideElicitationRequest) {
	t.Helper()
	input := f.invocation(connection, id, f.descriptor.Item.ReadTools[0])
	input.Arguments = json.RawMessage(fixtureElicitArgs)
	input.Elicitation = ElicitationFormV1
	result, err := f.client.Invoke(t.Context(), connection.ID, input)
	if err != nil || result.Status != "pending" || result.ResultAvailable || result.Elicitation == nil ||
		len(result.Elicitation.Options) != 2 || result.Elicitation.Question != "Continue?" {
		t.Fatalf("expected suspended invocation: %s, %v", result.Status, err)
	}
	encoded, err := json.Marshal(result)
	if err != nil || bytes.Contains(encoded, []byte(fixtureContinuation)) || bytes.Contains(encoded, input.Arguments) {
		t.Fatal("private continuation or arguments crossed the host boundary")
	}
	return input, DecideElicitationRequest{
		Recipient: input.Recipient, ContractSHA256: input.ContractSHA256, GrantRevision: input.GrantRevision, ElicitationID: result.Elicitation.ID,
		Decision: ElicitationDecision{Action: ElicitationAccept, OptionID: "once"},
	}
}

func TestCentralElicitationRestartsAndBindsExplicitDecision(t *testing.T) {
	f := newCentralServerFixture(t)
	c := f.create(t)
	ctx := t.Context()
	input := f.invocation(c, "unsupported", c.Operations[0])
	input.Elicitation = ElicitationFormV1
	if _, err := f.client.Invoke(ctx, c.ID, input); err == nil || f.executor.calls != 0 {
		t.Fatal("unsupported executor fell back to a provider request")
	}
	executor := &elicitationTestExecutor{}
	f.useElicitationExecutor(t, executor)
	legacy := f.invocation(c, "legacy", c.Operations[0])
	if result, err := f.client.Invoke(ctx, c.ID, legacy); err != nil || result.Status != "succeeded" ||
		!result.ResultAvailable || result.Elicitation != nil || executor.starts.Load() != 0 {
		t.Fatalf("legacy invocation changed: %v", err)
	}
	direct := f.invocation(c, "direct", c.Operations[0])
	direct.Elicitation = ElicitationFormV1
	if result, err := f.client.Invoke(ctx, c.ID, direct); err != nil || result.Status != "succeeded" ||
		!result.ResultAvailable || result.Elicitation != nil || executor.resumes.Load() != 0 {
		t.Fatalf("read without a provider prompt failed: %v", err)
	}
	input, decision := startElicitation(t, f, c, "paused")
	invocationID := input.InvocationID
	if result, err := f.client.Invocation(ctx, c.ID, invocationID, f.recipient); err != nil ||
		result.Status != "pending" || result.Elicitation != nil {
		t.Fatal("status for a legacy client unexpectedly included a form")
	}
	expectedStarts := executor.starts.Load()
	if result, err := f.client.Invoke(ctx, c.ID, input); err != nil ||
		result.Elicitation == nil || result.Elicitation.ID != decision.ElicitationID || executor.starts.Load() != expectedStarts {
		t.Fatal("idempotent initial retry did not recover the original form")
	}

	path := f.vault.path
	ciphertext, err := os.ReadFile(path)
	if err != nil || bytes.Contains(ciphertext, []byte(fixtureContinuation)) || bytes.Contains(ciphertext, input.Arguments) {
		t.Fatal("encrypted vault exposed pending content")
	}
	if err := f.vault.Close(); err != nil {
		t.Fatal(err)
	}
	f.vault = vaultTestOpen(t, path)
	freshExecutor := &elicitationTestExecutor{Executor: executor.Executor}
	f.useElicitationExecutor(t, freshExecutor)
	params, err := json.Marshal(map[string]any{"connection_id": c.ID, "invocation_id": invocationID, "recipient": f.recipient})
	if err != nil {
		t.Fatal(err)
	}
	status, err := DispatchRunner(ctx, f.client, "central.interactive_invocation", params)
	result, valid := status.(InvocationResult)
	if err != nil || !valid || result.Elicitation == nil || result.Elicitation.ID != decision.ElicitationID ||
		freshExecutor.starts.Load() != 0 {
		t.Fatalf("lost suspended invocation after reopening the vault: %v", err)
	}
	startElicitation(t, f, c, "different-invocation")

	for _, invalid := range []struct {
		name, connectionID, invocationID string
		client                           *Client
		change                           func(*DecideElicitationRequest)
	}{
		{"installation", c.ID, invocationID, f.other, func(*DecideElicitationRequest) {}},
		{"recipient", c.ID, invocationID, f.client, func(r *DecideElicitationRequest) { r.Recipient.SubjectID = "stranger" }},
		{"connection", f.create(t).ID, invocationID, f.client, func(*DecideElicitationRequest) {}},
		{"invocation", c.ID, "different-invocation", f.client, func(*DecideElicitationRequest) {}},
		{"form", c.ID, invocationID, f.client, func(r *DecideElicitationRequest) { r.ElicitationID = "different-form" }},
		{"grant", c.ID, invocationID, f.client, func(r *DecideElicitationRequest) { r.GrantRevision++ }},
		{"contract", c.ID, invocationID, f.client, func(r *DecideElicitationRequest) { r.ContractSHA256 = strings.Repeat("a", 64) }},
		{"missing-choice", c.ID, invocationID, f.client, func(r *DecideElicitationRequest) { r.Decision = ElicitationDecision{} }},
		{"unlisted-choice", c.ID, invocationID, f.client, func(r *DecideElicitationRequest) { r.Decision.OptionID = "persistent" }},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			untrusted := decision
			invalid.change(&untrusted)
			if _, err := invalid.client.DecideElicitation(t.Context(), invalid.connectionID, invalid.invocationID, untrusted); err == nil || freshExecutor.resumes.Load() != 0 {
				t.Fatal("unbound decision reached the executor")
			}
		})
	}

	var wg sync.WaitGroup
	var succeeded atomic.Int32
	for range 2 {
		wg.Go(func() {
			if result, err := f.client.DecideElicitation(ctx, c.ID, invocationID, decision); err == nil {
				if result.Status != "succeeded" || !result.ResultAvailable || result.Elicitation != nil {
					t.Error("explicit decision did not return the projected result")
				}
				succeeded.Add(1)
			}
		})
	}
	wg.Wait()
	if freshExecutor.resumes.Load() != 1 || succeeded.Load() != 1 {
		t.Fatal("a signed confirmation was not single-use")
	}
	if result, err := f.client.InteractiveInvocation(ctx, c.ID, invocationID, f.recipient); err != nil ||
		result.Status != "succeeded" || result.ResultAvailable || result.Elicitation != nil {
		t.Fatal("status stored response content")
	}
}

func TestCentralElicitationDenialExpiryAndRevocation(t *testing.T) {
	f := newCentralServerFixture(t)
	operation := "files.fixture.list"
	c := f.create(t, operation, "files.fixture.create")
	executor := &elicitationTestExecutor{}
	server := f.useElicitationExecutor(t, executor)
	var millis atomic.Int64
	millis.Store(time.Now().UnixMilli())
	server.now = func() time.Time { return time.UnixMilli(millis.Load()) }
	ctx := t.Context()
	write := f.invocation(c, "write", "files.fixture.create")
	write.Elicitation = ElicitationFormV1
	write.ApprovalID = "requires-separate-authorization"
	if _, err := f.client.Invoke(ctx, c.ID, write); err == nil || executor.starts.Load() != 0 {
		t.Fatal("read-only elicitation route accepted a write")
	}
	invalid := f.invocation(c, "invalid", operation)
	invalid.Elicitation = ElicitationFormV1
	if result, err := f.client.Invoke(ctx, c.ID, invalid); err != nil || result.Status != "failed" || result.Elicitation != nil {
		t.Fatalf("malformed executor challenge escaped: %v", err)
	}

	for id, decision := range map[string]ElicitationDecision{
		"denied": {Action: ElicitationAccept, OptionID: "no"}, "declined": {Action: ElicitationDecline}, "cancelled": {Action: ElicitationCancel},
	} {
		_, request := startElicitation(t, f, c, id)
		request.Decision = decision
		if result, err := f.client.DecideElicitation(ctx, c.ID, id, request); err != nil ||
			result.Status != "failed" || result.ResultAvailable || result.Elicitation != nil {
			t.Fatalf("explicit %s returned data or reopened consent: %v", id, err)
		}
		if _, err := f.client.DecideElicitation(ctx, c.ID, id, request); err == nil {
			t.Fatalf("%s could be replayed", id)
		}
	}
	_, expired := startElicitation(t, f, c, "expired")
	millis.Add((elicitationLifetime + time.Second).Milliseconds())
	if _, err := f.client.DecideElicitation(ctx, c.ID, "expired", expired); err == nil || executor.resumes.Load() != 3 {
		t.Fatal("expired form reached the provider")
	}
	if result, err := f.client.InteractiveInvocation(ctx, c.ID, "expired", f.recipient); err != nil ||
		result.Status != "failed" || result.Elicitation != nil {
		t.Fatal("expired form remained visible")
	}
	if result, err := f.client.Invocation(ctx, c.ID, "expired", f.recipient); err != nil ||
		result.Status != "failed" || result.Elicitation != nil {
		t.Fatal("ordinary polling still reported the expired invocation as pending")
	}
	_, revoked := startElicitation(t, f, c, "revoked")
	if err := f.vault.Update(func(state *VaultState) error {
		record := state.Connections[c.ID]
		record.Public.GrantRevision++
		state.Connections[c.ID] = record
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	revoked.GrantRevision++
	if _, err := f.client.DecideElicitation(ctx, c.ID, "revoked", revoked); err == nil || executor.resumes.Load() != 3 {
		t.Fatal("new grant revision resumed the old approval form")
	}
	if _, err := f.client.Disconnect(ctx, c.ID, f.recipient); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.DecideElicitation(ctx, c.ID, "revoked", revoked); err == nil || executor.resumes.Load() != 3 {
		t.Fatal("revoked connection resumed a pending call")
	}
	state, err := f.vault.View()
	if err != nil || len(state.Extensions[elicitationPrefix+c.ID+":revoked"]) != 0 ||
		len(state.Extensions[elicitationPrefix+c.ID+":expired"]) != 0 {
		t.Fatal("expired or disconnected form state remained in the vault")
	}
}

func TestCentralMaintenancePrunesIdleExpiredForm(t *testing.T) {
	f := newCentralServerFixture(t)
	c := f.create(t)
	executor := &elicitationTestExecutor{}
	server := f.useElicitationExecutor(t, executor)
	var clock atomic.Int64
	clock.Store(time.Now().UnixMilli())
	server.now = func() time.Time { return time.UnixMilli(clock.Load()) }
	_, decision := startElicitation(t, f, c, "expires-first")
	clock.Add((elicitationLifetime / 2).Milliseconds())
	startElicitation(t, f, c, "still-valid")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.RunMaintenance(ctx, 5*time.Millisecond) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("maintenance shutdown: %v", err)
		}
	})
	clock.Add((elicitationLifetime / 2).Milliseconds())
	expiredKey := c.ID + ":expires-first"
	activeKey := c.ID + ":still-valid"
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	checks := time.NewTicker(5 * time.Millisecond)
	defer checks.Stop()
	for {
		state, err := f.vault.View()
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := state.Extensions[elicitationPrefix+expiredKey]; !exists {
			if state.Invocations[expiredKey].Status != "failed" || state.Invocations[activeKey].Status != "pending" ||
				len(state.Extensions[elicitationPrefix+activeKey]) == 0 {
				t.Fatal("idle maintenance did not preserve the spent marker and the active form")
			}
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("idle maintenance retained an expired continuation")
		case <-checks.C:
		}
	}
	if _, err := f.client.DecideElicitation(t.Context(), c.ID, "expires-first", decision); err == nil || executor.resumes.Load() != 0 {
		t.Fatal("a pruned decision reached the provider")
	}
}

func TestCentralElicitationClaimsDurablyBeforeProviderIO(t *testing.T) {
	f := newCentralServerFixture(t)
	c := f.create(t)
	executor := &elicitationTestExecutor{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(executor.release)
	f.useElicitationExecutor(t, executor)
	input, request := startElicitation(t, f, c, "crash")
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.client.DecideElicitation(t.Context(), c.ID, input.InvocationID, request)
	}()
	select {
	case <-executor.entered:
	case <-done:
		t.Fatal("consent did not reach the fixture provider")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the fixture provider")
	}
	key := c.ID + ":" + input.InvocationID
	old := f.vault
	state, err := old.View()
	if err != nil || state.Invocations[key].Status != "running" || len(state.Extensions[elicitationPrefix+key]) != 0 {
		t.Fatal("provider I/O preceded the durable one-time claim")
	}

	path := old.path
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	f.vault = vaultTestOpen(t, path)
	restarted := &elicitationTestExecutor{Executor: executor.Executor}
	f.useElicitationExecutor(t, restarted)
	if result, err := f.client.InteractiveInvocation(t.Context(), c.ID, input.InvocationID, f.recipient); err != nil ||
		result.Status != "outcome_unknown" || result.ResultAvailable || result.Elicitation != nil {
		t.Fatalf("post-crash claim was not preserved: %v", err)
	}
	if _, err := f.client.DecideElicitation(t.Context(), c.ID, input.InvocationID, request); err == nil || restarted.resumes.Load() != 0 {
		t.Fatal("restart allowed a second provider call")
	}
}
