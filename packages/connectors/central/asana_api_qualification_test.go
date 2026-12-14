//go:build darwin || linux

package central

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestAsanaAPIQualificationVerifiesScopeAtExchangeAndRefresh(t *testing.T) {
	const (
		taskGID   = "3141592653589793"
		clientID  = "3141592653589794"
		operation = "files.asana_api.tasks.get"
	)
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.AsanaAPIProvider, AppID: "fixture-asana-rest", ClientID: clientID,
			SecretFile: filepath.Join(root, "app-secret"), PKCE: true,
			AuthorizationURL: oauth.AsanaAPIAuthorize, TokenURL: oauth.AsanaAPIToken,
			RevocationURL: oauth.AsanaAPIRevoke, RedirectURI: base + "/v1/oauth/asana_api/callback",
			Scopes: []string{oauth.AsanaAPITasksScope}, TokenEndpointAuthMethod: "client_secret_post",
			RevocationEndpointAuthMethod: "client_secret_post",
		}
	})
	var responseMode, reads, refreshes, introspections, revocations atomic.Int32
	p := f.config.Auth.Providers[oauth.AsanaAPIProvider]
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.RawQuery != "" || req.Header.Get("Authorization") != "" ||
			req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || req.ParseForm() != nil {
			return nil, errors.New("unexpected Asana OAuth request")
		}
		form := req.PostForm
		switch req.URL.String() {
		case p.TokenURL:
			if form.Get("client_id") != clientID || form.Get("client_secret") != "synthetic-app-secret" || form.Has("resource") {
				return nil, errors.New("unexpected Asana token request")
			}
			if form.Get("grant_type") == "refresh_token" && form.Get("refresh_token") == "CENTRAL-REFRESH-1" {
				refreshes.Add(1)
				return googleQualificationResponse(req, http.StatusOK, `{"access_token":"CENTRAL-ACCESS-2","expires_in":3600,"token_type":"bearer"}`), nil
			}
			if form.Get("grant_type") != "authorization_code" || form.Get("code") != "fixture-code" ||
				form.Get("redirect_uri") != p.RedirectURI || len(form.Get("code_verifier")) != 43 {
				return nil, errors.New("PKCE exchange did not match the app")
			}
			return googleQualificationResponse(req, http.StatusOK, `{"access_token":"CENTRAL-ACCESS-1","refresh_token":"CENTRAL-REFRESH-1","expires_in":45,"token_type":"bearer"}`), nil
		case "https://app.asana.com/-/token_info":
			if len(form) != 1 || form.Get("token") != "CENTRAL-ACCESS-1" && form.Get("token") != "CENTRAL-ACCESS-2" {
				return nil, errors.New("introspection request exposed more than its access token")
			}
			introspections.Add(1)
			var reply string
			switch responseMode.Load() {
			case 0:
				reply = `{"active":true,"token_type":"bearer","client_id":"` + clientID + `","scope":"tasks:read tasks:write"}`
			case 1:
				reply = `{"active":true,"token_type":"bearer","client_id":"other-client","scope":"tasks:read"}`
			case 2:
				reply = `{"active":true,"token_type":"bearer","client_id":` + clientID + `,"scope":"tasks:read"}`
			}
			return googleQualificationResponse(req, http.StatusOK, reply), nil
		case p.RevocationURL:
			if len(form) != 3 || form.Get("token") != "CENTRAL-REFRESH-1" ||
				form.Get("client_id") != clientID || form.Get("client_secret") != "synthetic-app-secret" {
				return nil, errors.New("revocation must send the exact refresh grant")
			}
			revocations.Add(1)
			return googleQualificationResponse(req, http.StatusOK, ""), nil
		default:
			return nil, errors.New("unexpected Asana destination")
		}
	})}
	var wrongGID atomic.Bool
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != "https://app.asana.com/api/1.0/tasks/"+taskGID+"?opt_fields=gid%2Cname" ||
			req.Header.Get("Authorization") != "Bearer CENTRAL-ACCESS-2" {
			return nil, errors.New("request exceeded the admitted Asana read")
		}
		reads.Add(1)
		gid := taskGID
		if wrongGID.Load() {
			gid = "987654321"
		}
		return googleQualificationResponse(req, http.StatusOK, `{"data":{"gid":"`+gid+`","name":"Synthetic task","notes":"NEVER_FORWARD"}}`), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-asana-api", asanaAPIQualificationCatalogID, taskGID
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, map[string]bool{rule.CatalogID: true}, f.config.Auth.Providers)...)
	if d, ok := registry.Lookup(rule.CatalogID); !ok || d.Item.Available {
		t.Fatal("ordinary enrollment admitted a private profile")
	}
	f.config.Executor, f.config.Qualifications = runtime, []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 {
		t.Fatalf("expected the signed task trial: %v", err)
	}
	request := CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient, QualificationID: rule.ID,
		ContractSHA256: catalog.Connectors[0].ContractSHA256, Operations: []string{operation},
		Config: json.RawMessage(`{"task_gid":"987654321"}`)}
	if _, err := f.client.Create(ctx, request); err == nil {
		t.Fatal("a different task obtained an admission")
	}
	request.Config = json.RawMessage(`{"task_gid":"` + taskGID + `"}`)
	authorize := func() (Connection, error) {
		created, err := f.client.Create(ctx, request)
		if err != nil || created.Status != "pending" {
			t.Fatalf("could not start the private trial: %v", err)
		}
		f.approveProvider(t, created, p, oauth.AsanaAPITasksScope)
		return f.client.Complete(ctx, created.ID, rule.Recipient)
	}
	for _, mode := range []int32{0, 1} {
		responseMode.Store(mode)
		if _, err := authorize(); err == nil {
			t.Fatal("introspection did not prevent a broader grant or a foreign client")
		}
	}
	responseMode.Store(2)
	conn, err := authorize()
	if err != nil || conn.Status != "connected" || introspections.Load() != 3 {
		t.Fatalf("could not complete the bounded Asana grant: %v", err)
	}
	in := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: conn.ContractSHA256, GrantRevision: conn.GrantRevision,
		InvocationID: "different-task", Operation: operation, Arguments: json.RawMessage(`{"task_gid":"987654321"}`)}
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || reads.Load() != 0 || refreshes.Load() != 0 {
		t.Fatal("an invocation changed the admitted task")
	}
	in.Arguments, in.InvocationID = json.RawMessage(`{}`), "wrong-gid"
	wrongGID.Store(true)
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || reads.Load() != 1 ||
		refreshes.Load() != 1 || introspections.Load() != 4 {
		t.Fatal("incorrect identity or missing inspection on the refreshed access token")
	}
	wrongGID.Store(false)
	in.InvocationID = "verified-task"
	result, err := f.client.Invoke(ctx, conn.ID, in)
	raw, _ := json.Marshal(result)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || reads.Load() != 2 ||
		!bytes.Contains(raw, []byte(`"gid":"3141592653589793","name":"Synthetic task"`)) || bytes.Contains(raw, []byte("NEVER_FORWARD")) {
		t.Fatalf("could not read the exact task metadata: %v", err)
	}
	revoke, err := f.client.DisconnectProvider(ctx, conn.ID, rule.Recipient)
	if err != nil || revoke.Connection.Status != "disconnected" || revoke.ProviderRevocation != RevocationConfirmed || revocations.Load() != 1 {
		t.Fatalf("could not revoke the entire Asana grant: %v", err)
	}
	in.InvocationID = "after-revocation"
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || reads.Load() != 2 {
		t.Fatal("disconnected binding contacted the provider")
	}
	f.assertPrivate(t)
}
