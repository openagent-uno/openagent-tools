package central

import (
	"bytes"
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

func TestVercelMCPPrivateProjectQualification(t *testing.T) {
	const (
		catalogID  = vercelMCPQualificationCatalogID
		teamID     = "team_fixture"
		projectID  = "prj_fixture"
		projectRef = teamID + "/" + projectID
		operation  = "files.vercel_mcp.projects.get"
		access     = "SYNTHETIC-VERCEL-ACCESS"
	)
	ctx := t.Context()
	f := newQualificationFixtureWithProvider(t, func(origin, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.VercelMCPProvider, AppID: "fixture-vercel", ClientID: origin + "/oauth/client.json",
			AuthorizationURL: oauth.VercelMCPIssuer + "/oauth/authorize", TokenURL: "https://api.vercel.com/login/oauth/token",
			RevocationURL: "https://api.vercel.com/login/oauth/token/revoke", RevocationEndpointAuthMethod: oauth.PublicClientAuth,
			RedirectURI: origin + "/v1/oauth/vercel_mcp/callback", Resource: oauth.VercelMCPResource,
			Scopes: []string{oauth.VercelMCPIdentityScope}, PKCE: true, TokenEndpointAuthMethod: oauth.PublicClientAuth,
		}
	})
	provider := f.config.Auth.Providers[oauth.VercelMCPProvider]
	var exchanges, calls, reads, revocations atomic.Int32
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.ParseForm() != nil || req.Form.Get("client_id") != provider.ClientID ||
			req.Header.Get("Authorization") != "" || req.Form.Has("client_secret") {
			return nil, errors.New("request escaped the metadata client contract")
		}
		switch req.URL.String() {
		case provider.TokenURL:
			if req.Form.Get("grant_type") != "authorization_code" || req.Form.Get("code") != "fixture-code" ||
				req.Form.Get("resource") != provider.Resource || req.Form.Get("redirect_uri") != provider.RedirectURI ||
				len(req.Form.Get("code_verifier")) != 43 {
				return nil, errors.New("unexpected Vercel token exchange")
			}
			exchanges.Add(1)
			return googleQualificationResponse(req, http.StatusOK,
				fmt.Sprintf(`{"access_token":%q,"token_type":"Bearer","expires_in":3600,"scope":"openid"}`, access)), nil
		case provider.RevocationURL:
			if req.Form.Get("token") != access || req.Form.Get("token_type_hint") != "access_token" || len(req.Form) != 3 {
				return nil, errors.New("wrong Vercel revocation target")
			}
			revocations.Add(1)
			return googleQualificationResponse(req, http.StatusOK, ""), nil
		default:
			return nil, errors.New("unexpected Vercel OAuth endpoint")
		}
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		if req.Method != http.MethodPost || req.URL.String() != oauth.VercelMCPResource || req.Header.Get("Authorization") != "Bearer "+access {
			return nil, errors.New("request escaped the Vercel MCP contract")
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
			if message.Params.Name != "get_project" ||
				string(message.Params.Arguments) != `{"projectId":"`+projectID+`","teamId":"`+teamID+`"}` {
				return nil, errors.New("Vercel request changed the fixed tool or identifiers")
			}
			project := projectID
			if reads.Add(1) > 1 {
				project = "prj_other"
			}
			// Synthetic candidate shape. The authenticated remote output contract
			// still needs qualification against an isolated provider project.
			result = fmt.Sprintf(`{"structuredContent":{"id":%q,"teamId":%q,"name":"Fixture project","extra":"fixture private metadata"}}`, project, teamID)
		default:
			return nil, errors.New("unexpected Vercel MCP method")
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
		t.Fatal("Vercel profile became public")
	}
	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-vercel-trial", catalogID, projectRef
	rule.ExpiresAt = f.now().Add(time.Minute)
	f.config.Qualifications = []QualificationAdmission{rule}
	before := registry.Snapshot(f.now())
	f.replace(t, &f.rule, registry)
	after := registry.Snapshot(f.now())
	if !bytes.Equal(before.Payload, after.Payload) || before.Signature != after.Signature {
		t.Fatal("private admission changed the public catalog")
	}
	foreign := Recipient{WorkspaceID: rule.Recipient.WorkspaceID, SubjectID: "fixture-other"}
	if _, err := f.client.QualificationCatalogFor(ctx, foreign, catalogID); err == nil {
		t.Fatal("unadmitted recipient reached the qualification")
	}
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, catalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 {
		t.Fatalf("signed Vercel qualification unavailable: %v", err)
	}
	descriptor := catalog.Connectors[0]
	goodConfig := json.RawMessage(`{"project_ref":"` + projectRef + `"}`)
	request := CreateRequest{CatalogID: catalogID, ContractSHA256: descriptor.ContractSHA256, Recipient: rule.Recipient,
		Operations: []string{operation}, Config: goodConfig}
	if _, err := f.client.Create(ctx, request); err == nil {
		t.Fatal("public creation reached OAuth")
	}
	request.QualificationID = rule.ID
	for _, config := range []string{
		`{"project_ref":"team_other/` + projectID + `"}`,
		`{"project_ref":"` + teamID + `/prj_other"}`,
		`{"project_ref":"` + projectRef + `","project_ref":"` + projectRef + `"}`,
	} {
		request.Config = json.RawMessage(config)
		if _, err := f.client.Create(ctx, request); err == nil {
			t.Fatal("a project outside the fixed admission reached OAuth")
		}
	}
	request.Config = goodConfig
	pending, err := f.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" {
		t.Fatalf("Vercel qualification could not start: %v", err)
	}
	f.approveProviderWithCallback(t, pending, provider, oauth.VercelMCPIdentityScope, func(query url.Values) {
		for _, invalid := range [][]string{nil, {"https://issuer.example"}, {oauth.VercelMCPIssuer, oauth.VercelMCPIssuer}} {
			query["iss"] = invalid
			response, err := f.client.HTTP.Get(provider.RedirectURI + "?" + query.Encode())
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusBadRequest || exchanges.Load() != 0 {
				t.Fatal("unbound Vercel callback reached token exchange")
			}
		}
		query.Set("iss", oauth.VercelMCPIssuer)
	})
	connection, err := f.client.Connection(ctx, pending.ID, rule.Recipient)
	if err != nil || connection.Status != "connected" || exchanges.Load() != 1 {
		t.Fatalf("Vercel credential unavailable: %v", err)
	}
	read := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256, GrantRevision: connection.GrantRevision,
		Operation: operation, InvocationID: "fixture-override", Arguments: json.RawMessage(`{"projectId":"prj_other"}`)}
	if result, err := f.client.Invoke(ctx, connection.ID, read); (err == nil && result.Status == "succeeded") || calls.Load() != 0 {
		t.Fatal("caller override reached Vercel")
	}
	read.InvocationID, read.Arguments = "fixture-read", json.RawMessage(`{}`)
	result, err := f.client.Invoke(ctx, connection.ID, read)
	if err != nil || result.Status != "succeeded" || result.Result == nil || reads.Load() != 1 {
		t.Fatalf("Vercel project read failed: %v", err)
	}
	data, _ := json.Marshal(result.Result.Data)
	if string(data) != `{"id":"`+projectID+`","name":"Fixture project"}` {
		t.Fatal("Vercel response escaped the metadata projection")
	}
	read.InvocationID = "fixture-wrong-response"
	if rejected, err := f.client.Invoke(ctx, connection.ID, read); (err == nil && (rejected.Status == "succeeded" || rejected.ResultAvailable)) || reads.Load() != 2 {
		t.Fatal("Vercel response from another project was exposed")
	}
	closed, err := f.client.DisconnectProvider(ctx, connection.ID, rule.Recipient)
	if err != nil || closed.Connection.Status != "disconnected" || closed.ProviderRevocation != RevocationConfirmed || revocations.Load() != 1 {
		t.Fatalf("Vercel scope could not be revoked: %v", err)
	}
	read.InvocationID = "fixture-after-revocation"
	if _, err := f.client.Invoke(ctx, connection.ID, read); err == nil || reads.Load() != 2 {
		t.Fatal("disconnected Vercel connection reached the provider")
	}
}
