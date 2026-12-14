//go:build darwin || linux

package central

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
)

func TestHostedTokenReadAndRevocation(t *testing.T) {
	t.Run("unkeyed", func(t *testing.T) { testHostedTokenReadAndRevocation(t, false) })
	t.Run("timed", func(t *testing.T) { testHostedTokenReadAndRevocation(t, true) })
}

func testHostedTokenReadAndRevocation(t *testing.T, timed bool) {
	t.Helper()
	fixture := newCentralServerFixture(t)
	ctx := t.Context()
	const token = "fixture-token-3b94e4e"
	const operation = "files.airtable.bases.list"
	var calls atomic.Int32
	doer := qualificationRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.String() != "https://api.airtable.com/v0/meta/bases" ||
			r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("unexpected provider request or credential")
		}
		body := `{"bases":[{"id":"appExample","name":"` + token + `","permissionLevel":"read"}]}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})
	runtime, err := connectors.NewRuntime(&http.Client{Transport: doer})
	if err != nil {
		t.Fatal(err)
	}
	var descriptor Descriptor
	for _, entry := range BuildDescriptors(runtime, map[string]bool{"airtable": true}, nil) {
		if entry.Item.ID == "airtable" {
			descriptor = entry
		}
	}
	if !descriptor.Item.Available || descriptor.Setup.Interaction != "hosted" {
		t.Fatal("compiled read-only token adapter was not admitted")
	}
	backend, err := NewServer(Config{
		Auth: fixture.broker, Vault: fixture.vault, Registry: fixtureRegistry(t, fixture.key, 2, descriptor), Executor: runtime,
	})
	if err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	backend.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	fixture.backend.Store(backend)
	if catalog, err := fixture.client.Catalog(ctx); err != nil || catalog.Revision != 3 || len(catalog.Connectors) != 1 || !catalog.Connectors[0].Item.Available {
		t.Fatal("signed catalog did not advertise the token connector", err)
	}
	legacyRegistry, err := fixture.http.Client().Get(fixture.http.URL + "/v1/registry/catalog")
	if err != nil {
		t.Fatal(err)
	}
	var sealedLegacy SignedCatalog
	err = json.NewDecoder(legacyRegistry.Body).Decode(&sealedLegacy)
	legacyRegistry.Body.Close()
	legacy, legacyErr := fixture.client.verifyCatalog(sealedLegacy)
	if err != nil || legacyErr != nil || legacy.Revision != 2 || legacy.Connectors[0].Item.Available ||
		legacyRegistry.Header.Get("Vary") != SetupProfileHeader {
		t.Fatal("legacy projection did not preserve compatible discovery")
	}
	create := func() Connection {
		t.Helper()
		request := CreateRequest{CatalogID: descriptor.Item.ID, ContractSHA256: descriptor.ContractSHA256,
			Recipient: fixture.recipient, Operations: []string{operation}}
		if timed {
			id, err := newTimedCreateAttemptID(backend.now())
			if err != nil {
				t.Fatal(err)
			}
			request.AttemptID = id
		}
		connection, err := fixture.client.Create(ctx, request)
		if err != nil || connection.Status != "pending" || connection.AuthorizationURL == "" {
			t.Fatal("hosted setup was not issued", err)
		}
		return connection
	}
	browser := fixture.http.Client()
	form := func(c Connection, origin string, suppliedToken *string, expected int) []byte {
		t.Helper()
		link, err := url.Parse(c.AuthorizationURL)
		if err != nil || !validManualTicketShape(link.Fragment) {
			t.Fatal("invalid hosted setup URL shape")
		}
		payload := url.Values{"ticket": {link.Fragment}}
		action := link.Path + "/open"
		if suppliedToken != nil {
			payload.Set("token", *suppliedToken)
			action = link.Path
		}
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, fixture.http.URL+action, strings.NewReader(payload.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response, err := browser.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != expected || bytes.Contains(body, []byte(token)) {
			t.Fatalf("unexpected hosted setup response: %d, want %d", response.StatusCode, expected)
		}
		return body
	}
	pending := create()
	response, err := browser.Get(pending.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || response.Header.Get("Cache-Control") != "no-store" ||
		response.Header.Get("Referrer-Policy") != "same-origin" || !strings.Contains(response.Header.Get("Content-Security-Policy"), "form-action 'self'") ||
		bytes.Contains(page, []byte("Airtable")) || !bytes.Contains(page, []byte(manualBootstrapScript)) {
		t.Fatal("bootstrap leaked connection metadata or omitted the hashed script")
	}
	page = form(pending, fixture.http.URL, nil, http.StatusOK)
	if !bytes.Contains(page, []byte("Airtable")) || !bytes.Contains(page, []byte(operation)) {
		t.Fatal("authorized setup page did not explain the token access")
	}
	if _, err := fixture.other.Connection(ctx, pending.ID, fixture.recipient); err == nil {
		t.Fatal("another installation could read the pending connection")
	}
	if _, err := fixture.client.Connection(ctx, pending.ID, Recipient{"workspace", "other-owner"}); err == nil {
		t.Fatal("another recipient could read the pending connection")
	}
	attempt := fixture.invocation(pending, "attempt", operation)
	if _, err := fixture.client.Invoke(ctx, pending.ID, attempt); err == nil || calls.Load() != 0 {
		t.Fatal("pending setup invoked the provider")
	}
	bodyToken, malformed := token, "bad\r\nformat"
	form(pending, "https://unrelated.example", &bodyToken, http.StatusForbidden)
	form(pending, fixture.http.URL, &malformed, http.StatusBadRequest)
	form(pending, fixture.http.URL, &bodyToken, http.StatusOK)
	form(pending, fixture.http.URL, &bodyToken, http.StatusGone)
	if _, err := fixture.client.Invoke(ctx, pending.ID, attempt); err == nil || calls.Load() != 0 {
		t.Fatal("browser submission alone activated execution")
	}
	connected, err := fixture.client.Connection(ctx, pending.ID, fixture.recipient)
	if err != nil || connected.Status != "connected" || connected.AuthorizationURL != "" {
		t.Fatal("signed client did not learn that the token had been saved", err)
	}
	result, err := fixture.client.Invoke(ctx, pending.ID, attempt)
	resultBytes, _ := json.Marshal(result)
	if err != nil || result.Status != "succeeded" || !result.ResultAvailable || calls.Load() != 1 ||
		bytes.Contains(resultBytes, []byte(token)) {
		t.Fatal("reviewed read failed or returned the token", err)
	}
	sealed, err := os.ReadFile(fixture.vault.path)
	if err != nil || bytes.Contains(sealed, []byte(token)) {
		t.Fatal("provider token was persisted outside encrypted custody")
	}
	if value, err := fixture.client.Disconnect(ctx, connected.ID, fixture.recipient); err != nil || value.Status != "disconnected" {
		t.Fatal("disconnect failed", err)
	}
	state, err := fixture.vault.View()
	if err != nil || state.Extensions[manualTokenKey(connected.ID)] != nil {
		t.Fatal("disconnect retained the usable token material")
	}
	if _, err := fixture.client.Invoke(ctx, connected.ID, fixture.invocation(connected, "after-disconnect", operation)); err == nil || calls.Load() != 1 {
		t.Fatal("disconnected token invoked the provider")
	}

	expiring := create()
	clock.Add(int64(manualTokenTTL))
	form(expiring, fixture.http.URL, &bodyToken, http.StatusGone)
	expired, err := fixture.client.Connection(ctx, expiring.ID, fixture.recipient)
	if err != nil || expired.Status != "failed" || expired.AuthorizationURL != "" {
		t.Fatal("expired browser setup was advertised as usable", err)
	}
	state, err = fixture.vault.View()
	if err != nil || state.Extensions[manualTokenKey(expiring.ID)] != nil {
		t.Fatal("expired browser setup retained its admission ticket")
	}
}
