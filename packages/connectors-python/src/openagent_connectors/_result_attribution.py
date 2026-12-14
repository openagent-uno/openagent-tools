"""Source credits for a small set of exact, admitted Central read results."""
from __future__ import annotations

from collections.abc import Awaitable, Callable, Mapping
from dataclasses import dataclass
from datetime import datetime
from hashlib import sha256
import json
import re
from typing import Any
from weakref import ReferenceType, ref

@dataclass(frozen=True, slots=True)
class _CreditSource:
    label: str
    url: str
    detail: str


_SWISS = _CreditSource(
    "Timetable data: opentransportdata.swiss, via Transport API by Opendata.ch",
    "https://opentransportdata.swiss/",
    "Selected timetable fields and UTC times by OpenAgent",
)
_AURORA = _CreditSource(
    "NOAA Space Weather Prediction Center OVATION forecast",
    "https://www.spaceweather.gov/products/aurora-30-minute-forecast",
    "OpenAgent selects a single forecast cell and preserves its published value.",
)
_CREDIT_SOURCES = {
    ("files.swiss_public_transport.connections.list", "swiss-public-transport", "swiss-public-transport"): _SWISS,
    ("files.aurora.forecast.get_cell", "aurora", "aurora"): _AURORA,
}
_UTC_TIME = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?Z")


def credit_source(catalog_id: str, operation: Mapping[str, Any]) -> _CreditSource | None:
    if operation.get("capability") != "files" or operation.get("mode") != "typed" or operation.get("risk") != "read":
        return None
    return _CREDIT_SOURCES.get((operation["name"], catalog_id, operation["provider"]))


def _parse_utc(value: object) -> datetime | None:
    if not isinstance(value, str) or not _UTC_TIME.fullmatch(value):
        return None
    try:
        return datetime.fromisoformat(value)
    except ValueError:
        return None


def _bounded_integer(data: dict[str, Any], key: str, low: int, high: int) -> bool:
    value = data.get(key)
    return type(value) is int and low <= value <= high


def _credit(source: _CreditSource, arguments: Mapping[str, Any], result: dict[str, Any]) -> dict[str, str] | None:
    data = result.get("data")
    if (result.get("provider_status") != 200 or not isinstance(data, dict) or data.get("isError", False) is not False
            or data.get("attribution") != source.label or data.get("source_url") != source.url
            or data.get("projection") != source.detail or _parse_utc(data.get("fetched_at")) is None):
        return None
    detail = source.detail
    if source is _SWISS:
        rows = data.get("connections")
        if (not isinstance(rows, list) or len(rows) > 3 or data.get("from_id") != arguments.get("from_id")
                or data.get("to_id") != arguments.get("to_id")):
            return None
    elif source is _AURORA:
        observed, forecast = data.get("observation_time"), data.get("forecast_time")
        observed_time, forecast_time = _parse_utc(observed), _parse_utc(forecast)
        if (observed_time is None or forecast_time is None or forecast_time < observed_time
                or not _bounded_integer(data, "grid_latitude", -90, 90)
                or not _bounded_integer(data, "grid_longitude", 0, 359)
                or not _bounded_integer(data, "model_value", 0, 100)):
            return None
        detail = f"{detail} Observation {observed}, forecast {forecast}."
    return {"label": source.label, "url": source.url, "detail": detail}


def _fingerprint(arguments: Mapping[str, Any], data: dict[str, Any]) -> bytes | None:
    try:
        payload = json.dumps([dict(arguments), data], sort_keys=True, separators=(",", ":"), allow_nan=False)
    except (TypeError, ValueError, RecursionError):
        return None
    return sha256(payload.encode()).digest()


@dataclass(frozen=True, slots=True)
class _ReadProof:
    owner: object
    result: ReferenceType[_CreditedRead]
    context: object
    name: str
    fingerprint: bytes
    credit: dict[str, str]
    still_authorized: Callable[[], Awaitable[bool]]


class _CreditedRead(dict[str, Any]):
    """The ordinary JSON result, with a proof that cannot enter the JSON payload."""

    __slots__ = ("_proof", "_credited", "__weakref__")

    def __init__(self, data: dict[str, Any]):
        super().__init__(data)
        self._proof: _ReadProof | None = None
        self._credited = False


def attach_credit(source: _CreditSource, result: dict[str, Any], owner: object, name: str,
                  arguments: Mapping[str, Any], context: object, still_authorized: Callable[[], Awaitable[bool]]) -> Any:
    data = result.get("data")
    credit = _credit(source, arguments, result)
    fingerprint = _fingerprint(arguments, data) if credit is not None else None
    if credit is None or fingerprint is None:
        return data
    attributed = _CreditedRead(data)
    attributed._proof = _ReadProof(owner, ref(attributed), context, name, fingerprint, credit, still_authorized)
    return attributed


def _read_proof(owner: object, name: str, arguments: Mapping[str, Any], result: Any, context: object) -> _ReadProof | None:
    if type(result) is not _CreditedRead:
        return None
    proof = result._proof
    if (proof is None or proof.owner is not owner or proof.result() is not result or proof.context is not context
            or proof.name != name or proof.fingerprint != _fingerprint(arguments, result)):
        return None
    return proof


def take_credit(owner: object, name: str, arguments: Mapping[str, Any], result: Any,
                context: object) -> tuple[dict[str, str], ...]:
    proof = _read_proof(owner, name, arguments, result, context)
    if proof is None or result._credited:
        return ()
    result._credited = True
    return (dict(proof.credit),)


async def reauthorize_credit(owner: object, name: str, arguments: Mapping[str, Any], result: Any, context: object) -> None:
    proof = _read_proof(owner, name, arguments, result, context)
    if proof is None or not result._credited or not await proof.still_authorized():
        raise PermissionError("Connector attribution no longer authorized")
