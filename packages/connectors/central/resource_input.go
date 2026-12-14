package central

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

const (
	ResourceInputProtocol = "openagent-connectors-resource-input/v1"
	resourceInputPath     = "/v1/execution/connections/resource-input"
	resourceInputLifetime = 5 * time.Minute
)

// Only reviewed read profiles can use a public resource binding in place of
// an installation- and recipient-specific private trial.
var publicResourceKeys = map[string]string{
	airtableMCPQualificationCatalogID: "base_id",
	linearMCPQualificationCatalogID:   "issue_id",
	mondayMCPQualificationCatalogID:   "board_id",
}

func publicResourceProviderAllowed(catalogID string, providers map[string]oauth.Provider) bool {
	provider := providers[qualificationProfiles[catalogID].provider]
	if catalogID == mondayMCPQualificationCatalogID && !provider.IsMondayCIMDApp() {
		return false
	}
	return publicResourceKeys[catalogID] != "" && qualificationProviderAllowed(catalogID, providers) &&
		(oauth.Engine{}).ValidateConfiguration(provider) == nil
}

func mondayBoardFromConfig(config json.RawMessage) string {
	var row struct {
		BoardID string `json:"board_id"`
	}
	if !strict(config, &row) || !validMondayBoardID(row.BoardID) {
		return ""
	}
	return row.BoardID
}

func publicMondayBinding(record CredentialRecord) bool {
	return record.Public.CatalogID == mondayMCPQualificationCatalogID && record.Public.QualificationID == ""
}

func publicMondayResult(value domain.Result) domain.Result {
	data, _ := value.Data.(map[string]any)
	return domain.Result{ProviderStatus: value.ProviderStatus, Attempts: value.Attempts,
		Data: map[string]any{"name": data["name"], "columns": data["columns"], "groups": data["groups"]}}
}

func validPublicResourceConfig(d Descriptor, config json.RawMessage) bool {
	if d.Item.ID == mondayMCPQualificationCatalogID {
		return mondayBoardFromConfig(config) != ""
	}
	validate := connectors.PrivateQualificationConfigValidator(d.Item.Provider)
	return validate != nil && validate(config)
}

// ResourceInput describes one host-approved resource identifier at enrollment.
// It is separate from tool arguments and the legacy signed descriptor.
type ResourceInput struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	MaxLength   int    `json:"max_length"`
}

type ResourceInputRequest struct {
	CatalogID      string    `json:"catalog_id"`
	ContractSHA256 string    `json:"contract_sha256"`
	Recipient      Recipient `json:"recipient"`
}

type resourceInputPayload struct {
	ResourceInputRequest
	Protocol       string        `json:"protocol"`
	InstallationID string        `json:"installation_id"`
	IssuedAt       time.Time     `json:"issued_at"`
	ExpiresAt      time.Time     `json:"expires_at"`
	Input          ResourceInput `json:"input"`
}

func (input ResourceInput) valid() bool {
	if len(input.Key) == 0 || len(input.Key) > 64 || input.Key[0] < 'a' || input.Key[0] > 'z' ||
		!cleanText(input.Label, 80) || !validText(input.Description, 512) || input.MaxLength < 1 || input.MaxLength > 256 {
		return false
	}
	for _, r := range input.Key {
		if r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	example, _ := json.Marshal(map[string]string{input.Key: "resource"})
	return safeConfig(example)
}

func (input ResourceInput) accepts(config json.RawMessage) bool {
	var values map[string]string
	return strict(config, &values) && len(values) == 1 && cleanText(values[input.Key], input.MaxLength)
}

func prepareResourceInputs(config Config) (map[string]ResourceInput, error) {
	for id, key := range publicResourceKeys {
		d, _ := config.Registry.Lookup(id)
		if d.Item.Available && (config.ResourceInputs[id].Key != key ||
			!qualificationDescriptor(d) || !publicResourceProviderAllowed(id, config.Auth.Providers)) {
			return nil, fmt.Errorf("public enrollment for %s requires its exact read-only profile and resource input", id)
		}
	}
	if len(config.ResourceInputs) == 0 {
		return nil, nil
	}
	inputs := make(map[string]ResourceInput, len(config.ResourceInputs))
	for id, input := range config.ResourceInputs {
		descriptor, ok := config.Registry.Lookup(id)
		if !ok || !descriptor.Item.Available || descriptor.Item.Auth != "oauth" ||
			descriptor.Setup.Mode != "oauth" || config.Auth.Providers[descriptor.Item.Provider].ID == "" ||
			len(descriptor.Operations) == 0 || !input.valid() {
			return nil, errors.New("invalid resource input configuration")
		}
		for _, operation := range descriptor.Operations {
			if operation.Risk != domain.RiskRead || len(operation.RequiredScopes) == 0 {
				return nil, errors.New("resource input requires a read-only connector with explicit operation scopes")
			}
		}
		inputs[id] = input
	}
	return inputs, nil
}

func (request ResourceInputRequest) valid() bool {
	return domain.ValidResourceID(request.CatalogID) && validRecipient(request.Recipient) &&
		len(request.ContractSHA256) == 64 && strings.Trim(request.ContractSHA256, "0123456789abcdef") == ""
}

func (s *Server) resourceInput(w http.ResponseWriter, installation auth.Installation, body []byte) {
	var request ResourceInputRequest
	if len(body) > 4096 || !strict(body, &request) || !request.valid() {
		centralFail(w, 400, "invalid_request")
		return
	}
	input, ok := s.resourceInputs[request.CatalogID]
	descriptor, admitted := s.config.Registry.Lookup(request.CatalogID)
	if !ok {
		centralFail(w, 404, "not_found")
		return
	}
	if !admitted || descriptor.ContractSHA256 != request.ContractSHA256 {
		centralFail(w, 409, "contract_mismatch")
		return
	}
	var envelope SignedCatalog
	err := s.config.Auth.WithCentralInstallation(installation, func() error {
		now := s.now().UTC()
		payload, err := json.Marshal(resourceInputPayload{ResourceInputRequest: request, Protocol: ResourceInputProtocol,
			InstallationID: installation.ID, IssuedAt: now, ExpiresAt: now.Add(resourceInputLifetime), Input: input})
		if err != nil {
			return err
		}
		registry := s.config.Registry
		envelope = SignedCatalog{KeyID: registry.keyID, Payload: payload,
			Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(registry.key, payload))}
		return nil
	})
	if err != nil {
		centralFail(w, 401, "invalid_installation_signature")
		return
	}
	centralJSON(w, 200, envelope)
}

// ResourceInput fetches optional setup metadata without changing the catalog
// shape. The installation and recipient come from the authenticated host.
func (c *Client) ResourceInput(ctx context.Context, request ResourceInputRequest) (ResourceInput, error) {
	if !request.valid() {
		return ResourceInput{}, auth.ErrDenied
	}
	var envelope SignedCatalog
	if err := c.call(ctx, http.MethodPost, resourceInputPath, request, &envelope, true); err != nil {
		return ResourceInput{}, err
	}
	return c.verifyResourceInput(envelope, request)
}

func (c *Client) verifyResourceInput(envelope SignedCatalog, request ResourceInputRequest) (ResourceInput, error) {
	key := c.TrustKeys[envelope.KeyID]
	signature, err := base64.RawURLEncoding.DecodeString(envelope.Signature)
	if err != nil || len(c.Identity.PrivateKey) != ed25519.PrivateKeySize ||
		!domain.ValidResourceID(envelope.KeyID) || len(key) != ed25519.PublicKeySize ||
		len(signature) != ed25519.SignatureSize || !ed25519.Verify(key, envelope.Payload, signature) {
		return ResourceInput{}, ErrInvalidCatalog
	}
	var signed resourceInputPayload
	now := time.Now()
	if strictJSON(envelope.Payload, &signed) != nil || signed.Protocol != ResourceInputProtocol ||
		signed.ResourceInputRequest != request || signed.InstallationID != c.Identity.ID() ||
		signed.IssuedAt.IsZero() || signed.IssuedAt.After(now.Add(time.Minute)) ||
		!signed.ExpiresAt.After(now) || !signed.ExpiresAt.After(signed.IssuedAt) ||
		signed.ExpiresAt.Sub(signed.IssuedAt) > resourceInputLifetime || !signed.Input.valid() {
		return ResourceInput{}, ErrInvalidCatalog
	}
	return signed.Input, nil
}
