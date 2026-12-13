package central

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestMondayMCPQualificationPinsOwnerGrantAndBoard(t *testing.T) {
	t.Run("DCR", func(t *testing.T) { testMondayQualification(t, false) })
	t.Run("static", func(t *testing.T) { testMondayQualification(t, true) })
}

func testMondayQualification(t *testing.T, staticApp bool) {
	t.Helper()
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		secret := filepath.Join(root, "monday-fixture-secret")
		if err := os.WriteFile(secret, []byte("synthetic-monday-secret"), 0600); err != nil {
			t.Fatal(err)
		}
		provider := oauth.Provider{ID: oauth.MondayMCPProvider, AppID: "monday-fixture-app", ClientID: "monday-fixture-client",
			SecretFile: secret, TokenEndpointAuthMethod: "client_secret_post", PKCE: true,
			AuthorizationURL: "https://auth.monday.com/oauth2/authorize", TokenURL: "https://auth.monday.com/oauth_ms/oauth/token",
			RedirectURI: base + "/v1/oauth/monday_mcp/callback", Resource: oauth.MondayMCPResource, Scopes: []string{oauth.MondayMCPReadScope}}
		if staticApp {
			provider.MCPAppMode, provider.Resource = oauth.MondayStaticAppMode, ""
			provider.RevocationURL = oauth.MondayStaticRevocationURL
			provider.RevocationEndpointAuthMethod = "client_secret_post"
		}
		return provider
	})
	ctx := t.Context()
	provider := f.config.Auth.Providers[oauth.MondayMCPProvider]
	var exchanges, reads, revocations atomic.Int32
	var wider atomic.Bool
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == oauth.MondayStaticRevocationURL {
			var body map[string]string
			if !staticApp || req.Method != http.MethodPost || req.Header.Get("Content-Type") != "application/json" ||
				req.Header.Get("Authorization") != "" || json.NewDecoder(req.Body).Decode(&body) != nil ||
				!reflect.DeepEqual(body, map[string]string{"token": "FIXTURE-MONDAY-REFRESH",
					"token_type_hint": "refresh_token", "client_id": provider.ClientID, "client_secret": "synthetic-monday-secret"}) {
				return nil, fmt.Errorf("unexpected static whole-grant revocation")
			}
			vault, err := f.vault.View()
			closed := false
			if err == nil {
				for _, connection := range vault.Connections {
					if connection.Binding.Provider == provider.ID && connection.Public.Status == "disconnected" &&
						!connection.Binding.Enabled && connection.Token.AccessToken == "" && connection.Token.RefreshToken == "" {
						closed = true
					}
				}
			}
			if !closed {
				return nil, fmt.Errorf("provider revocation ran before local disconnection")
			}
			revocations.Add(1)
			return googleQualificationResponse(req, http.StatusOK, `{"success":true}`), nil
		}
		if req.URL.String() != provider.TokenURL || req.Method != http.MethodPost || req.Header.Get("Authorization") != "" ||
			req.ParseForm() != nil || req.PostForm.Get("client_id") != provider.ClientID ||
			req.PostForm.Get("client_secret") != "synthetic-monday-secret" || req.PostForm.Get("resource") != provider.Resource ||
			req.PostForm.Has("resource") != !staticApp ||
			req.PostForm.Get("grant_type") != "authorization_code" || req.PostForm.Get("code") != "fixture-code" ||
			req.PostForm.Get("redirect_uri") != provider.RedirectURI || len(req.PostForm.Get("code_verifier")) != 43 {
			return nil, fmt.Errorf("unexpected synthetic public-resource exchange")
		}
		exchanges.Add(1)
		scope := oauth.MondayMCPReadScope
		if wider.Load() {
			scope += " boards:write"
		}
		return googleQualificationResponse(req, http.StatusOK,
			fmt.Sprintf(`{"access_token":"FIXTURE-MONDAY-ACCESS","refresh_token":"FIXTURE-MONDAY-REFRESH","token_type":"Bearer","expires_in":3600,"scope":%q}`, scope)), nil
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != oauth.MondayMCPResource || req.Method != http.MethodPost ||
			req.Header.Get("Authorization") != "Bearer FIXTURE-MONDAY-ACCESS" {
			return nil, fmt.Errorf("unexpected authenticated MCP route")
		}
		var rpc struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Tool      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(req.Body).Decode(&rpc); err != nil {
			return nil, err
		}
		var result string
		switch rpc.Method {
		case "initialize":
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
		case "notifications/initialized":
			return googleQualificationResponse(req, http.StatusAccepted, ""), nil
		case "tools/call":
			if rpc.Params.Tool != "get_board_info" ||
				string(rpc.Params.Arguments) != `{"boardId":123,"filters":{"columns":{"only":true}}}` {
				return nil, fmt.Errorf("unreviewed board tool reached provider")
			}
			reads.Add(1)
			result = `{"structuredContent":{"board":{"id":"123","name":"Synthetic board","columns":[],"groups":[],"owners":[{"name":"omitted owner"}]}}}`
		default:
			return nil, fmt.Errorf("unexpected MCP method")
		}
		return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, rpc.ID, result)), nil
	})})
	if err != nil {
		t.Fatal(err)
	}

	if staticApp {
		configured := f.config.Auth.Providers
		unconfigured := maps.Clone(configured)
		delete(unconfigured, oauth.MondayMCPProvider)
		qualified := map[string]bool{mondayMCPQualificationCatalogID: true}
		fromPrivateSetup, err := json.Marshal(BuildDescriptors(runtime, qualified, configured))
		if err != nil {
			t.Fatal(err)
		}
		publicBaseline, err := json.Marshal(BuildDescriptors(runtime, qualified, unconfigured))
		if err != nil || !bytes.Equal(fromPrivateSetup, publicBaseline) {
			t.Fatal("static app changed the public descriptor payload")
		}
	}
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, nil, f.config.Auth.Providers)...)
	f.config.Executor = runtime
	f.replace(t, &f.rule, registry)
	original, err := f.client.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "monday-fixture", mondayMCPQualificationCatalogID, "123"
	if _, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID); err == nil {
		t.Fatal("registration without a private admission returned a catalog")
	}
	f.config.Qualifications = []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	public, err := f.client.Catalog(ctx)
	if err != nil || !reflect.DeepEqual(original.Connectors, public.Connectors) {
		t.Fatal("qualifying Monday changed public descriptors")
	}
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 {
		t.Fatalf("invalid signed Monday trial: %v", err)
	}
	descriptor := catalog.Connectors[0]
	if !slices.Equal(descriptor.Item.ReadTools, []string{mondayMCPQualificationOperation}) || len(descriptor.Item.AgentTools) != 0 {
		t.Fatal("Monday trial exposes more than one read")
	}
	otherRecipient := Recipient{WorkspaceID: rule.Recipient.WorkspaceID, SubjectID: "other"}
	if _, err := f.client.QualificationCatalogFor(ctx, otherRecipient, rule.CatalogID); err == nil {
		t.Fatal("a different recipient obtained the qualification")
	}
	request := CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient, QualificationID: rule.ID,
		ContractSHA256: descriptor.ContractSHA256, Operations: []string{mondayMCPQualificationOperation}}
	foreign := request
	foreign.Recipient = otherRecipient
	if _, err := f.client.Create(ctx, foreign); err == nil {
		t.Fatal("a different recipient could initiate consent")
	}
	unqualified := request
	unqualified.QualificationID = ""
	if _, err := f.client.Create(ctx, unqualified); err == nil {
		t.Fatal("ordinary connection could initiate Monday consent")
	}
	anotherIdentity, err := auth.NewIdentity("fixture-other", "Fixture foreign installation")
	if err != nil {
		t.Fatal(err)
	}
	other := Client{Origin: f.client.Origin, HTTP: f.client.HTTP, Identity: anotherIdentity, TrustKeys: f.client.TrustKeys}
	if err := other.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Create(ctx, request); err == nil {
		t.Fatal("a different registered installation could initiate consent")
	}

	wider.Store(true)
	pending, err := f.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" || pending.QualificationID != rule.ID {
		t.Fatalf("qualified board OAuth did not begin: %v", err)
	}
	f.approveProvider(t, pending, provider, oauth.MondayMCPReadScope)
	if _, err := f.client.Complete(ctx, pending.ID, rule.Recipient); err == nil || reads.Load() != 0 || exchanges.Load() != 1 {
		t.Fatal("grant with write scope was retained or used")
	}
	wider.Store(false)
	pending, err = f.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" {
		t.Fatalf("exact-scope OAuth did not begin: %v", err)
	}
	f.approveProvider(t, pending, provider, oauth.MondayMCPReadScope)
	connected, err := f.client.Complete(ctx, pending.ID, rule.Recipient)
	if err != nil || connected.Status != "connected" || exchanges.Load() != 2 {
		t.Fatalf("exact-scope consent not completed: %v", err)
	}

	invocation := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256,
		GrantRevision: connected.GrantRevision, InvocationID: "fixture-monday-board", Operation: mondayMCPQualificationOperation}
	for _, arguments := range []string{`{"board_id":124}`, `{"board_id":"123"}`, `{"board_id":124,"board_id":123}`, `{"board_id":123,"include_items":true}`} {
		invocation.Arguments = json.RawMessage(arguments)
		if _, err := f.client.Invoke(ctx, connected.ID, invocation); err == nil || reads.Load() != 0 {
			t.Fatal("arguments outside the exact resource admission reached the provider")
		}
	}
	invocation.Arguments = json.RawMessage(`{"board_id":123}`)
	result, err := f.client.Invoke(ctx, connected.ID, invocation)
	body, _ := json.Marshal(result)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || reads.Load() != 1 ||
		!bytes.Contains(body, []byte("Synthetic board")) || bytes.Contains(body, []byte("omitted owner")) ||
		strings.Contains(string(body), "FIXTURE-MONDAY") {
		t.Fatalf("unexpected private metadata projection: %v", err)
	}
	f.clock.Store(rule.ExpiresAt.Add(time.Second).UnixNano())
	invocation.InvocationID = "expired-monday-read"
	if _, err := f.client.Invoke(ctx, connected.ID, invocation); err == nil || reads.Load() != 1 {
		t.Fatal("expired admission allowed another provider read")
	}
	if _, err := f.client.DisconnectProvider(ctx, connected.ID, otherRecipient); err == nil || revocations.Load() != 0 {
		t.Fatal("foreign recipient triggered a provider revocation")
	}
	want, calls := RevocationUnsupported, int32(0)
	if staticApp {
		want, calls = RevocationConfirmed, 1
	}
	for range 2 {
		disconnected, err := f.client.DisconnectProvider(ctx, connected.ID, rule.Recipient)
		if err != nil || disconnected.Connection.Status != "disconnected" ||
			disconnected.ProviderRevocation != want || revocations.Load() != calls {
			t.Fatalf("unexpected explicit provider disconnect: %v", err)
		}
	}
}

func TestMondayMCPQualificationResourceAdmissionIsCanonical(t *testing.T) {
	for _, id := range []string{"", "0", "-1", "01", "+1", "1.0", "9e2", "9007199254740992"} {
		if (QualificationAdmission{CatalogID: mondayMCPQualificationCatalogID, ResourceID: id}).validResource() {
			t.Fatal("accepted invalid numeric board admission")
		}
	}
	if (QualificationAdmission{CatalogID: "google-drive-mcp", ResourceID: "123"}).validResource() {
		t.Fatal("accepted unreviewed resource binding for a different qualification")
	}
}
