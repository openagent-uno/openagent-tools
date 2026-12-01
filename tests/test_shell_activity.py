from __future__ import annotations

import sys

import pytest

from openagent_shell.server import ShellServer
from openagent_tool_protocol.context import current_principal


@pytest.mark.asyncio
async def test_activity_counts_running_background_shells_only(tmp_path) -> None:
    server = ShellServer(cwd=tmp_path)
    token = current_principal.set("alice")
    try:
        assert await server.activity() == {"kept": 0, "kind": "background_shell"}
        foreground = await server.call("shell_exec", {"command": f'"{sys.executable}" -c "print(1)"'})
        assert not foreground.is_error
        assert (await server.activity())["kept"] == 0
        started = await server.call(
            "shell_exec",
            {"command": f'"{sys.executable}" -c "import time; time.sleep(30)"', "run_in_background": True},
        )
        assert not started.is_error
        assert await server.activity() == {"kept": 1, "kind": "background_shell"}
        shell_id = started.structured_content["shell_id"]
        killed = await server.call("shell_kill", {"shell_id": shell_id})
        assert not killed.is_error
        assert (await server.activity())["kept"] == 0
    finally:
        current_principal.reset(token)
        await server.close()
