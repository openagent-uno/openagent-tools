package central

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/providers"
)

// Executor is server-owned. Network requests cannot inject an adapter, URL,
// credential or replacement operation description into this boundary.
type Executor interface {
	Tools(connectors.Binding) ([]domain.Operation, error)
	Invoke(context.Context, connectors.Call) (domain.Result, error)
}

type Config struct {
	Auth               *auth.Server
	Vault              *Vault
	Registry           *Registry
	Executor           Executor
	GmailQualification *QualificationAdmission
	Qualifications     []QualificationAdmission
	ResourceInputs     map[string]ResourceInput
}

type Server struct {
	config         Config
	gate           chan struct{}
	qualifications map[string]qualificationTrial
	resourceInputs map[string]ResourceInput
	now            func() time.Time
}

func NewServer(config Config) (*Server, error) {
	if config.Auth == nil || config.Vault == nil || config.Registry == nil || config.Executor == nil {
		return nil, errors.New("central service configuration is incomplete")
	}
	resourceInputs, err := prepareResourceInputs(config)
	if err != nil {
		return nil, err
	}
	config.ResourceInputs = nil
	if err := pruneTransientState(config.Vault, time.Now()); err != nil {
		return nil, err
	}
	qualifications, err := prepareQualifications(config.GmailQualification, config.Qualifications, config.Registry, config.Auth.Providers, time.Now())
	if err != nil {
		return nil, errors.New("central qualification configuration invalid")
	}
	// The prepared trials own their policy values and signed descriptors.
	config.GmailQualification = nil
	config.Qualifications = nil
	return &Server{config: config, gate: make(chan struct{}, 1), qualifications: qualifications, resourceInputs: resourceInputs, now: time.Now}, nil
}

// BuildDescriptors describes all compiled entries, but enables only explicit
// operator-qualified providers supported by this executor profile. Visibility
// is never evidence of provider approval. Shopify requires its separate privacy
// and rotation qualification and is not enrolled through central v1.
func BuildDescriptors(runtime *connectors.Runtime, qualified map[string]bool, providerConfigs map[string]oauth.Provider) []Descriptor {
	out := []Descriptor{}
	for _, entry := range connectors.Catalog() {
		item := entry.Item
		operations := []domain.Operation{}
		allowed := map[string]bool{}
		for _, name := range append(append([]string{}, item.ReadTools...), item.AgentTools...) {
			allowed[name] = true
		}
		for _, op := range runtime.Operations(item.Provider) {
			if allowed[op.Name] && !op.InternalOnly && op.Mode == domain.OperationTyped && op.Risk != domain.RiskRaw {
				operations = append(operations, op)
			}
		}
		item.ReadTools = []string{}
		item.AgentTools = []string{}
		for _, op := range operations {
			if op.Risk == domain.RiskRead {
				item.ReadTools = append(item.ReadTools, op.Name)
			} else {
				item.AgentTools = append(item.AgentTools, op.Name)
			}
		}
		publicResource := item.Provider == qualificationProfiles[item.ID].provider &&
			publicResourceProviderAllowed(item.ID, providerConfigs)
		keylessCandidate := item.Auth == "none" && (item.ID == providers.USGSEarthquakesProvider && item.Provider == providers.USGSEarthquakesProvider ||
			item.ID == providers.PegelOnlineID && item.Provider == providers.PegelOnlineProvider ||
			item.ID == providers.NWSProvider && item.Provider == providers.NWSProvider ||
			item.ID == providers.DWDWeatherWarningsProvider && item.Provider == providers.DWDWeatherWarningsProvider ||
			item.ID == providers.EnvironmentCanadaProvider && item.Provider == providers.EnvironmentCanadaProvider ||
			item.ID == providers.SMHIProvider && item.Provider == providers.SMHIProvider ||
			item.ID == providers.SwissPublicTransportProvider && item.Provider == providers.SwissPublicTransportProvider ||
			item.ID == providers.AuroraProvider && item.Provider == providers.AuroraProvider)
		item.Available = (item.Available || publicResource || keylessCandidate) && entry.NativeKind == "" && len(operations) > 0 && qualified[item.ID]
		if !item.Available {
			item.UnavailableReason = "Central execution has not been qualified for this connector."
		}
		if item.Auth != "none" && item.Auth != "oauth" &&
			(item.Auth != "token" || len(item.AgentTools) != 0) {
			item.Available = false
			item.UnavailableReason = "Central credential setup is not supported for this connector."
		}
		provider := providerConfigs[item.Provider]
		if item.Auth == "oauth" && (provider.ID == "" ||
			provider.ID == oauth.MondayMCPProvider && (!publicResource || !item.Available)) {
			item.Available = false
			item.UnavailableReason = "Official OAuth is not configured on this service."
		}
		if connectors.PrivateQualificationConfigValidator(item.Provider) != nil && (!publicResource || !item.Available) {
			item.Available = false
			item.UnavailableReason = entry.UnavailableReason
		}
		if item.Provider == "shopify" {
			item.Available = false
			item.UnavailableReason = "Central Shopify enrollment requires separate privacy and rotation qualification."
		}
		if item.Available {
			item.UnavailableReason = ""
		}
		interaction := "hosted"
		if item.Auth == "none" {
			interaction = "none"
		}
		if item.Available && item.ID == mondayMCPQualificationCatalogID {
			for index, operation := range operations {
				operations[index] = providers.MondayMCPBoardOperation(operation, true)
			}
		}
		descriptor := Descriptor{Item: item, Operations: operations, Setup: Setup{Mode: item.Auth, CredentialCustody: "service", Execution: "service", Interaction: interaction}}
		descriptor.ContractSHA256 = ComputeContract(descriptor)
		out = append(out, descriptor)
	}
	return out
}

func centralJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil || len(data) > 4<<20 {
		http.Error(w, "central_response_unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
func centralFail(w http.ResponseWriter, status int, code string) {
	centralJSON(w, status, map[string]string{"error": code})
}
func strict(data []byte, value any) bool {
	return strictJSON(data, value) == nil
}
func recipientValid(r Recipient) bool {
	return cleanText(r.WorkspaceID, 128) && cleanText(r.SubjectID, 256)
}
func cleanText(s string, n int) bool {
	if len(s) == 0 || len(s) > n || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}
func recipientKey(r Recipient) string { b, _ := json.Marshal(r); return string(b) }
func randomHandle() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/schema" {
		centralJSON(w, 200, json.RawMessage(ProtocolSchema()))
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/catalog" {
		w.Header().Add("Vary", SetupProfileHeader)
		centralJSON(w, 200, s.config.Registry.SnapshotForSetup(time.Now().UTC(), r.Header.Get(SetupProfileHeader)))
		return
	}
	if strings.HasPrefix(r.URL.Path, manualTokenPath) {
		s.manualToken(w, r)
		return
	}
	// All state and execution routes have installation signatures. Registration
	// and browser consent remain on the unchanged broker routes.
	if r.Method != http.MethodPost || !(strings.HasPrefix(r.URL.Path, "/v1/execution/connections") || r.URL.Path == "/v1/registry/qualification") {
		centralFail(w, 404, "not_found")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		centralFail(w, 413, "request_too_large")
		return
	}
	installation, err := s.config.Auth.AuthenticateInstallation(r, body)
	if err != nil {
		centralFail(w, 401, "invalid_installation_signature")
		return
	}
	if r.URL.Path == resourceInputPath {
		s.resourceInput(w, installation, body)
		return
	}
	if r.URL.Path == cancelCreatePath {
		var input CreateAttempt
		if len(body) > 4096 || !strict(body, &input) || !input.valid() {
			centralFail(w, 400, "invalid_request")
			return
		}
		if !s.enter(r.Context()) {
			centralFail(w, 503, "busy")
			return
		}
		defer s.leave()
		result, err := s.cancelCreate(r.Context(), installation, input)
		if err != nil {
			centralCreateFailure(w, err)
			return
		}
		centralJSON(w, 200, result)
		return
	}
	if r.URL.Path == "/v1/registry/qualification" {
		var input qualificationRequest
		if !strict(body, &input) || !recipientValid(input.Recipient) {
			centralFail(w, 400, "invalid_recipient")
			return
		}
		if input.CatalogID == "" { // Legacy requests selected Gmail implicitly.
			input.CatalogID = "gmail"
		}
		catalog, err := s.qualificationCatalog(installation, input.Recipient, input.CatalogID)
		if err != nil {
			centralFail(w, 409, "connection_not_admitted")
			return
		}
		centralJSON(w, 200, catalog)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "v1" || parts[1] != "execution" || parts[2] != "connections" {
		centralFail(w, 404, "not_found")
		return
	}
	if len(parts) == 3 {
		var input CreateRequest
		if !strict(body, &input) {
			centralFail(w, 400, "invalid_request")
			return
		}
		if !s.enter(r.Context()) {
			centralFail(w, 503, "busy")
			return
		}
		defer s.leave()
		connection, err := s.create(installation, input)
		if err != nil {
			centralCreateFailure(w, err)
			return
		}
		centralJSON(w, 201, connection)
		return
	}
	if len(parts) < 5 || !domain.ValidResourceID(parts[3]) {
		centralFail(w, 404, "not_found")
		return
	}
	id, action := parts[3], parts[4]
	if action == "invoke" && len(parts) == 5 {
		var input InvokeRequest
		if !strict(body, &input) || !recipientValid(input.Recipient) {
			centralFail(w, 400, "invalid_request")
			return
		}
		if !s.enter(r.Context()) {
			centralFail(w, 503, "busy")
			return
		}
		defer s.leave()
		result, err := s.invoke(r.Context(), installation, id, input)
		if err != nil {
			centralFail(w, 409, "invocation_not_admitted")
			return
		}
		centralJSON(w, 200, result)
		return
	}
	if action == "invocations" && len(parts) == 7 && parts[6] == "decision" && domain.ValidResourceID(parts[5]) {
		var input DecideElicitationRequest
		if !strict(body, &input) || !recipientValid(input.Recipient) || !validHash(input.ContractSHA256) ||
			input.GrantRevision == 0 || !domain.ValidResourceID(input.ElicitationID) || !input.Decision.Valid() {
			centralFail(w, 400, "invalid_request")
			return
		}
		if !s.enter(r.Context()) {
			centralFail(w, 503, "busy")
			return
		}
		defer s.leave()
		result, err := s.decideElicitation(r.Context(), installation, id, parts[5], input)
		if err != nil {
			centralFail(w, 409, "invocation_not_admitted")
			return
		}
		centralJSON(w, 200, result)
		return
	}
	var envelope invocationStatusRequest
	if !strict(body, &envelope) || !recipientValid(envelope.Recipient) ||
		envelope.Elicitation != "" && (action != "invocations" || len(parts) != 6 || envelope.Elicitation != ElicitationFormV1) {
		centralFail(w, 400, "invalid_recipient")
		return
	}
	input := envelope.Recipient
	if action == "invocations" && len(parts) == 6 && domain.ValidResourceID(parts[5]) {
		record, err := s.record(installation, id, input)
		if err != nil {
			centralFail(w, 404, "connection_not_found")
			return
		}
		d, err := s.current(record)
		if err != nil {
			centralFail(w, 409, "connection_not_ready")
			return
		}
		state, err := s.config.Vault.View()
		if err != nil {
			centralFail(w, 503, "vault_unavailable")
			return
		}
		key := record.Public.ID + ":" + parts[5]
		inv, ok := state.Invocations[key]
		if !ok {
			centralFail(w, 404, "invocation_not_found")
			return
		}
		result := InvocationResult{InvocationID: parts[5], Status: inv.Status}
		if inv.Status == "pending" {
			if envelope.Elicitation == ElicitationFormV1 {
				result, err = s.pendingInvocation(installation, record, d, parts[5])
				if err != nil {
					centralFail(w, 409, "invocation_not_admitted")
					return
				}
			} else if _, ok := validPendingElicitation(state, state.Connections[id], inv, key, s.now()); !ok {
				result.Status = "failed"
			}
		}
		centralJSON(w, 200, result)
		return
	}
	if len(parts) != 5 {
		centralFail(w, 404, "not_found")
		return
	}
	if action == "status" {
		record, err := s.record(installation, id, input)
		if err != nil {
			centralFail(w, 404, "connection_not_found")
			return
		}
		descriptor, err := s.current(record)
		if err != nil {
			centralFail(w, 409, "connection_not_ready")
			return
		}
		if descriptor.Item.Auth == "token" && record.Public.Status == "pending" {
			record, err = s.manualSetupStatus(installation, record)
			if err != nil {
				centralFail(w, 409, "connection_not_ready")
				return
			}
			centralJSON(w, 200, record.Public)
			return
		}
		if record.Public.Status == "pending" && record.TransactionID != "" {
			if !s.enter(r.Context()) {
				centralFail(w, 503, "busy")
				return
			}
			defer s.leave()
			record, err = s.record(installation, id, input)
			if err == nil && record.Public.Status == "pending" {
				var tx auth.Transaction
				tx, err = s.config.Auth.CentralTransaction(installation, record.TransactionID, recipientKey(input))
				if err == nil && tx.Status == "ready" {
					record, err = s.complete(r.Context(), installation, record)
				}
			}
			if err != nil {
				centralFail(w, 409, "connection_not_ready")
				return
			}
		}
		if _, err := s.current(record); err != nil {
			centralFail(w, 409, "connection_not_ready")
			return
		}
		centralJSON(w, 200, record.Public)
		return
	}
	if action != "complete" && action != "refresh" && action != "disconnect" && action != "disconnect-provider" {
		centralFail(w, 404, "not_found")
		return
	}
	if !s.enter(r.Context()) {
		centralFail(w, 503, "busy")
		return
	}
	defer s.leave()
	record, err := s.record(installation, id, input)
	if err != nil {
		centralFail(w, 404, "connection_not_found")
		return
	}
	switch action {
	case "complete":
		record, err = s.complete(r.Context(), installation, record)
	case "refresh":
		record, err = s.refresh(r.Context(), installation, record)
	case "disconnect", "disconnect-provider":
		withProvider := action == "disconnect-provider"
		result, disconnectErr := s.disconnect(r.Context(), installation, record, withProvider)
		err = disconnectErr
		if err == nil && withProvider {
			centralJSON(w, 200, result)
			return
		}
		record.Public = result.Connection
	}
	if err != nil {
		centralFail(w, 409, "connection_not_ready")
		return
	}
	centralJSON(w, 200, record.Public)
}
func (s *Server) enter(ctx context.Context) bool {
	select {
	case s.gate <- struct{}{}:
		if ctx.Err() != nil {
			s.leave()
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}
func (s *Server) leave() { <-s.gate }
func (s *Server) record(i auth.Installation, id string, recipient Recipient) (CredentialRecord, error) {
	var record CredentialRecord
	err := s.config.Auth.WithCentralInstallation(i, func() error {
		state, err := s.config.Vault.View()
		if err != nil {
			return err
		}
		var ok bool
		record, ok = state.Connections[id]
		if !ok || record.Installation != i.ID || record.Public.Recipient != recipient {
			return auth.ErrDenied
		}
		return nil
	})
	return record, err
}
func safeConfig(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	if len(raw) > 256<<10 {
		return false
	}
	var object map[string]json.RawMessage
	if !strict(raw, &object) || object == nil {
		return false
	}
	var visit func(any) bool
	visit = func(v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for k, v := range x {
				key := strings.ToLower(k)
				if strings.Contains(key, "token") || strings.Contains(key, "secret") || strings.Contains(key, "password") || strings.Contains(key, "credential") || key == "authorization" || key == "api_key" || key == "apikey" {
					return false
				}
				if !visit(v) {
					return false
				}
			}
		case []any:
			for _, v := range x {
				if !visit(v) {
					return false
				}
			}
		}
		return true
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	return visit(value)
}
func (s *Server) create(i auth.Installation, input CreateRequest) (Connection, error) {
	if !recipientValid(input.Recipient) || len(input.Operations) == 0 || len(input.Operations) > 256 || !safeConfig(input.Config) {
		return Connection{}, auth.ErrDenied
	}
	var attemptKey, attemptDigest string
	var attempt CreateAttempt
	var timing createAttemptTiming
	if input.AttemptID != "" {
		attempt = input.attempt()
		if !attempt.valid() {
			return Connection{}, auth.ErrDenied
		}
		var err error
		attemptDigest, err = input.attemptDigest()
		if err != nil {
			return Connection{}, auth.ErrDenied
		}
		result, found, err := s.replayCreate(i, attempt, attemptDigest)
		if found || err != nil {
			return result, err
		}
		attemptKey = attempt.key(i.ID)
		timing = attempt.timing()
	}
	d, ok := s.config.Registry.Lookup(input.CatalogID)
	var trial qualificationTrial
	if input.QualificationID != "" {
		trial = s.qualifications[input.CatalogID]
		if trial.admission.ID != input.QualificationID || !trial.admits(i.ID, input.Recipient, s.now()) ||
			!trial.admission.permitsConfig(input.Config) {
			return Connection{}, auth.ErrDenied
		}
		d, ok = trial.registry.Lookup(input.CatalogID)
	}
	if !ok || !d.Item.Available || d.Item.Provider == "shopify" || input.ContractSHA256 != d.ContractSHA256 {
		return Connection{}, auth.ErrDenied
	}
	publicResource := input.QualificationID == "" && publicResourceKeys[d.Item.ID] != ""
	if publicResource {
		if !validPublicResourceConfig(d, input.Config) {
			return Connection{}, auth.ErrDenied
		}
	} else if validate := connectors.PrivateQualificationConfigValidator(d.Item.Provider); validate != nil &&
		(input.QualificationID == "" || !validate(input.Config)) {
		return Connection{}, auth.ErrDenied
	}
	if input.QualificationID == "" {
		resource, configured := s.resourceInputs[input.CatalogID]
		if (publicResource && !configured) || (configured && !resource.accepts(input.Config)) {
			return Connection{}, auth.ErrDenied
		}
	}
	names := map[string]domain.Operation{}
	for _, op := range d.Operations {
		names[op.Name] = op
	}
	allowed, seen, scopes := []string{}, map[string]bool{}, map[string]bool{}
	for _, name := range input.Operations {
		op, ok := names[name]
		if !ok || seen[name] || op.Risk == domain.RiskRaw {
			return Connection{}, auth.ErrDenied
		}
		seen[name] = true
		allowed = append(allowed, name)
		for _, scope := range op.RequiredScopes {
			scopes[scope] = true
		}
	}
	sort.Strings(allowed)
	var id string
	if timing.expiresAt != 0 {
		id = attempt.timedConnectionID(i.ID)
	} else {
		id = randomHandle()
	}
	scopeList := []string{}
	for scope := range scopes {
		scopeList = append(scopeList, scope)
	}
	sort.Strings(scopeList)
	record := CredentialRecord{Installation: i.ID, Public: Connection{Protocol: Protocol, ID: id, CatalogID: d.Item.ID, ContractSHA256: d.ContractSHA256, Recipient: input.Recipient, Operations: allowed, GrantRevision: 1, Status: "connected"}, Binding: domain.Connection{ID: id, WorkspaceID: input.Recipient.WorkspaceID, Capability: domain.Capability(d.Item.Capability), Provider: d.Item.Provider, DisplayName: d.Item.Name, Scopes: scopeList, Config: input.Config, Enabled: true}}
	var manual *manualTokenEntry
	if input.QualificationID != "" {
		record.Public.QualificationID = input.QualificationID
		record.QualificationSHA256 = qualificationHash(trial.admission)
	}
	if d.Item.Auth == "oauth" {
		// Workspace protocols with app-defined capabilities still need the existing
		// broker's configured scope contract when operations declare none.
		if len(scopeList) == 0 {
			scopeList = append([]string{}, s.config.Auth.Providers[d.Item.Provider].Scopes...)
		}
		start := auth.Start{Provider: d.Item.Provider, Scopes: scopeList}
		var tx auth.Transaction
		var err error
		if record.Public.QualificationID != "" || publicResource {
			// A resource-bound provider needs a server-owned admission for
			// both private trials and explicitly qualified public enrollment.
			admissionRecord := record
			tx, err = s.config.Auth.BeginCentralWithAdmission(i, start, recipientKey(input.Recipient), func() bool { _, err := s.current(admissionRecord); return err == nil })
		} else {
			tx, err = s.config.Auth.BeginCentral(i, start, recipientKey(input.Recipient))
		}
		if err != nil {
			return Connection{}, err
		}
		record.TransactionID = tx.ID
		record.Public.Status = "pending"
		record.Public.AuthorizationURL = tx.AuthorizationURL
	} else if d.Item.Auth == "token" {
		manual = s.beginManualToken(i, &record)
	} else if d.Item.Auth != "none" {
		return Connection{}, auth.ErrDenied
	}
	if err := record.Binding.Validate(input.Recipient.WorkspaceID, record.Binding.Capability); err != nil {
		return Connection{}, auth.ErrDenied
	}
	err := s.config.Auth.WithCentralInstallation(i, func() error {
		err := updateCreateAttempt(s.config.Vault, func(state *VaultState) error {
			if _, err := s.current(record); err != nil {
				return err
			}
			if timing.expiresAt != 0 {
				if err := prepareTimedCreate(state, s.now(), timing); err != nil {
					return err
				}
			}
			if manual != nil {
				pruneManualTokens(state, s.now())
			}
			if len(state.Connections) >= 10000 {
				return errors.New("connection limit")
			}
			if _, exists := state.Connections[id]; exists {
				return auth.ErrDenied
			}
			if attemptKey != "" {
				if err := storeCreateAttempt(state, i.ID, attemptKey, createAttemptRecord{CatalogID: d.Item.ID,
					ContractSHA256: d.ContractSHA256, BodySHA256: attemptDigest, ConnectionID: id, ExpiresAt: timing.expiresAt}); err != nil {
					return err
				}
			}
			state.Connections[id] = record
			if timing.expiresAt != 0 {
				state.Extensions[timedBindingPrefix+id] = strconv.AppendInt(nil, timing.expiresAt, 10)
			}
			if manual != nil {
				return putManualToken(state, id, *manual)
			}
			return nil
		})
		if errors.Is(err, errCreateAttemptExpired) {
			return fenceExpiredTimedCreate(s.config.Vault, timing.expiresAt)
		}
		return err
	})
	return record.Public, err
}
func (s *Server) current(record CredentialRecord) (Descriptor, error) {
	d, ok := s.config.Registry.Lookup(record.Public.CatalogID)
	if record.Public.QualificationID != "" || record.QualificationSHA256 != "" {
		trial := s.qualifications[record.Public.CatalogID]
		if trial.admission.ID != record.Public.QualificationID || !trial.admits(record.Installation, record.Public.Recipient, s.now()) ||
			record.QualificationSHA256 != qualificationHash(trial.admission) || !trial.admission.permitsConfig(record.Binding.Config) {
			return Descriptor{}, auth.ErrDenied
		}
		d, ok = trial.registry.Lookup(record.Public.CatalogID)
	}
	if !ok || !d.Item.Available || d.ContractSHA256 != record.Public.ContractSHA256 || d.Item.Provider != record.Binding.Provider {
		return Descriptor{}, auth.ErrDenied
	}
	if publicResourceKeys[d.Item.ID] != "" && record.Public.QualificationID == "" {
		resource, configured := s.resourceInputs[d.Item.ID]
		if !configured || !resource.accepts(record.Binding.Config) || !validPublicResourceConfig(d, record.Binding.Config) {
			return Descriptor{}, auth.ErrDenied
		}
	}
	return d, nil
}
func (s *Server) complete(ctx context.Context, i auth.Installation, record CredentialRecord) (CredentialRecord, error) {
	if _, err := s.current(record); err != nil {
		return record, err
	}
	if record.Public.Status == "connected" {
		return record, nil
	}
	if record.Public.Status != "pending" || record.TransactionID == "" {
		return record, auth.ErrDenied
	}
	err := s.config.Auth.CompleteCentral(ctx, i, record.TransactionID, recipientKey(record.Public.Recipient), func(token oauth.Token) error {
		return s.config.Vault.Update(func(state *VaultState) error {
			current := state.Connections[record.Public.ID]
			if _, err := s.current(current); err != nil {
				return err
			}
			if current.Public.Status != "pending" || current.Installation != i.ID || current.Public.Recipient != record.Public.Recipient {
				return auth.ErrDenied
			}
			current.Token = token
			current.Binding.Scopes = append([]string{}, token.Scopes...)
			current.Binding.ExternalID = token.ExternalID
			// Partial provider consent may narrow a grant, never leave tools
			// advertised as granted when their scopes were not returned.
			principal := domain.Principal{WorkspaceID: current.Public.Recipient.WorkspaceID, ActorID: current.Public.Recipient.SubjectID, BoundConnectionID: current.Public.ID}
			tools, err := s.config.Executor.Tools(connectors.Binding{CatalogID: current.Public.CatalogID, Connection: current.Binding, Principal: principal, AllowWrite: true})
			if err != nil {
				return auth.ErrDenied
			}
			available := map[string]bool{}
			for _, op := range tools {
				available[op.Name] = true
			}
			granted := []string{}
			for _, name := range current.Public.Operations {
				if available[name] {
					granted = append(granted, name)
				}
			}
			if len(granted) == 0 {
				return auth.ErrDenied
			}
			current.Public.Operations = granted
			current.Public.Status = "connected"
			current.Public.AuthorizationURL = ""
			current.TransactionID = ""
			if _, err := s.current(current); err != nil {
				return err
			}
			state.Connections[current.Public.ID] = current
			record = current
			return nil
		})
	})
	if err == nil {
		_, err = s.current(record)
	}
	return record, err
}
func (s *Server) refresh(ctx context.Context, i auth.Installation, record CredentialRecord) (CredentialRecord, error) {
	d, err := s.current(record)
	if err != nil || record.Public.Status != "connected" {
		return record, auth.ErrDenied
	}
	if d.Item.Auth == "none" {
		return record, nil
	}
	if d.Item.Auth == "token" {
		return record, auth.ErrDenied
	}
	token, err := s.config.Auth.RefreshCentral(ctx, i, d.Item.Provider, record.Token)
	if errors.Is(err, oauth.ErrGrantReauthorizationRequired) {
		// Refresh and invocation hold the Central gate. Fence the exact
		// handle before any concurrent request can reuse its cached access.
		disconnected, disconnectErr := s.disconnect(ctx, i, record, false)
		if disconnectErr != nil {
			return record, disconnectErr
		}
		record.Public = disconnected.Connection
		return record, err
	}
	if err != nil {
		return record, err
	}
	err = s.config.Auth.WithCentralToken(i, d.Item.Provider, token, func() error {
		return s.config.Vault.Update(func(state *VaultState) error {
			current := state.Connections[record.Public.ID]
			if _, err := s.current(current); err != nil {
				return err
			}
			if current.Public.Status != "connected" || current.Public.GrantRevision != record.Public.GrantRevision {
				return auth.ErrDenied
			}
			current.Token = token
			current.Binding.Scopes = append([]string{}, token.Scopes...)
			state.Connections[current.Public.ID] = current
			record = current
			return nil
		})
	})
	if err == nil {
		_, err = s.current(record)
	}
	return record, err
}
func (s *Server) invoke(ctx context.Context, i auth.Installation, id string, input InvokeRequest) (InvocationResult, error) {
	record, err := s.record(i, id, input.Recipient)
	if err != nil {
		return InvocationResult{}, err
	}
	d, err := s.current(record)
	if err != nil || record.Public.Status != "connected" || input.ContractSHA256 != record.Public.ContractSHA256 || input.GrantRevision != record.Public.GrantRevision || !domain.ValidResourceID(input.InvocationID) || len(input.Arguments) == 0 || len(input.Arguments) > 256<<10 {
		return InvocationResult{}, auth.ErrDenied
	}
	permitted := false
	for _, name := range record.Public.Operations {
		if name == input.Operation {
			permitted = true
		}
	}
	var selected *domain.Operation
	for _, op := range d.Operations {
		if op.Name == input.Operation {
			copy := op
			selected = &copy
		}
	}
	if !permitted || selected == nil || selected.Risk == domain.RiskRaw || selected.Mode != domain.OperationTyped || selected.Risk != domain.RiskRead && !cleanText(input.ApprovalID, 256) {
		return InvocationResult{}, auth.ErrDenied
	}
	if record.Public.QualificationID != "" &&
		!s.qualifications[record.Public.CatalogID].admission.permitsArguments(input.Arguments) {
		return InvocationResult{}, auth.ErrDenied
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(input.Arguments, &args) != nil || args == nil ||
		publicMondayBinding(record) && len(args) != 0 {
		return InvocationResult{}, auth.ErrDenied
	}
	var interactive ElicitationExecutor
	if input.Elicitation != "" {
		var ok bool
		interactive, ok = s.config.Executor.(ElicitationExecutor)
		if !ok || !executorSupportsElicitation(interactive, d.Item.Provider) ||
			input.Elicitation != ElicitationFormV1 || selected.Risk != domain.RiskRead ||
			input.ApprovalID != "" || len(input.Arguments) > maxElicitationArguments {
			return InvocationResult{}, auth.ErrDenied
		}
	}
	hash := invocationBodyHash(input)
	key := id + ":" + input.InvocationID
	state, err := s.config.Vault.View()
	if err != nil {
		return InvocationResult{}, err
	}
	if old, ok := state.Invocations[key]; ok {
		if old.BodySHA256 != hash {
			return InvocationResult{}, auth.ErrConflict
		}
		if _, err := s.current(record); err != nil {
			return InvocationResult{}, err
		}
		if interactive != nil && old.Status == "pending" {
			return s.pendingInvocation(i, record, d, input.InvocationID)
		}
		return InvocationResult{InvocationID: input.InvocationID, Status: old.Status}, nil
	}
	if record.Token.ExpiresAt != nil && !time.Now().Add(time.Minute).Before(*record.Token.ExpiresAt) {
		record, err = s.refresh(ctx, i, record)
		if err != nil {
			return InvocationResult{}, err
		}
	}
	call, err := s.executionCall(record, d, *selected, input, state)
	if err != nil {
		return InvocationResult{}, err
	}
	admission := func() error {
		return s.config.Vault.Update(func(next *VaultState) error {
			if _, err := s.current(next.Connections[id]); err != nil {
				return err
			}
			if len(next.Invocations) >= 100000 {
				return errors.New("invocation limit")
			}
			if _, ok := next.Invocations[key]; ok {
				return auth.ErrConflict
			}
			next.Invocations[key] = InvocationRecord{ConnectionID: id, BodySHA256: hash, Status: "running", CreatedAt: time.Now().UTC(), Operation: input.Operation, ApprovalID: input.ApprovalID}
			return nil
		})
	}
	if err := s.withExecutionGrant(i, record, d, admission); err != nil {
		return InvocationResult{}, err
	}
	if interactive == nil {
		value, providerErr := s.config.Executor.Invoke(ctx, call)
		return s.finishInvocation(i, record, d, *selected, input, call, value, providerErr)
	}
	// Keep the admission snapshot independent of an executor's argument buffer.
	call.Arguments = bytes.Clone(input.Arguments)
	value, challenge, providerErr := interactive.InvokeInteractive(ctx, call)
	if providerErr == nil && challenge != nil {
		result, err := s.suspendInvocation(i, record, d, input, call, challenge)
		if err == nil {
			return result, nil
		}
		providerErr = err
	}
	return s.finishInvocation(i, record, d, *selected, input, call, value, providerErr)
}

func invocationBodyHash(input InvokeRequest) string {
	encoded, _ := json.Marshal(input)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (s *Server) executionCall(record CredentialRecord, d Descriptor, selected domain.Operation, input InvokeRequest, state VaultState) (connectors.Call, error) {
	principal := domain.Principal{WorkspaceID: record.Public.Recipient.WorkspaceID, ActorID: record.Public.Recipient.SubjectID, ActorType: "user", Role: "member", BoundConnectionID: record.Public.ID, ToolScope: append([]string{}, record.Public.Operations...)}
	binding := connectors.Binding{CatalogID: record.Public.CatalogID, Connection: record.Binding, Principal: principal, AllowWrite: selected.Risk != domain.RiskRead}
	if publicMondayBinding(record) {
		binding.Connection.Config = nil
	}
	tools, err := s.config.Executor.Tools(binding)
	if err != nil {
		return connectors.Call{}, err
	}
	exists := false
	for _, op := range tools {
		if op.Name == selected.Name {
			if publicMondayBinding(record) {
				op = providers.MondayMCPBoardOperation(op, true)
			}
			a, _ := json.Marshal(op)
			b, _ := json.Marshal(&selected)
			exists = bytes.Equal(a, b)
		}
	}
	if !exists {
		return connectors.Call{}, auth.ErrDenied
	}
	credential, err := domain.NewCredential(domain.CredentialNone, "", "", "", "", nil)
	if d.Item.Auth == "oauth" {
		credential, err = domain.NewCredential(domain.CredentialOAuth2Bearer, record.Token.AccessToken, "Authorization", "Bearer", "central", record.Token.ExpiresAt)
	} else if d.Item.Auth == "token" {
		entry, readErr := readManualToken(state, record.Public.ID)
		if readErr != nil || entry.Setup != nil {
			return connectors.Call{}, auth.ErrDenied
		}
		credential, err = domain.NewCredential(domain.CredentialAPIToken, entry.Token, "", "", "central", nil)
	}
	if err != nil {
		return connectors.Call{}, auth.ErrDenied
	}
	arguments := input.Arguments
	if publicMondayBinding(record) {
		board := mondayBoardFromConfig(record.Binding.Config)
		if board == "" {
			return connectors.Call{}, auth.ErrDenied
		}
		arguments = json.RawMessage(`{"board_id":` + board + `}`)
	}
	return connectors.Call{Binding: binding, Tool: input.Operation, Arguments: arguments, Credential: credential, InvocationID: input.InvocationID}, nil
}

func (s *Server) finishInvocation(i auth.Installation, record CredentialRecord, d Descriptor, selected domain.Operation,
	input InvokeRequest, call connectors.Call, value domain.Result, providerErr error) (InvocationResult, error) {
	id := record.Public.ID
	key := id + ":" + input.InvocationID
	status := "succeeded"
	if providerErr != nil {
		status = "failed"
		if selected.Risk != domain.RiskRead {
			status = "outcome_unknown"
		}
	}
	// Persist only admission/outcome metadata; never provider content or tokens
	// in idempotency/audit records. A repeated invocation never executes again.
	finish := func() error {
		return s.config.Vault.Update(func(next *VaultState) error {
			current := next.Connections[id]
			if _, err := s.current(current); err != nil {
				return err
			}
			if input.Elicitation == ElicitationFormV1 &&
				(current.Installation != i.ID || current.Public.Status != "connected" ||
					current.Public.Recipient != input.Recipient || current.Public.GrantRevision != input.GrantRevision ||
					current.Public.ContractSHA256 != input.ContractSHA256 || current.Token.AccessToken != record.Token.AccessToken) {
				return auth.ErrDenied
			}
			v := next.Invocations[key]
			if v.Status != "running" {
				return auth.ErrDenied
			}
			v.Status = status
			next.Invocations[key] = v
			return nil
		})
	}
	if err := s.withExecutionGrant(i, record, d, finish); err != nil {
		return InvocationResult{}, err
	}
	result := InvocationResult{InvocationID: input.InvocationID, Status: status}
	if providerErr == nil {
		if publicMondayBinding(record) {
			value = publicMondayResult(value)
		}
		data, marshalErr := json.Marshal(value)
		if marshalErr == nil && len(data) < (4<<20)-4096 {
			data = redactExecutionValue(data, call.Credential, record.Token.RefreshToken)
			if json.Unmarshal(data, &value) == nil {
				result.Result = &value
				result.ResultAvailable = true
			}
		}
	}
	if _, err := s.current(record); err != nil {
		return InvocationResult{}, err
	}
	return result, nil
}

func redactExecutionValue(data []byte, credential domain.Credential, refreshToken string) []byte {
	data = credential.Redact(data)
	if refreshToken == "" {
		return data
	}
	extra, err := domain.NewCredential(domain.CredentialAPIToken, refreshToken, "", "", "central", nil)
	if err != nil {
		return nil
	}
	return extra.Redact(data)
}
