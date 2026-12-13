package oauth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestSheetsAndTasksMCPRequireIndependentReadOnlyConsent(t *testing.T) {
	for _, test := range []struct{ id, scope, wide string }{
		{GoogleSheetsMCPProvider, GoogleSheetsMCPReadOnlyScope, "https://www.googleapis.com/auth/spreadsheets"},
		{GoogleTasksMCPProvider, GoogleTasksMCPReadOnlyScope, "https://www.googleapis.com/auth/tasks"},
	} {
		t.Run(test.id, func(t *testing.T) {
			p, engine, _ := workspaceProtocolFixture(t, test.id, func(w http.ResponseWriter, r *http.Request) {
				if r.ParseForm() != nil || len(r.Form.Get("code_verifier")) != 43 ||
					!strings.HasSuffix(r.Form.Get("redirect_uri"), "/v1/oauth/"+test.id+"/callback") {
					t.Error("missing app-specific callback or PKCE binding")
				}
				scope := test.scope
				if r.Form.Get("code") == "broad" {
					scope = test.wide
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture-access", "refresh_token": "fixture-refresh",
					"expires_in": 3600, "scope": scope, "token_type": "Bearer"})
			})
			p.PKCE, p.Scopes = true, []string{test.wide}
			if engine.ValidateConfiguration(p) == nil {
				t.Fatal("allowed a write-capable scope")
			}
			p.Scopes = []string{test.scope}
			if err := engine.ValidateConfiguration(p); err != nil {
				t.Fatal(err)
			}
			verifier := strings.Repeat("a", 43)
			if _, err := engine.Exchange(context.Background(), p, "broad", verifier, "", p.Scopes); err == nil {
				t.Fatal("accepted a write-capable OAuth response")
			}
			grant, err := engine.Exchange(context.Background(), p, "read", verifier, "", p.Scopes)
			if err != nil || grant.AppID != p.AppID || len(grant.Scopes) != 1 || grant.Scopes[0] != test.scope {
				t.Fatalf("separate read-only grant failed: %v", err)
			}
		})
	}
}
