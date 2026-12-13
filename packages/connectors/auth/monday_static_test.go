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
