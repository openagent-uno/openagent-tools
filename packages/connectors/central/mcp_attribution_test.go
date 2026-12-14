package central

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

func TestMCPAttributionSignerBindsCentralRead(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	signer := MCPAttributionSigner{PrivateKey: key, Issuer: "read-bridge"}
	recipient := Recipient{WorkspaceID: "workspace", SubjectID: "installation"}
	op := domain.Operation{Name: "files.aurora.forecast.get_cell", Provider: "aurora", Capability: domain.Files, Risk: domain.RiskRead, Mode: domain.OperationTyped}
	contract := strings.Repeat("a", 64)
	descriptor := Descriptor{Item: connectors.Item{ID: "aurora", Provider: "aurora"}, ContractSHA256: contract, Operations: []domain.Operation{op}}
	connection := Connection{Protocol: Protocol, ID: "connection", CatalogID: "aurora", ContractSHA256: contract,
		Recipient: recipient, Operations: []string{op.Name}, GrantRevision: 2, Status: "connected"}
	request := InvokeRequest{Recipient: recipient, ContractSHA256: contract, GrantRevision: 2,
		InvocationID: "invocation", Operation: op.Name, Arguments: json.RawMessage(`{"latitude":55}`)}
	result := InvocationResult{InvocationID: request.InvocationID, Status: "succeeded", ResultAvailable: true,
		Result: &domain.Result{ProviderStatus: 200, Data: map[string]int{"value": 55}}}
	challenge := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	const origin = "https://registry.example"
	token, err := signer.Issue("runtime", challenge, origin, descriptor, connection, request, result)
	if err != nil {
		t.Fatal(err)
	}
	encoded, signed, ok := strings.Cut(token, ".")
	payload, payloadErr := base64.RawURLEncoding.DecodeString(encoded)
	signature, sigErr := base64.RawURLEncoding.DecodeString(signed)
	if !ok || payloadErr != nil || sigErr != nil ||
		!ed25519.Verify(key.Public().(ed25519.PublicKey), append([]byte(mcpAttributionDomain), payload...), signature) {
		t.Fatal("expected one domain-bound signature")
	}
	var claims mcpAttributionClaims
	if err := strictJSON(payload, &claims); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(`{"value":55}`))
	if claims.Issuer != "read-bridge" || claims.Audience != "runtime" || claims.Nonce != challenge ||
		claims.ExpiresAt-claims.IssuedAt != 60 || claims.ConnectionID != connection.ID || claims.Recipient != recipient ||
		claims.RegistryOrigin != origin || claims.CatalogID != "aurora" || claims.ContractSHA256 != contract ||
		claims.GrantRevision != 2 || claims.InvocationID != "invocation" || claims.Operation != op.Name ||
		string(claims.Arguments) != string(request.Arguments) || claims.ResultSHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("wrong signed claims: %+v", claims)
	}
	for _, name := range []string{"rebound", "foreign-recipient", "wrong-invocation", "failed-status", "write", "duplicate-argument", "invalid-nonce"} {
		t.Run(name, func(t *testing.T) {
			bound, call, outcome, target, nonce := connection, request, result, descriptor, challenge
			switch name {
			case "rebound":
				bound.GrantRevision++
			case "foreign-recipient":
				call.Recipient.SubjectID = "another-installation"
			case "wrong-invocation":
				outcome.InvocationID = "another-invocation"
			case "failed-status":
				outcome.Status = "failed"
			case "write":
				write := op
				write.Risk = domain.RiskWrite
				target.Operations = []domain.Operation{write}
			case "duplicate-argument":
				call.Arguments = json.RawMessage(`{"latitude":55,"latitude":0}`)
			case "invalid-nonce":
				nonce = "invalid"
			}
			value, err := signer.Issue("runtime", nonce, origin, target, bound, call, outcome)
			if value != "" || !errors.Is(err, ErrAttributionUnavailable) {
				t.Fatalf("expected no signature, got %v", err)
			}
		})
	}
}
