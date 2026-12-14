package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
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

var (
	errStartup            = errors.New("connector authentication service configuration or startup failed")
	errCentralMaintenance = errors.New("connector authentication service central vault maintenance failed")
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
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
			return errStartup
		}
		return nil
	}
	if *statePath == "" || *providersPath == "" || *keyPath == "" {
		return errors.New("state, providers and event-key are required")
	}
	data, err := os.ReadFile(*providersPath)
	if err != nil {
		return errStartup
	}
	var providers []oauth.Provider
	if json.Unmarshal(data, &providers) != nil {
		return errStartup
	}
	keyData, err := os.ReadFile(*keyPath)
	if err != nil {
		return errStartup
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(keyData)))
	if err != nil || len(key) != 32 {
		return errStartup
	}
	store, err := auth.NewStore(*statePath)
	if err != nil {
		return errStartup
	}
	handler, err := auth.NewServer(store, oauth.Engine{}, providers, *origin, key)
	if err != nil {
		return errStartup
	}
	if *legacyPath != "" {
		data, err := os.ReadFile(*legacyPath)
		var routes map[string]string
		if err != nil || json.Unmarshal(data, &routes) != nil || handler.ConfigureLegacyShopifyWebhooks(routes) != nil {
			return errStartup
		}
	}
	if *qaPath != "" {
		data, err := os.ReadFile(*qaPath)
		var config auth.QAEnrollment
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err != nil || decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF || handler.ConfigureQAEnrollment(config) != nil {
			return errStartup
		}
	}
	if *shopifyQAPath != "" {
		data, err := os.ReadFile(*shopifyQAPath)
		var config auth.QAEnrollment
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err != nil || decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF || handler.ConfigureShopifyQAEnrollment(config) != nil {
			return errStartup
		}
	}
	if *shopifyClosed && handler.ConfigureShopifyNewConsentsDisabled() != nil {
		return errStartup
	}
	mux := http.NewServeMux()
	var maintainCentral func(context.Context, time.Duration) error
	if *centralConfig != "" {
		runtime, err := connectors.NewRuntime(nil)
		if err != nil {
			return errStartup
		}
		service, closeVault, err := central.LoadService(*centralConfig, handler, runtime)
		if err != nil {
			return errStartup
		}
		defer closeVault()
		maintainCentral = service.RunMaintenance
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
				return errStartup
			}
			forbidden = append(forbidden, centralPaths.VaultPath)
		}
		channels, closeChannels, e := slackchannel.LoadService(*slackChannelConfig, handler, forbidden...)
		if e != nil {
			return errStartup
		}
		defer closeChannels()
		mux.Handle(slackchannel.Prefix+"/", channels)
	}
	mux.Handle("/", handler)
	server := &http.Server{Addr: *listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go handler.RunLegacyShopifyDeliveries(ctx)
	return serveBroker(ctx, server, maintainCentral)
}

func serveBroker(ctx context.Context, server *http.Server, maintainCentral func(context.Context, time.Duration) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var maintenanceDone chan error
	if maintainCentral != nil {
		maintenanceDone = make(chan error, 1)
		go func() {
			if err := maintainCentral(ctx, time.Minute); err != nil || ctx.Err() == nil {
				maintenanceDone <- errCentralMaintenance
				cancel()
				return
			}
			maintenanceDone <- nil
		}()
	}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
	}()

	listenErr := server.ListenAndServe()
	cancel()
	<-shutdownDone
	if maintenanceDone != nil {
		if err := <-maintenanceDone; err != nil {
			return err
		}
	}
	if listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
		return errStartup
	}
	return nil
}
