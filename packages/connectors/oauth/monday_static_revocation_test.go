package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func mondayStaticRevokeFixture(t *testing.T) (Provider, Token) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte("synthetic-client-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	app := Provider{ID: MondayMCPProvider, AppID: "synthetic-static-app", ClientID: "synthetic-client", SecretFile: path,
		AuthorizationURL: MondayStaticIssuer + "/oauth2/authorize", TokenURL: MondayStaticIssuer + "/oauth_ms/oauth/token",
		RevocationURL: MondayStaticRevocationURL, RedirectURI: "https://broker.example/v1/oauth/monday_mcp/callback",
		MCPAppMode: MondayStaticAppMode, TokenEndpointAuthMethod: clientSecretPost, PKCE: true, Scopes: []string{MondayMCPReadScope}}
	return app, Token{AppID: app.AppID, AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh", Scopes: app.Scopes}
}

func TestMondayStaticRevokesWholeGrantOnlyWithDocumentedJSON(t *testing.T) {
	app, grant := mondayStaticRevokeFixture(t)
	if !SupportsMondayStaticGrantRevocation(app) || (Engine{}).ValidateConfiguration(app) != nil {
		t.Fatal("explicit reviewed revocation pin rejected")
	}
	calls := 0
	engine := Engine{Client: &http.Client{Transport: publicClientTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != MondayStaticRevocationURL || r.Method != http.MethodPost ||
			r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "" {
			t.Fatal("unexpected static revocation route or authentication")
		}
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, map[string]string{
			"token": grant.RefreshToken, "token_type_hint": "refresh_token",
			"client_id": app.ClientID, "client_secret": "synthetic-client-secret",
		}) {
			t.Fatal("whole-grant revocation did not use only the bound refresh token")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"success":true}`))}, nil
	})}}
	if err := engine.RevokeMondayStaticGrant(t.Context(), app, grant); err != nil || calls != 1 {
		t.Fatalf("expected one acknowledged request: %v", err)
	}
	if err := engine.Revoke(t.Context(), app, grant.RefreshToken, ""); !errors.Is(err, ErrAuthentication) || calls != 1 {
		t.Fatal("untyped legacy revoke was available to a static app")
	}
}

func TestMondayStaticRevocationFailsClosedBeforeProviderIO(t *testing.T) {
	app, grant := mondayStaticRevokeFixture(t)
	engine := Engine{Client: &http.Client{Transport: publicClientTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatal("invalid revocation reached provider")
		return nil, ErrAuthentication
	})}}
	for _, mutate := range []func(*Provider){
		func(p *Provider) { p.MCPAppMode, p.Resource = "", MondayMCPResource },
		func(p *Provider) { p.RevocationURL = "" },
		func(p *Provider) { p.RevocationURL += "?extra=1" },
		func(p *Provider) { p.RevocationURL = MondayStaticIssuer + "/oauth2/revoke" },
		func(p *Provider) { p.TokenEndpointAuthMethod = clientSecretBasic },
		func(p *Provider) { p.ID = "github" },
	} {
		provider := app
		mutate(&provider)
		if SupportsMondayStaticGrantRevocation(provider) ||
			!errors.Is(engine.RevokeMondayStaticGrant(t.Context(), provider, grant), ErrAuthentication) {
			t.Fatal("unreviewed config admitted static revocation")
		}
	}
	for _, mutate := range []func(*Token){
		func(token *Token) { token.RefreshToken = "" },
		func(token *Token) { token.RefreshToken = token.AccessToken },
		func(token *Token) { token.RefreshToken += "\n" },
		func(token *Token) { token.AppID = "other-app" },
		func(token *Token) { token.Scopes = []string{MondayMCPReadScope, "boards:write"} },
		func(token *Token) { token.Scopes = nil },
	} {
		binding := grant
		mutate(&binding)
		if !errors.Is(engine.RevokeMondayStaticGrant(t.Context(), app, binding), ErrAuthentication) {
			t.Fatal("invalid refresh grant admitted")
		}
	}
	if !errors.Is(engine.RevokeMondayStaticGrant(nil, app, grant), ErrAuthentication) {
		t.Fatal("missing context admitted")
	}
}

func TestMondayStaticRevocationRejectsRedirectsAndUnconfirmedResponses(t *testing.T) {
	app, grant := mondayStaticRevokeFixture(t)
	for _, fixture := range []struct {
		status int
		reply  string
	}{
		{http.StatusTemporaryRedirect, `{"success":true}`},
		{http.StatusForbidden, `{"success":true}`},
		{http.StatusOK, `{"success":false}`},
		{http.StatusOK, `{"success":false,"success":true}`},
		{http.StatusOK, `{"success":"true"}`},
		{http.StatusOK, `{"unknown":"synthetic-refresh"}`},
		{http.StatusOK, strings.Repeat(" ", 4097)},
	} {
		calls := 0
		client := &http.Client{
			Transport: publicClientTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				headers := http.Header{"Location": {"https://redirect.example/revoke"}}
				return &http.Response{StatusCode: fixture.status, Header: headers, Body: io.NopCloser(strings.NewReader(fixture.reply))}, nil
			}),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				t.Fatal("revocation used the caller's redirect policy")
				return nil
			},
		}
		engine := Engine{Client: client}
		if err := engine.RevokeMondayStaticGrant(context.Background(), app, grant); !errors.Is(err, ErrAuthentication) || calls != 1 {
			t.Fatal("unconfirmed response treated as success or request was repeated")
		}
	}
}
