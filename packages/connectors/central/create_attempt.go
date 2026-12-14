package central

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const (
	cancelCreatePath                 = "/v1/execution/connections/cancel-create"
	createAttemptPrefix              = "connection-create-v1:"
	createAttemptSize                = 32
	maxCreateAttempts                = 10000
	maxCreateAttemptsPerInstallation = 1000
)

var errCreateAttemptCapacity = errors.New("connection attempt capacity")

// CreateAttempt identifies one host-authorized enrollment without carrying its
// configuration or credentials. The broker scopes it to the signing installation.
type CreateAttempt struct {
	AttemptID      string    `json:"attempt_id"`
	CatalogID      string    `json:"catalog_id"`
	ContractSHA256 string    `json:"contract_sha256"`
	Recipient      Recipient `json:"recipient"`
}

// CancelCreateResult confirms durable cancellation. An empty ConnectionID means
// no binding remains and future creates for the attempt are denied.
type CancelCreateResult struct {
	Canceled     bool   `json:"canceled"`
	ConnectionID string `json:"connection_id,omitempty"`
}

// NewCreateAttemptID returns a random ID to persist before the first Create.
func NewCreateAttemptID() (string, error) {
	var value [createAttemptSize]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value[:]), nil
}

func validCreateAttemptID(id string) bool {
	if strings.HasPrefix(id, timedAttemptIDPrefix) {
		return (CreateAttempt{AttemptID: id}).timing().expiresAt != 0
	}
	if len(id) != base64.RawURLEncoding.EncodedLen(createAttemptSize) {
		return false
	}
	value, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return err == nil && len(value) == createAttemptSize
}

func (a CreateAttempt) valid() bool {
	return validCreateAttemptID(a.AttemptID) && domain.ValidResourceID(a.CatalogID) &&
		validHash(a.ContractSHA256) && recipientValid(a.Recipient)
}

func (a CreateAttempt) key(installation string) string {
	// Catalog and contract are compared within the record. A changed catalog
	// or contract must not give the same recipient a second use of the ID.
	scope := struct {
		Installation string
		Recipient    Recipient
		AttemptID    string
	}{installation, a.Recipient, a.AttemptID}
	data, _ := json.Marshal(scope)
	return createAttemptPartition(installation, a.namespace()) + createDigest(data)
}

func (a CreateAttempt) namespace() string {
	if strings.HasPrefix(a.AttemptID, timedAttemptIDPrefix) {
		return timedAttemptPrefix
	}
	return createAttemptPrefix
}

func createAttemptPartition(installation, namespace string) string {
	return namespace + createDigest([]byte(installation)) + ":"
}

func createDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (r CreateRequest) attempt() CreateAttempt {
	return CreateAttempt{AttemptID: r.AttemptID, CatalogID: r.CatalogID, ContractSHA256: r.ContractSHA256, Recipient: r.Recipient}
}

func (r CreateRequest) attemptDigest() (string, error) {
	r.Operations = slices.Clone(r.Operations)
	slices.Sort(r.Operations)
	if len(r.Config) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(r.Config))
		decoder.UseNumber()
		var config map[string]any
		if err := decoder.Decode(&config); err != nil {
			return "", err
		}
		var err error
		if r.Config, err = json.Marshal(config); err != nil {
			return "", err
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	defer clear(data)
	return createDigest(data), nil
}

type createAttemptRecord struct {
	CatalogID      string `json:"catalog_id"`
	ContractSHA256 string `json:"contract_sha256"`
	BodySHA256     string `json:"body_sha256,omitempty"`
	ConnectionID   string `json:"connection_id,omitempty"`
	ExpiresAt      int64  `json:"expires_at,omitempty"`
}

func savedCreateAttempt(state VaultState, key string, a CreateAttempt) (createAttemptRecord, bool, error) {
	raw, ok := state.Extensions[key]
	if !ok {
		return createAttemptRecord{}, false, nil
	}
	var record createAttemptRecord
	if !strict(raw, &record) || record.CatalogID != a.CatalogID || record.ContractSHA256 != a.ContractSHA256 ||
		record.ExpiresAt != a.timing().expiresAt {
		return createAttemptRecord{}, true, auth.ErrDenied
	}
	if record.ConnectionID == "" && record.BodySHA256 != "" ||
		record.ConnectionID != "" && (!domain.ValidResourceID(record.ConnectionID) || !validHash(record.BodySHA256)) {
		return createAttemptRecord{}, true, ErrVaultState
	}
	return record, true, nil
}

func createAttemptCapacity(state VaultState, installation, namespace string) error {
	partition := createAttemptPartition(installation, namespace)
	total, owned := 0, 0
	for k := range state.Extensions {
		if strings.HasPrefix(k, namespace) {
			total++
			if strings.HasPrefix(k, partition) {
				owned++
			}
		}
	}
	if total >= maxCreateAttempts || owned >= maxCreateAttemptsPerInstallation {
		return errCreateAttemptCapacity
	}
	return nil
}

func storeCreateAttempt(state *VaultState, installation, key string, record createAttemptRecord) error {
	if _, exists := state.Extensions[key]; exists {
		return auth.ErrDenied
	}
	namespace := createAttemptPrefix
	if record.ExpiresAt != 0 {
		namespace = timedAttemptPrefix
	}
	if err := createAttemptCapacity(*state, installation, namespace); err != nil {
		return err
	}
	if state.Extensions == nil {
		state.Extensions = make(map[string]json.RawMessage)
	}
	state.Extensions[key], _ = json.Marshal(record)
	return nil
}

// The vault intentionally sanitizes callback errors. Preserve only the fixed
// bounded admission categories for callers scheduling a new attempt.
func updateCreateAttempt(vault *Vault, change func(*VaultState) error) error {
	var rejected error
	err := vault.Update(func(state *VaultState) error {
		err := change(state)
		if errors.Is(err, errCreateAttemptCapacity) || errors.Is(err, errCreateAttemptExpired) {
			rejected = err
		}
		return err
	})
	if rejected != nil {
		return rejected
	}
	return err
}

func attemptConnection(state VaultState, saved createAttemptRecord, installation string, a CreateAttempt) (CredentialRecord, error) {
	record, exists := state.Connections[saved.ConnectionID]
	if !exists || record.Installation != installation || record.Public.ID != saved.ConnectionID ||
		record.Public.Recipient != a.Recipient || record.Public.CatalogID != a.CatalogID ||
		record.Public.ContractSHA256 != a.ContractSHA256 {
		return CredentialRecord{}, auth.ErrDenied
	}
	return record, nil
}

func (s *Server) replayCreate(i auth.Installation, a CreateAttempt, bodySHA256 string) (Connection, bool, error) {
	var record CredentialRecord
	var found bool
	err := s.config.Auth.WithCentralInstallation(i, func() error {
		state, err := s.config.Vault.View()
		if err != nil {
			return err
		}
		if timing := a.timing(); timing.expiresAt != 0 {
			if err := prepareTimedCreate(&state, s.now(), timing); err != nil {
				if errors.Is(err, errCreateAttemptExpired) {
					return fenceExpiredTimedCreate(s.config.Vault, timing.expiresAt)
				}
				return err
			}
		}
		saved, exists, err := savedCreateAttempt(state, a.key(i.ID), a)
		found = exists
		if err != nil {
			return err
		}
		if !exists {
			return createAttemptCapacity(state, i.ID, a.namespace())
		}
		if saved.ConnectionID == "" || saved.BodySHA256 != bodySHA256 {
			return auth.ErrDenied
		}
		record, err = attemptConnection(state, saved, i.ID, a)
		return err
	})
	if err != nil || !found {
		return Connection{}, found, err
	}
	if record.Public.Status != "disconnected" {
		if _, err := s.current(record); err != nil {
			return Connection{}, true, err
		}
	}
	// Hosted links have their own lifetime. Status revalidates them through
	// their existing custody and recipient checks.
	record.Public.AuthorizationURL = ""
	return record.Public, true, nil
}

func centralCreateFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, errCreateAttemptCapacity) {
		centralFail(w, 409, "connection_attempt_capacity")
		return
	}
	if errors.Is(err, errCreateAttemptExpired) {
		centralFail(w, 409, "connection_attempt_expired")
		return
	}
	centralFail(w, 409, "connection_not_admitted")
}

func (s *Server) cancelCreate(ctx context.Context, i auth.Installation, a CreateAttempt) (CancelCreateResult, error) {
	var record CredentialRecord
	err := s.config.Auth.WithCentralInstallation(i, func() error {
		state, err := s.config.Vault.View()
		if err != nil {
			return err
		}
		if timing := a.timing(); timing.expiresAt != 0 {
			record, err = s.cancelTimedCreateAttempt(state, i, a, timing)
			return err
		}
		key := a.key(i.ID)
		saved, exists, err := savedCreateAttempt(state, key, a)
		if err != nil {
			return err
		}
		if exists {
			if saved.ConnectionID != "" {
				record, err = attemptConnection(state, saved, i.ID, a)
			}
			return err
		}
		return updateCreateAttempt(s.config.Vault, func(state *VaultState) error {
			// This cannot overwrite a committed enrollment, even if another
			// server object shares the same in-process vault.
			return storeCreateAttempt(state, i.ID, key, createAttemptRecord{CatalogID: a.CatalogID, ContractSHA256: a.ContractSHA256})
		})
	})
	if err != nil {
		return CancelCreateResult{}, err
	}
	if record.Public.ID != "" {
		if _, err := s.disconnect(ctx, i, record, false); err != nil {
			return CancelCreateResult{}, err
		}
	}
	return CancelCreateResult{Canceled: true, ConnectionID: record.Public.ID}, nil
}

// CancelCreate disconnects an exact enrollment or durably prevents a late
// Create. It does not need current catalog admission or the original config.
func (c *Client) CancelCreate(ctx context.Context, a CreateAttempt) (CancelCreateResult, error) {
	if !a.valid() {
		return CancelCreateResult{}, auth.ErrDenied
	}
	var result CancelCreateResult
	if err := c.call(ctx, http.MethodPost, cancelCreatePath, a, &result, true); err != nil {
		return CancelCreateResult{}, err
	}
	if !result.Canceled || result.ConnectionID != "" && !domain.ValidResourceID(result.ConnectionID) {
		return CancelCreateResult{}, ErrInvalidResponse
	}
	return result, nil
}
