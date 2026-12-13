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

type publicClientTransport func(*http.Request) (*http.Response, error)

func (send publicClientTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return send(r)
}

func linearMCPFixture() Provider {
	return Provider{
		ID: LinearMCPProvider, AppID: "fixture-app", ClientID: "fixture-client", TokenEndpointAuthMethod: PublicClientAuth,
		AuthorizationURL: "https://mcp.linear.app/authorize", TokenURL: "https://mcp.linear.app/token",
		RevocationURL: "https://mcp.linear.app/token", Resource: "https://mcp.linear.app/mcp/readonly",
		RedirectURI: "https://broker.example/v1/oauth/linear_mcp/callback", Scopes: []string{"read"}, PKCE: true,
	}
}

func TestLinearMCPPublicClientBindsReadResourceAcrossOAuth(t *testing.T) {
	p := linearMCPFixture()
	calls := 0
	engine := Engine{Client: &http.Client{Transport: publicClientTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.String() != p.TokenURL || r.ParseForm() != nil ||
			r.Form.Get("client_id") != p.ClientID || r.Form.Has("client_secret") || r.Header.Get("Authorization") != "" {
			t.Fatal("request left the public client contract")
		}
		scope := "read"
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("resource") != p.Resource || r.Form.Get("redirect_uri") != p.RedirectURI || len(r.Form.Get("code_verifier")) != 43 {
				t.Fatal("authorization exchange lost resource or PKCE binding")
			}
			if r.Form.Get("code") == "fixture-wide" {
				scope = "read write"
			}
		case "refresh_token":
			if r.Form.Get("resource") != p.Resource || r.Form.Get("refresh_token") != "fixture-refresh" || r.Form.Get("scope") != "read" {
				t.Fatal("refresh lost resource or grant scope")
			}
			scope = ""
		case "":
			if r.Form.Get("token") != "fixture-access" || len(r.Form) != 2 {
				t.Fatal("revocation did not use the public client ID and token")
			}
		default:
			t.Fatal("unexpected endpoint grant")
		}
		body, _ := json.Marshal(map[string]any{"access_token": "fixture-access", "refresh_token": "fixture-refresh",
			"token_type": "Bearer", "expires_in": 3600, "scope": scope})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}}
	if err := engine.ValidateConfiguration(p); err != nil {
		t.Fatal(err)
	}
	challenge := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	launch, err := engine.Authorize(p, "fixture-state", challenge, "", p.Scopes)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(launch)
	q := u.Query()
	if q.Get("resource") != p.Resource || q.Get("scope") != "read" || q.Get("code_challenge") != challenge || q.Get("code_challenge_method") != "S256" {
		t.Fatal("public client consent is not bound to read-only resource and PKCE")
	}
	verifier := strings.Repeat("a", 43)
	ctx := context.Background()
	for _, mutate := range []func(*Provider){
		func(p *Provider) { p.SecretFile = "fixture-file" },
		func(p *Provider) { p.Resource = "https://mcp.linear.app/mcp" },
		func(p *Provider) { p.TokenURL = "https://other.invalid/token" },
		func(p *Provider) { p.TokenEndpointAuthMethod = "" },
		func(p *Provider) { p.ID = "google_drive" },
		func(p *Provider) { p.PKCE = false },
		func(p *Provider) { p.Scopes = []string{"read", "write"} },
	} {
		wrong := p
		mutate(&wrong)
		if engine.ValidateConfiguration(wrong) == nil {
			t.Fatal("unreviewed public profile accepted")
		}
		if _, err := engine.Exchange(ctx, wrong, "fixture-code", verifier, "", wrong.Scopes); !errors.Is(err, ErrAuthentication) {
			t.Fatal("unreviewed public profile reached the token endpoint")
		}
	}
	if calls != 0 {
		t.Fatal("invalid configuration made an outbound request")
	}
	token, err := engine.Exchange(ctx, p, "fixture-code", verifier, "", p.Scopes)
	if err != nil || token.AppID != p.AppID || len(token.Scopes) != 1 || token.Scopes[0] != "read" {
		t.Fatalf("unexpected exchange result: %v", err)
	}
	if _, err := engine.Exchange(ctx, p, "fixture-wide", verifier, "", p.Scopes); !errors.Is(err, ErrAuthentication) {
		t.Fatal("expanded grant accepted")
	}
	refreshed, err := engine.Refresh(ctx, p, token.RefreshToken, "", token.Scopes)
	if err != nil || len(refreshed.Scopes) != 1 || refreshed.Scopes[0] != "read" {
		t.Fatalf("unexpected refresh result: %v", err)
	}
	if err := engine.Revoke(ctx, p, refreshed.AccessToken, ""); err != nil || calls != 4 {
		t.Fatalf("unexpected revocation fixture result: %v", err)
	}
}

func TestLinearMCPPublicClientRejectsTokenEndpointRedirect(t *testing.T) {
	p := linearMCPFixture()
	calls := 0
	engine := Engine{Client: &http.Client{Transport: publicClientTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusTemporaryRedirect, Body: http.NoBody,
			Header: http.Header{"Location": []string{"https://other.invalid/token"}}, Request: r}, nil
	})}}
	if _, err := engine.Exchange(context.Background(), p, "fixture-code", strings.Repeat("a", 43), "", p.Scopes); !errors.Is(err, ErrAuthentication) || calls != 1 {
		t.Fatal("token exchange did not fail closed on redirect")
	}
}
