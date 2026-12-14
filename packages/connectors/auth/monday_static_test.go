package auth

import (
	"errors"
	"net/url"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestMondayStaticAppStillRequiresPrivateAdmission(t *testing.T) {
	f, _, installation := newCentralFixture(t)
	config := f.server.Providers["gmail"]
	config.ID, config.AppID = oauth.MondayMCPProvider, "monday-fixture"
	config.AuthorizationURL = "https://auth.monday.com/oauth2/authorize"
	config.TokenURL = "https://auth.monday.com/oauth_ms/oauth/token"
	config.RedirectURI = f.http.URL + "/v1/oauth/monday_mcp/callback"
	config.Scopes = []string{oauth.MondayMCPReadScope}
	config.TokenEndpointAuthMethod = "client_secret_post"
	config.MCPAppMode = oauth.MondayStaticAppMode
	f.server.Providers[config.ID] = config

	start := Start{Provider: config.ID}
	if _, err := f.server.BeginCentral(installation, start, centralRecipient); !errors.Is(err, ErrDenied) {
		t.Fatal("ordinary central enrollment accepted a static app without an admission")
	}
	if _, err := f.server.beginTransaction(installation, start, "legacy", ""); !errors.Is(err, ErrDenied) {
		t.Fatal("legacy enrollment accepted a static app without an admission")
	}
	if tx, err := f.server.BeginCentralWithAdmission(installation, start, centralRecipient, func() bool { return true }); err != nil || tx.Status != "pending" {
		t.Fatalf("static app did not accept an explicit private admission: %v", err)
	}
	if f.calls.Load() != 0 {
		t.Fatal("starting an OAuth transaction contacted the provider")
	}
}

func TestMondayStaticAppChecksCallbackIssuerAndStateShape(t *testing.T) {
	valid := url.Values{"state": {"synthetic-state"}, "iss": {oauth.MondayStaticIssuer}, "status": {"success"}, "code": {"synthetic-code"}}
	if !validMondayStaticCallback(valid.Encode()) {
		t.Fatal("documented successful callback was rejected")
	}
	for _, change := range []func(url.Values){
		func(q url.Values) { q.Del("iss") },
		func(q url.Values) { q.Set("iss", "https://auth.monday.com/mcp") },
		func(q url.Values) { q.Add("iss", oauth.MondayStaticIssuer) },
		func(q url.Values) { q.Add("state", "duplicate") },
		func(q url.Values) { q.Set("status", "other") },
		func(q url.Values) { q.Set("error", "access_denied") },
	} {
		query, _ := url.ParseQuery(valid.Encode())
		change(query)
		if validMondayStaticCallback(query.Encode()) {
			t.Fatal("unexpected static callback was accepted")
		}
	}
	declined := url.Values{"state": {"synthetic-state"}, "iss": {oauth.MondayStaticIssuer}, "error": {"access_denied"}}
	if !validMondayStaticCallback(declined.Encode()) {
		t.Fatal("documented denial callback no longer cancels the transaction")
	}
}

func TestMondayCIMDBindingCannotReuseOrReplaceAConfidentialClientGrant(t *testing.T) {
	f, _, installation := newCentralFixture(t)
	provider := oauth.Provider{ID: oauth.MondayMCPProvider, AppID: "fixture-app", ClientID: "opaque-client",
		Scopes: []string{oauth.MondayMCPReadScope}, TokenEndpointAuthMethod: "client_secret_post"}
	f.server.Providers[provider.ID] = provider
	legacy := oauth.Token{AppID: provider.AppID, AccessToken: "legacy-access", RefreshToken: "legacy-refresh", Scopes: provider.Scopes}
	if err := f.server.bindToken(installation.ID, provider.ID, legacy); err != nil {
		t.Fatal(err)
	}
	admit := func(token oauth.Token, allowed bool) {
		t.Helper()
		err := f.server.WithCentralToken(installation, oauth.MondayMCPProvider, token, func() error { return nil })
		if (err == nil) != allowed {
			t.Fatalf("unexpected Central grant admission: %v", err)
		}
	}
	admit(legacy, true)

	metadata := provider
	metadata.ClientID = "https://broker.example/oauth/monday.json"
	metadata.MCPAppMode = oauth.MondayCIMDAppMode
	metadata.TokenEndpointAuthMethod = oauth.PublicClientAuth
	f.server.Providers[provider.ID] = metadata
	admit(legacy, false)
	if _, err := f.server.RefreshCentral(t.Context(), installation, provider.ID, legacy); err != ErrDenied {
		t.Fatalf("legacy refresh under a new mode must fail before provider IO: %v", err)
	}

	current := oauth.Token{AppID: provider.AppID, AccessToken: "metadata-access", RefreshToken: "metadata-refresh", Scopes: provider.Scopes}
	if err := f.server.Store.update(func(state *State) error {
		binding := TokenBinding{Installation: installation.ID, Provider: provider.ID, AppID: current.AppID,
			Scopes: current.Scopes, GrantID: "metadata-grant", MetadataClientID: metadata.ClientID}
		return f.server.bindTokenInState(state, binding, current, true)
	}); err != nil {
		t.Fatal(err)
	}
	admit(current, true)

	changed := metadata
	changed.ClientID = "https://broker.example/oauth/monday-v2.json"
	f.server.Providers[provider.ID] = changed
	admit(current, false)

	f.server.Providers[provider.ID] = provider
	admit(current, false)
	admit(legacy, true)
}
