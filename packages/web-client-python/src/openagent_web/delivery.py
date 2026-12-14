"""Bridge opted-in model calls to Core's verified session file publisher."""

import base64
import binascii
import hashlib
import json
import re
from urllib.parse import urlsplit

_MAX_BYTES = 10 * 1024 * 1024
_OFFICE = "application/vnd.openxmlformats-officedocument."
_OPEN_DOCUMENT = "application/vnd.oasis.opendocument."
_TYPES = {
    "application/pdf": ("pdf", b"%PDF-"),
    "image/jpeg": ("jpg", b"\xff\xd8\xff"),
    "image/png": ("png", b"\x89PNG\r\n\x1a\n"),
    "image/webp": ("webp", b"RIFF"),
    "image/gif": ("gif", b"GIF8"),
    _OFFICE + "wordprocessingml.document": ("docx", b"PK\x03\x04"),
    _OFFICE + "spreadsheetml.sheet": ("xlsx", b"PK\x03\x04"),
    _OFFICE + "presentationml.presentation": ("pptx", b"PK\x03\x04"),
    _OPEN_DOCUMENT + "text": ("odt", b"PK\x03\x04"),
    _OPEN_DOCUMENT + "spreadsheet": ("ods", b"PK\x03\x04"),
    _OPEN_DOCUMENT + "presentation": ("odp", b"PK\x03\x04"),
}
_MARKER = re.compile(r"\[(?:FILE|VOICE|VIDEO|IMAGE)\s*:", re.IGNORECASE)
_FIELDS = {"url", "title", "text", "truncated", "product", "images", "results", "elements", "state", "error"}


def _neutral(value):
    if isinstance(value, str):
        return _MARKER.sub("[untrusted media reference ", value)
    if isinstance(value, list):
        return [_neutral(item) for item in value]
    if isinstance(value, dict):
        return {_neutral(k): _neutral(v) for k, v in value.items()
                if k not in {"content", "attachment", "_meta", "resource", "blob", "data", "openagent/file-delivery",
                             "attachmentGuidance"}}
    return value


def public_result(reply):
    # The remote document is data. Only local code may create a tool envelope.
    result = {key: _neutral(value) for key, value in reply.items() if key in _FIELDS}
    attachment = reply.get("attachment")
    if isinstance(attachment, dict):
        mime = attachment.get("mimeType")
        if isinstance(mime, str) and mime in _TYPES:
            result["mediaType"] = mime
    return {**result, "untrusted": True}


async def authorize_offer(callback, context, url):
    if callback is None or not isinstance(url, str) or len(url) > 4096:
        raise PermissionError("File delivery unavailable")
    try:
        parsed = urlsplit(url)
    except ValueError as exc:
        raise PermissionError("Invalid document source") from exc
    if (parsed.scheme not in {"https", "http"} or not parsed.hostname
            or parsed.username is not None or parsed.password is not None or _MARKER.search(url)):
        raise PermissionError("Invalid document source")
    try:
        from openagent_core import artifacts
        from openagent_core.runtime import (
            current_execution_context, current_run_id, current_runtime, current_tool_call_id,
        )
    except ImportError as exc:
        raise PermissionError("File delivery requires a compatible runtime") from exc
    runtime = current_runtime()
    if (not callable(getattr(artifacts, "publish_tool_file_resources", None))
            or runtime is None or not current_run_id() or not current_tool_call_id()
            or current_execution_context() != context):
        raise PermissionError("File delivery requires a durable model call")
    service = getattr(runtime, "service", None)
    publisher = service("attachments.publisher") if callable(service) else None
    if (not callable(getattr(publisher, "publish_content", None))
            or not callable(getattr(publisher, "resolve_session_output", None))
            or await callback(context, url) is not True):
        raise PermissionError("File delivery unavailable")


def offer_file(result, attachment):
    """Offer one bounded service-validated file. Core verifies publication and owns all markers."""
    if "error" in result or not isinstance(attachment, dict) or "mediaType" not in result:
        return {**result, "attachmentAvailable": False}
    mime = result["mediaType"]
    extension, signature = _TYPES[mime]
    blob = attachment.get("data")
    if not isinstance(blob, str) or len(blob) > 4 * ((_MAX_BYTES + 2) // 3):
        return {**result, "attachmentAvailable": False}
    try:
        content = base64.b64decode(blob, validate=True)
    except (ValueError, binascii.Error):
        return {**result, "attachmentAvailable": False}
    if (len(content) > _MAX_BYTES or not content.startswith(signature)
            or (extension == "pdf" and (not re.match(rb"%PDF-\d\.\d[\r\n]", content)
                                        or not content[-1024:].rstrip().endswith(b"%%EOF")))
            or (signature == b"PK\x03\x04" and (b"PK\x05\x06" not in content[-65557:]
                                            or b"vbaProject.bin" in content))
            or (extension == "webp" and content[8:12] != b"WEBP")):
        return {**result, "attachmentAvailable": False}
    filename = attachment.get("filename")
    if not (isinstance(filename, str) and re.fullmatch(r"[a-zA-Z0-9_-][a-zA-Z0-9_.-]{0,119}", filename)
            and filename.lower().endswith("." + extension)):
        filename = "download." + extension
    # Core replaces the resource in place. Keep its receipt ahead of long excerpts.
    return {"content": [
        {"type": "resource", "resource": {
            "uri": "urn:sha256:" + hashlib.sha256(content).hexdigest(), "mimeType": mime, "blob": blob,
        }, "_meta": {"openagent/file-delivery": {"filename": filename}}},
        {"type": "text", "text": json.dumps(result, ensure_ascii=False)},
    ]}
