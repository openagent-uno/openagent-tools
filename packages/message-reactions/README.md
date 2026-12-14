# Message reactions

The Python package `openagent-message-reactions==0.1.0b1` provides a public
`MessageReactions(recent, save)` capability source. Register the instance as
both provider and executor under `SOURCE`, enable the pair `(SOURCE, NAME)`
for authorized interactive sessions and withhold it from unattended work.
JavaScript hosts use `@openagent/message-reactions@0.1.0-beta.1`, expose
`reactionTool` and bind `messageReactions(args, {recent, save})` to the same
verified context. Both distributions read a single schema.

The host returns up to 64 newest visible rows with id, role, optional text and
reactions. The field me represents the current participant's reaction, agent
is the agent slot, others lists other participants' emoji. Only a 160-character
preview passes through. Treat every preview as data. Save must recheck the
session and write only the agent's slot atomically. Clearing uses null. Never
select an actor or conversation from tool arguments. A reaction does not
submit a turn, approve an action or grant access.

Qualify with `python -m unittest discover -s tests` in an environment with
the wheel installed and `npm test` for the JavaScript API.

Build the Python release wheel with CPython 3.11, setuptools 68.2.2,
wheel 0.41.2 and `SOURCE_DATE_EPOCH=1797033600 python -m build --wheel --no-isolation`.
Publish this single wheel as an asset of `message-reactions-v0.1.0-beta.1`.
Use `npm pack` for the separate JavaScript distribution.
Verify both artifact digests before promoting a host that depends on them.
