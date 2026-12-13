package oauth

import (
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestRovoGrantRevocationRequiresSeparateAuthenticationAdmission(t *testing.T) {
	p := Provider{
		ID: AtlassianMCPProvider, AppID: "fixture-app", ClientID: "fixture-client", TokenEndpointAuthMethod: PublicClientAuth,
		AuthorizationURL: "https://auth.atlassian.com/authorize", TokenURL: "https://auth.atlassian.com/oauth/token",
		RevocationURL: "https://auth.atlassian.com/oauth/revoke", Resource: "https://mcp.atlassian.com/v2/mcp",
		RedirectURI: "https://broker.example/v1/oauth/atlassian_mcp/callback", Scopes: []string{"read:jira:agent-interface"}, PKCE: true,
	}
	token := Token{AppID: p.AppID, AccessToken: "fixture-access", RefreshToken: "fixture-refresh"}
	var calls []string
	refreshStatus := http.StatusOK
	engine := Engine{Client: &http.Client{Transport: publicClientTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.String() != "https://auth.atlassian.com/oauth/revoke" || r.ParseForm() != nil ||
			r.Form.Get("client_id") != "fixture-client" || len(r.Form) != 3 || r.Header.Get("Authorization") != "" ||
			r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Fatal("revocation sent the wrong client authentication, endpoint or fields")
		}
		hint := r.Form.Get("token_type_hint")
		calls = append(calls, hint+":"+r.Form.Get("token"))
		status := http.StatusOK
		if hint == "refresh_token" {
			status = refreshStatus
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://invalid.example/revoke"}},
			Body: io.NopCloser(strings.NewReader("private fixture response")), Request: r}, nil
	})}}
	if engine.ValidateConfiguration(p) != nil || SupportsGrantRevocation(p) || engine.RevokeGrant(t.Context(), p, token) == nil ||
		engine.Revoke(t.Context(), p, token.AccessToken, "") == nil {
		t.Fatal("an announced endpoint alone enabled revocation")
	}
	p.RevocationEndpointAuthMethod = PublicClientAuth
	for _, mutate := range []func(*Provider){
		func(p *Provider) { p.RevocationURL = "https://mcp.atlassian.com/oauth/revoke" },
		func(p *Provider) { p.RevocationURL = "https://auth.atlassian.com/oauth/revoke?other=1" },
		func(p *Provider) { p.RevocationEndpointAuthMethod = clientSecretBasic },
		func(p *Provider) { p.SecretFile = "fixture-secret-file" },
		func(p *Provider) { p.ID = "notion" },
	} {
		candidate := p
		mutate(&candidate)
		if engine.ValidateConfiguration(candidate) == nil || engine.RevokeGrant(t.Context(), candidate, token) == nil {
			t.Fatal("unknown endpoint or authentication reached revocation")
		}
	}
	if len(calls) != 0 || engine.ValidateConfiguration(p) != nil || !SupportsGrantRevocation(p) {
		t.Fatal("explicit fixture admission is invalid or a denied profile sent a request")
	}
	want := []string{"refresh_token:fixture-refresh", "access_token:fixture-access"}
	if err := engine.RevokeGrant(t.Context(), p, token); err != nil || !reflect.DeepEqual(calls, want) {
		t.Fatal("the two usable credential types were not submitted")
	}
	calls = nil
	refreshStatus = http.StatusTemporaryRedirect
	if err := engine.RevokeGrant(t.Context(), p, token); !errors.Is(err, ErrAuthentication) || !reflect.DeepEqual(calls, want) {
		t.Fatal("partial failure skipped the access token, followed a redirect or exposed the provider error")
	}
	calls = nil
	token.RefreshToken = ""
	if err := engine.RevokeGrant(t.Context(), p, token); err != nil || !reflect.DeepEqual(calls, want[1:]) {
		t.Fatal("revocation requires only the access token when no refresh token was issued")
	}
}

func TestMondayStaticComposedGrantRequiresExplicitRevocationAuthentication(t *testing.T) {
	app, token := mondayStaticRevokeFixture(t)
	if SupportsGrantRevocation(app) || !errors.Is((Engine{}).RevokeGrant(t.Context(), app, token), ErrAuthentication) {
		t.Fatal("token exchange authentication implicitly enabled provider revocation")
	}
	app.RevocationEndpointAuthMethod = clientSecretPost
	if !SupportsGrantRevocation(app) {
		t.Fatal("explicit static revocation authentication not recognized")
	}
}
