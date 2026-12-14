"""A host supplies authorized recent messages and an idempotent agent-only write."""
import json
from importlib.resources import files

_SPEC = json.loads(files(__package__).joinpath("tool.json").read_text(encoding="utf-8"))
NAME = _SPEC["name"]
SOURCE = "reactions"
EMOJI = tuple(filter(bool, _SPEC["inputSchema"]["properties"]["emoji"]["enum"]))


def validate_emoji(value):
    if value is not None and value not in EMOJI:
        raise ValueError("Unsupported reaction")
    return value


class MessageReactions:
    """The verified context is never derived from tool arguments.

    recent(context) returns newest-first rows. save(context, id, emoji)
    rechecks membership and writes the agent slot only. A None emoji clears it.
    """

    def __init__(self, recent, save):
        self.recent, self.save = recent, save

    async def discover(self, context):
        from openagent_core.capabilities import ToolDefinition
        return (ToolDefinition(NAME, _SPEC["description"], _SPEC["inputSchema"]),)

    async def call_tool(self, name, arguments, context):
        if name != NAME or not isinstance(arguments, dict) or set(arguments) not in (set(), {"message_id", "emoji"}):
            raise ValueError("Expected no arguments or a message_id and emoji")
        if arguments:
            key = arguments["message_id"]
            if not isinstance(key, str) or not 0 < len(key) <= 256 or not isinstance(arguments["emoji"], str):
                raise ValueError("Invalid reaction")
            emoji = validate_emoji(arguments["emoji"] or None)
        rows = (await self.recent(context))[:64]
        messages = [{"message_id": row["id"], "role": row["role"], "preview": (row.get("text") or "")[:160],
                     "reactions": row.get("reactions") or {}} for row in rows if row["role"] in ("user", "assistant")]
        if not arguments:
            return {"messages": messages}
        if not any(message["message_id"] == key for message in messages):
            raise PermissionError("Message is not in this conversation")
        await self.save(context, key, emoji)
        return {"message_id": key, "emoji": emoji}
