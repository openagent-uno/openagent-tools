package central

import (
	"bytes"
	"context"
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

func TestLinearMCPQualificationReadsOnlyTheConfiguredIssue(t *testing.T) {
	t.Run("private", func(t *testing.T) { testLinearMCPRead(t, false) })
	t.Run("public", func(t *testing.T) { testLinearMCPRead(t, true) })
}

func testLinearMCPRead(t *testing.T, enablePublic bool) {
	t.Helper()
	const (
		catalogID    = linearMCPQualificationCatalogID
		targetIssue  = "FIX-7"
		foreignIssue = "FIX-8"
		operation    = "files.linear_mcp.issues.get"
		token        = "SYNTHETIC-LINEAR-MCP-ACCESS"
	)
	ctx := context.Background()
	fixture := newQualificationFixtureWithProvider(t, func(base, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.LinearMCPProvider, AppID: "fixture-linear-mcp-app", ClientID: "fixture-linear-mcp-client",
			AuthorizationURL: oauth.LinearMCPIssuer + "/authorize", TokenURL: oauth.LinearMCPIssuer + "/token",
			RedirectURI: base + "/v1/oauth/linear_mcp/callback",
			Resource:    oauth.LinearMCPResource, Scopes: []string{oauth.LinearMCPReadScope},
			PKCE: true, TokenEndpointAuthMethod: oauth.PublicClientAuth,
		}
	})
	provider := fixture.config.Auth.Providers[oauth.LinearMCPProvider]
	var exchanges, wireCalls, issueReads atomic.Int32
	var responseCase atomic.Int32
	fixture.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != provider.TokenURL || req.ParseForm() != nil ||
			req.Form.Get("client_id") != provider.ClientID || req.Form.Get("grant_type") != "authorization_code" ||
			req.Form.Get("code") != "fixture-code" || req.Form.Get("code_verifier") == "" ||
			req.Form.Get("redirect_uri") != provider.RedirectURI || req.Form.Get("resource") != provider.Resource ||
			req.Form.Has("client_secret") || req.Header.Get("Authorization") != "" {
			return nil, errors.New("unexpected public-client token exchange")
		}
		exchanges.Add(1)
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(
			`{"access_token":%q,"refresh_token":"fixture-refresh","token_type":"Bearer","expires_in":3600,"scope":%q}`, token, oauth.LinearMCPReadScope)), nil
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		wireCalls.Add(1)
		if req.Method != http.MethodPost || req.URL.String() != oauth.LinearMCPResource ||
			req.Header.Get("Authorization") != "Bearer "+token {
			return nil, errors.New("unexpected provider request")
		}
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
			return nil, err
		}
		var result string
		switch message.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
		case "notifications/initialized":
			return googleQualificationResponse(req, http.StatusAccepted, ""), nil
		case "tools/call":
			expected := `{"fields":["title"],"id":"` + targetIssue + `"}`
			if message.Params.Name != "get_issue" || string(message.Params.Arguments) != expected {
				return nil, errors.New("unexpected Linear tool or target")
			}
			issueReads.Add(1)
			// The hosted get_issue declaration provided no output schema.
			// These are synthetic candidate responses, never live evidence.
			switch responseCase.Load() {
			case 0:
				result = `{"structuredContent":{"id":"` + targetIssue + `","title":"Controlled title"}}`
			case 1:
				result = `{"structuredContent":{"id":"` + foreignIssue + `","title":"Controlled title"}}`
			case 2:
				result = `{"structuredContent":{"issue":{"id":"` + targetIssue + `","title":"Controlled title"}}}`
			case 3:
				result = `{"structuredContent":{"id":"` + targetIssue + `","title":"Controlled title","description":"Must not be passed through"}}`
			}
		default:
			return nil, errors.New("unexpected MCP method")
		}
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, message.ID, result)), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	fixture.config.Executor = runtime
	defaultDescriptors := BuildDescriptors(runtime, nil, fixture.config.Auth.Providers)
	registry := fixtureRegistry(t, fixture.key, 9, defaultDescriptors...)
	public, _ := registry.Lookup(catalogID)
	if public.Item.Available || len(public.Operations) != 1 || public.Operations[0].Name != operation {
		t.Fatal("Linear MCP must have one unavailable public descriptor")
	}
	rule := fixture.rule
	rule.ID, rule.CatalogID, rule.Revision = "fixture-linear-mcp-trial", catalogID, 2
	rule.ExpiresAt = fixture.now().Add(time.Minute)
	fixture.config.Qualifications = []QualificationAdmission{rule}
	before := registry.Snapshot(fixture.now())
	fixture.replace(t, &fixture.rule, registry)
	after := registry.Snapshot(fixture.now())
	if !bytes.Equal(before.Payload, after.Payload) || before.Signature != after.Signature {
		t.Fatal("private trial changed public snapshot")
	}
	foreign := Recipient{WorkspaceID: rule.Recipient.WorkspaceID, SubjectID: "fixture-foreign"}
	if _, err := fixture.client.QualificationCatalogFor(ctx, foreign, rule.CatalogID); err == nil {
		t.Fatal("foreign subject qualified")
	}
	catalog, err := fixture.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 || !catalog.Connectors[0].Item.Available {
		t.Fatalf("exact signed private catalog not served: %v", err)
	}
	descriptor := catalog.Connectors[0]
	request := CreateRequest{CatalogID: rule.CatalogID, ContractSHA256: descriptor.ContractSHA256, Recipient: rule.Recipient, Operations: []string{operation}, QualificationID: rule.ID}
	resourceRequest := ResourceInputRequest{CatalogID: request.CatalogID, ContractSHA256: request.ContractSHA256, Recipient: request.Recipient}
	if _, err := fixture.client.ResourceInput(ctx, resourceRequest); err == nil {
		t.Fatal("default public catalog exposed the Linear issue selector")
	}
	request.Config = json.RawMessage(`{"issue_id":"` + targetIssue + `"}`)
	direct := request
	direct.QualificationID = ""
	if _, err := fixture.client.Create(ctx, direct); err == nil {
		t.Fatal("default public catalog permitted direct Linear enrollment")
	}
	var earlierPrivate Connection
	if enablePublic {
		earlierPrivate, err = fixture.client.Create(ctx, request)
		if err != nil || earlierPrivate.Status != "pending" {
			t.Fatalf("private connection did not start before public activation: %v", err)
		}
		selector := ResourceInput{Key: "issue_id", Label: "Issue identifier", MaxLength: 36}
		testLinearMCPPublicStartup(t, fixture, runtime, defaultDescriptors, selector)
		registry := fixtureRegistry(t, fixture.key, 10, BuildDescriptors(runtime,
			map[string]bool{catalogID: true}, fixture.config.Auth.Providers)...)
		fixture.config.ResourceInputs = map[string]ResourceInput{catalogID: selector}
		fixture.replace(t, &fixture.rule, registry)
		publicCatalog, err := fixture.client.Catalog(ctx)
		if err != nil || publicCatalog.Revision != 10 {
			t.Fatalf("public activation did not serve a verified newer catalog: %v", err)
		}
		var listed bool
		for _, d := range publicCatalog.Connectors {
			if d.Item.ID == catalogID {
				listed = d.Item.Available && d.ContractSHA256 == descriptor.ContractSHA256
			}
		}
		if !listed {
			t.Fatal("public activation changed the reviewed descriptor identity")
		}
		if signed, err := fixture.client.ResourceInput(ctx, resourceRequest); err != nil || signed != selector {
			t.Fatalf("verified issue selector unavailable: %v", err)
		}
		request.QualificationID = ""
		write := request
		write.Operations = []string{"files.linear_mcp.issues.update"}
		if _, err := fixture.client.Create(ctx, write); err == nil {
			t.Fatal("public enrollment granted a write operation")
		}
	}
	for _, config := range []string{
		"", `{}`, `{"issue_id":"https://example.invalid"}`, `{"issue_id":"P-FIX-7"}`,
		`{"issue_id":"` + targetIssue + `","fields":["description"]}`,
		`{"issue_id":"` + targetIssue + `","issue_id":"` + foreignIssue + `"}`,
	} {
		request.Config = json.RawMessage(config)
		if _, err := fixture.client.Create(ctx, request); err == nil {
			t.Fatal("invalid target reached OAuth")
		}
	}
	request.Config = json.RawMessage(`{"issue_id":"` + targetIssue + `"}`)
	pending, err := fixture.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" || pending.QualificationID != request.QualificationID {
		t.Fatalf("Linear setup unavailable: %v", err)
	}
	fixture.approveProviderWithCallback(t, pending, provider, oauth.LinearMCPReadScope, func(query url.Values) {
		for _, invalid := range [][]string{nil, {"https://issuer.example"}, {oauth.LinearMCPIssuer, oauth.LinearMCPIssuer}} {
			query["iss"] = invalid
			response, err := fixture.client.HTTP.Get(provider.RedirectURI + "?" + query.Encode())
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusBadRequest || exchanges.Load() != 0 {
				t.Fatal("unbound Linear callback reached token exchange")
			}
		}
		query.Set("iss", oauth.LinearMCPIssuer)
	})
	connection, err := fixture.client.Connection(ctx, pending.ID, rule.Recipient)
	if err != nil || connection.Status != "connected" || exchanges.Load() != 1 {
		t.Fatalf("public-client case failed: %v", err)
	}
	requestRead := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256, GrantRevision: connection.GrantRevision, Operation: operation}
	for i, forbidden := range []string{
		`{"id":"` + foreignIssue + `"}`, `{"fields":["description"]}`, `{"includeRelations":true}`,
	} {
		requestRead.InvocationID = fmt.Sprintf("fixture-override-%d", i)
		requestRead.Arguments = json.RawMessage(forbidden)
		override, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
		if (err == nil && override.Status == "succeeded") || wireCalls.Load() != 0 {
			t.Fatal("untrusted target, fields or expansion reached the provider")
		}
	}
	requestRead.Recipient, requestRead.InvocationID, requestRead.Arguments = foreign, "fixture-other-owner", json.RawMessage(`{}`)
	if _, err := fixture.client.Invoke(ctx, connection.ID, requestRead); err == nil || wireCalls.Load() != 0 {
		t.Fatal("foreign recipient reached provider")
	}
	requestRead.Recipient = rule.Recipient
	requestRead.InvocationID, requestRead.Arguments = "fixture-first-read", json.RawMessage(`{}`)
	result, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || result.Result == nil || issueReads.Load() != 1 {
		t.Fatalf("Linear issue read did not complete: %v", err)
	}
	data, _ := json.Marshal(result.Result.Data)
	if string(data) != `{"id":"`+targetIssue+`","title":"Controlled title"}` {
		t.Fatal("result failed the exact issue title projection")
	}
	for i := int32(1); i <= 3; i++ {
		responseCase.Store(i)
		requestRead.InvocationID = fmt.Sprintf("fixture-rejected-response-%d", i)
		mismatch, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
		if (err == nil && (mismatch.Status == "succeeded" || mismatch.ResultAvailable || mismatch.Result != nil)) || issueReads.Load() != i+1 {
			t.Fatal("mismatched, wrapped or overbroad response was exposed")
		}
	}
	closed := connection
	if enablePublic {
		fixture.approveProviderWithCallback(t, earlierPrivate, provider, oauth.LinearMCPReadScope, func(query url.Values) {
			query.Set("iss", oauth.LinearMCPIssuer)
		})
		closed, err = fixture.client.Connection(ctx, earlierPrivate.ID, rule.Recipient)
		if err != nil || closed.Status != "connected" || closed.QualificationID != rule.ID {
			t.Fatalf("previous private connection did not retain its admission: %v", err)
		}
	}
	fixture.clock.Store(rule.ExpiresAt.Add(time.Second).UnixNano())
	requestRead.GrantRevision, requestRead.InvocationID = closed.GrantRevision, "fixture-expired"
	if _, err := fixture.client.Invoke(ctx, closed.ID, requestRead); err == nil || issueReads.Load() != 4 {
		t.Fatal("expired qualification reached provider")
	}
	disconnected, err := fixture.client.Disconnect(ctx, closed.ID, rule.Recipient)
	if err != nil || disconnected.Status != "disconnected" {
		t.Fatalf("closed private handle could not be cleaned up: %v", err)
	}
	if enablePublic {
		fixture.config.ResourceInputs = nil
		fixture.replace(t, &fixture.rule, fixtureRegistry(t, fixture.key, 11, defaultDescriptors...))
		if _, err := fixture.client.Connection(ctx, connection.ID, rule.Recipient); err == nil {
			t.Fatal("public grant remained available after disabling public enrollment")
		}
	}
}

func testLinearMCPPublicStartup(t *testing.T, fixture *qualificationFixture, runtime *connectors.Runtime, defaults []Descriptor, selector ResourceInput) {
	t.Helper()
	const catalogID = linearMCPQualificationCatalogID
	qualified := map[string]bool{catalogID: true}
	active := BuildDescriptors(runtime, qualified, fixture.config.Auth.Providers)
	providers := maps.Clone(fixture.config.Auth.Providers)
	linear := providers[oauth.LinearMCPProvider]
	delete(providers, oauth.LinearMCPProvider)
	unconfigured := BuildDescriptors(runtime, qualified, providers)
	linear.Scopes = []string{oauth.LinearMCPReadScope, "write"}
	providers[oauth.LinearMCPProvider] = linear
	overbroad := BuildDescriptors(runtime, qualified, providers)
	if len(defaults) != len(active) || len(active) != len(unconfigured) || len(active) != len(overbroad) {
		t.Fatal("public activation changed the compiled catalog membership")
	}
	foundLegacy := false
	for i, d := range defaults {
		if d.Item.ID == catalogID {
			if d.Item.Available || !active[i].Item.Available || unconfigured[i].Item.Available || overbroad[i].Item.Available {
				t.Fatal("Linear exposure failed the opt-in, app or exact-scope gate")
			}
			continue
		}
		if !reflect.DeepEqual(d, active[i]) {
			t.Fatalf("activation changed existing descriptor %q", d.Item.ID)
		}
		foundLegacy = foundLegacy || (d.Item.ID == "linear" && d.Item.Auth == "token")
	}
	if !foundLegacy {
		t.Fatal("existing token-authenticated Linear entry missing")
	}
	config := fixture.config
	config.Registry = fixtureRegistry(t, fixture.key, 10, active...)
	for _, inputs := range []map[string]ResourceInput{
		nil,
		{catalogID: {Key: "project_id", Label: selector.Label, MaxLength: selector.MaxLength}},
		{catalogID: {Key: selector.Key, Label: selector.Label, MaxLength: 0}},
	} {
		config.ResourceInputs = inputs
		if _, err := NewServer(config); err == nil {
			t.Fatal("public connector started with absent or invalid issue input metadata")
		}
	}
}
