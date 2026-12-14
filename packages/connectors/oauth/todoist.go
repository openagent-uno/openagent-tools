package oauth

import "strings"

const (
	TodoistProvider  = "todoist"
	TodoistReadScope = "data:read"
	TodoistAuthorize = "https://api.todoist.com/oauth/authorize"
	TodoistToken     = "https://api.todoist.com/oauth/access_token"
	TodoistRevoke    = "https://api.todoist.com/api/v1/revoke"
)

func validTodoistClient(p Provider, scopes []string) bool {
	return p.TokenEndpointAuthMethod == clientSecretBasic && p.RevocationEndpointAuthMethod == clientSecretBasic &&
		p.SecretFile != "" && p.PKCE && p.MCPAppMode == "" && p.Resource == "" &&
		p.AuthorizationURL == TodoistAuthorize && p.TokenURL == TodoistToken && p.RevocationURL == TodoistRevoke &&
		strings.HasPrefix(p.ClientID, "tdd_") && len(p.ClientID) > 4 && len(p.ClientID) <= 1024 && validAPIOnlyToken(p.ClientID) &&
		len(p.Scopes) == 1 && p.Scopes[0] == TodoistReadScope && len(scopes) == 1 && scopes[0] == TodoistReadScope
}
