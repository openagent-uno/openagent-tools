//go:build darwin || linux

package central

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

func TestPrivateOAuthCohortPreservesBothPublicCatalogs(t *testing.T) {
	const todoistProject = "6XGgm6PHrGgMpCFX"
	const postHogOrg = "12345678-1234-1234-1234-123456789abc"
	const postHogProject = postHogOrg + "/123"
	ctx := t.Context()
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.TodoistProvider, AppID: "fixture-todoist", ClientID: "tdd_fixture",
			SecretFile: filepath.Join(root, "app-secret"), PKCE: true,
			AuthorizationURL: oauth.TodoistAuthorize, TokenURL: oauth.TodoistToken,
			RevocationURL: oauth.TodoistRevoke, RedirectURI: base + "/v1/oauth/todoist/callback",
			Scopes: []string{oauth.TodoistReadScope}, TokenEndpointAuthMethod: "client_secret_basic",
			RevocationEndpointAuthMethod: "client_secret_basic",
		}
	}, func(base, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.PostHogAPIProvider, AppID: "fixture-posthog", ClientID: "fixture-posthog-client", PKCE: true,
			AuthorizationURL: oauth.PostHogAPIAuthorize, TokenURL: oauth.PostHogAPIToken,
			RevocationURL: oauth.PostHogAPIRevoke, RedirectURI: base + "/v1/oauth/posthog/callback",
			Scopes: []string{oauth.PostHogAPIProjectScope}, TokenEndpointAuthMethod: oauth.PublicClientAuth,
			RevocationEndpointAuthMethod: oauth.PublicClientAuth,
		}
	})
	todoist := f.config.Auth.Providers[oauth.TodoistProvider]
	postHog := f.config.Auth.Providers[oauth.PostHogAPIProvider]
	var todoistReads, postHogReads, postHogRefreshes, todoistRevocations, postHogRevocations atomic.Int32
	ok := func(req *http.Request, data string) (*http.Response, error) {
		return googleQualificationResponse(req, http.StatusOK, data), nil
	}
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
			req.URL.RawQuery != "" || req.ParseForm() != nil || req.PostForm.Has("client_secret") {
			return nil, errors.New("unexpected qualification OAuth request")
		}
		token, hint := req.Form.Get("token"), req.Form.Get("token_type_hint")
		code := req.Form.Get("grant_type") == "authorization_code" && req.Form.Get("code") == "fixture-code" &&
			len(req.Form.Get("code_verifier")) == 43
		switch req.URL.String() {
		case oauth.TodoistToken, oauth.TodoistRevoke:
			client, secret, authenticated := req.BasicAuth()
			if !authenticated || client != todoist.ClientID || secret != "synthetic-app-secret" || req.Form.Has("client_id") {
				break
			}
			if req.URL.String() == oauth.TodoistToken && code && req.Form.Get("redirect_uri") == todoist.RedirectURI {
				return ok(req, `{"access_token":"fixture-todoist-access","refresh_token":"fixture-todoist-refresh","expires_in":3600,"scope":"data:read","token_type":"Bearer"}`)
			}
			if req.URL.String() == oauth.TodoistRevoke && token == "fixture-todoist-access" && hint == "access_token" {
				todoistRevocations.Add(1)
				return ok(req, "null")
			}
		case oauth.PostHogAPIToken, oauth.PostHogAPIRevoke:
			if req.Header.Get("Authorization") != "" || req.Form.Get("client_id") != postHog.ClientID {
				break
			}
			if req.URL.String() == oauth.PostHogAPIRevoke && ((token == "fixture-posthog-rotated" && hint == "access_token") ||
				(token == "fixture-posthog-renew" && hint == "refresh_token")) {
				postHogRevocations.Add(1)
				return ok(req, "")
			}
			if req.URL.String() == oauth.PostHogAPIToken && code && req.Form.Get("redirect_uri") == postHog.RedirectURI {
				return ok(req, `{"access_token":"fixture-posthog-access","refresh_token":"fixture-posthog-refresh","expires_in":45,"scope":"project:read","token_type":"Bearer"}`)
			}
			if req.URL.String() == oauth.PostHogAPIToken && req.Form.Get("grant_type") == "refresh_token" && req.Form.Get("refresh_token") == "fixture-posthog-refresh" {
				postHogRefreshes.Add(1)
				return ok(req, `{"access_token":"fixture-posthog-rotated","refresh_token":"fixture-posthog-renew","expires_in":3600,"scope":"project:read","token_type":"Bearer"}`)
			}
		}
		return nil, errors.New("unexpected qualification credential, endpoint or grant")
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			return nil, errors.New("unexpected method")
		}
		switch req.URL.String() {
		case "https://api.todoist.com/api/v1/projects/" + todoistProject:
			if req.Header.Get("Authorization") == "Bearer fixture-todoist-access" {
				todoistReads.Add(1)
				return ok(req, `{"id":"`+todoistProject+`","name":"Fixture Todoist","workspace_id":"NEVER_FORWARD"}`)
			}
		case oauth.PostHogAPIIssuer + "/api/organizations/" + postHogOrg + "/projects/123/":
			if req.Header.Get("Authorization") == "Bearer fixture-posthog-rotated" {
				postHogReads.Add(1)
				return ok(req, `{"id":123,"organization":"`+postHogOrg+`","name":"Fixture PostHog","api_token":"NEVER_FORWARD"}`)
			}
		}
		return nil, errors.New("foreign project or credential reached provider egress")
	})})
	if err != nil {
		t.Fatal(err)
	}
	trials := []struct {
		id, resource, key, operation, name string
		app                                oauth.Provider
	}{
		{todoist.ID, todoistProject, "project_id", providers.TodoistProjectOperation, "Fixture Todoist", todoist},
		{postHog.ID, postHogProject, "project_ref", providers.PostHogProjectGet, "Fixture PostHog", postHog},
	}
	f.config.Executor = runtime
	for _, entry := range trials {
		rule := f.rule
		rule.ID, rule.CatalogID, rule.ResourceID = "fixture-"+entry.id, entry.id, entry.resource
		f.config.Qualifications = append(f.config.Qualifications, rule)
	}
	// Whole signed envelopes produced by running exact upstream main
	// edd65d2001b57c4d5716db7a61c7fac857256d8b with this fixed signer and clock.
	baseline := [2][2]string{
		{"7e9eb79d4739c22b249ef4c6279e0fbdc6474345a0df7554d79d58fb1d02c92c", "7e9eb79d4739c22b249ef4c6279e0fbdc6474345a0df7554d79d58fb1d02c92c"},
		{"beec7c2c1cd66fae50cb5ee5416188008379c6cbdf526e54e645291d09f527e2", "d394fecdcf565fa10fa263eb4c72c68c0b9665c2a3e7d6474824652a032825d7"},
	}
	f.key = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x35}, ed25519.SeedSize))
	f.client.TrustKeys["fixture-key"] = f.key.Public().(ed25519.PublicKey)
	fixedTime := time.Unix(1_700_000_000, 0).UTC()
	for i, enabled := range []bool{false, true} {
		qualified := map[string]bool{todoist.ID: enabled, postHog.ID: enabled}
		registry := fixtureRegistry(t, f.key, 29, BuildDescriptors(runtime, qualified, f.config.Auth.Providers)...)
		f.replace(t, &f.rule, registry)
		for j, profile := range []string{"", HostedAPITokenProfile} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.http.URL+"/v1/registry/catalog", nil)
			if err != nil {
				t.Fatal(err)
			}
			if profile != "" {
				req.Header.Set(SetupProfileHeader, profile)
			}
			response, err := f.client.HTTP.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			var signed SignedCatalog
			if readErr != nil || response.StatusCode != http.StatusOK || json.Unmarshal(body, &signed) != nil {
				t.Fatal("signed public feed unavailable")
			}
			catalog, err := f.client.verifyCatalog(signed)
			fromRegistry, _ := json.Marshal(registry.SnapshotForSetup(catalog.IssuedAt, profile))
			if err != nil || catalog.Qualification != nil || !bytes.Equal(body, fromRegistry) {
				t.Fatalf("HTTP public feed changed profile %q", profile)
			}
			fixed, err := json.Marshal(registry.SnapshotForSetup(fixedTime, profile))
			sum := sha256.Sum256(fixed)
			if err != nil || hex.EncodeToString(sum[:]) != baseline[i][j] {
				t.Fatalf("public profile %q manual=%t differs from upstream main's signed bytes: %x", profile, enabled, sum)
			}
		}
	}
	type connectedTrial struct {
		connection Connection
		request    InvokeRequest
	}
	connections := make([]connectedTrial, 0, len(trials))
	for index, entry := range trials {
		rule := f.config.Qualifications[index]
		catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, entry.id)
		if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule ||
			len(catalog.Connectors) != 1 || catalog.Connectors[0].Item.ID != entry.id || catalog.Connectors[0].Item.Auth != "oauth" {
			t.Fatalf("private catalog for %s denied: %v", entry.id, err)
		}
		config, _ := json.Marshal(map[string]string{entry.key: entry.resource})
		pending, err := f.client.Create(ctx, CreateRequest{CatalogID: entry.id, QualificationID: rule.ID,
			Recipient: rule.Recipient, ContractSHA256: catalog.Connectors[0].ContractSHA256, Operations: []string{entry.operation}, Config: config})
		if err != nil || pending.Status != "pending" {
			t.Fatalf("connection for %s did not start: %v", entry.id, err)
		}
		f.approveProvider(t, pending, entry.app, entry.app.Scopes[0])
		conn, err := f.client.Complete(ctx, pending.ID, rule.Recipient)
		if err != nil || conn.Status != "connected" {
			t.Fatalf("OAuth to %s did not complete: %v", entry.id, err)
		}
		connections = append(connections, connectedTrial{conn, InvokeRequest{Recipient: rule.Recipient, ContractSHA256: conn.ContractSHA256,
			GrantRevision: conn.GrantRevision, Operation: entry.operation, Arguments: json.RawMessage(`{}`), InvocationID: "initial-read"}})
	}
	state, err := f.vault.View()
	if err != nil {
		t.Fatal(err)
	}
	for index, trial := range connections {
		binding := connectors.Binding{
			CatalogID: trials[index].id, Connection: state.Connections[trial.connection.ID].Binding,
			Principal: domain.Principal{WorkspaceID: trial.request.Recipient.WorkspaceID,
				BoundConnectionID: connections[1-index].connection.ID, ToolScope: []string{trial.request.Operation}},
		}
		if _, err := runtime.Tools(binding); err == nil {
			t.Fatal("a bound connection accepted another handle's policy grant")
		}
		binding.Principal.BoundConnectionID = trial.connection.ID
		binding.Principal.ToolScope = []string{"files." + trials[index].id + ".projects.list"}
		if tools, err := runtime.Tools(binding); err != nil || len(tools) != 0 {
			t.Fatal("the bound profile admitted its manual operation instead of the granted read")
		}
	}
	invoke := func(index int, callID string, wantResult bool) {
		t.Helper()
		trial := connections[index]
		trial.request.InvocationID = callID
		result, err := f.client.Invoke(ctx, trial.connection.ID, trial.request)
		succeeded := err == nil && result.Status == "succeeded" && result.ResultAvailable
		if succeeded != wantResult {
			t.Fatalf("unexpected %s status=%s for %s: %v", trials[index].id, result.Status, callID, err)
		}
		if succeeded {
			raw, _ := json.Marshal(result.Result.Data)
			if !bytes.Contains(raw, []byte(trials[index].name)) || bytes.Contains(raw, []byte("NEVER_FORWARD")) {
				t.Fatal("provider identity or private fields escaped the admitted projection")
			}
		}
	}
	closeTrial := func(index int) {
		t.Helper()
		trial := connections[index]
		result, err := f.client.DisconnectProvider(ctx, trial.connection.ID, trial.request.Recipient)
		if err != nil || result.Connection.Status != "disconnected" || result.ProviderRevocation != RevocationConfirmed {
			t.Fatalf("revocation failed for %s: %v", trials[index].id, err)
		}
	}
	invoke(0, "todoist-initial", true)
	invoke(1, "posthog-initial", true)
	closeTrial(0)
	invoke(0, "todoist-closed", false)
	invoke(1, "posthog-remains-connected", true)
	closeTrial(1)
	invoke(1, "posthog-closed", false)
	if todoistReads.Load() != 1 || postHogReads.Load() != 2 || postHogRefreshes.Load() != 1 ||
		todoistRevocations.Load() != 1 || postHogRevocations.Load() != 2 {
		t.Fatal("disconnect crossed a binding or issued unexpected provider requests")
	}
	f.assertPrivate(t)
}
