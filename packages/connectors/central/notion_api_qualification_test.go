//go:build darwin || linux

package central

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestNotionAPIQualificationReadsAndRevokesOnePage(t *testing.T) {
	const (
		operation = "files.notion_api.pages.get"
		pageID    = "12345678-aaaa-4bbb-8ccc-123456789012"
		otherPage = "12345678-aaaa-4bbb-8ccc-123456789013"
		access    = "CENTRAL-ACCESS-1"
	)
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.NotionAPIProvider, AppID: "fixture-notion-rest-app", ClientID: "fixture-notion-rest-client",
			SecretFile: filepath.Join(root, "app-secret"), TokenEndpointAuthMethod: "client_secret_basic",
			AuthorizationURL: oauth.NotionAPIOAuthAuthorize, TokenURL: oauth.NotionAPIOAuthToken,
			RedirectURI: base + "/v1/oauth/notion_api/callback", RevocationURL: oauth.NotionAPIOAuthRevoke,
			RevocationEndpointAuthMethod: "client_secret_basic",
		}
	})
	ctx := t.Context()
	var exchangeCalls, readCalls, revokeCalls atomic.Int32
	var wrongID atomic.Bool
	p := f.config.Auth.Providers[oauth.NotionAPIProvider]
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		id, secret, validBasic := req.BasicAuth()
		var body map[string]string
		if req.Method != http.MethodPost || !validBasic || id != p.ClientID || secret != "synthetic-app-secret" ||
			req.Header.Get("Notion-Version") != "2026-03-11" || req.Header.Get("Content-Type") != "application/json" ||
			json.NewDecoder(req.Body).Decode(&body) != nil {
			return nil, errors.New("unexpected confidential OAuth wire request")
		}
		switch req.URL.String() {
		case oauth.NotionAPIOAuthToken:
			if !reflect.DeepEqual(body, map[string]string{"grant_type": "authorization_code", "code": "fixture-code", "redirect_uri": p.RedirectURI}) {
				return nil, errors.New("unexpected authorization-code request")
			}
			exchangeCalls.Add(1)
			return googleQualificationResponse(req, http.StatusOK, `{"access_token":"CENTRAL-ACCESS-1","refresh_token":"CENTRAL-REFRESH-1","token_type":"bearer","workspace_id":"fixture-workspace"}`), nil
		case oauth.NotionAPIOAuthRevoke:
			if !reflect.DeepEqual(body, map[string]string{"token": access}) {
				return nil, errors.New("unexpected access-token revocation")
			}
			revokeCalls.Add(1)
			return googleQualificationResponse(req, http.StatusOK, `{"request_id":"fixture-revocation"}`), nil
		default:
			return nil, errors.New("unexpected OAuth destination")
		}
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != "https://api.notion.com/v1/pages/"+pageID+"?filter_properties=title" ||
			req.Header.Get("Notion-Version") != "2026-03-11" || req.Header.Get("Authorization") != "Bearer "+access {
			return nil, errors.New("page transport exceeded the admitted request")
		}
		readCalls.Add(1)
		id := pageID
		if wrongID.Load() {
			id = otherPage
		}
		reply := `{"object":"page","id":"` + id + `","properties":{"Project name":{"id":"title","type":"title","title":[{"type":"text","plain_text":"Sandbox "},{"type":"text","plain_text":"page"}]},"Private notes":{"type":"rich_text","rich_text":[{"plain_text":"NEVER_FORWARD"}]}},"parent":{"type":"workspace","workspace":true}}`
		return googleQualificationResponse(req, http.StatusOK, reply), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-notion-api", notionAPIQualificationCatalogID, pageID
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, map[string]bool{rule.CatalogID: true}, f.config.Auth.Providers)...)
	if public, found := registry.Lookup(rule.CatalogID); !found || public.Item.Available {
		t.Fatal("ordinary enrollment enabled the private Notion profile")
	}
	f.config.Executor, f.config.Qualifications = runtime, []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 || len(catalog.Connectors[0].Operations) != 1 {
		t.Fatalf("expected the signed one-page trial: %v", err)
	}
	request := CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient, QualificationID: rule.ID,
		ContractSHA256: catalog.Connectors[0].ContractSHA256, Operations: []string{operation}, Config: json.RawMessage(`{"page_id":"` + otherPage + `"}`)}
	if _, err := f.client.Create(ctx, request); err == nil || exchangeCalls.Load() != 0 {
		t.Fatal("a different page was admitted")
	}
	request.Config = json.RawMessage(`{"page_id":"` + pageID + `"}`)
	pending, err := f.client.Create(ctx, request)
	if err != nil || pending.Status != "pending" {
		t.Fatalf("could not start the private consent: %v", err)
	}
	f.approveProvider(t, pending, p, "")
	conn, err := f.client.Complete(ctx, pending.ID, rule.Recipient)
	if err != nil || conn.Status != "connected" || exchangeCalls.Load() != 1 {
		t.Fatalf("could not complete Notion authorization: %v", err)
	}
	state, err := f.vault.View()
	if err != nil {
		t.Fatal(err)
	}
	if token := state.Connections[conn.ID].Token; token.AccessToken == "" || token.RefreshToken != "" {
		t.Fatal("the trial must retain only its revocable access token")
	}
	in := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: conn.ContractSHA256, GrantRevision: conn.GrantRevision,
		InvocationID: "another-page", Operation: operation, Arguments: json.RawMessage(`{"page_id":"` + otherPage + `"}`)}
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || readCalls.Load() != 0 {
		t.Fatal("the caller was able to change the page")
	}
	in.Arguments, in.InvocationID = json.RawMessage(`{}`), "wrong-response-identity"
	wrongID.Store(true)
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || readCalls.Load() != 1 {
		t.Fatal("the provider returned a different page and exposed its metadata")
	}
	in.InvocationID = "verified-page"
	wrongID.Store(false)
	result, err := f.client.Invoke(ctx, conn.ID, in)
	raw, _ := json.Marshal(result)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || readCalls.Load() != 2 ||
		!bytes.Contains(raw, []byte(`"title":"Sandbox page"`)) || bytes.Contains(raw, []byte("NEVER_FORWARD")) {
		t.Fatalf("could not project the verified title: %v", err)
	}
	revoke, err := f.client.DisconnectProvider(ctx, conn.ID, rule.Recipient)
	if err != nil || revoke.Connection.Status != "disconnected" || revoke.ProviderRevocation != RevocationConfirmed || revokeCalls.Load() != 1 {
		t.Fatalf("could not revoke the held access token: %v", err)
	}
	in.InvocationID = "after-revocation"
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || readCalls.Load() != 2 {
		t.Fatal("disconnected trial contacted Notion")
	}
	f.assertPrivate(t)
}
