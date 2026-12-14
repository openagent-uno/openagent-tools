//go:build darwin || linux

package central

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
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
	const digitalOceanProject = "4de7ac8b-495b-4884-9a69-1050c6793cd6"
	const digitalOceanAccess = "doo_v1_CENTRAL-ACCESS-digitalocean"
	const digitalOceanAPI = "https://api.digitalocean.com/v2/projects/" + digitalOceanProject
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
	}, func(base, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.DigitalOceanProvider, AppID: "fixture-digitalocean", ClientID: "fixture-digitalocean-client", PKCE: true,
			AuthorizationURL: oauth.DigitalOceanAuthorize, TokenURL: oauth.DigitalOceanToken,
			RevocationURL: oauth.DigitalOceanRevoke, RedirectURI: base + "/v1/oauth/digitalocean/callback",
			Scopes: []string{oauth.DigitalOceanProjectScope}, TokenEndpointAuthMethod: oauth.PublicClientAuth,
			RevocationEndpointAuthMethod: oauth.DigitalOceanAccessTokenRevoke,
		}
	})
	todoist := f.config.Auth.Providers[oauth.TodoistProvider]
	postHog := f.config.Auth.Providers[oauth.PostHogAPIProvider]
	digitalOcean := f.config.Auth.Providers[oauth.DigitalOceanProvider]
	var todoistReads, postHogReads, postHogRefreshes, digitalOceanReads atomic.Int32
	var todoistRevocations, postHogRevocations, digitalOceanRevocations atomic.Int32
	revokeStarted, releaseRevoke := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-releaseRevoke:
		default:
			close(releaseRevoke)
		}
	}()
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
				return ok(req, `{"access_token":"CENTRAL-ACCESS-todoist","refresh_token":"CENTRAL-REFRESH-todoist","expires_in":3600,"scope":"data:read","token_type":"Bearer"}`)
			}
			if req.URL.String() == oauth.TodoistRevoke && token == "CENTRAL-ACCESS-todoist" && hint == "access_token" {
				if todoistRevocations.Add(1) != 1 {
					return nil, errors.New("Todoist bearer was revoked more than once")
				}
				close(revokeStarted)
				select {
				case <-releaseRevoke:
					return ok(req, "null")
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			}
		case oauth.PostHogAPIToken, oauth.PostHogAPIRevoke:
			if req.Header.Get("Authorization") != "" || req.Form.Get("client_id") != postHog.ClientID {
				break
			}
			if req.URL.String() == oauth.PostHogAPIRevoke && ((token == "CENTRAL-ACCESS-posthog-rotated" && hint == "access_token") ||
				(token == "CENTRAL-REFRESH-posthog-renew" && hint == "refresh_token")) {
				postHogRevocations.Add(1)
				return ok(req, "")
			}
			if req.URL.String() == oauth.PostHogAPIToken && code && req.Form.Get("redirect_uri") == postHog.RedirectURI {
				return ok(req, `{"access_token":"CENTRAL-ACCESS-posthog","refresh_token":"CENTRAL-REFRESH-posthog","expires_in":45,"scope":"project:read","token_type":"Bearer"}`)
			}
			if req.URL.String() == oauth.PostHogAPIToken && req.Form.Get("grant_type") == "refresh_token" && req.Form.Get("refresh_token") == "CENTRAL-REFRESH-posthog" {
				postHogRefreshes.Add(1)
				return ok(req, `{"access_token":"CENTRAL-ACCESS-posthog-rotated","refresh_token":"CENTRAL-REFRESH-posthog-renew","expires_in":3600,"scope":"project:read","token_type":"Bearer"}`)
			}
		case oauth.DigitalOceanToken:
			if req.Header.Get("Authorization") == "" && req.Form.Get("client_id") == digitalOcean.ClientID &&
				code && req.Form.Get("redirect_uri") == digitalOcean.RedirectURI {
				return ok(req, `{"access_token":"`+digitalOceanAccess+`","refresh_token":"dor_v1_CENTRAL-REFRESH-digitalocean","expires_in":3600,"scope":"project:read","token_type":"Bearer"}`)
			}
		case oauth.DigitalOceanRevoke:
			if len(req.PostForm) == 1 && token == digitalOceanAccess && req.Header.Get("Authorization") == "Bearer "+token {
				digitalOceanRevocations.Add(1)
				return ok(req, "{}")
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
			if req.Header.Get("Authorization") == "Bearer CENTRAL-ACCESS-todoist" {
				todoistReads.Add(1)
				return ok(req, `{"id":"`+todoistProject+`","name":"Fixture Todoist","workspace_id":"NEVER_FORWARD"}`)
			}
		case oauth.PostHogAPIIssuer + "/api/organizations/" + postHogOrg + "/projects/123/":
			if req.Header.Get("Authorization") == "Bearer CENTRAL-ACCESS-posthog-rotated" {
				postHogReads.Add(1)
				return ok(req, `{"id":123,"organization":"`+postHogOrg+`","name":"Fixture PostHog","api_token":"NEVER_FORWARD"}`)
			}
		case digitalOceanAPI:
			if req.Header.Get("Authorization") == "Bearer "+digitalOceanAccess {
				digitalOceanReads.Add(1)
				return ok(req, `{"project":{"id":"`+digitalOceanProject+`","name":"Fixture DigitalOcean","description":"NEVER_FORWARD"}}`)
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
		{digitalOcean.ID, digitalOceanProject, "project_id", providers.DigitalOceanProjectOperation, "Fixture DigitalOcean", digitalOcean},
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
		{"4ba03790b30552553148916479ace1703acf9cd0021998a8144d7420ff54f9be", "28c7c47a23d0cb7b8371d0d70083267fbcd5fa4f8c41ff4fb2077b0dcb6ce973"},
	}
	f.key = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x35}, ed25519.SeedSize))
	f.client.TrustKeys["fixture-key"] = f.key.Public().(ed25519.PublicKey)
	fixedTime := time.Unix(1_700_000_000, 0).UTC()
	for i, enabled := range []bool{false, true} {
		qualified := map[string]bool{todoist.ID: enabled, postHog.ID: enabled, digitalOcean.ID: enabled}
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
		record := state.Connections[trial.connection.ID]
		if index != 1 && record.Token.RefreshToken != "" {
			t.Fatalf("%s kept a refresh token after access-only admission", trials[index].id)
		}
		binding := connectors.Binding{
			CatalogID: trials[index].id, Connection: record.Binding,
			Principal: domain.Principal{WorkspaceID: trial.request.Recipient.WorkspaceID,
				BoundConnectionID: connections[(index+1)%len(connections)].connection.ID, ToolScope: []string{trial.request.Operation}},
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
	type readOutcome struct {
		index  int
		result InvocationResult
		err    error
	}
	read := func(callContext context.Context, index int, callID string) readOutcome {
		trial := connections[index]
		trial.request.InvocationID = callID
		result, err := f.client.Invoke(callContext, trial.connection.ID, trial.request)
		return readOutcome{index, result, err}
	}
	checkRead := func(outcome readOutcome, wantResult bool) {
		t.Helper()
		succeeded := outcome.err == nil && outcome.result.Status == "succeeded" && outcome.result.ResultAvailable
		if succeeded != wantResult {
			t.Fatalf("unexpected %s status=%s: %v", trials[outcome.index].id, outcome.result.Status, outcome.err)
		}
		if succeeded {
			raw, _ := json.Marshal(outcome.result.Result.Data)
			if !bytes.Contains(raw, []byte(trials[outcome.index].name)) || bytes.Contains(raw, []byte("NEVER_FORWARD")) {
				t.Fatal("provider identity or private fields escaped the admitted projection")
			}
		}
	}
	closeTrial := func(callContext context.Context, index int) error {
		trial := connections[index]
		result, err := f.client.DisconnectProvider(callContext, trial.connection.ID, trial.request.Recipient)
		if err != nil {
			return err
		}
		if result.Connection.Status != "disconnected" || result.ProviderRevocation != RevocationConfirmed {
			return errors.New("binding was not disconnected with confirmed provider revocation")
		}
		return nil
	}
	checkRead(read(ctx, 0, "todoist-initial"), true)
	checkRead(read(ctx, 1, "posthog-initial"), true)
	checkRead(read(ctx, 2, "digitalocean-initial"), true)

	// Central serializes requests at the broker gate. Send both other reads
	// while the Todoist provider revoke is still inside that gate.
	window, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	revokeDone := make(chan error, 1)
	go func() { revokeDone <- closeTrial(window, 0) }()
	select {
	case <-revokeStarted:
	case err := <-revokeDone:
		t.Fatalf("Todoist revoke ended before reaching its provider: %v", err)
	case <-window.Done():
		t.Fatal("Todoist revoke never reached its provider")
	}
	written := make(chan error, 2)
	laterReads := make(chan readOutcome, 2)
	for _, index := range []int{1, 2} {
		traced := httptrace.WithClientTrace(window, &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) { written <- info.Err },
		})
		go func() { laterReads <- read(traced, index, "while-todoist-revokes") }()
	}
	for range 2 {
		select {
		case err := <-written:
			if err != nil {
				t.Fatalf("write of queued invocation failed: %v", err)
			}
		case <-window.Done():
			t.Fatal("another provider's request did not queue during Todoist revoke")
		}
	}
	if postHogReads.Load() != 1 || digitalOceanReads.Load() != 1 {
		t.Fatal("a queued request left the broker before the revocation gate opened")
	}
	close(releaseRevoke)
	select {
	case err := <-revokeDone:
		if err != nil {
			t.Fatalf("Todoist revocation failed: %v", err)
		}
	case <-window.Done():
		t.Fatal("Todoist revocation never finished")
	}
	for range 2 {
		select {
		case result := <-laterReads:
			checkRead(result, true)
		case <-window.Done():
			t.Fatal("another provider's read did not survive Todoist revocation")
		}
	}
	checkRead(read(ctx, 0, "todoist-closed"), false)
	if err := closeTrial(ctx, 2); err != nil {
		t.Fatalf("DigitalOcean revocation failed: %v", err)
	}
	checkRead(read(ctx, 2, "digitalocean-closed"), false)
	checkRead(read(ctx, 1, "posthog-after-digitalocean-revocation"), true)
	if err := closeTrial(ctx, 1); err != nil {
		t.Fatalf("PostHog revocation failed: %v", err)
	}
	checkRead(read(ctx, 1, "posthog-closed"), false)
	if todoistReads.Load() != 1 || postHogReads.Load() != 3 || postHogRefreshes.Load() != 1 ||
		digitalOceanReads.Load() != 2 || todoistRevocations.Load() != 1 ||
		postHogRevocations.Load() != 2 || digitalOceanRevocations.Load() != 1 {
		t.Fatal("disconnect crossed a binding or issued unexpected provider requests")
	}
	f.assertPrivate(t)
}
