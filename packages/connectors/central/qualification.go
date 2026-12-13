package central

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

// QualificationAdmission is an operator-configured, temporary connector trial for
// one existing installation and one trusted host principal. It never changes
// public availability or grants a consumer permission to configure admission.
type QualificationAdmission struct {
	ID             string    `json:"id"`
	Revision       uint64    `json:"revision"`
	CatalogID      string    `json:"catalog_id"`
	InstallationID string    `json:"installation_id"`
	Recipient      Recipient `json:"recipient"`
	ExpiresAt      time.Time `json:"expires_at"`
}

const gmailReadScope = "https://www.googleapis.com/auth/gmail.readonly"
const gmailComposeScope = "https://www.googleapis.com/auth/gmail.compose"
const driveMCPQualificationCatalogID = "google-drive-mcp"

type qualificationProfile struct {
	provider   string
	scopes     []string
	operations map[string]domain.Risk
}

var qualificationProfiles = map[string]qualificationProfile{
	"gmail": {
		provider: "gmail",
		scopes:   []string{gmailReadScope, gmailComposeScope},
		operations: map[string]domain.Risk{
			"outreach.gmail.messages.list":   domain.RiskRead,
			"outreach.gmail.messages.get":    domain.RiskRead,
			"outreach.gmail.threads.get":     domain.RiskRead,
			"outreach.gmail.attachments.get": domain.RiskRead,
			"outreach.gmail.drafts.create":   domain.RiskDraft,
			"outreach.gmail.drafts.send":     domain.RiskPublish,
			"outreach.gmail.messages.send":   domain.RiskPublish,
		},
	},
	driveMCPQualificationCatalogID: {
		provider: oauth.GoogleDriveMCPProvider,
		scopes:   []string{oauth.GoogleDriveMCPReadOnlyScope},
		operations: map[string]domain.Risk{
			"files.google_drive_mcp.search":    domain.RiskRead,
			"files.google_drive_mcp.files.get": domain.RiskRead,
		},
	},
}

func qualificationSupported(catalogID string) bool {
	_, ok := qualificationProfiles[catalogID]
	return ok
}

func validQualification(q QualificationAdmission) bool {
	return domain.ValidResourceID(q.ID) && q.Revision > 0 && qualificationSupported(q.CatalogID) &&
		validHash(q.InstallationID) && recipientValid(q.Recipient) &&
		!strings.Contains(q.Recipient.WorkspaceID, "*") && !strings.Contains(q.Recipient.SubjectID, "*") && !q.ExpiresAt.IsZero()
}

func qualificationHash(q QualificationAdmission) string {
	raw, _ := json.Marshal(q)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

// Validate the fixed catalog surface, not just a count of arbitrary tools.
func qualificationDescriptor(d Descriptor) bool {
	profile, ok := qualificationProfiles[d.Item.ID]
	if !ok || d.Item.Provider != profile.provider || d.Item.Auth != "oauth" ||
		d.Setup != (Setup{Mode: "oauth", CredentialCustody: "service", Execution: "service", Interaction: "hosted"}) ||
		len(d.Operations) != len(profile.operations) {
		return false
	}
	driveMCP := d.Item.ID == driveMCPQualificationCatalogID
	if driveMCP && (d.Item.Capability != string(domain.Files) || len(d.Item.AgentTools) != 0) {
		return false
	}
	seen := map[string]bool{}
	for _, op := range d.Operations {
		risk, ok := profile.operations[op.Name]
		if !ok || seen[op.Name] || op.Risk != risk || op.Provider != profile.provider ||
			op.Mode != domain.OperationTyped || op.InternalOnly ||
			(driveMCP && !slices.Equal(profile.scopes, op.RequiredScopes)) {
			return false
		}
		seen[op.Name] = true
	}
	return true
}

type qualificationTrial struct {
	admission QualificationAdmission
	registry  *Registry
}

func qualificationProviderAllowed(catalogID string, providers map[string]oauth.Provider) bool {
	profile := qualificationProfiles[catalogID]
	p := providers[profile.provider]
	if p.ID != profile.provider || !p.PKCE || len(p.Scopes) != len(profile.scopes) {
		return false
	}
	for _, scope := range profile.scopes {
		if !slices.Contains(p.Scopes, scope) {
			return false
		}
	}
	if catalogID == driveMCPQualificationCatalogID {
		legacy := providers["google_drive"]
		return p.AppID != "" && p.ClientID != "" &&
			(legacy.ID == "" || p.AppID != legacy.AppID && p.ClientID != legacy.ClientID)
	}
	return true
}

func prepareQualifications(gmail *QualificationAdmission, configured []QualificationAdmission, registry *Registry, providers map[string]oauth.Provider, now time.Time) (map[string]qualificationTrial, error) {
	if gmail != nil {
		if gmail.CatalogID != "gmail" {
			return nil, auth.ErrDenied
		}
		configured = append([]QualificationAdmission{*gmail}, configured...)
	}
	if len(configured) > len(qualificationProfiles) {
		return nil, auth.ErrDenied
	}
	trials := map[string]qualificationTrial{}
	ids, catalogs := map[string]bool{}, map[string]bool{}
	for _, rule := range configured {
		rule.ExpiresAt = rule.ExpiresAt.UTC()
		if !validQualification(rule) || rule.ExpiresAt.After(now.Add(24*time.Hour)) || ids[rule.ID] || catalogs[rule.CatalogID] {
			return nil, auth.ErrDenied
		}
		ids[rule.ID], catalogs[rule.CatalogID] = true, true
		// An expired row stays closed for this service lifetime, even after
		// clock rollback. Its provider prerequisites no longer apply.
		if !now.Before(rule.ExpiresAt) {
			continue
		}
		d, ok := registry.Lookup(rule.CatalogID)
		if !ok || !qualificationDescriptor(d) || !qualificationProviderAllowed(rule.CatalogID, providers) {
			return nil, auth.ErrDenied
		}
		if rule.CatalogID == driveMCPQualificationCatalogID && d.Item.Available {
			return nil, auth.ErrDenied
		}
		d.Item.Available, d.Item.UnavailableReason = true, ""
		private, err := NewRegistry(rule.Revision, registry.keyID, registry.key, []Descriptor{d})
		if err != nil {
			return nil, err
		}
		trials[rule.CatalogID] = qualificationTrial{rule, private}
	}
	return trials, nil
}

func (q qualificationTrial) admits(installation string, recipient Recipient, now time.Time) bool {
	return q.registry != nil && q.admission.InstallationID == installation &&
		q.admission.Recipient == recipient && now.Before(q.admission.ExpiresAt)
}

func (s *Server) qualificationCatalog(i auth.Installation, recipient Recipient, catalogID string) (SignedCatalog, error) {
	trial := s.qualifications[catalogID]
	if !trial.admits(i.ID, recipient, s.now()) {
		return SignedCatalog{}, auth.ErrDenied
	}
	rule := trial.admission
	var result SignedCatalog
	err := s.config.Auth.WithCentralInstallation(i, func() error {
		now := s.now().UTC()
		if !trial.admits(i.ID, recipient, now) {
			return auth.ErrDenied
		}
		expiry := now.Add(catalogLifetime)
		if rule.ExpiresAt.Before(expiry) {
			expiry = rule.ExpiresAt
		}
		payload, err := json.Marshal(Catalog{Protocol: Protocol, Revision: rule.Revision, IssuedAt: now, ExpiresAt: expiry, Connectors: trial.registry.descriptors, Qualification: &rule})
		if err != nil {
			return err
		}
		result = SignedCatalog{KeyID: trial.registry.keyID, Payload: payload, Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(trial.registry.key, payload))}
		if !trial.admits(i.ID, recipient, s.now()) {
			return auth.ErrDenied
		}
		return nil
	})
	return result, err
}
