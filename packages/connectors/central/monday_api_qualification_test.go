//go:build darwin || linux

package central

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestMondayAPIQualificationBindsAndRevokesOneBoard(t *testing.T) {
	const (
		operation      = "files.monday_api.boards.get"
		refresh        = "CENTRAL-REFRESH-1"
		access         = "CENTRAL-ACCESS-1"
		rotatedRefresh = "CENTRAL-REFRESH-2"
		rotatedAccess  = "CENTRAL-ACCESS-2"
	)
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.MondayAPIProvider, AppID: "fixture-monday-api-app", ClientID: "fixture-monday-api-client",
			SecretFile: filepath.Join(root, "app-secret"), Scopes: []string{oauth.MondayBoardsReadScope}, PKCE: true,
			AuthorizationURL: oauth.MondayStaticIssuer + "/oauth2/authorize", TokenURL: oauth.MondayStaticIssuer + "/oauth_ms/oauth/token",
			RedirectURI: base + "/v1/oauth/monday_api/callback", RevocationURL: oauth.MondayStaticRevocationURL,
			TokenEndpointAuthMethod: "client_secret_post", RevocationEndpointAuthMethod: "client_secret_post",
		}
	})
	ctx := t.Context()
	var readCalls, exchangeCalls, refreshCalls, revokeCalls atomic.Int32
	var broad, foreignBoard, partial atomic.Bool
	p := f.config.Auth.Providers[oauth.MondayAPIProvider]
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.Header.Get("Authorization") != "" {
			return nil, errors.New("unexpected OAuth method or authentication")
		}
		switch req.URL.String() {
		case p.TokenURL:
			if req.ParseForm() != nil || req.Form.Has("resource") ||
				req.Form.Get("client_id") != p.ClientID || req.Form.Get("client_secret") != "synthetic-app-secret" {
				return nil, errors.New("unexpected token endpoint request")
			}
			if req.Form.Get("grant_type") == "refresh_token" && req.Form.Get("refresh_token") == refresh {
				refreshCalls.Add(1)
				reply := fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"expires_in":3600,"token_type":"Bearer"}`, rotatedAccess, rotatedRefresh)
				return googleQualificationResponse(req, http.StatusOK, reply), nil
			}
			if req.Form.Get("grant_type") != "authorization_code" || req.Form.Get("code") != "fixture-code" ||
				req.Form.Get("redirect_uri") != p.RedirectURI || len(req.Form.Get("code_verifier")) != 43 {
				return nil, errors.New("unexpected token exchange")
			}
			exchangeCalls.Add(1)
			scope := oauth.MondayBoardsReadScope
			if broad.Load() {
				scope += " boards:write"
			}
			token := fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"scope":%q,"expires_in":45,"token_type":"Bearer"}`, access, refresh, scope)
			return googleQualificationResponse(req, http.StatusOK, token), nil
		case p.RevocationURL:
			var body map[string]string
			expect := map[string]string{"token": rotatedRefresh, "token_type_hint": "refresh_token", "client_id": p.ClientID, "client_secret": "synthetic-app-secret"}
			if req.Header.Get("Content-Type") != "application/json" || json.NewDecoder(req.Body).Decode(&body) != nil || !reflect.DeepEqual(body, expect) {
				return nil, errors.New("unexpected grant revocation")
			}
			revokeCalls.Add(1)
			return googleQualificationResponse(req, http.StatusOK, `{"success":true}`), nil
		default:
			return nil, errors.New("unexpected OAuth host")
		}
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Query     string              `json:"query"`
			Variables map[string][]string `json:"variables"`
		}
		if req.Method != http.MethodPost || req.URL.String() != "https://api.monday.com/v2" ||
			req.Header.Get("API-Version") != "2026-10" || req.Header.Get("Authorization") != "Bearer "+rotatedAccess ||
			json.NewDecoder(req.Body).Decode(&body) != nil ||
			body.Query != "query ReadBoard($ids: [ID!]!) { boards(ids: $ids, limit: 1) { id name } }" ||
			!reflect.DeepEqual(body.Variables, map[string][]string{"ids": {"123"}}) {
			return nil, errors.New("request did not use the exact read-only board query")
		}
		readCalls.Add(1)
		reply := `{"data":{"boards":[{"id":"123","name":"Synthetic board"}]},"extensions":{"request_id":"fixture"}}`
		if foreignBoard.Load() {
			reply = `{"data":{"boards":[{"id":"456","name":"Other board"}]}}`
		}
		if partial.Load() {
			reply = `{"data":{"boards":[{"id":"123","name":"Unverified title"}]},"errors":[{"message":"Partial failure"}]}`
		}
		return googleQualificationResponse(req, http.StatusOK, reply), nil
	})})
	if err != nil {
		t.Fatal(err)
	}

	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-monday-api", mondayAPIQualificationCatalogID, "123"
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, map[string]bool{rule.CatalogID: true}, f.config.Auth.Providers)...)
	if d, ok := registry.Lookup(rule.CatalogID); !ok || d.Item.Available {
		t.Fatal("ordinary enrollment admitted a private profile")
	}
	f.config.Executor, f.config.Qualifications = runtime, []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 {
		t.Fatalf("expected a signed board qualification: %v", err)
	}
	request := CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient, QualificationID: rule.ID,
		ContractSHA256: catalog.Connectors[0].ContractSHA256, Operations: []string{operation}}
	for _, raw := range []string{`{}`, `{"board_id":"456"}`, `{"board_id":123}`, `{"board_id":"456","board_id":"123"}`} {
		request.Config = json.RawMessage(raw)
		if _, err := f.client.Create(ctx, request); err == nil {
			t.Fatal("accepted a resource outside the signed admission")
		}
	}
	request.Config = json.RawMessage(`{"board_id":"123"}`)
	other := request
	other.Recipient.SubjectID = "outsider"
	if _, err := f.client.Create(ctx, other); err == nil {
		t.Fatal("another recipient enrolled the private connector")
	}
	authorize := func() (Connection, error) {
		pending, err := f.client.Create(ctx, request)
		if err != nil || pending.Status != "pending" {
			t.Fatalf("could not start authorization: %v", err)
		}
		f.approveProvider(t, pending, p, oauth.MondayBoardsReadScope)
		return f.client.Complete(ctx, pending.ID, rule.Recipient)
	}
	broad.Store(true)
	if _, err := authorize(); err == nil || exchangeCalls.Load() != 1 || readCalls.Load() != 0 {
		t.Fatal("accepted a grant with write access")
	}
	broad.Store(false)
	conn, err := authorize()
	if err != nil || conn.Status != "connected" || exchangeCalls.Load() != 2 {
		t.Fatalf("could not complete exact-scope authorization: %v", err)
	}
	in := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: conn.ContractSHA256, GrantRevision: conn.GrantRevision,
		InvocationID: "different-board", Operation: operation, Arguments: json.RawMessage(`{"board_id":"456"}`)}
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && (result.Status == "succeeded" || result.ResultAvailable) || readCalls.Load() != 0 || refreshCalls.Load() != 0 {
		t.Fatal("an invocation changed the board target or reached the provider")
	}
	in.Arguments = json.RawMessage(`{}`)
	foreignBoard.Store(true)
	in.InvocationID = "mismatched-provider-board"
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && (result.Status == "succeeded" || result.ResultAvailable) || readCalls.Load() != 1 {
		t.Fatal("an unexpected board response leaked data")
	}
	foreignBoard.Store(false)
	partial.Store(true)
	in.InvocationID = "partial-provider-result"
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && (result.Status == "succeeded" || result.ResultAvailable) || readCalls.Load() != 2 {
		t.Fatal("an incomplete provider response leaked data")
	}
	partial.Store(false)
	in.InvocationID = "verified-board"
	result, err := f.client.Invoke(ctx, conn.ID, in)
	payload, _ := json.Marshal(result)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || readCalls.Load() != 3 || refreshCalls.Load() != 1 ||
		!bytes.Contains(payload, []byte(`"id":"123","name":"Synthetic board"`)) {
		t.Fatalf("could not read the bounded board: %v", err)
	}
	revoke, err := f.client.DisconnectProvider(ctx, conn.ID, rule.Recipient)
	if err != nil || revoke.Connection.Status != "disconnected" || revoke.ProviderRevocation != RevocationConfirmed || revokeCalls.Load() != 1 {
		t.Fatalf("whole-grant disconnect failed: %v", err)
	}
	in.InvocationID = "after-disconnect"
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && (result.Status == "succeeded" || result.ResultAvailable) || readCalls.Load() != 3 {
		t.Fatal("disconnected binding accessed the provider")
	}
	f.assertPrivate(t)
}
