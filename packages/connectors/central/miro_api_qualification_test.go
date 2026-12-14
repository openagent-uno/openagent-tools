//go:build darwin || linux

package central

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func TestMiroAPIQualificationReadsAndRevokesOneBoard(t *testing.T) {
	const (
		boardID   = "SyntheticBoard_A="
		operation = "files.miro_api.boards.get"
	)
	f := newQualificationFixtureWithProvider(t, func(base, root string) oauth.Provider {
		return oauth.Provider{
			ID: oauth.MiroAPIProvider, AppID: "fixture-miro-rest-app", ClientID: "fixture-miro-rest-client",
			SecretFile: filepath.Join(root, "app-secret"), TokenEndpointAuthMethod: "client_secret_post",
			AuthorizationURL: oauth.MiroAPIAuthorize, TokenURL: oauth.MiroAPIToken, RevocationURL: oauth.MiroAPIRevoke,
			RedirectURI: base + "/v1/oauth/miro_api/callback", RevocationEndpointAuthMethod: "client_secret_post",
			Scopes: []string{oauth.MiroAPIBoardsScope},
		}
	})
	ctx := t.Context()
	var reads, exchanges, refreshes, revocations atomic.Int32
	var broader, wrongID atomic.Bool
	p := f.config.Auth.Providers[oauth.MiroAPIProvider]
	f.config.Auth.Engine.Client = &http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.RawQuery != "" || req.Header.Get("Authorization") != "" {
			return nil, errors.New("unexpected OAuth authentication wire")
		}
		switch req.URL.String() {
		case p.TokenURL:
			if req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || req.ParseForm() != nil ||
				req.PostForm.Get("client_id") != p.ClientID || req.PostForm.Get("client_secret") != "synthetic-app-secret" ||
				req.PostForm.Has("resource") || req.PostForm.Has("code_verifier") {
				return nil, errors.New("unexpected Miro token request")
			}
			if req.PostForm.Get("grant_type") == "refresh_token" && req.PostForm.Get("refresh_token") == "CENTRAL-REFRESH-1" {
				refreshes.Add(1)
				return googleQualificationResponse(req, http.StatusOK, `{"access_token":"CENTRAL-ACCESS-2","refresh_token":"CENTRAL-REFRESH-2","token_type":"bearer","expires_in":3600,"scope":"boards:read"}`), nil
			}
			if req.PostForm.Get("grant_type") != "authorization_code" ||
				req.PostForm.Get("code") != "fixture-code" || req.PostForm.Get("redirect_uri") != p.RedirectURI {
				return nil, errors.New("unexpected confidential token exchange")
			}
			exchanges.Add(1)
			scope := oauth.MiroAPIBoardsScope
			if broader.Load() {
				scope += " boards:write"
			}
			return googleQualificationResponse(req, http.StatusOK, `{"access_token":"CENTRAL-ACCESS-1","refresh_token":"CENTRAL-REFRESH-1","token_type":"bearer","expires_in":45,"scope":"`+scope+`"}`), nil
		case p.RevocationURL:
			var request map[string]string
			expected := map[string]string{"accessToken": "CENTRAL-ACCESS-2", "clientId": p.ClientID, "clientSecret": "synthetic-app-secret"}
			if req.Header.Get("Content-Type") != "application/json" || json.NewDecoder(req.Body).Decode(&request) != nil || !reflect.DeepEqual(request, expected) {
				return nil, errors.New("unexpected revocation request")
			}
			revocations.Add(1)
			return googleQualificationResponse(req, http.StatusNoContent, ""), nil
		default:
			return nil, errors.New("unexpected OAuth destination")
		}
	})}
	runtime, err := connectors.NewRuntime(&http.Client{Transport: qualificationRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != "https://api.miro.com/v2/boards/"+boardID ||
			req.Header.Get("Authorization") != "Bearer CENTRAL-ACCESS-2" {
			return nil, errors.New("unexpected board transport")
		}
		reads.Add(1)
		id := boardID
		if wrongID.Load() {
			id = "ForeignBoard_B="
		}
		return googleQualificationResponse(req, http.StatusOK,
			`{"type":"board","id":"`+id+`","name":"Synthetic board","description":"NEVER_FORWARD","owner":{"id":"omitted"}}`), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	rule := f.rule
	rule.ID, rule.CatalogID, rule.ResourceID = "fixture-miro-api", miroAPIQualificationCatalogID, boardID
	registry := fixtureRegistry(t, f.key, 9, BuildDescriptors(runtime, map[string]bool{rule.CatalogID: true}, f.config.Auth.Providers)...)
	if d, ok := registry.Lookup(rule.CatalogID); !ok || d.Item.Available {
		t.Fatal("ordinary enrollment admitted a private profile")
	}
	f.config.Executor, f.config.Qualifications = runtime, []QualificationAdmission{rule}
	f.replace(t, &f.rule, registry)
	catalog, err := f.client.QualificationCatalogFor(ctx, rule.Recipient, rule.CatalogID)
	if err != nil || catalog.Qualification == nil || *catalog.Qualification != rule || len(catalog.Connectors) != 1 {
		t.Fatalf("expected a signed board trial: %v", err)
	}
	request := CreateRequest{CatalogID: rule.CatalogID, Recipient: rule.Recipient, QualificationID: rule.ID,
		ContractSHA256: catalog.Connectors[0].ContractSHA256, Operations: []string{operation},
		Config: json.RawMessage(`{"board_id":"ForeignBoard_B="}`)}
	if _, err := f.client.Create(ctx, request); err == nil {
		t.Fatal("accepted a board outside the signed admission")
	}
	request.Config = json.RawMessage(`{"board_id":"` + boardID + `"}`)
	authorize := func() (Connection, error) {
		pending, err := f.client.Create(ctx, request)
		if err != nil || pending.Status != "pending" {
			t.Fatalf("could not start authorization: %v", err)
		}
		f.approveProviderWithCallback(t, pending, p, "", func(query url.Values) {
			query.Set("client_id", "foreign-client")
			invalid, err := f.client.HTTP.Get(p.RedirectURI + "?" + query.Encode())
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, invalid.Body)
			_ = invalid.Body.Close()
			if invalid.StatusCode != http.StatusBadRequest {
				t.Fatal("Miro callback accepted a different client ID")
			}
			query.Set("client_id", p.ClientID)
		})
		return f.client.Complete(ctx, pending.ID, rule.Recipient)
	}
	broader.Store(true)
	if _, err := authorize(); err == nil || exchanges.Load() != 1 {
		t.Fatal("a grant with write permissions reached the vault")
	}
	broader.Store(false)
	conn, err := authorize()
	if err != nil || conn.Status != "connected" || exchanges.Load() != 2 {
		t.Fatalf("could not complete exact-scope authorization: %v", err)
	}
	in := InvokeRequest{Recipient: rule.Recipient, ContractSHA256: conn.ContractSHA256, GrantRevision: conn.GrantRevision,
		InvocationID: "invalid-argument", Operation: operation, Arguments: json.RawMessage(`{"board_id":"ForeignBoard_B="}`)}
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || reads.Load() != 0 || refreshes.Load() != 0 {
		t.Fatal("unauthorized board selection reached the provider")
	}
	in.Arguments, in.InvocationID = json.RawMessage(`{}`), "wrong-provider-identity"
	wrongID.Store(true)
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || reads.Load() != 1 {
		t.Fatal("a different board in the provider response was accepted")
	}
	in.InvocationID = "verified-board"
	wrongID.Store(false)
	result, err := f.client.Invoke(ctx, conn.ID, in)
	payload, _ := json.Marshal(result)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || reads.Load() != 2 || refreshes.Load() != 1 ||
		!bytes.Contains(payload, []byte(`"id":"SyntheticBoard_A=","name":"Synthetic board"`)) || bytes.Contains(payload, []byte("NEVER_FORWARD")) {
		t.Fatalf("could not read the permitted board projection: %v", err)
	}
	disconnect, err := f.client.DisconnectProvider(ctx, conn.ID, rule.Recipient)
	if err != nil || disconnect.Connection.Status != "disconnected" || disconnect.ProviderRevocation != RevocationConfirmed || revocations.Load() != 1 {
		t.Fatalf("provider revocation failed: %v", err)
	}
	in.InvocationID = "after-disconnect"
	if result, err := f.client.Invoke(ctx, conn.ID, in); err == nil && result.ResultAvailable || reads.Load() != 2 {
		t.Fatal("disconnected binding reached the provider")
	}
	f.assertPrivate(t)
}
