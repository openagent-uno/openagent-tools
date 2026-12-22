# OpenAgent MCP client

`openagent-mcp-client==0.1.0b3` is an independent, engine-free **source candidate**.
It uses the official MCP Python SDK for protocol negotiation, sessions, catalog
pagination and tool envelopes. Installing it starts no listener, agent or model.
Publication and receiving-host qualification are separate from source tests.

```python
from openagent_mcp_client import request, MCPClientError

try:
    result = await request(
        "http://127.0.0.1:9100/mcp",
        operation="call", name="inventory", arguments={},
        headers=host_authorized_headers,
    )
except MCPClientError:
    # Optional availability only: no grant and no retry of uncertain effects.
    availability = "unavailable"
```

The host supplies endpoint, authentication and domain authorization. The default
HTTP client ignores process proxy configuration and follows no redirects. A host
may supply an explicit `http_client_factory`; no credentials or principals are
inferred. Each operation owns and closes a fresh SDK session.

`operation="list"` returns unique catalog entries containing `name`,
`description` and `input_schema`. Defaults bound the catalog to 64 pages and
4096 tools; repeated cursors, duplicate names and exceeded bounds fail closed.
`include_annotations=True` additionally exposes standard annotations supplied
by the remote tool, such as `readOnlyHint`. Treat them as vendor metadata.
`operation="call"` preserves the official SDK `CallToolResult` dictionary. A
well-formed result with `isError=true` remains a result, not a transport failure.
Use `wire_result=True` to serialize with protocol aliases such as `_meta`.

An embedding host can pass an async `admit_call(tool, arguments)` function for
a call that requires a live grant check after discovery. The SDK looks up the
exact tool in the current bounded catalog and invokes the function with the
official MCP `Tool` and a copy of the original arguments. The callback has
no authority from the provider metadata. The host can verify its current
grant and commit its invocation admission there. Raising `PermissionError`
closes the SDK session without dispatching the tool or wrapping the denial.
A successful callback admits one call on that same SDK session. The caller
retains responsibility for the outcome audit and for any result publication
or attribution checks after the call.

## Private process integration

The `openagent_mcp_client.host_pipe` module provides `serve_stdio` for one
operation in a supervised POSIX process. Call it with a reviewed endpoint and
an explicit SDK client factory for that endpoint. The supervisor owns the
child's private stdin/stdout pipes, supplies a minimal environment, drains
stdout, and closes and reaps the process on cancellation or deadline.
`serve_operation` provides the same contract with an async reader and writer.

Each UTF-8 frame is a newline-terminated JSON object with `protocol` set to
`openagent-mcp-host/v1` and an opaque `request_id` of 32 lowercase hex digits.

- A `list` command supplies those two values and `type`. A `read` command
  also supplies the exact tool `name` and `arguments_json`, which is a string
  containing the serialized JSON object. The endpoint and client factory are
  bound separately by the supervisor.
- After same-session discovery, a read-only tool can produce one `admission`
  frame. It carries the tool `name`, `read_only: true`, the SHA-256 digest
  `arguments_sha256` over the UTF-8 string bytes, and a fresh `challenge`.
  The supervisor checks these values against its pending invocation, then
  validates the current actor, grant, scope and admission audit. It responds
  with `type: "decision"`, the same protocol, request ID, name, digest and
  challenge, and a boolean `allow`. A missing, nonmatching or declined
  decision ends the operation before `tools/call`.
- One terminal `result` frame reports `status` as `ok`, `tool_error`,
  `denied`, `invalid_request`, `timeout`, `too_large` or `unavailable`.
  `ok` and `tool_error` include the typed provider result or catalog. This
  preserves tool metadata in `_meta` and structured content. The supervisor verifies
  the correlation and current grant, then records the audit outcome before
  releasing a result to the original caller.

The pipe limits arguments to 256 KiB, frames to 4 MiB and catalogs to 1024
tools. JSON number values must survive SDK serialization without rounding.
The SDK HTTP client requests identity encoding and bounds cumulative response
bodies to 4 MiB before the official parser receives them. A read requires a
read-only declaration in the current catalog and a separate host decision.
The host owns authorization, its network policy and source attribution.

## Error contract

- `MCPRemoteError` contains the JSON-RPC `code` and `remote_message`. Its default
  text excludes the potentially private remote message.
- `MCPTransportError` represents an expected HTTP/network failure and exposes
  `http_status` when available, without headers, URLs or credential material.
- `MCPSessionError` contains multiple expected session failures.
- `MCPProtocolError` represents an inconsistent or oversized remote catalog.

These derive from `MCPClientError`. They do not establish whether a mutating
operation took effect. No application operation is retried automatically.

For a managed call that requires private protocol metadata, supply
`call_meta` separately from tool arguments. The SDK sends it in the
request's `_meta` field. The embedding executor owns any authentication,
verification and filtering of this data.

An operation rejection is caught **inside** SDK contexts and raised only after
normal context teardown, so SDK-owned task groups cannot obscure the error.
Lifecycle groups are normalized only when every leaf is an expected remote,
HTTP or network error. Cancellation, process-control exceptions, programming
errors and mixed groups propagate. The overall deadline retains `TimeoutError`.

## Qualification and independent distribution

Run `PYTHONPATH=packages/mcp-client/src python -m unittest discover -s tests -p
'test_mcp_client*.py' -v` in a prepared Python 3.11+ environment with MCP 1.27+
and httpx 0.28+. Focused tests use the real SDK against HTTP mocks. One test
qualifies the host process contract over anonymous POSIX pipes. Host adoption
and production acceptance remain separate.

Build only this package with `uv build --wheel packages/mcp-client --out-dir
/absolute/empty/output`. Publish an immutable wheel and checksum before hosts
pin it; do not copy or overlay the implementation into a receiving application.
