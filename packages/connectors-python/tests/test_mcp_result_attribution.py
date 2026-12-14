from base64 import urlsafe_b64encode
from copy import copy, deepcopy
from hashlib import sha256
from importlib.util import find_spec
import json
import time
import unittest

from test_central_result_attribution import _AURORA

if find_spec("cryptography") is not None:
    from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
    from openagent_connectors.mcp_attribution import (
        ATTESTATION_META_KEY,
        CHALLENGE_META_KEY,
        MCPAttributionVerifier,
        new_challenge,
        strip_private_metadata,
    )


def encode(value):
    return urlsafe_b64encode(value).decode().rstrip("=")


@unittest.skipUnless(find_spec("cryptography") is not None, "requires the mcp-attribution extra")
class MCPResultAttributionTest(unittest.TestCase):
    def setUp(self):
        self.key = Ed25519PrivateKey.generate()
        self.verifier = MCPAttributionVerifier(self.key.public_key().public_bytes_raw(), issuer="bridge", audience="runtime")
        self.arguments = _AURORA["arguments"]
        self.operation = _AURORA["operation"]

    def make_result(self, challenge, *, data=None, **overrides):
        data = deepcopy(_AURORA["data"] if data is None else data)
        text = json.dumps(data, sort_keys=True, separators=(",", ":"))
        now = int(time.time())
        claims = {
            "issuer": "bridge", "audience": "runtime", "nonce": challenge.value, "issued_at": now, "expires_at": now + 60,
            "registry_origin": "https://registry.example", "connection_id": "connection", "catalog_id": "aurora",
            "recipient": {"workspace_id": "workspace", "subject_id": "installation"}, "contract_sha256": "a" * 64,
            "grant_revision": 3, "invocation_id": "invocation", "operation": self.operation, "provider": "aurora",
            "arguments": self.arguments, "result_sha256": sha256(text.encode()).hexdigest(),
        }
        payload = json.dumps({**claims, **overrides}, separators=(",", ":")).encode()
        signature = self.key.sign(b"openagent-central-mcp-attribution/v1\x00" + payload)
        return {
            "content": [{"type": "text", "text": text}], "structuredContent": data, "isError": False,
            "meta": {ATTESTATION_META_KEY: encode(payload) + "." + encode(signature), "display": True},
        }

    def verify(self, challenge, result, *, operation=None, arguments=None):
        return self.verifier.verify(challenge, result, operation=operation or self.operation,
                                    arguments=self.arguments if arguments is None else arguments)

    def test_private_proof_is_bound_to_the_read_and_consumed_once(self):
        challenge = new_challenge()
        result = self.make_result(challenge)
        proof = self.verify(challenge, result)
        self.assertIsNotNone(proof)
        self.assertIsNone(self.verify(challenge, result))
        self.assertIsNone(self.verify(new_challenge(), result))
        self.assertEqual(proof.recipient.subject_id, "installation")
        self.assertEqual(proof.connection_id, "connection")
        self.assertEqual(proof.grant_revision, 3)
        context = object()
        foreign = self.verifier.bind(proof, result, "another-tool", self.arguments, context)
        self.assertEqual(foreign, strip_private_metadata(result))
        self.assertIsNone(self.verifier.take("another-tool", self.arguments, foreign, context))
        bound = self.verifier.bind(proof, result, self.operation, self.arguments, context)
        result_args = (self.operation, self.arguments)
        self.assertEqual(json.loads(json.dumps(bound)), strip_private_metadata(result))
        self.assertEqual(bound["meta"], {"display": True})
        self.assertIsNone(self.verifier.take(*result_args, copy(bound), context))
        self.assertIsNone(self.verifier.take(*result_args, bound, object()))
        attested = self.verifier.take(*result_args, bound, context)
        self.assertEqual(attested.as_credits(), (_AURORA["credit"],))
        self.assertIsNone(self.verifier.take(*result_args, bound, context))
        again = self.verifier.bind(proof, result, self.operation, self.arguments, context)
        self.assertIsNone(self.verifier.take(*result_args, again, context))

    def test_authority_tamper_and_foreign_calls_fail_closed(self):
        for changes in (
            {"issuer": "foreign"}, {"audience": "foreign"}, {"operation": "files.another.read"},
            {"arguments": {"latitude": 1}}, {"result_sha256": "f" * 64}, {"grant_revision": -1},
            {"provider": "foreign"}, {"expires_at": int(time.time()) - 1},
        ):
            with self.subTest(changes=changes):
                challenge = new_challenge()
                self.assertIsNone(self.verify(challenge, self.make_result(challenge, **changes)))
        for changed_field in ("text", "structured", "signer", "source"):
            with self.subTest(field=changed_field):
                challenge = new_challenge()
                data = {**_AURORA["data"], "source_url": "https://another.example"} if changed_field == "source" else None
                result = self.make_result(challenge, data=data)
                if changed_field == "text":
                    result["content"][0]["text"] += " "
                elif changed_field == "structured":
                    result["structuredContent"]["model_value"] = 10
                elif changed_field == "signer":
                    original_key = self.key
                    self.key = Ed25519PrivateKey.generate()
                    result = self.make_result(challenge)
                    self.key = original_key
                self.assertIsNone(self.verify(challenge, result))

    def test_reserved_metadata_is_stripped_on_unverified_results(self):
        result = {"_meta": {ATTESTATION_META_KEY: "unverified", CHALLENGE_META_KEY: "unverified"}, "content": []}
        self.assertIsNone(self.verify(new_challenge(), result))
        self.assertEqual(strip_private_metadata(result), {"content": []})
        self.assertEqual(strip_private_metadata({"meta": {}, "content": []}), {"meta": {}, "content": []})
