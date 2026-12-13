//go:build darwin || linux

package central

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
)

func TestRunnerCentralLifecycle(t *testing.T) {
	f := newCentralServerFixture(t)
	ctx := t.Context()
	call := func(method string, params any) any {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		result, err := DispatchRunner(ctx, f.client, method, raw)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return result
	}
	empty := struct{}{}
	if result := call("central.register", empty).(map[string]string); result["installation"] != f.client.Identity.ID() {
		t.Fatalf("unexpected registration: %v", result)
	}
	catalog := call("central.catalog", empty).(Catalog)
	if catalog.Revision != 1 || len(catalog.Connectors) != 1 || catalog.Connectors[0].Item.ID != "fixture" {
		t.Fatalf("unexpected signed catalog revision or descriptor count")
	}
	connection := call("central.create", CreateRequest{
		CatalogID:      "fixture",
		ContractSHA256: f.descriptor.ContractSHA256,
		Recipient:      f.recipient,
		Operations:     []string{"files.fixture.list"},
	}).(Connection)
	management := map[string]any{"connection_id": connection.ID, "recipient": f.recipient}
	for _, action := range []string{"central.status", "central.complete", "central.refresh"} {
		if current := call(action, management).(Connection); current.Status != "connected" {
			t.Fatalf("%s: %s", action, current.Status)
		}
	}
	invocation := f.invocation(connection, "test-read", "files.fixture.list")
	request := map[string]any{"connection_id": connection.ID, "request": invocation}
	if result := call("central.invoke", request).(InvocationResult); !result.ResultAvailable || result.Status != "succeeded" {
		t.Fatal("the runner did not expose the admitted read result")
	}
	management["invocation_id"] = invocation.InvocationID
	if replay := call("central.invocation", management).(InvocationResult); replay.ResultAvailable || replay.Status != "succeeded" {
		t.Fatal("the runner did not preserve metadata-only invocation receipts")
	}
	delete(management, "invocation_id")
	if removed := call("central.disconnect", management).(Connection); removed.Status != "disconnected" {
		t.Fatal("the runner did not disconnect the exact grant")
	}
	wrongRecipient := map[string]any{"connection_id": connection.ID, "recipient": Recipient{"workspace", "other"}}
	raw, _ := json.Marshal(wrongRecipient)
	if _, err := DispatchRunner(ctx, f.client, "central.status", raw); err == nil {
		t.Fatal("the wrong recipient could manage the grant")
	}
}

func TestRunnerRejectsAmbiguousAndUnboundRequests(t *testing.T) {
	public, _ := fixtureSigningKey(t)
	client := &Client{TrustKeys: map[string]ed25519.PublicKey{"fixture-key": public}}
	for _, raw := range []string{`null`, `{"credential":"ignored"}`, `{} {}`, `{"a":0,"a":1}`} {
		if _, err := DispatchRunner(t.Context(), client, "central.catalog", json.RawMessage(raw)); !errors.Is(err, auth.ErrDenied) {
			t.Fatalf("unexpected catalog request result: %v", err)
		}
	}
	if _, err := DispatchRunner(t.Context(), client, "central.register", json.RawMessage(`{}`)); !errors.Is(err, auth.ErrDenied) {
		t.Fatalf("missing identity was not rejected: %v", err)
	}
}

func TestLoadTrustKeys(t *testing.T) {
	public, _ := fixtureSigningKey(t)
	encoded := base64.RawURLEncoding.EncodeToString(public)
	path := filepath.Join(t.TempDir(), "trusted-keys.json")
	if err := os.WriteFile(path, []byte(`{"fixture-key":"`+encoded+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	keys, err := LoadTrustKeys(path)
	if err != nil || !public.Equal(keys["fixture-key"]) {
		t.Fatalf("verification key did not roundtrip: %v", err)
	}
	if err := os.WriteFile(path, []byte(`{"fixture-key":"`+encoded+`","fixture-key":"`+encoded+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrustKeys(path); !errors.Is(err, ErrRunnerUnconfigured) {
		t.Fatalf("duplicate trust key was not rejected: %v", err)
	}
}
