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
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

func TestTodoistQualificationBindsOneProjectAndRevokesItsAccessToken(t *testing.T) {
	const (
		projectID = "6XGgm6PHrGgMpCFX"
		clientID  = "tdd_fixture"
	)
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.TodoistProvider, AppID: "fixture-todoist-rest", ClientID: clientID,
			SecretFile: filepath.Join(root, "app-secret"), PKCE: true,
			AuthorizationURL: oauth.TodoistAuthorize, TokenURL: oauth.TodoistToken,
			RevocationURL: oauth.TodoistRevoke, RedirectURI: base + "/v1/oauth/todoist/callback",
			Scopes: []string{oauth.TodoistReadScope}, TokenEndpointAuthMethod: "client_secret_basic",
			RevocationEndpointAuthMethod: "client_secret_basic",
		}
	})
	ctx := t.Context()
	p := f.config.Auth.Providers[oauth.TodoistProvider]
	var exchanges, reads, revocations atomic.Int32
	var mode atomic.Int32
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		user, pass, basic := req.BasicAuth()
		if !basic || user != clientID || pass != "synthetic-app-secret" || req.Method != http.MethodPost ||
			req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || req.ParseForm() != nil ||
			req.Form.Has("client_id") || req.Form.Has("client_secret") || req.URL.RawQuery != "" {
			return nil, errors.New("unexpected Todoist OAuth request")
		}
		switch req.URL.String() {
		case oauth.TodoistToken:
			if len(req.PostForm) != 4 || req.Form.Get("grant_type") != "authorization_code" ||
				req.Form.Get("code") != "fixture-code" || req.Form.Get("redirect_uri") != p.RedirectURI ||
				len(req.Form.Get("code_verifier")) != 43 {
				return nil, errors.New("unexpected Todoist code exchange")
			}
			exchanges.Add(1)
			switch mode.Load() {
			case 0:
				return googleQualificationResponse(req, http.StatusOK, `{"access_token":"CENTRAL-ACCESS-1","token_type":"Bearer","expires_in":3600}`), nil
			case 1:
				return googleQualificationResponse(req, http.StatusOK, `{"access_token":"CENTRAL-ACCESS-1","token_type":"Bearer","expires_in":3600,"scope":"data:read_write"}`), nil
			default:
				return googleQualificationResponse(req, http.StatusOK, `{"access_token":"CENTRAL-ACCESS-1","token_type":"Bearer","expires_in":3600,"scope":"data:read","refresh_token":"CENTRAL-REFRESH-1"}`), nil
			}
		case oauth.TodoistRevoke:
			if len(req.PostForm) != 2 || req.Form.Get("token_type_hint") != "access_token" ||
				req.Form.Get("token") != "CENTRAL-ACCESS-1" {
				return nil, errors.New("unexpected Todoist revoke")
			}
			revocations.Add(1)
			return googleQualificationResponse(req, http.StatusOK, "null"), nil
		}
		return nil, errors.New("unexpected OAuth destination")
	})}
	var wrongProject atomic.Bool
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != "https://api.todoist.com/api/v1/projects/"+projectID ||
			req.Header.Get("Authorization") != "Bearer CENTRAL-ACCESS-1" {
			return nil, errors.New("request exceeded the admitted Todoist project")
		}
		reads.Add(1)
		id := projectID
		if wrongProject.Load() {
			id = "other"
		}
		return googleQualificationResponse(req, http.StatusOK, `{"id":"`+id+`","name":"Synthetic project","workspace_id":"NEVER_FORWARD","url":"https://example.invalid/NEVER_FORWARD"}`), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-todoist-rest", oauth.TodoistProvider, projectID
	manual := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, map[string]bool{rule.CatalogID: true}, f.config.Auth.Providers)...)
	original := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, map[string]bool{rule.CatalogID: true}, nil)...)
	m, _ := manual.Lookup(rule.CatalogID)
	o, _ := original.Lookup(rule.CatalogID)
	if m.Item.Auth != "token" || !m.Item.Available || len(m.Operations) != 2 || m.ContractSHA256 != o.ContractSHA256 {
		t.Fatal("an explicitly qualified legacy token contract changed")
	}
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, nil, f.config.Auth.Providers)...)
	descriptor, _ := registry.Lookup(rule.CatalogID)
	if descriptor.Item.Auth != "oauth" || descriptor.Item.Available || len(descriptor.Operations) != 1 {
		t.Fatal("private Todoist setup changed the ordinary availability")
	}
	f.config.Executor, f.config.Qualifications = runtime, []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 {
		t.Fatalf("signed Todoist qualification unavailable: %v", err)
	}
	input := CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient, QualificationID: rule.ID,
		ContractSHA256: catalog.Connectors[0].ContractSHA256, Operations: []string{providers.TodoistProjectOperation},
		Config: json.RawMessage(`{"project_id":"other"}`)}
	if _, err := f.client.Create(ctx, input); err == nil {
		t.Fatal("a different project obtained an OAuth redirect")
	}
	input.Config = json.RawMessage(`{"project_id":"` + projectID + `"}`)
	ordinary := input
	ordinary.QualificationID = ""
	if _, err := f.client.Create(ctx, ordinary); err == nil {
		t.Fatal("ordinary enrollment obtained the private project profile")
	}
	authorize := func() (Connection, error) {
		created, err := f.client.Create(ctx, input)
		if err != nil || created.Status != "pending" {
			t.Fatalf("private Todoist OAuth unavailable: %v", err)
		}
		f.approveProvider(t, created, p, oauth.TodoistReadScope)
		return f.client.Complete(ctx, created.ID, rule.Recipient)
	}
	for _, bad := range []int32{0, 1} {
		mode.Store(bad)
		if _, err := authorize(); err == nil {
			t.Fatal("missing or wider grant reached completion")
		}
	}
	mode.Store(2)
	conn, err := authorize()
	if err != nil || conn.Status != "connected" || exchanges.Load() != 3 {
		t.Fatalf("exact Todoist consent failed: %v", err)
	}
	state, err := f.vault.View()
	if err != nil || state.Connections[conn.ID].Token.RefreshToken != "" {
		t.Fatal("bounded project grant retained a refresh token")
	}
	if _, err := f.client.Refresh(ctx, conn.ID, rule.Recipient); err == nil || exchanges.Load() != 3 {
		t.Fatal("the private pilot attempted refresh")
	}
	request := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: conn.ContractSHA256, GrantRevision: conn.GrantRevision,
		InvocationID: "wrong-project", Operation: providers.TodoistProjectOperation, Arguments: json.RawMessage(`{"project_id":"other"}`)}
	if result, err := f.client.Invoke(ctx, conn.ID, request); err == nil && result.ResultAvailable || reads.Load() != 0 {
		t.Fatal("an invocation changed the admitted project")
	}
	request.Arguments, request.InvocationID = json.RawMessage(`{}`), "wrong-provider-project"
	wrongProject.Store(true)
	if result, err := f.client.Invoke(ctx, conn.ID, request); err == nil && result.ResultAvailable || reads.Load() != 1 {
		t.Fatal("a different provider project reached the host")
	}
	wrongProject.Store(false)
	request.InvocationID = "correct-project"
	result, err := f.client.Invoke(ctx, conn.ID, request)
	raw, _ := json.Marshal(result)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || reads.Load() != 2 ||
		!bytes.Contains(raw, []byte(`"name":"Synthetic project"`)) || bytes.Contains(raw, []byte("NEVER_FORWARD")) || bytes.Contains(raw, []byte(projectID)) {
		t.Fatalf("Todoist did not produce the minimal project name: %v", err)
	}
	request.InvocationID = "foreign-recipient"
	request.Recipient.SubjectID = "other-subject"
	if result, err := f.client.Invoke(ctx, conn.ID, request); err == nil && result.ResultAvailable || reads.Load() != 2 {
		t.Fatal("a foreign recipient used the project binding")
	}
	disconnected, err := f.client.DisconnectProvider(ctx, conn.ID, rule.Recipient)
	if err != nil || disconnected.Connection.Status != "disconnected" || disconnected.ProviderRevocation != RevocationConfirmed || revocations.Load() != 1 {
		t.Fatalf("exact held access-token revocation failed: %v", err)
	}
	request.Recipient, request.InvocationID = rule.Recipient, "after-disconnect"
	if result, err := f.client.Invoke(ctx, conn.ID, request); err == nil && result.ResultAvailable || reads.Load() != 2 {
		t.Fatal("disconnected binding reached Todoist")
	}
	f.assertPrivate(t)
}
