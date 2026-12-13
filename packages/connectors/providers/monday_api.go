package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	mondayAPIBoard   = "files.monday_api.boards.get"
	mondayAPIOrigin  = "https://api.monday.com/v2"
	mondayAPIVersion = "2026-10"
	mondayAPIQuery   = "query ReadBoard($ids: [ID!]!) { boards(ids: $ids, limit: 1) { id name } }"
	mondayAPIReadCap = 16 << 10
)

type mondayAPIAdapter struct{ doer HTTPDoer }

func newMondayAPIAdapter(doer HTTPDoer) *mondayAPIAdapter {
	if client, ok := doer.(*http.Client); ok {
		copy := *client
		copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		copy.Jar = nil
		doer = &copy
	}
	return &mondayAPIAdapter{doer: doer}
}

func (*mondayAPIAdapter) Provider() string              { return oauth.MondayAPIProvider }
func (*mondayAPIAdapter) Capability() domain.Capability { return domain.Files }

func (*mondayAPIAdapter) Operations() []domain.Operation {
	const description = "Read the identifier and name of the selected monday.com board."
	return []domain.Operation{{
		Name: mondayAPIBoard, Description: description, Provider: oauth.MondayAPIProvider,
		Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped,
		InputSchema:    json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
		RequiredScopes: []string{oauth.MondayBoardsReadScope},
		Retry:          domain.RetryPolicy{MaxAttempts: 1},
		Preview:        domain.ActionPreview{Method: http.MethodPost, Path: "/v2", Summary: description},
	}}
}

// ValidMondayAPIConfig checks the exact host-selected board before consent.
func ValidMondayAPIConfig(config json.RawMessage) bool {
	return boundMondayAPIBoard(config) != ""
}

func boundMondayAPIBoard(config json.RawMessage) string {
	raw, err := decodeUniqueMCPJSON(config, 128)
	values, ok := raw.(map[string]any)
	if err != nil || !ok || len(values) != 1 {
		return ""
	}
	id, _ := values["board_id"].(string)
	num, err := strconv.ParseInt(id, 10, 64)
	if err != nil || num < 1 || num > maxMondayMCPID || strconv.FormatInt(num, 10) != id {
		return ""
	}
	return id
}

func (a *mondayAPIAdapter) board(inv domain.Invocation) (string, error) {
	if inv.Operation.Name != mondayAPIBoard || inv.Operation.Provider != a.Provider() ||
		inv.Operation.Capability != domain.Files || inv.Operation.Risk != domain.RiskRead || inv.Operation.Mode != domain.OperationTyped ||
		inv.Connection.Provider != a.Provider() || inv.Connection.Validate(inv.Principal.WorkspaceID, domain.Files) != nil ||
		len(inv.Connection.Scopes) != 1 || inv.Connection.Scopes[0] != oauth.MondayBoardsReadScope {
		return "", domain.ErrDenied
	}
	decoded, err := decodeUniqueMCPJSON(inv.Arguments, 1024)
	args, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return "", domain.ErrInvalidArguments
	}
	board := boundMondayAPIBoard(inv.Connection.Config)
	if len(args) != 0 || board == "" {
		return "", domain.ErrInvalidArguments
	}
	return board, nil
}

func (a *mondayAPIAdapter) Preview(inv domain.Invocation) (domain.ActionPreview, error) {
	if _, err := a.board(inv); err != nil {
		return domain.ActionPreview{}, err
	}
	return a.Operations()[0].Preview, nil
}

func (a *mondayAPIAdapter) Invoke(ctx context.Context, inv domain.Invocation) (domain.Result, error) {
	board, err := a.board(inv)
	if err != nil {
		return domain.Result{}, err
	}
	payload, _ := json.Marshal(map[string]any{
		"query": mondayAPIQuery, "variables": map[string][]string{"ids": {board}},
	})
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, mondayAPIOrigin, bytes.NewReader(payload))
	if err != nil {
		return domain.Result{}, domain.ErrInvalidArguments
	}
	req.Header.Set("API-Version", mondayAPIVersion)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	failure := &domain.ProviderError{Attempts: 1, RequestBytes: int64(len(payload))}
	now := time.Now()
	err = inv.Credential.WithSecret(now, func(kind domain.CredentialKind, _ []byte) error {
		if kind != domain.CredentialOAuth2Bearer {
			return domain.ErrDenied
		}
		return inv.Credential.Apply(req.Header, "Authorization", "Bearer", now)
	})
	if err != nil {
		failure.Kind = "credential_error"
		return domain.Result{}, failure
	}
	resp, err := a.doer.Do(req)
	if err != nil || resp == nil || resp.Body == nil {
		failure.Kind = "network_error"
		return domain.Result{}, failure
	}
	defer resp.Body.Close()
	failure.StatusCode = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		failure.Kind = "provider_error"
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return domain.Result{}, errors.Join(domain.ErrProviderPermission, failure)
		}
		return domain.Result{}, failure
	}
	raw, tooLarge, err := readBounded(resp.Body, mondayAPIReadCap)
	failure.ResponseBytes = int64(len(raw))
	if err != nil || tooLarge {
		failure.Kind = "invalid_response"
		return domain.Result{}, failure
	}
	data := projectMondayAPIBoard(inv.Credential.Redact(raw), board)
	if data == nil {
		failure.Kind = "provider_operation_error"
		return domain.Result{}, failure
	}
	return domain.Result{
		Data: data, ProviderStatus: resp.StatusCode, Attempts: 1,
		RequestBytes: failure.RequestBytes, ResponseBytes: failure.ResponseBytes,
	}, nil
}

func projectMondayAPIBoard(raw []byte, boardID string) map[string]string {
	decoded, err := decodeUniqueMCPJSON(raw, mondayAPIReadCap)
	root, ok := decoded.(map[string]any)
	if err != nil || !ok {
		return nil
	}
	if _, failed := root["errors"]; failed {
		return nil
	}
	data, _ := root["data"].(map[string]any)
	boards, _ := data["boards"].([]any)
	if len(boards) != 1 {
		return nil
	}
	board, _ := boards[0].(map[string]any)
	name, _ := board["name"].(string)
	if len(board) != 2 || board["id"] != boardID || !validMondayMCPText(name) {
		return nil
	}
	return map[string]string{"id": boardID, "name": name}
}
