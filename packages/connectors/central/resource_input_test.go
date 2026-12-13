package central

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
)

func TestResourceInputUsesSeparateSignedOwnerBoundSetup(t *testing.T) {
	f := newCentralOAuthFixture(t, false)
	ctx := t.Context()
	initial, err := f.client.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	request := ResourceInputRequest{CatalogID: f.descriptor.Item.ID, ContractSHA256: f.descriptor.ContractSHA256, Recipient: f.recipient}
	if _, err := f.client.ResourceInput(ctx, request); err == nil {
		t.Fatal("default service exposes resource input")
	}
	config := f.backend.Load().config
	input := ResourceInput{Key: "resource_id", Label: "Resource identifier", MaxLength: 36}
	config.ResourceInputs = map[string]ResourceInput{request.CatalogID: input}
	server, err := NewServer(config)
	if err != nil {
		t.Fatal(err)
	}
	f.backend.Store(server)
	config.ResourceInputs[request.CatalogID] = ResourceInput{Key: "mutated", Label: "Mutation", MaxLength: 1}

	unchanged, err := f.client.Catalog(ctx)
	if err != nil || !reflect.DeepEqual(initial.Connectors, unchanged.Connectors) || initial.Revision != unchanged.Revision {
		t.Fatalf("existing signed descriptor changed: %v", err)
	}
	wire, _ := json.Marshal(request)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodPost, resourceInputPath, strings.NewReader(string(wire))))
	if response.Code != http.StatusUnauthorized || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unsigned request was not denied")
	}
	result, err := DispatchRunner(ctx, f.client, "central.resource_input", wire)
	if err != nil || result != input {
		t.Fatalf("resource input lost verbatim schema: %v", err)
	}
	var envelope SignedCatalog
	if err := f.client.call(ctx, http.MethodPost, resourceInputPath, request, &envelope, true); err != nil {
		t.Fatal(err)
	}
	other := request
	other.Recipient.SubjectID = "other"
	if _, err := f.client.verifyResourceInput(envelope, other); !errors.Is(err, ErrInvalidCatalog) {
		t.Fatal("proof usable for a different recipient")
	}
	foreignInstallation, err := auth.NewIdentity("host", "Other fixture host")
	if err != nil {
		t.Fatal(err)
	}
	otherClient := &Client{Identity: foreignInstallation, TrustKeys: f.client.TrustKeys}
	if _, err := otherClient.verifyResourceInput(envelope, request); !errors.Is(err, ErrInvalidCatalog) {
		t.Fatal("proof usable by another installation")
	}
	envelope.Payload[5] ^= 1
	if _, err := f.client.verifyResourceInput(envelope, request); !errors.Is(err, ErrInvalidCatalog) {
		t.Fatal("altered resource input accepted")
	}
	stale := request
	stale.ContractSHA256 = strings.Repeat("0", 64)
	if _, err := f.client.ResourceInput(ctx, stale); err == nil {
		t.Fatal("resource input returned for an unbound connector contract")
	}

	create := CreateRequest{CatalogID: request.CatalogID, Recipient: request.Recipient,
		ContractSHA256: request.ContractSHA256, Operations: []string{f.descriptor.Item.ReadTools[0]}}
	for _, invalid := range []string{"", `{}`, `{"resource_id":1}`, `{"resource_id":" "}`,
		`{"resource_id":"fixture","other":"extra"}`, `{"resource_id":"fixture","resource_id":"duplicate"}`} {
		create.Config = json.RawMessage(invalid)
		if _, err := f.client.Create(ctx, create); err == nil {
			t.Fatal("invalid selector admitted")
		}
	}
	create.Config = json.RawMessage(`{"resource_id":"fixture-resource"}`)
	conn, err := f.client.Create(ctx, create)
	if err != nil || conn.Status != "pending" || conn.Recipient != request.Recipient {
		t.Fatalf("valid selector failed to begin provider consent: %v", err)
	}
	vault, err := f.vault.View()
	if err != nil || string(vault.Connections[conn.ID].Binding.Config) != string(create.Config) {
		t.Fatal("selection was not fixed in the appropriate private record")
	}
}

func TestResourceInputRejectsProfilesThatAreNotAvailableScopedOAuthReads(t *testing.T) {
	f := newCentralOAuthFixture(t, true)
	config := f.backend.Load().config
	config.ResourceInputs = map[string]ResourceInput{
		f.descriptor.Item.ID: {Key: "issue_id", Label: "Issue", MaxLength: 36},
	}
	if _, err := NewServer(config); err == nil {
		t.Fatal("write-capable profile accepted a resource selector")
	}
	delete(config.ResourceInputs, f.descriptor.Item.ID)
	config.ResourceInputs["unknown"] = ResourceInput{Key: "issue_id", Label: "Issue", MaxLength: 36}
	if _, err := NewServer(config); err == nil {
		t.Fatal("resource selector created a new connector on its own")
	}

	readOnly := newCentralOAuthFixture(t, false)
	config = readOnly.backend.Load().config
	config.ResourceInputs = map[string]ResourceInput{
		readOnly.descriptor.Item.ID: {Key: "api_token", Label: "Secret", MaxLength: 36},
	}
	if _, err := NewServer(config); err == nil {
		t.Fatal("credential-shaped field accepted as a resource selector")
	}
}
