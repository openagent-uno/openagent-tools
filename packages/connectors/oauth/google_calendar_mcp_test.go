package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestGoogleCalendarMCPConfirmsSeparateExactConsent(t *testing.T) {
	scopes := []string{GoogleCalendarListScope, GoogleCalendarEventsReadOnlyScope}
	p, engine, _ := workspaceProtocolFixture(t, GoogleCalendarMCPProvider, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("client_id") != "fixture-client" || r.Form.Get("client_secret") != "fixture-client-secret" {
			t.Error("incorrect confidential OAuth exchange")
		}
		wire := map[string]any{"access_token": "fixture-access", "refresh_token": "fixture-refresh", "expires_in": 3600,
			"scope": strings.Join(scopes, " "), "token_type": "Bearer"}
		if r.Form.Get("grant_type") == "refresh_token" {
			delete(wire, "scope")
			delete(wire, "refresh_token")
		} else {
			switch r.Form.Get("code") {
			case "partial":
				wire["scope"] = GoogleCalendarListScope
			case "legacy":
				wire["scope"] = GoogleCalendarListScope + " " + GoogleCalendarEventsScope
			case "expanded":
				wire["scope"] = strings.Join(scopes, " ") + " https://www.googleapis.com/auth/calendar"
			case "comma":
				wire["scope"] = strings.Join(scopes, ",")
			case "missing":
				delete(wire, "scope")
			}
		}
		_ = json.NewEncoder(w).Encode(wire)
	})
	p.PKCE, p.Scopes = true, scopes
	if err := engine.ValidateConfiguration(p); err != nil {
		t.Fatal(err)
	}
	challenge := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	address, err := engine.Authorize(p, "state", challenge, "", scopes)
	if err != nil {
		t.Fatal(err)
	}
	consent, _ := url.Parse(address)
	params := consent.Query()
	if params.Get("scope") != strings.Join(scopes, " ") || params.Get("redirect_uri") != p.RedirectURI ||
		params.Get("access_type") != "offline" || params.Get("code_challenge_method") != "S256" ||
		params.Has("include_granted_scopes") {
		t.Fatal("Calendar MCP consent is not bound to the reviewed client and scopes")
	}
	unbound := p
	unbound.PKCE = false
	if engine.ValidateConfiguration(unbound) == nil {
		t.Fatal("Calendar MCP without PKCE was accepted")
	}
	unbound = p
	unbound.TokenURL = "https://unreviewed.example/token"
	if engine.ValidateConfiguration(unbound) == nil {
		t.Fatal("Calendar MCP accepted an unreviewed token authority")
	}
	if _, err := engine.Authorize(p, "state", challenge, "", scopes[:1]); !errors.Is(err, ErrAuthentication) {
		t.Fatal("a partial scope profile was accepted")
	}
	ctx := context.Background()
	verifier := strings.Repeat("a", 43)
	token, err := engine.Exchange(ctx, p, "reviewed", verifier, "", scopes)
	if err != nil || token.AppID != p.AppID || !HasGoogleCalendarMCPScopes(token.Scopes) {
		t.Fatalf("approved consent did not produce the exact Calendar MCP grant: %v", err)
	}
	renewed, err := engine.Refresh(ctx, p, token.RefreshToken, "", token.Scopes)
	if err != nil || !HasGoogleCalendarMCPScopes(renewed.Scopes) || renewed.RefreshToken != token.RefreshToken {
		t.Fatalf("renewal did not preserve the exact Calendar MCP grant: %v", err)
	}
	for _, code := range []string{"partial", "legacy", "expanded", "comma", "missing"} {
		if _, err := engine.Exchange(ctx, p, code, verifier, "", scopes); !errors.Is(err, ErrAuthentication) {
			t.Fatalf("unreviewed Calendar MCP profile %q accepted: %v", code, err)
		}
	}
}
