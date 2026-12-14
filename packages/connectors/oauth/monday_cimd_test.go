package oauth

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func mondayCIMDProvider() Provider {
	return Provider{
		ID: MondayMCPProvider, AppID: "fixture-monday", ClientID: "https://broker.example/oauth/monday.json",
		MCPAppMode: MondayCIMDAppMode, TokenEndpointAuthMethod: PublicClientAuth, PKCE: true,
		AuthorizationURL: "https://auth.monday.com/oauth2/authorize", TokenURL: "https://auth.monday.com/oauth_ms/oauth/token",
		RedirectURI: "https://broker.example/v1/oauth/monday_mcp/callback",
		Resource:    MondayMCPResource, Scopes: []string{MondayMCPReadScope},
	}
}

func TestMondayCIMDConfigurationPinsPublicClientAndAudience(t *testing.T) {
	p := mondayCIMDProvider()
	if err := (Engine{}).ValidateConfiguration(p); err != nil || SupportsGrantRevocation(p) {
		t.Fatalf("valid no-secret metadata client rejected or revocation implied: %v", err)
	}
	for name, mutation := range map[string]func(*Provider){
		"issuer target":     func(p *Provider) { p.TokenURL = "https://mcp.monday.com/token" },
		"outside broker":    func(p *Provider) { p.ClientID = "https://elsewhere.example/oauth/monday.json" },
		"missing mode":      func(p *Provider) { p.MCPAppMode = "" },
		"has secret":        func(p *Provider) { p.SecretFile = "/unused/fixture-secret" },
		"basic":             func(p *Provider) { p.TokenEndpointAuthMethod = clientSecretBasic },
		"scope":             func(p *Provider) { p.Scopes = []string{MondayMCPReadScope, "boards:write"} },
		"missing pkce":      func(p *Provider) { p.PKCE = false },
		"resource":          func(p *Provider) { p.Resource = "" },
		"revocation URL":    func(p *Provider) { p.RevocationURL = MondayStaticRevocationURL },
		"revocation method": func(p *Provider) { p.RevocationEndpointAuthMethod = PublicClientAuth },
		"query":             func(p *Provider) { p.ClientID += "?v=1" },
		"other port": func(p *Provider) {
			p.ClientID = strings.Replace(p.ClientID, ".example/", ".example:444/", 1)
			p.RedirectURI = strings.Replace(p.RedirectURI, ".example/", ".example:444/", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := p
			mutation(&candidate)
			if err := (Engine{}).ValidateConfiguration(candidate); !errors.Is(err, ErrAuthentication) {
				t.Fatal("mixed or unsafe client configuration was admitted")
			}
		})
	}
}

func TestMondayCIMDRefreshOnlyFencesDocumentedInvalidGrant(t *testing.T) {
	p := mondayCIMDProvider()
	for _, row := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"definitive", http.StatusBadRequest, `{"error":"invalid_grant","error_description":"private diagnostic"}`, ErrGrantReauthorizationRequired},
		{"duplicated", http.StatusBadRequest, `{"error":"server_error","error":"invalid_grant"}`, ErrAuthentication},
		{"case mismatch", http.StatusBadRequest, `{"error":"server_error","Error":"invalid_grant"}`, ErrAuthentication},
		{"provider outage", http.StatusServiceUnavailable, `{"error":"invalid_grant"}`, ErrAuthentication},
		{"outside TTL", http.StatusOK, `{"access_token":"fixture-access","token_type":"Bearer","expires_in":86401}`, ErrAuthentication},
		{"same credential", http.StatusOK, `{"access_token":"fixture-refresh","token_type":"Bearer","expires_in":3600}`, ErrAuthentication},
	} {
		t.Run(row.name, func(t *testing.T) {
			engine := Engine{Client: &http.Client{Transport: publicClientTransport(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: row.status, Body: io.NopCloser(strings.NewReader(row.body)), Header: make(http.Header), Request: req}, nil
			})}}
			token, err := engine.Refresh(t.Context(), p, "fixture-refresh", "", p.Scopes)
			if !errors.Is(err, row.want) || token.AccessToken != "" || strings.Contains(err.Error(), "private diagnostic") {
				t.Fatalf("unexpected failure classification: %v", err)
			}
		})
	}
}
