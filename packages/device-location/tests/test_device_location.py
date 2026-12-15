from time import time_ns
import unittest
from unittest.mock import AsyncMock, patch
from openagent_device_location import DeviceLocation, LocationReading, NAME, valid_location


class Location(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.data = dict(latitude=1.234562, longitude=-10.09871, accuracy=4, capturedAt=time_ns() // 1_000_000)
        self.key = ('owner', 'chat', 'run')

    async def test_tool_requests_a_read_only_when_called(self):
        read = AsyncMock(return_value=self.data)
        tool = DeviceLocation(read)
        read.assert_not_called()
        result = await tool.call_tool(NAME, {}, self.key)
        read.assert_awaited_once_with(self.key)
        self.assertEqual(result, dict(latitude=1.235, longitude=-10.099, accuracy=100,
                                      capturedAt=self.data['capturedAt'], status="available"))
        with patch('openagent_device_location._now', return_value=self.data['capturedAt']+120001):
            self.assertEqual((await tool.call_tool(NAME, {}, self.key))['status'], 'not_shared')

    async def test_rejection(self):
        tool = DeviceLocation(AsyncMock(side_effect=PermissionError))
        for args in [None, [], {'user': 'other'}, {'latitude': 0}]:
            with self.assertRaises(ValueError):
                await tool.call_tool(NAME, args, self.key)
        tool.read.assert_not_called()
        with self.assertRaises(PermissionError):
            await tool.call_tool(NAME, {}, self.key)
        for change in [dict(latitude=True), dict(longitude=181), dict(capturedAt=None), dict(accuracy=-1),
                       dict(accuracy=float('nan')), dict(extra=1)]:
            self.assertFalse(valid_location({**self.data, **change}))

    async def test_place_context_is_never_returned_without_a_valid_fix(self):
        places = {"area": "Example"}
        read = AsyncMock(side_effect=[LocationReading(self.data, places), LocationReading({}, places)])
        tool = DeviceLocation(read)
        self.assertEqual((await tool.call_tool(NAME, {}, self.key))["untrusted_place_context"], places)
        self.assertNotIn("untrusted_place_context", await tool.call_tool(NAME, {}, self.key))
