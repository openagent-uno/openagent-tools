package central

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

var ErrRunnerUnconfigured = errors.New("central connector runner is not configured")

// LoadTrustKeys reads an operator-provisioned JSON map of key IDs to unpadded
// URL-safe base64 Ed25519 public keys. It never fetches trust keys from the broker.
func LoadTrustKeys(path string) (map[string]ed25519.PublicKey, error) {
	const maxTrustFile = 8 << 10
	if !filepath.IsAbs(path) {
		return nil, ErrRunnerUnconfigured
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxTrustFile {
		return nil, ErrRunnerUnconfigured
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrRunnerUnconfigured
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil || !os.SameFile(info, current) {
		return nil, ErrRunnerUnconfigured
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxTrustFile+1))
	var encoded map[string]string
	if err != nil || len(raw) > maxTrustFile || strictJSON(raw, &encoded) != nil || len(encoded) == 0 || len(encoded) > 16 {
		return nil, ErrRunnerUnconfigured
	}
	keys := make(map[string]ed25519.PublicKey, len(encoded))
	for id, value := range encoded {
		key, err := base64.RawURLEncoding.Strict().DecodeString(value)
		if err != nil || len(key) != ed25519.PublicKeySize || !domain.ValidResourceID(id) ||
			base64.RawURLEncoding.EncodeToString(key) != value {
			return nil, ErrRunnerUnconfigured
		}
		keys[id] = ed25519.PublicKey(key)
	}
	return keys, nil
}

// DispatchRunner serves central-v1 requests over trusted local runner IPC. The
// caller derives the recipient and grant from host authorization, never tool options.
func DispatchRunner(ctx context.Context, client *Client, method string, raw json.RawMessage) (any, error) {
	if client == nil {
		return nil, ErrRunnerUnconfigured
	}
	if method != "central.catalog" && (len(client.Identity.PrivateKey) != ed25519.PrivateKeySize || client.Identity.EncryptionKey == nil) {
		return nil, auth.ErrDenied
	}
	switch method {
	case "central.catalog", "central.register":
		var params map[string]json.RawMessage
		if strictJSON(raw, &params) != nil || params == nil || len(params) != 0 {
			return nil, auth.ErrDenied
		}
		if method == "central.catalog" {
			return client.Catalog(ctx)
		}
		if err := client.Register(ctx); err != nil {
			return nil, err
		}
		return map[string]string{"installation": client.Identity.ID()}, nil
	case "central.resource_input":
		var request ResourceInputRequest
		if strictJSON(raw, &request) != nil {
			return nil, auth.ErrDenied
		}
		return client.ResourceInput(ctx, request)
	case "central.create":
		var request CreateRequest
		if strictJSON(raw, &request) != nil || request.QualificationID != "" {
			return nil, auth.ErrDenied
		}
		return client.Create(ctx, request)
	case "central.cancel_create":
		var attempt CreateAttempt
		if strictJSON(raw, &attempt) != nil {
			return nil, auth.ErrDenied
		}
		return client.CancelCreate(ctx, attempt)
	case "central.invoke":
		var params struct {
			ConnectionID string        `json:"connection_id"`
			Request      InvokeRequest `json:"request"`
		}
		if strictJSON(raw, &params) != nil {
			return nil, auth.ErrDenied
		}
		return client.Invoke(ctx, params.ConnectionID, params.Request)
	case "central.invocation", "central.interactive_invocation":
		var params struct {
			ConnectionID string    `json:"connection_id"`
			InvocationID string    `json:"invocation_id"`
			Recipient    Recipient `json:"recipient"`
		}
		if strictJSON(raw, &params) != nil {
			return nil, auth.ErrDenied
		}
		if method == "central.interactive_invocation" {
			return client.InteractiveInvocation(ctx, params.ConnectionID, params.InvocationID, params.Recipient)
		}
		return client.Invocation(ctx, params.ConnectionID, params.InvocationID, params.Recipient)
	case "central.decide_elicitation":
		var params struct {
			ConnectionID string                   `json:"connection_id"`
			InvocationID string                   `json:"invocation_id"`
			Request      DecideElicitationRequest `json:"request"`
		}
		if strictJSON(raw, &params) != nil {
			return nil, auth.ErrDenied
		}
		return client.DecideElicitation(ctx, params.ConnectionID, params.InvocationID, params.Request)
	case "central.status", "central.complete", "central.refresh", "central.disconnect", "central.disconnect_provider":
		var params struct {
			ConnectionID string    `json:"connection_id"`
			Recipient    Recipient `json:"recipient"`
		}
		if strictJSON(raw, &params) != nil {
			return nil, auth.ErrDenied
		}
		switch method {
		case "central.status":
			return client.Connection(ctx, params.ConnectionID, params.Recipient)
		case "central.complete":
			return client.Complete(ctx, params.ConnectionID, params.Recipient)
		case "central.refresh":
			return client.Refresh(ctx, params.ConnectionID, params.Recipient)
		case "central.disconnect_provider":
			return client.DisconnectProvider(ctx, params.ConnectionID, params.Recipient)
		default:
			return client.Disconnect(ctx, params.ConnectionID, params.Recipient)
		}
	default:
		return nil, auth.ErrDenied
	}
}
