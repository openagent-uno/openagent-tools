package central

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	MCPAttributionChallengeMetaKey = "openagent/result-attribution-challenge"
	MCPAttributionMetaKey          = "openagent/result-attribution"
	mcpAttributionDomain           = "openagent-central-mcp-attribution/v1\x00"
	mcpAttributionLifetime         = 60 * time.Second
	maxAttributionArguments        = 16 << 10
	maxAttributionResult           = 512 << 10
)

var ErrAttributionUnavailable = errors.New("central MCP result attribution unavailable")

// MCPAttributionSigner belongs to an authenticated Central executor. The host
// must keep its purpose-specific key private and recheck the exact local grant
// after Invoke and before Issue. The signer does not perform authorization or
// accept inputs from custom MCP servers.
type MCPAttributionSigner struct {
	PrivateKey ed25519.PrivateKey
	Issuer     string
}

type mcpAttributionClaims struct {
	Issuer         string          `json:"issuer"`
	Audience       string          `json:"audience"`
	Nonce          string          `json:"nonce"`
	IssuedAt       int64           `json:"issued_at"`
	ExpiresAt      int64           `json:"expires_at"`
	RegistryOrigin string          `json:"registry_origin"`
	ConnectionID   string          `json:"connection_id"`
	CatalogID      string          `json:"catalog_id"`
	ContractSHA256 string          `json:"contract_sha256"`
	Recipient      Recipient       `json:"recipient"`
	GrantRevision  uint64          `json:"grant_revision"`
	InvocationID   string          `json:"invocation_id"`
	Operation      string          `json:"operation"`
	Provider       string          `json:"provider"`
	Arguments      json.RawMessage `json:"arguments"`
	ResultSHA256   string          `json:"result_sha256"`
}

// Issue authenticates one successful typed file read for a host-generated
// challenge. The returned envelope belongs only in reserved MCP result
// metadata. The response must contain one text entry with exactly
// json.Marshal(result.Result.Data), and the same data as structuredContent.
func (s MCPAttributionSigner) Issue(audience, nonce, registryOrigin string, descriptor Descriptor, connection Connection, request InvokeRequest, result InvocationResult) (string, error) {
	if len(nonce) != 43 {
		return "", ErrAttributionUnavailable
	}
	challenge, err := base64.RawURLEncoding.Strict().DecodeString(nonce)
	if len(s.PrivateKey) != ed25519.PrivateKeySize || s.Issuer == "" || !validText(s.Issuer, 128) ||
		audience == "" || !validText(audience, 128) || err != nil || len(challenge) != 32 ||
		!validAttributionOrigin(registryOrigin) || !validRecipient(request.Recipient) ||
		validateConnection(connection, request.Recipient, "", registryOrigin, false) != nil ||
		connection.Status != "connected" || connection.AuthorizationURL != "" ||
		connection.CatalogID != descriptor.Item.ID || request.ContractSHA256 != descriptor.ContractSHA256 ||
		connection.ContractSHA256 != request.ContractSHA256 || connection.GrantRevision != request.GrantRevision ||
		!slices.Contains(connection.Operations, request.Operation) || request.ApprovalID != "" || request.Elicitation != "" ||
		!domain.ValidResourceID(request.InvocationID) || validateInvocation(result, request.InvocationID) != nil ||
		result.Status != "succeeded" || !result.ResultAvailable || result.Result == nil || result.Result.ProviderStatus != 200 {
		return "", ErrAttributionUnavailable
	}
	var operation domain.Operation
	for _, candidate := range descriptor.Operations {
		if candidate.Name == request.Operation {
			if operation.Name != "" {
				return "", ErrAttributionUnavailable
			}
			operation = candidate
		}
	}
	if operation.Name == "" || operation.InternalOnly || operation.Capability != domain.Files ||
		operation.Mode != domain.OperationTyped || operation.Risk != domain.RiskRead ||
		operation.Provider == "" || operation.Provider != descriptor.Item.Provider {
		return "", ErrAttributionUnavailable
	}
	var arguments map[string]json.RawMessage
	if len(request.Arguments) > maxAttributionArguments || strictJSON(request.Arguments, &arguments) != nil || arguments == nil {
		return "", ErrAttributionUnavailable
	}
	response, err := json.Marshal(result.Result.Data)
	var data map[string]json.RawMessage
	if err != nil || len(response) > maxAttributionResult || strictJSON(response, &data) != nil || data == nil {
		return "", ErrAttributionUnavailable
	}

	now := time.Now()
	digest := sha256.Sum256(response)
	payload, err := json.Marshal(mcpAttributionClaims{
		Issuer: s.Issuer, Audience: audience, Nonce: nonce, IssuedAt: now.Unix(), ExpiresAt: now.Add(mcpAttributionLifetime).Unix(),
		RegistryOrigin: registryOrigin, ConnectionID: connection.ID, CatalogID: connection.CatalogID,
		ContractSHA256: request.ContractSHA256, Recipient: connection.Recipient, GrantRevision: request.GrantRevision,
		InvocationID: request.InvocationID, Operation: operation.Name, Provider: operation.Provider,
		Arguments: request.Arguments, ResultSHA256: hex.EncodeToString(digest[:]),
	})
	if err != nil {
		return "", ErrAttributionUnavailable
	}
	signature := ed25519.Sign(s.PrivateKey, append([]byte(mcpAttributionDomain), payload...))
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func validAttributionOrigin(value string) bool {
	origin, err := url.Parse(value)
	return value != "" && validText(value, 512) && err == nil && origin.Scheme == "https" && origin.Hostname() != "" &&
		origin.User == nil && origin.Path == "" && origin.RawQuery == "" && !origin.ForceQuery &&
		origin.Fragment == "" && origin.String() == value
}
