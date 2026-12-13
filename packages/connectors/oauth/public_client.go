package oauth

const (
	LinearMCPProvider = "linear_mcp"
	PublicClientAuth  = "none"
)

// Public clients are reviewed by provider and resource. A configured public
// auth method cannot change a confidential provider or supply a new audience.
type publicClientProfile struct {
	authorizationURL string
	tokenURL         string
	revocationURL    string
	resource         string
	scope            string
}

func publicOAuthClient(id string) (publicClientProfile, bool) {
	if id != LinearMCPProvider {
		return publicClientProfile{}, false
	}
	return publicClientProfile{
		authorizationURL: "https://mcp.linear.app/authorize",
		tokenURL:         "https://mcp.linear.app/token",
		revocationURL:    "https://mcp.linear.app/token",
		resource:         "https://mcp.linear.app/mcp/readonly",
		scope:            "read",
	}, true
}

func validOAuthClient(p Provider, scopes []string) bool {
	profile, public := publicOAuthClient(p.ID)
	if !public {
		return p.TokenEndpointAuthMethod == "" && p.Resource == ""
	}
	return p.TokenEndpointAuthMethod == PublicClientAuth && p.SecretFile == "" && p.PKCE &&
		p.AuthorizationURL == profile.authorizationURL && p.TokenURL == profile.tokenURL &&
		(p.RevocationURL == "" || p.RevocationURL == profile.revocationURL) && p.Resource == profile.resource &&
		len(p.Scopes) == 1 && p.Scopes[0] == profile.scope && len(scopes) == 1 && scopes[0] == profile.scope
}

func strictOAuthProvider(id string) bool {
	_, public := publicOAuthClient(id)
	return public || apiOnlyWorkspaceProvider(id)
}
