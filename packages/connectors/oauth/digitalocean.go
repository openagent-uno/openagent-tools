package oauth

import (
	"slices"
	"strings"
)

const (
	DigitalOceanProvider            = "digitalocean"
	DigitalOceanProjectScope        = "project:read"
	DigitalOceanIssuer              = "https://cloud.digitalocean.com"
	DigitalOceanAuthorize           = DigitalOceanIssuer + "/v1/oauth/authorize"
	DigitalOceanToken               = DigitalOceanIssuer + "/v1/oauth/token"
	DigitalOceanRevoke              = DigitalOceanIssuer + "/v1/oauth/revoke"
	DigitalOceanAccessTokenRevoke   = "access_token_bearer"
	digitalOceanAccessTokenLifetime = 3600
)

var digitalOceanProjectScopes = []string{DigitalOceanProjectScope}

func validDigitalOceanClient(p Provider, scopes []string) bool {
	callback, validCallback := cleanMetadataURL(p.RedirectURI)
	return validCallback && callback.Path == "/v1/oauth/digitalocean/callback" &&
		p.TokenEndpointAuthMethod == PublicClientAuth && p.RevocationEndpointAuthMethod == DigitalOceanAccessTokenRevoke &&
		p.PKCE && p.SecretFile == "" && p.Resource == "" && p.MCPAppMode == "" &&
		p.AuthorizationURL == DigitalOceanAuthorize && p.TokenURL == DigitalOceanToken && p.RevocationURL == DigitalOceanRevoke &&
		len(p.ClientID) <= 256 && validAPIOnlyToken(p.ClientID) &&
		slices.Equal(p.Scopes, digitalOceanProjectScopes) && slices.Equal(scopes, digitalOceanProjectScopes)
}

func validDigitalOceanAccessToken(token string) bool {
	const prefix = "doo_v1_"
	return len(token) > len(prefix) && strings.HasPrefix(token, prefix) && validAPIOnlyToken(token)
}
