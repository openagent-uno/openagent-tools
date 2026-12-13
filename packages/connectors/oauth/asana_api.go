package oauth

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

func (e Engine) validateAsanaAccessToken(ctx context.Context, provider Provider, access string) error {
	data := url.Values{"token": {access}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, asanaAPITokenInfo, strings.NewReader(data))
	if err != nil {
		return ErrAuthentication
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := e.Client
	if client == nil {
		client = &http.Client{}
	}
	resp, err := noRedirectOAuthClient(client).Do(req)
	if err != nil || resp == nil || resp.Body == nil {
		return ErrAuthentication
	}
	defer resp.Body.Close()
	const maxReply = 16 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil || len(body) > maxReply || resp.StatusCode != http.StatusOK || !validAPIOnlyOAuthJSON(body) {
		return ErrAuthentication
	}
	var reply struct {
		Active    bool            `json:"active"`
		TokenType string          `json:"token_type"`
		ClientID  json.RawMessage `json:"client_id"`
		Scope     string          `json:"scope"`
	}
	if json.Unmarshal(body, &reply) != nil || !reply.Active || !strings.EqualFold(reply.TokenType, "bearer") ||
		!slices.Equal(strings.Fields(reply.Scope), []string{AsanaAPITasksScope}) {
		return ErrAuthentication
	}
	var clientID string
	if json.Unmarshal(reply.ClientID, &clientID) != nil {
		var numeric json.Number
		if json.Unmarshal(reply.ClientID, &numeric) != nil {
			return ErrAuthentication
		}
		clientID = numeric.String()
	}
	if clientID != provider.ClientID {
		return ErrAuthentication
	}
	return nil
}
