package central

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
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
	ResourceID     string    `json:"resource_id,omitempty"`
}

const gmailReadScope = "https://www.googleapis.com/auth/gmail.readonly"
const gmailComposeScope = "https://www.googleapis.com/auth/gmail.compose"
const driveMCPQualificationCatalogID = "google-drive-mcp"
const airtableMCPQualificationCatalogID = "airtable-mcp"
const vercelMCPQualificationCatalogID = "vercel-mcp"
const atlassianMCPQualificationCatalogID = "atlassian-mcp"
const notionMCPQualificationCatalogID = "notion-mcp"
const notionAPIQualificationCatalogID = "notion-api"
const miroAPIQualificationCatalogID = "miro-api"
const asanaAPIQualificationCatalogID = "asana-api"
const postHogAPIQualificationCatalogID = "posthog"
const linearMCPQualificationCatalogID = "linear-mcp"
const mondayMCPQualificationCatalogID = "monday-mcp"
const mondayAPIQualificationCatalogID = "monday-api"
const mondayMCPQualificationOperation = "files.monday_mcp.boards.get"

type qualificationProfile struct {
	provider           string
	scopes             []string
	operations         map[string]domain.Risk
	readOnlyCapability domain.Capability
	legacyProvider     string
}

func readQualification(provider, legacyProvider string, capability domain.Capability, scopes []string, operations ...string) qualificationProfile {
	risks := make(map[string]domain.Risk, len(operations))
	for _, name := range operations {
		risks[name] = domain.RiskRead
	}
	return qualificationProfile{provider: provider, scopes: scopes, operations: risks, readOnlyCapability: capability, legacyProvider: legacyProvider}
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
	vercelMCPQualificationCatalogID: readQualification(oauth.VercelMCPProvider, "", domain.Files,
		[]string{oauth.VercelMCPIdentityScope}, "files.vercel_mcp.projects.get"),
	airtableMCPQualificationCatalogID: readQualification(oauth.AirtableMCPProvider, "airtable", domain.Files,
		[]string{oauth.AirtableMCPReadScope}, "files.airtable_mcp.tables.list"),
	atlassianMCPQualificationCatalogID: readQualification(oauth.AtlassianMCPProvider, "atlassian", domain.Files,
		[]string{oauth.AtlassianMCPReadScope}, "files.atlassian_mcp.issues.get"),
	asanaAPIQualificationCatalogID: readQualification(oauth.AsanaAPIProvider, "asana", domain.Files,
		[]string{oauth.AsanaAPITasksScope}, "files.asana_api.tasks.get"),
	postHogAPIQualificationCatalogID: readQualification(oauth.PostHogAPIProvider, "", domain.Files,
		[]string{oauth.PostHogAPIProjectScope}, providers.PostHogProjectGet),
	oauth.DigitalOceanProvider: readQualification(oauth.DigitalOceanProvider, "", domain.Files,
		[]string{oauth.DigitalOceanProjectScope}, providers.DigitalOceanProjectOperation),
	oauth.TodoistProvider: readQualification(oauth.TodoistProvider, "", domain.Files,
		[]string{oauth.TodoistReadScope}, providers.TodoistProjectOperation),
	miroAPIQualificationCatalogID: readQualification(oauth.MiroAPIProvider, oauth.MiroMCPProvider, domain.Files,
		[]string{oauth.MiroAPIBoardsScope}, "files.miro_api.boards.get"),
	notionAPIQualificationCatalogID: readQualification(oauth.NotionAPIProvider, "notion", domain.Files,
		nil, "files.notion_api.pages.get"),
	notionMCPQualificationCatalogID: readQualification(oauth.NotionMCPProvider, "notion", domain.Files,
		[]string{oauth.NotionMCPScope}, "files.notion_mcp.pages.get"),
	driveMCPQualificationCatalogID: readQualification(oauth.GoogleDriveMCPProvider, "google_drive", domain.Files,
		[]string{oauth.GoogleDriveMCPReadOnlyScope},
		"files.google_drive_mcp.search", "files.google_drive_mcp.files.get"),
	"gmail-mcp": readQualification(oauth.GoogleGmailMCPProvider, "gmail", domain.Outreach,
		[]string{oauth.GoogleGmailMCPReadOnlyScope},
		"outreach.gmail_mcp.threads.search", "outreach.gmail_mcp.messages.get"),
	"google-calendar-mcp": readQualification(oauth.GoogleCalendarMCPProvider, "google_calendar", domain.Files,
		[]string{oauth.GoogleCalendarListScope, oauth.GoogleCalendarEventsReadOnlyScope},
		"files.google_calendar_mcp.calendars.list", "files.google_calendar_mcp.events.list"),
	"google-sheets-mcp": readQualification(oauth.GoogleSheetsMCPProvider, "", domain.Files,
		[]string{oauth.GoogleSheetsMCPReadOnlyScope}, "files.google_sheets_mcp.values.get"),
	"google-tasks-mcp": readQualification(oauth.GoogleTasksMCPProvider, "", domain.Files,
		[]string{oauth.GoogleTasksMCPReadOnlyScope},
		"files.google_tasks_mcp.task_lists.list", "files.google_tasks_mcp.tasks.list"),
	linearMCPQualificationCatalogID: readQualification(oauth.LinearMCPProvider, "", domain.Files,
		[]string{oauth.LinearMCPReadScope}, "files.linear_mcp.issues.get"),
	mondayAPIQualificationCatalogID: readQualification(oauth.MondayAPIProvider, oauth.MondayMCPProvider, domain.Files,
		[]string{oauth.MondayBoardsReadScope}, "files.monday_api.boards.get"),
	mondayMCPQualificationCatalogID: readQualification(oauth.MondayMCPProvider, "monday", domain.Files,
		[]string{oauth.MondayMCPReadScope}, mondayMCPQualificationOperation),
	"google-analytics": readQualification("google_analytics", "", domain.Ads,
		[]string{providers.GoogleAnalyticsReadScope},
		"ads.google_analytics.account_summaries.list", "ads.google_analytics.reports.run",
		"ads.google_analytics.realtime.run", "ads.google_analytics.metadata.get"),
}

func qualificationSupported(catalogID string) bool {
	_, ok := qualificationProfiles[catalogID]
	return ok
}

func validQualification(q QualificationAdmission) bool {
	return domain.ValidResourceID(q.ID) && q.Revision > 0 && qualificationSupported(q.CatalogID) &&
		validHash(q.InstallationID) && recipientValid(q.Recipient) &&
		!strings.Contains(q.Recipient.WorkspaceID, "*") && !strings.Contains(q.Recipient.SubjectID, "*") &&
		!q.ExpiresAt.IsZero() && q.validResource()
}

func (q QualificationAdmission) validResource() bool {
	if q.CatalogID == postHogAPIQualificationCatalogID {
		return providers.ValidPostHogProjectRef(q.ResourceID)
	}
	if q.CatalogID == oauth.TodoistProvider {
		return providers.ValidTodoistProjectID(q.ResourceID)
	}
	if q.CatalogID == oauth.DigitalOceanProvider {
		return providers.ValidDigitalOceanProjectID(q.ResourceID)
	}
	if q.CatalogID == asanaAPIQualificationCatalogID {
		return providers.ValidAsanaAPITaskGID(q.ResourceID)
	}
	if q.CatalogID == miroAPIQualificationCatalogID {
		return providers.ValidMiroAPIBoardID(q.ResourceID)
	}
	if q.CatalogID == notionAPIQualificationCatalogID {
		return providers.ValidNotionAPIPageID(q.ResourceID)
	}
	if q.CatalogID == vercelMCPQualificationCatalogID {
		return providers.ValidVercelMCPProjectRef(q.ResourceID)
	}
	if q.CatalogID != mondayMCPQualificationCatalogID && q.CatalogID != mondayAPIQualificationCatalogID {
		return q.ResourceID == ""
	}
	id, err := strconv.ParseInt(q.ResourceID, 10, 64)
	// monday.com represents board IDs as safe, positive JavaScript integers.
	return err == nil && id >= 1 && id <= 9_007_199_254_740_991 && strconv.FormatInt(id, 10) == q.ResourceID
}

func (q QualificationAdmission) permitsConfig(config json.RawMessage) bool {
	var key string
	switch q.CatalogID {
	case mondayAPIQualificationCatalogID, miroAPIQualificationCatalogID:
		key = "board_id"
	case notionAPIQualificationCatalogID:
		key = "page_id"
	case oauth.TodoistProvider, oauth.DigitalOceanProvider:
		key = "project_id"
	case asanaAPIQualificationCatalogID:
		key = "task_gid"
	case vercelMCPQualificationCatalogID, postHogAPIQualificationCatalogID:
		key = "project_ref"
	default:
		return true
	}
	var values map[string]string
	return q.validResource() && strict(config, &values) && len(values) == 1 && values[key] == q.ResourceID
}

func (q QualificationAdmission) permitsArguments(raw json.RawMessage) bool {
	var args map[string]json.RawMessage
	switch q.CatalogID {
	case asanaAPIQualificationCatalogID, mondayAPIQualificationCatalogID, miroAPIQualificationCatalogID, notionAPIQualificationCatalogID, vercelMCPQualificationCatalogID, postHogAPIQualificationCatalogID, oauth.TodoistProvider, oauth.DigitalOceanProvider:
		return strict(raw, &args) && args != nil && len(args) == 0
	case mondayMCPQualificationCatalogID:
		// Match exact decimal JSON against the signed resource. This also rejects
		// a string, another identifier, a duplicate key, or an extra argument.
		return q.validResource() && strict(raw, &args) && len(args) == 1 && string(args["board_id"]) == q.ResourceID
	default:
		return true
	}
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
	readOnly := profile.readOnlyCapability != ""
	if readOnly && (d.Item.Capability != string(profile.readOnlyCapability) || len(d.Item.AgentTools) != 0) {
		return false
	}
	seen := map[string]bool{}
	for _, op := range d.Operations {
		risk, ok := profile.operations[op.Name]
		if !ok || seen[op.Name] || op.Risk != risk || op.Provider != profile.provider ||
			op.Mode != domain.OperationTyped || op.InternalOnly ||
			(readOnly && !exactQualificationScopes(profile.scopes, op.RequiredScopes)) {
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
	if p.ID != profile.provider || (catalogID != notionAPIQualificationCatalogID && catalogID != miroAPIQualificationCatalogID && !p.PKCE) || !exactQualificationScopes(profile.scopes, p.Scopes) {
		return false
	}
	if profile.readOnlyCapability == "" {
		return true
	}
	legacy := providers[profile.legacyProvider]
	if p.AppID == "" || p.ClientID == "" || (legacy.ID != "" && (p.AppID == legacy.AppID || p.ClientID == legacy.ClientID)) {
		return false
	}
	if catalogID == notionAPIQualificationCatalogID {
		mcp := providers[oauth.NotionMCPProvider]
		return (mcp.ID == "" || mcp.AppID != p.AppID && mcp.ClientID != p.ClientID) &&
			oauth.SupportsGrantRevocation(p) && (oauth.Engine{}).ValidateConfiguration(p) == nil
	}
	if catalogID == asanaAPIQualificationCatalogID || catalogID == mondayAPIQualificationCatalogID || catalogID == miroAPIQualificationCatalogID ||
		catalogID == postHogAPIQualificationCatalogID || catalogID == oauth.TodoistProvider || catalogID == oauth.DigitalOceanProvider {
		return oauth.SupportsGrantRevocation(p) && (oauth.Engine{}).ValidateConfiguration(p) == nil
	}
	// Workspace MCP already checks Google OAuth targets in the engine. Apply the
	// same target boundary to Analytics here without changing its existing flow.
	if catalogID == "google-analytics" {
		return p.AuthorizationURL == "https://accounts.google.com/o/oauth2/v2/auth" &&
			p.TokenURL == "https://oauth2.googleapis.com/token" &&
			(p.RevocationURL == "" || p.RevocationURL == "https://oauth2.googleapis.com/revoke")
	}
	return true
}

func exactQualificationScopes(expected, actual []string) bool {
	if len(expected) != len(actual) {
		return false
	}
	for _, scope := range expected {
		if !slices.Contains(actual, scope) {
			return false
		}
	}
	return true
}

// Derive the private OAuth operation from the executing adapter while keeping
// the manual-token descriptor in both public feeds.
func boundPrivateOAuthDescriptor(executor Executor, public Descriptor, provider, operation, description string) (Descriptor, bool) {
	catalog, ok := executor.(interface {
		Operations(string) []domain.Operation
	})
	if !ok || public.Item.Provider != provider || public.Item.Auth != "token" {
		return Descriptor{}, false
	}
	for _, op := range catalog.Operations(provider) {
		if op.Name != operation {
			continue
		}
		item := public.Item
		item.Auth, item.Description = "oauth", description
		item.Available, item.UnavailableReason = false, ""
		item.SetupURL, item.SetupInstructions = "", ""
		item.ReadTools, item.AgentTools = []string{operation}, []string{}
		return Descriptor{
			Item: item, Operations: []domain.Operation{op},
			Setup: Setup{Mode: "oauth", CredentialCustody: "service", Execution: "service", Interaction: "hosted"},
		}, true
	}
	return Descriptor{}, false
}

func prepareQualifications(gmail *QualificationAdmission, configured []QualificationAdmission, registry *Registry, providerConfigs map[string]oauth.Provider, executor Executor, now time.Time) (map[string]qualificationTrial, error) {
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
		if !ok || !qualificationProviderAllowed(rule.CatalogID, providerConfigs) {
			return nil, auth.ErrDenied
		}
		switch rule.CatalogID {
		case oauth.TodoistProvider:
			d, ok = boundPrivateOAuthDescriptor(executor, d, oauth.TodoistProvider, providers.TodoistProjectOperation,
				"Read the name of one selected Todoist project.")
		case oauth.DigitalOceanProvider:
			d, ok = boundPrivateOAuthDescriptor(executor, d, oauth.DigitalOceanProvider, providers.DigitalOceanProjectOperation,
				"Read the identifier and name of the selected DigitalOcean project.")
		case postHogAPIQualificationCatalogID:
			d = privatePostHogDescriptor(d)
		}
		if !ok || !qualificationDescriptor(d) {
			return nil, auth.ErrDenied
		}
		if qualificationProfiles[rule.CatalogID].readOnlyCapability != "" && d.Item.Available && publicResourceKeys[rule.CatalogID] == "" {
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

// Compose the private OAuth surface from the existing reviewed token read.
// The shared signed registry still publishes the original token contract.
func privatePostHogDescriptor(d Descriptor) Descriptor {
	if d.Item.Auth != "token" {
		return Descriptor{}
	}
	for _, operation := range d.Operations {
		if operation.Name != providers.PostHogProjectGet {
			continue
		}
		operation = providers.PostHogBoundProjectRead(operation)
		d.Item.Auth = "oauth"
		d.Item.Description = operation.Description
		d.Item.Available = false
		d.Item.ReadTools, d.Item.AgentTools = []string{operation.Name}, []string{}
		d.Operations = []domain.Operation{operation}
		d.Setup = Setup{Mode: "oauth", CredentialCustody: "service", Execution: "service", Interaction: "hosted"}
		d.ContractSHA256 = ""
		return d
	}
	return Descriptor{}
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
