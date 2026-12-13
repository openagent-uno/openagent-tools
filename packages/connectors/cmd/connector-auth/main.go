package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/central"
	slackchannel "github.com/openagent-uno/openagent-tools/packages/connectors/channels/slack"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8094", "HTTP listener behind a TLS ingress")
	origin := flag.String("origin", "https://auth.openagent.uno", "Public HTTPS origin")
	statePath := flag.String("state", "", "Single-writer durable metadata path")
	providersPath := flag.String("providers", "", "Reviewed provider configuration JSON")
	keyPath := flag.String("event-key", "", "File containing a 32-byte hex encryption key for webhook storage")
	legacyPath := flag.String("legacy-shopify-webhooks", "", "Reviewed topic-to-HTTPS-product webhook routes for existing installations")
	qaPath := flag.String("qa-enrollment", "", "Startup-only installation/store allowlist; public readiness remains disabled")
	shopifyQAPath := flag.String("shopify-qa-enrollment", "", "Startup-only Shopify installation/store allowlist; other providers remain public")
	shopifyClosed := flag.Bool("shopify-new-consents-disabled", false, "Pause new Shopify starts during webhook cutover; existing grants and other providers remain available")
	centralConfig := flag.String("central-config", "", "Opt-in reviewed central catalog, signing and encrypted credential-vault configuration")
	slackChannelConfig := flag.String("slack-channel-config", "", "Separate opt-in official Slack bot channel configuration; never imports MCP/user tokens")
	prepareKeysFrom := flag.String("prepare-central-keys-from", "", "Init-only projected secret source directory")
	prepareKeysTo := flag.String("prepare-central-keys-to", "", "Init-only private in-memory key destination directory")
	flag.Parse()
	if *prepareKeysFrom != "" || *prepareKeysTo != "" {
		if central.PrepareKeyFiles(*prepareKeysFrom, *prepareKeysTo) != nil {
			fatal()
		}
		return
	}
	if *statePath == "" || *providersPath == "" || *keyPath == "" {
		fmt.Fprintln(os.Stderr, "state, providers and event-key are required")
		os.Exit(1)
	}
	data, err := os.ReadFile(*providersPath)
	if err != nil {
		fatal()
	}
	var providers []oauth.Provider
	if json.Unmarshal(data, &providers) != nil {
		fatal()
	}
	keyData, err := os.ReadFile(*keyPath)
	if err != nil {
		fatal()
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(keyData)))
	if err != nil || len(key) != 32 {
		fatal()
	}
	store, err := auth.NewStore(*statePath)
	if err != nil {
		fatal()
	}
	handler, err := auth.NewServer(store, oauth.Engine{}, providers, *origin, key)
	if err != nil {
		fatal()
	}
	if *legacyPath != "" {
		data, err := os.ReadFile(*legacyPath)
		var routes map[string]string
		if err != nil || json.Unmarshal(data, &routes) != nil || handler.ConfigureLegacyShopifyWebhooks(routes) != nil {
			fatal()
		}
	}
	if *qaPath != "" {
		data, err := os.ReadFile(*qaPath)
		var config auth.QAEnrollment
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err != nil || decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF || handler.ConfigureQAEnrollment(config) != nil {
			fatal()
		}
	}
	if *shopifyQAPath != "" {
		data, err := os.ReadFile(*shopifyQAPath)
		var config auth.QAEnrollment
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err != nil || decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF || handler.ConfigureShopifyQAEnrollment(config) != nil {
			fatal()
		}
	}
	if *shopifyClosed && handler.ConfigureShopifyNewConsentsDisabled() != nil {
		fatal()
	}
	mux := http.NewServeMux()
	if *centralConfig != "" {
		runtime, err := connectors.NewRuntime(nil)
		if err != nil {
			fatal()
		}
		service, closeVault, err := central.LoadService(*centralConfig, handler, runtime)
		if err != nil {
			fatal()
		}
		defer closeVault()
		mux.Handle("/v1/registry/", service)
		mux.Handle("/v1/execution/", service)
		mux.Handle("/v1/credential-setup/", service)
	}
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if len(handler.Providers) == 0 || handler.QAEnrollmentEnabled() {
			http.Error(w, "provider activation pending", 503)
			return
		}
		w.WriteHeader(200)
	})
	if *slackChannelConfig != "" {
		forbidden := []string{*statePath}
		if *centralConfig != "" {
			raw, e := os.ReadFile(*centralConfig)
			var centralPaths struct {
				VaultPath string `json:"vault_path"`
			}
			if e != nil || json.Unmarshal(raw, &centralPaths) != nil || centralPaths.VaultPath == "" {
				fatal()
			}
			forbidden = append(forbidden, centralPaths.VaultPath)
		}
		channels, closeChannels, e := slackchannel.LoadService(*slackChannelConfig, handler, forbidden...)
		if e != nil {
			fatal()
		}
		defer closeChannels()
		mux.Handle(slackchannel.Prefix+"/", channels)
	}
	mux.Handle("/", handler)
	server := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go handler.RunLegacyShopifyDeliveries(ctx)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if err = server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fatal()
	}
}
func fatal() {
	fmt.Fprintln(os.Stderr, "connector authentication service configuration or startup failed")
	os.Exit(1)
}
