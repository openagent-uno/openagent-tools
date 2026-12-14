package oauth

import (
	"net/url"
	"path"
	"strings"
)

const (
	VercelMCPProvider         = "vercel_mcp"
	VercelMCPIssuer           = "https://vercel.com"
	VercelMCPResource         = "https://mcp.vercel.com/"
	VercelMCPIdentityScope    = "openid"
	LinearMCPProvider         = "linear_mcp"
	LinearMCPIssuer           = "https://mcp.linear.app"
	LinearMCPResource         = LinearMCPIssuer + "/mcp/readonly"
	LinearMCPReadScope        = "read"
	ClickUpMCPProvider        = "clickup_mcp"
	MondayMCPProvider         = "monday_mcp"
	MondayAPIProvider         = "monday_api"
	AsanaAPIProvider          = "asana_api"
	AsanaAPITasksScope        = "tasks:read"
	AsanaAPIAuthorize         = "https://app.asana.com/-/oauth_authorize"
	AsanaAPIToken             = "https://app.asana.com/-/oauth_token"
	AsanaAPIRevoke            = "https://app.asana.com/-/oauth_revoke"
	asanaAPITokenInfo         = "https://app.asana.com/-/token_info"
	PostHogAPIProvider        = "posthog"
	PostHogAPIProjectScope    = "project:read"
	PostHogAPIIssuer          = "https://us.posthog.com"
	PostHogAPIAuthorize       = PostHogAPIIssuer + "/oauth/authorize/"
	PostHogAPIToken           = PostHogAPIIssuer + "/oauth/token/"
	PostHogAPIRevoke          = PostHogAPIIssuer + "/oauth/revoke/"
	AirtableMCPProvider       = "airtable_mcp"
	AirtableMCPIssuer         = "https://airtable.com/oauth2/v1"
	AirtableMCPResource       = "https://mcp.airtable.com"
	AirtableMCPReadScope      = "schema.bases:read"
	MiroMCPProvider           = "miro_mcp"
	MiroAPIProvider           = "miro_api"
	MiroAPIBoardsScope        = "boards:read"
	MiroAPIAuthorize          = "https://miro.com/oauth/authorize"
	MiroAPIToken              = "https://api.miro.com/v1/oauth/token"
	MiroAPIRevoke             = "https://api.miro.com/v2/oauth/revoke"
	AtlassianMCPProvider      = "atlassian_mcp"
	MondayBoardsReadScope     = "boards:read"
	MondayMCPReadScope        = MondayBoardsReadScope
	MondayMCPResource         = "https://mcp.monday.com/mcp"
	MondayStaticAppMode       = "static"
	MondayStaticIssuer        = "https://auth.monday.com"
	MondayStaticRevocationURL = MondayStaticIssuer + "/oauth_ms/oauth/revoke"
	AtlassianMCPReadScope     = "read:jira:agent-interface"
	AtlassianMCPResource      = "https://mcp.atlassian.com/v2/mcp"
	NotionMCPProvider         = "notion_mcp"
	NotionAPIProvider         = "notion_api"
	NotionAPIOAuthAuthorize   = "https://api.notion.com/v1/oauth/authorize"
	NotionAPIOAuthToken       = "https://api.notion.com/v1/oauth/token"
	NotionAPIOAuthRevoke      = "https://api.notion.com/v1/oauth/revoke"
	NotionMCPScope            = "default"
	NotionMCPIssuer           = "https://mcp.notion.com"
	NotionMCPResource         = NotionMCPIssuer + "/mcp"
	PublicClientAuth          = "none"
	clientSecretPost          = "client_secret_post"
	clientSecretBasic         = "client_secret_basic"
)

// Resource-bound clients are reviewed by provider. Configuration cannot
// select a different authentication method or supply a new audience.
type resourceClientProfile struct {
	authorizationURL string
	tokenURL         string
	revocationURL    string
	resource         string
	scope            string
	authMethod       string
	revocationAuth   string
	refresh          bool
	requireScope     bool
	metadataClientID bool
}

func resourceOAuthClient(id string) (resourceClientProfile, bool) {
	switch id {
	case VercelMCPProvider:
		return resourceClientProfile{
			authorizationURL: VercelMCPIssuer + "/oauth/authorize",
			tokenURL:         "https://api.vercel.com/login/oauth/token",
			revocationURL:    "https://api.vercel.com/login/oauth/token/revoke",
			resource:         VercelMCPResource,
			scope:            VercelMCPIdentityScope,
			authMethod:       PublicClientAuth,
			revocationAuth:   PublicClientAuth,
			metadataClientID: true,
		}, true
	case LinearMCPProvider:
		return resourceClientProfile{
			authorizationURL: LinearMCPIssuer + "/authorize",
			tokenURL:         LinearMCPIssuer + "/token",
			revocationURL:    LinearMCPIssuer + "/token",
			resource:         LinearMCPResource,
			scope:            LinearMCPReadScope,
			authMethod:       PublicClientAuth,
			refresh:          true,
		}, true
	case ClickUpMCPProvider:
		return resourceClientProfile{
			authorizationURL: "https://mcp.clickup.com/oauth/authorize",
			tokenURL:         "https://mcp.clickup.com/oauth/token",
			resource:         "https://mcp.clickup.com/mcp",
			scope:            "read",
			authMethod:       PublicClientAuth,
		}, true
	case AsanaAPIProvider:
		return resourceClientProfile{
			authorizationURL: AsanaAPIAuthorize,
			tokenURL:         AsanaAPIToken,
			revocationURL:    AsanaAPIRevoke,
			scope:            AsanaAPITasksScope,
			authMethod:       clientSecretPost,
			refresh:          true,
		}, true
	case PostHogAPIProvider:
		return resourceClientProfile{
			authorizationURL: PostHogAPIAuthorize,
			tokenURL:         PostHogAPIToken,
			revocationURL:    PostHogAPIRevoke,
			scope:            PostHogAPIProjectScope,
			authMethod:       PublicClientAuth,
			revocationAuth:   PublicClientAuth,
			refresh:          true,
			requireScope:     true,
		}, true
	case MondayAPIProvider:
		return resourceClientProfile{
			authorizationURL: MondayStaticIssuer + "/oauth2/authorize",
			tokenURL:         MondayStaticIssuer + "/oauth_ms/oauth/token",
			revocationURL:    MondayStaticRevocationURL,
			scope:            MondayBoardsReadScope,
			authMethod:       clientSecretPost,
			refresh:          true,
			requireScope:     true,
		}, true
	case MondayMCPProvider:
		return resourceClientProfile{
			authorizationURL: "https://auth.monday.com/oauth2/authorize",
			tokenURL:         "https://auth.monday.com/oauth_ms/oauth/token",
			resource:         MondayMCPResource,
			scope:            MondayMCPReadScope,
			authMethod:       clientSecretPost,
			refresh:          true,
			requireScope:     true,
		}, true
	case AirtableMCPProvider:
		return resourceClientProfile{
			authorizationURL: AirtableMCPIssuer + "/authorize",
			tokenURL:         AirtableMCPIssuer + "/token",
			resource:         AirtableMCPResource,
			scope:            AirtableMCPReadScope,
			authMethod:       PublicClientAuth,
			refresh:          true,
			requireScope:     true,
		}, true
	case MiroMCPProvider:
		return resourceClientProfile{
			authorizationURL: "https://mcp.miro.com/authorize",
			tokenURL:         "https://mcp.miro.com/token",
			resource:         "https://mcp.miro.com/",
			scope:            "boards:read",
			authMethod:       clientSecretBasic,
			refresh:          true,
			requireScope:     true,
		}, true
	case NotionMCPProvider:
		return resourceClientProfile{
			authorizationURL: NotionMCPIssuer + "/authorize",
			tokenURL:         NotionMCPIssuer + "/token",
			revocationURL:    NotionMCPIssuer + "/token",
			resource:         NotionMCPResource,
			scope:            NotionMCPScope,
			authMethod:       PublicClientAuth,
			refresh:          true,
			requireScope:     true,
		}, true
	case AtlassianMCPProvider:
		return resourceClientProfile{
			authorizationURL: "https://auth.atlassian.com/authorize",
			tokenURL:         "https://auth.atlassian.com/oauth/token",
			revocationURL:    "https://auth.atlassian.com/oauth/revoke",
			resource:         AtlassianMCPResource,
			scope:            AtlassianMCPReadScope,
			authMethod:       PublicClientAuth,
			revocationAuth:   PublicClientAuth,
			requireScope:     true,
		}, true
	default:
		return resourceClientProfile{}, false
	}
}

// IsMondayStaticApp distinguishes the explicitly registered Developer app from DCR.
func (p Provider) IsMondayStaticApp() bool {
	return p.ID == MondayMCPProvider && p.MCPAppMode == MondayStaticAppMode
}

// IsMondayOAuth21App identifies the Developer Center profiles with the
// documented issuer callback and whole-grant revocation contract.
func (p Provider) IsMondayOAuth21App() bool {
	return p.ID == MondayAPIProvider || p.IsMondayStaticApp()
}

// RequiresPrivateQualification covers OAuth clients that need a broker-owned
// admission, including reviewed clients without an OAuth resource indicator.
func (p Provider) RequiresPrivateQualification() bool {
	return p.Resource != "" || p.IsMondayOAuth21App() || p.ID == NotionAPIProvider || p.ID == MiroAPIProvider || p.ID == AsanaAPIProvider ||
		p.ID == PostHogAPIProvider || p.ID == TodoistProvider || p.ID == DigitalOceanProvider
}

// SupportsGrantRevocation requires explicit evidence at the revocation
// endpoint. The exchange authentication method alone is insufficient.
func SupportsGrantRevocation(p Provider) bool {
	if p.ID == DigitalOceanProvider {
		return p.AppID != "" && validDigitalOceanClient(p, p.Scopes)
	}
	if p.ID == TodoistProvider {
		return p.AppID != "" && validTodoistClient(p, p.Scopes)
	}
	if p.ID == AsanaAPIProvider {
		return p.RevocationURL == AsanaAPIRevoke && p.RevocationEndpointAuthMethod == clientSecretPost &&
			validOAuthClient(p, p.Scopes) && p.AppID != "" && len(p.ClientID) <= 1024 && validAPIOnlyToken(p.ClientID)
	}
	if p.ID == MiroAPIProvider {
		return validOAuthClient(p, p.Scopes) && p.AppID != "" && len(p.ClientID) <= 1024 && validAPIOnlyToken(p.ClientID)
	}
	if p.ID == NotionAPIProvider {
		return p.RevocationEndpointAuthMethod == clientSecretBasic && validOAuthClient(p, p.Scopes) &&
			p.AppID != "" && len(p.ClientID) <= 1024 && validAPIOnlyToken(p.ClientID)
	}
	if p.IsMondayOAuth21App() {
		return p.RevocationEndpointAuthMethod == clientSecretPost && supportsMondayOAuth21GrantRevocation(p)
	}
	profile, reviewed := resourceOAuthClient(p.ID)
	return reviewed && profile.revocationURL != "" && profile.revocationAuth == PublicClientAuth &&
		p.RevocationEndpointAuthMethod == profile.revocationAuth && p.RevocationURL == profile.revocationURL &&
		p.AppID != "" && profile.validClientID(p) && validOAuthClient(p, p.Scopes)
}

func validOAuthClient(p Provider, scopes []string) bool {
	if p.ID == DigitalOceanProvider {
		return validDigitalOceanClient(p, scopes)
	}
	if p.ID == TodoistProvider {
		return validTodoistClient(p, scopes)
	}
	if p.ID == PostHogAPIProvider {
		callback, ok := cleanMetadataURL(p.RedirectURI)
		if !ok || callback.Path != "/v1/oauth/posthog/callback" || !validAPIOnlyToken(p.ClientID) ||
			p.RevocationURL != PostHogAPIRevoke || p.RevocationEndpointAuthMethod != PublicClientAuth {
			return false
		}
	}
	if p.ID == MiroAPIProvider {
		return p.TokenEndpointAuthMethod == clientSecretPost && p.SecretFile != "" && !p.PKCE &&
			p.MCPAppMode == "" && p.Resource == "" && len(p.Scopes) == 1 && p.Scopes[0] == MiroAPIBoardsScope &&
			len(scopes) == 1 && scopes[0] == MiroAPIBoardsScope && p.AuthorizationURL == MiroAPIAuthorize &&
			p.TokenURL == MiroAPIToken && p.RevocationURL == MiroAPIRevoke && p.RevocationEndpointAuthMethod == clientSecretPost
	}
	if p.ID == NotionAPIProvider {
		// Notion REST documents a confidential exchange with state and HTTP Basic.
		return p.TokenEndpointAuthMethod == clientSecretBasic && p.SecretFile != "" && !p.PKCE &&
			p.MCPAppMode == "" && p.Resource == "" && len(p.Scopes) == 0 && len(scopes) == 0 &&
			p.AuthorizationURL == NotionAPIOAuthAuthorize && p.TokenURL == NotionAPIOAuthToken &&
			p.RevocationURL == NotionAPIOAuthRevoke && p.RevocationEndpointAuthMethod == clientSecretBasic
	}
	profile, reviewed := resourceOAuthClient(p.ID)
	if p.MCPAppMode != "" {
		if !p.IsMondayStaticApp() {
			return false
		}
		profile.resource = ""
		profile.revocationURL = MondayStaticRevocationURL
	}
	if !reviewed {
		return p.TokenEndpointAuthMethod == "" && p.Resource == ""
	}
	return (!profile.metadataClientID || profile.validClientID(p)) && p.TokenEndpointAuthMethod == profile.authMethod && (p.SecretFile == "") == (profile.authMethod == PublicClientAuth) && p.PKCE &&
		p.AuthorizationURL == profile.authorizationURL && p.TokenURL == profile.tokenURL &&
		(p.RevocationURL == "" || p.RevocationURL == profile.revocationURL) && p.Resource == profile.resource &&
		len(p.Scopes) == 1 && p.Scopes[0] == profile.scope && len(scopes) == 1 && scopes[0] == profile.scope
}

// A metadata client is served by the HTTPS broker that owns the callback.
func (profile resourceClientProfile) validClientID(p Provider) bool {
	if !profile.metadataClientID {
		return validAPIOnlyToken(p.ClientID)
	}
	metadata, metadataOK := cleanMetadataURL(p.ClientID)
	callback, callbackOK := cleanMetadataURL(p.RedirectURI)
	return metadataOK && callbackOK && metadata.Host == callback.Host && metadata.Path != callback.Path &&
		callback.Path == "/v1/oauth/"+p.ID+"/callback"
}

func cleanMetadataURL(raw string) (*url.URL, bool) {
	if len(raw) > 2048 || strings.ContainsAny(raw, "%?#\\") {
		return nil, false
	}
	value, err := url.Parse(raw)
	return value, err == nil && value.Scheme == "https" && value.Hostname() != "" &&
		value.User == nil && value.Path != "" && value.Path != "/" && value.Path == path.Clean(value.Path)
}

func strictOAuthProvider(id string) bool {
	if id == TodoistProvider || id == DigitalOceanProvider {
		return true
	}
	_, reviewed := resourceOAuthClient(id)
	return reviewed || apiOnlyWorkspaceProvider(id) || id == NotionAPIProvider || id == MiroAPIProvider
}
