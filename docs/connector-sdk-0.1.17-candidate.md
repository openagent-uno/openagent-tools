# Connector SDK 0.1.17 candidate

The matched Python wheel and native runner add a typed client for the signed
central v1 registry, hosted authorization, and installation-bound operations.
The package includes a read-only capability source and optional personal account
management over a host-owned store. PostgreSQL and AioHTTP helpers are available
through separate extras. [SDK and host contract](../packages/connectors/central/README.md#python-hosts)

Run the connector module's Go race tests and the Python host contract tests from
the committed candidate before building. The Python tests cover revision rollback,
exact recipient and grant checks, write approval, account selection and revocation
during a read. The native dispatcher fixture exercises registration, create,
poll, explicit completion, refresh, invoke, status replay and disconnect.

```sh
cd packages/connectors
GOWORK=off go test -race ./...
cd ../..
PYTHONPATH=packages/connectors-python/src \
  python3 -m unittest discover -s tests -p test_central_connector_python.py
python3 scripts/build_connectors.py --out /absolute/empty/candidate-directory
```

Use the generated `manifest.json` for the precise source commit, source snapshot
digest, Go toolchain and artifact sizes. Verify `SHA256SUMS` and the extracted
binary manifest. The release builder labels its initial output
`development-unqualified`. Release qualification must bind a native execution
receipt and the final checksums to the reviewed source commit. Provider
enrollment and consumer production rollout have their own acceptance tests.

The manual qualification workflow accepts a reviewed full commit on `main`.
It installs the candidate SDK with the exact `openagent-tool-protocol` b2 wheel
in its SDK environment and retains the b1 wheel required by the published beta39
host closure in the separate host environment. The staging receipt records the
selected SDK wheel and digest. The workflow stages artifacts for review.
Since SDK 0.1.13 the payload includes `central-v1.schema.json`. Qualification
verifies its digest against the protocol schema at the immutable source commit.
The workflow reads the exact Go version from the reviewed connector module.
This candidate uses Go 1.26.12, which includes the HTTP, MIME, and X.509 fixes
needed by the SDK and broker. [Go release history](https://go.dev/doc/devel/release#go1.26.0)
