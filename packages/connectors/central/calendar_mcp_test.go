package central

import (
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestCalendarMCPRequiresSeparateQualificationAndGrant(t *testing.T) {
	runtime, err := connectors.NewRuntime(nil)
	if err != nil {
		t.Fatal(err)
	}
	const id = "google-calendar-mcp"
	providers := map[string]oauth.Provider{"google_calendar": {ID: "google_calendar", AppID: "rest-calendar"}}
	qualified := map[string]bool{"google-calendar": true, id: true}
	lookup := func(catalog []Descriptor, id string) Descriptor {
		for _, d := range catalog {
			if d.Item.ID == id {
				return d
			}
		}
		t.Fatalf("missing calendar descriptor %q", id)
		return Descriptor{}
	}
	onlyREST := BuildDescriptors(runtime, qualified, providers)
	legacy := lookup(onlyREST, "google-calendar")
	if !legacy.Item.Available || len(legacy.Item.AgentTools) != 3 || lookup(onlyREST, id).Item.Available {
		t.Fatal("configured REST Calendar grant changed or activated MCP")
	}
	providers[oauth.GoogleCalendarMCPProvider] = oauth.Provider{ID: oauth.GoogleCalendarMCPProvider, AppID: "mcp-calendar",
		Scopes: []string{oauth.GoogleCalendarListScope, oauth.GoogleCalendarEventsReadOnlyScope}}
	if lookup(BuildDescriptors(runtime, nil, providers), id).Item.Available {
		t.Fatal("configured MCP OAuth activated an unqualified entry")
	}
	both := BuildDescriptors(runtime, qualified, providers)
	mcp := lookup(both, id)
	if !mcp.Item.Available || mcp.Item.Provider != oauth.GoogleCalendarMCPProvider || mcp.Setup.Mode != "oauth" ||
		len(mcp.Item.ReadTools) != 2 || len(mcp.Item.AgentTools) != 0 || mcp.ContractSHA256 == legacy.ContractSHA256 ||
		lookup(both, "google-calendar").ContractSHA256 != legacy.ContractSHA256 {
		t.Fatal("Calendar OAuth and tool contracts are not isolated")
	}
	for _, op := range mcp.Operations {
		if op.Risk != domain.RiskRead || op.Mode != domain.OperationTyped || !oauth.HasGoogleCalendarMCPScopes(op.RequiredScopes) {
			t.Fatal("Calendar MCP must use the exact read-only OAuth profile")
		}
	}
	binding := connectors.Binding{
		CatalogID: id, Principal: domain.Principal{WorkspaceID: "workspace-a", ActorID: "account-a"},
		Connection: domain.Connection{ID: "conn-a", WorkspaceID: "workspace-a", Provider: mcp.Item.Provider,
			Capability: domain.Files, Enabled: true, Scopes: []string{oauth.GoogleCalendarListScope, oauth.GoogleCalendarEventsReadOnlyScope}},
	}
	if tools, err := runtime.Tools(binding); err != nil || len(tools) != 2 {
		t.Fatalf("exact grant did not expose the two operations: %v", err)
	}
	binding.Connection.Scopes = append(binding.Connection.Scopes, oauth.GoogleCalendarEventsScope)
	if tools, err := runtime.Tools(binding); err != nil || len(tools) != 0 {
		t.Fatalf("broader OAuth grant exposed operations: %v", err)
	}
}
