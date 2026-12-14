# OpenAgent official connectors

Source candidate 0.1.24 adds two typed, credential-free reads. USGS
Earthquakes reads the worldwide M4.5+ past-day feed and PEGELONLINE reads
the latest reported water level for one public WSV station. Both entries
remain unavailable in public discovery until an explicit service
qualification. The catalog contains 130 official entries plus Custom MCP.
Host adoption, live provider tests and public activation each require
their own verification.

Source candidate 0.1.23 introduces opt-in interactive Google Workspace reads
through Central, reports connector failures as tool errors, and distinguishes
cancelled browser authorization from receipt of an authorization code.
Interactive approvals require a host that explicitly presents and verifies
the user's decision. Existing clients keep the self-mode execution path.
The private provider qualification profiles retain their explicit admission
requirements. See the [Central contracts](central/README.md).

SDK 0.1.21 adds signed resource-input discovery for authenticated hosts,
explicit qualification for read-only Linear MCP issue enrollment, bounded
private profiles for Airtable, Atlassian Rovo and Notion, and refresh-token
revocation for static monday.com clients. Linear MCP stays unavailable by
default and keeps the existing Linear token connector intact. See the [Central
enrollment and qualification contracts](central/README.md).

SDK 0.1.22 adds opt-in Airtable MCP table and field metadata
for one selected base with the existing signed resource-input protocol.
See the [Airtable MCP enrollment contract](central/README.md#airtable-mcp-enrollment).

The Asana REST candidate verifies the effective `tasks:read` OAuth grant
and uses a private signed task selection. See the [Asana REST qualification](central/README.md#private-asana-rest-qualification).

The Miro REST candidate uses a dedicated `boards:read` app with a private
board admission. See the [Miro REST qualification](central/README.md#private-miro-rest-qualification).

The read-only Notion REST candidate uses a distinct OAuth client and one
private page admission. See the [Notion REST qualification
contract](central/README.md#private-notion-rest-qualification).

The monday.com Platform API candidate uses a dedicated OAuth 2.1 app and a
private board admission. See the [monday.com Platform API qualification
contract](central/README.md#private-mondaycom-platform-api-qualification).

Shared Go module `github.com/openagent-uno/openagent-tools/packages/connectors`.

The [published SDK/runner **0.1.12**](https://github.com/openagent-uno/openagent-tools/releases/tag/connectors-v0.1.12)
is a contract-qualified prerelease with **114 official entries plus Custom MCP**,
**315 read tools** and **82 actions**. The
[publication and qualification receipt](../../docs/connector-sdk-0.1.12-qualification.json)
binds source, manifest, 11 verified assets, six bundles and the Python wheel.
Actual native installed-runner, acquisition and broker-fixture checks passed on
Linux x64; the other five targets have cross-build evidence only.

The cohort introduced in SDK 0.1.8 adds 90 manual-credential API profiles (180 typed read-only tools)
and OneDrive/SharePoint (5+7 reads). Their finite endpoint/schema/projection
contracts are shared across hosts. Manual credentials do not establish verified
OAuth scope claims: vendor permissions remain setup documentation. Neither this
publication nor its mock-HTTP fixtures establish live-provider QA, full API/MCP
coverage, ChatGPT parity or a common OAuth registration. Forty-five of the 90 profiles
include provenance-bound shared SVG marks; missing marks remain absent.

Embedding hosts link this module into their local gateways. The standalone server
invokes the same adapters through `openagent-connector-runner` and the
`openagent-connectors` Python package. Core receives managed capability sources
through public catalog APIs; it does not import product accounts, OAuth or
storage code. Product adoption is separate; see the [current public product status](https://openagent.uno/guide/connector-status). The [coverage index](../../docs/chatgpt-app-coverage.md) preserves earlier actual provider-call evidence under its original version.

Google Calendar and Outlook's operation boundaries, account binding, scopes,
page/sync cursors and remaining registration gates are in the
[candidate contract](../../docs/connector-calendar-mail-0.1.7-candidate.md).
Product-local credential storage, authorization and API execution remain the
host's responsibility. API writes have no automatic retry.

Common-provider enrollment is enabled only for the specifically admitted
provider/app configurations. Provider registration alone is not activation.
The [16 October registration checkpoint](../../deploy/connector-auth/qualification-2026-10-16.md)
is historical; use the current public coverage/status pages for later evidence.
Legacy own-app connections retain their issuer and require new consent to move
registrations.

Version 0.1.2 adds a durable fence for the calling installation/provider/app grant during revocation and explicit installation/store admission for real-provider QA. This fence does not correlate other Google aliases, consents or servers by account; those bindings depend on Google's project-wide revocation and local handling of `401`/`invalid_grant`. No additional account-identity scopes are requested. The QA mode is unavailable to public enrollment and reports `/readyz` as 503. See [the operator procedure and exact revocation limits](../../deploy/connector-auth/qa-enrollment.md). Rollback must retain the new broker and its metadata; an older broker can lose revocation tombstones. Artifacts use the exact Go 1.26.9 toolchain, record it in their manifests and pin `golang.org/x/text` 0.41.0. The versioned library does not activate provider apps or bypass product privacy/release gates.

Version 0.1.3 is a Postiz protocol correction: its registered app determines the callback, authorization/token requests omit `redirect_uri`, and the confidential code exchange uses JSON. The [official Postiz OAuth contract](https://docs.postiz.com/oauth) returns non-expiring access tokens; refresh is not applicable, and account holders revoke access through Postiz Approved Apps. The historical test incorrectly modeled Postiz as an expiring PKCE/form provider. Dedicated fixtures now verify exact request fields/content type, callback omission, sanitized failures and no retry/redirect of code exchange. Catalog IDs, tools, scopes and product credentials are unchanged. That protocol qualification did not establish a user grant. The existing Postiz registration is now recorded as staged and disabled, with credential rotation required before activation; see the [metadata-only registration](../../deploy/connector-auth/registrations/postiz.json). Public common enrollment remains closed. Version 0.1.2 artifacts and existing host pins remain immutable until consumers explicitly adopt a qualified 0.1.3 release.

## PEGELONLINE water level candidate

The SDK lists `pegel-online` as unavailable by default. An isolated Central
service can admit it with `qualified_catalog_ids: ["pegel-online"]` after
verifying outbound access to WSV. The signed descriptor keeps the same
contract hash when availability changes. Enrollment uses auth mode `none`
and applies the normal installation, recipient and connection checks.
Hosts can also construct the adapter directly with `providers.NewPegelOnlineAdapter()`.

The single read `files.pegel_online.water_level.get` takes `station_id`, a
hyphenated public station UUID. One GET to WSV's fixed `W.json` path requests
`includeCurrentMeasurement=true` so the reported unit and measurement come
from the same response. The result contains `station_id`, `value`, `unit` and
the provider's `timestamp`. The adapter accepts the declared water-level unit
in `mm`, `cm` or `m` and preserves the reported value and time. The default
transport follows no redirects and reads a bounded response.

WSV publishes these unverified data under the Data Licence Germany Zero 2.0.
[Official REST contract](https://pegelonline.wsv.de/webservice/dokuRestapi?SERVICE=--),
[WSV data terms](https://pegelonline.wsv.de/webservice/ueberblick),
[licence text](https://www.govdata.de/dl-de/zero-2-0).

## National Weather Service station observation candidate

`nws` has auth mode `none` and starts unavailable. A Central service can
qualify it after checking HTTPS access to `api.weather.gov`. The operation
`files.nws.observations.get_latest` reads one public station by uppercase ID
with the fixed `/stations/{station_id}/observations/latest` path.

The result gives the station ID, source URL, reported time in UTC and available
conditions, temperature in Celsius, humidity percentage and wind speed in
kilometres per hour. The response must identify the requested station, and
quantities with missing values or unrecognized units are omitted. The
adapter identifies OpenAgent in its User-Agent and uses a bounded request
with redirects disabled. [NWS API documentation](https://www.weather.gov/documentation/services-web-api)
· [NWS data use notice](https://www.weather.gov/disclaimer).

## DWD municipal weather warnings candidate

`dwd-weather-warnings` uses auth mode `none` and is unavailable until a
Central service explicitly qualifies it. `files.dwd_weather_warnings.warnings.list`
takes a public numeric municipal `warncell_id`. It first verifies that exact
ID in the DWD municipality layer and then requests only its warning records
from the public WFS at `maps.dwd.de`. The operation makes at most two GETs
without retries or redirects. An unknown municipality returns a lookup error.
An empty warning set reports the verified municipality and source timestamp.

The typed result includes the source, timestamp and DWD attribution, plus
up to 20 warning headlines with event, urgency, severity and validity times.
The adapter rejects an incomplete response or an ID mismatch. Retain the
source and credit when displaying the selected fields. [DWD data reuse terms](https://www.dwd.de/SharedDocs/downloads/DE/allgemein/preisliste_2024.pdf?__blob=publicationFile&v=18#page=68)
· [DWD warnings WFS documentation](https://www.hitzewarnsystem.de/einbindung_homepage.jsp).

## Environment Canada city observation candidate

`environment-canada` uses auth mode `none` and is unavailable until a
Central service explicitly qualifies it. `files.environment_canada.observations.get_latest`
takes a public GeoMet City Page identifier, for example `on-128` for Toronto
Island. Each read requests one matching record and only the observation
fields needed from the experimental City Page Weather collection at
`api.weather.gc.ca`. Neither coordinates nor provider credentials are sent.

The result includes the city, reported observation time, station when
available, and the provider's condition, temperature, humidity and wind
speed when present. The adapter verifies both returned city identifiers
and omits measurements with missing or mismatched units. Preserve the
source credit and licence link when displaying the selected fields.
[MSC City Page Weather](https://api.weather.gc.ca/collections/citypageweather-realtime) ·
[ECCC Data Services End-use Licence](https://eccc-msc.github.io/open-data/licence/readme_en/).

The bounded operation makes one GET without retries, redirects or a cache
bypass header. Services should keep aggregate traffic below the published
threshold of 86,400 requests per day unless they coordinate with MSC.
[MSC Open Data usage policy](https://eccc-msc.github.io/open-data/usage-policy/readme_en/).

## SMHI point forecast candidate

`smhi` has auth mode `none` and is unavailable until a Central service
explicitly qualifies it. `files.smhi.forecast.get_point` accepts one finite
WGS84 latitude and longitude for a public point. It sends a single HTTPS
GET to `opendata-download-metfcst.smhi.se` with the SNOW1gv1 point path,
longitude first and coordinates rounded to at most six decimals. The
request fixes the forecast to one step and three fields. It has a 12 second
timeout and a 16 KiB response limit, with retries and redirects disabled.
A 404 is reported as a point lookup error. [SMHI SNOW1gv1 API examples](https://opendata.smhi.se/metfcst/snow1gv1/examples)

The typed result contains the forecast creation, reference and validity times
in UTC, with available air temperature in Celsius, wind speed in metres per
second and the SMHI weather symbol code. Missing measurements are omitted.
The result credits SMHI, links to CC BY 4.0 and indicates that the forecast
fields were selected and timestamps normalized. Retain that attribution
and transformation notice when displaying the data, and respect the
provider's cache directives. [SMHI open data terms](https://www.smhi.se/data/om-smhis-data/villkor-for-anvandning)
· [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)

## Swiss Public Transport connections candidate

`swiss-public-transport` is credential-free and starts unavailable until
explicitly qualified by a Central service. The read
`files.swiss_public_transport.connections.list` accepts two public Swiss
numeric station IDs and returns up to three train connections with planned
departure and arrival times, platforms when provided, products and transfers.
The adapter uses only the selected fields at `transport.opendata.ch`, checks
both station IDs in each returned row and reports the data retrieval time.

The operator derives these fields from the national timetable provided by
opentransportdata.swiss. Keep the timetable source credit and identify the
publisher of the selected fields in downstream displays. The adapter
coalesces identical reads and caches the public projection for at most 25
seconds, expiring it sooner when the first departure is due. Network reads
use one bounded HTTPS GET with redirects and retries disabled.
[Transport API source and usage](https://transport.opendata.ch/docs.html#source) ·
[National timetable use terms](https://opentransportdata.swiss/en/terms-of-use/).

## NOAA aurora forecast candidate

`aurora` starts unavailable and requires explicit Central qualification. Its
credential-free read `files.aurora.forecast.get_cell` accepts latitude and
longitude and selects the nearest whole-degree cell. It rounds half degrees
toward the positive axis and returns longitude using the feed’s 0–359 degree
grid. The output carries the unmodified model value, NOAA SWPC attribution and
its observation, forecast and retrieval times. Local sky conditions and the
model’s geographical limitations still affect potential visibility.

The adapter makes one anonymous HTTPS GET to `services.swpc.noaa.gov` for the
worldwide OVATION grid. It sends neither coordinates nor credentials. The
response must contain all 65,160 cells and valid observation and forecast
metadata. The read has a 12 second timeout and a 1.5 MiB response limit, with
redirects and retries disabled. One runtime shares the decoded grid across
lookup cells, combines concurrent fetches and honors the upstream freshness
window with a 60 second cap. Keep the source and forecast times with the
result when displaying forecast data.
[Official NOAA SWPC product](https://www.spaceweather.gov/products/aurora-30-minute-forecast) ·
[National Weather Service use policy](https://www.weather.gov/disclaimer#use).

### Verified source credit for host publication

`CentralReadToolSource.verified_result_attributions` is an optional trusted
executor hook for managed hosts to call after authorizing and persisting the
result. For the two exact Swiss timetable and NOAA aurora read contracts, it
returns one structural mapping with `label`, `url` and `detail`. The hook
requires the original result object, arguments, tool name and host context, and
can consume the proof once. Credit uses reviewed source labels and URLs, with
validated UTC model times for NOAA. The result JSON and legacy capabilities
carry the same data. The Python adapter can still run without a host that
supports this hook. Hosts with a terminal reauthorization hook can also call
`CentralReadToolSource.reauthorize_result_attributions` to resolve the
original account, recipient and grant generation again, with a fresh signed
catalog and the broker's current connection status.

For a trusted Central bridge that returns the read over MCP, the source SDK
offers the opt-in `central.MCPAttributionSigner` in Go and
`openagent_connectors.mcp_attribution.MCPAttributionVerifier` in Python (install
the `mcp-attribution` extra). Provision a dedicated Ed25519 key for the trusted
bridge and pin its public key, issuer and audience in the embedding runtime.
The runtime generates one local challenge per authorized call and passes only
its wire value in `_meta[openagent/result-attribution-challenge]`. The bridge
invokes Central using the current host grant and rechecks the same grant
before issuing a signed receipt in `_meta[openagent/result-attribution]`.
Return the usual result with exactly one text item containing
`json.Marshal(result.Result.Data)` and the identical structured content.

The runtime verifies the receipt against the pending challenge, tool name,
arguments and unchanged response. Only the reviewed contracts above supply
displayed credit. Strip both reserved metadata keys from all public results,
including results from unmanaged MCP. After checking the expected recipient and
binding, use `verifier.bind` to associate the receipt with the private local
result and `verifier.take` to consume the proof at the host's publication
boundary. Reauthorize the exact original binding before publishing credit and
again before finalizing the turn. The receipt authenticates a bridge response
for up to 60 seconds and confers no new permission. Keep the signed metadata
and binding coordinates out of model messages, public traces and replay.

## Google Workspace MCP read-only adapters

The separate `google-drive-mcp` entry exposes title search and metadata by
file ID. It calls `search_files` and `get_file_metadata` at the official
Drive self-mode endpoint over Streamable HTTP. The adapter requests
metadata without content snippets and returns file IDs, titles, MIME
types, modification times and the search cursor. Search treats the input
as literal title text. The transport drops redirects and fails the
invocation if the server requests interactive approval. [Google Drive MCP
toolsets](https://developers.google.com/workspace/drive/api/reference/mcp).

Use a separate OAuth application identity for provider `google_drive_mcp`
and enable the OAuth client's AI-agent setting in the Google project with
the Drive API and Drive MCP service enabled. The connector requests only
`https://www.googleapis.com/auth/drive.metadata.readonly` and uses OAuth code
exchange with PKCE and user consent. Existing `google-drive` connections
keep their original operation and grant contracts. [Google Drive setup](https://developers.google.com/workspace/drive/api/guides/configure-mcp-server).

Central enrollment requires provider configuration and explicit catalog
qualification. An own-app host can opt in through a separately registered
loopback callback. The source tests cover synthetic OAuth and MCP
fixtures. Live user consent and execution against the selected Google
project remain qualification steps.


`gmail-mcp` is the official Gmail MCP read-only connector. It uses its own
`gmail_mcp` OAuth registration and exact `gmail.readonly` scope. Its operations
search thread summaries and read plain-text messages by ID on
`https://gmailmcp.googleapis.com/mcp/v1self`. A result bound to another
message ID is rejected. HTML, MIME and attachments never enter the result
projection. [Gmail MCP server](https://developers.google.com/workspace/gmail/api/guides/configure-mcp-server).
## Google Sheets and Tasks MCP read-only adapters

`google-sheets-mcp` reads a caller-selected A1 or R1C1 range with
`get_values` on Google's official Sheets self-mode MCP endpoint. The
adapter returns the canonical range and up to 10,000 scalar cells.
[Google Sheets MCP tool and scope](https://developers.google.com/workspace/sheets/api/reference/mcp/tools_list/get_values).

`google-tasks-mcp` uses `list_task_lists` and `list_tasks` on Google's
official Tasks self-mode MCP endpoint. Listing open tasks requires an MCP
task-list ID or `~default`. Keep any `nextPageToken` tied to the same list
and page size. The provider reports `hasMoreItems` for the task-list
listing, whose input has no cursor.
[Google Tasks MCP tools and IDs](https://developers.google.com/workspace/tasks/reference/mcp).

The central broker uses independent provider and grant records with the
exact read-only scopes described in [central enrollment](central/README.md).
The same fixed Workspace MCP transport limits requests and responses,
rejects redirects and interactive forms, and forwards only the declared
typed tool calls. Anonymous tool discovery and fixture tests characterize
the initial contract. Live user consent and authorized provider reads are
separate qualification steps.

## Google Calendar MCP read-only adapter

The separate `google-calendar-mcp` entry calls `list_calendars` and
`list_events` on the official Calendar `/mcp/v1self` endpoint. Each call
returns a page of up to 50 calendars or events. Calendar results include IDs,
titles and time zones. Event results include IDs, titles, status and schedule.
The adapter supports bounded pages, optional calendar and time filters, and
rejects interactive approval requests and malformed tool results. [Calendar MCP tool reference](https://developers.google.com/workspace/calendar/api/v3/reference/mcp).

The `google_calendar_mcp` provider has its own OAuth application identity and
requires PKCE and an AI-agent OAuth client. It requests exactly
`https://www.googleapis.com/auth/calendar.calendarlist.readonly` and
`https://www.googleapis.com/auth/calendar.events.readonly`. Existing
`google-calendar` REST connections retain their original grants and operations.
Central enrollment requires explicit catalog qualification following consent,
read and revocation testing. [Google Calendar MCP setup](https://developers.google.com/workspace/calendar/api/guides/configure-mcp-server).

## Stateless Google Workspace approval transport

The internal opt-in wire client addresses the fixed Workspace `/mcp/v1`
endpoints. It uses MCP 2026-07-28 discovery and per-request capabilities,
then pauses on a Workspace approval form. A trusted caller can submit one
explicit decision with the original arguments and opaque state. The parser
accepts one-time approval and denial, decline, or cancel. The fallback
adapters use `/mcp/v1self`.

The wire client validates one form round and claims the retry before sending
it. A pending form expires after ten minutes. A missing choice, a persistent
approval choice or a second form round fails closed. Fixtures exercise the
transport with the typed Sheets values, Tasks lists and tasks, and Calendar
calendars and events reads, including scoped compilation and result projection.

The [Central elicitation contract](central/README.md#interactive-invocation)
provides recipient binding and durable single-use decisions. Its standard
runtime supports Sheets, Tasks and Calendar when a host opts a typed read
into `form-v1`. Ordinary invocations use self-mode. The provider continuation
carries an expiry and a digest of the bound invocation. Resume recompiles the
original typed arguments, verifies the digest and submits only the saved form
state and an explicit one-time choice, decline or cancellation. The current
server-authorized connection supplies the credentials and the adapter supplies
the fixed Google endpoint. Authenticated hosts render form text and collect
the decision. [Google Workspace form elicitation](https://developers.google.com/workspace/guides/mcp-elicitation)
and [MCP multi-round-trip requests](https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/mrtr)
define the wire.

## Linear MCP private issue-read candidate

The provider profile `linear_mcp` models Linear's read-only remote MCP
service. Its registered OAuth client uses `token_endpoint_auth_method`
`none`, PKCE `S256` and scope `read`. Configure `resource` as
`https://mcp.linear.app/mcp/readonly` and the exact issuer endpoints from
[Linear's authorization server metadata](https://mcp.linear.app/.well-known/oauth-authorization-server)
and [protected resource metadata](https://mcp.linear.app/.well-known/oauth-protected-resource/mcp/readonly).
A serving broker registers `/v1/oauth/linear_mcp/callback` on its HTTPS
origin. The same resource is sent on authorization, token exchange and
refresh. Only catalog-admitted central consent can use the profile.
Existing confidential providers retain their existing client authentication.
[Linear MCP setup](https://linear.app/docs/mcp) documents the read-only scope and route.

The authenticated `get_issue` declaration requires `id` and permits a
`fields` projection with `title`. Linear did not advertise an output schema.
The adapter fixes the issue in the signed connection configuration and
requests its title from the read-only endpoint. Public discovery lists Linear
MCP as unavailable, and the signed private admission grants the bounded read.
Synthetic provider responses exercise the adapter. Wider enrollment requires
verification from a controlled provider account.
[Private qualification contract](central/README.md#private-linear-mcp-qualification).

## Vercel MCP private project-read candidate

The `vercel_mcp` profile uses an HTTPS Client ID Metadata Document, PKCE,
`openid`, and the official Vercel MCP resource. Its typed operation returns
the name and ID of the project bound to the signed private admission. A
synthetic central test covers the exact OAuth endpoints, callback issuer,
bound project, result projection, revocation request and broker
disconnection. Real consent, result shape and grant revocation still
require qualification with a dedicated provider account.
[Private qualification contract](central/README.md#private-vercel-mcp-qualification).

## ClickUp MCP public OAuth preparation

`clickup_mcp` has an independent public OAuth client and the callback
`/v1/oauth/clickup_mcp/callback`. Configure `token_endpoint_auth_method`
`none`, PKCE `S256`, the sole scope `read`, and resource
`https://mcp.clickup.com/mcp`. Use the exact endpoints from [ClickUp's
OAuth issuer metadata](https://mcp.clickup.com/.well-known/oauth-authorization-server)
and [protected resource metadata](https://mcp.clickup.com/.well-known/oauth-protected-resource/mcp).
The issuer advertises authorization-code consent. The fixture exercises an
expiring access token. Renew access with fresh consent when necessary. The
MCP registration and grant are separate from the existing ClickUp REST connector.
[ClickUp MCP setup](https://developer.clickup.com/docs/connect-an-ai-assistant-to-clickups-mcp-server).

ClickUp documents the `clickup_get_task` read and its request fields. The
manual describes the result without a complete wire schema, and anonymous
`tools/list` returned HTTP 401. Keep the MCP profile out of deployment
configuration and the signed catalog until an authorized test workspace
supplies the tool definition and a bounded successful response fixture.
The current source tests use synthetic OAuth exchanges only.
[ClickUp MCP tool reference](https://developer.clickup.com/docs/mcp-tools).

## Read-only productivity MCP profiles

| Provider | OAuth client authentication | Resource | Requested scope |
| --- | --- | --- | --- |
| `monday_mcp` | `client_secret_post` | `https://mcp.monday.com/mcp` | `boards:read` |
| `miro_mcp` | `client_secret_basic` | `https://mcp.miro.com/` | `boards:read` |
| `airtable_mcp` | `none` | `https://mcp.airtable.com` | `schema.bases:read` (private trial) |
| `atlassian_mcp` | `none` | `https://mcp.atlassian.com/v2/mcp` | `read:jira:agent-interface` |
| `notion_mcp` | `none` | `https://mcp.notion.com/mcp` | `default` (private trial only) |

Use the reviewed issuer endpoints and register the callback
`/v1/oauth/<provider>/callback` on the broker's HTTPS origin. These profiles
use PKCE and send the exact resource on authorization, code exchange and
any permitted refresh. The first token response must confirm the one requested scope.
A confidential registration's wider list of allowed scopes does not expand
the grant. Keep technical credentials in the broker's configured secret
store. Consent requires explicit central catalog admission.

The `monday-mcp` adapter exposes `get_board_info` by exact numeric board ID.
It limits the provider request to structural information and returns only
that board's name, groups and column definitions. The fixture follows the
[published tool contract](https://developer.monday.com/api-reference/docs/get-board-info)
and [first-party result shape](https://github.com/mondaycom/mcp/blob/0c15708699306be0fc38bf6edaf461869c0135f3/packages/agent-toolkit/src/core/tools/platform-api-tools/get-board-info/helpers.ts).
The central catalog keeps the entry unavailable until qualification.

The [`airtable-mcp` private trial](central/README.md#private-airtable-mcp-qualification)
binds one base and calls `list_tables_for_base` on the fixed `/mcp` endpoint.
The adapter projects table IDs, names, primary field IDs, and field IDs,
names and types. The captured tool declaration describes this response.
The provider's data response still requires a controlled read before wider
enrollment. [Airtable tools](https://airtable.com/developers/agents/mcp/tools).

Miro remains an OAuth preparation. Its public reference identifies
`space_list_boards` as a read. The exact MCP response shape needs an
authorized fixture. [Miro tools](https://developers.miro.com/docs/miro-mcp-tools).

Capture `tools/list` and one successful bounded read in a synthetic workspace
before activating each connector. Anonymous discovery returns 401. Check the
confirmed grant scope, the selected resource, the reported read-only tool
annotation and central disconnection during qualification.

The [`notion-mcp` private trial](central/README.md#private-notion-mcp-qualification)
binds one Notion page and projects its ID and title. The provider's `default`
scope covers reads and writes within the consenting user's permissions. The
public Central catalog keeps this profile unavailable.
[Notion hosted tools](https://developers.notion.com/guides/mcp/mcp-supported-tools).

The `atlassian-mcp` adapter uses the primary `getJiraIssue` tool on the v2
endpoint. A trusted host binds one Jira cloud ID and one issue key when
creating the connection. The operation requests only the summary and returns
the matched issue key and summary. The [private Central trial](central/README.md#private-atlassian-rovo-mcp-qualification)
requires a public OAuth client with PKCE and the exact Jira read scope.
The registration and live grant are separate from the legacy Jira REST
connector. Confirm the selected site, token scope and actual v2 tool result
against a controlled issue before claiming provider qualification.
[Atlassian tool scopes](https://support.atlassian.com/atlassian-ai-gateway/docs/supported-tools/).

## Connectors supplied by a host

Hosts publish domain tools through their own Custom MCP endpoint with explicit
authorization and credentials. A Go host can also create a runtime with its own
catalog entries and `domain.Adapter` implementations via
`connectors.NewRuntimeWithCatalog`. The host supplies the adapter's catalog,
data bindings, permissions and operation policy. Product-specific connectors
removed from the builtin source catalog must be registered by the host before
it adopts a release that omits them.

## Ownership and compatibility

### SMTP acceptance and message identity

The SMTP send result keeps `data.message_id` as the submitted RFC Message-ID.
For a recognized bounded `Ok <receipt>` or `queued as <receipt>` acknowledgement,
it additionally returns `data.smtp_acceptance_id` and uses that value as
`provider_request_id`, with `metadata.provider_id_kind=smtp_acceptance_id`. Otherwise
`provider_request_id` falls back to the submission ID and the kind is
`submission_message_id`. Arbitrary SMTP response text is not returned or logged.
An acceptance/queue receipt is useful for provider delivery/bounce events; it is
not proof of the Message-ID eventually seen by a recipient. Relays can rewrite
that header. Hosts retain both identities and reconcile actual inbound references
within the authorized account rather than treating a queue ID as an RFC header.
No automatic retry is introduced: an absent final DATA acknowledgement remains
`smtp_delivery_unknown`, including after the complete body was transmitted.
This source contract has synthetic verified-TLS fixture evidence; package
publication, host adoption and real-provider reply qualification remain separate.

The module includes the complete implemented adapter set, its schemas, pagination, controlled egress, scope gates and tests. `provenance.json` identifies the extraction source and original file digests. Existing catalog IDs and tool names are preserved; GitHub fills its existing ID, Notion and Atlassian add new IDs, and Slack implements the existing `slack-import` catalog ID with provider identity `slack_import`. Slack is no longer an unimplemented placeholder in the 0.1.4 source candidate; this does not change immutable published 0.1.3 catalogs. An implemented OAuth adapter still requires the receiving host to enable a qualified registration; the server marks unavailable authorizations accordingly. Custom MCP management remains a host capability.

The consuming host supplies a previously authorized `Binding`, credential, operation ID and audit. It owns users, tenant/project ACLs, grants, budgets, durable encrypted credential storage, local privacy actions and concurrency with revocation. `Runtime.Tools` applies catalog/scope/write gates; tool arguments cannot choose another credential or installation. Normal provider API traffic originates at the consuming host, never the broker. Existing provider-specific retry budgets stay in the adapters. Token exchange, refresh and mutating calls are not blindly retried.

The Python runner protocol is trusted server IPC, not a network endpoint. Credentials travel only in stdin, nested separately from tool arguments. It never accepts tool arguments as process configuration. `openagent_connectors.mcp.serve_connector` is an MCP transport adapter for a host-supplied, authorizing connector factory.

## Authentication contract v1

`connector-auth` runs separately on `auth.openagent.uno`. Only installation/product metadata, token fingerprints, Shopify group versions and encrypted minimized webhook jobs are durable. No access/refresh tokens, codes or installation private keys belong in broker state, manifests, logs or backups. Token fingerprints use a keyed HMAC; the peer credential digest additionally verifies that encrypted peer content came from the current broker exchange.

Installations use persistent Ed25519 signing and X25519 encryption identities. Signed requests cover method, path/query, body hash, timestamp and nonce. Registration is open to third parties, subject to limits. The consent page displays the operator-supplied product/name, cryptographic installation ID and permissions; it explicitly does not imply endorsement.

After the CSRF-protected consent POST, the broker shows an explicit provider authorization link. The user opens that link to continue on ClickUp, Google, Shopify or Postiz. This avoids a cross-origin redirect after a form submission while preserving `form-action 'self'`, all other CSP directives, no-referrer navigation and the existing recipient/state checks. It does not exchange credentials or activate a provider before the provider's callback.

Reopening that page recovers the same provider link only after a successful consent POST, while the transaction is pending, unexpired and its provider/app/recipient remain admitted. A missing or rejected POST still shows the disclosure form; GET never approves consent or rearms its consumed CSRF token.

| Endpoint | Purpose |
| --- | --- |
| `POST /v1/installations` | Self-signed identity registration |
| `POST /v1/transactions` | Provider/scopes bound, ten-minute authorization |
| `GET/POST /authorize/{id}` | Recipient disclosure and CSRF-protected consent |
| `GET /v1/oauth/{provider}/callback` | Provider callback, state and Shopify HMAC verification |
| `GET /v1/transactions/{id}` | Signed owner-only status |
| `POST /v1/transactions/{id}/redeem` | Single-use exchange; transient token response |
| `POST /v1/refresh` | App/installation/scope-bound renewal |
| `POST /v1/revoke` | Explicit global provider revocation (where supported) |
| `POST /v1/groups/{id}/commit` | Acknowledge atomic local persistence |
| `POST /v1/groups/{id}/disconnect` | Remove only this recipient |
| `POST /v1/groups/{id}/recover` | Ask a current peer for an encrypted copy |
| `GET/POST /v1/mail` | Temporary encrypted envelopes and recovery requests |
| `POST /v1/webhooks/shopify` | HMAC-verified mandatory privacy/uninstall webhooks |
| `GET /v1/events`, `POST /v1/events/{id}/ack` | Durable retryable, deduplicated host delivery |

## Shopify rotation

One lock and generation exist per OAuth app and shop. Acquisition and refresh reserve that lock before contacting Shopify. The requesting host stores the entire new pair atomically, then commits and publishes one signed X25519/AES-GCM envelope per previously authorized recipient. Envelopes expire within ten minutes and exist only in broker memory. Peers validate the broker's current app/shop/scopes/generation/grant timestamp and credential digest before saving. No recipient joins without its own verified Shopify consent. Host tool permissions remain independent.

A missed envelope is recovered from a current peer via outgoing polling. If no current copy is available, the host requests new consent. A broker crash during an uncertain provider exchange persists `reconnect:true`; it cannot silently reuse an older generation. A host that already saved a completed exchange can commit that checkpoint after broker restart. The first implementation is deliberately single writer: one replica, `Recreate`, one PVC. Do not scale it or mount the same metadata file from multiple processes; a distributed transactional store is required before HA.

Privacy recipients remain in the durable delivery set after product disconnection. Jobs retain only the customer/order identifiers needed by the recipient, encrypted at rest. Hosts acknowledge durable local receipt, retry their local processing and deduplicate. A delayed uninstall from an older grant cannot revoke a later reauthorization. The standalone retains a local encrypted privacy inbox and separately qualified opt-in processing/export/redaction for a fresh canonical text-history cohort. Historical content and unsupported storage surfaces remain blocked; configuration alone cannot claim coverage. See the [current product qualification](https://openagent.uno/guide/connector-status).

## Authenticated Shopify receipt v2

A host adopting SDK 0.1.12 must explicitly implement and request the native receipt-v2 contract before creating Shopify grants. In Go, set `Start.ReceiptVersion=2` (or the client's `ShopifyReceiptVersion=2`) and use `Client.EventsV2(ctx)`. `Client.Events(ctx)` deliberately remains version one. Runner/Python hosts send `receipt_version: 2` in Shopify `auth.start` and `events` parameters. Other providers omit the Shopify-only start capability. Updating the binary alone is insufficient.

Every v2 receipt retains `occurred_at` and adds `authorization_cutoff_at`. A `shop/redact` also names its unique eligible verified `uninstall_event_id`. Validate and durably store the complete authenticated receipt before ACK; use its cutoff for local revocation and content-generation fencing so a later new consent is preserved. Missing or ambiguous prior history stays pending and unacknowledgeable. Unsafe v1 delivery returns `unsupported_receipt_version`; old full receipts without authenticated cutoff metadata are not silently upgraded.

The legacy relay separately authenticates fresh delivery time, the exact receiver URL, original event metadata and body digest while preserving provider body HMAC. Receivers must qualify this protocol and their own processing before webhook cutover. The broker can pause new Shopify consents through `--shopify-new-consents-disabled` while continuing valid callbacks, existing refresh and privacy delivery. Once any v2 event is persisted, keep a compatible broker during rollback; restore routes/configuration with new consents paused rather than downgrade to a broker that ignores the cutoff or restore older state.

This protocol does not establish real-provider cutover or local storage coverage. Those remain actual deployment and host qualification gates.

## Build and release

The 0.1.32 source candidate combines the private Todoist, PostHog and
DigitalOcean REST qualifications using their existing catalog IDs. Each
host-bound profile requires a grant for the exact connection and named
read. Both signed public catalog profiles and the manual-token contracts
retain their previous bytes at the same revision and signing time. The
private profiles require explicit operator admission and a real
provider-backed pilot before production use.
See [Central qualification](central/README.md).

Version 0.1.1 binds Shopify grants to their numeric shop ID with a fixed, minimal GraphQL identity query during confidential OAuth exchange. Only ID/domain authorization metadata are retained; no shop contents are archived centrally. Signed webhook IDs must match this identity before acting on a group, since the body's HMAC does not authenticate routing headers. Peers verify the same identity during recovery.

Reviewed `--legacy-shopify-webhooks` routes preserve the existing app's product privacy processor through a durable encrypted outbox, including shops not yet enrolled in a broker group. Notifications are minimized, signed for the same app, keep their webhook ID/time, and retry offline recipients after restart without following redirects. A native recipient's acknowledgment cannot remove a payload still owed to the legacy processor. Qualify this compatibility path before replacing provider webhook URLs. Version 0.1.0 artifacts remain immutable.

Run `GOWORK=off go test -race ./...` inside this module. Build artifacts with `python3 scripts/build_connectors.py --out <empty-directory>` at the Tools repository root. The builder snapshots all tracked/nonignored sources once, records source digests, cross-compiles runner and broker for macOS/Linux/Windows arm64/x64 and creates the Python wheel, catalog, manifest and `SHA256SUMS`. Dirty sources require explicit `--allow-dirty` and produce unqualified artifacts. After publication, Go module tags use `packages/connectors/v<version>`; the currently published tag is `packages/connectors/v0.1.12`. Binaries use the matching version. Verify both archive and extracted binary checksums. Cross-compilation is not native OS qualification.

## Host-owned privacy binding

The Python adapter includes the pure `openagent_connectors.privacy` helper.
`result_fragments("shopify", operation_id, provider_json)` selects reviewed
provider records independently; `invocation_selection("shopify", operation_id,
arguments)` classifies the compiled operation's inputs before host persistence.
These functions return schema paths, subject selectors and explicit nonpersonal
classifications, not identities or consent. The trusted host must bind every
selection to its verified app, installation, tenant, shop and authorization.
Unknown subject data stays unknown; an unsupported provider is rejected.
The helper has no Core dependency and does not enable Shopify enrollment or
supply a storage/export/redaction implementation.

## Optional own apps

The standalone accepts a host-owned `connectors.oauth_providers_file` containing an array of the same provider descriptors. The SDK 0.1.8 local loopback implementation explicitly admits Gmail, Google Drive, Google Analytics, Google Calendar, Outlook Mail, Outlook Calendar, OneDrive, SharePoint, ClickUp and Postiz. Their own-app callbacks bind only to explicit `http://127.0.0.1:<port>/<path>` URLs registered with that provider. The runner handles state, PKCE, single-use exchange and issuer-bound renewal locally; central availability is irrelevant for these credentials. Secret files remain on the user's server and never become tool arguments. Protect configuration/key files and reserve unique callback ports when multiple agents use own-app flows on one machine.

GitHub, Notion, Slack and Atlassian protocol support in the 0.1.4 broker does not add them to that local allowlist; configuring those providers in the loopback flow is rejected. Shopify own apps that serve several servers use a separately configured instance of the broker, preserving the same group coordination. Host-owned app setup remains compatible with its existing callbacks.

See [deployment and activation](../../deploy/connector-auth/README.md). Provider activation and real merchant/user acceptance remain separate from code/build tests.

### USGS Earthquakes source candidate

`usgs-earthquakes-feed` has one typed, credential-free operation,
`files.usgs_earthquakes.events.list`. It takes an empty object and reads the
[USGS worldwide magnitude 4.5+ past-day GeoJSON summary](https://earthquake.usgs.gov/earthquakes/feed/v1.0/summary/4.5_day.geojson)
through a fixed HTTPS GET. Each invocation makes one request without following
redirects. The response is limited to 256 KiB before validation and projects
the feed timestamp and up to 20 earthquake records ordered by most recent
event time, with public IDs, magnitude and optional place text.
The [USGS GeoJSON format](https://earthquake.usgs.gov/earthquakes/feed/v1.0/geojson.php)
defines the source fields.

The public SDK catalog lists the connector as unavailable. An isolated
Central service can opt in with `qualified_catalog_ids` for this exact ID
after verifying outbound access to the feed. The ordinary installation,
recipient, connection and operation checks continue to apply.

## Remote qualification staging

Paid GitHub Actions qualification is on hold under the current resource/cost
instruction; the 0.1.12 qualification used one bounded remote Linux worker.
The [0.1.12 receipt](../../docs/connector-sdk-0.1.12-qualification.json)
records race/vet/vulnerabilities, all six bundles, wheel/acquisition and actual
Linux-native checks. The older [0.1.4 workspace receipt](../../docs/connector-candidate-0.1.4-workspace-qualification.json)
is historical. Neither receipt establishes real Google/Microsoft OAuth acceptance.

The historical optional manual `Qualify shared connectors` Actions recipe (not used for 0.1.12) accepts a reviewed full
source SHA and runs one standard hosted macOS ARM64 job. Builds and tests run
sequentially with Go 1.26.9, `GOMAXPROCS=2` and `-p=1`; no credentials, provider
grants, tags or releases are created. It verifies all six bundles, installs the
SDK normally with the checksum-verified public beta 39/Core 22/Tools dependency
closure, exercises the installed public host's acquisition contract, and runs
native macOS runner/broker fixtures. Windows/Linux remain cross-compilation
only. Artifacts and evidence stay in workflow staging pending operator review.
The legacy public host keeps its existing SDK pin in a separate environment.
This describes the staged recipe, not an executed or approved 0.1.4 run.

## Host SMTP transport (0.1.16 source candidate)

Trusted hosts call `providers.NewSMTPTransport().Deliver` with `SMTPConfig`,
`SMTPMessage` and a separately constructed `providers.NewSMTPCredential`. It does
not require IMAP settings, does not create an account or grant, and is independent
from the existing model-facing text-only send schema. The host authorizes the exact
account, sender, recipients and content, and keeps durable effect receipts.

The same implementation serves the existing SMTP tool. It supports plain text and
HTML alternatives, up to five arbitrary MIME attachments totaling 10,000,000 decoded
bytes, sender display names, Reply-To, Message-ID, In-Reply-To, References, language
and one-click unsubscribe headers. Each text/HTML body is bounded to 1 MiB. Header
injection and invalid attachment metadata fail before dialing. Credentials are not
message arguments, and MIME bodies/passwords are absent from results.

Each instance owns bounded connection/rate gates and authenticated TLS sessions;
call `Close` on shutdown. Certificates/hostnames are verified, with no plaintext or
insecure bypass. Idle sessions expire after five minutes. NOOP checks a reusable
session before MAIL; a dead session may be replaced before submission, but DATA is
never automatically repeated. Changed credentials use a separate pool. Reply-read
bounds apply per delivery rather than to the session lifetime.

`SMTPDeliveryError` exposes a sanitized code, `Temporary` and `Uncertain`. An explicit
negative verdict means refused; lost acknowledgement after DATA means uncertain.
Hosts may defer known temporary refusals under their own policies, but must reconcile
uncertain outcomes. A relay receipt is acceptance, not recipient delivery. Synthetic
verified-TLS fixtures cover MIME roundtrip, pooling and failure boundaries; publication
and each host's real-provider adoption require separate evidence.
