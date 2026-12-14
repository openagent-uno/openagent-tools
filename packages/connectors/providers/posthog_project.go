package providers

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const PostHogProjectGet = "files.posthog.projects.get"

var postHogProjectReference = regexp.MustCompile("^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}/[1-9][0-9]{0,19}$")

// ValidPostHogProjectRef checks the organization UUID and positive project ID
// in the single resource identifier used by a private qualification.
func ValidPostHogProjectRef(ref string) bool { return postHogProjectReference.MatchString(ref) }

// PostHogBoundProjectRead describes the same reviewed read with the project
// supplied by its OAuth binding instead of by caller arguments.
func PostHogBoundProjectRead(op domain.Operation) domain.Operation {
	op.Description = "Read the identifier and name of the selected PostHog project."
	op.InputSchema = json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
	op.RequiredScopes = []string{oauth.PostHogAPIProjectScope}
	return op
}

type postHogProject struct {
	organization string
	id           string
}

func boundPostHogProject(raw json.RawMessage) postHogProject {
	decoded, err := decodeUniqueMCPJSON(raw, 128)
	config, ok := decoded.(map[string]any)
	if err != nil || !ok || len(config) != 1 {
		return postHogProject{}
	}
	ref, _ := config["project_ref"].(string)
	if !ValidPostHogProjectRef(ref) {
		return postHogProject{}
	}
	organization, id, _ := strings.Cut(ref, "/")
	return postHogProject{organization: organization, id: id}
}

func (p postHogProject) projectResult(value any) map[string]any {
	project, _ := value.(map[string]any)
	id, _ := project["id"].(json.Number)
	name, _ := project["name"].(string)
	organization, _ := project["organization"].(string)
	if id.String() != p.id || organization != p.organization ||
		strings.TrimSpace(name) == "" || len(name) > 1024 || strings.ContainsFunc(name, unicode.IsControl) {
		return nil
	}
	return map[string]any{"id": id, "name": name}
}
