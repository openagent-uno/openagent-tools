package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"time"
)

// SupportsMondayStaticGrantRevocation reports whether the operator explicitly
// configured the documented endpoint for the reviewed static app profile.
func SupportsMondayStaticGrantRevocation(p Provider) bool {
	return p.IsMondayStaticApp() && supportsMondayOAuth21GrantRevocation(p)
}

func supportsMondayOAuth21GrantRevocation(p Provider) bool {
	return p.IsMondayOAuth21App() && p.RevocationURL == MondayStaticRevocationURL && p.AppID != "" &&
		len(p.ClientID) <= 1024 && validAPIOnlyToken(p.ClientID) && validOAuthClient(p, p.Scopes)
}

// RevokeMondayStaticGrant requests whole-authorization revocation with the
// refresh token of a grant already authenticated by the caller.
func (e Engine) RevokeMondayStaticGrant(ctx context.Context, p Provider, grant Token) error {
	if !p.IsMondayStaticApp() {
		return ErrAuthentication
	}
	return e.revokeMondayOAuth21Grant(ctx, p, grant)
}

func (e Engine) revokeMondayOAuth21Grant(ctx context.Context, p Provider, grant Token) error {
	if ctx == nil || !supportsMondayOAuth21GrantRevocation(p) || grant.AppID != p.AppID ||
		!slices.Equal(grant.Scopes, []string{MondayBoardsReadScope}) ||
		!validAPIOnlyToken(grant.RefreshToken) || grant.RefreshToken == grant.AccessToken {
		return ErrAuthentication
	}
	client := &http.Client{}
	if e.Client != nil {
		configured, ok := e.Client.(*http.Client)
		if !ok || configured == nil {
			return ErrAuthentication
		}
		client = configured
	}
	clientSecret, err := secret(p)
	if err != nil {
		return ErrAuthentication
	}
	body, err := json.Marshal(map[string]string{
		"token": grant.RefreshToken, "token_type_hint": "refresh_token",
		"client_id": p.ClientID, "client_secret": clientSecret,
	})
	if err != nil {
		return ErrAuthentication
	}
	defer clear(body)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, MondayStaticRevocationURL, bytes.NewReader(body))
	if err != nil {
		return ErrAuthentication
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := noRedirectOAuthClient(client).Do(request)
	if err != nil {
		return ErrAuthentication
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	defer clear(data)
	var reply map[string]json.RawMessage
	if err != nil || response.StatusCode != http.StatusOK || len(data) > 4096 ||
		!validAPIOnlyOAuthJSON(data) || json.Unmarshal(data, &reply) != nil || len(reply) != 1 ||
		!bytes.Equal(bytes.TrimSpace(reply["success"]), []byte("true")) {
		return ErrAuthentication
	}
	return nil
}
