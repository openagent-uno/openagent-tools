//go:build darwin || linux

package central

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

type pegelHTTP func(*http.Request) (*http.Response, error)

func (do pegelHTTP) Do(request *http.Request) (*http.Response, error) { return do(request) }

func TestPegelOnlineExplicitQualificationAndConnectionLifecycle(t *testing.T) {
	const station = "d2d025a2-e691-4986-b9c4-923e7f1a47c3"
	const timestamp = "2026-12-14T01:30:00+01:00"
	const endpoint = "https://pegelonline.wsv.de/webservices/rest-api/v2/stations/" + station + "/W.json?includeCurrentMeasurement=true"
	id := providers.PegelOnlineID
	card, ok := connectors.Lookup(id)
	if !ok || card.Available || card.Auth != "none" || len(card.ReadTools) != 1 || card.ReadTools[0] != providers.PegelOnlineRead || len(card.AgentTools) != 0 {
		t.Fatal("wrong PEGELONLINE public descriptor or default availability")
	}
	var providerCalls atomic.Int32
	f := newServiceConfigFixture(t)
	runtime, err := connectors.NewRuntime(pegelHTTP(func(request *http.Request) (*http.Response, error) {
		providerCalls.Add(1)
		if request.Method != http.MethodGet || request.URL.String() != endpoint || request.Body != nil || request.Header.Get("Authorization") != "" {
			t.Error("unexpected provider request")
		}
		body := `{"shortname":"W","unit":"cm","currentMeasurement":{"timestamp":"` + timestamp + `","value":96.0,"stateMnwMhw":"normal"}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defaults := BuildDescriptors(runtime, nil, nil)
	f.config.QualifiedCatalogIDs = []string{id}
	f.write(t)
	service, closeVault, err := LoadService(f.path, f.broker, runtime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeVault() })
	for _, entry := range defaults {
		qualified, ok := service.config.Registry.Lookup(entry.Item.ID)
		if !ok || entry.Item.Available || entry.ContractSHA256 != qualified.ContractSHA256 || qualified.Item.Available != (entry.Item.ID == id) {
			t.Fatalf("qualification changed the wrong entry or contract: %s", entry.Item.ID)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/installations" {
			f.broker.ServeHTTP(w, r)
			return
		}
		service.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	f.broker.Origin = server.URL
	ctx := context.Background()
	identity, err := auth.NewIdentity("fixture-host", "Fixture host")
	if err != nil {
		t.Fatal(err)
	}
	registration := &auth.Client{Origin: server.URL, Identity: identity, AllowLoopback: true}
	if err := registration.Register(ctx); err != nil {
		t.Fatal(err)
	}
	public := ed25519.PrivateKey(f.signing).Public().(ed25519.PublicKey)
	client := &Client{Origin: server.URL, Identity: identity, AllowLoopback: true, TrustKeys: map[string]ed25519.PublicKey{f.config.SigningKeyID: public}}
	catalog, err := client.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var descriptor Descriptor
	for _, entry := range catalog.Connectors {
		if entry.Item.Available {
			if descriptor.Item.ID != "" {
				t.Fatal("qualification exposed more than one signed connector")
			}
			descriptor = entry
		}
	}
	if descriptor.Item.ID != id || descriptor.Setup.Mode != "none" || descriptor.Setup.Interaction != "none" ||
		len(descriptor.Operations) != 1 || descriptor.Operations[0].Name != providers.PegelOnlineRead ||
		descriptor.Operations[0].Risk != domain.RiskRead || descriptor.Operations[0].Mode != domain.OperationTyped {
		t.Fatal("wrong signed PEGELONLINE qualification contract")
	}
	recipient := Recipient{WorkspaceID: "workspace", SubjectID: "owner"}
	connection, err := client.Create(ctx, CreateRequest{CatalogID: id, ContractSHA256: descriptor.ContractSHA256, Recipient: recipient, Operations: []string{providers.PegelOnlineRead}})
	if err != nil || connection.Status != "connected" || connection.AuthorizationURL != "" {
		t.Fatalf("credential-free enrollment failed: %v", err)
	}
	input := InvokeRequest{Recipient: recipient, ContractSHA256: connection.ContractSHA256, GrantRevision: connection.GrantRevision,
		InvocationID: "read-one", Operation: providers.PegelOnlineRead, Arguments: json.RawMessage(`{"station_id":"` + station + `"}`)}
	foreign := input
	foreign.Recipient.SubjectID = "other"
	if _, err := client.Invoke(ctx, connection.ID, foreign); err == nil || providerCalls.Load() != 0 {
		t.Fatal("a different recipient could invoke the connection")
	}
	result, err := client.Invoke(ctx, connection.ID, input)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || result.Result == nil {
		t.Fatalf("qualified PEGELONLINE read failed: %v", err)
	}
	var data map[string]any
	raw, _ := json.Marshal(result.Result.Data)
	if json.Unmarshal(raw, &data) != nil || len(data) != 4 || data["station_id"] != station || data["timestamp"] != timestamp || data["unit"] != "cm" || data["value"] != float64(96) {
		t.Fatalf("wrong measurement projection: %s", raw)
	}
	if disconnected, err := client.Disconnect(ctx, connection.ID, recipient); err != nil || disconnected.Status != "disconnected" {
		t.Fatalf("disconnect failed: %v", err)
	}
	input.InvocationID = "after-disconnect"
	if _, err := client.Invoke(ctx, connection.ID, input); err == nil || providerCalls.Load() != 1 {
		t.Fatal("disconnected connection reached the provider")
	}
}
