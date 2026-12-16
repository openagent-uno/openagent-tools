"""One foreground reading requested by an authorized tool call."""

from dataclasses import dataclass
import json
import math
import time
from importlib.resources import files

_SPEC = json.loads(files(__package__).joinpath("tool.json").read_text(encoding="utf-8"))
NAME = _SPEC["name"]
DESCRIPTION = _SPEC["description"]
SOURCE = "device_location"
_KEYS = {"latitude", "longitude", "accuracy", "capturedAt"}
_MAX_AGE = 120_000


def _now():
    return time.time_ns() // 1_000_000


def valid_location(value):
    if type(value) is not dict or value.keys() != _KEYS:
        return False
    for k, lo, hi in (("latitude", -90, 90), ("longitude", -180, 180), ("accuracy", 0, 100000)):
        if type(value[k]) not in (int, float) or not lo <= value[k] <= hi:
            return False
    stamp = value["capturedAt"]
    return type(stamp) is int and -15_000 <= _now() - stamp <= _MAX_AGE


def _approximate(value):
    def degrees(x):
        return math.floor(x * 1000 + 0.5) / 1000
    return {"latitude": degrees(value["latitude"]), "longitude": degrees(value["longitude"]),
            "accuracy": max(100, math.ceil(value["accuracy"])), "capturedAt": value["capturedAt"]}


@dataclass(frozen=True)
class LocationReading:
    """Optional host-validated local place data from the same foreground fix.

    place_context is untrusted data for the model, never tool instructions.
    The host must whitelist its fields and avoid adding precise coordinates.
    """
    point: dict
    place_context: dict


class DeviceLocation:
    """The host callback must check identity, session, run and current authorization."""

    def __init__(self, read):
        self.read = read

    async def discover(self, context):
        from openagent_core.capabilities import ToolDefinition
        return (ToolDefinition(NAME, DESCRIPTION, _SPEC["inputSchema"]),)

    async def call_tool(self, name, arguments, context):
        if name != NAME or type(arguments) is not dict or arguments:
            raise ValueError("Expected no arguments")
        sample = await self.read(context)
        extra = None
        if isinstance(sample, LocationReading):
            extra, sample = sample.place_context, sample.point
        if not valid_location(sample):
            return {"status": "not_shared", "message": "Device location is unavailable. Ask the user for a city or area."}
        result = {"status": "available", **_approximate(sample)}
        if isinstance(extra, dict) and extra:
            result["untrusted_place_context"] = extra
        return result
