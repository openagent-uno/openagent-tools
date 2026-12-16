# Device location

Publish get_current_location with no arguments on private, interactive turns.
The Python DeviceLocation(read) and JavaScript deviceLocation(args, {read})
implement the same definition and output contract. Invoke the host reader only
on tool execution. Verify the actor, private audience, live turn and current
permissions before requesting the reading and after awaiting it. A missing
reading returns not_shared. The model can ask for an area instead.

Version 0.1.0 beta 2 describes the lifetime of evidence in the shared
tool definition. A follow-up about the current place needs a new invocation
even if the preceding turn already named a city. An authorized interactive
host can use `openagent_device_location.DESCRIPTION` or
`locationTool.description` to include the same instructions in the model
context. This is model guidance, not a request for a sensor sample.
A refusal or a missing result leaves the current location unknown. When a
user supplies an area for a search, there is no need to read the device.

LocationRequests provides a process-local broker for HTTP or event adapters.
Use a verified string tuple containing the principal, session and fresh run ID.
The tool awaits request(key). Only the initiating client may see pending(key),
which exposes a random requestId and expiresAt (Unix milliseconds). Send a
foreground reading back through respond(key, requestId, position), or null
for denial. Reject other accounts, hidden clients, expired challenges and
replays. Cancel pending requests on termination. Route both sides to the same
broker. Lost state fails closed. A request waits at most 25 seconds. Repeated
calls with the same turn key within 120 seconds share the same answer or
refusal. Two turns in the same session use different keys.

The device supplies latitude and longitude, accuracy in metres and capturedAt
in Unix milliseconds. Both runtimes reject malformed readings, future skew over
15 seconds and samples older than 120 seconds. They limit coordinates to three
decimals and report accuracy no better than 100 metres. These hints cannot prove
presence. Keep readings out of submitted messages, profiles, diagnostics and
delivery queues. Tool outputs may remain in normal conversation history.
Never poll the device in the background or infer location from IP or history.

Check both implementations with npm test and python -m unittest discover -s tests.
