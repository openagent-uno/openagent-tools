package central

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
)

const manualTokenPath = "/v1/credential-setup/token/"
const manualTokenTTL = 10 * time.Minute
const manualTokenPrefix = "manual-token-v1:"

type manualTokenSetup struct {
	Installation auth.Installation `json:"installation"`
	Nonce        string            `json:"nonce"`
	ExpiresAt    time.Time         `json:"expires_at"`
}

type manualTokenEntry struct {
	Setup *manualTokenSetup `json:"setup,omitempty"`
	Token string            `json:"token,omitempty"`
}

// Keep the new credential format in an opaque, encrypted extension. Older
// vault readers preserve these bytes without admitting the token connector.
func manualTokenKey(id string) string {
	return manualTokenPrefix + id
}

func readManualToken(state VaultState, id string) (manualTokenEntry, error) {
	var entry manualTokenEntry
	err := vaultJSON(state.Extensions[manualTokenKey(id)], &entry)
	return entry, err
}

func putManualToken(state *VaultState, id string, entry manualTokenEntry) error {
	encoded, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if state.Extensions == nil {
		state.Extensions = make(map[string]json.RawMessage)
	}
	state.Extensions[manualTokenKey(id)] = encoded
	return nil
}

// The URL fragment stays in the browser. It is sent only in the setup POST,
// never in a request path, Referer or redirect.
const manualBootstrapScript = `const form=document.getElementById("setup");const ticket=location.hash.slice(1);history.replaceState(null,"",location.pathname);if(/^[0-9a-f]{112}$/.test(ticket)){form.elements.ticket.value=ticket;form.requestSubmit();}`

var manualBootstrapPolicy = func() string {
	sum := sha256.Sum256([]byte(manualBootstrapScript))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}()

var manualTokenPage = template.Must(template.New("manual-token").Parse(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Connect {{.Provider}}</title>
<main>
  <h1>Connect {{.Provider}}</h1>
  <p>Enter an API token scoped to the data you want to share. The connector service stores the token encrypted and uses it for the selected read operations.</p>
  <p>Host <strong>{{.Host}}</strong></p>
  <p>Workspace <code>{{.Recipient.WorkspaceID}}</code></p>
  <p>Account <code>{{.Recipient.SubjectID}}</code></p>
  <ul>{{range .Operations}}<li><code>{{.}}</code></li>{{end}}</ul>
  <form method="post" action="{{.Submit}}" autocomplete="off">
    <input type="hidden" name="ticket" value="{{.Ticket}}">
    <label>API token <input name="token" type="password" required autocomplete="off" spellcheck="false"></label>
    <button type="submit">Save API token</button>
  </form>
</main>
</html>`))

func isLowerHex(value string, n int) bool {
	return len(value) == n && strings.IndexFunc(value, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) == -1
}

func validManualTicketShape(ticket string) bool {
	return isLowerHex(ticket, 112)
}

func (s *Server) manualTicket(id, nonce string) string {
	mac := hmac.New(sha256.New, s.config.Auth.EventKey)
	_, _ = io.WriteString(mac, "central/manual-token/v1:"+id+":"+nonce)
	return nonce + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) beginManualToken(installation auth.Installation, record *CredentialRecord) *manualTokenEntry {
	nonce := randomHandle()
	id := record.Public.ID
	record.Public.Status = "pending"
	record.Public.AuthorizationURL = s.config.Auth.Origin + manualTokenPath + id + "#" + s.manualTicket(id, nonce)
	return &manualTokenEntry{Setup: &manualTokenSetup{
		Installation: installation, Nonce: nonce, ExpiresAt: s.now().Add(manualTokenTTL),
	}}
}

func (s *Server) manualRecord(record CredentialRecord, entry manualTokenEntry, nonce string) bool {
	setup := entry.Setup
	if setup == nil || record.Installation != setup.Installation.ID || record.Public.Status != "pending" ||
		!s.now().Before(setup.ExpiresAt) || setup.Nonce != nonce || entry.Token != "" {
		return false
	}
	descriptor, err := s.current(record)
	return err == nil && descriptor.Item.Auth == "token"
}

func clearExpiredManualToken(state *VaultState, record *CredentialRecord) {
	record.Public.Status = "failed"
	record.Public.AuthorizationURL = ""
	record.Binding.Enabled = false
	delete(state.Extensions, manualTokenKey(record.Public.ID))
	state.Connections[record.Public.ID] = *record
}

func pruneManualTokens(state *VaultState, now time.Time) (changed bool) {
	for key := range state.Extensions {
		id, known := strings.CutPrefix(key, manualTokenPrefix)
		if !known {
			continue
		}
		record := state.Connections[id]
		switch record.Public.Status {
		case "connected":
		case "pending":
			entry, err := readManualToken(*state, id)
			if err != nil || entry.Setup == nil || !now.Before(entry.Setup.ExpiresAt) {
				clearExpiredManualToken(state, &record)
				changed = true
			}
		default:
			delete(state.Extensions, key)
			changed = true
		}
	}
	return changed
}

func (s *Server) manualSetupStatus(installation auth.Installation, record CredentialRecord) (CredentialRecord, error) {
	id := record.Public.ID
	state, err := s.config.Vault.View()
	if err != nil {
		return CredentialRecord{}, err
	}
	record = state.Connections[id]
	if record.Public.Status != "pending" {
		return record, nil
	}
	entry, err := readManualToken(state, id)
	if err != nil || entry.Setup == nil {
		return CredentialRecord{}, auth.ErrDenied
	}
	if entry.Token == "" && s.now().Before(entry.Setup.ExpiresAt) {
		return record, nil
	}
	err = s.config.Auth.WithCentralInstallation(installation, func() error {
		return s.config.Vault.Update(func(state *VaultState) error {
			record = state.Connections[id]
			if record.Installation != installation.ID {
				return auth.ErrDenied
			}
			if _, err := s.current(record); err != nil {
				return err
			}
			if record.Public.Status != "pending" {
				return nil
			}
			entry, err := readManualToken(*state, id)
			if err != nil || entry.Setup == nil || entry.Setup.Installation != installation {
				return auth.ErrDenied
			}
			if !s.now().Before(entry.Setup.ExpiresAt) {
				clearExpiredManualToken(state, &record)
			} else if entry.Token != "" {
				record.Public.Status = "connected"
				state.Connections[id] = record
				return putManualToken(state, id, manualTokenEntry{Token: entry.Token})
			}
			return nil
		})
	})
	return record, err
}

func (s *Server) manualToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// A no-referrer navigation can send Origin: null for HTML form posts.
	// Same-origin keeps the exact origin and never includes the URL fragment.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; script-src "+manualBootstrapPolicy)
	w.Header().Set("X-Frame-Options", "DENY")
	id, step, nested := strings.Cut(strings.TrimPrefix(r.URL.Path, manualTokenPath), "/")
	if r.URL.RawQuery != "" || r.URL.RawPath != "" || !isLowerHex(id, 48) || nested && step != "open" {
		http.NotFound(w, r)
		return
	}
	submit := manualTokenPath + id
	if r.Method == http.MethodGet && !nested {
		_, _ = io.WriteString(w, `<!doctype html><html lang="en"><meta charset="utf-8"><title>Open connector setup</title><form id="setup" method="post" action="`+
			submit+`/open"><input type="hidden" name="ticket"></form><p>Open this setup link from your application. JavaScript is required to open the form.</p><script>`+manualBootstrapScript+`</script></html>`)
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/x-www-form-urlencoded" || r.Header.Get("Origin") != s.config.Auth.Origin {
		http.Error(w, "Setup request denied", http.StatusForbidden)
		return
	}
	maxSize, fields := int64(3*(64<<10)+256), 2
	if nested {
		maxSize, fields = 256, 1
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSize)
	if r.ParseForm() != nil || len(r.PostForm) != fields || len(r.PostForm["ticket"]) != 1 || !nested && len(r.PostForm["token"]) != 1 {
		http.Error(w, "Invalid setup request", http.StatusBadRequest)
		return
	}
	ticket := r.PostForm.Get("ticket")
	if !validManualTicketShape(ticket) || !hmac.Equal([]byte(ticket), []byte(s.manualTicket(id, ticket[:48]))) {
		http.Error(w, "Setup link unavailable", http.StatusGone)
		return
	}
	token := r.PostForm.Get("token")
	if !nested {
		if _, err := domain.NewCredential(domain.CredentialAPIToken, token, "", "", "central", nil); err != nil {
			http.Error(w, "Invalid API token format", http.StatusBadRequest)
			return
		}
	}
	if !s.enter(r.Context()) {
		http.Error(w, "Setup temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	defer s.leave()
	state, err := s.config.Vault.View()
	if err != nil {
		http.Error(w, "Setup temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	record := state.Connections[id]
	entry, err := readManualToken(state, id)
	if err != nil || !s.manualRecord(record, entry, ticket[:48]) {
		http.Error(w, "Setup link unavailable", http.StatusGone)
		return
	}
	if nested {
		if err := s.config.Auth.WithCentralInstallation(entry.Setup.Installation, func() error { return nil }); err != nil {
			http.Error(w, "Setup link unavailable", http.StatusGone)
			return
		}
		_ = manualTokenPage.Execute(w, struct {
			Provider, Host, Submit, Ticket string
			Recipient                      Recipient
			Operations                     []string
		}{record.Binding.DisplayName, entry.Setup.Installation.Name, submit, ticket, record.Public.Recipient, record.Public.Operations})
		return
	}

	err = s.config.Auth.WithCentralInstallation(entry.Setup.Installation, func() error {
		return s.config.Vault.Update(func(state *VaultState) error {
			current := state.Connections[id]
			entry, err := readManualToken(*state, id)
			if err != nil || !s.manualRecord(current, entry, ticket[:48]) {
				return auth.ErrDenied
			}
			current.Public.AuthorizationURL = ""
			state.Connections[id] = current
			entry.Token = token
			return putManualToken(state, id, entry)
		})
	})
	if err != nil {
		http.Error(w, "Setup link unavailable", http.StatusGone)
		return
	}
	_, _ = io.WriteString(w, "<!doctype html><html lang=en><title>API token saved</title><main><h1>API token saved</h1><p>Return to the application to use the connector.</p></main></html>")
}
