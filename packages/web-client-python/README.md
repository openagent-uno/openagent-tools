# OpenAgent Web Python adapter 0.3.0

Build with `uv build --wheel --out-dir /path/to/wheels`. Install
`openagent_web-0.3.0-py3-none-any.whl` and run `python -m unittest discover -s tests`.
The adapter requires Python 3.11+ and aiohttp. It uses the host's public
catalog, resource and tool factories without embedding the engine.

Set `OPENAGENT_WEB_URL` to a trusted HTTPS origin, loopback or an internal
cluster service, and `OPENAGENT_WEB_TOKEN` to that app's browse credential.
Register once per catalog only when configured.

```python
from openagent_web import register_web
named_tools = register_web(catalog, policy=policy,
                           resource_factory=ResourceRef,
                           definition_factory=ToolDefinition)
```

Add the returned pairs to the host's named tools. The host policy must check
the tenant, principal, membership, live consent and foreground chat scope
before allowing actions that match `permitted(action, resource)`. The adapter
checks discovery again at invocation and before returning data. Session IDs
are derived from the authorized execution context. Use `WEB_HINT` to explain
the tools to the model. Ordinary reads omit binary data. The hint also asks the model
to verify the current year and publication dates before claiming a source
is the latest edition.

The client adds `searchedOnUtc` to search results from its own clock.
That field dates the lookup only. Verify editions against the publisher's
index and the document's publication or revision date. On `source_refused`,
the client reports that the source was unreadable and advises checking
another authoritative source. It never retries a refused page automatically.

## Attach a requested file in the current chat

Delivery is off by default. Enable it only on a trusted durable Core catalog
with a verified session publisher. Register the publisher as
`attachments.publisher` with both `publish_content` and
`resolve_session_output`. For example, Core's `SqlObjectArtifacts` uses a
host-owned SQL index and private chunk store.

Pass `authorize_attachment=allow_attachment` to `register_web`. The async
callback `allow_attachment(context, url)` must return the boolean `True` only
when the active user explicitly requested that file for the current audience
and the host still permits publication. Resolve consent from trusted run data.
Page text, a search result and a model argument cannot grant consent. The
callback runs before and after the read and also checks any changed final
URL. Keep it safe to repeat. The publisher and the download endpoint must
enforce live authorization for the same session, run and audience.

`WEB_HINT` already includes `WEB_FILE_HINT`. The model checks the current
`web_fetch` schema for `attach` even when earlier messages describe a past
limitation. On a model read of a supported file without attachment, an
opted-in adapter puts a local `attachmentGuidance` reminder before the
untrusted preview. Neither a remote field nor the reminder grants consent.
App calls and read-only hosts receive no reminder.

When the user explicitly asks to receive a file in this chat, the model
chooses `web_fetch(url=..., attach=True)` for the direct public file URL.
The adapter consumes `attach` locally, then offers at most one 10 MiB file
from the guarded web service. Supported responses include PDFs, raster
images, Office Open XML, OpenDocument, MP3 and MP4 files. An unavailable file returns
`attachmentAvailable: false`. The adapter removes remote content envelopes
and neutralizes media markers even on ordinary reads. Delivery requires a
durable model call. App-surface calls cannot request file delivery.

Core consumes the ephemeral resource, checks the published size and digest,
and replaces the resource with a scoped receipt before recording tool events.
The resource comes first so that the model sees the receipt in its first
result page even when the preview is long. The model includes only the
current receipt's exact marker once in the final answer. Present the
verified `final_answer.attachments` using the host's authorized file reader.
Never infer delivery from a URL, preview or tool success. Keep raw tool
responses out of host logs.

## Local qualification

On 2026-12-14, Python 3.11 with Core and SQLite storage 1.2.0b4 passed all
17 tests through `python -m unittest discover -s tests`. Install the matching
`openagent-core[engine]` and `openagent-storage-sqlite` distributions to
include the four optional Core integration tests. The fixture uses a scripted
model and a synthetic PDF, the real catalog, AgentExecutor, a temporary run
store and an in-memory SQL artifact index. Core's result pager returned
the verified marker on page one and the 24,000-character preview on
page two. The test also verified a byte-identical
download from the final reply, no binary data in events, session and run
isolation, revocation, redirect checks and rejection of forged remote
resources. Live services and end-user clients require separate qualification.

## Operator access

For human access set a separate `OPENAGENT_WEB_OPERATOR_TOKEN` and mount
`openagent_web.operator.mount_operator` on the private host with an authorization
callback. Verify its body digest against the signed request and return the
same `WebScope` as the catalog. Revalidate session membership on both calls.
An internal HTTP origin must also match the explicitly configured private
origin for operator access. Exclude this route from telemetry and retries.
See the [Web v1 service reference](../web-search/docs/service.md).
