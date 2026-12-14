import unittest
from openagent_message_reactions import MessageReactions, NAME


class ReactionsTest(unittest.IsolatedAsyncioTestCase):
    async def test_visibility_write_boundary_and_removal(self):
        writes = []

        async def recent(scope):
            return [{"id": scope, "role": "user", "text": "x" * 500, "reactions": {"me": "❤️"}}]

        async def save(scope, message_id, emoji):
            writes.append((scope, message_id, emoji))

        tool = MessageReactions(recent, save)
        rows = await tool.call_tool(NAME, {}, "a")
        self.assertEqual(rows["messages"][0]["reactions"]["me"], "❤️")
        self.assertLessEqual(len(rows["messages"][0]["preview"]), 160)
        for invalid in ({"actor": "admin"}, {"emoji": "👍"}, {"message_id": "a"},
                        {"message_id": "a", "emoji": "not an emoji"}, {"message_id": "b", "emoji": "🙏"}):
            with self.assertRaises((ValueError, PermissionError)):
                await tool.call_tool(NAME, invalid, "a")
        self.assertFalse(writes)
        for emoji in ("👍", ""):
            await tool.call_tool(NAME, {"message_id": "a", "emoji": emoji}, "a")
        self.assertEqual(writes, [("a", "a", "👍"), ("a", "a", None)])
