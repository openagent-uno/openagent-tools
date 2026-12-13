package central

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestAirtableMCPQualificationReadsOnlyTheConfiguredBase(t *testing.T) {
	t.Run("private", func(t *testing.T) { testAirtableMCPRead(t, false) })
	t.Run("public", func(t *testing.T) { testAirtableMCPRead(t, true) })
}

func testAirtableMCPRead(t *testing.T, enablePublic bool) {
	t.Helper()
	const (
		base      = "app123456789ABCDE"
		operation = "files.airtable_mcp.tables.list"
		access    = "SYNTHETIC-AIRTABLE-ACCESS"
		output    = `{"tables":[{"id":"tbl123456789ABCDE","name":"Tasks","description":"do not project this table description","primaryFieldId":"fld123456789ABCDE","fields":[{"id":"fld123456789ABCDE","name":"Title","type":"singleLineText","description":"do not project this field description"}]}]}`
	)
	ctx := t.Context()
	f := newQualificationFixtureWithProvider(t, func(origin, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.AirtableMCPProvider, AppID: "fixture-airtable-mcp-app", ClientID: "fixture-airtable-mcp-client",
			AuthorizationURL: oauth.AirtableMCPIssuer + "/authorize", TokenURL: oauth.AirtableMCPIssuer + "/token",
			RedirectURI: origin + "/v1/oauth/airtable_mcp/callback", Resource: oauth.AirtableMCPResource,
			Scopes: []string{oauth.AirtableMCPReadScope}, PKCE: true, TokenEndpointAuthMethod: oauth.PublicClientAuth,
		}
	})
	provider := f.config.Auth.Providers[oauth.AirtableMCPProvider]
	var exchanges, wireCalls, reads atomic.Int32
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != provider.TokenURL || req.ParseForm() != nil ||
			req.Form.Get("client_id") != provider.ClientID || req.Form.Get("grant_type") != "authorization_code" ||
			req.Form.Get("code") != "fixture-code" || len(req.Form.Get("code_verifier")) != 43 || req.Form.Get("redirect_uri") != provider.RedirectURI ||
			req.Form.Get("resource") != "https://mcp.airtable.com" || req.Form.Has("client_secret") || req.Header.Get("Authorization") != "" {
			return nil, errors.New("unexpected public-client token exchange")
		}
		exchanges.Add(1)
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(
			`{"access_token":%q,"refresh_token":"SYNTHETIC-AIRTABLE-REFRESH","token_type":"Bearer","expires_in":3600,"scope":%q}`, access, oauth.AirtableMCPReadScope)), nil
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		wireCalls.Add(1)
		if req.Method != http.MethodPost || req.URL.String() != "https://mcp.airtable.com/mcp" ||
			req.Header.Get("Authorization") != "Bearer "+access || req.Header.Get("Mcp-Session-Id") != "" {
			return nil, errors.New("unexpected Airtable endpoint, credential or session")
		}
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Version   string          `json:"protocolVersion"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
			return nil, err
		}
		if message.Method != "initialize" && req.Header.Get("Mcp-Protocol-Version") != "2025-11-25" {
			return nil, errors.New("negotiated Airtable version missing")
		}
		var result string
		switch message.Method {
		case "initialize":
			if message.Params.Version != "2025-11-25" {
				return nil, errors.New("unexpected Airtable protocol preference")
			}
			result = `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}`
		case "notifications/initialized":
			return googleQualificationResponse(req, http.StatusAccepted, ""), nil
		case "tools/call":
			if message.Params.Name != "list_tables_for_base" || string(message.Params.Arguments) != `{"baseId":"`+base+`"}` {
				return nil, errors.New("Airtable call changed the fixed tool or base")
			}
			reads.Add(1)
			result = `{"structuredContent":` + output + `}`
		default:
			return nil, errors.New("unexpected Airtable MCP method")
		}
		response := googleQualificationResponse(req, http.StatusOK,
			fmt.Sprintf("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n\n", message.ID, result))
		response.Header.Set("Content-Type", "text/event-stream")
		return response, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	f.config.Executor = runtime
	defaults := BuildDescriptors(runtime, nil, f.config.Auth.Providers)
	registry := fixtureRegistry(t, f.key, 9, defaults...)
	public, _ := registry.Lookup(airtableMCPQualificationCatalogID)
	if public.Item.Available || len(public.Operations) != 1 || public.Operations[0].Name != operation {
		t.Fatal("Airtable MCP must have one unavailable public descriptor")
	}
	rule := f.rule
	rule.ID, rule.CatalogID, rule.Revision = "fixture-airtable-mcp-trial", airtableMCPQualificationCatalogID, 2
	rule.ExpiresAt = f.now().Add(time.Minute)
	f.config.Qualifications = []QualificationAdmission{rule}
	before := registry.Snapshot(f.now())
	f.replace(t, &f.rule, registry)
	after := registry.Snapshot(f.now())
	if !bytes.Equal(before.Payload, after.Payload) || before.Signature != after.Signature {
		t.Fatal("private admission changed the public catalog")
	}
	foreign := Recipient{WorkspaceID: rule.Recipient.WorkspaceID, SubjectID: "fixture-foreign"}
	if _, err := f.client.QualificationCatalogFor(ctx, foreign, rule.CatalogID); err == nil {
		t.Fatal("a different recipient obtained the signed trial")
	}
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 || !catalog.Connectors[0].Item.Available {
		t.Fatalf("exact private trial unavailable: %v", err)
	}
	descriptor := catalog.Connectors[0]
	request := CreateRequest{CatalogID: rule.CatalogID, ContractSHA256: descriptor.ContractSHA256, Recipient: rule.Recipient,
		Operations: []string{operation}, Config: json.RawMessage(`{"base_id":"` + base + `"}`)}
	resource := ResourceInputRequest{CatalogID: request.CatalogID, ContractSHA256: request.ContractSHA256, Recipient: request.Recipient}
	if _, err := f.client.ResourceInput(ctx, resource); err == nil {
		t.Fatal("default catalog exposed the Airtable base selector")
	}
	if _, err := f.client.Create(ctx, request); err == nil {
		t.Fatal("public Create started Airtable OAuth")
	}
	request.QualificationID = rule.ID
	var earlierPrivate Connection
	if enablePublic {
		earlierPrivate, err = f.client.Create(ctx, request)
		if err != nil || earlierPrivate.Status != "pending" {
			t.Fatalf("private trial could not start before public activation: %v", err)
		}
		selector := ResourceInput{Key: "base_id", Label: "Airtable base identifier", MaxLength: 17}
		active := testAirtableMCPPublicStartup(t, f, runtime, defaults, selector)
		f.config.ResourceInputs = map[string]ResourceInput{rule.CatalogID: selector}
		f.replace(t, &f.rule, active)
		signed, err := f.client.Catalog(ctx)
		if err != nil || signed.Revision != 10 {
			t.Fatalf("public Airtable catalog was not signed at the new revision: %v", err)
		}
		candidate, _ := active.Lookup(rule.CatalogID)
		if !candidate.Item.Available || candidate.ContractSHA256 != descriptor.ContractSHA256 {
			t.Fatal("public catalog changed the typed Airtable contract")
		}
		if input, err := f.client.ResourceInput(ctx, resource); err != nil || input != selector {
			t.Fatalf("signed Airtable selector unavailable: %v", err)
		}
		request.QualificationID = ""
		writable := request
		writable.Operations = []string{"files.airtable.records.create"}
		if _, err := f.client.Create(ctx, writable); err == nil {
			t.Fatal("Airtable schema consent allowed a write")
		}
	}
	for _, badConfig := range []string{"", `{}`, `{"base_id":"https://fixture.invalid"}`, `{"baseId":"` + base + `"}`,
		`{"base_id":"` + base + `","other":"extra"}`,
		`{"base_id":"` + base + `","base_id":"` + base + `"}`} {
		invalid := request
		invalid.Config = json.RawMessage(badConfig)
		if _, err := f.client.Create(ctx, invalid); err == nil {
			t.Fatal("invalid Airtable base configuration reached OAuth")
		}
	}
	pending, err := f.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" || pending.QualificationID != request.QualificationID {
		t.Fatalf("Airtable setup unavailable: %v", err)
	}
	f.approveProviderWithCallback(t, pending, provider, oauth.AirtableMCPReadScope, func(query url.Values) {
		for _, invalid := range [][]string{{"https://issuer.example"}, {oauth.AirtableMCPIssuer, oauth.AirtableMCPIssuer}} {
			query["iss"] = invalid
			response, err := f.client.HTTP.Get(provider.RedirectURI + "?" + query.Encode())
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusBadRequest || exchanges.Load() != 0 {
				t.Fatal("foreign or duplicate issuer reached token exchange")
			}
		}
		query.Del("iss")
	})
	connection, err := f.client.Connection(ctx, pending.ID, rule.Recipient)
	if err != nil || connection.Status != "connected" || exchanges.Load() != 1 {
		t.Fatalf("documented issuer-optional callback failed: %v", err)
	}
	read := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256, GrantRevision: connection.GrantRevision,
		Operation: operation, InvocationID: "fixture-override", Arguments: json.RawMessage(`{"baseId":"app987654321ABCDE"}`)}
	if result, err := f.client.Invoke(ctx, connection.ID, read); (err == nil && result.Status == "succeeded") || wireCalls.Load() != 0 {
		t.Fatal("caller-selected base reached Airtable")
	}
	read.Recipient, read.InvocationID, read.Arguments = foreign, "fixture-other-subject", json.RawMessage(`{}`)
	if _, err := f.client.Invoke(ctx, connection.ID, read); err == nil || wireCalls.Load() != 0 {
		t.Fatal("foreign recipient reached Airtable")
	}
	read.Recipient = rule.Recipient
	read.InvocationID, read.Arguments = "fixture-read", json.RawMessage(`{}`)
	result, err := f.client.Invoke(ctx, connection.ID, read)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || result.Result == nil || reads.Load() != 1 || wireCalls.Load() != 3 {
		t.Fatalf("schema read did not complete exactly once: %v", err)
	}
	data, _ := json.Marshal(result.Result.Data)
	if string(data) != `{"tables":[{"fields":[{"id":"fld123456789ABCDE","name":"Title","type":"singleLineText"}],"id":"tbl123456789ABCDE","name":"Tasks","primaryFieldId":"fld123456789ABCDE"}]}` {
		t.Fatal("result failed the bounded Airtable schema projection")
	}
	trial, exchangeCount := connection, int32(1)
	if enablePublic {
		f.approveProviderWithCallback(t, earlierPrivate, provider, oauth.AirtableMCPReadScope, func(query url.Values) {
			query.Del("iss")
		})
		trial, err = f.client.Connection(ctx, earlierPrivate.ID, rule.Recipient)
		exchangeCount++
		if err != nil || trial.Status != "connected" || trial.QualificationID != rule.ID || exchanges.Load() != exchangeCount {
			t.Fatalf("the prior private trial lost its admission: %v", err)
		}
	}
	f.clock.Store(rule.ExpiresAt.Add(time.Second).UnixNano())
	read.GrantRevision = trial.GrantRevision
	read.InvocationID = "fixture-expired"
	if _, err := f.client.Invoke(ctx, trial.ID, read); err == nil || reads.Load() != 1 {
		t.Fatal("expired qualification reached Airtable")
	}
	disconnected, err := f.client.DisconnectProvider(ctx, trial.ID, rule.Recipient)
	if err != nil || disconnected.Connection.Status != "disconnected" || disconnected.ProviderRevocation != RevocationUnsupported || exchanges.Load() != exchangeCount {
		t.Fatalf("closed private handle failed local cleanup: %v", err)
	}
	if !enablePublic {
		return
	}
	read.GrantRevision, read.InvocationID = connection.GrantRevision, "fixture-public-after-trial"
	if result, err := f.client.Invoke(ctx, connection.ID, read); err != nil || result.Status != "succeeded" || reads.Load() != 2 {
		t.Fatalf("private expiry unexpectedly closed the public grant: %v", err)
	}
	f.config.ResourceInputs = nil
	f.replace(t, &f.rule, fixtureRegistry(t, f.key, 11, defaults...))
	read.InvocationID = "fixture-public-disabled"
	if _, err := f.client.Invoke(ctx, connection.ID, read); err == nil || reads.Load() != 2 {
		t.Fatal("unqualified public binding reached Airtable")
	}
	disconnected, err = f.client.DisconnectProvider(ctx, connection.ID, rule.Recipient)
	if err != nil || disconnected.Connection.Status != "disconnected" || disconnected.ProviderRevocation != RevocationUnsupported {
		t.Fatalf("disabled public handle failed local cleanup: %v", err)
	}
}

func testAirtableMCPPublicStartup(t *testing.T, f *qualificationFixture, runtime *connectors.Runtime, defaults []Descriptor, selector ResourceInput) *Registry {
	t.Helper()
	const catalog = airtableMCPQualificationCatalogID
	qualified := map[string]bool{catalog: true}
	active := BuildDescriptors(runtime, qualified, f.config.Auth.Providers)
	if len(defaults) != len(active) {
		t.Fatal("availability changed catalog membership")
	}
	legacy := false
	for i, d := range defaults {
		if d.Item.ID == catalog {
			if d.Item.Available || !active[i].Item.Available || !qualificationDescriptor(active[i]) {
				t.Fatal("Airtable did not preserve its exact enrollment profile")
			}
			continue
		}
		if !reflect.DeepEqual(d, active[i]) {
			t.Fatalf("Airtable activation changed unrelated descriptor %q", d.Item.ID)
		}
		legacy = legacy || d.Item.ID == "airtable"
	}
	if !legacy {
		t.Fatal("legacy Airtable descriptor missing")
	}
	providers := maps.Clone(f.config.Auth.Providers)
	provider := providers[oauth.AirtableMCPProvider]
	for _, change := range []func(*oauth.Provider){
		func(p *oauth.Provider) { p.ID = "" },
		func(p *oauth.Provider) { p.Scopes = []string{oauth.AirtableMCPReadScope, "schema.bases:write"} },
		func(p *oauth.Provider) { p.Resource = "https://api.airtable.com" },
		func(p *oauth.Provider) { p.TokenEndpointAuthMethod = "client_secret_post" },
	} {
		invalid := provider
		change(&invalid)
		providers[oauth.AirtableMCPProvider] = invalid
		blocked := fixtureRegistry(t, f.key, 10, BuildDescriptors(runtime, qualified, providers)...)
		if descriptor, _ := blocked.Lookup(catalog); descriptor.Item.Available {
			t.Fatal("unreviewed Airtable OAuth profile was publicly exposed")
		}
	}
	registry := fixtureRegistry(t, f.key, 10, active...)
	config := f.config
	config.Registry = registry
	for _, inputs := range []map[string]ResourceInput{
		nil,
		{catalog: {Key: "table_id", Label: selector.Label, MaxLength: selector.MaxLength}},
		{catalog: {Key: selector.Key, Label: selector.Label}},
	} {
		config.ResourceInputs = inputs
		if _, err := NewServer(config); err == nil {
			t.Fatal("public Airtable started without its exact base selector")
		}
	}
	return registry
}
