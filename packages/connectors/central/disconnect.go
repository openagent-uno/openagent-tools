package central

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

type ProviderRevocation string

const (
	RevocationConfirmed   ProviderRevocation = "confirmed"
	RevocationFailed      ProviderRevocation = "failed"
	RevocationUnsupported ProviderRevocation = "unsupported"
	RevocationUnavailable ProviderRevocation = "unavailable"
)

func (outcome ProviderRevocation) valid() bool {
	return outcome == RevocationConfirmed || outcome == RevocationFailed ||
		outcome == RevocationUnsupported || outcome == RevocationUnavailable
}

type DisconnectResult struct {
	Connection         Connection         `json:"connection"`
	ProviderRevocation ProviderRevocation `json:"provider_revocation"`
}

func providerRevocationKey(id string) string {
	return "provider-revocation-v1:" + id
}

func setProviderRevocation(state *VaultState, key string, outcome ProviderRevocation) {
	if state.Extensions == nil {
		state.Extensions = make(map[string]json.RawMessage)
	}
	state.Extensions[key], _ = json.Marshal(outcome)
}

// disconnect removes execution access and credentials in one durable update.
// Only an explicitly requested, configured revocation retains the grant in
// memory for provider IO. A crash or uncertain outcome leaves the failed marker
// and the disconnected handle, with no automatic provider retry.
func (s *Server) disconnect(ctx context.Context, i auth.Installation, record CredentialRecord, withProvider bool) (DisconnectResult, error) {
	id := record.Public.ID
	key := providerRevocationKey(id)
	provider := record.Binding.Provider
	supported := withProvider && oauth.SupportsGrantRevocation(s.config.Auth.Providers[provider])
	var result DisconnectResult
	var token oauth.Token
	err := s.config.Auth.WithCentralInstallation(i, func() error {
		if record.Public.Status == "disconnected" {
			result.Connection = record.Public
			if !withProvider {
				return nil
			}
			state, err := s.config.Vault.View()
			if err != nil {
				return err
			}
			if json.Unmarshal(state.Extensions[key], &result.ProviderRevocation) != nil || !result.ProviderRevocation.valid() {
				result.ProviderRevocation = RevocationUnavailable
			}
			return nil
		}
		return s.config.Vault.Update(func(state *VaultState) error {
			current, exists := state.Connections[id]
			if !exists || current.Installation != i.ID || current.Public.Recipient != record.Public.Recipient ||
				current.Public.GrantRevision != record.Public.GrantRevision || current.Binding.Provider != provider {
				return auth.ErrDenied
			}
			if withProvider {
				switch {
				case !supported:
					result.ProviderRevocation = RevocationUnsupported
				case current.Token.AccessToken == "":
					result.ProviderRevocation = RevocationUnavailable
				default:
					result.ProviderRevocation = RevocationFailed
					token = current.Token
				}
				setProviderRevocation(state, key, result.ProviderRevocation)
			}
			current.Public.Status = "disconnected"
			current.Public.AuthorizationURL = ""
			current.Public.GrantRevision++
			current.Binding.Enabled = false
			current.Token = oauth.Token{}
			current.TransactionID = ""
			delete(state.Extensions, manualTokenKey(id))
			state.Connections[id] = current
			pruneElicitations(state, s.now(), id)
			result.Connection = current.Public
			return nil
		})
	})
	if err != nil || token.AccessToken == "" {
		return result, err
	}
	configured, err := s.config.Auth.RevokeCentralGrant(ctx, i, provider, token)
	if err != nil {
		return result, nil
	}
	outcome := RevocationConfirmed
	if !configured {
		outcome = RevocationUnsupported
	}
	err = s.config.Auth.WithCentralInstallation(i, func() error {
		return s.config.Vault.Update(func(state *VaultState) error {
			setProviderRevocation(state, key, outcome)
			return nil
		})
	})
	if err == nil {
		result.ProviderRevocation = outcome
	}
	if errors.Is(err, auth.ErrDenied) {
		return result, err
	}
	return result, nil
}
