package central

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestNotionMCPQualificationReadsOnlyTheConfiguredPage(t *testing.T) {
	const (
		targetPage  = "1234567812344123a123123456789abc"
		foreignPage = "1111111111114111a111111111111111"
		operation   = "files.notion_mcp.pages.get"
		token       = "SYNTHETIC-NOTION-MCP-ACCESS"
	)
	ctx := context.Background()
	fixture := newQualificationFixtureWithProvider(t, func(base, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.NotionMCPProvider, AppID: "fixture-notion-mcp-app", ClientID: "fixture-notion-mcp-client",
			AuthorizationURL: "https://mcp.notion.com/authorize", TokenURL: "https://mcp.notion.com/token",
			RevocationURL: "https://mcp.notion.com/token",
			RedirectURI:   base + "/v1/oauth/notion_mcp/callback",
			Resource:      oauth.NotionMCPResource, Scopes: []string{oauth.NotionMCPScope},
			PKCE: true, TokenEndpointAuthMethod: oauth.PublicClientAuth,
		}
	})
	provider := fixture.config.Auth.Providers[oauth.NotionMCPProvider]
	var exchanges, authCalls, wireCalls, pageReads atomic.Int32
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
			`{"access_token":%q,"refresh_token":"fixture-refresh","token_type":"Bearer","expires_in":3600,"scope":%q}`, token, oauth.NotionMCPScope)), nil
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		wireCalls.Add(1)
		if req.Method != http.MethodPost || req.URL.String() != oauth.NotionMCPResource ||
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
			expected := `{"id":"` + targetPage + `"}`
			if message.Params.Name != "notion-fetch" || string(message.Params.Arguments) != expected {
				return nil, errors.New("unexpected Notion tool or target")
			}
			pageReads.Add(1)
			pageID := targetPage
			if mismatched.Load() {
				pageID = foreignPage
			}
			body, _ := json.Marshal(fmt.Sprintf(`{"metadata":{"type":"page"},"title":"Controlled title","url":"https://www.notion.so/%s","text":"Never projected"}`, pageID))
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
		map[string]bool{notionMCPQualificationCatalogID: true}, fixture.config.Auth.Providers)...)
	public, _ := registry.Lookup(notionMCPQualificationCatalogID)
	if public.Item.Available || len(public.Operations) != 1 || public.Operations[0].Name != operation {
		t.Fatal("Notion MCP must have one unavailable public descriptor")
	}
	rule := fixture.rule
	rule.ID, rule.CatalogID, rule.Revision = "fixture-notion-mcp-trial", notionMCPQualificationCatalogID, 2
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
	for _, config := range []string{`{}`, `{"page_id":"https://example.invalid"}`, `{"page_id":"` + targetPage + `","page_id":"` + foreignPage + `"}`} {
		request.Config = json.RawMessage(config)
		if _, err := fixture.client.Create(ctx, request); err == nil {
			t.Fatal("invalid target reached OAuth")
		}
	}
	request.Config = json.RawMessage(`{"page_id":"` + targetPage + `"}`)
	pending, err := fixture.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" {
		t.Fatalf("private setup unavailable: %v", err)
	}
	fixture.approveProviderWithCallback(t, pending, provider, oauth.NotionMCPScope, func(query url.Values) {
		for _, invalid := range [][]string{nil, {"https://issuer.example"}, {oauth.NotionMCPIssuer, oauth.NotionMCPIssuer}} {
			query["iss"] = invalid
			response, err := fixture.client.HTTP.Get(provider.RedirectURI + "?" + query.Encode())
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusBadRequest || exchanges.Load() != 0 {
				t.Fatal("unbound Notion callback reached token exchange")
			}
		}
		query.Set("iss", oauth.NotionMCPIssuer)
	})
	connection, err := fixture.client.Connection(ctx, pending.ID, rule.Recipient)
	if err != nil || connection.Status != "connected" || exchanges.Load() != 1 {
		t.Fatalf("public-client case failed: %v", err)
	}
	requestRead := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256, GrantRevision: connection.GrantRevision, Operation: operation, InvocationID: "fixture-override", Arguments: json.RawMessage(`{"id":"` + foreignPage + `"}`)}
	override, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
	if (err == nil && override.Status == "succeeded") || wireCalls.Load() != 0 {
		t.Fatal("foreign page reached provider")
	}
	requestRead.InvocationID, requestRead.Arguments = "fixture-first-read", json.RawMessage(`{}`)
	result, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || result.Result == nil || pageReads.Load() != 1 {
		t.Fatalf("private page read did not complete: %v", err)
	}
	data, _ := json.Marshal(result.Result.Data)
	if string(data) != `{"page_id":"`+targetPage+`","title":"Controlled title"}` {
		t.Fatal("result failed the exact page title projection")
	}
	mismatched.Store(true)
	requestRead.InvocationID = "fixture-mismatched-response"
	mismatch, err := fixture.client.Invoke(ctx, connection.ID, requestRead)
	if (err == nil && mismatch.Status == "succeeded") || pageReads.Load() != 2 {
		t.Fatal("mismatched provider page was exposed")
	}
	fixture.clock.Store(rule.ExpiresAt.Add(time.Second).UnixNano())
	requestRead.InvocationID = "fixture-expired"
	if _, err := fixture.client.Invoke(ctx, connection.ID, requestRead); err == nil || pageReads.Load() != 2 {
		t.Fatal("expired qualification reached provider")
	}
	disconnected, err := fixture.client.DisconnectProvider(ctx, connection.ID, rule.Recipient)
	if err != nil || disconnected.Connection.Status != "disconnected" || disconnected.ProviderRevocation != RevocationUnsupported || authCalls.Load() != 1 {
		t.Fatalf("closed private handle failed local cleanup or attempted unsupported revocation: %v", err)
	}
}
