//go:build darwin || linux

package central

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

func TestGoogleReadQualificationLifecycle(t *testing.T) {
	for _, test := range []struct {
		catalogID, providerID, operation, endpoint, remote, arguments, result string
		scopes                                                                []string
	}{
		{"gmail-mcp", oauth.GoogleGmailMCPProvider, "outreach.gmail_mcp.threads.search",
			providers.GoogleGmailMCPEndpoint, "search_threads", `{"query":"subject:fixture"}`, `{"threads":[]}`,
			[]string{oauth.GoogleGmailMCPReadOnlyScope}},
		{"google-calendar-mcp", oauth.GoogleCalendarMCPProvider, "files.google_calendar_mcp.calendars.list",
			providers.GoogleCalendarMCPEndpoint, "list_calendars", `{}`, `{"calendars":[]}`,
			[]string{oauth.GoogleCalendarListScope, oauth.GoogleCalendarEventsReadOnlyScope}},
		{"google-sheets-mcp", oauth.GoogleSheetsMCPProvider, "files.google_sheets_mcp.values.get",
			"https://sheetsmcp.googleapis.com/mcp/v1self", "get_values", `{"spreadsheet_id":"fixture_sheet","range":"A1"}`, `{"range":"A1","values":[["fixture"]]}`,
			[]string{oauth.GoogleSheetsMCPReadOnlyScope}},
		{"google-tasks-mcp", oauth.GoogleTasksMCPProvider, "files.google_tasks_mcp.task_lists.list",
			"https://tasksmcp.googleapis.com/mcp/v1self", "list_task_lists", `{}`, `{"taskLists":[]}`,
			[]string{oauth.GoogleTasksMCPReadOnlyScope}},
		{"google-analytics", "google_analytics", "ads.google_analytics.metadata.get",
			"https://analyticsdata.googleapis.com/v1beta/properties/0/metadata", "", `{"property_id":"0"}`, `{"name":"properties/0/metadata","metrics":[]}`,
			[]string{providers.GoogleAnalyticsReadScope}},
	} {
		t.Run(test.catalogID, func(t *testing.T) {
			f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
				secret := filepath.Join(root, "read-app-secret")
				if err := os.WriteFile(secret, []byte("synthetic-read-app-secret"), 0600); err != nil {
					t.Fatal(err)
				}
				return oauth.Provider{ID: test.providerID, AppID: "read-app", ClientID: "read-client", SecretFile: secret,
					AuthorizationURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
					RedirectURI: base + "/v1/oauth/" + test.providerID + "/callback", PKCE: true, Scopes: test.scopes}
			})
			ctx := context.Background()
			rule := f.rule
			rule.ID, rule.CatalogID, rule.Revision = "fixture-read-trial", test.catalogID, 2
			rule.ExpiresAt = f.now().Add(time.Minute)
			if _, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, test.catalogID); err == nil {
				t.Fatal("a provider registration alone gave access to a private trial")
			}

			provider := f.config.Auth.Providers[test.providerID]
			scope := strings.Join(test.scopes, " ")
			var exchanges, reads atomic.Int32
			f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != provider.TokenURL || req.Method != http.MethodPost || req.ParseForm() != nil ||
					req.Form.Get("client_id") != provider.ClientID || req.Form.Get("client_secret") != "synthetic-read-app-secret" ||
					req.Form.Get("grant_type") != "authorization_code" || req.Form.Get("code") != "fixture-code" ||
					req.Form.Get("code_verifier") == "" || req.Form.Get("redirect_uri") != provider.RedirectURI {
					return nil, fmt.Errorf("unexpected OAuth exchange")
				}
				exchanges.Add(1)
				return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"access_token":"SYNTHETIC-ACCESS","refresh_token":"SYNTHETIC-REFRESH","expires_in":3600,"token_type":"Bearer","scope":%q}`, scope)), nil
			})}
			runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != test.endpoint || req.Header.Get("Authorization") != "Bearer SYNTHETIC-ACCESS" {
					return nil, fmt.Errorf("unexpected destination or credential")
				}
				if test.remote == "" && req.Method == http.MethodGet {
					reads.Add(1)
					return googleQualificationResponse(req, http.StatusOK, test.result), nil
				}
				if test.remote == "" || req.Method != http.MethodPost {
					return nil, fmt.Errorf("unexpected request method")
				}
				var message struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Params struct {
						Name string `json:"name"`
					} `json:"params"`
				}
				if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
					return nil, err
				}
				var result string
				switch message.Method {
				case "initialize":
					result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}}}`
				case "notifications/initialized":
					return googleQualificationResponse(req, http.StatusAccepted, ""), nil
				case "tools/call":
					if message.Params.Name != test.remote {
						return nil, fmt.Errorf("unexpected remote operation")
					}
					reads.Add(1)
					result = fmt.Sprintf(`{"structuredContent":%s}`, test.result)
				default:
					return nil, fmt.Errorf("unexpected MCP method")
				}
				return googleQualificationResponse(req, http.StatusOK, fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, message.ID, result)), nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, nil, f.config.Auth.Providers)...)
			f.config.Executor = runtime
			f.config.Qualifications = []QualificationAdmission{rule}
			if _, err := prepareQualifications(nil, f.config.Qualifications, registry, nil, runtime, f.now()); err == nil {
				t.Fatal("trial configured without an OAuth provider registration")
			}
			broaderProvider := provider
			broaderProvider.Scopes = append(slices.Clone(provider.Scopes), "https://www.googleapis.com/auth/analytics.edit")
			if _, err := prepareQualifications(nil, f.config.Qualifications, registry, map[string]oauth.Provider{provider.ID: broaderProvider}, runtime, f.now()); err == nil {
				t.Fatal("trial configured with excess provider scopes")
			}
			publicRegistry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, map[string]bool{test.catalogID: true}, f.config.Auth.Providers)...)
			if _, err := prepareQualifications(nil, f.config.Qualifications, publicRegistry, f.config.Auth.Providers, runtime, f.now()); err == nil {
				t.Fatal("trial configured over public availability")
			}
			before := registry.Snapshot(f.now())
			f.replace(t, &f.rule, registry)
			after := registry.Snapshot(f.now())
			if !bytes.Equal(before.Payload, after.Payload) || before.Signature != after.Signature {
				t.Fatal("private access affected the public snapshot")
			}
			public, _ := registry.Lookup(test.catalogID)
			if public.Item.Available {
				t.Fatal("private connector appeared in public discovery")
			}
			catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, test.catalogID)
			if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 || !catalog.Connectors[0].Item.Available {
				t.Fatalf("invalid signed private catalog: %v", err)
			}
			descriptor := catalog.Connectors[0]
			wrong := Recipient{WorkspaceID: rule.Recipient.WorkspaceID, SubjectID: "another-subject"}
			if _, err := f.client.QualificationCatalogFor(ctx, wrong, test.catalogID); err == nil {
				t.Fatal("a different subject received a private envelope")
			}
			unregistered, err := auth.NewIdentity("unregistered-host", "Unregistered fixture host")
			if err != nil {
				t.Fatal(err)
			}
			other := &Client{Origin: f.client.Origin, Identity: unregistered, TrustKeys: f.client.TrustKeys, HTTP: f.client.HTTP}
			unregisteredRule := rule
			unregisteredRule.InstallationID = unregistered.ID()
			f.config.Qualifications = []QualificationAdmission{unregisteredRule}
			f.replace(t, &f.rule, registry)
			_, err = other.QualificationCatalogFor(ctx, rule.Recipient, test.catalogID)
			var remote *RemoteError
			if !errors.As(err, &remote) || remote.Status != http.StatusUnauthorized || remote.Code != "invalid_installation_signature" {
				t.Fatalf("expected registration gate before issuing a private envelope: %v", err)
			}
			f.config.Qualifications = []QualificationAdmission{rule}
			f.replace(t, &f.rule, registry)

			var envelope SignedCatalog
			if err := f.client.call(ctx, http.MethodPost, "/v1/registry/qualification",
				qualificationRequest{Recipient: rule.Recipient, CatalogID: test.catalogID}, &envelope, true); err != nil {
				t.Fatal(err)
			}
			mutated := qualificationResign(t, f, envelope, func(c *Catalog) {
				d := &c.Connectors[0]
				op := &d.Operations[0]
				d.Item.ReadTools = slices.DeleteFunc(d.Item.ReadTools, func(name string) bool { return name == op.Name })
				d.Item.AgentTools = []string{op.Name}
				op.Risk = domain.RiskPublish
				d.ContractSHA256 = ComputeContract(*d)
				if err := validateDescriptors(c.Connectors); err != nil {
					t.Fatalf("the signed fixture must pass ordinary catalog validation: %v", err)
				}
			})
			untrusted := qualificationSDKClient(f, func(*http.Request) SignedCatalog { return mutated })
			if _, err := untrusted.QualificationCatalogFor(ctx, rule.Recipient, test.catalogID); err == nil {
				t.Fatal("the client accepted a signed write-capable trial")
			}

			request := CreateRequest{CatalogID: test.catalogID, ContractSHA256: descriptor.ContractSHA256,
				Recipient: rule.Recipient, Operations: []string{"outreach.gmail.drafts.create"}, QualificationID: rule.ID}
			if _, err := f.client.Create(ctx, request); err == nil {
				t.Fatal("a write operation reached OAuth")
			}
			request.Operations = []string{test.operation}
			wrongRequest := request
			wrongRequest.Recipient = wrong
			if _, err := f.client.Create(ctx, wrongRequest); err == nil {
				t.Fatal("a different subject created a private grant")
			}
			pending, err := f.client.Create(ctx, request)
			if err != nil || pending.Status != "pending" {
				t.Fatalf("qualified OAuth did not start: %v", err)
			}
			f.approveProvider(t, pending, provider, scope)
			connection, err := f.client.Connection(ctx, pending.ID, rule.Recipient)
			if err != nil || connection.Status != "connected" || connection.QualificationID != rule.ID || exchanges.Load() != 1 {
				t.Fatalf("qualified OAuth did not connect: %v", err)
			}
			invoke := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: descriptor.ContractSHA256,
				GrantRevision: connection.GrantRevision, InvocationID: "fixture-read", Operation: test.operation, Arguments: json.RawMessage(test.arguments)}
			result, err := f.client.Invoke(ctx, connection.ID, invoke)
			if err != nil || result.Status != "succeeded" || !result.ResultAvailable || reads.Load() != 1 {
				t.Fatalf("qualified read did not complete: %v %s", err, result.Status)
			}
			f.clock.Store(rule.ExpiresAt.Add(time.Second).UnixNano())
			invoke.InvocationID = "fixture-expired-read"
			if _, err := f.client.Invoke(ctx, connection.ID, invoke); err == nil || reads.Load() != 1 {
				t.Fatal("a read reached the provider after expiry")
			}
			disconnected, err := f.client.Disconnect(ctx, connection.ID, rule.Recipient)
			if err != nil || disconnected.Status != "disconnected" {
				t.Fatalf("expired grant could not be cleaned up: %v", err)
			}
		})
	}
}

func TestGoogleReadQualificationRequiresSeparateOAuthIdentity(t *testing.T) {
	for _, test := range []struct {
		catalogID, providerID, legacyID string
		scopes                          []string
	}{
		{"gmail-mcp", oauth.GoogleGmailMCPProvider, "gmail", []string{oauth.GoogleGmailMCPReadOnlyScope}},
		{"google-calendar-mcp", oauth.GoogleCalendarMCPProvider, "google_calendar",
			[]string{oauth.GoogleCalendarEventsReadOnlyScope, oauth.GoogleCalendarListScope}},
	} {
		t.Run(test.catalogID, func(t *testing.T) {
			p := oauth.Provider{ID: test.providerID, AppID: "read-app", ClientID: "read-client", PKCE: true, Scopes: test.scopes}
			legacy := oauth.Provider{ID: test.legacyID, AppID: "legacy-app", ClientID: "legacy-client"}
			providers := map[string]oauth.Provider{test.providerID: p, test.legacyID: legacy}
			if !qualificationProviderAllowed(test.catalogID, providers) {
				t.Fatal("separate OAuth identity was rejected")
			}
			for _, collision := range []oauth.Provider{
				{ID: test.legacyID, AppID: p.AppID, ClientID: legacy.ClientID},
				{ID: test.legacyID, AppID: legacy.AppID, ClientID: p.ClientID},
			} {
				providers[test.legacyID] = collision
				if qualificationProviderAllowed(test.catalogID, providers) {
					t.Fatal("sharing either identity component with the legacy provider was accepted")
				}
			}
		})
	}
}

func googleQualificationResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: req}
}
