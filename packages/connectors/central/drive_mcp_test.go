package central

import (
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func findWorkspaceMCPDescriptor(t *testing.T, descriptors []Descriptor, id string) Descriptor {
	t.Helper()
	for _, descriptor := range descriptors {
		if descriptor.Item.ID == id {
			return descriptor
		}
	}
	t.Fatalf("missing descriptor %q", id)
	return Descriptor{}
}

func TestDriveMCPRequiresSeparateQualifiedProvider(t *testing.T) {
	runtime, err := connectors.NewRuntime(nil)
	if err != nil {
		t.Fatal(err)
	}
	const id = "google-drive-mcp"
	legacy := oauth.Provider{ID: "google_drive", AppID: "legacy-drive", ClientID: "legacy-client"}
	providers := map[string]oauth.Provider{"google_drive": legacy}
	qualified := map[string]bool{"google-drive": true, id: true}

	first := BuildDescriptors(runtime, qualified, providers)
	legacyDescriptor := findWorkspaceMCPDescriptor(t, first, "google-drive")
	if !legacyDescriptor.Item.Available || len(legacyDescriptor.Item.AgentTools) == 0 {
		t.Fatal("existing approved REST connector was changed")
	}
	if findWorkspaceMCPDescriptor(t, first, id).Item.Available {
		t.Fatal("the legacy provider activated Drive MCP")
	}
	providers[oauth.GoogleDriveMCPProvider] = oauth.Provider{
		ID: oauth.GoogleDriveMCPProvider, AppID: "mcp-drive", ClientID: "mcp-client",
		Scopes: []string{oauth.GoogleDriveMCPReadOnlyScope},
	}
	if findWorkspaceMCPDescriptor(t, BuildDescriptors(runtime, nil, providers), id).Item.Available {
		t.Fatal("unqualified connector was activated by credentials alone")
	}
	second := BuildDescriptors(runtime, qualified, providers)
	descriptor := findWorkspaceMCPDescriptor(t, second, id)
	if !descriptor.Item.Available || descriptor.Setup.Mode != "oauth" ||
		descriptor.Item.Provider != oauth.GoogleDriveMCPProvider || len(descriptor.Item.ReadTools) != 2 ||
		len(descriptor.Item.AgentTools) != 0 || descriptor.ContractSHA256 == legacyDescriptor.ContractSHA256 {
		t.Fatal("expected a separate read-only OAuth catalog admission")
	}
	for _, operation := range descriptor.Operations {
		if operation.Risk != domain.RiskRead || operation.Mode != domain.OperationTyped ||
			len(operation.RequiredScopes) != 1 || operation.RequiredScopes[0] != oauth.GoogleDriveMCPReadOnlyScope {
			t.Fatal("unbound capability published")
		}
	}
	if findWorkspaceMCPDescriptor(t, second, "google-drive").ContractSHA256 != legacyDescriptor.ContractSHA256 {
		t.Fatal("legacy contract hash changed after MCP opt-in")
	}
}
