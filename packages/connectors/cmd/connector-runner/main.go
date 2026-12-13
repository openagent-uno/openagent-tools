// connector-runner is a local trusted-host protocol. It is never an unauthenticated network server.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	connectors "github.com/openagent-uno/openagent-tools/packages/connectors"
	"github.com/openagent-uno/openagent-tools/packages/connectors/auth"
	"github.com/openagent-uno/openagent-tools/packages/connectors/central"
	"github.com/openagent-uno/openagent-tools/packages/connectors/domain"
	"github.com/openagent-uno/openagent-tools/packages/connectors/oauth"
)

type request struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}
type response struct {
	ID             string `json:"id"`
	Result         any    `json:"result,omitempty"`
	Error          string `json:"error,omitempty"`
	ProviderStatus int    `json:"provider_status,omitempty"`
}

// Keep the legacy error string envelope. The additive status is emitted only
// for a closed provider signal, never from raw error text or response payloads.
func runnerFailure(err error) (string, int) {
	if remote, ok := err.(*auth.RemoteError); ok {
		return remote.Code, 0
	}
	if remote, ok := err.(*central.RemoteError); ok {
		return remote.Code, 0
	}
	switch {
	case errors.Is(err, central.ErrRunnerUnconfigured):
		return "central_runner_unconfigured", 0
	case errors.Is(err, central.ErrInvalidCatalog):
		return "central_catalog_invalid", 0
	case errors.Is(err, central.ErrCatalogRollback):
		return "central_catalog_rollback", 0
	case errors.Is(err, central.ErrTransport):
		return "central_transport_unavailable", 0
	case errors.Is(err, central.ErrInvalidResponse):
		return "invalid_response", 0
	}
	var failure *domain.ProviderError
	if errors.As(err, &failure) && failure != nil {
		valid := false
		switch failure.Kind {
		case "sync_reset_required", "resource_gone":
			valid = failure.StatusCode == 410
		case "version_conflict":
			valid = failure.StatusCode == 412
		case "rate_limited":
			valid = failure.StatusCode == 429
		case "provider_permission":
			valid = failure.StatusCode == 401 || failure.StatusCode == 403
		case "network_error":
			valid = failure.StatusCode == 0
		case "invalid_response", "provider_error":
			valid = failure.StatusCode >= 100 && failure.StatusCode <= 599
		}
		if valid {
			return failure.Kind, failure.StatusCode
		}
	}
	return "connector_request_failed", 0
}

func main() {
	identityPath := flag.String("identity-file", "", "Host-owned installation identity file")
	broker := flag.String("broker", "https://auth.openagent.uno", "Official authentication service")
	product := flag.String("product", "openagent", "Product name")
	name := flag.String("name", "OpenAgent server", "Installation display name")
	ownPath := flag.String("oauth-providers", "", "Optional host-owned app configuration with loopback callbacks")
	centralOrigin := flag.String("central-origin", "", "Explicit HTTPS origin for shared connector execution")
	centralTrust := flag.String("central-trust-keys", "", "Absolute path to operator-pinned shared catalog public keys")
	flag.Parse()
	local, localErr := auth.NewLocalOAuth(*ownPath)
	if localErr != nil {
		fmt.Fprintln(os.Stderr, "own-app configuration unavailable")
		os.Exit(1)
	}
	defer local.Close()
	runtime, err := connectors.NewRuntime(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connector runtime unavailable")
		os.Exit(1)
	}
	var client *auth.Client
	var identity auth.Identity
	if *identityPath != "" {
		identity, err = auth.LoadIdentity(*identityPath, *product, *name)
		if err != nil {
			fmt.Fprintln(os.Stderr, "connector installation identity unavailable")
			os.Exit(1)
		}
		client = &auth.Client{Origin: *broker, Identity: identity}
	}
	var centralClient *central.Client
	if *centralOrigin != "" || *centralTrust != "" {
		keys, err := central.LoadTrustKeys(*centralTrust)
		if err != nil || *centralOrigin == "" {
			fmt.Fprintln(os.Stderr, "central connector configuration unavailable")
			os.Exit(1)
		}
		centralClient = &central.Client{Origin: *centralOrigin, Identity: identity, TrustKeys: keys}
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 65536), 32<<20)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var req request
		reply := response{}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			reply.Error = "invalid_request"
			_ = encoder.Encode(reply)
			continue
		}
		reply.ID = req.ID
		ctx := context.Background()
		centralRequest := strings.HasPrefix(req.Method, "central.")
		switch req.Method {
		case "catalog":
			reply.Result = connectors.Catalog()
		case "tools":
			var binding connectors.Binding
			if json.Unmarshal(req.Params, &binding) != nil {
				err = auth.ErrDenied
			} else {
				reply.Result, err = runtime.Tools(binding)
			}
		case "invoke":
			var call connectors.Call
			if json.Unmarshal(req.Params, &call) != nil {
				err = auth.ErrDenied
			} else {
				reply.Result, err = runtime.Invoke(ctx, call)
			}
		default:
			if centralRequest {
				reply.Result, err = central.DispatchRunner(ctx, centralClient, req.Method, req.Params)
				break
			}
			if client == nil {
				err = auth.ErrDenied
				break
			}
			switch req.Method {
			case "auth.register":
				if local == nil {
					err = client.Register(ctx)
				}
				reply.Result = map[string]string{"installation": client.Identity.ID()}
			case "auth.start":
				var start auth.Start
				start, err = startReceiptParams(req.Params)
				if err == nil {
					if local.HasProvider(start.Provider) {
						reply.Result, err = local.Start(start)
					} else {
						err = client.Register(ctx)
						if err == nil {
							reply.Result, err = client.Start(ctx, start)
						}
					}
				}
			case "auth.poll", "auth.redeem":
				var p struct {
					ID string `json:"id"`
				}
				err = json.Unmarshal(req.Params, &p)
				if err == nil {
					if req.Method == "auth.poll" {
						if local.Owns(p.ID) {
							reply.Result, err = local.Transaction(p.ID)
						} else {
							reply.Result, err = client.Transaction(ctx, p.ID)
						}
					} else {
						if local.Owns(p.ID) {
							reply.Result, err = local.Redeem(ctx, p.ID)
						} else {
							reply.Result, err = client.Redeem(ctx, p.ID)
						}
					}
				}
			case "auth.refresh":
				var p struct {
					Provider string      `json:"provider"`
					Token    oauth.Token `json:"token"`
				}
				err = json.Unmarshal(req.Params, &p)
				if err == nil {
					if local.Issued(p.Provider, p.Token.AppID) {
						reply.Result, err = local.Refresh(ctx, p.Provider, p.Token)
					} else {
						reply.Result, err = client.Refresh(ctx, p.Provider, p.Token)
					}
				}
			case "auth.publish":
				var rotation auth.Rotation
				err = json.Unmarshal(req.Params, &rotation)
				if err == nil {
					err = client.Publish(ctx, rotation)
				}
			case "sync.mail":
				reply.Result, err = client.Mail(ctx)
			case "sync.open":
				var p struct {
					Envelope auth.Envelope     `json:"envelope"`
					Sender   auth.Installation `json:"sender"`
					Group    auth.GroupInfo    `json:"group"`
				}
				err = json.Unmarshal(req.Params, &p)
				if err == nil {
					var plaintext []byte
					plaintext, err = auth.Open(client.Identity, p.Sender, p.Envelope, timeNow())
					if err == nil {
						var token oauth.Token
						err = json.Unmarshal(plaintext, &token)
						if err == nil && (p.Group.ID != p.Envelope.Group || !p.Group.Validates(token)) {
							err = auth.ErrDenied
						}
						reply.Result = token
					}
				}
			case "sync.send":
				var p struct {
					Recipient auth.Installation `json:"recipient"`
					Group     string            `json:"group"`
					Token     oauth.Token       `json:"token"`
				}
				err = json.Unmarshal(req.Params, &p)
				if err == nil {
					var data []byte
					data, err = json.Marshal(p.Token)
					if err == nil {
						var envelope auth.Envelope
						envelope, err = auth.Seal(client.Identity, p.Recipient, p.Group, p.Token.Version, data, timeNow())
						if err == nil {
							err = client.Send(ctx, envelope)
						}
					}
				}
			case "sync.commit", "sync.recover", "sync.disconnect":
				var p struct {
					Group   string `json:"group"`
					Version uint64 `json:"version"`
				}
				err = json.Unmarshal(req.Params, &p)
				if err == nil {
					switch req.Method {
					case "sync.commit":
						err = client.Commit(ctx, p.Group, p.Version)
					case "sync.recover":
						reply.Result, err = client.Recover(ctx, p.Group)
					case "sync.disconnect":
						err = client.Disconnect(ctx, p.Group)
					}
				}
			case "events":
				reply.Result, err = dispatchEvents(ctx, client, req.Params)
			case "events.ack":
				var p struct {
					ID string `json:"id"`
				}
				err = json.Unmarshal(req.Params, &p)
				if err == nil {
					err = client.Acknowledge(ctx, p.ID)
				}
			default:
				err = auth.ErrDenied
			}
		}
		if err != nil {
			reply.Result = nil
			if centralRequest && errors.Is(err, auth.ErrDenied) {
				reply.Error = "denied"
			} else {
				reply.Error, reply.ProviderStatus = runnerFailure(err)
			}
		} else if reply.Result == nil {
			reply.Result = map[string]bool{"ok": true}
		}
		_ = encoder.Encode(reply)
		err = nil
	}
	if scanner.Err() != nil {
		fmt.Fprintln(os.Stderr, "connector input unavailable")
		os.Exit(1)
	}
}

func timeNow() time.Time { return time.Now().UTC() }
