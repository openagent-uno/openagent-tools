//go:build darwin || linux

package central

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestMondayCIMDChecksAdminApprovalAndFencesOnlyTheDeniedGrant(t *testing.T) {
	type tenant struct {
		client    *Client
		request   CreateRequest
		board     string
		challenge atomic.Value
		approved  atomic.Bool
		revoked   atomic.Bool
		exchanges atomic.Int32
		refreshes atomic.Int32
		reads     atomic.Int32
	}
	first, second := &tenant{board: "123"}, &tenant{board: "456"}
	tenants := map[string]*tenant{"tenant-a": first, "tenant-b": second}
	f := newQualificationFixtureAtOrigin(t, "https://broker.example", func(origin, _ string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.MondayMCPProvider, AppID: "fixture-cimd-app", ClientID: origin + "/oauth/monday-mcp.json",
			MCPAppMode: oauth.MondayCIMDAppMode, TokenEndpointAuthMethod: oauth.PublicClientAuth, PKCE: true,
			AuthorizationURL: "https://auth.monday.com/oauth2/authorize",
			TokenURL:         "https://auth.monday.com/oauth_ms/oauth/token",
			RedirectURI:      origin + "/v1/oauth/monday_mcp/callback",
			Resource:         oauth.MondayMCPResource, Scopes: []string{oauth.MondayMCPReadScope},
		}
	})
	provider := f.config.Auth.Providers[oauth.MondayMCPProvider]
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != provider.TokenURL || req.Header.Get("Authorization") != "" ||
			req.ParseForm() != nil || req.PostForm.Has("client_secret") || req.PostForm.Get("client_id") != provider.ClientID ||
			req.PostForm.Get("resource") != oauth.MondayMCPResource {
			return nil, fmt.Errorf("unexpected Monday CIMD exchange")
		}
		var name string
		switch req.PostForm.Get("grant_type") {
		case "authorization_code":
			name = strings.TrimPrefix(req.PostForm.Get("code"), "fixture-code-")
			team := tenants[name]
			verifier := sha256.Sum256([]byte(req.PostForm.Get("code_verifier")))
			if team == nil || !team.approved.Load() || req.PostForm.Get("redirect_uri") != provider.RedirectURI ||
				team.challenge.Load() != base64.RawURLEncoding.EncodeToString(verifier[:]) {
				return nil, fmt.Errorf("authorization did not come from an approved tenant")
			}
			team.exchanges.Add(1)
		case "refresh_token":
			name = strings.TrimPrefix(req.PostForm.Get("refresh_token"), "CENTRAL-REFRESH-")
			team := tenants[name]
			if team == nil || req.PostForm.Get("scope") != oauth.MondayMCPReadScope {
				return nil, fmt.Errorf("unexpected tenant credential")
			}
			team.refreshes.Add(1)
			if team.revoked.Load() {
				return googleQualificationResponse(req, http.StatusBadRequest, `{"error":"invalid_grant","error_description":"fixture provider detail"}`), nil
			}
		default:
			return nil, fmt.Errorf("unexpected grant")
		}
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"access_token":"CENTRAL-ACCESS-%s","refresh_token":"CENTRAL-REFRESH-%s","token_type":"Bearer","expires_in":3600,"scope":"boards:read"}`, name, name)), nil
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		name := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer CENTRAL-ACCESS-")
		team := tenants[name]
		if req.Method != http.MethodPost || req.URL.String() != oauth.MondayMCPResource || team == nil {
			return nil, fmt.Errorf("unexpected tenant MCP boundary")
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Tool      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			return nil, err
		}
		var result string
		switch request.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
		case "notifications/initialized":
			return googleQualificationResponse(req, http.StatusAccepted, ""), nil
		case "tools/call":
			if request.Params.Tool != "get_board_info" || string(request.Params.Arguments) != `{"boardId":`+team.board+`,"filters":{"columns":{"only":true}}}` {
				return nil, fmt.Errorf("wrong tenant board")
			}
			team.reads.Add(1)
			result = fmt.Sprintf(`{"structuredContent":{"tenant_id":%q,"board":{"id":%q,"name":"Planning board","columns":[{"id":"col_status","title":"Status","type":"status"}],"groups":[{"id":"grp_todo","title":"To do"}]}}}`, name, team.board)
		default:
			return nil, fmt.Errorf("unexpected Monday MCP method")
		}
		response := googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, request.ID, result))
		response.Header.Set("X-Request-ID", "provider-coordinate-"+name)
		return response, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	f.config.Executor = runtime
	configured := f.config.Auth.Providers
	unconfigured := maps.Clone(configured)
	delete(unconfigured, provider.ID)
	qualified := map[string]bool{mondayMCPQualificationCatalogID: true}
	defaults, _ := json.Marshal(BuildDescriptors(runtime, nil, configured))
	baseline, _ := json.Marshal(BuildDescriptors(runtime, nil, unconfigured))
	if !bytes.Equal(defaults, baseline) {
		t.Fatal("CIMD configuration changed the default public catalog")
	}
	for _, mode := range []string{"", oauth.MondayStaticAppMode} {
		profiles := maps.Clone(configured)
		legacy := provider
		legacy.MCPAppMode = mode
		profiles[provider.ID] = legacy
		registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, qualified, profiles)...)
		if descriptor, ok := registry.Lookup(mondayMCPQualificationCatalogID); !ok || descriptor.Item.Available {
			t.Fatal("legacy client could activate public enrollment")
		}
	}
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, qualified, configured)...)
	descriptor, ok := registry.Lookup(mondayMCPQualificationCatalogID)
	if !ok || !descriptor.Item.Available || len(descriptor.Operations) != 1 ||
		bytes.Contains(descriptor.Operations[0].InputSchema, []byte("board_id")) {
		t.Fatal("public descriptor must expose the single read without resource coordinates")
	}
	invalid := f.config
	invalid.Registry = registry
	if _, err := NewServer(invalid); err == nil {
		t.Fatal("public enrollment opened without an exact board selector")
	}
	selector := ResourceInput{Key: "board_id", Label: "Board identifier", MaxLength: 16}
	f.config.ResourceInputs = map[string]ResourceInput{mondayMCPQualificationCatalogID: selector}
	privateRule := f.rule
	privateRule.ID, privateRule.CatalogID, privateRule.ResourceID = "fixture-private-monday", mondayMCPQualificationCatalogID, first.board
	f.config.Qualifications = []QualificationAdmission{privateRule}
	f.replace(t, &f.rule, registry)
	ctx := t.Context()
	private, err := f.client.QualificationCatalogFor(ctx, privateRule.Recipient, privateRule.CatalogID)
	legacy := findWorkspaceMCPDescriptor(t, BuildDescriptors(runtime, nil, unconfigured), mondayMCPQualificationCatalogID)
	if err != nil || len(private.Connectors) != 1 || private.Connectors[0].ContractSHA256 != legacy.ContractSHA256 ||
		!bytes.Contains(private.Connectors[0].Operations[0].InputSchema, []byte("board_id")) {
		t.Fatalf("public read changed the private qualification contract: %v", err)
	}
	first.client = f.client
	identity, err := auth.NewIdentity("fixture-tenant-b", "Fixture tenant B")
	if err != nil {
		t.Fatal(err)
	}
	client := *f.client
	client.Identity = identity
	second.client = &client
	if err := second.client.Register(ctx); err != nil {
		t.Fatal(err)
	}
	for name, team := range tenants {
		recipient := Recipient{WorkspaceID: name, SubjectID: "fixture-user"}
		team.request = CreateRequest{CatalogID: mondayMCPQualificationCatalogID, Recipient: recipient,
			ContractSHA256: descriptor.ContractSHA256, Operations: []string{mondayMCPQualificationOperation},
			Config: json.RawMessage(fmt.Sprintf(`{"board_id":%q}`, team.board))}
		input, err := team.client.ResourceInput(ctx, ResourceInputRequest{CatalogID: team.request.CatalogID,
			ContractSHA256: team.request.ContractSHA256, Recipient: recipient})
		if err != nil || input != selector {
			t.Fatalf("signed board selector unavailable: %v", err)
		}
		invalid := team.request
		for _, config := range []string{`{}`, `{"board_id":123}`, `{"board_id":"0123"}`, `{"board_id":"123","board_id":"456"}`} {
			invalid.Config = json.RawMessage(config)
			if _, err := team.client.Create(ctx, invalid); err == nil {
				t.Fatalf("unusable resource config reached enrollment: %s", config)
			}
		}
	}
	start := func(team *tenant) (Connection, *url.URL) {
		t.Helper()
		conn, err := team.client.Create(ctx, team.request)
		if err != nil || conn.Status != "pending" {
			t.Fatalf("could not start CIMD flow: %v", err)
		}
		link := f.providerAuthorization(t, conn, provider, oauth.MondayMCPReadScope)
		if link.Query().Get("client_id") != provider.ClientID || link.Query().Get("code_challenge_method") != "S256" ||
			link.Query().Has("client_secret") {
			t.Fatal("incorrect public client parameters")
		}
		team.challenge.Store(link.Query().Get("code_challenge"))
		return conn, link
	}
	finish := func(team *tenant, conn Connection, link *url.URL) Connection {
		t.Helper()
		query := url.Values{"state": {link.Query().Get("state")}, "code": {"fixture-code-" + team.request.Recipient.WorkspaceID}}
		callback := func(issuer []string, want int) {
			t.Helper()
			query["iss"] = issuer
			response, err := team.client.HTTP.Get(provider.RedirectURI + "?" + query.Encode())
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			_, _ = io.Copy(io.Discard, response.Body)
			if response.StatusCode != want {
				t.Fatalf("issuer callback status = %d, wanted %d", response.StatusCode, want)
			}
		}
		callback(nil, http.StatusBadRequest)
		callback([]string{oauth.MondayStaticIssuer}, http.StatusBadRequest)
		callback([]string{oauth.MondayMCPIssuer, oauth.MondayMCPIssuer}, http.StatusBadRequest)
		if team.exchanges.Load() != 0 {
			t.Fatal("invalid callback reached exchange")
		}
		callback([]string{oauth.MondayMCPIssuer}, http.StatusOK)
		connected, err := team.client.Connection(ctx, conn.ID, team.request.Recipient)
		if err != nil || connected.Status != "connected" || team.exchanges.Load() != 1 {
			t.Fatalf("fresh post-approval consent did not connect: %v", err)
		}
		return connected
	}
	read := func(team *tenant, conn Connection, arguments, invocation string, want bool) {
		t.Helper()
		before := team.reads.Load()
		input := InvokeRequest{Recipient: team.request.Recipient, ContractSHA256: team.request.ContractSHA256, GrantRevision: conn.GrantRevision,
			InvocationID: invocation, Operation: mondayMCPQualificationOperation, Arguments: json.RawMessage(arguments)}
		result, err := team.client.Invoke(ctx, conn.ID, input)
		if want {
			if err != nil || result.Status != "succeeded" || team.reads.Load() != before+1 {
				t.Fatalf("authorized read failed: %v", err)
			}
			body, err := json.Marshal(result)
			if err != nil || !bytes.Contains(body, []byte("Planning board")) ||
				!bytes.Contains(body, []byte("Status")) || !bytes.Contains(body, []byte("To do")) ||
				bytes.Contains(body, []byte(`"id":"`+team.board+`"`)) ||
				bytes.Contains(body, []byte(team.request.Recipient.WorkspaceID)) ||
				bytes.Contains(body, []byte("provider_request_id")) {
				t.Fatal("public result lost authorized labels or disclosed an internal coordinate")
			}
		} else if err == nil || team.reads.Load() != before {
			t.Fatal("unauthorized read reached provider")
		}
	}

	first.approved.Store(true)
	firstConn, firstLink := start(first)
	firstConn = finish(first, firstConn, firstLink)
	read(first, firstConn, `{}`, "a-before-revocation", true)

	waiting, blockedLink := start(second)
	if _, err := second.client.Complete(ctx, waiting.ID, second.request.Recipient); err == nil || second.exchanges.Load() != 0 {
		t.Fatal("pending tenant approval exchanged a credential")
	}
	read(second, waiting, `{}`, "b-pending", false)
	if _, err := second.client.Connection(ctx, firstConn.ID, first.request.Recipient); err == nil {
		t.Fatal("foreign tenant accessed the first installation's binding")
	}
	second.approved.Store(true)
	secondConn, secondLink := start(second)
	if blockedLink.Query().Get("state") == secondLink.Query().Get("state") {
		t.Fatal("tenant approval reused the old authorization request")
	}
	secondConn = finish(second, secondConn, secondLink)
	read(second, secondConn, `{"board_id":123}`, "b-foreign-board", false)
	read(second, secondConn, `{}`, "b-before-revocation", true)

	first.revoked.Store(true)
	read(first, firstConn, `{}`, "a-cached-before-refresh", true)
	if _, err := first.client.Refresh(ctx, firstConn.ID, first.request.Recipient); err == nil ||
		strings.Contains(err.Error(), "fixture provider detail") || first.refreshes.Load() != 1 {
		t.Fatalf("refresh should observe the tenant revocation without leaking its details: %v", err)
	}
	disconnected, err := first.client.Connection(ctx, firstConn.ID, first.request.Recipient)
	if err != nil || disconnected.Status != "disconnected" || disconnected.GrantRevision != firstConn.GrantRevision+1 {
		t.Fatalf("denied refresh did not fence the broker credential: %v", err)
	}
	read(first, firstConn, `{}`, "a-after-revocation", false)
	state, err := f.vault.View()
	if err != nil {
		t.Fatal(err)
	}
	cleared := state.Connections[firstConn.ID]
	if cleared.Binding.Enabled || cleared.Token.AccessToken != "" || cleared.Token.RefreshToken != "" ||
		state.Connections[secondConn.ID].Token.AccessToken == "" {
		t.Fatal("revoked binding was retained or the independent grant was cleared")
	}
	if _, err := second.client.Refresh(ctx, secondConn.ID, second.request.Recipient); err != nil {
		t.Fatalf("unrelated tenant could not renew: %v", err)
	}
	read(second, secondConn, `{}`, "b-after-a-revocation", true)
	result, err := second.client.DisconnectProvider(ctx, secondConn.ID, second.request.Recipient)
	if err != nil || result.Connection.Status != "disconnected" || result.ProviderRevocation != RevocationUnsupported {
		t.Fatalf("broker advertised an unsupported provider revocation: %v", err)
	}
	read(second, secondConn, `{}`, "b-after-local-disconnect", false)
	state, err = f.vault.View()
	if err != nil {
		t.Fatal(err)
	}
	audit, err := json.Marshal(state.Invocations)
	if err != nil || bytes.Contains(audit, []byte("board_id")) || bytes.Contains(audit, []byte("tenant-a")) ||
		bytes.Contains(audit, []byte("tenant-b")) || bytes.Contains(audit, []byte("Planning board")) {
		t.Fatal("invocation audit disclosed board contents or host coordinates")
	}
	if f.wire.leaked.Load() {
		t.Fatal("provider credential reached host-facing traffic")
	}
}
