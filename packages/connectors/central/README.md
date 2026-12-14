# Shared catalog and central execution

This opt-in source package supplies a signed catalog, an installation-authenticated client, and a service-side execution boundary. Provider tokens remain inside the service's encrypted vault; the client receives connection handles and authorized results. The legacy host-token API and local runner remain separate and unchanged. Source availability is not evidence of deployment, provider enrollment or completed qualification.

## Optional service setup

The `connector-auth` command mounts the central profile only when started with `-central-config /absolute/path/central.json`. Without that flag the existing broker routes remain the only profile; no central catalog or execution endpoint is enabled. Existing `-state`, `-providers`, `-event-key`, `-listen` and `-origin` flags keep their broker meanings. The shared TLS origin serves broker installation registration/consent and the separate central routes below.

The strict `ServiceConfig` JSON contains file references, not key values:

```json
{
  "revision": 1,
  "signing_key_id": "registry-key-1",
  "signing_key_file": "/private/connector-service/registry-signing.hex",
  "vault_path": "/private/connector-service/central-vault.json",
  "vault_key_id": "vault-key-1",
  "vault_key_files": {
    "vault-key-1": "/private/connector-service/vault-key.hex"
  },
  "qualified_catalog_ids": []
}
```

`signing_key_file` contains the hex-encoded 64-byte Ed25519 private key, including its consistent public-key suffix. Each vault-key file contains a hex-encoded 32-byte encryption key. Key references and the vault path are absolute; key files must be private regular files. Configure the corresponding registry **public** key explicitly in each client's `TrustKeys`. Never publish the private key, vault keys, vault data or secret-bearing provider configuration.

`qualified_catalog_ids` uses exact catalog IDs, not provider aliases. Empty means every visible catalog entry is unavailable for central execution. Unknown or duplicate IDs reject startup. Explicit qualification does not bypass absent OAuth configuration, unsupported credential setup or Shopify's separate gate. This list represents an operator-reviewed qualification decision; it does not establish that provider approval or user consent has happened. The supplied example activates no provider.

The vault requires a private local directory supporting exclusive OS file locks, atomic rename and directory fsync. The service-side vault currently supports Linux/macOS; Windows and other targets fail closed because a qualified vault lock is not implemented. Windows clients can consume a qualified remote service, but a cross-compiled binary does not establish Windows vault-server support. Retain prior vault keys needed to decrypt existing state and follow the vault's single-writer/backup procedures. No shared multi-node vault mount, stale-lock deletion or automatic legacy-token import is supported.

## Catalog and execution contract

The protocol identifier is `openagent-connectors-central/v1`. `GET /v1/registry/catalog` returns `SignedCatalog{key_id,payload,signature}`. The signature is Ed25519 over the exact `payload` bytes and uses unpadded URL-safe base64. The payload contains `protocol`, `revision`, `issued_at`, `expires_at` and `connectors`.

Each descriptor contains an `item`, `contract_sha256`, finite `operations`, and `setup`. Setup declares `{mode: item.auth, credential_custody: "service", execution: "service", interaction: "none" | "hosted"}`. For hosted setup, open the connection's `authorization_url` in a browser and poll `Client.Connection` from the authenticated host. Status polling finalizes ready OAuth transactions and hosted API-token submissions. The versioned JSON Schema is available at `GET /v1/registry/schema` and as `central-v1.schema.json` in release assets. The contract hash binds connector/provider identity, capability, authentication kind, operation contracts and setup. The catalog signature also binds display and availability. Unqualified entries can be visible while unavailable.

### Hosted API-token setup

Include the exact catalog ID in `qualified_catalog_ids` after testing the reviewed read-only adapter with a token issued for authorized provider resources. The broker sends the token only to the executing adapter. The setup form shows the host, destination workspace and subject, and the admitted read operations. Its ten-minute link carries a one-time ticket in the browser fragment. The form requires JavaScript and an exact same-origin POST. The app completes the binding by polling the connection with its signed installation request after checking the product's current permissions. A connected handle records custody of the submitted token. Verify provider access with a bounded read for acceptance. To rotate the token, provision a new binding and disconnect the old one. The broker removes its usable token when a handle is disconnected.

When embedding the service router, mount `/v1/credential-setup/` on the broker's HTTPS origin. Use a trusted origin for the form and exclude request bodies and signed setup responses from logs. Requests without a valid ticket do not read the vault. The vault stores pending and accepted tokens in encrypted extensions. Older vault readers preserve those extensions for rollback.

The default signed snapshot retains token entries with setup unavailable for older SDKs. Updated clients request the `api-token-v1` setup profile in the `OpenAgent-Connector-Setup` header. Serve `Vary: OpenAgent-Connector-Setup` with the signed response. If qualified token entries change availability, the extended snapshot uses the configured base revision plus one. Increase the next configured revision above both previously published revisions. Use the same revision when the two projections are identical. General login credentials, native adapters, Custom MCP and central Shopify retain their separate enrollment paths.

### Todoist REST private qualification

Configure the confidential dynamic client as provider `todoist` with
`/v1/oauth/todoist/callback` on the broker HTTPS origin. Use PKCE S256,
`client_secret_basic` for the exchange and access-token revocation, and
the single scope `data:read`. The adapter pins the REST issuer endpoints.
[Official REST OAuth and API](https://developer.todoist.com/api/v1/).

Add a private `QualificationAdmission` for `todoist` with one
`resource_id`. Submit the same project ID in the host's
`CreateRequest.config.project_id` and admit only
`files.todoist.projects.get`. Its argument object is empty. The adapter
sends one GET for that project and returns its name after checking the
response ID. The existing manual-token contract remains in both public
feeds. The OAuth descriptor appears only in the signed qualification
catalog. A broker can retain its independently qualified manual-token
enrollment for the same catalog ID.

The pilot keeps only the finite `data:read` access token and requires a
new consent after expiration. `DisconnectProvider` disables the local
handle first and asks Todoist to revoke that exact access token. Its
confirmation concerns that token. The user's provider settings control
any broader app authorization. A real consent, bounded read and
revocation are required before admitting the profile to wider use.
[Todoist revocation](https://developer.todoist.com/api/v1/#tag/Access-Tokens).

### DigitalOcean REST private qualification

Configure a public DigitalOcean OAuth client for `/v1/oauth/digitalocean/callback`
on the broker's HTTPS origin. Use the `digitalocean` provider ID, PKCE S256,
`none` for token authentication, and `access_token_bearer` for revocation.
Set the sole OAuth scope to `project:read`. The authorization, token, and
revocation endpoints use `https://cloud.digitalocean.com/v1/oauth/`.

The signed private qualification binds a canonical lowercase project UUID as
`resource_id`. The host passes the same UUID in `config.project_id`. Its only
operation is `files.digitalocean.projects.get` with an empty argument object.
The adapter reads `GET https://api.digitalocean.com/v2/projects/{project_id}`
and returns the matching project ID and name. The default and hosted-token
public feeds preserve the existing DigitalOcean manual-token descriptor.

The exchange requires an explicit `project:read` bearer expiring within one
hour. Any returned refresh credential is discarded. Consent must be renewed
after expiry. `DisconnectProvider` disconnects locally first, then sends the
held access token in both the `Authorization: Bearer` header and the `token`
form field to the revocation endpoint. The result confirms revocation of that
access token. DigitalOcean's documentation leaves revocation of the refresh
credential unverified. A provider-backed grant, single read, and effective
access-token revocation are required for live qualification.

[DigitalOcean OAuth](https://docs.digitalocean.com/reference/api/oauth/) ·
[Project read](https://docs.digitalocean.com/reference/api/reference/projects/#get-retrieve-an-existing-project)

### Google Drive MCP enrollment

Register `google_drive_mcp` with its own OAuth application identity and
`/v1/oauth/google_drive_mcp/callback` on the serving HTTPS origin. It
uses Google's fixed authorization and token URLs, PKCE and the one
scope `https://www.googleapis.com/auth/drive.metadata.readonly`. Qualify the
`google-drive-mcp` catalog entry through a [private trial](#private-google-read-only-qualifications)
before considering public enablement. Connections obtain fresh consent and bind to
that entry's contract hash. The legacy `google-drive` entry and its
connections retain their separate contract and grant. [Google's Workspace MCP configuration](https://developers.google.com/workspace/guides/configure-mcp-servers).

### Google Sheets and Tasks MCP enrollment

Use a Google OAuth web client marked for AI-agent use. Configure each
connector with an explicit provider ID, corresponding callback on the
broker's HTTPS origin, and exactly one scope.

| Catalog ID | Provider ID | Callback path | Scope |
| --- | --- | --- | --- |
| `google-sheets-mcp` | `google_sheets_mcp` | `/v1/oauth/google_sheets_mcp/callback` | `https://www.googleapis.com/auth/spreadsheets.readonly` |
| `google-tasks-mcp` | `google_tasks_mcp` | `/v1/oauth/google_tasks_mcp/callback` | `https://www.googleapis.com/auth/tasks.readonly` |

Both profiles use Google's published OAuth endpoints, PKCE and fresh
consent with a provider-specific grant. Use a [private trial](#private-google-read-only-qualifications)
to verify consent, a bounded read and disconnection before considering public
enrollment. [Google Workspace MCP configuration](https://developers.google.com/workspace/guides/configure-mcp-servers).

### Google Calendar MCP enrollment

Configure `google_calendar_mcp` with its own OAuth application identity and
`/v1/oauth/google_calendar_mcp/callback` on the serving HTTPS origin. Enable
the Google OAuth client's AI-agent setting and configure exactly
`https://www.googleapis.com/auth/calendar.calendarlist.readonly` and
`https://www.googleapis.com/auth/calendar.events.readonly`. Both read
operations require the complete profile. Existing Calendar REST connections
retain their own provider ID, contract and OAuth grant. Use a
[private trial](#private-google-read-only-qualifications) to verify consent,
both self-mode reads and revocation before considering public enrollment.
[Google's Calendar MCP setup](https://developers.google.com/workspace/calendar/api/guides/configure-mcp-server).

`NewRegistry(revision, keyID, privateKey, descriptors)` creates an immutable registry. `Snapshot(now)` signs a five-minute snapshot; `Lookup(id)` returns an independent descriptor copy. Replace the registry with a higher revision to publish changed descriptors. New signature timestamps may renew the same revision; descriptor content may not drift at that revision. Public operations cannot be raw, internal-only, or inconsistent with the declared provider/capability/tool set.

Execution routes use the existing installation signature headers, covering the method, path/query, body digest, timestamp and nonce:

| Method and path | Request |
| --- | --- |
| `POST /v1/execution/connections` | `CreateRequest`: catalog ID, exact contract hash, authenticated recipient, explicitly selected operation names, optional non-secret configuration object |
| `POST /v1/execution/connections/{id}/status` | `{"recipient":{"workspace_id":"…","subject_id":"…"}}` |
| `POST /v1/execution/connections/{id}/complete` | Same recipient wrapper; completes an authorized OAuth transaction into service custody |
| `POST /v1/execution/connections/{id}/refresh` | Same recipient wrapper; refreshes service-held credentials where supported |
| `POST /v1/execution/connections/{id}/disconnect` | Same recipient wrapper; disables this central handle and removes its usable token material; does not claim provider-global grant revocation |
| `POST /v1/execution/connections/{id}/disconnect-provider` | Same recipient wrapper; explicitly requests provider revocation during local disconnection and returns `DisconnectResult` |
| `POST /v1/execution/connections/{id}/invoke` | `InvokeRequest`: recipient, contract hash, grant revision, invocation ID, operation, argument object, trusted host approval ID when required |
| `POST /v1/execution/connections/{id}/invocations/{invocation_id}` | Same recipient wrapper; reads durable invocation status |
| `POST /v1/execution/connections/{id}/invocations/{invocation_id}/decision` | `DecideElicitationRequest`: recipient, pinned contract and grant, form ID and the recipient's explicit decision |

The host constructs the recipient from its authenticated principal and enforces its own tenant/project/session/audience ACLs before every management or invocation action. It must not take recipient, contract, grant revision or approval fields from model arguments. Installation signatures identify the host installation; they are not proof of arbitrary cross-host user authority. Connection handles cannot be used by another installation or recipient.

`Connection` carries protocol, opaque ID, catalog ID, contract hash, recipient, admitted operations, grant revision, status and an optional authorization URL. It never carries provider access/refresh tokens. Status is `pending`, `connected`, `disconnected`, `failed` or `revoked`.

### Explicit OAuth revocation

Use `DisconnectProvider` in Go or `disconnect_provider` in Python when the
user requests provider revocation. The provider may also invalidate related
tokens. A successful API response contains the disconnected handle and a
separate `provider_revocation` status.

- `confirmed` means the pinned endpoint acknowledged each submitted token.
- `failed` means a provider acknowledgement or a durable outcome could not be
  obtained. The handle is locally disconnected even when the outcome is unknown.
- `unsupported` means the broker lacks an admitted provider revoke contract.
- `unavailable` means the broker has no remaining OAuth credentials for the
  request. A prior local-only disconnect discards them.

The broker disables the handle and clears token custody before provider IO.
An in-memory copy is available for one bounded attempt. The broker fences the
bound token family and submits the refresh token first when present, followed
by the access token. Retries read the recorded outcome without repeating the
provider call. A crash or interrupted response can leave `failed`. Verify
propagation across provider data planes with an approved provider qualification.

The Rovo profile from Atlassian's protected-resource metadata pins
`https://auth.atlassian.com/oauth/revoke`. The issuer currently advertises
that URL and omits `revocation_endpoint_auth_methods_supported`. OAuth server
metadata defines `client_secret_basic` when that field is omitted. The token
endpoint's `none` method applies to the token exchange. Leave
`revocation_endpoint_auth_method` unset until the provider confirms the public
revocation method for the registered client. After that independent admission,
`none` enables the fixed RFC 7009 public-client wire for this profile. The
broker sends no client secret or bearer header and follows no redirects.
[Atlassian authorization server metadata](https://auth.atlassian.com/VCeDsk8ZHncYF1g234fKtc4lNipbBhu3/.well-known/oauth-authorization-server) ·
[OAuth metadata](https://www.rfc-editor.org/rfc/rfc8414.html#section-2) ·
[OAuth token revocation](https://www.rfc-editor.org/rfc/rfc7009.html#section-2)

Notion MCP advertises `https://mcp.notion.com/token` for revocation and also
omits the revocation authentication methods. A Notion MCP release needs a
reviewed profile and explicit public-method admission to use this path.
Notion's REST endpoint serves a separate confidential OAuth registration.
[Notion MCP authorization server metadata](https://mcp.notion.com/.well-known/oauth-authorization-server) ·
[Notion REST revoke reference](https://developers.notion.com/reference/revoke-token)

An invocation reports `running`, `succeeded`, `failed` or `outcome_unknown`. A first successful response can contain `result` with `result_available: true`. Replays and status reads contain only outcome metadata, with `result_available: false`; the service does not persist provider content to make results replayable. The host must handle missing result content explicitly. The same invocation ID cannot admit a changed request, and mutations are never blindly retried after a lost response. Repeated submission is not a way to retrieve content again.


### Reconcile connection creation after a lost response

A host can opt into one durable enrollment attempt by persisting a random
`CreateRequest.AttemptID` before the first authenticated Create. Generate it
with Go `central.NewCreateAttemptID()` or Python `new_create_attempt_id()`.
The wire field `attempt_id` is 32 random bytes encoded as unpadded base64url.
The signature binds it to the installation and the exact recipient. The
stored fingerprint fixes the catalog ID, descriptor contract, qualification,
operations and configuration. Operation order and JSON object key order may
vary. A conflicting request for the same attempt is rejected.

Create and the attempt entry commit together. A retry with the same request
returns the existing handle and current grant state while admission is valid.
A disconnected attempt cannot open a new grant. The replay omits hosted
authorization URLs. The host can use the ordinary signed connection status
call for a still-authorized, pending setup.

If the host is abandoning an uncertain attempt, use Go
`Client.CancelCreate(ctx, CreateAttempt{...})`, Python
`client.cancel_create(...)`, or runner IPC `central.cancel_create`.
The signed `POST /v1/execution/connections/cancel-create` takes
`attempt_id`, `recipient`, `catalog_id` and `contract_sha256`. It needs no
setup values or active catalog qualification. A success is
`{"canceled":true}` with an optional `connection_id`. An existing exact
handle is disconnected and its local credentials are purged. When there is no
handle, a durable cancellation marker blocks any late Create. Cleanup never
returns a setup URL or performs provider-side revocation. A failed request
does not establish that the attempt is closed.

The encrypted vault retains attempts and cancellation markers for its
lifetime so a late retry stays closed. Restoring an earlier vault snapshot
also restores its earlier attempt state.
New entries are capped at 1,000 per signing installation and 10,000 per
vault. A new entry that exceeds either limit receives
`409 connection_attempt_capacity`. Previously recorded attempts can still
be reconciled. Keep the signing identity admitted while draining outstanding
attempts, and retain the vault across recovery. Clients omitting `attempt_id`
keep the original Create behavior. Older brokers reject the new field or
endpoint. Treat those responses as unsupported and never retry without the
persisted attempt ID after uncertain delivery.


#### Timed attempts for shared signing installations

An enrollment host that retains its attempt tuple throughout the connection
lifecycle can opt into `NewTimedCreateAttemptID()` in Go or
`new_timed_create_attempt_id()` in Python. The same `attempt_id` field then
carries `t1.` followed by unpadded base64url for eight big-endian Unix
seconds and 32 random bytes. The installation signs the entire request.
The timed ID accepts new Create requests for one hour, with at most two
minutes of future clock skew. Retrying after the deadline returns
`409 connection_attempt_expired`. A clock high-water mark is committed in
the same encrypted vault as reclaimed records and definitive cancellations.

The broker derives the opaque handle from the signing installation, exact
recipient and complete attempt ID. It can therefore find an existing handle
after the attempt marker ages out. The lifetime of the active connection
and the ability to call `CancelCreate` do not depend on the Create window.
Use `CancelCreate` with the persisted attempt tuple for all cleanup of timed
connections, including ones whose handle was already saved. Include the
original signing identity and origin. A successful response with no handle
means the binding is absent and Create is fenced. A fully compacted handle
can return `connection_not_found` from the ordinary `Disconnect` method.

Timed attempts have a separate rolling budget of 1,000 per signing
installation and 10,000 per vault. Maintenance and new timed attempts reclaim
expired entries. Only expired, fully disconnected timed bindings without an
explicit provider-revocation receipt are reclaimed. Active grants, legacy
bindings, provider-revocation receipts and invocation history retain their
existing lifecycle. Retention still depends on preserving the vault and
its clock high-water mark. The existing total connection-record and vault-size
bounds also apply.

## Minimal Go client integration

Use the public `central` package from the adopted module version. The operator supplies a fixed HTTPS origin and an explicitly trusted registry public key. Persist the normal installation identity privately and register it with the existing broker before creating central connections. No provider secret belongs in client configuration.

For the official shared service, `central.OfficialClient(identity)` supplies
`https://auth.openagent.uno` and the compiled Ed25519 trust pin
`central-registry-20261021-1` (`35N3Qb16evtD9iJGSZ-OqkCpUv092HEySnz9e4Z1pR0`).
Call `client.Register(ctx)` before creating connections. Each constructed client
owns independent trust-key bytes. Custom deployments can still configure
`Client` explicitly; SDK adoption does not grant access or qualify providers.

```go
identity, err := auth.LoadIdentity(identityPath, productName, installationName)
if err != nil { return err }
broker := &auth.Client{Origin: serviceOrigin, Identity: identity}
if err := broker.Register(ctx); err != nil { return err }

client := &central.Client{
    Origin: serviceOrigin,
    Identity: identity,
    TrustKeys: map[string]ed25519.PublicKey{trustedKeyID: trustedPublicKey},
}
catalog, err := client.Catalog(ctx)
if err != nil { return err }
// Select an available descriptor and explicit operations through the host's
// authorized installation flow. Catalog presence itself grants nothing.
connection, err := client.Create(ctx, central.CreateRequest{
    CatalogID: selected.Item.ID,
    ContractSHA256: selected.ContractSHA256,
    Recipient: central.Recipient{WorkspaceID: authenticatedWorkspace, SubjectID: authenticatedSubject},
    Operations: explicitlyApprovedOperations,
})
if err != nil { return err }
// Present connection.AuthorizationURL through the trusted UI when pending.
// After provider consent, use Complete(ctx, connection.ID, connection.Recipient).
```

`Connection`, `Complete`, `Refresh` and `Disconnect` take `(ctx, id, recipient)`. `Invoke` takes `(ctx, id, InvokeRequest)`; `Invocation` takes `(ctx, id, invocationID, recipient)`. Renew the catalog before admitting new contracts. Pin the admitted operation set/hash on the host. Refreshing a feed never expands an existing local grant. Existing service connections are checked against current availability and their pinned contract before execution.

### Interactive invocation

An execution host can opt a typed read into `elicitation: "form-v1"` when it
can collect a decision from the application-authenticated recipient. The
request uses the ordinary `invoke` route and the existing installation
signature. The service must explicitly implement `ElicitationExecutor`.
An ordinary executor rejects the opt-in before provider I/O. Existing
requests omit the field and use the ordinary executor.

When the executor suspends, Central returns `status: "pending"` and an
`elicitation` object with a form ID, expiry, message, question and one-time
options. Present the message, question and labels as plain untrusted text and
record an explicit selection, decline or cancellation in the authenticated
host session. The host must keep decision routes outside model tools. Poll the
same invocation with `InteractiveInvocation` (the status route with
`elicitation: "form-v1"`) to recover a still-active form. Ordinary
`Invocation` continues returning status metadata.

Call `DecideElicitation` with the original connection and invocation IDs,
authenticated recipient, grant revision, contract hash, and form ID.
`decision.action` is `accept`, `decline`, or `cancel`. An `accept`
requires the exact `option_id` selected by the recipient. An option with
`allows: false`, a decline, or a cancellation produces no provider result.
A missing choice, stale form or grant, mismatched recipient, unlisted option
or replay is denied. The local runner exposes `central.interactive_invocation`
and `central.decide_elicitation`, and the Python client exposes
`interactive_invocation` and `decide_elicitation`.

Central keeps the frozen arguments and opaque provider continuation in the
encrypted vault for at most ten minutes of eligibility. At most 128 forms can
remain active at once, with 16 KiB of arguments and 32 KiB of opaque state per
form. It rechecks the installation, recipient, connection, grant, scopes,
operation and contract, and atomically consumes the form before provider I/O.
Use status to recover an uncertain response. A restart after consumption
reports `outcome_unknown` for an in-flight decision and never retries it.
Only invocation metadata remains after consumption. At expiry both status
methods report `failed` and decision requests are denied. Continuation records
are pruned on startup, disconnection, the next suspension or periodic vault
maintenance. The service host should run `Server.RunMaintenance` alongside the
HTTP listener with its shutdown context and a one-minute interval. A vault
failure stops maintenance and should be handled by the service supervisor.
`openagent-connector-auth` runs this loop whenever Central is configured.

This contract supports one form round with a server-owned executor. A
fixture verifies the signed HTTP and runner paths, restart before and after
consumption, expiry, disconnection and concurrent replay. The standard
runtime also supports the typed Sheets, Tasks and Calendar MCP reads over a
server-owned HTTP client. Unsupported providers reject the opt-in before a
credential refresh. Loopback OAuth and provider HTTP fixtures verify
self-mode compatibility, consent suspension, continuation after reopening
the vault and replacing the runtime, a single approved or denied retry, and
stable public discovery. Product UIs must bind the form decision to the
authenticated recipient before opting into this flow.

The client enforces HTTPS, with explicit HTTP allowance only for `localhost`/`127.0.0.1` fixtures. It disables redirects even on a supplied HTTP client, bounds responses to 4 MiB, uses bounded requests, rejects ambiguous/unknown typed response fields, verifies catalog signatures/freshness and rejects revision rollback or same-revision content drift. Its revision high-water mark is in memory per client, not a durable offline cache. Trust keys and origin are explicit configuration; no network key discovery or automatic key rollover is implemented. Configure the client before concurrent use and do not copy it afterward.

New service adapters can be discovered without adding provider-specific client code, provided they fit the supported protocol, schemas, custody and host policy. A deployment or consumer adopting this package still needs its normal compatibility/security/provider qualification. This package does not install adapters from arbitrary feed URLs, migrate legacy credentials, supply cross-host delegations, activate provider apps or prove privacy-sink coverage.

## Python hosts

The Python SDK uses the version-matched native `openagent-connector-runner` for
HTTPS, signature and schema validation, and installation signing. The host
provisions a stable private identity file and a public trust file at absolute
paths. The trust file is a JSON object that maps each operator-provisioned key ID
to the unpadded URL-safe base64 encoding of its 32-byte Ed25519 public key. Use
`--central-origin` and `--central-trust-keys` for the equivalent trusted runner
IPC. Both flags are required together. The `central.*` requests are independent
of the runner's existing `auth.*` and local `invoke` methods.

```python
from openagent_connectors import CentralConnectorClient, CentralRecipient

client = CentralConnectorClient(
    "/usr/local/bin/openagent-connector-runner",
    origin="https://registry.example.com",
    identity_file="/var/lib/host/connector-installation.json",
    trust_keys_file="/etc/host/connector-trust.json",
    product="example-host",
    name="Example installation",
)
catalog = await client.catalog()
recipient = CentralRecipient(workspace_id=verified_workspace, subject_id=verified_owner)
await client.register()
connection = await client.create(
    recipient,
    catalog_id=selected_descriptor["item"]["id"],
    contract_sha256=selected_descriptor["contract_sha256"],
    operations=approved_operations,
)
```

Keep the exact response under the authenticated owner. An OAuth connection may
return a pending `authorization_url` for that owner. Call `status` or `complete`
with the same recipient and connection ID. The browser callback displays a
separate cancellation page when the provider declines access. The host uses
the signed connection status to determine whether enrollment succeeded.
`reconcile_connection(previous,
current)` verifies that the owner, contract and scope cannot change or expand
when persisting a status, refresh or disconnect response. Uncertain invocation
outcomes can be queried with `invocation` and the original host-generated ID.
Use `await client.close()` at host shutdown. A short in-process catalog cache
expires before the signed snapshot expires. A failed refresh prevents use of the
older snapshot for new discovery. Its rollback high-water mark survives runner
restarts during the same Python client's lifetime.

For agent tools, register `CentralReadToolSource(client, resolve=...,
definition_factory=ToolDefinition)` as both source and executor on Core's public
capability catalog, with remote network egress. The async `resolve(context)`
returns a `CentralToolScope` containing the authenticated recipient and current
`CentralToolConnection` entries after verifying the run's audience and policy.
It can return `None` when no connector access is authorized. The source exposes
only the read operations from the active, still-admitted grant. Tool names bind
the selected connection revision and operation. The scope resolves again before
execution and before publishing results. The model schema omits the host-owned
`connection_id` and the client supplies the exact bound handle if an operation
requires it. Missing required argument names and extra fields in a closed
object are rejected before invocation. Central still validates the full
arguments. A failed read returns a tool result with `isError: true` and a
structured error. The top-level `error` and optional `status` remain for
existing SDK callers. Successful results retain the provider data shape.
Hosts which need writes call the
management SDK from a separately authorized workflow with a trusted approval ID.

To enable a Workspace form during a live tool call, configure both
`interactive_operations` and the host's async `request_decision(context,
prompt)` callback. The supported operations are Sheets values, Tasks lists and
tasks, and Calendar calendars and events. Each selected operation must already
be admitted by the current host scope and verified catalog. The normal tool
source continues to exclude private qualification grants. Calls for operations
outside the configured set continue using self-mode.

The callback receives an immutable `CentralToolDecisionPrompt` with display
text, ordered option labels and expiry. It authenticates the respondent in
the same active execution, renders display strings as plain text and returns
one explicit `CentralToolDecision` with `action` and `option_index`. Keep the
callback in the same task so the host can associate it with the authenticated
call. An allowing selection uses `accept` and its index. A non-allowing choice
uses `decline`. Closing the form can return `cancel`. Both `decline` and
`cancel` have no index. If the host disconnects or cannot authenticate the
answer, close the wait and fail it without returning a choice.

Direct tool calls return MCP `isError` results on failure so the host can
record the actual outcome. Existing callers of the private HTTP read-tool
facade continue to receive the v1 error object with `error` and optional
`status`. Successful results use the same payload in both paths.

An embedding host using Core's public decision contract can adapt the prompt
without coupling its tool source to Core:

```python
async def request_decision(context, prompt):
    return await request_capability_decision(CapabilityDecisionPrompt(
        prompt.message,
        prompt.question,
        tuple(CapabilityDecisionOption(option.label, option.allows) for option in prompt.options),
        prompt.expires_at,
    ))

source = CentralReadToolSource(
    client,
    resolve=resolve,
    definition_factory=ToolDefinition,
    request_decision=request_decision,
    interactive_operations={"files.google_sheets_mcp.values.get"},
)
```

The host configures Core's authenticated decision service and its
`tool.decide` permission on that tool. The source rechecks the authorized
connection, recipient, grant revision and fresh catalog after the wait, then
submits the decision once for the original invocation. Timeout, task
cancellation, a changed grant or an uncertain submission stops this execution.
The form, identifiers and decision remain outside the tool definition and
model output.

`openagent_connectors.accounts.CentralAccountManager` supplies a read-only
personal enrollment lifecycle over the host's `AccountStore` implementation.
Hosts using PostgreSQL can install `openagent-connectors[postgres]` and use
`openagent_connectors.sql_accounts.PostgresAccountStore`, with their existing
async SQLAlchemy engine and an owned table. The `aiohttp` extra provides
`openagent_connectors.aiohttp_accounts.mount_account_routes` for a private HTTP
endpoint. Its required authorization callback checks the incoming authenticated
request and supplies the verified local owner. The host retains responsibility
for user consent, application authentication, data handling and account cleanup.

For a connector that requires resource selection, the host can call
`await manager.begin(owner, catalog_id, config=selection)`. The host collects
the selection through its authenticated enrollment flow, verifies that the
owner may use the selected resource, and passes only the fields documented for
that connector. The broker still validates the configuration and fixes it in
the new binding. The selection stays separate from recipient, operations and
tool arguments. Pending and active bindings retain their original selection.
To change the selection, disconnect the existing binding and enroll again.
The optional HTTP facade continues to enroll with the default configuration.

### Optional resource selection for OAuth enrollment

An embedding service may set `Config.ResourceInputs` (or `resource_inputs`
in the service file) for a connector already available in the registry with a
configured OAuth app and explicitly scoped read operations. Each entry names
one non-secret string field with a localizable label, optional description and
maximum UTF-8 byte length. The reviewed provider adapter still enforces its own
resource identifier and result rules. Resource input does not enable a connector
or grant an operation.

An authenticated host obtains metadata with a signed
`POST /v1/execution/connections/resource-input` containing `catalog_id`,
`contract_sha256` and its verified `recipient`. The response uses the existing
Ed25519 envelope format with its own `openagent-connectors-resource-input/v1`
payload. The signature covers the connector contract, installation, recipient,
field and short validity window. The request only reads metadata. A connector
with no configured input returns `404 not_found`; a stale contract returns
`409 contract_mismatch`. Mount the endpoint through the existing
`/v1/execution/connections` path. The legacy catalog and its descriptor hashes
do not carry the new fields.

Hosts use Go `Client.ResourceInput`, runner IPC `central.resource_input`, or
Python `CentralAccountManager.resource_input(owner, catalog_id)`. The host
collects the resource identifier in its authenticated enrollment UI, checks
permission for the selection, and sends only the named field in
`CreateRequest.Config` or `begin(owner, catalog_id, config=selection)`. The
broker rejects a missing, extra, duplicate or invalid value before the OAuth
transaction. Existing bindings are not rewritten. Setup fields do not belong in
tool arguments, prompts or model-visible tool definitions.

The optional aiohttp facade mounts `GET /{catalog}/resource-input` only when
the host supplies `setup_config(request, owner, catalog_id)`. Its authorization
callback receives the `resource-input` operation when serving that GET. For
begin, the facade first invokes the existing authorization callback, then asks
the host callback to return the approved configuration. The host owns its
request schema and can verify membership, device or product policy before
accepting input. The facade itself leaves the body unread.

## OAuth activation audit

### Private Gmail qualification

An optional `gmail_qualification` object in `ServiceConfig` admits a temporary
trial for **one already registered installation and one exact host recipient**:

```json
{
  "id": "gmail-qa-1",
  "revision": 1,
  "catalog_id": "gmail",
  "installation_id": "<existing 64-character lowercase key fingerprint>",
  "recipient": {"workspace_id": "<trusted workspace>", "subject_id": "<trusted subject>"},
  "expires_at": "<absolute UTC deadline no more than 24 hours ahead>"
}
```

These placeholders are deliberately not an executable enrollment. Without a
Gmail rule in either configuration field its trial is closed. Unknown fields,
wildcards, other connectors in `gmail_qualification`, malformed
identities, zero revisions, missing expiry and deadlines more than 24 hours
ahead reject startup. A retained expired row remains disabled without blocking
the public service's restart. The configured Gmail provider must reuse its
existing app, callback and secret reference, enable PKCE, and declare exactly
`gmail.readonly` and `gmail.compose`. No new app, legacy token import, provider-wide
QA gate, account creation or provider consent is implied by this configuration.

The authenticated host calls `client.QualificationCatalog(ctx, recipient)`;
`POST /v1/registry/qualification` uses the ordinary installation signature,
nonce and timestamp with the same recipient wrapper as connection status.
Only the exact admitted host/principal receives the signed private catalog.
Its payload contains `qualification` with the complete rule, a lifetime no
longer than five minutes or the remaining rule deadline, and the existing seven
typed Gmail operations. Its cache/revision is separate from `Catalog`.
The public catalog is unchanged: private qualification does not mark Gmail
available for other consumers. Never merge private availability into a public
catalog or into another principal's discovery cache.

Pass the private catalog's `qualification.id` as `CreateRequest.QualificationID`
alongside its exact contract hash, recipient and selected operations. The normal
OAuth, status, refresh and invocation routes apply; `Connection.QualificationID`
identifies the temporary grant. Host ACLs and per-action approval remain
mandatory. A connection selecting only read tools requests `gmail.readonly`;
a connection selecting draft or send tools also requests `gmail.compose`.
Existing host-held `gmail.modify` credentials remain usable for their authorized
operations and refresh under their original app; no new consent requests that
broader scope. `gmail.send` alone permits only direct message sending, not draft
management.

Each grant stores a hash of the entire immutable admission in the encrypted
vault. Removing/changing the row or passing its deadline denies discovery,
creation, pending consent/completion, refresh, execution and outcome reads;
the same old grant cannot fall back to a later public Gmail descriptor.
Checks also fence token acceptance and result publication after provider IO.
An expired/removed trial can still disconnect its own handle through the normal
authenticated cleanup route. To revoke a pending transaction immediately on a
configuration change, restart the broker with the service: transactions are
in memory, and configuration is startup-only. Do not replace only an HTTP
handler while retaining an older broker's pending consent sessions.

Before a live trial, deploy accurate central-custody/privacy disclosures,
independently verify the intended installation and principal, record the exact
temporary operator rule, obtain the provider consent and any write approvals
required by the QA plan, and complete the provider/tool/lifecycle/isolation
checks. Disable the rule and disconnect test handles afterward. Source tests
are synthetic; they neither qualify live Gmail nor complete Google's review
or any required security assessment. Public activation remains a separate,
reviewed decision after those gates.

### Private Google read-only qualifications

Add a rule to the optional `qualifications` array using the fields in the
[Gmail example](#private-gmail-qualification). Use one rule per catalog ID, a
unique rule ID, one registered installation, one exact workspace and subject,
and a UTC deadline at most 24 hours ahead. The public descriptor must remain
unavailable while a read-only trial is active. Leave its ID out of
`qualified_catalog_ids`. Multiple provider trials can run concurrently,
including alongside a legacy `gmail_qualification` rule for `gmail`.

Each trial requires a catalog descriptor with hosted OAuth, service custody
and the exact set of typed read operations listed below. Scope names use the
prefix `https://www.googleapis.com/auth/`.

| Catalog ID | Provider ID | OAuth scopes | Typed read operations |
| --- | --- | --- | --- |
| `google-drive-mcp` | `google_drive_mcp` | `drive.metadata.readonly` | `files.google_drive_mcp.search`, `files.google_drive_mcp.files.get` |
| `gmail-mcp` | `gmail_mcp` | `gmail.readonly` | `outreach.gmail_mcp.threads.search`, `outreach.gmail_mcp.messages.get` |
| `google-calendar-mcp` | `google_calendar_mcp` | `calendar.calendarlist.readonly`, `calendar.events.readonly` | `files.google_calendar_mcp.calendars.list`, `files.google_calendar_mcp.events.list` |
| `google-sheets-mcp` | `google_sheets_mcp` | `spreadsheets.readonly` | `files.google_sheets_mcp.values.get` |
| `google-tasks-mcp` | `google_tasks_mcp` | `tasks.readonly` | `files.google_tasks_mcp.task_lists.list`, `files.google_tasks_mcp.tasks.list` |
| `google-analytics` | `google_analytics` | `analytics.readonly` | `ads.google_analytics.account_summaries.list`, `ads.google_analytics.reports.run`, `ads.google_analytics.realtime.run`, `ads.google_analytics.metadata.get` |

Configure PKCE and the exact scopes for each provider. The corresponding
callback on the serving HTTPS origin is `/v1/oauth/<provider_id>/callback`.
Gmail MCP, Drive MCP and Calendar MCP must use both a different `app_id`
and a different `client_id` from their corresponding legacy providers when
those providers are configured. The same Google AI-agent OAuth client may
serve distinct MCP profiles if its registration permits their callbacks. Each
profile still has its own provider ID, scope check and grant binding. Analytics
uses REST with Google's fixed authorization endpoint
`https://accounts.google.com/o/oauth2/v2/auth` and token endpoint
`https://oauth2.googleapis.com/token`. Its optional revocation endpoint is
`https://oauth2.googleapis.com/revoke`.

Call `client.QualificationCatalogFor(ctx, recipient, catalogID)`. The
installation-signed request adds `catalog_id` to the recipient wrapper.
The response signs one descriptor and the complete admission rule. Its
lifetime is at most five minutes and is capped by the rule deadline. The
Go client keeps revision and content checks separate from the public catalog
and from other installations, rule IDs and recipients. Use the signed
qualification ID, exact contract hash and selected read operations in
`Create`. Complete fresh OAuth and check a bounded read through the normal
Central Go client. Verify that a different installation or recipient cannot
discover or use the trial. The same rule checks apply to pending consent,
credential acceptance, refresh, execution and outcome reads.

After the trial, disconnect its handle and remove the rule. Disconnect
removes usable service-held token material for that handle. Verify revocation
at the provider separately when the QA plan requires it. A handle can still
be disconnected by its owner after the rule expires or is removed.

#### Private Google Drive MCP qualification

For Drive, call `client.QualificationCatalogFor(ctx, recipient, "google-drive-mcp")`
using the [private trial rules above](#private-google-read-only-qualifications).
Use a test account and a controlled file for the metadata read. Google
authorizes access according to the account's own permissions.

### Private Vercel MCP qualification

The `vercel-mcp` descriptor is available through a private qualification.
Configure provider `vercel_mcp` with public client authentication (`none`),
PKCE, scope `openid`, and resource `https://mcp.vercel.com/`. Use the HTTPS
client ID metadata document served by the broker origin and register the
same origin's `/v1/oauth/vercel_mcp/callback` in that document. The issuer and
the authorization, exchange and revocation endpoints come from the [Vercel
authorization server metadata](https://vercel.com/.well-known/oauth-authorization-server).
The broker checks the returned issuer before exchanging the code. The
profile requests an expiring bearer grant and has no refresh-token path.
[Client ID metadata document support](https://vercel.com/changelog/vercel-mcp-now-supports-client-id-metadata-documents).

Set the qualification's `resource_id` to the exact
`team_<id>/prj_<id>` reference for one synthetic test project. The signed
`CreateRequest.Config` must repeat it as `project_ref`. Invoke
`files.vercel_mcp.projects.get` with `{}`. The adapter calls the documented
`get_project` tool with that team and project only and returns the project ID
and name. The `openid` scope identifies the grant and can cover more provider
data than this operation uses. Use a dedicated test account and project.
[Vercel MCP tools](https://vercel.com/docs/agent-resources/vercel-mcp/tools).

The source fixtures cover enrollment, scope, issuer, resource selection,
result projection and the RFC 7009 request. To complete qualification,
check actual consent and token behavior, confirm the authenticated result
shape, revoke the grant with `DisconnectProvider`, and verify the revoked
token fails to initialize the hosted MCP session.

### Airtable MCP enrollment

`airtable-mcp` is disabled by default. The `airtable_mcp` profile uses a
dedicated public OAuth client with PKCE S256 and the exact
`schema.bases:read` scope. The OAuth resource is
`https://mcp.airtable.com`. The MCP transport uses
`https://mcp.airtable.com/mcp`. Register `/v1/oauth/airtable_mcp/callback` on the
broker's HTTPS origin. The callback requires a single transaction state and
checks any supplied issuer against `https://airtable.com/oauth2/v1`.
[Protected resource metadata](https://mcp.airtable.com/.well-known/oauth-protected-resource/mcp)
· [Airtable MCP client setup](https://airtable.com/developers/agents/mcp/other).

After qualifying the exact app and metadata projection, add `airtable-mcp`
to `qualified_catalog_ids` and configure the signed base selector. An embedding
service passes the equivalent entry in `Config.ResourceInputs`.

```json
{
  "resource_inputs": {
    "airtable-mcp": {"key": "base_id", "label": "Airtable base identifier", "max_length": 17}
  }
}
```

The broker refuses public enrollment without the exact metadata-only profile
and a valid selector. The authenticated host reads the signed selector through
[resource selection](#optional-resource-selection-for-oauth-enrollment).
Disabling public qualification blocks the use of public MCP bindings. The
legacy `airtable` connector keeps its separate catalog ID and credentials.

#### Private Airtable MCP qualification

Private enrollment uses a `qualifications` rule for `airtable-mcp` with one
registered installation, one exact recipient and an expiry within 24 hours.
Use `QualificationCatalogFor` and the signed descriptor to connect the
admitted recipient. A binding created through the trial keeps its signed rule
and expiry if public enrollment is enabled later.

Select the intended base in the OAuth grant. The host supplies its exact
`base_id` in the signed `CreateRequest.Config`, using an Airtable `app` ID.
In either enrollment path, invoke `files.airtable_mcp.tables.list` with `{}`.
The adapter sends one `list_tables_for_base` call with the trusted base ID as
`baseId`. Its
projection contains table IDs, table names, primary field IDs and field IDs,
names and types. The response schema contains no base ID. The broker enforces
the target through the bound outgoing call, while consent determines the
provider grant's overall base access. [Airtable MCP tools](https://airtable.com/developers/agents/mcp/tools)
· [Airtable resource consent](https://support.airtable.com/articles/6811769763-Third-party-integrations-via-OAuth-overview).

Verify a bounded read and provider cleanup on a controlled base before wider
enrollment. `DisconnectProvider` disconnects the Central handle and reports
`unsupported` for remote revocation. Users remove the provider grant through
Airtable's third-party integrations settings.
[Airtable MCP setup and revocation](https://support.airtable.com/articles/9897799762-using-the-airtable-mcp-server).

### Private Atlassian Rovo MCP qualification

Use a `qualifications` rule for `atlassian-mcp` with one registered
installation, one exact workspace and subject, and an expiry within 24 hours.
Configure the independent `atlassian_mcp` public OAuth app with PKCE S256 and
`token_endpoint_auth_method: "none"`. Use the exact
`/v1/oauth/atlassian_mcp/callback` path on the broker origin. The v2 resource
`https://mcp.atlassian.com/v2/mcp` identifies the DCR issuer in its protected
resource metadata. The authorization and token endpoints are on
`https://auth.atlassian.com`. The sole scope is
`read:jira:agent-interface`. Verify the organization allows the broker's
callback domain and select only the intended test site at consent. Keep
the corresponding legacy Atlassian registration and credentials separate.

Fetch the signed private descriptor with `QualificationCatalogFor` for the
admitted recipient. The trusted host sets the non-secret
`CreateRequest.Config` fields `cloud_id` (a Jira cloud UUID) and `issue_key`
(the controlled work item). Establish the link with the qualification ID,
the signed contract hash and `files.atlassian_mcp.issues.get`. Invoke with
an empty argument object. The adapter takes the target from the stored
binding, asks Rovo for `fields: ["summary"]`, verifies the returned Jira key,
and projects only the key and summary. This trial requires a known Jira
cloud ID supplied by the host.

Qualification verifies OAuth, one controlled read, expiry and cleanup.
The public descriptor remains unavailable. With the issuer's current
revocation metadata, `DisconnectProvider` cleans up the Central handle and
returns `unsupported`. Provider acceptance requires a controlled account.
[Atlassian MCP tool scope](https://support.atlassian.com/atlassian-ai-gateway/docs/supported-tools/)
· [Atlassian MCP domain policy](https://support.atlassian.com/security-and-access-policies/docs/available-atlassian-mcp-server-domains/)
· [v2 getJiraIssue result evidence](https://github.com/atlassian/atlassian-mcp-server/issues/275).

### Private PostHog REST qualification

Use a separate US Cloud OAuth application or a public dynamically registered
client with exactly `project:read`. Configure provider `posthog` with S256
PKCE, no secret file, and `none` for both token and revocation client
authentication. Register the broker's `/v1/oauth/posthog/callback`.
The fixed targets are `https://us.posthog.com/oauth/authorize/`,
`https://us.posthog.com/oauth/token/`, and
`https://us.posthog.com/oauth/revoke/`.

Add a `qualifications` rule for `posthog` with an expiry within 24 hours,
scoped to one approved installation and recipient. The rule's `resource_id` and the
connection's `config.project_ref` must match exactly as
`<lowercase organization UUID>/<positive decimal project ID>`. The
private catalog exposes only `files.posthog.projects.get` with empty
arguments. The runtime supplies both path segments from the verified
binding and keeps only the returned project ID and name after matching
the response to the selected organization and project.

Explicit disconnect revokes the refresh and access tokens before reporting
provider revocation confirmed. Keep the OAuth trial private until a
provider-backed owner authorization, read and revocation are qualified.
The public `posthog` descriptor and existing personal API token flows
keep their existing contract.

[PostHog OAuth](https://posthog.com/docs/api/oauth) ·
[PostHog projects API](https://posthog.com/docs/api/projects)

### Private Asana REST qualification

Create a separate OAuth app for the Asana Platform API. In the developer
console, leave Full permissions disabled and register only `tasks:read`.
Use a controlled workspace and register
`/v1/oauth/asana_api/callback` on the broker's HTTPS origin. Configure the
profile as `asana_api` with the new app and client IDs, a server-held
secret file, PKCE S256, and `client_secret_post` in both endpoint auth
settings. Leave `resource` unset.

The authorization URL is `https://app.asana.com/-/oauth_authorize`. Use
`https://app.asana.com/-/oauth_token` for exchange and refresh, and
`https://app.asana.com/-/oauth_revoke` for revocation. HTTPS egress uses
`app.asana.com` only. The broker verifies every new access token at Asana's
`/-/token_info` endpoint before storing it. The token must be active and
identify the registered client with the single exact `tasks:read` scope.
For explicit disconnect the broker sends the refresh token to Asana's
documented revocation endpoint.

Create a private `asana-api` qualification with the test task's exact
decimal GID in `resource_id`. Pass that GID in
`config: {"task_gid": "<gid>"}` and invoke `files.asana_api.tasks.get`
with `{}`. The fixed GET requests `opt_fields=gid,name`, verifies the
response GID, and returns those two fields. Complete a QA authorization
and verify exact scopes, the expected task, refresh, provider disconnect
and a fresh read denied after revocation before considering ordinary enrollment.

[Asana OAuth, introspection and revocation](https://developers.asana.com/docs/oauth)
· [OAuth scopes](https://developers.asana.com/docs/oauth-scopes)
· [Get a task](https://developers.asana.com/reference/gettask).

### Private Miro REST qualification

Create a distinct Developer app, configure the sole `boards:read` permission,
enable expiring access tokens, and register `/v1/oauth/miro_api/callback` on the
broker's HTTPS origin. Install it in the test team. Register the profile as
`miro_api` with the new app and client IDs, a server-held secret and both
endpoint authentication methods set to `client_secret_post`. The confidential
REST flow uses transaction state. Leave `resource` and `pkce` unset.

Use `https://miro.com/oauth/authorize` for hosted consent and
`https://api.miro.com/v1/oauth/token` for exchange and refresh. The latter
sends credentials in the POST form body and requires the initial response to
report exactly `boards:read`. A refreshed grant must rotate the refresh token.
The broker uses `https://api.miro.com/v2/oauth/revoke`. Miro documents that
this endpoint invalidates the access and refresh tokens. Server-side egress
needs only `api.miro.com`.

Create a private qualification for `miro-api` with the exact opaque board ID
in `resource_id`. Pass the same board in `config: {"board_id": "<id>"}` and
invoke `files.miro_api.boards.get` with `{}`. The typed GET checks the
provider's board ID and returns its ID and name. At consent, check the app's
read-only permissions and use a test team with only controlled data. Verify
a read, explicit provider disconnect, and a failed fresh read with the revoked
access token before considering ordinary enrollment.

[Miro REST OAuth](https://developers.miro.com/docs/getting-started-with-oauth)
· [Permission scopes](https://developers.miro.com/reference/scopes)
· [Get specific board](https://developers.miro.com/reference/get-specific-board-1)
· [Revoke token](https://developers.miro.com/reference/revoke-token-v2).

### Private Notion REST qualification

Register a distinct OAuth integration in the Notion Developer portal. The
provider fixes the installation scope at creation. A public integration
uses Any workspace. Marketplace listing has a separate workflow.
Enable Read content, select No user information, and leave comment, agent,
and write capabilities off. Register `/v1/oauth/notion_api/callback` on the
broker's HTTPS origin. Use Notion's confidential authorization-code
exchange with transaction state and `client_secret_basic`. The REST
provider contract uses no PKCE or OAuth scope parameter. Notion enforces
the connection capabilities and gives the user a page picker at consent.

Configure provider ID `notion_api`, the new app and client IDs, and a
server-held secret file. Set `authorization_url` to
`https://api.notion.com/v1/oauth/authorize`, `token_url` to
`https://api.notion.com/v1/oauth/token`, and `revocation_url` to
`https://api.notion.com/v1/oauth/revoke`. Both endpoint authentication
methods use `client_secret_basic`. Leave `pkce`, `resource`, and `scopes`
unset. Keep egress to `api.notion.com` for exchange, reads and revocation.

Set `catalog_id: "notion-api"` and the canonical lowercase page UUID in
`resource_id` on a private admission. Pass that same identifier as
`config: {"page_id": "<uuid>"}` when creating the binding. Select only
the controlled test page at consent. Run `files.notion_api.pages.get`
with `{}`. The GET requests just the title property at API version
`2026-03-11`, checks the returned object's page UUID, and returns its ID and title.

The private trial retains just the access token. Disconnect the handle to
revoke that token using Notion REST. Remove the QA connection in Notion
to end its authorization, and verify that a fresh read with the revoked
access token fails. The REST revocation reference documents access-token
revocation. Qualify the provider's capabilities and revocation on the
controlled workspace before considering public enrollment.

[Capabilities](https://developers.notion.com/reference/capabilities)
· [OAuth authorization](https://developers.notion.com/guides/authorization/overview)
· [Retrieve a page](https://developers.notion.com/reference/retrieve-a-page)
· [Revoke an access token](https://developers.notion.com/reference/revoke-token)

### Private Notion MCP qualification

Add a `qualifications` row for `notion-mcp` with one registered installation,
one exact recipient and an expiry within 24 hours. Configure a client
separate from the Notion REST connection. The provider ID is `notion_mcp`,
the client uses PKCE S256 with `token_endpoint_auth_method: "none"`, and the
broker accepts the exact `/v1/oauth/notion_mcp/callback` on its HTTPS origin.
The callback checks the issuer `https://mcp.notion.com` and the transaction
state. Use `https://mcp.notion.com/mcp` as the exact OAuth resource and
request `default`, the scope announced for this hosted resource.
[Notion OAuth guide](https://developers.notion.com/guides/mcp/build-mcp-client)
· [OAuth metadata](https://mcp.notion.com/.well-known/oauth-authorization-server).

The `default` grant can read and write within the Notion user's existing
permissions. The consent disclosure states that scope. Use a dedicated
test workspace and review the provider consent before authorizing it.
The service limits its execution to a single typed read, and the
descriptor is available only to the recipient admitted to the private trial.
[Notion permissions](https://www.notion.com/help/notion-mcp).

Use `QualificationCatalogFor` to obtain the private descriptor. The trusted
host supplies `{"page_id":"<Notion page UUID>"}` in the signed
`CreateRequest.Config`. Invoke `files.notion_mcp.pages.get` with `{}`.
The adapter calls the hosted `notion-fetch` tool for the bound page ID and
checks the returned page identifier and type. It discards the page content
from the provider response and projects only the ID and title. Keep the
provider grant in the central vault. After the test, disconnect the broker
handle. `DisconnectProvider` returns `unsupported` while the public revoke
authentication method is unconfirmed. Verify scope, page response and
provider-side cleanup in the controlled workspace before claiming live
qualification.
[Notion fetch tools](https://developers.notion.com/guides/mcp/tools-search-reference#fetch-notion-content).

### Linear MCP enrollment

`linear-mcp` is disabled by default. The provider `linear_mcp` uses a
dedicated public OAuth client, PKCE S256, the resource
`https://mcp.linear.app/mcp/readonly`, and only the `read` scope. Register
the exact `/v1/oauth/linear_mcp/callback` on the broker's HTTPS origin.
The callback validates a single `iss=https://mcp.linear.app` and a single
transaction state. [Linear MCP](https://linear.app/docs/mcp) ·
[Issuer metadata](https://mcp.linear.app/.well-known/oauth-authorization-server).

After qualifying the exact app and read projection, add `linear-mcp` to
`qualified_catalog_ids` and configure the signed issue selector. For an
embedding service use the equivalent `Config.ResourceInputs` entry.

```json
{
  "resource_inputs": {
    "linear-mcp": {"key": "issue_id", "label": "Linear issue identifier", "max_length": 36}
  }
}
```

The service rejects public activation with missing or invalid selector
configuration. The host reads the signed selector for its authenticated
installation and recipient and submits the issue in the authenticated create
request, following [resource selection](#optional-resource-selection-for-oauth-enrollment).
The broker rejects configs that include any other field or an invalid issue
identifier. Disabling public qualification closes public grants at the broker.
The existing token-authenticated `linear` connector has its own catalog ID
and credentials.

#### Private Linear MCP qualification

For private enrollment, use a `qualifications` entry for `linear-mcp` with
one registered installation, one exact recipient and an expiry within 24
hours. The descriptor is available to this recipient through
`QualificationCatalogFor`. The trial reference and its expiry continue to
govern its connections if public enrollment is later enabled.

Both enrollment paths require the trusted host to send
`{"issue_id":"<issue identifier or UUID>"}` in `CreateRequest.Config`.
Invoke `files.linear_mcp.issues.get` with `{}`.
The adapter calls `get_issue` with that fixed `id` and `fields: ["title"]`.
The authenticated tool declaration says the ID is always included. Optional
relations, customer needs, and releases are left off.

The tool declaration did not include an output schema. The candidate
accepts only an object with the matching issue ID and a bounded string
title. Every other response shape fails closed. The tests use synthetic
OAuth and MCP replies and verify the signed binding, read projection,
recipient denial, expiry, and cleanup. Verify an actual read on a controlled
issue before qualifying the projection. Disconnect the broker handle and
verify revocation separately in the Linear account.
[Managing authorized applications](https://linear.app/docs/security-and-access).

### Private monday.com Platform API qualification

Register a separate monday.com Developer Center OAuth 2.1 app with the
sole scope `boards:read` and callback `/v1/oauth/monday_api/callback` on
the broker's HTTPS origin. Configure the provider as `monday_api` with
PKCE S256, a server-held secret file, and `client_secret_post`. Use
`https://auth.monday.com/oauth2/authorize` for authorization and
`https://auth.monday.com/oauth_ms/oauth/token` for token exchange and
refresh. Set the revocation URL to
`https://auth.monday.com/oauth_ms/oauth/revoke` and the revocation endpoint
authentication method to `client_secret_post`. Leave `resource` and
`mcp_app_mode` unset. Keep the client and app IDs separate from the MCP app.
The issuer callback checks state, status and issuer. Initial grants need to
report the exact read scope. Refresh must rotate the refresh token.

Use a private qualification with `catalog_id: "monday-api"` and
`resource_id` set to the exact decimal ID of the test board. After
`QualificationCatalogFor`, create the binding with that same identifier
in `config: {"board_id": "<decimal board ID>"}`. Invoke
`files.monday_api.boards.get` with `{}`. Its fixed GraphQL query uses API
version `2026-10` and returns only the matching board's ID and name.
Allow HTTPS transport to `auth.monday.com` and `api.monday.com`. Keep
ordinary enrollment disabled while qualifying real consent, read access,
and revocation on a controlled board. Account administrators can install
a distributed app in the selected monday.com accounts.

[OAuth 2.1](https://developer.monday.com/apps/docs/oauth-2-1)
· [Boards API](https://developer.monday.com/api-reference/reference/boards)
· [App distribution](https://developer.monday.com/apps/docs/install-and-share-your-apps)

### Private monday.com MCP qualification

Use a `qualifications` row (or the embedding service's equivalent) for
`catalog_id: "monday-mcp"` with the exact positive decimal board identifier in
`resource_id` as a string. The signed admission binds this identifier, one
registered installation, one recipient, revision and expiry. It leaves
the public descriptor and catalog availability unchanged. Existing private
profiles omit the new field. The following uses a synthetic identifier.

```json
{
  "id": "monday-board-qa",
  "revision": 1,
  "catalog_id": "monday-mcp",
  "installation_id": "<registered installation fingerprint>",
  "recipient": {"workspace_id": "fixture-workspace", "subject_id": "fixture-owner"},
  "expires_at": "<short UTC expiry>",
  "resource_id": "123"
}
```

The reviewed OAuth profile uses confidential dynamic registration with
`client_secret_post`, PKCE S256, the exact `monday_mcp` callback, resource
`https://mcp.monday.com/mcp` and only the explicit `boards:read` grant. The
OAuth issuer and MCP resource use distinct hosts. A missing or broader token
scope is rejected before any tool request. Ordinary public enrollment remains
closed for both app modes.

For a monday.com Developer Center app created with its own OAuth 2.1
credentials, explicitly set `mcp_app_mode: "static"` on the `monday_mcp`
provider and omit `resource`. Static authorization, exchange and refresh
do not send a resource indicator. Keep the same trusted authorization URL
`https://auth.monday.com/oauth2/authorize` and token URL
`https://auth.monday.com/oauth_ms/oauth/token`, secret-file custody,
`client_secret_post`, PKCE S256 and the solitary `boards:read` scope.
Validate the static callback's unique issuer `https://auth.monday.com`
alongside state and successful status. The authenticated MCP transport
continues to target only `https://mcp.monday.com/mcp`, and setup still
requires the same private Central admission. The static app leaves the
public descriptor payload unchanged. DCR leaves `mcp_app_mode` unset
and continues to require and send its exact resource. The two profiles do not
fall back to each other. [Custom MCP OAuth](https://developer.monday.com/api-reference/docs/control-mcp-access-with-oauth-app)
· [OAuth 2.1](https://developer.monday.com/apps/docs/oauth-2-1)

To opt into whole-authorization revocation for the static app, pin
`revocation_url: "https://auth.monday.com/oauth_ms/oauth/revoke"`. The OAuth
primitive `Engine.RevokeMondayStaticGrant` accepts an already authenticated
grant snapshot from its owner, requires its bound refresh token and sends
one JSON request with `token_type_hint: "refresh_token"` and the app's client
credentials. It accepts the documented success acknowledgement; this endpoint
also acknowledges tokens that are already revoked or unknown. A missing refresh
token or failed response does not cause a fallback request with the access
token. For the explicit Central disconnect, also configure
`revocation_endpoint_auth_method: "client_secret_post"` and call
`DisconnectProvider`. Central verifies the bound refresh token, closes
the local binding and fences the related grant before sending the single
provider request. Its confirmed status records the acknowledgement. This
configuration is unavailable for DCR. [monday.com revocation](https://developer.monday.com/apps/docs/oauth-2-1)

Use `QualificationCatalogFor` with the authenticated recipient, then
`Create` on the signed contract with the qualification ID and the single
`files.monday_mcp.boards.get` operation. Invocation takes the existing
`{"board_id":123}` numeric argument and rejects a different identifier or
additional arguments before reaching the provider. The adapter returns only
the exact board ID, name, groups and column definitions. The pilot cannot read
board items. Keep registrations, callbacks and credential custody separate
from other connector grants.

See the [21 October per-provider activation gates](../../../docs/central-oauth-activation-2026-10-21.md) before enabling an OAuth descriptor. Existing broker configuration and legacy lifecycle receipts do not qualify the new central custody and execution path.
