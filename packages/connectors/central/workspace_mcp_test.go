package central

import (
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestSheetsAndTasksMCPRequireTheirOwnQualifiedProvider(t *testing.T) {
	runtime, err := connectors.NewRuntime(nil)
	if err != nil {
		t.Fatal(err)
	}
	qualified := map[string]bool{"google-sheets-mcp": true, "google-tasks-mcp": true}
	for _, test := range []struct {
		id, provider, scope, unrelated string
		reads                          int
	}{
		{"google-sheets-mcp", oauth.GoogleSheetsMCPProvider, oauth.GoogleSheetsMCPReadOnlyScope, "google-tasks-mcp", 1},
		{"google-tasks-mcp", oauth.GoogleTasksMCPProvider, oauth.GoogleTasksMCPReadOnlyScope, "google-sheets-mcp", 2},
	} {
		providers := map[string]oauth.Provider{test.provider: {
			ID: test.provider, AppID: "fixture-app", ClientID: "fixture-client", Scopes: []string{test.scope},
		}}
		if findWorkspaceMCPDescriptor(t, BuildDescriptors(runtime, nil, providers), test.id).Item.Available {
			t.Fatalf("%s enrolled without explicit qualification", test.id)
		}
		descriptors := BuildDescriptors(runtime, qualified, providers)
		if findWorkspaceMCPDescriptor(t, descriptors, test.unrelated).Item.Available {
			t.Fatalf("%s enrolled with a different provider", test.unrelated)
		}
		descriptor := findWorkspaceMCPDescriptor(t, descriptors, test.id)
		if !descriptor.Item.Available || descriptor.Setup.Mode != "oauth" || len(descriptor.Operations) != test.reads || len(descriptor.Item.AgentTools) != 0 {
			t.Fatalf("unexpected connector admission for %s", test.id)
		}
		for _, op := range descriptor.Operations {
			if op.Mode != domain.OperationTyped || op.Risk != domain.RiskRead || len(op.RequiredScopes) != 1 || op.RequiredScopes[0] != test.scope {
				t.Fatalf("unbound operation %s", op.Name)
			}
		}
	}
}
