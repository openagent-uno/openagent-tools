//go:build darwin || linux

package central

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

func TestDigitalOceanPrivateQualificationKeepsManualCatalogAndRevokesOnlyBearer(t *testing.T) {
	const project = "4de7ac8b-495b-4884-9a69-1050c6793cd6"
	const otherProject = "12345678-1234-1234-1234-123456789abc"
	const access = "doo_v1_synthetic_access_token"
	const refresh = "dor_v1_synthetic_discarded_refresh"
	const manual = "synthetic-manual-access"
	const listOperation = "files.digitalocean.projects.list"
	const origin = "https://api.digitalocean.com"
	const accessResponse = `{"access_token":"` + access + `","refresh_token":"` + refresh + `","expires_in":3600,"scope":"project:read","token_type":"Bearer"}`
	ctx := t.Context()
	f := newQualificationFixtureWithProvider(t, func(base, _ string) oauth.Provider {
		return oauth.Provider{ID: oauth.DigitalOceanProvider, AppID: "fixture-digitalocean", ClientID: "fixture-digitalocean-client",
			AuthorizationURL: oauth.DigitalOceanAuthorize, TokenURL: oauth.DigitalOceanToken, RevocationURL: oauth.DigitalOceanRevoke,
			RedirectURI: base + "/v1/oauth/digitalocean/callback", Scopes: []string{oauth.DigitalOceanProjectScope}, PKCE: true,
			TokenEndpointAuthMethod: oauth.PublicClientAuth, RevocationEndpointAuthMethod: oauth.DigitalOceanAccessTokenRevoke,
		}
	})
	app := f.config.Auth.Providers[oauth.DigitalOceanProvider]
	var exchanges, privateReads, manualReads, revocations atomic.Int32
	var responseMode atomic.Int32
	var wrongProject atomic.Bool
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.RawQuery != "" || req.ParseForm() != nil ||
			req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			return nil, errors.New("unexpected DigitalOcean OAuth transport")
		}
		form := req.PostForm
		switch req.URL.String() {
		case oauth.DigitalOceanToken:
			if req.Header.Get("Authorization") != "" || len(form) != 5 || form.Get("client_id") != app.ClientID ||
				form.Get("grant_type") != "authorization_code" || form.Get("code") != "fixture-code" ||
				form.Get("redirect_uri") != app.RedirectURI || len(form.Get("code_verifier")) != 43 {
				return nil, errors.New("unexpected DigitalOcean PKCE exchange")
			}
			exchanges.Add(1)
			body := accessResponse
			switch responseMode.Load() {
			case 1:
				body = strings.ReplaceAll(body, `"scope":"project:read",`, "")
			case 2:
				body = strings.ReplaceAll(body, `"project:read"`, `"project:read project:update"`)
			case 3:
				body = strings.ReplaceAll(body, `"expires_in":3600`, `"expires_in":3601`)
			case 4:
				body = strings.ReplaceAll(body, "doo_v1_", "dop_v1_")
			}
			return googleQualificationResponse(req, http.StatusOK, body), nil
		case oauth.DigitalOceanRevoke:
			if len(form) != 1 || form.Get("token") != access || req.Header.Get("Authorization") != "Bearer "+form.Get("token") {
				return nil, errors.New("revocation did not use the same access token as form field and bearer")
			}
			revocations.Add(1)
			return googleQualificationResponse(req, http.StatusOK, "{}"), nil
		}
		return nil, errors.New("unexpected DigitalOcean OAuth destination")
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || (req.Body != nil && req.Body != http.NoBody) {
			return nil, errors.New("unexpected DigitalOcean API request")
		}
		switch req.URL.String() {
		case origin + "/v2/projects/" + project:
			if req.Header.Get("Authorization") != "Bearer "+access {
				return nil, errors.New("unexpected DigitalOcean OAuth bearer")
			}
			privateReads.Add(1)
			id := project
			if wrongProject.Load() {
				id = otherProject
			}
			return googleQualificationResponse(req, http.StatusOK, `{"project":{"id":"`+id+`","name":"Synthetic private project","owner_id":42,"description":"NEVER_FORWARD"}}`), nil
		case origin + "/v2/projects?per_page=1":
			if req.Header.Get("Authorization") != "Bearer "+manual {
				return nil, errors.New("unexpected DigitalOcean manual bearer")
			}
			manualReads.Add(1)
			return googleQualificationResponse(req, http.StatusOK, `{"projects":[{"id":"`+otherProject+`","name":"Manual project","purpose":"testing","environment":"Development","created_at":"2026-12-14T00:00:00Z","owner_id":42}]}`), nil
		}
		return nil, errors.New("DigitalOcean request exceeded the configured operation")
	})})
	if err != nil {
		t.Fatal(err)
	}
	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-digitalocean-project", oauth.DigitalOceanProvider, project
	f.config.Executor, f.config.Qualifications = runtime, []QualificationAdmission{rule}
	withoutPrivate := maps.Clone(f.config.Auth.Providers)
	delete(withoutPrivate, app.ID)
	var public Descriptor
	for _, availability := range []map[string]bool{nil, {rule.CatalogID: true}} {
		baseline := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, availability, withoutPrivate)...)
		registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, availability, f.config.Auth.Providers)...)
		f.replace(t, &f.rule, registry)
		public, _ = registry.Lookup(rule.CatalogID)
		if public.Item.Auth != "token" || len(public.Operations) != 2 {
			t.Fatal("DigitalOcean lost its public manual-token contract")
		}
		for _, profile := range []string{"", HostedAPITokenProfile} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.http.URL+"/v1/registry/catalog", nil)
			if err != nil {
				t.Fatal(err)
			}
			if profile != "" {
				req.Header.Set(SetupProfileHeader, profile)
			}
			res, err := f.client.HTTP.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, readErr := io.ReadAll(res.Body)
			_ = res.Body.Close()
			var signed SignedCatalog
			var payload Catalog
			if readErr != nil || res.StatusCode != http.StatusOK || json.Unmarshal(raw, &signed) != nil || json.Unmarshal(signed.Payload, &payload) != nil {
				t.Fatal("could not read the signed public catalog")
			}
			want, err := json.Marshal(baseline.SnapshotForSetup(payload.IssuedAt, profile))
			if err != nil || !bytes.Equal(want, raw) {
				t.Fatalf("private DigitalOcean setup changed public feed %q at availability %t", profile, availability[rule.CatalogID])
			}
		}
	}
	foreign := rule.Recipient
	foreign.SubjectID = "other-subject"
	if _, err := f.client.QualificationCatalogFor(ctx, foreign, rule.CatalogID); err == nil {
		t.Fatal("a foreign recipient obtained the private DigitalOcean catalog")
	}
	private, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || private.Qualification == nil || *private.Qualification != rule || len(private.Connectors) != 1 {
		t.Fatalf("signed DigitalOcean qualification unavailable: %v", err)
	}
	d := private.Connectors[0]
	if d.Item.Auth != "oauth" || !d.Item.Available || d.ContractSHA256 == public.ContractSHA256 || len(d.Operations) != 1 ||
		d.Operations[0].Name != providers.DigitalOceanProjectOperation {
		t.Fatal("private DigitalOcean descriptor did not select just the bound project read")
	}
	publicConn, err := f.client.Create(ctx, CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient,
		ContractSHA256: public.ContractSHA256, Operations: []string{listOperation}})
	if err != nil || publicConn.Status != "pending" || publicConn.QualificationID != "" ||
		!strings.HasPrefix(publicConn.AuthorizationURL, f.http.URL+manualTokenPath) {
		t.Fatalf("coexisting manual-token setup changed: %v", err)
	}
	input := CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient, QualificationID: rule.ID,
		ContractSHA256: d.ContractSHA256, Operations: []string{providers.DigitalOceanProjectOperation},
		Config: json.RawMessage(`{"project_id":"` + project + `"}`)}
	wrong := input
	wrong.Config = json.RawMessage(`{"project_id":"` + otherProject + `"}`)
	if _, err := f.client.Create(ctx, wrong); err == nil {
		t.Fatal("a different project obtained an OAuth redirect")
	}
	wrong = input
	wrong.QualificationID = ""
	if _, err := f.client.Create(ctx, wrong); err == nil {
		t.Fatal("ordinary enrollment used the private OAuth descriptor")
	}
	authorize := func() (Connection, error) {
		pending, err := f.client.Create(ctx, input)
		if err != nil || pending.Status != "pending" {
			t.Fatalf("private DigitalOcean OAuth enrollment failed: %v", err)
		}
		f.approveProvider(t, pending, app, oauth.DigitalOceanProjectScope)
		return f.client.Complete(ctx, pending.ID, rule.Recipient)
	}
	for _, rejected := range []int32{1, 2, 3, 4} {
		responseMode.Store(rejected)
		if _, err := authorize(); err == nil {
			t.Fatalf("unapproved grant %d reached completion", rejected)
		}
	}
	responseMode.Store(0)
	connected, err := authorize()
	if err != nil || connected.Status != "connected" || exchanges.Load() != 5 {
		t.Fatalf("exact DigitalOcean grant failed: %v", err)
	}
	state, err := f.vault.View()
	if err != nil {
		t.Fatal(err)
	}
	token := state.Connections[connected.ID].Token
	if token.AccessToken != access || token.ExpiresAt == nil || token.RefreshToken != "" || token.RefreshExpiresAt != nil {
		t.Fatal("private DigitalOcean setup did not retain just the finite access token")
	}
	if _, err := f.client.Refresh(ctx, connected.ID, rule.Recipient); err == nil || exchanges.Load() != 5 {
		t.Fatal("private DigitalOcean setup attempted provider refresh")
	}
	call := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: d.ContractSHA256, GrantRevision: connected.GrantRevision,
		Operation: providers.DigitalOceanProjectOperation, InvocationID: "project-override", Arguments: json.RawMessage(`{"project_id":"other"}`)}
	if result, err := f.client.Invoke(ctx, connected.ID, call); err == nil && result.ResultAvailable || privateReads.Load() != 0 {
		t.Fatal("caller arguments overrode the admitted project")
	}
	call.InvocationID, call.Arguments = "wrong-provider-project", json.RawMessage(`{}`)
	wrongProject.Store(true)
	if result, err := f.client.Invoke(ctx, connected.ID, call); err == nil && result.ResultAvailable || privateReads.Load() != 1 {
		t.Fatal("provider response bound to a different project reached the host")
	}
	wrongProject.Store(false)
	call.InvocationID = "read-exact-project"
	result, err := f.client.Invoke(ctx, connected.ID, call)
	if err != nil || result.Status != "succeeded" || result.Result == nil || privateReads.Load() != 2 {
		t.Fatalf("bound DigitalOcean project read failed: %v", err)
	}
	data, _ := json.Marshal(result.Result.Data)
	if string(data) != `{"id":"`+project+`","name":"Synthetic private project"}` {
		t.Fatal("DigitalOcean result exceeded the ID and name projection")
	}
	closed, err := f.client.DisconnectProvider(ctx, connected.ID, rule.Recipient)
	if err != nil || closed.Connection.Status != "disconnected" || closed.ProviderRevocation != RevocationConfirmed || revocations.Load() != 1 {
		t.Fatalf("held bearer revocation failed: %v", err)
	}
	call.InvocationID = "after-disconnect"
	if _, err := f.client.Invoke(ctx, connected.ID, call); err == nil || privateReads.Load() != 2 {
		t.Fatal("revoked DigitalOcean binding reached the provider")
	}
	expires := time.Now().Add(time.Minute)
	credential, err := domain.NewCredential(domain.CredentialAPIToken, manual, "Authorization", "Bearer", "fixture", &expires)
	if err != nil {
		t.Fatal(err)
	}
	manualResult, err := runtime.Invoke(ctx, connectors.Call{Binding: connectors.Binding{CatalogID: rule.CatalogID,
		Principal: domain.Principal{WorkspaceID: "fixture-workspace"},
		Connection: domain.Connection{ID: "fixture-token", WorkspaceID: "fixture-workspace", Provider: app.ID,
			Capability: domain.Files, Scopes: []string{oauth.DigitalOceanProjectScope}, Enabled: true}},
		Tool: listOperation, Arguments: json.RawMessage(`{"per_page":1}`), Credential: credential, InvocationID: "manual-projects-list"})
	if err != nil || manualReads.Load() != 1 {
		t.Fatalf("the existing manual-token read changed: %v", err)
	}
	data, _ = json.Marshal(manualResult.Data)
	if !bytes.Contains(data, []byte(`"name":"Manual project"`)) || bytes.Contains(data, []byte(`"owner_id"`)) {
		t.Fatal("the manual project list lost its original projection")
	}
	f.assertPrivate(t)
}
