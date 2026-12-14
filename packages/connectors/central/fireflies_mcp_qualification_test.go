package central

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestFirefliesMCPPrivateTranscriptQualification(t *testing.T) {
	const (
		catalogID    = firefliesMCPQualificationCatalogID
		operation    = "files.fireflies_mcp.transcripts.get"
		transcriptID = "Fixture_Meeting-1"
		access       = "fixture-fireflies-access"
		refresh      = "fixture-fireflies-refresh"
		secret       = "fixture-fireflies-secret"
	)
	ctx := t.Context()
	f := newQualificationFixtureWithProvider(t, func(origin, root string) oauth.Provider {
		secretFile := filepath.Join(root, "fireflies-secret")
		if err := os.WriteFile(secretFile, []byte(secret), 0600); err != nil {
			t.Fatal(err)
		}
		return oauth.Provider{
			ID: oauth.FirefliesMCPProvider, AppID: "fixture-fireflies", ClientID: "fixture-fireflies",
			SecretFile: secretFile, TokenEndpointAuthMethod: "client_secret_post", RevocationEndpointAuthMethod: "client_secret_post",
			AuthorizationURL: oauth.FirefliesMCPIssuer + "authorize", TokenURL: oauth.FirefliesMCPIssuer + "token",
			RevocationURL: oauth.FirefliesMCPIssuer + "revoke", RedirectURI: origin + "/v1/oauth/fireflies_mcp/callback",
			Resource: oauth.FirefliesMCPResource, Scopes: []string{oauth.FirefliesMCPReadScope}, PKCE: true,
		}
	})
	provider := f.config.Auth.Providers[oauth.FirefliesMCPProvider]
	var accessRevoked, refreshRevoked atomic.Bool
	var exchangeCount atomic.Int32
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.ParseForm() != nil || req.Form.Get("client_id") != provider.ClientID ||
			req.Form.Get("client_secret") != secret || req.Header.Get("Authorization") != "" {
			return nil, errors.New("unexpected Fireflies client authentication")
		}
		switch req.URL.String() {
		case provider.TokenURL:
			if req.Form.Get("grant_type") != "authorization_code" || req.Form.Get("code") != "fixture-code" ||
				req.Form.Get("resource") != provider.Resource || req.Form.Get("redirect_uri") != provider.RedirectURI ||
				len(req.Form.Get("code_verifier")) != 43 {
				return nil, errors.New("unexpected Fireflies exchange")
			}
			scope := oauth.FirefliesMCPReadScope
			if exchangeCount.Add(1) == 1 {
				scope += " askfred.write"
			}
			return googleQualificationResponse(req, http.StatusOK,
				fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"token_type":"Bearer","expires_in":3600,"scope":%q}`,
					access, refresh, scope)), nil
		case provider.RevocationURL:
			hint := req.Form.Get("token_type_hint")
			if len(req.Form) != 4 {
				return nil, errors.New("unexpected Fireflies revocation fields")
			}
			switch {
			case hint == "access_token" && req.Form.Get("token") == access:
				accessRevoked.Store(true)
			case hint == "refresh_token" && req.Form.Get("token") == refresh:
				refreshRevoked.Store(true)
			default:
				return nil, errors.New("unexpected Fireflies revocation target")
			}
			return googleQualificationResponse(req, http.StatusOK, ""), nil
		default:
			return nil, errors.New("unexpected Fireflies OAuth endpoint")
		}
	})}
	if !oauth.SupportsGrantRevocation(provider) {
		t.Fatal("confidential revocation profile is unavailable")
	}
	withoutSecret := provider
	withoutSecret.SecretFile = ""
	if oauth.SupportsGrantRevocation(withoutSecret) {
		t.Fatal("public client qualified for confidential revocation")
	}
	var readCount atomic.Int32
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != oauth.FirefliesMCPResource || req.Header.Get("Authorization") != "Bearer "+access {
			return nil, errors.New("request changed Fireflies resource")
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
			result = `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}}}`
		case "notifications/initialized":
			return googleQualificationResponse(req, http.StatusAccepted, ""), nil
		case "tools/call":
			if message.Params.Name != "get_transcript" || string(message.Params.Arguments) != `{"transcriptId":"`+transcriptID+`"}` {
				return nil, errors.New("request changed the fixed transcript selection")
			}
			id := transcriptID
			if readCount.Add(1) > 1 {
				id = "other"
			}
			result = fmt.Sprintf(`{"structuredContent":{"data":{"transcript":{"id":%q,"title":"Fixture meeting","sentences":[{"text":"private"}]}}}}`, id)
		default:
			return nil, errors.New("unexpected Fireflies MCP method")
		}
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, message.ID, result)), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	f.config.Executor = runtime
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, map[string]bool{catalogID: true}, f.config.Auth.Providers)...)
	public, ok := registry.Lookup(catalogID)
	if !ok || public.Item.Available {
		t.Fatal("Fireflies qualification became public")
	}
	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-fireflies-trial", catalogID, transcriptID
	rule.ExpiresAt = f.now().Add(time.Minute)
	f.config.Qualifications = []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, catalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 {
		t.Fatalf("signed qualification unavailable: %v", err)
	}
	descriptor := catalog.Connectors[0]
	request := CreateRequest{CatalogID: catalogID, ContractSHA256: descriptor.ContractSHA256, Recipient: rule.Recipient,
		QualificationID: rule.ID, Operations: []string{operation}, Config: json.RawMessage(`{"transcript_id":"other"}`)}
	if _, err := f.client.Create(ctx, request); err == nil {
		t.Fatal("different transcript reached OAuth")
	}
	request.Config = json.RawMessage(`{"transcript_id":"` + transcriptID + `"}`)
	start := func(checkCallback bool) Connection {
		t.Helper()
		pending, err := f.client.Create(ctx, request)
		if err != nil || pending.Status != "pending" {
			t.Fatalf("qualification could not start: %v", err)
		}
		f.approveProviderWithCallback(t, pending, provider, oauth.FirefliesMCPReadScope, func(query url.Values) {
			if checkCallback {
				query.Set("iss", "https://api.fireflies.ai")
				response, err := f.client.HTTP.Get(provider.RedirectURI + "?" + query.Encode())
				if err != nil {
					t.Fatal(err)
				}
				_ = response.Body.Close()
				if response.StatusCode != http.StatusBadRequest {
					t.Fatal("callback from a mismatched issuer was accepted")
				}
			}
			query.Set("iss", oauth.FirefliesMCPIssuer)
		})
		return pending
	}
	wide := start(false)
	if connection, err := f.client.Connection(ctx, wide.ID, rule.Recipient); err == nil && connection.Status == "connected" {
		t.Fatal("expanded scope became connected")
	}
	pending := start(true)
	connection, err := f.client.Connection(ctx, pending.ID, rule.Recipient)
	if err != nil || connection.Status != "connected" {
		t.Fatalf("qualification connection failed: %v", err)
	}
	read := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256, GrantRevision: connection.GrantRevision,
		Operation: operation, InvocationID: "fixture-override", Arguments: json.RawMessage(`{"transcriptId":"other"}`)}
	if result, err := f.client.Invoke(ctx, connection.ID, read); (err == nil && result.Status == "succeeded") || readCount.Load() != 0 {
		t.Fatal("caller override reached Fireflies")
	}
	read.InvocationID, read.Arguments = "fixture-read", json.RawMessage(`{}`)
	result, err := f.client.Invoke(ctx, connection.ID, read)
	if err != nil || result.Status != "succeeded" || result.Result == nil {
		t.Fatalf("Fireflies transcript read failed: %v", err)
	}
	data, _ := json.Marshal(result.Result.Data)
	if string(data) != `{"id":"`+transcriptID+`","title":"Fixture meeting"}` {
		t.Fatal("transcript content escaped the metadata projection")
	}
	read.InvocationID = "fixture-wrong-response"
	if rejected, err := f.client.Invoke(ctx, connection.ID, read); err == nil && (rejected.Status == "succeeded" || rejected.ResultAvailable) {
		t.Fatal("response from another transcript was exposed")
	}
	closed, err := f.client.DisconnectProvider(ctx, connection.ID, rule.Recipient)
	if err != nil || closed.Connection.Status != "disconnected" || closed.ProviderRevocation != RevocationConfirmed ||
		!accessRevoked.Load() || !refreshRevoked.Load() {
		t.Fatalf("both credentials were not revoked: %v", err)
	}
	read.InvocationID = "fixture-after-revocation"
	if _, err := f.client.Invoke(ctx, connection.ID, read); err == nil || readCount.Load() != 2 {
		t.Fatal("disconnected Fireflies connection reached the provider")
	}
}
