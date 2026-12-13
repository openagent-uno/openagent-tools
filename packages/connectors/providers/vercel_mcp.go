package providers

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

var vercelMCPTeamID = regexp.MustCompile(`^team_[A-Za-z0-9]{1,128}$`)
var vercelMCPProjectID = regexp.MustCompile(`^prj_[A-Za-z0-9]{1,128}$`)

func newVercelMCPAdapter(doer HTTPDoer) (*oauthMCPReadAdapter, error) {
	if doer == nil {
		return nil, errors.New("Vercel MCP transport is required")
	}
	adapter := &oauthMCPReadAdapter{
		provider: oauth.VercelMCPProvider, scope: oauth.VercelMCPIdentityScope,
		endpoint: oauth.VercelMCPResource, path: "/", initialProtocol: "2025-11-25", doer: doer,
	}
	adapter.tools = []workspaceMCPReadTool{adapter.tool("files.vercel_mcp.projects.get", "get_project",
		"Read the name of the Vercel project selected for this connection.", nil, map[string]any{}, compileVercelMCPProject)}
	return adapter, nil
}

// ValidVercelMCPProjectRef accepts the exact pair of opaque team and project IDs.
func ValidVercelMCPProjectRef(ref string) bool {
	team, project, _ := strings.Cut(ref, "/")
	return vercelMCPTeamID.MatchString(team) && vercelMCPProjectID.MatchString(project)
}

func vercelMCPProjectRef(config json.RawMessage) string {
	value, err := decodeUniqueMCPJSON(config, 512)
	object, ok := value.(map[string]any)
	if err != nil || !ok || len(object) != 1 {
		return ""
	}
	ref, _ := object["project_ref"].(string)
	if !ValidVercelMCPProjectRef(ref) {
		return ""
	}
	return ref
}

// ValidVercelMCPConfig checks the trusted host's bound project selection.
func ValidVercelMCPConfig(config json.RawMessage) bool {
	return vercelMCPProjectRef(config) != ""
}

func compileVercelMCPProject(args map[string]any, connection domain.Connection) (workspaceMCPReadCall, error) {
	if len(args) != 0 {
		return workspaceMCPReadCall{}, domain.ErrInvalidArguments
	}
	teamID, projectID, ok := strings.Cut(vercelMCPProjectRef(connection.Config), "/")
	if !ok {
		return workspaceMCPReadCall{}, domain.ErrDenied
	}
	return workspaceMCPReadCall{
		args: map[string]any{"teamId": teamID, "projectId": projectID},
		project: func(raw any) (any, error) {
			project, _ := raw.(map[string]any)
			name, _ := project["name"].(string)
			if project["id"] != projectID || strings.TrimSpace(name) == "" || len(name) > 256 || strings.ContainsFunc(name, unicode.IsControl) {
				return nil, errWorkspaceMCPReadResult
			}
			if team, present := project["teamId"]; present && team != teamID {
				return nil, errWorkspaceMCPReadResult
			}
			return map[string]string{"id": projectID, "name": name}, nil
		},
	}, nil
}
