package providers

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const asanaAPIResponseLimit = 64 << 10

var asanaTaskGID = regexp.MustCompile(`^[1-9][0-9]{0,63}$`)

func asanaAPIManifest() Manifest {
	return Manifest{
		Provider: oauth.AsanaAPIProvider, Capability: domain.Files, APIVersion: "1.0",
		OriginKind: OriginFixed, Origin: "https://app.asana.com", CredentialHeader: "Authorization", CredentialScheme: "Bearer",
		TypedOnly: true, MaxRequestBytes: 1024, MaxResponseBytes: asanaAPIResponseLimit,
		Operations: []OperationManifest{{
			Name: "files.asana_api.tasks.get", Description: "Read the identifier and name of the selected Asana task.",
			Risk: domain.RiskRead, Method: http.MethodGet, Path: "/api/1.0/tasks/{task_gid}", Body: BodyNone, Retry: noRetry,
			FixedQuery:     map[string]string{"opt_fields": "gid,name"},
			RequiredScopes: []string{oauth.AsanaAPITasksScope},
			InputSchema:    json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		}},
	}
}

// ValidAsanaAPITaskGID checks a decimal Asana resource identifier without a numeric conversion.
func ValidAsanaAPITaskGID(gid string) bool { return asanaTaskGID.MatchString(gid) }

// ValidAsanaAPIConfig checks the host-selected task before OAuth begins.
func ValidAsanaAPIConfig(raw json.RawMessage) bool { return asanaAPITaskGID(raw) != "" }

func asanaAPITaskGID(raw json.RawMessage) string {
	decoded, err := decodeUniqueMCPJSON(raw, 128)
	config, ok := decoded.(map[string]any)
	if err != nil || !ok || len(config) != 1 {
		return ""
	}
	gid, _ := config["task_gid"].(string)
	if !ValidAsanaAPITaskGID(gid) {
		return ""
	}
	return gid
}

func projectAsanaAPITask(raw []byte, gid string) map[string]string {
	decoded, err := decodeUniqueMCPJSON(raw, asanaAPIResponseLimit)
	root, ok := decoded.(map[string]any)
	if err != nil || !ok || !ValidAsanaAPITaskGID(gid) {
		return nil
	}
	if _, failed := root["errors"]; failed {
		return nil
	}
	task, _ := root["data"].(map[string]any)
	name, _ := task["name"].(string)
	if task["gid"] != gid || strings.TrimSpace(name) == "" || len(name) > 2048 || strings.ContainsFunc(name, unicode.IsControl) {
		return nil
	}
	return map[string]string{"gid": gid, "name": name}
}
