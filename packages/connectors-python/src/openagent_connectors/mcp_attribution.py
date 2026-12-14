"""Private source attribution for reads from a trusted Central MCP bridge."""
from __future__ import annotations

from base64 import urlsafe_b64decode, urlsafe_b64encode
from binascii import Error as Base64Error
from collections.abc import Mapping
from dataclasses import dataclass, field
from hashlib import sha256
import json
import re
from secrets import token_urlsafe
from time import monotonic, time
from typing import Any
from weakref import ref

from cryptography.exceptions import InvalidSignature
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

from ._result_attribution import _credit, _fingerprint, credit_source
from .central import CentralRecipient

CHALLENGE_META_KEY = "openagent/result-attribution-challenge"
ATTESTATION_META_KEY = "openagent/result-attribution"
_DOMAIN = b"openagent-central-mcp-attribution/v1\x00"
_CLAIMS = {
    "issuer", "audience", "nonce", "issued_at", "expires_at", "registry_origin",
    "connection_id", "catalog_id", "contract_sha256", "recipient", "grant_revision",
    "invocation_id", "operation", "provider", "arguments", "result_sha256",
}
_BASE64URL = re.compile(r"[A-Za-z0-9_-]+")
_MAX_TOKEN_LENGTH = 32 << 10
_MAX_RESULT_LENGTH = 512 << 10
_LIFETIME = 60
_CLOCK_SKEW = 5


class MCPAttributionChallenge:
    """One local challenge for one authorized call through the configured bridge."""

    __slots__ = ("_value", "_created_at", "_deadline", "_open", "_binding_open")

    def __init__(self) -> None:
        self._value = token_urlsafe(32)
        self._created_at = int(time())
        self._deadline = monotonic() + _LIFETIME
        self._open = True
        self._binding_open = True

    @property
    def value(self) -> str:
        return self._value


def new_challenge() -> MCPAttributionChallenge:
    return MCPAttributionChallenge()


def strip_private_metadata(result: dict[str, Any]) -> dict[str, Any]:
    """Remove reserved receipt fields before a result can reach a public surface."""
    visible = dict(result)
    # The SDK normally returns the Python field name. Raw JSON uses the alias.
    for field_name in ("meta", "_meta"):
        metadata = visible.get(field_name)
        if isinstance(metadata, dict) and (ATTESTATION_META_KEY in metadata or CHALLENGE_META_KEY in metadata):
            filtered = {key: value for key, value in metadata.items() if key not in (ATTESTATION_META_KEY, CHALLENGE_META_KEY)}
            if filtered:
                visible[field_name] = filtered
            else:
                visible.pop(field_name)
    return visible


def _decode(value: str) -> bytes:
    if _BASE64URL.fullmatch(value) is None:
        raise ValueError("Invalid attribution encoding")
    data = urlsafe_b64decode(value + "=" * (-len(value) % 4))
    if urlsafe_b64encode(data).decode("ascii").rstrip("=") != value:
        raise ValueError("Noncanonical attribution encoding")
    return data


def _strict_json(document: bytes) -> Any:
    def pairs(entries: list[tuple[str, Any]]) -> dict[str, Any]:
        result = {}
        for key, value in entries:
            if key in result:
                raise ValueError("Duplicate key in attribution input")
            result[key] = value
        return result

    def nonfinite(_: str) -> None:
        raise ValueError("Nonfinite number in attribution input")

    return json.loads(document.decode("utf-8"), object_pairs_hook=pairs, parse_constant=nonfinite)


@dataclass(frozen=True, slots=True, repr=False)
class VerifiedMCPAttribution:
    """Private binding coordinates for the host's live authorization check."""

    registry_origin: str
    connection_id: str
    catalog_id: str
    contract_sha256: str
    recipient: CentralRecipient
    grant_revision: int
    invocation_id: str
    operation: str
    _owner: object = field(compare=False)
    _challenge: MCPAttributionChallenge = field(compare=False)
    _fingerprint: bytes = field(compare=False)
    _credit: tuple[str, str, str] = field(compare=False)

    def as_credits(self) -> tuple[dict[str, str], ...]:
        label, url, detail = self._credit
        return ({"label": label, "url": url, "detail": detail},)


class _VerifiedMCPResult(dict[str, Any]):
    __slots__ = ("_proof", "_name", "_context", "_identity", "_taken", "__weakref__")

    def __init__(self, result: dict[str, Any], proof: VerifiedMCPAttribution, name: str, context: object):
        super().__init__(result)
        self._proof = proof
        self._name = name
        self._context = context
        self._identity = ref(self)
        self._taken = False


class MCPAttributionVerifier:
    """Verify only the key pinned by the embedding host for this bridge."""

    def __init__(self, public_key: bytes, *, issuer: str, audience: str):
        if not (issuer and audience):
            raise ValueError("MCP attribution requires a pinned issuer and audience")
        self._key = Ed25519PublicKey.from_public_bytes(public_key)
        self._issuer, self._audience = issuer, audience
        self._owner = object()

    def verify(self, challenge: MCPAttributionChallenge, mcp_result: dict[str, Any], *,
               operation: str, arguments: Mapping[str, Any]) -> VerifiedMCPAttribution | None:
        """Consume the challenge and validate the unchanged response and arguments."""
        if type(challenge) is not MCPAttributionChallenge or not challenge._open or monotonic() > challenge._deadline:
            return None
        challenge._open = False
        if ("meta" in mcp_result and "_meta" in mcp_result) or mcp_result.get("isError", False) is not False:
            return None
        metadata = mcp_result.get("meta", mcp_result.get("_meta"))
        token = metadata.get(ATTESTATION_META_KEY) if isinstance(metadata, dict) else None
        if not isinstance(token, str) or len(token) > _MAX_TOKEN_LENGTH:
            return None
        try:
            encoded, signed = token.split(".")
            payload, signature = _decode(encoded), _decode(signed)
            self._key.verify(signature, _DOMAIN + payload)
            claims = _strict_json(payload)
            return self._admit(claims, challenge, mcp_result, operation, arguments)
        except (Base64Error, InvalidSignature, ValueError, RecursionError, TypeError, OverflowError):
            return None

    def _admit(self, claims: Any, challenge: MCPAttributionChallenge, result: dict[str, Any],
               operation: str, arguments: Mapping[str, Any]) -> VerifiedMCPAttribution | None:
        if not isinstance(claims, dict) or claims.keys() != _CLAIMS:
            return None
        issued, expires = claims["issued_at"], claims["expires_at"]
        if (claims["issuer"] != self._issuer or claims["audience"] != self._audience or
                claims["nonce"] != challenge.value or claims["operation"] != operation or
                type(issued) is not int or type(expires) is not int or not 0 < expires - issued <= _LIFETIME or
                issued < challenge._created_at - _CLOCK_SKEW or not issued - _CLOCK_SKEW <= time() <= expires):
            return None
        if not isinstance(claims["arguments"], dict):
            return None
        expected_arguments = _fingerprint(arguments, {})
        if expected_arguments is None or expected_arguments != _fingerprint(claims["arguments"], {}):
            return None
        if any(not isinstance(claims[key], str) or not claims[key] for key in (
            "registry_origin", "connection_id", "catalog_id", "contract_sha256", "invocation_id", "provider",
        )) or type(claims["grant_revision"]) is not int or claims["grant_revision"] < 1:
            return None
        recipient = claims["recipient"]
        if (not isinstance(recipient, dict) or recipient.keys() != {"workspace_id", "subject_id"} or
                any(not isinstance(value, str) or not value for value in recipient.values())):
            return None
        admitted_operation = {
            "name": operation, "provider": claims["provider"], "capability": "files", "mode": "typed", "risk": "read",
        }
        source = credit_source(claims["catalog_id"], admitted_operation)
        if source is None:
            return None
        structured = result.get("structuredContent")
        content = result.get("content")
        if (not isinstance(structured, dict) or not isinstance(content, list) or len(content) != 1 or
                not isinstance(content[0], dict) or content[0].keys() != {"type", "text"} or content[0]["type"] != "text"):
            return None
        text = content[0]["text"]
        if not isinstance(text, str) or len(text) > _MAX_RESULT_LENGTH:
            return None
        encoded = text.encode("utf-8")
        if len(encoded) > _MAX_RESULT_LENGTH or sha256(encoded).hexdigest() != claims["result_sha256"]:
            return None
        decoded = _strict_json(encoded)
        if not isinstance(decoded, dict) or _fingerprint({}, decoded) != _fingerprint({}, structured):
            return None
        credit = _credit(source, arguments, {"provider_status": 200, "data": decoded})
        fingerprint = _fingerprint(arguments, strip_private_metadata(result))
        if credit is None or fingerprint is None:
            return None
        return VerifiedMCPAttribution(
            claims["registry_origin"], claims["connection_id"], claims["catalog_id"], claims["contract_sha256"],
            CentralRecipient(**recipient), claims["grant_revision"], claims["invocation_id"], operation,
            self._owner, challenge, fingerprint, (credit["label"], credit["url"], credit["detail"]),
        )

    def bind(self, proof: VerifiedMCPAttribution | None, mcp_result: dict[str, Any], name: str,
             arguments: Mapping[str, Any], context: object) -> dict[str, Any]:
        """Bind the verified proof to the exact local result without serializing it."""
        visible = strip_private_metadata(mcp_result)
        if (proof is None or proof._owner is not self._owner or proof.operation != name or not proof._challenge._binding_open or
                proof._fingerprint != _fingerprint(arguments, visible)):
            return visible
        proof._challenge._binding_open = False
        return _VerifiedMCPResult(visible, proof, name, context)

    def take(self, name: str, arguments: Mapping[str, Any], result: Any,
             context: object) -> VerifiedMCPAttribution | None:
        """Consume the private proof after publication of this exact result."""
        if type(result) is not _VerifiedMCPResult or result._taken:
            return None
        proof = result._proof
        if not self.binding_matches(proof, name, arguments, result, context):
            return None
        result._taken = True
        return proof

    def binding_matches(self, proof: VerifiedMCPAttribution, name: str, arguments: Mapping[str, Any],
                        result: Any, context: object) -> bool:
        """Check the same proof and unchanged result when reauthorizing a turn."""
        return (type(result) is _VerifiedMCPResult and result._proof is proof and proof._owner is self._owner and
                result._identity() is result and result._name == proof.operation == name and result._context is context and
                proof._fingerprint == _fingerprint(arguments, result))
