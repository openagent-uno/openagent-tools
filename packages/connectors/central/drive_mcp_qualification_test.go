//go:build darwin || linux

package central

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

func TestDriveMCPQualificationPrivateReadLifecycle(t *testing.T) {
	const drive = driveMCPQualificationCatalogID
	const read = "files.google_drive_mcp.files.get"
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		secret := filepath.Join(root, "drive-fixture-secret")
		if err := os.WriteFile(secret, []byte("synthetic-drive-app-secret"), 0600); err != nil {
			t.Fatal(err)
		}
		return oauth.Provider{ID: oauth.GoogleDriveMCPProvider, AppID: "fixture-drive-app", ClientID: "fixture-drive-client",
			SecretFile: secret, AuthorizationURL: "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL: "https://oauth2.googleapis.com/token", RedirectURI: base + "/v1/oauth/google_drive_mcp/callback",
			PKCE: true, Scopes: []string{oauth.GoogleDriveMCPReadOnlyScope}}
	})
	provider := f.config.Auth.Providers[oauth.GoogleDriveMCPProvider]
	var exchanges, reads atomic.Int32
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != provider.TokenURL || req.Method != http.MethodPost || req.ParseForm() != nil ||
			req.Form.Get("client_id") != provider.ClientID || req.Form.Get("client_secret") != "synthetic-drive-app-secret" ||
			req.Form.Get("grant_type") != "authorization_code" || req.Form.Get("code") != "fixture-code" ||
			req.Form.Get("code_verifier") == "" || req.Form.Get("redirect_uri") != provider.RedirectURI {
			return nil, fmt.Errorf("unexpected synthetic OAuth request")
		}
		exchanges.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Request: req, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"access_token":"CENTRAL-ACCESS-1","refresh_token":"CENTRAL-REFRESH-1","token_type":"Bearer","expires_in":3600,"scope":"https://www.googleapis.com/auth/drive.metadata.readonly"}`))}, nil
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != providers.GoogleDriveMCPEndpoint || req.Method != http.MethodPost ||
			req.Header.Get("Authorization") != "Bearer CENTRAL-ACCESS-1" {
			return nil, fmt.Errorf("unexpected synthetic MCP destination")
		}
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
			return nil, err
		}
		reply := &http.Response{StatusCode: http.StatusOK, Request: req, Header: http.Header{"Content-Type": {"application/json"}}}
		var result string
		switch message.Method {
		case "initialize":
			reply.Header.Set("MCP-Session-Id", "drive-fixture-session")
			result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
		case "notifications/initialized":
			reply.StatusCode = http.StatusAccepted
			reply.Body = io.NopCloser(strings.NewReader(""))
			return reply, nil
		case "tools/call":
			args := message.Params.Arguments
			if req.Header.Get("MCP-Session-Id") != "drive-fixture-session" || message.Params.Name != "get_file_metadata" ||
				args["fileId"] != "fixture_file" || args["excludeContentSnippets"] != true {
				return nil, fmt.Errorf("unexpected synthetic tool request")
			}
			reads.Add(1)
			result = `{"structuredContent":{"id":"fixture_file","title":"Fixture metadata","contentSnippet":"private fixture content"}}`
		default:
			return nil, fmt.Errorf("unexpected synthetic MCP method")
		}
		reply.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, message.ID, result)))
		return reply, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	publicIDs := []string{"coingecko", "context7", "exa", "firecrawl", "parallel-search"}
	qualified := map[string]bool{}
	for _, id := range publicIDs {
		qualified[id] = true
	}
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, qualified, f.config.Auth.Providers)...)
	f.config.Executor = runtime
	rule := f.rule
	rule.ID, rule.CatalogID, rule.Revision = "drive-fixture", drive, 2
	rule.ExpiresAt = f.now().Add(30 * time.Second)
	f.config.Qualifications = []QualificationAdmission{rule}
	before := registry.Snapshot(f.now())
	f.replace(t, &f.rule, registry)

	ctx := context.Background()
	public, err := f.client.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var available []string
	for _, d := range public.Connectors {
		if d.Item.Available {
			available = append(available, d.Item.ID)
		}
	}
	slices.Sort(available)
	if public.Qualification != nil || !slices.Equal(available, publicIDs) {
		t.Fatalf("unexpected public availability: %v", available)
	}
	gmail, err := f.client.QualificationCatalog(ctx, rule.Recipient)
	if err != nil || gmail.Qualification == nil || gmail.Qualification.ID != f.rule.ID {
		t.Fatalf("legacy Gmail request stopped working: %v", err)
	}
	private, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, drive)
	if err != nil || private.Qualification == nil || *private.Qualification != rule ||
		len(private.Connectors) != 1 || private.ExpiresAt != rule.ExpiresAt {
		t.Fatalf("private Drive catalog not bound to the selected trial: %v", err)
	}
	after := registry.Snapshot(f.now())
	if !bytes.Equal(before.Payload, after.Payload) || before.Signature != after.Signature {
		t.Fatal("private Drive trial changed the public view")
	}
	descriptor := private.Connectors[0]
	var signed SignedCatalog
	if err := f.client.call(ctx, http.MethodPost, "/v1/registry/qualification",
		qualificationRequest{Recipient: rule.Recipient, CatalogID: drive}, &signed, true); err != nil {
		t.Fatal(err)
	}
	broader := qualificationResign(t, f, signed, func(c *Catalog) {
		c.Connectors[0].Operations[0].RequiredScopes = []string{"https://www.googleapis.com/auth/drive"}
		c.Connectors[0].ContractSHA256 = ComputeContract(c.Connectors[0])
	})
	invalid := qualificationSDKClient(f, func(*http.Request) SignedCatalog { return broader })
	if _, err := invalid.QualificationCatalogFor(ctx, rule.Recipient, drive); err == nil {
		t.Fatal("the Go client accepted a signed descriptor with broader scope")
	}
	if public, err := f.client.Catalog(ctx); err != nil || public.Revision != registry.revision {
		t.Fatalf("the private revision affected the cached public catalog: %v", err)
	}
	request := CreateRequest{CatalogID: drive, ContractSHA256: descriptor.ContractSHA256,
		Recipient: rule.Recipient, Operations: []string{read}, QualificationID: rule.ID}
	for _, wrong := range []Recipient{{"workspace", "other-owner"}, {"other-workspace", "owner"}} {
		if _, err := f.client.QualificationCatalogFor(ctx, wrong, drive); err == nil {
			t.Fatal("another recipient saw the private catalog")
		}
		changed := request
		changed.Recipient = wrong
		if _, err := f.client.Create(ctx, changed); err == nil {
			t.Fatal("another recipient created a private binding")
		}
	}
	identity, err := auth.NewIdentity("other-host", "Unrelated qualification fixture host")
	if err != nil {
		t.Fatal(err)
	}
	other := &Client{Origin: f.client.Origin, Identity: identity, TrustKeys: f.client.TrustKeys, HTTP: f.client.HTTP}
	if err := other.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := other.QualificationCatalogFor(ctx, rule.Recipient, drive); err == nil {
		t.Fatal("another installation saw the private catalog")
	}
	if _, err := other.Create(ctx, request); err == nil {
		t.Fatal("another installation created the private binding")
	}
	for _, changed := range []CreateRequest{
		{CatalogID: drive, ContractSHA256: descriptor.ContractSHA256, Recipient: rule.Recipient, Operations: []string{read}},
		{CatalogID: drive, ContractSHA256: descriptor.ContractSHA256, Recipient: rule.Recipient, Operations: []string{read}, QualificationID: f.rule.ID},
		{CatalogID: drive, ContractSHA256: strings.Repeat("a", 64), Recipient: rule.Recipient, Operations: []string{read}, QualificationID: rule.ID},
		{CatalogID: drive, ContractSHA256: descriptor.ContractSHA256, Recipient: rule.Recipient, Operations: []string{"outreach.gmail.drafts.create"}, QualificationID: rule.ID},
	} {
		if _, err := f.client.Create(ctx, changed); err == nil {
			t.Fatal("an unqualified contract or operation started OAuth")
		}
	}
	pending, err := f.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" || pending.QualificationID != rule.ID {
		t.Fatalf("qualified OAuth creation failed: %v", err)
	}
	f.approveProvider(t, pending, provider, oauth.GoogleDriveMCPReadOnlyScope)
	connection, err := f.client.Connection(ctx, pending.ID, rule.Recipient)
	if err != nil || connection.Status != "connected" || !slices.Equal(connection.Operations, []string{read}) || exchanges.Load() != 1 {
		t.Fatalf("OAuth did not land as a read-only grant: %v", err)
	}
	invoke := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256, GrantRevision: connection.GrantRevision,
		InvocationID: "fixture-drive-metadata", Operation: read, Arguments: json.RawMessage(`{"file_id":"fixture_file"}`)}
	result, err := f.client.Invoke(ctx, connection.ID, invoke)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || reads.Load() != 1 {
		t.Fatalf("qualified Drive MCP read failed: %v", err)
	}
	if data, _ := json.Marshal(result); !bytes.Contains(data, []byte("Fixture metadata")) || bytes.Contains(data, []byte("private fixture content")) {
		t.Fatal("the response exceeded the admitted metadata projection")
	}
	f.clock.Store(rule.ExpiresAt.Add(time.Second).UnixNano())
	if _, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, drive); err == nil {
		t.Fatal("expired trial remained discoverable")
	}
	invoke.InvocationID = "expired-drive-read"
	if _, err := f.client.Invoke(ctx, connection.ID, invoke); err == nil || reads.Load() != 1 {
		t.Fatal("expiry allowed another provider read")
	}
	if _, err := f.client.QualificationCatalog(ctx, rule.Recipient); err != nil {
		t.Fatalf("the expired Drive trial affected Gmail: %v", err)
	}
	disconnected, err := f.client.Disconnect(ctx, connection.ID, rule.Recipient)
	if err != nil || disconnected.Status != "disconnected" {
		t.Fatalf("the owner could not clean up the expired binding: %v", err)
	}
	f.assertPrivate(t)
}

func TestDriveMCPQualificationRejectsDuplicateRulesAndSharedOAuthIdentity(t *testing.T) {
	f := newQualificationFixture(t)
	rule := f.rule
	rule.ID, rule.CatalogID = "drive-fixture", driveMCPQualificationCatalogID
	config := f.config
	config.GmailQualification = &f.rule
	provider := oauth.Provider{ID: oauth.GoogleDriveMCPProvider, AppID: "drive-mcp-app", ClientID: "drive-mcp-client",
		PKCE: true, Scopes: []string{oauth.GoogleDriveMCPReadOnlyScope}}
	f.config.Auth.Providers[provider.ID] = provider
	f.config.Auth.Providers["google_drive"] = oauth.Provider{ID: "google_drive", AppID: "legacy-app", ClientID: "legacy-client"}
	config.Qualifications = []QualificationAdmission{rule}
	if _, err := NewServer(config); err != nil {
		t.Fatal(err)
	}
	public, _ := config.Registry.Lookup(driveMCPQualificationCatalogID)
	public.Item.Available = true
	conflict := config
	conflict.GmailQualification = nil
	conflict.Registry = fixtureRegistry(t, f.key, 9, public)
	if _, err := NewServer(conflict); err == nil {
		t.Fatal("a private-only Drive trial was configured alongside public access")
	}
	for _, change := range []func(*Config, *oauth.Provider){
		func(c *Config, _ *oauth.Provider) { c.Qualifications[0].ID = f.rule.ID },
		func(c *Config, _ *oauth.Provider) { c.Qualifications = append(c.Qualifications, c.Qualifications[0]) },
		func(_ *Config, p *oauth.Provider) { p.ClientID = "legacy-client" },
		func(_ *Config, p *oauth.Provider) { p.AppID = "legacy-app" },
		func(_ *Config, p *oauth.Provider) { p.Scopes = []string{"https://www.googleapis.com/auth/drive"} },
	} {
		changed := config
		changed.Qualifications = []QualificationAdmission{rule}
		p := provider
		change(&changed, &p)
		f.config.Auth.Providers[p.ID] = p
		if _, err := NewServer(changed); err == nil {
			t.Fatal("ambiguous rule or incompatible provider registration was accepted")
		}
	}
}
