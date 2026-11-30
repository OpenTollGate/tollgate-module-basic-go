"""The advertisement reaches a relay, end to end.

The unit tests prove the publisher's own contract: an empty event is refused, a
zero-acceptance publish is an error rather than a log line, and PublishMany's
result stream is drained so an unreachable relay counts as zero instead of one.
None of them can prove the thing that actually matters — that the event the daemon
builds is accepted by a relay.

This test closes that seam with the lab's in-memory relay:

    gate  --publish-->  relay  --REQ-->  assertion

It needs the relay profile:

    docker compose --profile relay up -d
    docker compose run --rm client -sv test_advertisement_publish.py

Every assertion is on the relay's own copy of the event, not on the body the gate
would serve from GET / — a gate that serves a signed advertisement but never
publishes it would pass a GET-only test and fail this one.
"""

import json
import time

import pytest
import requests
import websocket  # the client image ships it for the nak-compatible tests

RELAY_HTTP = "http://relay:7777"
RELAY_WS = "ws://relay:7777"
RESELLER_URL = "http://reseller:2121/"
UPSTREAM_URL = "http://upstream:2121/"

# The advertisement kind. TIP-01.
KIND_ADVERT = 10021


def relay_events(kinds=None, limit=10):
    """Read events from the relay over NIP-01 and return them.

    A hand-rolled client rather than a library: the relay is in the lab, the
    protocol surface needed is three message types, and using the same wire
    format the publisher uses is the point of the test.
    """
    ws = websocket.create_connection(RELAY_WS, timeout=10)
    try:
        filt = {"kinds": kinds or [KIND_ADVERT], "limit": limit}
        ws.send(json.dumps(["REQ", "sub-advert", filt]))
        out = []
        deadline = time.time() + 10
        while time.time() < deadline:
            msg = json.loads(ws.recv())
            if msg[0] == "EVENT":
                out.append(msg[2])
            elif msg[0] == "EOSE":
                break
        return out
    finally:
        ws.close()


def test_relay_is_up():
    """The relay answers NIP-11, so a failure below is about publishing, not plumbing."""
    r = requests.get(RELAY_HTTP, timeout=5)
    assert r.status_code == 200
    info = r.json()
    assert info.get("software") == "relay-lab"
    assert 1 in info.get("supported_nips", [])


def test_relay_refuses_a_bad_signature():
    """A relay that accepts anything proves nothing about the gate that published.

    This is the negative control for every assertion below: if the relay took a
    forged event, "the advert is on the relay" would not mean the gate signed it.
    """
    ws = websocket.create_connection(RELAY_WS, timeout=10)
    try:
        forged = {
            "kind": KIND_ADVERT,
            "pubkey": "79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798",
            "created_at": 1796011781,
            "tags": [["step_size", "60000"]],
            "content": "",
            "sig": "00" * 64,
            "id": "8a41a1555827567ea26d03c0f224f3a6b6cd61c89cb8282ff7b25613b235fc74",
        }
        ws.send(json.dumps(["EVENT", forged]))
        msg = json.loads(ws.recv())
        assert msg[0] == "OK"
        assert msg[1] == forged["id"]
        assert msg[2] is False, "the relay accepted a forged signature"
        assert "invalid" in msg[3]
    finally:
        ws.close()


def test_gate_serves_a_signed_advert():
    """The event the gate would publish is well formed before we ask about relays.

    GET / is not the publish path, but it is built by the same function
    (CreateAdvertisementEvent), so a malformed advert here means the published one
    is malformed too.
    """
    r = requests.get(RESELLER_URL, timeout=5)
    assert r.status_code == 200
    advert = r.json()
    assert advert.get("kind") == KIND_ADVERT
    assert advert.get("sig"), "the served advertisement is unsigned"
    assert advert.get("tags"), "the served advertisement claims nothing"
    assert any(t and t[0] == "price_per_step" for t in advert["tags"])


def test_published_advert_is_on_the_relay():
    """The assertion this whole file exists for.

    The gate publishes at startup when advertisement_publish.enabled is set. If the
    relay holds a kind-10021 event authored by the gate's own pubkey, the path
    builder -> signer -> relay is proven end to end.

    If nothing is on the relay, the test FAILS rather than skips: the lane was
    started with the relay profile, so a missing event is a defect in the publish
    path and not a missing prerequisite.
    """
    # Only events authored by THIS gate count, and only recent ones: the relay is
    # in-memory but the lane is restarted repeatedly while iterating, so an event
    # from an earlier run would otherwise make this test pass no matter what the
    # current process did. That is the difference between testing "an advertisement
    # exists" and "the gate published one".
    served_early = requests.get(RESELLER_URL, timeout=5).json()
    gate_pubkey = served_early.get("pubkey")
    assert gate_pubkey, "the gate did not report a pubkey"

    fresh_after = int(time.time()) - 300  # the lane's publisher republishes every 60s
    events = [e for e in relay_events(limit=50) if e.get("pubkey") == gate_pubkey]
    fresh = [e for e in events if int(e.get("created_at") or 0) >= fresh_after]

    assert fresh, (
        f"the relay holds no advertisement from this gate published in the last 300s "
        f"(gate pubkey {gate_pubkey}, {len(events)} event(s) from this gate in total). "
        "Either advertisement_publish.enabled is off, or the publisher never reached "
        "the relay, or its created_at is 0 so freshness cannot be established"
    )

    served = served_early
    published = fresh[0]
    assert published.get("sig"), "the relay holds an unsigned advertisement"
    assert published.get("tags"), "the relay holds an advertisement that claims nothing"

    # And what it claims must be what the gate says it sells.
    served_prices = [t for t in served["tags"] if t and t[0] == "price_per_step"]
    published_prices = [t for t in published["tags"] if t and t[0] == "price_per_step"]
    assert published_prices == served_prices, (
        "the relay's copy of the advertisement disagrees with the one the gate "
        f"serves: relay={published_prices} served={served_prices}"
    )
