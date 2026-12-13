package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResourceBoundProductivityMCPClientProfiles(t *testing.T) {
	for _, fixture := range []struct {
		id, method, authorize, token, resource, scope string
		refresh                                       bool
	}{
		{AirtableMCPProvider, "none", "https://airtable.com/oauth2/v1/authorize", "https://airtable.com/oauth2/v1/token", "https://mcp.airtable.com/mcp", "schema.bases:read", true},
		{MondayMCPProvider, "client_secret_post", "https://auth.monday.com/oauth2/authorize", "https://auth.monday.com/oauth_ms/oauth/token", "https://mcp.monday.com/mcp", "boards:read", true},
		{MiroMCPProvider, "client_secret_basic", "https://mcp.miro.com/authorize", "https://mcp.miro.com/token", "https://mcp.miro.com/", "boards:read", true},
		{AtlassianMCPProvider, "none", "https://auth.atlassian.com/authorize", "https://auth.atlassian.com/oauth/token", "https://mcp.atlassian.com/v2/mcp", "read:jira:agent-interface", false},
		{NotionMCPProvider, "none", "https://mcp.notion.com/authorize", "https://mcp.notion.com/token", "https://mcp.notion.com/mcp", "default", true},
	} {
		t.Run(fixture.id, func(t *testing.T) {
			p := Provider{
				ID: fixture.id, AppID: "fixture-app", ClientID: "fixture-client", RedirectURI: "https://broker.example/v1/oauth/" + fixture.id + "/callback",
				TokenEndpointAuthMethod: fixture.method, AuthorizationURL: fixture.authorize, TokenURL: fixture.token,
				Resource: fixture.resource, Scopes: []string{fixture.scope}, PKCE: true,
			}
			const secret = "fixture:client/secret"
			if fixture.method != "none" {
				p.SecretFile = filepath.Join(t.TempDir(), "secret")
				if err := os.WriteFile(p.SecretFile, []byte(secret), 0600); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			engine := Engine{Client: &http.Client{Transport: publicClientTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.String() != fixture.token || r.ParseForm() != nil || r.Form.Get("resource") != fixture.resource {
					t.Fatal("fixture request changed resource or authority")
				}
				user, password, basic := r.BasicAuth()
				if fixture.method == "client_secret_basic" {
					if !basic || user != p.ClientID || password != url.QueryEscape(secret) || r.Form.Has("client_id") || r.Form.Has("client_secret") {
						t.Fatal("client credentials must use the registered Basic method alone")
					}
				} else if basic || r.Form.Get("client_id") != p.ClientID ||
					(fixture.method == "client_secret_post" && r.Form.Get("client_secret") != secret) ||
					(fixture.method == "none" && r.Form.Has("client_secret")) {
					t.Fatal("request used a different client authentication method")
				}
				scope := fixture.scope
				if r.Form.Get("grant_type") == "refresh_token" {
					if r.Form.Get("scope") != fixture.scope || r.Form.Get("refresh_token") != "fixture-refresh" {
						t.Fatal("refresh lost its bound scopes")
					}
					scope = ""
				} else if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("redirect_uri") != p.RedirectURI || len(r.Form.Get("code_verifier")) != 43 {
					t.Fatal("code exchange lost PKCE or callback")
				}
				switch r.Form.Get("code") {
				case "fixture-wide":
					scope += " fixture:write"
				case "fixture-unconfirmed":
					scope = ""
				}
				grant := map[string]any{"access_token": "fixture-access", "expires_in": 3600, "scope": scope, "token_type": "Bearer"}
				if fixture.refresh {
					grant["refresh_token"] = "fixture-refresh"
				}
				body, _ := json.Marshal(grant)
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
			if q.Get("resource") != fixture.resource || q.Get("scope") != fixture.scope || q.Get("code_challenge_method") != "S256" {
				t.Fatal("incorrect resource-bound consent")
			}
			ctx, verifier := context.Background(), strings.Repeat("a", 43)
			invalid := p
			invalid.TokenEndpointAuthMethod = "unsupported"
			if _, err := engine.Exchange(ctx, invalid, "fixture-code", verifier, "", p.Scopes); !errors.Is(err, ErrAuthentication) || calls != 0 {
				t.Fatal("invalid token authentication method reached the issuer")
			}
			for _, code := range []string{"fixture-wide", "fixture-unconfirmed"} {
				if _, err := engine.Exchange(ctx, p, code, verifier, "", p.Scopes); !errors.Is(err, ErrAuthentication) {
					t.Fatal("unconfirmed or expanded resource grant was accepted")
				}
			}
			token, err := engine.Exchange(ctx, p, "fixture-code", verifier, "", p.Scopes)
			if err != nil || token.AppID != p.AppID || len(token.Scopes) != 1 || token.Scopes[0] != fixture.scope {
				t.Fatalf("unexpected resource grant: %v", err)
			}
			_, err = engine.Refresh(ctx, p, "fixture-refresh", "", token.Scopes)
			if fixture.refresh {
				if err != nil || calls != 4 {
					t.Fatalf("bound refresh failed: %v", err)
				}
			} else if token.RefreshToken != "" || !errors.Is(err, ErrAuthentication) || calls != 3 {
				t.Fatal("issued or attempted to renew an unapproved offline grant")
			}
		})
	}
}
