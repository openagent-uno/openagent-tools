package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

type Transaction struct {
	Mode             string    `json:"mode,omitempty"`
	ID               string    `json:"id"`
	Installation     string    `json:"installation"`
	Provider         string    `json:"provider"`
	AppID            string    `json:"app_id"`
	Shop             string    `json:"shop,omitempty"`
	Scopes           []string  `json:"scopes"`
	Status           string    `json:"status"`
	ExpiresAt        time.Time `json:"expires_at"`
	AuthorizationURL string    `json:"authorization_url"`
	state            string
	verifier         string
	code             string
	csrf             string
	busy             bool
	approved         bool
	recipient        string
	centralAdmission func() bool
}
type Start struct {
	ReceiptVersion int      `json:"receipt_version,omitempty"`
	Provider       string   `json:"provider"`
	Shop           string   `json:"shop,omitempty"`
	Scopes         []string `json:"scopes"`
}
type Rotation struct {
	Token      oauth.Token    `json:"token"`
	Group      string         `json:"group,omitempty"`
	Recipients []Installation `json:"recipients,omitempty"`
}
type Server struct {
	Store                      *Store
	Engine                     oauth.Engine
	Providers                  map[string]oauth.Provider
	Origin                     string
	EventKey                   []byte
	legacyShopifyWebhooks      map[string]string
	qa                         *qaAdmission
	shopifyQA                  *qaAdmission
	shopifyNewConsentsDisabled bool
	mu                         sync.Mutex
	transactions               map[string]*Transaction
	nonces                     map[string]time.Time
	rates                      map[string][]time.Time
	mail                       map[string][]Envelope
	recoveries                 map[string][]Recovery
	now                        func() time.Time
}

func NewServer(store *Store, engine oauth.Engine, providers []oauth.Provider, origin string, eventKey []byte) (*Server, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Path != "" || u.Fragment != "" || (u.Scheme != "https" && !engine.AllowLoopback) || len(eventKey) != 32 {
		return nil, errors.New("invalid broker configuration")
	}
	s := &Server{Store: store, Engine: engine, Providers: map[string]oauth.Provider{}, Origin: origin, EventKey: append([]byte{}, eventKey...), transactions: map[string]*Transaction{}, nonces: map[string]time.Time{}, rates: map[string][]time.Time{}, mail: map[string][]Envelope{}, recoveries: map[string][]Recovery{}, now: func() time.Time { return time.Now().UTC() }}
	for _, p := range providers {
		if p.ID == "" || p.AppID == "" || p.ClientID == "" || p.RedirectURI != origin+"/v1/oauth/"+p.ID+"/callback" || s.Providers[p.ID].ID != "" {
			return nil, errors.New("invalid provider configuration")
		}
		if err = s.Engine.ValidateConfiguration(p); err != nil {
			return nil, err
		}
		shop := ""
		if p.ID == "shopify" {
			shop = "configuration-check.myshopify.com"
		}
		if _, err = s.Engine.Authorize(p, "configuration-check", randomID(), shop, p.Scopes); err != nil {
			return nil, err
		}
		s.Providers[p.ID] = p
	}
	return s, nil
}

// ConfigureShopifyNewConsentsDisabled is startup-only operator configuration.
// It pauses new starts during webhook cutover without revoking pending consent,
// existing grants, refresh or privacy delivery. There is no remote toggle API.
func (s *Server) ConfigureShopifyNewConsentsDisabled() error {
	if s.Providers["shopify"].ID != "shopify" {
		return ErrDenied
	}
	s.shopifyNewConsentsDisabled = true
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}
func decode(body []byte, value any) error {
	reader := json.NewDecoder(strings.NewReader(string(body)))
	reader.DisallowUnknownFields()
	if err := reader.Decode(value); err != nil {
		return ErrDenied
	}
	if reader.Decode(new(any)) != io.EOF {
		return ErrDenied
	}
	return nil
}
func (s *Server) limited(key string, maximum int, window time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	kept := []time.Time{}
	for _, t := range s.rates[key] {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maximum {
		s.rates[key] = kept
		return true
	}
	s.rates[key] = append(kept, now)
	return false
}
func (s *Server) authenticate(r *http.Request, body []byte) (Installation, error) {
	state := s.Store.snapshot()
	installation, ok := state.Installations[r.Header.Get("X-OpenAgent-Installation")]
	if !ok {
		return Installation{}, ErrDenied
	}
	if err := verifySignature(r, body, installation, s.now()); err != nil {
		return Installation{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for n, t := range s.nonces {
		if !now.Before(t) {
			delete(s.nonces, n)
		}
	}
	key := installation.ID + ":" + r.Header.Get("X-OpenAgent-Nonce")
	if _, ok = s.nonces[key]; ok || len(s.nonces) > 100000 {
		return Installation{}, ErrDenied
	}
	s.nonces[key] = now.Add(3 * time.Minute)
	return installation, nil
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	if r.Method == "GET" && r.URL.Path == "/healthz" {
		enrollment := "public"
		if s.QAEnrollmentEnabled() {
			enrollment = "qa"
		} else if len(s.Providers) == 0 {
			enrollment = "disabled"
		}
		health := map[string]any{"ok": true, "contract": "openagent-connectors/v1", "configured_providers": len(s.Providers), "enrollment": enrollment}
		if s.shopifyNewConsentsDisabled {
			health["shopify_enrollment"] = "paused"
		} else if s.shopifyQA != nil {
			health["shopify_enrollment"] = "qa"
		}
		writeJSON(w, 200, health)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/oauth/") && strings.HasSuffix(r.URL.Path, "/callback") && r.Method == "GET" {
		s.callback(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/authorize/") {
		s.authorize(w, r)
		return
	}
	if r.Method == "POST" && r.URL.Path == "/v1/webhooks/shopify" {
		s.webhook(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, (2<<20)+1))
	if err != nil || len(body) > 2<<20 {
		fail(w, 413, "request_too_large")
		return
	}
	if r.Method == "POST" && r.URL.Path == "/v1/installations" {
		s.register(w, r, body)
		return
	}
	installation, err := s.authenticate(r, body)
	if err != nil {
		fail(w, 401, "invalid_installation_signature")
		return
	}
	if s.limited(installation.ID, 120, time.Minute) {
		fail(w, 429, "rate_limited")
		return
	}
	if !s.admittedInstallation(installation.ID) {
		fail(w, 403, "qa_installation_not_admitted")
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	// Groups, peer mail and privacy events belong exclusively to Shopify.
	shopifyCoordination := strings.HasPrefix(r.URL.Path, "/v1/groups/") || r.URL.Path == "/v1/mail" || r.URL.Path == "/v1/events" || strings.HasPrefix(r.URL.Path, "/v1/events/")
	if shopifyCoordination && !s.admittedProviderInstallation("shopify", installation.ID) {
		fail(w, 403, "qa_installation_not_admitted")
		return
	}
	if r.Method == "POST" && r.URL.Path == "/v1/transactions" {
		s.start(w, installation, body)
		return
	}
	if len(parts) == 3 && parts[0] == "v1" && parts[1] == "transactions" && r.Method == "GET" {
		s.transaction(w, installation, parts[2])
		return
	}
	if len(parts) == 4 && parts[0] == "v1" && parts[1] == "transactions" && parts[3] == "redeem" && r.Method == "POST" {
		s.redeem(w, r, installation, parts[2])
		return
	}
	if r.URL.Path == "/v1/refresh" && r.Method == "POST" {
		s.refresh(w, r, installation, body)
		return
	}
	if r.URL.Path == "/v1/revoke" && r.Method == "POST" {
		s.revoke(w, r, installation, body)
		return
	}
	if len(parts) == 4 && parts[0] == "v1" && parts[1] == "groups" && r.Method == "POST" {
		s.groupAction(w, installation, parts[2], parts[3], body)
		return
	}
	if r.URL.Path == "/v1/mail" && r.Method == "GET" {
		s.receiveMail(w, installation)
		return
	}
	if r.URL.Path == "/v1/mail" && r.Method == "POST" {
		s.sendMail(w, installation, body)
		return
	}
	if r.URL.Path == "/v1/events" && r.Method == "GET" {
		s.events(w, r, installation)
		return
	}
	if len(parts) == 4 && parts[0] == "v1" && parts[1] == "events" && parts[3] == "ack" && r.Method == "POST" {
		s.ack(w, installation, parts[2])
		return
	}
	fail(w, 404, "not_found")
}
func (s *Server) register(w http.ResponseWriter, r *http.Request, body []byte) {
	var installation Installation
	if decode(body, &installation) != nil || len(installation.Product) < 1 || len(installation.Product) > 80 || len(installation.Name) < 1 || len(installation.Name) > 120 || strings.ContainsAny(installation.Name+installation.Product, "\x00\r\n") {
		fail(w, 400, "invalid_installation")
		return
	}
	key, err := encoding.DecodeString(installation.EncryptionKey)
	if err != nil || len(key) != 32 || verifySignature(r, body, installation, s.now()) != nil {
		fail(w, 401, "invalid_installation_signature")
		return
	}
	if !s.admittedInstallation(installation.ID) {
		fail(w, 403, "qa_installation_not_admitted")
		return
	}
	if old, exists := s.Store.snapshot().Installations[installation.ID]; exists && old == installation {
		writeJSON(w, 200, installation)
		return
	}
	if s.limited("register:"+strings.Split(r.RemoteAddr, ":")[0], 20, time.Hour) {
		fail(w, 429, "rate_limited")
		return
	}
	err = s.Store.update(func(state *State) error {
		if old, exists := state.Installations[installation.ID]; exists {
			if old != installation {
				return ErrConflict
			}
			return nil
		}
		if len(state.Installations) >= 10000 {
			return ErrConflict
		}
		state.Installations[installation.ID] = installation
		return nil
	})
	if err != nil {
		fail(w, 409, "installation_conflict")
		return
	}
	writeJSON(w, 201, installation)
}
func (s *Server) start(w http.ResponseWriter, installation Installation, body []byte) {
	if s.limited("start:"+installation.ID, 10, time.Minute) {
		fail(w, 429, "rate_limited")
		return
	}
	var start Start
	if decode(body, &start) != nil {
		fail(w, 400, "invalid_start")
		return
	}
	tx, err := s.beginTransaction(installation, start, "", "")
	if err != nil {
		var rejected *transactionStartError
		if errors.As(err, &rejected) {
			fail(w, rejected.status, rejected.code)
		} else {
			fail(w, 403, "authorization_unavailable")
		}
		return
	}
	writeJSON(w, 201, tx)
}

type transactionStartError struct {
	status int
	code   string
}

func (e *transactionStartError) Error() string { return e.code }
func (e *transactionStartError) Unwrap() error { return ErrDenied }

func (s *Server) beginTransaction(installation Installation, start Start, mode, recipient string) (Transaction, error) {
	return s.beginTransactionWithAdmission(installation, start, mode, recipient, nil)
}

func (s *Server) beginTransactionWithAdmission(installation Installation, start Start, mode, recipient string, admit func() bool) (Transaction, error) {
	if !centralAdmissionAllowed(admit) || admit != nil && mode != CentralMode {
		return Transaction{}, ErrDenied
	}
	if mode == CentralMode && s.limited("start:"+installation.ID, 10, time.Minute) {
		return Transaction{}, &transactionStartError{429, "rate_limited"}
	}
	p, ok := s.Providers[start.Provider]
	if !ok {
		return Transaction{}, &transactionStartError{503, "provider_not_configured"}
	}
	if p.RequiresPrivateQualification() && (mode != CentralMode || admit == nil) {
		return Transaction{}, ErrDenied
	}
	if p.ID == "shopify" && s.shopifyNewConsentsDisabled {
		return Transaction{}, &transactionStartError{503, "authorization_not_ready"}
	}
	if p.ID == "shopify" && start.ReceiptVersion != 2 {
		return Transaction{}, &transactionStartError{426, "unsupported_receipt_version"}
	}
	if p.ID != "shopify" && start.ReceiptVersion != 0 {
		return Transaction{}, &transactionStartError{400, "invalid_start"}
	}
	if p.ID == "shopify" && start.Shop != "" && !oauth.ValidShop(start.Shop) || p.ID != "shopify" && start.Shop != "" {
		return Transaction{}, &transactionStartError{400, "invalid_provider_account"}
	}
	if !s.admittedProviderInstallation(p.ID, installation.ID) {
		return Transaction{}, &transactionStartError{403, "qa_installation_not_admitted"}
	}
	if p.ID == "shopify" && (s.qa != nil || s.shopifyQA != nil) && !s.admittedShop(start.Shop) {
		return Transaction{}, &transactionStartError{403, "qa_shop_not_admitted"}
	}
	if start.Scopes == nil {
		start.Scopes = append([]string{}, p.Scopes...)
	}
	id, state, verifier := randomID(), randomID(), randomID()
	sum := sha256.Sum256([]byte(verifier))
	validationShop := start.Shop
	if p.ID == "shopify" && validationShop == "" {
		validationShop = "onboarding.myshopify.com"
	}
	if _, err := s.Engine.Authorize(p, state, encoding.EncodeToString(sum[:]), validationShop, start.Scopes); err != nil {
		return Transaction{}, &transactionStartError{400, "invalid_scopes"}
	}
	tx := &Transaction{Mode: mode, recipient: recipient, centralAdmission: admit, ID: id, Installation: installation.ID, Provider: p.ID, AppID: p.AppID, Shop: start.Shop, Scopes: append([]string{}, start.Scopes...), Status: "pending", ExpiresAt: s.now().Add(10 * time.Minute), AuthorizationURL: s.Origin + "/authorize/" + id, state: state, verifier: verifier}
	s.mu.Lock()
	if !centralAdmissionAllowed(admit) {
		s.mu.Unlock()
		return Transaction{}, ErrDenied
	}
	for key, old := range s.transactions {
		if !s.now().Before(old.ExpiresAt) && !old.busy {
			delete(s.transactions, key)
		}
	}
	if len(s.transactions) >= 10000 {
		s.mu.Unlock()
		return Transaction{}, &transactionStartError{503, "busy"}
	}
	s.transactions[id] = tx
	result := *tx
	result.Scopes = append([]string{}, tx.Scopes...)
	s.mu.Unlock()
	return result, nil
}

var consentPage = template.Must(template.New("consent").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Connect with OpenAgent</title><style>body{font:17px system-ui;max-width:560px;margin:12vh auto;padding:24px;color:#18212b}button,input{padding:12px 22px;border-radius:10px;font:inherit}button{border:0;background:#18212b;color:white}small{color:#566}</style><h1>Connect {{.Provider}}</h1><p>You are authorizing <strong>{{.Name}}</strong> ({{.Product}}) to use the OpenAgent connector.</p><p>Credentials and API data are stored on that server. OpenAgent handles authorization and token renewal.</p>{{if eq .Provider "shopify"}}<p>This server will join your store's connector credential synchronization group.</p>{{end}}<p>Installation: <code>{{.Installation}}</code></p><p>Permissions: {{if eq .Provider "postiz"}}Postiz app-wide read and write access (mcp:read and mcp:write). This app does not offer granular permission selection.{{else}}{{.Scopes}}{{end}}</p><p><small>This installation name is supplied by its operator. It is not an endorsement by OpenAgent.</small></p><form method="post"><input type="hidden" name="csrf" value="{{.CSRF}}">{{if eq .Provider "shopify"}}<p><label>Shopify store <input name="shop" type="text" value="{{.Shop}}" placeholder="your-store.myshopify.com" pattern="[a-z0-9-]+\.myshopify\.com" required></label></p>{{end}}<button>Continue to {{.Provider}}</button></form><p>You can close this window to cancel.</p></html>`))

// A provider link is an explicit navigation, rather than a cross-origin
// redirect following the consent POST (blocked by Chrome's form-action CSP).
var providerAuthorizationPage = template.Must(template.New("provider-authorization").Parse(`<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><meta name="referrer" content="no-referrer"><title>Continue to {{.Provider}}</title><style>body{font:17px system-ui;max-width:560px;margin:12vh auto;padding:24px;color:#18212b}a{display:inline-block;padding:12px 22px;border-radius:10px;background:#18212b;color:white;text-decoration:none}</style><h1>Continue to {{.Provider}}</h1><p>Complete authorization on the provider's website.</p><a href="{{.URL}}" rel="noreferrer" referrerpolicy="no-referrer">Open {{.Provider}} authorization</a><p>You can close this window to cancel.</p></html>`))

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/authorize/")
	s.mu.Lock()
	tx := s.transactions[id]
	if tx == nil || !s.now().Before(tx.ExpiresAt) || tx.Status != "pending" || !centralAdmissionAllowed(tx.centralAdmission) {
		s.mu.Unlock()
		fail(w, 410, "authorization_expired")
		return
	}
	copy := *tx
	s.mu.Unlock()
	installation := s.Store.snapshot().Installations[copy.Installation]
	if !s.admittedProviderInstallation(copy.Provider, copy.Installation) || copy.Provider == "shopify" && copy.Shop != "" && !s.admittedShop(copy.Shop) {
		fail(w, 403, "authorization_unavailable")
		return
	}
	if r.Method == "GET" {
		if copy.approved {
			p, exists := s.Providers[copy.Provider]
			if !exists || p.ID != copy.Provider || p.AppID != copy.AppID || installation.ID != copy.Installation || !s.admittedProviderInstallation(copy.Provider, copy.Installation) || copy.Provider == "shopify" && !s.admittedShop(copy.Shop) {
				fail(w, 403, "authorization_unavailable")
				return
			}
			sum := sha256.Sum256([]byte(copy.verifier))
			target, err := s.Engine.Authorize(p, copy.state, encoding.EncodeToString(sum[:]), copy.Shop, copy.Scopes)
			if err != nil {
				fail(w, 400, "invalid_authorization")
				return
			}
			if !centralAdmissionAllowed(copy.centralAdmission) {
				fail(w, 403, "authorization_unavailable")
				return
			}
			renderProviderAuthorization(w, copy.Provider, target)
			return
		}
		csrf := randomID()
		s.mu.Lock()
		if s.transactions[id] != tx || tx.Status != "pending" || !s.now().Before(tx.ExpiresAt) || !centralAdmissionAllowed(tx.centralAdmission) {
			s.mu.Unlock()
			fail(w, 403, "authorization_unavailable")
			return
		}
		tx.csrf = csrf
		s.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "oa_connector_consent", Value: csrf, Path: "/authorize/" + id, HttpOnly: true, Secure: !s.Engine.AllowLoopback, SameSite: http.SameSiteLaxMode, MaxAge: 600})
		// A no-referrer form submission sends Origin: null. Retain the
		// same-origin POST fence without exposing the consent URL to providers.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		page := consentPage
		if copy.Mode == CentralMode {
			page = centralConsentPage
		}
		_ = page.Execute(w, map[string]string{"Name": installation.Name, "Product": installation.Product, "Provider": copy.Provider, "Shop": copy.Shop, "CSRF": csrf, "Installation": installation.ID, "Scopes": strings.Join(copy.Scopes, ", "), "Recipient": copy.recipient})
		return
	}
	if r.Method != "POST" {
		fail(w, 405, "method_not_allowed")
		return
	}
	cookie, err := r.Cookie("oa_connector_consent")
	if err != nil || r.Header.Get("Origin") != s.Origin {
		fail(w, 403, "invalid_consent")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.ParseForm() != nil {
		fail(w, 400, "invalid_consent")
		return
	}
	s.mu.Lock()
	if s.transactions[id] != tx || tx.Status != "pending" || !s.now().Before(tx.ExpiresAt) || !centralAdmissionAllowed(tx.centralAdmission) {
		s.mu.Unlock()
		fail(w, 403, "authorization_unavailable")
		return
	}
	csrf := tx.csrf
	tx.csrf = ""
	s.mu.Unlock()
	if csrf == "" || cookie.Value != csrf || r.PostForm.Get("csrf") != csrf {
		fail(w, 403, "invalid_consent")
		return
	}
	if copy.Provider == "shopify" {
		shop := r.PostForm.Get("shop")
		if !oauth.ValidShop(shop) || copy.Shop != "" && copy.Shop != shop {
			fail(w, 400, "invalid_shop")
			return
		}
		if !s.admittedShop(shop) {
			fail(w, 403, "qa_shop_not_admitted")
			return
		}
		copy.Shop = shop
		s.mu.Lock()
		tx.Shop = shop
		s.mu.Unlock()
	}
	p := s.Providers[copy.Provider]
	sum := sha256.Sum256([]byte(copy.verifier))
	target, err := s.Engine.Authorize(p, copy.state, encoding.EncodeToString(sum[:]), copy.Shop, copy.Scopes)
	if err != nil {
		fail(w, 400, "invalid_authorization")
		return
	}
	s.mu.Lock()
	if s.transactions[id] != tx || tx.Status != "pending" || !s.now().Before(tx.ExpiresAt) || !centralAdmissionAllowed(tx.centralAdmission) {
		s.mu.Unlock()
		fail(w, 403, "authorization_unavailable")
		return
	}
	tx.approved = true
	s.mu.Unlock()
	renderProviderAuthorization(w, copy.Provider, target)
}

func renderProviderAuthorization(w http.ResponseWriter, provider, target string) {
	providerName := map[string]string{"clickup": "ClickUp", "google": "Google", "shopify": "Shopify", "postiz": "Postiz"}[provider]
	if providerName == "" {
		providerName = provider
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = providerAuthorizationPage.Execute(w, map[string]string{"Provider": providerName, "URL": target})
}
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	provider := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/oauth/"), "/callback")
	q := r.URL.Query()
	switch provider {
	case oauth.NotionAPIProvider, oauth.MiroAPIProvider, oauth.AsanaAPIProvider:
		var err error
		q, err = url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q["state"]) != 1 ||
			(provider == oauth.MiroAPIProvider && q.Has("client_id") && !slices.Equal(q["client_id"], []string{s.Providers[provider].ClientID})) ||
			(q.Has("error") && (!slices.Equal(q["error"], []string{"access_denied"}) || q.Has("code"))) ||
			(!q.Has("error") && (len(q["code"]) != 1 || q.Get("code") == "")) {
			fail(w, 400, "invalid_oauth_state")
			return
		}
	case oauth.VercelMCPProvider:
		var ok bool
		if q, ok = resourceIssuerCallback(r.URL.RawQuery, oauth.VercelMCPIssuer); !ok {
			fail(w, 400, "invalid_oauth_state")
			return
		}
	case oauth.MondayMCPProvider:
		if s.Providers[provider].IsMondayCIMDApp() {
			var ok bool
			if q, ok = resourceIssuerCallback(r.URL.RawQuery, oauth.MondayMCPIssuer); !ok {
				fail(w, 400, "invalid_oauth_state")
				return
			}
		}
	case oauth.AirtableMCPProvider:
		var err error
		q, err = url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q["state"]) != 1 || (q.Has("iss") && !validOAuthCallbackIssuer(q, oauth.AirtableMCPIssuer)) ||
			(q.Get("error") == "" && len(q["code"]) != 1) {
			fail(w, 400, "invalid_oauth_state")
			return
		}
	case oauth.NotionMCPProvider:
		if !validOAuthCallbackIssuer(q, oauth.NotionMCPIssuer) {
			fail(w, 400, "invalid_oauth_issuer")
			return
		}
	case oauth.LinearMCPProvider:
		if !validOAuthCallbackIssuer(q, oauth.LinearMCPIssuer) || q.Get("error") == "" && len(q["code"]) != 1 {
			fail(w, 400, "invalid_oauth_state")
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var tx *Transaction
	for _, candidate := range s.transactions {
		if candidate.state == q.Get("state") {
			tx = candidate
			break
		}
	}
	if tx == nil || tx.Provider != provider || !tx.approved || !s.now().Before(tx.ExpiresAt) || tx.Status != "pending" || !centralAdmissionAllowed(tx.centralAdmission) {
		fail(w, 400, "invalid_oauth_state")
		return
	}
	if !s.admittedProviderInstallation(provider, tx.Installation) || provider == "shopify" && !s.admittedShop(tx.Shop) {
		fail(w, 403, "authorization_unavailable")
		return
	}
	if s.Providers[provider].IsMondayOAuth21App() && !validMondayStaticCallback(r.URL.RawQuery) {
		fail(w, 400, "invalid_oauth_state")
		return
	}
	if provider == "shopify" && (q.Get("shop") != tx.Shop || oauth.VerifyShopifyCallback(s.Providers[provider], q, s.now()) != nil) {
		fail(w, 401, "invalid_provider_signature")
		return
	}
	heading := "Authorization received"
	if q.Get("error") != "" {
		tx.Status = "cancelled"
		heading = "Authorization cancelled"
	} else {
		if len(q["code"]) != 1 || q.Get("code") == "" || len(q.Get("code")) > 16384 {
			fail(w, 400, "invalid_authorization_code")
			return
		}
		tx.code = q.Get("code")
		tx.Status = "ready"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>OpenAgent connector</title><h1>`+heading+`</h1><p>Return to your application. You can close this window.</p>`)
}

func resourceIssuerCallback(raw, issuer string) (url.Values, bool) {
	query, err := url.ParseQuery(raw)
	if err != nil || !validOAuthCallbackIssuer(query, issuer) {
		return nil, false
	}
	if query.Has("error") {
		return query, slices.Equal(query["error"], []string{"access_denied"}) && !query.Has("code")
	}
	return query, len(query["code"]) == 1 && query.Get("code") != ""
}

func validOAuthCallbackIssuer(query url.Values, issuer string) bool {
	return len(query["iss"]) == 1 && query.Get("iss") == issuer && len(query["state"]) == 1
}

func validMondayStaticCallback(rawQuery string) bool {
	values, err := url.ParseQuery(rawQuery)
	if err != nil || len(values["state"]) != 1 || !slices.Equal(values["iss"], []string{oauth.MondayStaticIssuer}) {
		return false
	}
	if values.Has("error") {
		return slices.Equal(values["error"], []string{"access_denied"}) && !values.Has("code")
	}
	return slices.Equal(values["status"], []string{"success"})
}

func (s *Server) transaction(w http.ResponseWriter, installation Installation, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx := s.transactions[id]
	if tx == nil || tx.Installation != installation.ID || !centralAdmissionAllowed(tx.centralAdmission) || !s.admittedProviderInstallation(tx.Provider, installation.ID) || tx.Provider == "shopify" && !s.admittedShop(tx.Shop) {
		fail(w, 404, "not_found")
		return
	}
	if !s.now().Before(tx.ExpiresAt) {
		fail(w, 410, "authorization_expired")
		return
	}
	writeJSON(w, 200, tx)
}
func groupID(app, shop string) string {
	h := sha256.Sum256([]byte(app + "\x00" + shop))
	return hex.EncodeToString(h[:])
}

// Expiry is persisted separately from a denied acquisition. A process crash
// during provider exchange must never make an older peer look current.
func (s *Server) expireRotation(id string) error {
	return s.Store.update(func(state *State) error {
		g := state.Groups[id]
		if g != nil && g.Pending != "" && !s.now().Before(g.PendingUntil) {
			g.Reconnect = true
			// Keep the checkpoint owner so a server that saved before the broker
			// went offline can commit its current generation after a restart.
			if _, checkpoint := state.Installations[g.Pending]; !checkpoint {
				g.Pending = ""
			}
		}
		return nil
	})
}
func (s *Server) beginRotation(p oauth.Provider, shop, installation, operation string, version uint64, authorize bool) (string, error) {
	id := groupID(p.AppID, shop)
	if err := s.expireRotation(id); err != nil {
		return id, err
	}
	err := s.Store.update(func(state *State) error {
		group := state.Groups[id]
		if group == nil {
			if !authorize {
				return ErrDenied
			}
			group = &Group{ID: id, AppID: p.AppID, Shop: shop, Members: map[string]uint64{}, PrivacyRecipients: map[string]bool{}}
			state.Groups[id] = group
		}
		if group.Pending != "" {
			if s.now().Before(group.PendingUntil) {
				return ErrConflict
			}
			group.Pending = ""
			group.Reconnect = true
		}
		if !authorize {
			if _, ok := group.Members[installation]; !ok || group.Revoked {
				return ErrDenied
			}
			if group.Reconnect {
				return ErrReconnect
			}
			if group.Version != version {
				return ErrConflict
			}
		}
		group.Pending = operation
		group.PendingAuthorization = authorize
		if authorize {
			// Persist before provider IO. Failure/expiry cannot prove that no new
			// acquisition happened, so only a successful authorization clears it.
			group.AuthorizationAcquisitionUncertain = true
		}
		group.PendingUntil = s.now().Add(time.Minute)
		return nil
	})
	return id, err
}
func (s *Server) finishRotation(id, operation, installation string, token *oauth.Token) ([]Installation, error) {
	recipients := []Installation{}
	err := s.Store.update(func(state *State) error {
		group := state.Groups[id]
		if group == nil || group.Pending != operation || !s.now().Before(group.PendingUntil) {
			return ErrConflict
		}
		if token.ShopID == 0 || group.ShopID != 0 && group.ShopID != token.ShopID {
			return ErrDenied
		}
		// Another installation joining the same active app/shop/scopes rotates
		// its credential, not the shared privacy-consent generation.
		sameActiveGrant := !group.AuthorizedAt.IsZero() && !group.Revoked &&
			group.AppID == token.AppID && group.Shop == token.ExternalID &&
			group.ShopID == token.ShopID && sameScopes(group.Scopes, token.Scopes)
		group.ShopID = token.ShopID
		group.Version++
		group.RefreshHash = s.tokenHash(group.AppID, "shopify", token.RefreshToken)
		group.CredentialDigest = tokenDigest(*token)
		group.Scopes = append([]string{}, token.Scopes...)
		if group.PendingAuthorization {
			group.LastAuthorizationAcquiredAt = s.now().UTC()
			group.AuthorizationAcquisitionUncertain = false
			if !sameActiveGrant {
				group.AuthorizedAt = s.now()
			}
			group.PendingAuthorization = false
		}
		grantTime := group.AuthorizedAt
		token.AuthorizedAt = &grantTime
		token.Version = group.Version
		group.Pending = installation
		group.PendingUntil = s.now().Add(10 * time.Minute)
		group.Reconnect = false
		group.Revoked = false
		group.Members[installation] = 0
		if group.PrivacyRecipients == nil {
			group.PrivacyRecipients = map[string]bool{}
		}
		group.PrivacyRecipients[installation] = true
		for member := range group.Members {
			if member != installation {
				recipients = append(recipients, state.Installations[member])
			}
		}
		return nil
	})
	return recipients, err
}
func (s *Server) failedRotation(id, operation string) {
	_ = s.Store.update(func(state *State) error {
		group := state.Groups[id]
		if group != nil && group.Pending == operation {
			group.Pending = ""
			group.Reconnect = true
		}
		return nil
	})
}
func (s *Server) redeem(w http.ResponseWriter, r *http.Request, installation Installation, id string) {
	s.mu.Lock()
	tx := s.transactions[id]
	if tx == nil || tx.Mode == CentralMode || tx.Installation != installation.ID || tx.Status != "ready" || tx.busy || !s.now().Before(tx.ExpiresAt) || !s.admittedProviderInstallation(tx.Provider, installation.ID) || tx.Provider == "shopify" && !s.admittedShop(tx.Shop) {
		s.mu.Unlock()
		fail(w, 409, "authorization_not_ready")
		return
	}
	tx.busy = true
	copy := *tx
	tx.code = ""
	tx.Status = "consumed"
	s.mu.Unlock()
	defer func() { s.mu.Lock(); tx.busy = false; tx.verifier = ""; s.mu.Unlock() }()
	p := s.Providers[copy.Provider]
	group := ""
	operation := randomID()
	if p.ID == "shopify" {
		var err error
		group, err = s.beginRotation(p, copy.Shop, installation.ID, operation, 0, true)
		if err != nil {
			fail(w, 409, "rotation_in_progress")
			return
		}
	}
	token, err := s.Engine.Exchange(r.Context(), p, copy.code, copy.verifier, copy.Shop, copy.Scopes)
	if err != nil {
		if p.ID == "outlook_mail" || p.ID == "outlook_calendar" || p.ID == "onedrive" || p.ID == "sharepoint" {
			var rejection *oauth.MicrosoftExchangeError
			if errors.As(err, &rejection) {
				log.Printf("connector_oauth_exchange_failed provider=%s stage=%s reason=%s provider_error=%s", p.ID, rejection.Stage(), rejection.Reason(), rejection.ProviderCode())
			}
		}
		if p.ID == "postiz" {
			var rejection *oauth.PostizExchangeError
			if errors.As(err, &rejection) {
				log.Printf("connector_oauth_exchange_failed provider=postiz stage=%s reason=%s provider_error=%s http_status=%d", rejection.Stage(), rejection.Reason(), rejection.ProviderCode(), rejection.HTTPStatus())
			}
		}
		if group != "" {
			s.failedRotation(group, operation)
		}
		fail(w, 502, "provider_exchange_failed")
		return
	}
	result := Rotation{Token: token, Group: group}
	if group != "" {
		result.Recipients, err = s.finishRotation(group, operation, installation.ID, &result.Token)
		if err != nil {
			fail(w, 409, "rotation_conflict")
			return
		}
	}
	if group == "" {
		if err = s.bindToken(installation.ID, p.ID, token); err != nil {
			fail(w, 500, "token_binding_failed")
			return
		}
	}
	writeJSON(w, 200, result)
}

type Refresh struct {
	Provider     string   `json:"provider"`
	AppID        string   `json:"app_id"`
	RefreshToken string   `json:"refresh_token"`
	Shop         string   `json:"shop,omitempty"`
	Scopes       []string `json:"scopes"`
	Version      uint64   `json:"version,omitempty"`
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request, installation Installation, body []byte) {
	var input Refresh
	if decode(body, &input) != nil {
		fail(w, 400, "invalid_refresh")
		return
	}
	p, ok := s.Providers[input.Provider]
	if !ok || input.AppID != p.AppID {
		fail(w, 409, "oauth_app_mismatch")
		return
	}
	if !s.admittedProviderInstallation(p.ID, installation.ID) || p.ID == "shopify" && !s.admittedShop(input.Shop) {
		fail(w, 403, "qa_provider_not_admitted")
		return
	}
	if p.IsMondayCIMDApp() {
		fail(w, 403, "authorization_unavailable")
		return
	}
	id, operation := "", randomID()
	var binding TokenBinding
	if p.ID == "shopify" {
		group := s.Store.snapshot().Groups[groupID(p.AppID, input.Shop)]
		if group == nil || group.RefreshHash != s.tokenHash(p.AppID, p.ID, input.RefreshToken) || !sameScopes(group.Scopes, input.Scopes) {
			fail(w, 409, "credential_recovery_required")
			return
		}

		var err error
		id, err = s.beginRotation(p, input.Shop, installation.ID, operation, input.Version, false)
		if err != nil {
			fail(w, 409, "credential_recovery_required")
			return
		}
	}
	if p.ID != "shopify" {
		var found bool
		binding, found = s.Store.snapshot().TokenBindings[s.tokenHash(p.AppID, p.ID, input.RefreshToken)]
		if !found || binding.Revoked || binding.Installation != installation.ID || binding.Provider != p.ID || binding.ExternalID != input.Shop || binding.MetadataClientID != "" || !sameScopes(binding.Scopes, input.Scopes) {
			if p.ID == "slack_import" && s.QAEnrollmentEnabled() {
				log.Print("connector_oauth_refresh_failed provider=slack_import stage=binding reason=token_binding provider_error=none")
			}
			fail(w, 403, "invalid_token_binding")
			return
		}
	}
	token, err := s.Engine.Refresh(r.Context(), p, input.RefreshToken, input.Shop, input.Scopes)
	if err != nil {
		if p.ID == "slack_import" && s.QAEnrollmentEnabled() {
			var failure *oauth.SlackRefreshError
			if errors.As(err, &failure) {
				log.Printf("connector_oauth_refresh_failed provider=slack_import stage=%s reason=%s provider_error=%s", failure.Stage(), failure.Reason(), failure.ProviderCode())
			}
		}
		if id != "" {
			s.failedRotation(id, operation)
		}
		fail(w, 502, "provider_refresh_failed")
		return
	}
	if p.ID == "shopify" {
		token.ShopID = s.Store.snapshot().Groups[id].ShopID
	}
	result := Rotation{Token: token, Group: id}
	if id != "" {
		result.Recipients, err = s.finishRotation(id, operation, installation.ID, &result.Token)
		if err != nil {
			fail(w, 409, "rotation_conflict")
			return
		}
	}
	if id == "" {
		if err = s.bindRefreshedToken(installation.ID, p.ID, input.RefreshToken, binding, token); err != nil {
			if p.ID == "slack_import" && s.QAEnrollmentEnabled() {
				log.Print("connector_oauth_refresh_failed provider=slack_import stage=binding reason=grant_conflict provider_error=none")
			}
			fail(w, 409, "token_grant_revoked")
			return
		}
	}
	writeJSON(w, 200, result)
}
func (s *Server) revoke(w http.ResponseWriter, r *http.Request, installation Installation, body []byte) {
	var input struct {
		Provider string `json:"provider"`
		AppID    string `json:"app_id"`
		Token    string `json:"token"`
		Global   bool   `json:"global"`
	}
	if decode(body, &input) != nil || !input.Global {
		fail(w, 400, "explicit_global_revocation_required")
		return
	}
	p, ok := s.Providers[input.Provider]
	if !ok || p.AppID != input.AppID {
		fail(w, 409, "oauth_app_mismatch")
		return
	}
	if !s.admittedProviderInstallation(p.ID, installation.ID) {
		fail(w, 403, "qa_installation_not_admitted")
		return
	}
	binding, ok := s.Store.snapshot().TokenBindings[s.tokenHash(p.AppID, p.ID, input.Token)]
	if !ok || binding.Installation != installation.ID || binding.Provider != p.ID {
		fail(w, 403, "invalid_token_binding")
		return
	}
	if p.IsMondayOAuth21App() || p.RevocationURL == "" {
		fail(w, 502, "provider_revocation_failed")
		return
	}
	// Fence every token from this grant before contacting the provider. An
	// exchange already in flight cannot republish credentials after revocation.
	// Keep the binding as a tombstone so a failed provider call can be retried.
	if err := s.Store.update(func(state *State) error {
		current, exists := state.TokenBindings[s.tokenHash(p.AppID, p.ID, input.Token)]
		if !exists || !sameGrant(current, binding) {
			return ErrDenied
		}
		for hash, candidate := range state.TokenBindings {
			if sameGrant(candidate, binding) {
				candidate.Revoked = true
				state.TokenBindings[hash] = candidate
			}
		}
		return nil
	}); err != nil {
		fail(w, 500, "token_binding_failed")
		return
	}
	if s.Engine.Revoke(r.Context(), p, input.Token, "") != nil {
		fail(w, 502, "provider_revocation_failed")
		return
	}
	writeJSON(w, 200, map[string]bool{"revoked": true})
}
func (s *Server) groupAction(w http.ResponseWriter, installation Installation, id, action string, body []byte) {
	var input struct {
		Version uint64 `json:"version"`
	}
	if decode(body, &input) != nil {
		fail(w, 400, "invalid_group_action")
		return
	}
	if action == "recover" {
		if err := s.expireRotation(id); err != nil {
			fail(w, 500, "metadata_unavailable")
			return
		}
		state := s.Store.snapshot()
		group := state.Groups[id]
		if group == nil || group.Revoked {
			fail(w, 404, "not_found")
			return
		}
		if _, ok := group.Members[installation.ID]; !ok {
			fail(w, 403, "not_a_group_member")
			return
		}
		members := []Installation{}
		for member, v := range group.Members {
			if v == group.Version && member != installation.ID {
				members = append(members, state.Installations[member])
			}
		}
		s.mu.Lock()
		for _, member := range members {
			queue := s.recoveries[member.ID]
			if len(queue) < 1000 {
				s.recoveries[member.ID] = append(queue, Recovery{Group: id, Version: group.Version, Recipient: installation})
			}
		}
		s.mu.Unlock()
		writeJSON(w, 200, map[string]any{"group": id, "version": group.Version, "reconnect": group.Reconnect || len(members) == 0, "members": members})
		return
	}
	err := s.Store.update(func(state *State) error {
		group := state.Groups[id]
		if group == nil {
			return ErrDenied
		}
		if _, ok := group.Members[installation.ID]; !ok {
			return ErrDenied
		}
		switch action {
		case "commit":
			if input.Version != group.Version || group.Revoked {
				return ErrConflict
			}
			if group.Pending != "" && group.Pending != installation.ID {
				return ErrConflict
			}
			group.Members[installation.ID] = input.Version
			if group.Pending == installation.ID {
				group.Pending = ""
				group.Reconnect = false
			}
		case "disconnect":
			delete(group.Members, installation.ID)
		default:
			return ErrDenied
		}
		return nil
	})
	if err != nil {
		fail(w, 409, "group_conflict")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
func (s *Server) sendMail(w http.ResponseWriter, installation Installation, body []byte) {
	var e Envelope
	if decode(body, &e) != nil || e.Sender != installation.ID || !s.now().Before(e.ExpiresAt) || e.ExpiresAt.After(s.now().Add(10*time.Minute)) || len(e.Ciphertext) > 180000 {
		fail(w, 400, "invalid_envelope")
		return
	}
	state := s.Store.snapshot()
	group := state.Groups[e.Group]
	if group == nil || group.Revoked || group.Version != e.Version || group.Members[e.Sender] != e.Version {
		fail(w, 403, "invalid_group_generation")
		return
	}
	if _, ok := group.Members[e.Recipient]; !ok {
		fail(w, 403, "invalid_recipient")
		return
	}
	signature, err := encoding.DecodeString(e.Signature)
	public, _ := encoding.DecodeString(installation.PublicKey)
	if err != nil || !ed25519.Verify(public, e.signed(), signature) {
		fail(w, 403, "invalid_envelope_signature")
		return
	}
	s.mu.Lock()
	queue := []Envelope{}
	for _, old := range s.mail[e.Recipient] {
		if s.now().Before(old.ExpiresAt) && !(old.Group == e.Group && old.Sender == e.Sender) {
			queue = append(queue, old)
		}
	}
	if len(queue) > 1000 {
		s.mu.Unlock()
		fail(w, 429, "mailbox_full")
		return
	}
	s.mail[e.Recipient] = append(queue, e)
	s.mu.Unlock()
	writeJSON(w, 202, map[string]bool{"queued": true})
}
func (s *Server) receiveMail(w http.ResponseWriter, installation Installation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := []Envelope{}
	state := s.Store.snapshot()
	publicKeys := map[string]Installation{}
	groups := map[string]GroupInfo{}
	for _, e := range s.mail[installation.ID] {
		group := state.Groups[e.Group]
		if group != nil && !group.Revoked && s.now().Before(e.ExpiresAt) && group.Version == e.Version {
			if _, ok := group.Members[installation.ID]; ok {
				result = append(result, e)
				publicKeys[e.Sender] = state.Installations[e.Sender]
				groups[group.ID] = GroupInfo{ID: group.ID, AppID: group.AppID, Shop: group.Shop, ShopID: group.ShopID, Version: group.Version, Scopes: group.Scopes, AuthorizedAt: group.AuthorizedAt, CredentialDigest: group.CredentialDigest}
			}
		}
	}
	s.mail[installation.ID] = nil
	recoveries := []Recovery{}
	for _, request := range s.recoveries[installation.ID] {
		group := state.Groups[request.Group]
		if group != nil && !group.Revoked && group.Version == request.Version && group.Members[installation.ID] == request.Version {
			if _, ok := group.Members[request.Recipient.ID]; ok {
				recoveries = append(recoveries, request)
			}
		}
	}
	s.recoveries[installation.ID] = nil
	writeJSON(w, 200, Mail{Envelopes: result, Installations: publicKeys, Recoveries: recoveries, Groups: groups})
}
func (s *Server) encryptEvent(body []byte) (string, string, error) {
	block, err := aes.NewCipher(s.EventKey)
	if err != nil {
		return "", "", err
	}
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return "", "", err
	}
	return encoding.EncodeToString(gcm.Seal(nil, nonce, body, []byte("shopify-webhook-v1"))), encoding.EncodeToString(nonce), nil
}
func (s *Server) decryptEvent(event *Event) (json.RawMessage, error) {
	block, _ := aes.NewCipher(s.EventKey)
	gcm, _ := cipher.NewGCM(block)
	nonce, err := encoding.DecodeString(event.Nonce)
	if err != nil || len(nonce) != gcm.NonceSize() {
		return nil, ErrDenied
	}
	body, err := encoding.DecodeString(event.Ciphertext)
	if err != nil {
		return nil, ErrDenied
	}
	return gcm.Open(nil, nonce, body, []byte("shopify-webhook-v1"))
}
func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	p, ok := s.Providers["shopify"]
	if !ok {
		fail(w, 503, "provider_not_configured")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		fail(w, 413, "webhook_too_large")
		return
	}
	if oauth.VerifyShopifyWebhook(p, body, r.Header.Get("X-Shopify-Hmac-Sha256")) != nil {
		fail(w, 401, "invalid_provider_signature")
		return
	}
	topic := r.Header.Get("X-Shopify-Topic")
	if topic != "app/uninstalled" && topic != "customers/data_request" && topic != "customers/redact" && topic != "shop/redact" {
		fail(w, 400, "unsupported_topic")
		return
	}
	shop := r.Header.Get("X-Shopify-Shop-Domain")
	if !oauth.ValidShop(shop) || !json.Valid(body) {
		fail(w, 400, "invalid_webhook")
		return
	}
	if !s.admittedShop(shop) {
		fail(w, 403, "qa_shop_not_admitted")
		return
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(body, &payload) != nil {
		fail(w, 400, "invalid_webhook")
		return
	}
	// Shopify signs the body, not these routing headers. Bind the signed
	// numeric identity to the shop verified during confidential OAuth exchange.
	var signedShopID uint64
	idField := "shop_id"
	if topic == "app/uninstalled" {
		idField = "id"
	}
	if json.Unmarshal(payload[idField], &signedShopID) != nil || signedShopID == 0 {
		fail(w, 400, "missing_signed_shop_identity")
		return
	}
	if raw, exists := payload["shop_domain"]; exists {
		var signedDomain string
		if json.Unmarshal(raw, &signedDomain) != nil || signedDomain != shop {
			fail(w, 400, "shop_identity_mismatch")
			return
		}
	}
	group := groupID(p.AppID, shop)
	if g := s.Store.snapshot().Groups[group]; g != nil && (g.ShopID == 0 || g.ShopID != signedShopID) {
		fail(w, 400, "shop_identity_mismatch")
		return
	}
	minimal := map[string]json.RawMessage{}
	for _, key := range []string{"id", "shop_id", "shop_domain", "customer", "orders_requested", "orders_to_redact", "data_request"} {
		if v, ok := payload[key]; ok {
			minimal[key] = v
		}
	}
	for _, key := range []string{"customer", "data_request"} {
		if raw, ok := minimal[key]; ok {
			var nested map[string]json.RawMessage
			if json.Unmarshal(raw, &nested) != nil {
				fail(w, 400, "invalid_webhook")
				return
			}
			reduced := map[string]json.RawMessage{}
			for _, field := range []string{"id", "email"} {
				if key == "data_request" && field == "email" {
					continue
				}
				if value, ok := nested[field]; ok {
					reduced[field] = value
				}
			}
			minimal[key], _ = json.Marshal(reduced)
		}
	}
	data, _ := json.Marshal(minimal)
	minimal["shop_domain"], _ = json.Marshal(shop)
	data, _ = json.Marshal(minimal)
	deliveryID := r.Header.Get("X-Shopify-Webhook-Id")
	if deliveryID == "" {
		if !s.Engine.AllowLoopback {
			fail(w, 400, "missing_webhook_id")
			return
		}
		fallback := sha256.Sum256(body)
		deliveryID = hex.EncodeToString(fallback[:])
	}
	if len(deliveryID) > 128 || strings.ContainsAny(deliveryID, "\r\n\x00") {
		fail(w, 400, "invalid_webhook_id")
		return
	}
	occurredAt, parseErr := time.Parse(time.RFC3339Nano, r.Header.Get("X-Shopify-Triggered-At"))
	if parseErr != nil {
		if !s.Engine.AllowLoopback {
			fail(w, 400, "missing_webhook_time")
			return
		}
		occurredAt = s.now()
	}
	occurredAt = occurredAt.UTC()
	if occurredAt.Unix() <= 0 || occurredAt.After(s.now().Add(5*time.Minute)) {
		fail(w, 400, "invalid_webhook_time")
		return
	}
	bodyHash := sha256.Sum256(body)
	hash := sha256.Sum256([]byte(group + "/" + topic + "/" + deliveryID))
	eventID := hex.EncodeToString(hash[:])
	encrypted, nonce, err := s.encryptEvent(data)
	if err != nil {
		fail(w, 500, "event_storage_failed")
		return
	}
	err = s.Store.update(func(state *State) error {
		if previous, exists := state.Events[eventID]; exists {
			if previous.BodySHA256 != hex.EncodeToString(bodyHash[:]) {
				return ErrConflict
			}
			return nil
		}
		g := state.Groups[group]
		legacyURL := s.legacyShopifyWebhooks[topic]
		if g == nil && legacyURL == "" {
			return nil
		}
		acks := map[string]bool{}
		if g != nil {
			for member := range g.PrivacyRecipients {
				acks[member] = false
			}
		}
		state.Events[eventID] = &Event{ShopID: signedShopID, ReceiptVersion: 2, ID: eventID, Group: group, Topic: topic, Ciphertext: encrypted, Nonce: nonce, CreatedAt: s.now(), OccurredAt: occurredAt, BodySHA256: hex.EncodeToString(bodyHash[:]), Acknowledged: acks}
		assessUninstallAtReceipt(g, state.Events[eventID])
		if legacyURL != "" {
			state.Events[eventID].Legacy = &LegacyDelivery{URL: legacyURL, Shop: shop, WebhookID: deliveryID}
		}
		if topic != "shop/redact" {
			cutoff := occurredAt
			state.Events[eventID].AuthorizationCutoffAt = &cutoff
		}
		reconcileShopRedacts(state)
		if g != nil && topic == "app/uninstalled" && cutoffDeliveryReady(state, state.Events[eventID]) && !occurredAt.Before(g.AuthorizedAt) {
			g.Revoked = true
			g.Pending = ""
			g.Reconnect = true
		}
		return nil
	})
	if err != nil {
		fail(w, 500, "event_storage_failed")
		return
	}
	writeJSON(w, 200, map[string]bool{"accepted": true})
}
func (s *Server) events(w http.ResponseWriter, r *http.Request, installation Installation) {
	version := 1
	if r.URL.RawQuery != "" {
		if r.URL.RawQuery != "receipt_version=2" {
			fail(w, 400, "unsupported_receipt_version")
			return
		}
		version = 2
	}
	result := []map[string]any{}
	unsupported := false
	err := s.Store.update(func(state *State) error {
		reconcileShopRedacts(state)
		ids := sortedEventIDs(state)
		if version == 1 {
			for _, id := range ids {
				event := state.Events[id]
				if ack, ok := event.Acknowledged[installation.ID]; ok && !ack && event.Topic == "shop/redact" {
					unsupported = true
					return nil
				}
			}
		}
		for _, id := range ids {
			event := state.Events[id]
			ack, ok := event.Acknowledged[installation.ID]
			if !ok || ack {
				continue
			}
			if !cutoffDeliveryReady(state, event) {
				continue
			}
			if version == 2 && !validNativeReceipt(state, event) {
				continue
			}
			body, err := s.decryptEvent(event)
			if err != nil {
				return err
			}
			item := map[string]any{"id": event.ID, "group": event.Group, "topic": event.Topic, "payload": body, "created_at": event.CreatedAt, "occurred_at": event.OccurredAt}
			if version == 2 {
				item["receipt_version"] = 2
				item["authorization_cutoff_at"] = event.AuthorizationCutoffAt
				if event.Topic == "shop/redact" {
					item["uninstall_event_id"] = event.UninstallEventID
					g := state.Groups[event.Group]
					if g != nil && !event.AuthorizationCutoffAt.Before(g.AuthorizedAt) {
						g.Revoked = true
						g.Pending = ""
						g.Reconnect = true
					}
				}
				event.NativeEmitted = true
			}
			result = append(result, item)
			if len(result) >= 100 {
				break
			}
		}
		return nil
	})
	if err != nil {
		fail(w, 500, "event_decode_failed")
		return
	}
	if unsupported {
		fail(w, 426, "unsupported_receipt_version")
		return
	}
	writeJSON(w, 200, map[string]any{"events": result})
}
func (s *Server) ack(w http.ResponseWriter, installation Installation, id string) {
	err := s.Store.update(func(state *State) error {
		event := state.Events[id]
		if event == nil {
			return ErrDenied
		}
		quarantineHistoricalUninstalls(state)
		if !cutoffDeliveryReady(state, event) {
			return ErrDenied
		}
		if event.Topic == "shop/redact" && (!event.NativeEmitted || !validNativeReceipt(state, event)) {
			return ErrDenied
		}
		if _, ok := event.Acknowledged[installation.ID]; !ok {
			return ErrDenied
		}
		event.Acknowledged[installation.ID] = true
		all := event.Legacy == nil || event.Legacy.Acknowledged
		for _, ack := range event.Acknowledged {
			all = all && ack
		}
		if all {
			event.Ciphertext = ""
			event.Nonce = ""
		}
		return nil
	})
	if err != nil {
		fail(w, 404, "not_found")
		return
	}
	writeJSON(w, 200, map[string]bool{"acknowledged": true})
}

// HTTP requests must have a bounded deadline even when a host supplies a custom client.
func bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 25*time.Second)
}

func (s *Server) tokenHash(app, provider, token string) string {
	mac := hmac.New(sha256.New, s.EventKey)
	mac.Write([]byte(app + "\x00" + provider + "\x00" + token))
	return hex.EncodeToString(mac.Sum(nil))
}
func (s *Server) bindToken(installation, provider string, token oauth.Token) error {
	return s.Store.update(func(state *State) error {
		binding := TokenBinding{Installation: installation, Provider: provider, AppID: token.AppID, ExternalID: token.ExternalID, Scopes: token.Scopes, GrantID: randomID()}
		return s.bindTokenInState(state, binding, token, true)
	})
}

func sameGrant(a, b TokenBinding) bool {
	if a.Installation != b.Installation || a.Provider != b.Provider || a.AppID != b.AppID || a.ExternalID != b.ExternalID || a.MetadataClientID != b.MetadataClientID {
		return false
	}
	// Legacy metadata did not distinguish grants; invalidate its bindings for
	// this installation/provider/app together rather than lose the revocation fence.
	return a.GrantID == b.GrantID || a.GrantID == "" && b.GrantID == ""
}

func (s *Server) bindTokenInState(state *State, binding TokenBinding, token oauth.Token, freshConsent bool) error {
	if binding.ExternalID != token.ExternalID {
		return ErrDenied
	}
	var existing *TokenBinding
	for _, raw := range []string{token.AccessToken, token.RefreshToken} {
		if raw == "" {
			continue
		}
		hash := s.tokenHash(token.AppID, binding.Provider, raw)
		if old, exists := state.TokenBindings[hash]; exists {
			if old.Revoked || old.Installation != binding.Installation || old.Provider != binding.Provider || old.AppID != binding.AppID || old.ExternalID != binding.ExternalID || old.MetadataClientID != binding.MetadataClientID ||
				freshConsent && !sameScopes(old.Scopes, binding.Scopes) || !freshConsent && !scopeSubset(binding.Scopes, old.Scopes) {
				return ErrDenied
			}
			if !freshConsent && !sameGrant(binding, old) || existing != nil && !sameGrant(*existing, old) {
				return ErrDenied
			}
			copy := old
			existing = &copy
			binding.GrantID = old.GrantID
		}
	}
	state.TokenBindings[s.tokenHash(token.AppID, binding.Provider, token.AccessToken)] = binding
	if token.RefreshToken != "" {
		state.TokenBindings[s.tokenHash(token.AppID, binding.Provider, token.RefreshToken)] = binding
	}
	return nil
}

func (s *Server) bindRefreshedToken(installation, provider, previous string, expected TokenBinding, token oauth.Token) error {
	return s.Store.update(func(state *State) error {
		current, exists := state.TokenBindings[s.tokenHash(token.AppID, provider, previous)]
		if !exists || current.Revoked || !sameGrant(current, expected) || !sameScopes(current.Scopes, expected.Scopes) || current.Installation != installation || current.Provider != provider {
			return ErrDenied
		}
		current.Scopes = token.Scopes
		return s.bindTokenInState(state, current, token, false)
	})
}
func scopeSubset(requested, allowed []string) bool {
	known := map[string]bool{}
	for _, scope := range allowed {
		known[scope] = true
	}
	for _, scope := range requested {
		if !known[scope] {
			return false
		}
		delete(known, scope)
	}
	return true
}
func sameScopes(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	allowed := map[string]bool{}
	for _, v := range a {
		allowed[v] = true
	}
	for _, v := range b {
		if !allowed[v] {
			return false
		}
		delete(allowed, v)
	}
	return len(allowed) == 0
}
