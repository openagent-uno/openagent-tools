package central

import (
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestMondayMCPRequiresExplicitCatalogQualification(t *testing.T) {
	runtime, err := connectors.NewRuntime(nil)
	if err != nil {
		t.Fatal(err)
	}
	const id = "monday-mcp"
	providers := map[string]oauth.Provider{oauth.MondayMCPProvider: {
		ID: oauth.MondayMCPProvider, AppID: "fixture-app", ClientID: "fixture-client", Scopes: []string{oauth.MondayMCPReadScope},
	}}
	qualified := map[string]bool{id: true}
	for _, items := range [][]Descriptor{BuildDescriptors(runtime, nil, providers), BuildDescriptors(runtime, qualified, nil)} {
		if findWorkspaceMCPDescriptor(t, items, id).Item.Available {
			t.Fatal("monday MCP enrolled without both qualification and configured provider")
		}
	}
	descriptor := findWorkspaceMCPDescriptor(t, BuildDescriptors(runtime, qualified, providers), id)
	if !descriptor.Item.Available || len(descriptor.Operations) != 1 || len(descriptor.Item.AgentTools) != 0 || descriptor.Setup.Mode != "oauth" {
		t.Fatal("expected one admitted OAuth read")
	}
	op := descriptor.Operations[0]
	if op.Risk != domain.RiskRead || op.Mode != domain.OperationTyped || len(op.RequiredScopes) != 1 || op.RequiredScopes[0] != oauth.MondayMCPReadScope {
		t.Fatal("monday MCP operation exceeded its reviewed read scope")
	}
}
