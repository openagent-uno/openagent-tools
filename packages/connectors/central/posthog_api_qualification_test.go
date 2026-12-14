package central

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

func TestPostHogPrivateOAuthReadKeepsTokenContract(t *testing.T) {
	const (
		organization = "12345678-1234-1234-1234-123456789abc"
		projectID    = "123"
		projectRef   = organization + "/" + projectID
		readURL      = oauth.PostHogAPIIssuer + "/api/organizations/" + organization + "/projects/" + projectID + "/"
		access       = "fixture-posthog-access"
		refresh      = "fixture-posthog-refresh"
		rotated      = "fixture-posthog-rotated"
		manual       = "fixture-posthog-manual"
	)
	ctx := t.Context()
	f := newQualificationFixtureWithProvider(t, func(base, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.PostHogAPIProvider, AppID: "fixture-posthog-app", ClientID: "fixture-posthog-client",
			AuthorizationURL: oauth.PostHogAPIAuthorize, TokenURL: oauth.PostHogAPIToken,
			RevocationURL: oauth.PostHogAPIRevoke, RedirectURI: base + "/v1/oauth/posthog/callback",
			Scopes: []string{oauth.PostHogAPIProjectScope}, PKCE: true,
			TokenEndpointAuthMethod: oauth.PublicClientAuth, RevocationEndpointAuthMethod: oauth.PublicClientAuth,
		}
	})
	app := f.config.Auth.Providers[oauth.PostHogAPIProvider]
	var exchanges, refreshes, oauthReads, manualReads, revokeRefresh, revokeAccess atomic.Int32
	var wrongOrganization atomic.Bool
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.Header.Get("Authorization") != "" ||
			req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || req.ParseForm() != nil ||
			req.PostForm.Get("client_id") != app.ClientID || req.PostForm.Has("client_secret") || req.PostForm.Has("resource") {
			return nil, errors.New("unexpected PostHog OAuth transport")
		}
		form := req.PostForm
		switch req.URL.String() {
		case app.TokenURL:
			if len(form) == 5 && form.Get("grant_type") == "authorization_code" && form.Get("code") == "fixture-code" &&
				form.Get("redirect_uri") == app.RedirectURI && len(form.Get("code_verifier")) == 43 {
				exchanges.Add(1)
				return googleQualificationResponse(req, http.StatusOK,
					"{\"access_token\":\""+access+"\",\"refresh_token\":\""+refresh+"\",\"expires_in\":45,\"scope\":\"project:read\",\"token_type\":\"Bearer\"}"), nil
			}
			if len(form) == 3 && form.Get("grant_type") == "refresh_token" && form.Get("refresh_token") == refresh {
				refreshes.Add(1)
				return googleQualificationResponse(req, http.StatusOK,
					"{\"access_token\":\""+rotated+"\",\"expires_in\":3600,\"scope\":\"project:read\",\"token_type\":\"Bearer\"}"), nil
			}
		case app.RevocationURL:
			if len(form) != 3 {
				break
			}
			if form.Get("token_type_hint") == "refresh_token" && form.Get("token") == refresh {
				revokeRefresh.Add(1)
				return googleQualificationResponse(req, http.StatusOK, ""), nil
			}
			if form.Get("token_type_hint") == "access_token" && form.Get("token") == rotated {
				revokeAccess.Add(1)
				return googleQualificationResponse(req, http.StatusOK, ""), nil
			}
		}
		return nil, errors.New("unexpected PostHog OAuth endpoint or form")
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != readURL || req.ContentLength != 0 || (req.Body != nil && req.Body != http.NoBody) {
			return nil, errors.New("request exceeded the approved PostHog project read")
		}
		switch req.Header.Get("Authorization") {
		case "Bearer " + rotated:
			oauthReads.Add(1)
		case "Bearer " + manual:
			manualReads.Add(1)
		default:
			return nil, errors.New("unexpected PostHog credential")
		}
		org := organization
		if wrongOrganization.Load() {
			org = "87654321-1234-1234-1234-123456789abc"
		}
		return googleQualificationResponse(req, http.StatusOK, "{\"id\":123,\"organization\":\""+org+
			"\",\"name\":\"Fixture project\",\"uuid\":\"fixture-uuid\",\"timezone\":\"UTC\",\"api_token\":\"NEVER_FORWARD\"}"), nil
	})})
	if err != nil {
		t.Fatal(err)
	}

	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-posthog-trial", postHogAPIQualificationCatalogID, projectRef
	publicProviders := maps.Clone(f.config.Auth.Providers)
	delete(publicProviders, app.ID)
	defaults := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, nil, publicProviders)...)
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, nil, f.config.Auth.Providers)...)
	token, ok := registry.Lookup(rule.CatalogID)
	if !ok || token.Item.Auth != "token" || token.Item.Available || len(token.Operations) != 2 {
		t.Fatal("the regular PostHog token surface changed")
	}
	f.config.Executor, f.config.Qualifications = runtime, []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	for _, profile := range []string{"", HostedAPITokenProfile} {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, f.client.Origin+"/v1/registry/catalog", nil)
		if err != nil {
			t.Fatal(err)
		}
		if profile != "" {
			request.Header.Set(SetupProfileHeader, profile)
		}
		response, err := f.client.HTTP.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var signed SignedCatalog
		decodeErr := json.NewDecoder(response.Body).Decode(&signed)
		_ = response.Body.Close()
		catalog, verifyErr := f.client.verifyCatalog(signed)
		if response.StatusCode != http.StatusOK || decodeErr != nil || verifyErr != nil || catalog.Qualification != nil {
			t.Fatalf("public profile %q failed signed discovery: HTTP %d", profile, response.StatusCode)
		}
		baseline := defaults.SnapshotForSetup(catalog.IssuedAt, profile)
		if !bytes.Equal(signed.Payload, baseline.Payload) || signed.Signature != baseline.Signature {
			t.Fatalf("configuring a private OAuth app changed the signed public catalog for profile %q", profile)
		}
	}
	foreign := Recipient{WorkspaceID: rule.Recipient.WorkspaceID, SubjectID: "fixture-other"}
	if _, err := f.client.QualificationCatalogFor(ctx, foreign, rule.CatalogID); err == nil {
		t.Fatal("another owner could view the PostHog trial")
	}
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 {
		t.Fatalf("PostHog qualification unavailable: %v", err)
	}
	d := catalog.Connectors[0]
	if d.Item.Auth != "oauth" || !d.Item.Available || d.ContractSHA256 == token.ContractSHA256 ||
		len(d.Operations) != 1 || d.Operations[0].Name != providers.PostHogProjectGet {
		t.Fatal("PostHog qualification advertised a different operation or the token contract")
	}
	req := CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient, ContractSHA256: d.ContractSHA256,
		Operations: []string{providers.PostHogProjectGet}, Config: json.RawMessage("{\"project_ref\":\"" + projectRef + "\"}")}
	if _, err := f.client.Create(ctx, req); err == nil {
		t.Fatal("private OAuth contract worked without its qualification")
	}
	req.QualificationID = rule.ID
	wrong := req
	wrong.Config = json.RawMessage("{\"project_ref\":\"" + organization + "/124\"}")
	if _, err := f.client.Create(ctx, wrong); err == nil {
		t.Fatal("a different project obtained OAuth consent")
	}
	wrong = req
	wrong.Operations = []string{"files.posthog.projects.list"}
	if _, err := f.client.Create(ctx, wrong); err == nil {
		t.Fatal("OAuth consent admitted project listing")
	}
	pending, err := f.client.Create(ctx, req)
	if err != nil || pending.Status != "pending" {
		t.Fatalf("could not start the private OAuth grant: %v", err)
	}
	f.approveProvider(t, pending, app, oauth.PostHogAPIProjectScope)
	conn, err := f.client.Complete(ctx, pending.ID, rule.Recipient)
	if err != nil || conn.Status != "connected" || exchanges.Load() != 1 {
		t.Fatalf("could not complete PostHog PKCE: %v", err)
	}
	in := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: d.ContractSHA256, GrantRevision: conn.GrantRevision,
		Operation: providers.PostHogProjectGet, InvocationID: "project-override", Arguments: json.RawMessage("{\"project_id\":\"124\"}")}
	if result, err := f.client.Invoke(ctx, conn.ID, in); (err == nil && result.ResultAvailable) || oauthReads.Load() != 0 {
		t.Fatal("a model argument overrode the binding")
	}
	in.InvocationID, in.Arguments = "read-selected-project", json.RawMessage("{}")
	result, err := f.client.Invoke(ctx, conn.ID, in)
	if err != nil || result.Status != "succeeded" || result.Result == nil || refreshes.Load() != 1 || oauthReads.Load() != 1 {
		t.Fatalf("selected PostHog project read failed: status=%q result=%t refreshes=%d reads=%d err=%v", result.Status, result.Result != nil, refreshes.Load(), oauthReads.Load(), err)
	}
	data, _ := json.Marshal(result.Result.Data)
	if string(data) != "{\"id\":123,\"name\":\"Fixture project\"}" {
		t.Fatal("data exceeded the exact PostHog project projection")
	}
	wrongOrganization.Store(true)
	in.InvocationID = "wrong-project-organization"
	if result, err := f.client.Invoke(ctx, conn.ID, in); (err == nil && result.ResultAvailable) || oauthReads.Load() != 2 {
		t.Fatal("a response from another organization reached the host")
	}
	wrongOrganization.Store(false)
	closed, err := f.client.DisconnectProvider(ctx, conn.ID, rule.Recipient)
	if err != nil || closed.Connection.Status != "disconnected" || closed.ProviderRevocation != RevocationConfirmed ||
		revokeAccess.Load() != 1 || revokeRefresh.Load() != 1 {
		t.Fatalf("PostHog grant revocation failed: %v", err)
	}
	in.InvocationID = "after-provider-revocation"
	if _, err := f.client.Invoke(ctx, conn.ID, in); err == nil || oauthReads.Load() != 2 {
		t.Fatal("revoked OAuth connection reached PostHog")
	}

	expires := time.Now().Add(time.Minute)
	credential, err := domain.NewCredential(domain.CredentialAPIToken, manual, "Authorization", "Bearer", "fixture", &expires)
	if err != nil {
		t.Fatal(err)
	}
	manualResult, err := runtime.Invoke(ctx, connectors.Call{Binding: connectors.Binding{CatalogID: rule.CatalogID,
		Principal: domain.Principal{WorkspaceID: "fixture-workspace"},
		Connection: domain.Connection{ID: "fixture-token", WorkspaceID: "fixture-workspace", Provider: app.ID,
			Capability: domain.Files, Scopes: []string{oauth.PostHogAPIProjectScope}, Enabled: true}},
		Tool: providers.PostHogProjectGet, Arguments: json.RawMessage("{\"organization_id\":\"" + organization + "\",\"project_id\":\"123\"}"),
		Credential: credential, InvocationID: "unchanged-manual-token-read"})
	if err != nil || manualReads.Load() != 1 {
		t.Fatalf("the pre-existing token execution path stopped: %v", err)
	}
	data, _ = json.Marshal(manualResult.Data)
	if string(data) != "{\"id\":123,\"name\":\"Fixture project\",\"timezone\":\"UTC\",\"uuid\":\"fixture-uuid\"}" {
		t.Fatal("the token read lost its original projection")
	}
}
