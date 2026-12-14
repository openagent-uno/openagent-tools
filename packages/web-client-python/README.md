# OpenAgent Web Python adapter 0.1.0

Build with `uv build --wheel --out-dir /path/to/wheels`. Install
`openagent_web-0.1.0-py3-none-any.whl` and run `python -m unittest discover -s tests`.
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
the tools to the model. Binary data is omitted from the catalog response.

For human access set a separate `OPENAGENT_WEB_OPERATOR_TOKEN` and mount
`openagent_web.operator.mount_operator` on the private host with an authorization
callback. Verify its body digest against the signed request and return the
same `WebScope` as the catalog. Revalidate session membership on both calls.
An internal HTTP origin must also match the explicitly configured private
origin for operator access. Exclude this route from telemetry and retries.
See the [Web v1 service reference](../web-search/docs/service.md).
