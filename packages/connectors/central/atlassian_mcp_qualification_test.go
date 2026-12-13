package central

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestAtlassianMCPQualificationReadsOnlyTheConfiguredIssue(t *testing.T) {
	const (
		cloudID   = "12345678-1234-4123-a123-123456789abc"
		issueKey  = "FIXTURE-12"
		operation = "files.atlassian_mcp.issues.get"
		token     = "SYNTHETIC-ROVO-ACCESS"
	)
	ctx := context.Background()
	fixture := newQualificationFixtureWithProvider(t, func(base, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.AtlassianMCPProvider, AppID: "fixture-rovo-app", ClientID: "fixture-rovo-client",
			AuthorizationURL: "https://auth.atlassian.com/authorize", TokenURL: "https://auth.atlassian.com/oauth/token",
			RevocationURL: "https://auth.atlassian.com/oauth/revoke",
			RedirectURI:   base + "/v1/oauth/atlassian_mcp/callback",
			Resource:      oauth.AtlassianMCPResource, Scopes: []string{oauth.AtlassianMCPReadScope},
			PKCE: true, TokenEndpointAuthMethod: oauth.PublicClientAuth,
		}
	})
	provider := fixture.config.Auth.Providers[oauth.AtlassianMCPProvider]
	var exchanges, authCalls, wireCalls, issueReads atomic.Int32
	var mismatched atomic.Bool
	fixture.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		authCalls.Add(1)
		if req.Method != http.MethodPost || req.URL.String() != provider.TokenURL || req.ParseForm() != nil ||
			req.Form.Get("client_id") != provider.ClientID || req.Form.Get("grant_type") != "authorization_code" ||
			req.Form.Get("code") != "fixture-code" || req.Form.Get("code_verifier") == "" ||
			req.Form.Get("redirect_uri") != provider.RedirectURI || req.Form.Get("resource") != provider.Resource ||
			req.Form.Has("client_secret") || req.Header.Get("Authorization") != "" {
			return nil, errors.New("unexpected public-client token exchange")
		}
		exchanges.Add(1)
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(
			`{"access_token":%q,"token_type":"Bearer","expires_in":3600,"scope":%q}`, token, oauth.AtlassianMCPReadScope)), nil
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		wireCalls.Add(1)
		if req.Method != http.MethodPost || req.URL.String() != oauth.AtlassianMCPResource ||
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
			expected := `{"cloudId":"` + cloudID + `","fields":["summary"],"issueIdOrKey":"` + issueKey + `"}`
			if message.Params.Name != "getJiraIssue" || string(message.Params.Arguments) != expected {
				return nil, errors.New("unexpected Rovo tool or target")
			}
			issueReads.Add(1)
			key := issueKey
			if mismatched.Load() {
				key = "FIXTURE-99"
			}
			body, _ := json.Marshal(fmt.Sprintf(`{"data":{"appliedContentFormat":"html","id":"1234","key":%q,"fields":{"summary":"Controlled summary","description":"Never projected"}}}`, key))
			result = `{"content":[{"type":"text","text":` + string(body) + `}]}`
		default:
			return nil, errors.New("unexpected MCP method")
		}
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, message.ID, result)), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	fixture.config.Executor = runtime
	registry := fixtureRegistry(t, fixture.key, 9, BuildDescriptors(runtime,
		map[string]bool{atlassianMCPQualificationCatalogID: true}, fixture.config.Auth.Providers)...)
	public, _ := registry.Lookup(atlassianMCPQualificationCatalogID)
	if public.Item.Available || len(public.Operations) != 1 || public.Operations[0].Name != operation {
		t.Fatal("Atlassian Rovo must have one unavailable public descriptor")
	}
	rule := fixture.rule
	rule.ID, rule.CatalogID, rule.Revision = "fixture-rovo-trial", atlassianMCPQualificationCatalogID, 2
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
	for _, config := range []string{`{}`, `{"cloud_id":"https://example.invalid","issue_key":"FIXTURE-12"}`, `{"cloud_id":"` + cloudID + `","issue_key":"` + issueKey + `","issue_key":"FIXTURE-99"}`} {
		request.Config = json.RawMessage(config)
		if _, err := fixture.client.Create(ctx, request); err == nil {
			t.Fatal("invalid target reached OAuth")
		}
	}
	request.Config = json.RawMessage(`{"cloud_id":"` + cloudID + `","issue_key":"` + issueKey + `"}`)
	pending, err := fixture.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" {
		t.Fatalf("private setup unavailable: %v", err)
	}
	fixture.approveProvider(t, pending, provider, oauth.AtlassianMCPReadScope)
	connection, err := fixture.client.Connection(ctx, pending.ID, rule.Recipient)
	if err != nil || connection.Status != "connected" || exchanges.Load() != 1 {
		t.Fatalf("public-client case failed: %v", err)
	}
	requestRead := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256, GrantRevision: connection.GrantRevision, Operation: operation, InvocationID: "fixture-override", Arguments: json.RawMessage(`{"issue_key":"FIXTURE-99"}`)}
	override, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
	if (err == nil && override.Status == "succeeded") || wireCalls.Load() != 0 {
		t.Fatal("foreign issue reached provider")
	}
	requestRead.InvocationID, requestRead.Arguments = "fixture-first-read", json.RawMessage(`{}`)
	result, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || result.Result == nil || issueReads.Load() != 1 {
		t.Fatalf("private issue read did not complete: %v", err)
	}
	data, _ := json.Marshal(result.Result.Data)
	if string(data) != `{"key":"FIXTURE-12","summary":"Controlled summary"}` {
		t.Fatal("result failed the exact issue summary projection")
	}
	mismatched.Store(true)
	requestRead.InvocationID = "fixture-mismatched-response"
	mismatch, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
	if (err == nil && mismatch.Status == "succeeded") || issueReads.Load() != 2 {
		t.Fatal("mismatched provider issue was exposed")
	}
	fixture.clock.Store(rule.ExpiresAt.Add(time.Second).UnixNano())
	requestRead.InvocationID = "fixture-expired"
	if _, err := fixture.client.Invoke(ctx, connection.ID, requestRead); err == nil || issueReads.Load() != 2 {
		t.Fatal("expired qualification reached provider")
	}
	disconnected, err := fixture.client.DisconnectProvider(ctx, connection.ID, rule.Recipient)
	if err != nil || disconnected.Connection.Status != "disconnected" || disconnected.ProviderRevocation != RevocationUnsupported || authCalls.Load() != 1 {
		t.Fatalf("closed private handle failed local cleanup or attempted unsupported revocation: %v", err)
	}
}
