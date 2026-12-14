package central

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
)

// The t1 validity window and derivation are part of the stored identity.
// A different window or derivation requires its own format and namespace.
const (
	timedAttemptIDPrefix  = "t1."
	timedAttemptPrefix    = "connection-create-timed-v1:"
	timedAttemptFloorKey  = "connection-create-timed-floor-v1"
	timedBindingPrefix    = "connection-create-binding-v1:"
	timedAttemptLifetime  = time.Hour
	timedAttemptClockSkew = 2 * time.Minute
	maxCreateTimestamp    = 253402300799 // Last second of year 9999.
)

var errCreateAttemptExpired = errors.New("connection attempt expired")

type createAttemptTiming struct {
	issuedAt  int64
	expiresAt int64
}

// NewTimedCreateAttemptID opts into time-limited Create and long-lived cleanup
// through CancelCreate. The host retains the attempt tuple after enrollment.
func NewTimedCreateAttemptID() (string, error) {
	return newTimedCreateAttemptID(time.Now())
}

func newTimedCreateAttemptID(now time.Time) (string, error) {
	var random [createAttemptSize]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	stamp := now.Unix()
	if stamp <= 0 || stamp > maxCreateTimestamp-int64(timedAttemptLifetime/time.Second) {
		return "", errCreateAttemptExpired
	}
	return encodeTimedCreateValue(timedAttemptIDPrefix, stamp, random), nil
}

func encodeTimedCreateValue(prefix string, stamp int64, value [createAttemptSize]byte) string {
	var raw [8 + createAttemptSize]byte
	binary.BigEndian.PutUint64(raw[:8], uint64(stamp))
	copy(raw[8:], value[:])
	return prefix + base64.RawURLEncoding.EncodeToString(raw[:])
}

func decodeTimedCreateValue(value, prefix string) (int64, bool) {
	encoded, ok := strings.CutPrefix(value, prefix)
	if !ok || len(encoded) != base64.RawURLEncoding.EncodedLen(8+createAttemptSize) {
		return 0, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) != 8+createAttemptSize {
		return 0, false
	}
	stamp := binary.BigEndian.Uint64(raw[:8])
	return int64(stamp), stamp > 0 && stamp <= maxCreateTimestamp
}

func (a CreateAttempt) timing() createAttemptTiming {
	issued, ok := decodeTimedCreateValue(a.AttemptID, timedAttemptIDPrefix)
	lifetime := int64(timedAttemptLifetime / time.Second)
	if !ok || issued > maxCreateTimestamp-lifetime {
		return createAttemptTiming{}
	}
	return createAttemptTiming{issuedAt: issued, expiresAt: issued + lifetime}
}

func (a CreateAttempt) timedConnectionID(installation string) string {
	// The partitioned key includes the authenticated installation, exact
	// recipient and full attempt ID. Excluding the catalog/contract here
	// prevents a conflicting request from acquiring a second handle.
	digest := sha256.Sum256([]byte(a.key(installation)))
	// Keep the same 48 hexadecimal characters required by hosted setup.
	return hex.EncodeToString(digest[:24])
}

func timedCreateFloor(state VaultState) (int64, error) {
	raw, ok := state.Extensions[timedAttemptFloorKey]
	if !ok {
		return 0, nil
	}
	var floor int64
	if !strict(raw, &floor) || floor <= 0 || floor > maxCreateTimestamp {
		return 0, ErrVaultState
	}
	return floor, nil
}

func advanceTimedCreateFloor(state *VaultState, expiresAt int64) {
	if state.Extensions == nil {
		state.Extensions = make(map[string]json.RawMessage)
	}
	state.Extensions[timedAttemptFloorKey] = strconv.AppendInt(nil, expiresAt, 10)
}

func (t createAttemptTiming) admit(now time.Time, floor int64) error {
	if t.expiresAt <= max(now.Unix(), floor) {
		return errCreateAttemptExpired
	}
	if t.issuedAt > now.Add(timedAttemptClockSkew).Unix() {
		return auth.ErrDenied
	}
	return nil
}

func prepareTimedCreate(state *VaultState, now time.Time, timing createAttemptTiming) error {
	floor, err := timedCreateFloor(*state)
	if err != nil {
		return err
	}
	if err := timing.admit(now, floor); err != nil {
		return err
	}
	_, err = pruneTimedCreateAttempts(state, now)
	return err
}

// Report expiry only once it is durable, including when an unknown late
// Create is the first request that observes this deadline.
func fenceExpiredTimedCreate(vault *Vault, expiresAt int64) error {
	state, err := vault.View()
	if err != nil {
		return err
	}
	floor, err := timedCreateFloor(state)
	if err != nil {
		return err
	}
	if expiresAt > floor {
		err = vault.Update(func(state *VaultState) error {
			floor, err := timedCreateFloor(*state)
			if err == nil && expiresAt > floor {
				advanceTimedCreateFloor(state, expiresAt)
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return errCreateAttemptExpired
}

// Retire the timed metadata and already closed timed bindings only. The
// watermark advances in the same vault update as reclamation, so a clock
// rollback cannot re-admit an attempt whose marker has been removed.
func pruneTimedCreateAttempts(state *VaultState, now time.Time) (bool, error) {
	floor, err := timedCreateFloor(*state)
	if err != nil {
		return false, err
	}
	cutoff, advanced := max(floor, now.Unix()), floor
	changed := false
	for key, raw := range state.Extensions {
		if !strings.HasPrefix(key, timedAttemptPrefix) {
			continue
		}
		var record createAttemptRecord
		if !strict(raw, &record) || record.ExpiresAt <= 0 || record.ExpiresAt > maxCreateTimestamp {
			return false, ErrVaultState
		}
		if record.ExpiresAt <= cutoff {
			delete(state.Extensions, key)
			advanced = max(advanced, record.ExpiresAt)
			changed = true
		}
	}
	for key := range state.Extensions {
		id, ok := strings.CutPrefix(key, timedBindingPrefix)
		if !ok {
			continue
		}
		expiresAt, _, err := timedBindingExpiry(*state, id)
		record, exists := state.Connections[id]
		if err != nil || !exists || record.Public.ID != id {
			return false, ErrVaultState
		}
		if expiresAt > cutoff || record.Public.Status != "disconnected" || record.Binding.Enabled || record.TransactionID != "" ||
			record.Token.AccessToken != "" || record.Token.RefreshToken != "" || record.Public.AuthorizationURL != "" ||
			state.Extensions[providerRevocationKey(id)] != nil || state.Extensions[manualTokenKey(id)] != nil {
			continue
		}
		delete(state.Connections, id)
		delete(state.Extensions, key)
		advanced = max(advanced, expiresAt)
		changed = true
	}
	if advanced != floor {
		advanceTimedCreateFloor(state, advanced)
	}
	return changed, nil
}

func timedBindingExpiry(state VaultState, id string) (int64, bool, error) {
	raw, ok := state.Extensions[timedBindingPrefix+id]
	if !ok {
		return 0, false, nil
	}
	var expiry int64
	if !isLowerHex(id, 48) || !strict(raw, &expiry) || expiry <= 0 || expiry > maxCreateTimestamp {
		return 0, true, ErrVaultState
	}
	return expiry, true, nil
}

// Called under the installation authorization fence. An active timed
// connection remains recoverable by its derived ID even without a marker.
func (s *Server) cancelTimedCreateAttempt(state VaultState, i auth.Installation, a CreateAttempt, timing createAttemptTiming) (CredentialRecord, error) {
	key, id := a.key(i.ID), a.timedConnectionID(i.ID)
	saved, exists, err := savedCreateAttempt(state, key, a)
	if err != nil {
		return CredentialRecord{}, err
	}
	if _, known := state.Connections[id]; known {
		expiry, timed, err := timedBindingExpiry(state, id)
		if err != nil || !timed || expiry != timing.expiresAt || exists && saved.ConnectionID != id {
			return CredentialRecord{}, ErrVaultState
		}
		return attemptConnection(state, createAttemptRecord{ConnectionID: id}, i.ID, a)
	}
	if exists {
		if saved.ConnectionID != "" {
			return CredentialRecord{}, ErrVaultState
		}
		return CredentialRecord{}, nil
	}
	floor, err := timedCreateFloor(state)
	if err != nil || timing.expiresAt <= floor {
		return CredentialRecord{}, err
	}
	if err := timing.admit(s.now(), floor); err != nil && !errors.Is(err, errCreateAttemptExpired) {
		return CredentialRecord{}, err
	}
	err = updateCreateAttempt(s.config.Vault, func(state *VaultState) error {
		now := s.now()
		if _, known := state.Connections[id]; known {
			return auth.ErrDenied
		}
		if _, err := pruneTimedCreateAttempts(state, now); err != nil {
			return err
		}
		floor, err := timedCreateFloor(*state)
		if err != nil {
			return err
		}
		if err = timing.admit(now, floor); errors.Is(err, errCreateAttemptExpired) {
			// Even a marker-free cancellation commits the time fence: the
			// absent attempt cannot become valid after a clock rollback.
			if timing.expiresAt > floor {
				advanceTimedCreateFloor(state, timing.expiresAt)
			}
			return nil
		}
		if err != nil {
			return err
		}
		return storeCreateAttempt(state, i.ID, key,
			createAttemptRecord{CatalogID: a.CatalogID, ContractSHA256: a.ContractSHA256, ExpiresAt: timing.expiresAt})
	})
	return CredentialRecord{}, err
}
