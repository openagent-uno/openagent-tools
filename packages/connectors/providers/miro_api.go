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

const miroAPIResponseLimit = 64 << 10

var miroBoardID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}={0,2}$`)

func miroAPIManifest() Manifest {
	return Manifest{
		Provider: oauth.MiroAPIProvider, Capability: domain.Files, APIVersion: "v2",
		OriginKind: OriginFixed, Origin: "https://api.miro.com", CredentialHeader: "Authorization", CredentialScheme: "Bearer",
		TypedOnly: true, MaxRequestBytes: 1024, MaxResponseBytes: miroAPIResponseLimit,
		Operations: []OperationManifest{{
			Name: "files.miro_api.boards.get", Description: "Read the identifier and name of the selected Miro board.",
			Risk: domain.RiskRead, Method: http.MethodGet, Path: "/v2/boards/{board_id}", Body: BodyNone, Retry: noRetry,
			RequiredScopes: []string{oauth.MiroAPIBoardsScope},
			InputSchema:    json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		}},
	}
}

// ValidMiroAPIBoardID limits the opaque board identifier to one safe path segment.
func ValidMiroAPIBoardID(id string) bool { return miroBoardID.MatchString(id) }

// ValidMiroAPIConfig checks the selected board before OAuth begins.
func ValidMiroAPIConfig(raw json.RawMessage) bool { return miroAPIBoardID(raw) != "" }

func miroAPIBoardID(raw json.RawMessage) string {
	decoded, err := decodeUniqueMCPJSON(raw, 256)
	config, ok := decoded.(map[string]any)
	if err != nil || !ok || len(config) != 1 {
		return ""
	}
	id, _ := config["board_id"].(string)
	if !ValidMiroAPIBoardID(id) {
		return ""
	}
	return id
}

func projectMiroAPIBoard(raw []byte, id string) map[string]string {
	decoded, err := decodeUniqueMCPJSON(raw, miroAPIResponseLimit)
	board, ok := decoded.(map[string]any)
	if err != nil || !ok || !ValidMiroAPIBoardID(id) || board["type"] != "board" || board["id"] != id {
		return nil
	}
	name, _ := board["name"].(string)
	if strings.TrimSpace(name) == "" || len(name) > 1024 || strings.ContainsFunc(name, unicode.IsControl) {
		return nil
	}
	return map[string]string{"id": id, "name": name}
}
