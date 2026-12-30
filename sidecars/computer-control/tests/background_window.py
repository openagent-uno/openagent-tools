#!/usr/bin/env python3
"""Check background control on an owned window (macOS, local, standard library only).

    xcrun swiftc -O tests/fixtures/background_window_fixture.swift -o target/background-window-fixture
    cargo build
    python3 tests/background_window.py target/debug/openagent-computer-control target/background-window-fixture

It operates only on the windows of the fixture it starts. The fixture never
activates, no global mouse or keyboard event is sent and no permission is
requested: without Accessibility access the helper refuses and the check stops.
"""
import json
import os
import subprocess
import sys
import tempfile
import time


class Helper:
    def __init__(self, binary):
        self.process = subprocess.Popen([binary, "--desktop-stdio"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
        self.number = 0

    def __call__(self, action, **arguments):
        self.number += 1
        self.process.stdin.write(json.dumps({"id": str(self.number), "action": action, **arguments}) + "\n")
        self.process.stdin.flush()
        return json.loads(self.process.stdout.readline())


class Mcp:
    """The same binary as an MCP server."""

    def __init__(self, binary):
        self.process = subprocess.Popen([binary], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
        self.number = 0
        self.request("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "check", "version": "1"}})
        self.process.stdin.write(json.dumps({"jsonrpc": "2.0", "method": "notifications/initialized"}) + "\n")

    def request(self, method, params):
        self.number += 1
        self.process.stdin.write(json.dumps({"jsonrpc": "2.0", "id": self.number, "method": method, "params": params}) + "\n")
        self.process.stdin.flush()
        while True:
            answer = json.loads(self.process.stdout.readline())
            if answer.get("id") == self.number:
                return answer["result"]

    def __call__(self, tool, **arguments):
        result = self.request("tools/call", {"name": tool, "arguments": arguments})
        text = result["content"][0]["text"]
        return json.loads(text) if text.startswith("{") else {"error": text}


class Fixture:
    def __init__(self, binary, directory):
        self.state_path = os.path.join(directory, "state.json")
        self.control_path = os.path.join(directory, "control")
        open(self.control_path, "w").close()
        self.commands = 0
        self.title = f"Owned Background Window {os.getpid()}"
        environment = {**os.environ, "OA_FIXTURE_TWIN": "1"}
        self.process = subprocess.Popen([binary, self.title, self.state_path, self.control_path], env=environment)
        for _ in range(100):
            if os.path.exists(self.state_path):
                break
            time.sleep(0.05)
        time.sleep(0.4)

    @property
    def state(self):
        time.sleep(0.12)
        with open(self.state_path) as file:
            return json.load(file)

    def until(self, condition):
        """Events posted to a process arrive a moment later."""
        for _ in range(20):
            if condition(self.state):
                return True
        return False

    def control(self, command):
        with open(self.control_path, "w") as file:
            self.commands += 1
            file.write(f"{self.commands} {command}")
        time.sleep(0.3)


failures = []


def check(name, passed, detail=""):
    print(("ok    " if passed else "FAIL  ") + name + (f"  [{detail}]" if detail or not passed else ""))
    if not passed:
        failures.append(name)


def main():
    helper = Helper(sys.argv[1])
    with tempfile.TemporaryDirectory() as directory:
        fixture = Fixture(sys.argv[2], directory)
        try:
            run(helper, fixture)
        finally:
            fixture.process.kill()
            fixture.process.wait()
            helper.process.stdin.close()
            helper.process.wait(timeout=5)
    with tempfile.TemporaryDirectory() as directory:
        fixture, mcp = Fixture(sys.argv[2], directory), Mcp(sys.argv[1])
        try:
            run_snapshots(mcp, fixture)
        finally:
            fixture.process.kill()
            fixture.process.wait()
            mcp.process.stdin.close()
            mcp.process.wait(timeout=5)
    print(f"{len(failures)} failed")
    return 1 if failures else 0


def run(helper, fixture):
    window, pid = fixture.state["window"], fixture.state["pid"]
    assert pid == fixture.process.pid

    def observe(**arguments):
        return helper("observe", window_id=window, pid=pid, **arguments)

    def act(*steps, target=window, **arguments):
        return helper("act", window_id=target, pid=pid, steps=list(steps), **arguments)

    def element(text, target=window):
        found = helper("observe", window_id=target, pid=pid, query=text)["result"]
        lines = [line for line in found["text"].splitlines() if line.split(" ", 1)[0].isdigit()]
        assert lines, f"{text}: {found}"
        return int(lines[0].split(" ", 1)[0])

    def step(answer, index=0):
        return answer["result"]["steps"][index] if answer["ok"] else answer

    listed = helper("observe", pid=pid, query=fixture.title)
    check("both owned windows are listed", listed["ok"] and {row["window_id"] for row in listed["result"]["windows"]} == {window, fixture.state["twin"]})
    check("conditions are true or false, not numbers", all(row["front"] is False and row["on_screen"] is True for row in listed["result"]["windows"]))
    first = observe()
    if first.get("code") == "accessibility_permission_required":
        print("skipped: " + first["error"])
        return
    check("identical windows are refused", first.get("code") == "window_ambiguous")
    refused = act({"action": "key", "key": "tab"})
    check("ambiguous targets receive no input", refused.get("code") == "window_ambiguous" and not fixture.state["keys"])
    fixture.control("decorate")
    first = observe()
    check("same-frame windows with different decorated AX titles", first.get("ok") and "field Recipient" in first["result"]["text"] and "Twin field" not in first["result"]["text"], first.get("code", ""))
    fixture.control("move")
    started = time.time()
    first = observe()
    elapsed = (time.time() - started) * 1000
    text = first["result"]["text"]
    print("--- outline"); print(text); print("---")
    check("outline is small", len(text) < 1600, f"{len(text)} characters, whole answer {len(json.dumps(first))}, {elapsed:.0f} ms")
    check("the password is not shown", "secret-must-not-appear" not in json.dumps(first))
    check("rows out of view are only counted", "more outside view" in text and "Row 300" not in text)

    answer = act({"action": "set_value", "element": element("field Recipient"), "value": "ann@example.test"}, {"action": "press", "element": element("button Apply")})
    check("set a field and press a button in one call", answer["result"]["ok"] and fixture.state["field"] == "ann@example.test" and fixture.state["clicks"] == 1, json.dumps(answer["result"]))
    long = "Text longer than one keyboard event can carry on every version 🌞 – è fine."
    answer = act({"action": "type", "element": element("textarea Notes"), "text": long})
    check("type inserts complete text", long in fixture.state["notes"], json.dumps(step(answer)))
    answer = act({"action": "select_text", "element": element("field Recipient")}, {"action": "type", "text": long})
    check("typing without an element reaches the focused field", fixture.until(lambda state: state["field"] == long), json.dumps(answer["result"]["steps"]) + repr(fixture.state["field"]))
    answer = act({"action": "focus", "element": element("field Recipient")}, {"action": "key", "key": "tab"})
    check("a key moves the focus inside the window", answer["result"]["ok"] and fixture.state["keys"][-1].startswith("48:"), json.dumps(answer["result"]["changes"]))
    act({"action": "focus", "element": element("field Recipient")})
    started = time.time()
    answer = act({"action": "key", "key": "cmd+k"})
    print(f"      one step with its report: {(time.time() - started) * 1000:.0f} ms, {len(json.dumps(answer))} characters")
    check("a menu shortcut runs", fixture.state["menu"] == 1, json.dumps(step(answer)))
    answer = act({"action": "menu", "path": ["Fixture", "Count"]})
    check("a menu command runs", fixture.state["menu"] == 2, json.dumps(step(answer)))
    answer = act({"action": "set_value", "element": element("check box"), "value": "on"}, {"action": "set_value", "element": element("slider"), "value": "42"})
    check("checkbox and slider", fixture.state["checked"] and fixture.state["slider"] == 42, json.dumps(answer["result"]["steps"]))
    answer = act({"action": "select", "element": element("row Row 3")})
    check("select a row", fixture.state["selected_row"] == 3, json.dumps(step(answer)))
    answer = act({"action": "scroll", "element": element("table Files"), "direction": "down", "pixels": 400})
    check("scroll by the distance asked for", abs(fixture.state["table_y"] - 400) < 12, f"{fixture.state['table_y']} " + json.dumps(step(answer)))
    answer = act({"action": "click", "element": element("Canvas")})
    check("click reaches a view without actions", fixture.until(lambda state: len(state["surface_clicks"]) == 1), json.dumps(step(answer)) + str(fixture.state["surface_clicks"]))
    answer = act({"action": "click", "at": [350, 350], "button": "right"}, {"action": "drag", "at": [330, 330], "to": [430, 400]})
    check("right click and drag reach the view", fixture.until(lambda state: state["surface_right"] == 1 and state["surface_drags"] >= 2), f"{fixture.state['surface_right']} {fixture.state['surface_drags']}")
    answer = act({"action": "press", "element": element("button Later")}, {"action": "wait", "text": "Saved", "timeout_ms": 3000})
    check("wait for a text", answer["result"]["ok"] and fixture.state["status"] == "Saved", json.dumps(answer["result"]["steps"]))
    before = observe()["result"]["observation"]
    act({"action": "press", "element": element("button Apply")}, after="none")
    changed = observe(since=before)["result"]
    check("only differences come back", 0 < len(changed["changes"]) < 200, repr(changed["changes"]))

    check("a disabled button is refused", step(act({"action": "press", "element": element("Unavailable")})).get("code") == "element_disabled")
    check("a password is refused", step(act({"action": "set_value", "element": element("password"), "value": "x"})).get("code") == "secure_field")
    password = {"action": "focus", "element": element("password")}
    typed = act(password, {"action": "type", "text": "x"})
    pressed = act({"action": "key", "key": "x"})
    check("text never goes into a focused password field", step(typed, 1).get("code") == "secure_field" and step(pressed).get("code") == "secure_field" and fixture.state["password_length"] == len("secret-must-not-appear"), json.dumps(step(typed, 1)))
    count = fixture.state["menu"]
    shortcut = step(act({"action": "key", "key": "cmd+k"}))
    command = step(act({"action": "menu", "path": ["Fixture", "Count"]}))
    check("secure fields refuse shortcuts and menu commands", shortcut.get("code") == command.get("code") == "secure_field" and fixture.state["menu"] == count)
    check("Tab can leave a password field", step(act({"action": "key", "key": "tab"})).get("ok") is True)
    act({"action": "focus", "element": element("field Recipient")})
    keys = len(fixture.state["keys"])
    check("an unknown key sends nothing", act({"action": "key", "key": "insert"}).get("code") == "invalid_key" and len(fixture.state["keys"]) == keys)
    recipient = element("field Recipient")
    observe()
    fixture.control("external-edit")
    answer = step(act({"action": "set_value", "element": recipient, "value": "x"}))
    check("someone else's edit is not overwritten", answer.get("code") == "element_changed" and fixture.state["field"] == "typed by someone else", json.dumps(answer))

    twin = fixture.state["twin"]
    answer = act({"action": "press", "element": element("button Twin", twin)}, {"action": "type", "element": element("Twin field", twin), "text": "twin"}, target=twin)
    check("a second window of the same application receives its own actions", fixture.state["twin_clicks"] == 1 and fixture.state["twin_field"] == "twin", json.dumps(answer["result"]["steps"]))
    answer = step(act({"action": "key", "key": "tab"}, target=twin))
    check("keys never go to the other window", answer.get("code") == "needs_foreground" and answer.get("sent") == "no", json.dumps(answer))
    apply = element("button Apply")
    origin = fixture.state["origin"]
    fixture.control("move")
    clicks = fixture.state["clicks"]
    answer = act({"action": "press", "element": apply})
    check("numbers survive a move and a new title", fixture.state["origin"] != origin and fixture.state["clicks"] == clicks + 1, json.dumps(step(answer)))
    picture = observe(image=True)["result"]
    check("picture of a covered window", "image" in picture or "image_error" in picture, picture.get("image_error") or f"{picture['image_size']} scale {picture['points_per_pixel']}")
    fixture.control("block")
    answer = observe()
    check("a blocked application is reported, not waited for", not answer["ok"] and answer.get("code") == "app_not_responding", json.dumps(answer)[:200])
    time.sleep(2)
    check("the window never became active", fixture.state["activations"] == 0 and not fixture.state["active"])
    fixture.process.kill()
    fixture.process.wait()
    check("a closed window is reported", observe().get("code") == "window_not_found")


def run_snapshots(mcp, fixture):
    """The single-use snapshot tools also work behind other windows."""
    fixture.control("move")  # the two owned windows must differ for these tools
    window, pid = fixture.state["window"], fixture.state["pid"]

    def snapshot():
        for _ in range(3):
            value = mcp("computer_accessibility_snapshot", window_id=window, pid=pid)
            if "elements" in value:
                return value
        raise AssertionError(value)

    def find(value, role, title=None):
        return next(row["element_id"] for row in value["elements"] if row["state"]["role"] == role and (title is None or title in (row["state"]["title"], row["state"]["description"])))

    first = mcp("computer_observe", window_id=window, pid=pid)
    if first.get("code") == "accessibility_permission_required":
        print("skipped: " + first["message"])
        return
    check("observe over MCP", first["ok"] and "button Apply" in first["text"])
    value = snapshot()
    print(f"      snapshot of the same window: {len(json.dumps(value))} characters, outline {len(first['text'])}")
    result = mcp("computer_accessibility_action", snapshot_id=value["snapshot_id"], element_id=find(value, "AXButton", "Apply"), action="press")
    check("snapshot press reports its route", result.get("route") == "accessibility" and fixture.state["clicks"] == 1, json.dumps(result))
    value = snapshot()
    origin = fixture.state["origin"]
    fixture.control("move")
    result = mcp("computer_accessibility_action", snapshot_id=value["snapshot_id"], element_id=find(value, "AXButton", "Apply"), action="press")
    check("a snapshot survives a moved window", fixture.state["origin"] != origin and result.get("ok") is True and fixture.state["clicks"] == 2, json.dumps(result))
    value = snapshot()
    result = mcp("computer_select_text", snapshot_id=value["snapshot_id"], element_id=find(value, "AXTextField", "Recipient"), selection={"text": "first"})
    check("select text without the foreground", result.get("ok") is True, json.dumps(result))
    text = "Longer than twenty units, sent to a window behind others."
    result = mcp("computer_window_input", snapshot_id=snapshot()["snapshot_id"], input={"action": "type", "text": text})
    check("window typing without the foreground", fixture.until(lambda state: state["field"] == text) and result.get("route") == "process_event", json.dumps(result) + repr(fixture.state["field"]))
    result = mcp("computer_window_input", snapshot_id=snapshot()["snapshot_id"], input={"action": "key", "key": "backspace"})
    check("window key without the foreground", fixture.until(lambda state: state["field"] == text[:-1]), json.dumps(result))
    result = mcp("computer_window_input", snapshot_id=snapshot()["snapshot_id"], input={"action": "key", "key": "insert"})
    check("an unknown window key is refused by name", "invalid_key" in result.get("error", "") and "nothing was sent" in result["error"], json.dumps(result))
    result = mcp("computer_window_input", snapshot_id=snapshot()["snapshot_id"], input={"action": "click", "coordinate": [400, 380]})
    check("window click without the foreground", fixture.until(lambda state: len(state["surface_clicks"]) == 1), json.dumps(result))
    result = mcp("computer_window_input", snapshot_id=snapshot()["snapshot_id"], input={"action": "scroll", "coordinate": [400, 380], "direction": "down", "amount": 120})
    check("window scroll without the foreground", fixture.until(lambda state: abs(state["surface_scroll"]) == 120), json.dumps(result) + str(fixture.state["surface_scroll"]))
    check("the window never became active", fixture.state["activations"] == 0 and not fixture.state["active"])


if __name__ == "__main__":
    sys.exit(main())
