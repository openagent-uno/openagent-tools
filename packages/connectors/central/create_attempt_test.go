package central

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
)

func fixtureCreateAttempt(t *testing.T, f *centralServerFixture) CreateRequest {
	t.Helper()
	id, err := NewCreateAttemptID()
	if err != nil {
		t.Fatal(err)
	}
	return CreateRequest{AttemptID: id, CatalogID: f.descriptor.Item.ID, ContractSHA256: f.descriptor.ContractSHA256,
		Recipient: f.recipient, Operations: f.descriptor.Item.ReadTools}
}

func requireCentralCode(t *testing.T, err error, code string) {
	t.Helper()
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func restartCreateFixture(t *testing.T, f *centralServerFixture) {
	t.Helper()
	config := f.backend.Load().config
	path := f.vault.path
	if err := f.vault.Close(); err != nil {
		t.Fatal(err)
	}
	f.vault = vaultTestOpen(t, path)
	config.Vault = f.vault
	restarted, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	f.backend.Store(restarted)
}

func TestCreateAttemptRecoversLostResponseAfterVaultRestart(t *testing.T) {
	f := newCentralServerFixture(t)
	ctx := t.Context()
	request := fixtureCreateAttempt(t, f)
	request.Config = json.RawMessage(`{"first":{"b":2,"a":1},"second":"fixture-resource"}`)
	lost := &Client{Origin: f.client.Origin, Identity: f.client.Identity, AllowLoopback: true,
		HTTP: &http.Client{Transport: qualificationRoundTrip(func(r *http.Request) (*http.Response, error) {
			response, err := f.http.Client().Transport.RoundTrip(r)
			if err == nil {
				if response.StatusCode != http.StatusCreated {
					t.Error("the broker must commit before losing the response")
				}
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}
			return nil, errors.New("fixture loses response after commit")
		})}}
	if _, err := lost.Create(ctx, request); !errors.Is(err, ErrTransport) {
		t.Fatalf("expected lost transport response: %v", err)
	}
	restartCreateFixture(t, f)
	request.Config = json.RawMessage(`{"second":"fixture-resource","first":{"a":1,"b":2}}`)
	connection, err := f.client.Create(ctx, request)
	if err != nil || connection.Status != "connected" {
		t.Fatalf("exact retry did not recover the committed connection: %v", err)
	}
	state, err := f.vault.View()
	if err != nil || len(state.Connections) != 1 {
		t.Fatal("restart and retry created a second connection", err)
	}
	if saved := state.Connections[connection.ID]; saved.Public.ID != connection.ID {
		t.Fatal("retry returned a handle other than the committed handle")
	}
	for key, value := range state.Extensions {
		if strings.Contains(key, request.AttemptID) || bytes.Contains(value, []byte("fixture-resource")) ||
			bytes.Contains(value, []byte(request.AttemptID)) {
			t.Fatal("attempt metadata retained the raw attempt ID or configuration")
		}
	}
	changed := request
	changed.Config = json.RawMessage(`{"second":"changed-resource","first":{"a":1,"b":2}}`)
	_, err = f.client.Create(ctx, changed)
	requireCentralCode(t, err, "connection_not_admitted")
	changed = request
	changed.Operations = append(slices.Clone(request.Operations), f.descriptor.Item.AgentTools[0])
	_, err = f.client.Create(ctx, changed)
	requireCentralCode(t, err, "connection_not_admitted")
	changed = request
	changed.ContractSHA256 = strings.Repeat("a", 64)
	_, err = f.client.Create(ctx, changed)
	requireCentralCode(t, err, "connection_not_admitted")
	_, err = f.client.CancelCreate(ctx, changed.attempt())
	requireCentralCode(t, err, "connection_not_admitted")

	for _, foreign := range []struct {
		client  *Client
		attempt CreateAttempt
	}{
		{f.other, request.attempt()},
		{f.client, CreateAttempt{AttemptID: request.AttemptID, CatalogID: request.CatalogID,
			ContractSHA256: request.ContractSHA256, Recipient: Recipient{"workspace", "other-subject"}}},
	} {
		result, err := foreign.client.CancelCreate(ctx, foreign.attempt)
		if err != nil || !result.Canceled || result.ConnectionID != "" {
			t.Fatalf("foreign scope learned about another enrollment: %v", err)
		}
	}
	current, err := f.client.Connection(ctx, connection.ID, request.Recipient)
	if err != nil || current.Status != "connected" {
		t.Fatal("foreign cancellation affected the rightful grant", err)
	}

	for range 2 {
		result, err := f.client.CancelCreate(ctx, request.attempt())
		if err != nil || !result.Canceled || result.ConnectionID != connection.ID {
			t.Fatalf("cleanup failed to reconnect to the exact attempt: %v", err)
		}
	}
	ended, err := f.client.Create(ctx, request)
	if err != nil || ended.ID != connection.ID || ended.Status != "disconnected" || ended.AuthorizationURL != "" {
		t.Fatalf("closed attempt reopened or changed identity: %v", err)
	}
}

func TestCreateAttemptConcurrentRequestsShareOneConnection(t *testing.T) {
	f := newCentralServerFixture(t)
	request := fixtureCreateAttempt(t, f)
	start := make(chan struct{})
	results := make(chan Connection, 8)
	var done sync.WaitGroup
	for range cap(results) {
		done.Go(func() {
			<-start
			connection, err := f.client.Create(t.Context(), request)
			if err != nil {
				t.Error(err)
			}
			results <- connection
		})
	}
	close(start)
	done.Wait()
	close(results)
	id := ""
	for result := range results {
		if id == "" {
			id = result.ID
		}
		if id == "" || result.ID != id {
			t.Fatal("concurrent retries produced multiple handles")
		}
	}
	state, err := f.vault.View()
	if err != nil || len(state.Connections) != 1 {
		t.Fatal("more than one connection committed", err)
	}
	legacy := request
	legacy.AttemptID = ""
	first, err := f.client.Create(t.Context(), legacy)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.client.Create(t.Context(), legacy)
	if err != nil || first.ID == second.ID || first.ID == id || second.ID == id {
		t.Fatal("legacy requests must still create separate handles", err)
	}
}

func TestCreateCancellationWinningRaceSurvivesVaultRestart(t *testing.T) {
	f := newCentralServerFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	request := fixtureCreateAttempt(t, f)
	inFlight, release := make(chan struct{}), make(chan struct{})
	start := &Client{Origin: f.client.Origin, Identity: f.client.Identity, AllowLoopback: true,
		HTTP: &http.Client{Transport: qualificationRoundTrip(func(r *http.Request) (*http.Response, error) {
			close(inFlight)
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return f.http.Client().Transport.RoundTrip(r)
		})}}
	outcome := make(chan error, 1)
	go func() {
		_, err := start.Create(ctx, request)
		outcome <- err
	}()
	select {
	case <-inFlight:
	case <-ctx.Done():
		t.Fatal("the create request did not start")
	}
	result, err := f.client.CancelCreate(ctx, request.attempt())
	if err != nil || !result.Canceled || result.ConnectionID != "" {
		t.Fatal("unknown attempt was not durably closed", err)
	}
	restartCreateFixture(t, f)
	close(release)
	requireCentralCode(t, <-outcome, "connection_not_admitted")
	result, err = f.client.CancelCreate(ctx, request.attempt())
	if err != nil || !result.Canceled || result.ConnectionID != "" {
		t.Fatal("unknown case did not stay closed after restart", err)
	}
	state, err := f.vault.View()
	if err != nil || len(state.Connections) != 0 {
		t.Fatal("a canceled attempt created a binding", err)
	}
}

func TestCreateCancellationAfterQualificationExpiryPurgesExactGrant(t *testing.T) {
	f := newQualificationFixture(t)
	ctx := t.Context()
	request := f.createRequest()
	attemptID, err := NewCreateAttemptID()
	if err != nil {
		t.Fatal(err)
	}
	request.AttemptID = attemptID
	pending, err := f.client.Create(ctx, request)
	if err != nil || pending.AuthorizationURL == "" {
		t.Fatal("expected synthetic authorization", err)
	}
	replay, err := f.client.Create(ctx, request)
	if err != nil || replay.ID != pending.ID || replay.AuthorizationURL != "" {
		t.Fatal("replay reissued a browser handoff", err)
	}
	f.approve(t, pending)
	connected, err := f.client.Connection(ctx, pending.ID, request.Recipient)
	if err != nil || connected.Status != "connected" {
		t.Fatal("expected the synthetic grant", err)
	}
	f.clock.Store(f.rule.ExpiresAt.Add(time.Second).UnixNano())
	_, err = f.client.Create(ctx, request)
	requireCentralCode(t, err, "connection_not_admitted")
	var response json.RawMessage
	if err := f.client.call(ctx, http.MethodPost, cancelCreatePath, request.attempt(), &response, true); err != nil ||
		string(response) != fmt.Sprintf(`{"canceled":true,"connection_id":%q}`, connected.ID) {
		t.Fatal("cleanup must expose only the confirmation and exact handle", err)
	}
	state, err := f.vault.View()
	if err != nil {
		t.Fatal(err)
	}
	stopped := state.Connections[connected.ID]
	if stopped.Token.AccessToken != "" || stopped.Token.RefreshToken != "" || stopped.TransactionID != "" ||
		stopped.Public.AuthorizationURL != "" || stopped.Binding.Enabled || stopped.Public.Status != "disconnected" {
		t.Fatal("cancellation retained an active grant, token or setup link")
	}
}

func TestCreateAttemptCapacityIsPartitioned(t *testing.T) {
	f := newCentralServerFixture(t)
	existing := fixtureCreateAttempt(t, f)
	c, err := f.client.Create(t.Context(), existing)
	if err != nil {
		t.Fatal(err)
	}
	partition := createAttemptPartition(f.client.Identity.ID(), createAttemptPrefix)
	if err := f.vault.Update(func(state *VaultState) error {
		for i := 1; i < maxCreateAttemptsPerInstallation; i++ {
			state.Extensions[fmt.Sprintf("%s%064x", partition, i)] = json.RawMessage(`{}`)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	request := fixtureCreateAttempt(t, f)
	_, err = f.client.Create(t.Context(), request)
	requireCentralCode(t, err, "connection_attempt_capacity")
	_, err = f.client.CancelCreate(t.Context(), request.attempt())
	requireCentralCode(t, err, "connection_attempt_capacity")
	other, err := f.other.CancelCreate(t.Context(), request.attempt())
	if err != nil || !other.Canceled {
		t.Fatal("exhausting one installation blocked another", err)
	}
	still, err := f.client.Create(t.Context(), existing)
	if err != nil || still.ID != c.ID || still.Status != "connected" {
		t.Fatal("capacity changed an existing grant", err)
	}
	ended, err := f.client.CancelCreate(t.Context(), existing.attempt())
	if err != nil || ended.ConnectionID != c.ID {
		t.Fatal("capacity blocked cleanup of an existing grant", err)
	}

	request.AttemptID = "foreign input"
	if _, err := f.client.CancelCreate(t.Context(), request.attempt()); !errors.Is(err, auth.ErrDenied) {
		t.Fatal("invalid attempt ID was not rejected locally", err)
	}
}

func TestCreateAttemptCapacityAlsoBoundsAllInstallations(t *testing.T) {
	state := VaultState{Extensions: make(map[string]json.RawMessage, maxCreateAttempts)}
	for i := range maxCreateAttempts {
		installation := fmt.Sprintf("installation-%d", i/maxCreateAttemptsPerInstallation)
		state.Extensions[createAttemptPartition(installation, createAttemptPrefix)+fmt.Sprintf("%064x", i)] = json.RawMessage(`{}`)
	}
	if err := createAttemptCapacity(state, "unused-installation", createAttemptPrefix); !errors.Is(err, errCreateAttemptCapacity) {
		t.Fatal("global capacity was bypassed", err)
	}
}

func TestCancelCreateClientRequiresPositiveBoundedConfirmation(t *testing.T) {
	f := newCentralServerFixture(t)
	request := fixtureCreateAttempt(t, f)
	for _, reply := range []struct {
		status int
		body   string
	}{
		{404, `{"error":"not_found"}`},
		{200, `null`},
		{200, `{}`},
		{200, `{"canceled":false}`},
		{200, `{"canceled":true,"authorization_url":"https://other.invalid/authorize/secret"}`},
	} {
		host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(reply.status)
			_, _ = io.WriteString(w, reply.body)
		}))
		client := &Client{Origin: host.URL, Identity: f.client.Identity, AllowLoopback: true}
		result, err := client.CancelCreate(t.Context(), request.attempt())
		host.Close()
		if err == nil || result.Canceled || result.ConnectionID != "" {
			t.Fatal("unsupported or malformed response acknowledged cancellation")
		}
	}
}

func TestCreateAndCancelAttemptRunner(t *testing.T) {
	f := newCentralServerFixture(t)
	ctx := t.Context()
	request := fixtureCreateAttempt(t, f)
	raw, _ := json.Marshal(request)
	created, err := DispatchRunner(ctx, f.client, "central.create", raw)
	connection, ok := created.(Connection)
	if err != nil || !ok || connection.ID == "" {
		t.Fatal("runner could not submit keyed creation", err)
	}
	raw, _ = json.Marshal(request.attempt())
	closed, err := DispatchRunner(ctx, f.client, "central.cancel_create", raw)
	cancelled, ok := closed.(CancelCreateResult)
	if err != nil || !ok || !cancelled.Canceled || cancelled.ConnectionID != connection.ID {
		t.Fatal("runner could not close the exact attempt", err)
	}
}
