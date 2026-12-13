package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestClickUpMCPPublicClientRequiresReadConsentWithoutRefresh(t *testing.T) {
	p := Provider{
		ID: ClickUpMCPProvider, AppID: "fixture-app", ClientID: "fixture-client", TokenEndpointAuthMethod: PublicClientAuth,
		AuthorizationURL: "https://mcp.clickup.com/oauth/authorize", TokenURL: "https://mcp.clickup.com/oauth/token",
		Resource: "https://mcp.clickup.com/mcp", RedirectURI: "https://broker.example/v1/oauth/clickup_mcp/callback",
		Scopes: []string{"read"}, PKCE: true,
	}
	calls := 0
	e := Engine{Client: &http.Client{Transport: publicClientTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.String() != p.TokenURL || r.ParseForm() != nil ||
			r.Form.Get("client_id") != p.ClientID || r.Form.Has("client_secret") || r.Header.Get("Authorization") != "" ||
			r.Form.Get("grant_type") != "authorization_code" || len(r.Form.Get("code_verifier")) != 43 ||
			r.Form.Get("resource") != p.Resource || r.Form.Get("redirect_uri") != p.RedirectURI {
			t.Fatal("ClickUp exchange lost the bound public client contract")
		}
		grant := map[string]any{"access_token": "fixture-access", "token_type": "Bearer", "expires_in": 3600, "scope": "read"}
		switch r.Form.Get("code") {
		case "fixture-wide":
			grant["scope"] = "read write"
		case "fixture-refreshable":
			grant["refresh_token"] = "fixture-refresh"
		}
		body, _ := json.Marshal(grant)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}}
	if err := e.ValidateConfiguration(p); err != nil {
		t.Fatal(err)
	}
	challenge := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	launch, err := e.Authorize(p, "fixture-state", challenge, "", p.Scopes)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(launch)
	q := u.Query()
	if u.Path != "/oauth/authorize" || q.Get("resource") != p.Resource || q.Get("scope") != "read" ||
		q.Get("redirect_uri") != p.RedirectURI || q.Get("code_challenge_method") != "S256" {
		t.Fatal("ClickUp authorize did not bind resource, callback, scope and PKCE")
	}
	for _, mutate := range []func(*Provider){
		func(p *Provider) { p.Resource = "https://other.invalid/mcp" },
		func(p *Provider) { p.RevocationURL = p.TokenURL },
		func(p *Provider) { p.ID = "clickup" },
		func(p *Provider) { p.Scopes = []string{"write"} },
	} {
		invalid := p
		mutate(&invalid)
		if e.ValidateConfiguration(invalid) == nil {
			t.Fatal("unreviewed ClickUp MCP registration accepted")
		}
	}
	ctx, verifier := context.Background(), strings.Repeat("a", 43)
	grant, err := e.Exchange(ctx, p, "fixture-code", verifier, "", p.Scopes)
	if err != nil || grant.AppID != p.AppID || grant.RefreshToken != "" || grant.ExpiresAt == nil || len(grant.Scopes) != 1 || grant.Scopes[0] != "read" {
		t.Fatalf("unexpected access-only grant: %v", err)
	}
	for _, code := range []string{"fixture-wide", "fixture-refreshable"} {
		if _, err := e.Exchange(ctx, p, code, verifier, "", p.Scopes); !errors.Is(err, ErrAuthentication) {
			t.Fatal("ClickUp grant exceeded the approved contract")
		}
	}
	if _, err := e.Refresh(ctx, p, "fixture-refresh", "", p.Scopes); !errors.Is(err, ErrAuthentication) {
		t.Fatal("unadvertised ClickUp refresh grant was enabled")
	}
	if err := e.Revoke(ctx, p, grant.AccessToken, ""); !errors.Is(err, ErrAuthentication) || calls != 3 {
		t.Fatal("an unadvertised lifecycle operation contacted ClickUp")
	}
}
