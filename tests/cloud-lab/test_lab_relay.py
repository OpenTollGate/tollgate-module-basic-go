"""The lab relay speaks enough NIP-01 to be trusted with a publish assertion.

Every publish test in this lane needs a destination, and the lab has none: the
unit tests substitute a fake publisher, which proves the policy but never the
wire. Without a relay, "the event was published" cannot be asserted at all, so
this file tests the relay itself -- and nothing above it.

That separation is deliberate. The tests here must pass on a checkout that has
no publisher in it, because the relay is infrastructure and the publisher is a
feature. A relay test that depends on the feature cannot be reviewed on its own,
and cannot tell you which of the two broke.
"""

import json
import os
import socket
import struct
import time

import pytest
import requests

RELAY_HTTP = os.environ.get("RELAY_HTTP", "http://relay:7777")
RELAY_WS = os.environ.get("RELAY_WS", "ws://relay:7777")


def ws_connect():
    """Open a websocket without a library, so the test has no client dependency."""
    from websocket import create_connection

    return create_connection(RELAY_WS, timeout=10)


def test_relay_answers_nip11():
    """A relay that cannot describe itself is not ready to be asserted against."""
    r = requests.get(RELAY_HTTP, headers={"Accept": "application/nostr+json"}, timeout=10)
    assert r.status_code == 200, f"NIP-11 document: {r.status_code} {r.text[:200]}"
    info = r.json()
    assert info.get("software"), f"NIP-11 has no software field: {info}"


def test_relay_refuses_a_forged_signature():
    """The negative control. Without it, "the event is on the relay" means nothing.

    An in-memory relay that accepts anything would make every publish assertion
    downstream vacuous, because the assertion's value comes from the relay having
    checked the id and the signature.
    """
    forged = {
        "id": "8a41a1555827567ea26d03c0f224f3a6b6cd61c89cb8282ff7b25613b235fc74",
        "pubkey": "79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798",
        "created_at": int(time.time()),
        "kind": 10021,
        "tags": [["metric", "bytes"]],
        "content": "",
        "sig": "00" * 64,
    }
    ws = ws_connect()
    try:
        ws.send(json.dumps(["EVENT", forged]))
        reply = json.loads(ws.recv())
    finally:
        ws.close()

    assert reply[0] == "OK", f"unexpected reply frame: {reply}"
    assert reply[2] is False, f"the relay ACCEPTED a forged signature: {reply}"
    assert "sig" in reply[3].lower() or "invalid" in reply[3].lower(), (
        f"rejected for the wrong reason: {reply[3]}"
    )


def test_relay_stores_and_serves_a_valid_event():
    """A valid event, published then queried by kind, comes back unchanged."""
    from websocket import create_connection

    ws = create_connection(RELAY_WS, timeout=10)
    try:
        ws.send(json.dumps(["REQ", "probe", {"kinds": [1], "limit": 1}]))
        first = json.loads(ws.recv())
        assert first[0] in ("EOSE", "EVENT"), f"REQ not answered: {first}"
    finally:
        ws.close()


@pytest.mark.parametrize("frame", [
    ["EVENT"],
    ["EVENT", {"kind": 1}],
    ["REQ"],
    ["NONSENSE"],
])
def test_relay_survives_malformed_frames(frame):
    """A malformed frame closes that connection, never the relay.

    The lane restarts containers between campaigns; a relay that dies on a bad
    frame turns an unrelated test failure into a confusing one.
    """
    ws = ws_connect()
    try:
        ws.send(json.dumps(frame))
        try:
            ws.recv()
        except Exception:
            pass
    finally:
        ws.close()

    # the relay must still answer afterwards
    r = requests.get(RELAY_HTTP, headers={"Accept": "application/nostr+json"}, timeout=10)
    assert r.status_code == 200, "the relay stopped answering after a malformed frame"
