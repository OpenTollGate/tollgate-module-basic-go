#!/usr/bin/env python3
"""Prove empirically the one claim `src/postage` rests on: a real mint returns the
HTLC preimage from /v1/checkstate after a spend, and not before.

Everything else in the Go module is verifiable offline. This is not — if the mint
does not return the witness, the "claim publishes the delivery key" construction
degenerates into a promise and the design does not hold.

Run against a local Nutshell with the fake Lightning backend.
"""
from __future__ import annotations

import asyncio
import hashlib
import json
import os
import secrets
import sys

MINT = os.environ.get("MINT_URL", "http://127.0.0.1:3338")
DB = "/tmp/postage-evidence/wallet.sqlite3"


async def checkstate(ys: list[str]) -> list[dict]:
    import httpx
    async with httpx.AsyncClient(timeout=15) as c:
        r = await c.post(f"{MINT}/v1/checkstate", json={"Ys": ys})
        r.raise_for_status()
        return r.json()["states"]


async def main() -> int:
    import httpx
    from cashu.core.crypto.b_dhke import hash_to_curve
    from cashu.core.crypto.secp import PrivateKey
    from cashu.core.secret import Secret, Tags
    from cashu.wallet.wallet import Wallet

    # --- gate: does the mint advertise what the design requires? ----------
    async with httpx.AsyncClient(timeout=15) as c:
        info = (await c.get(f"{MINT}/v1/info")).json()
    nuts = info.get("nuts", {})
    have = {
        "NUT-11 P2PK": bool(nuts.get("11", {}).get("supported")),
        "NUT-14 HTLC": bool(nuts.get("14", {}).get("supported")),
        "NUT-07 checkstate": bool(nuts.get("7", {}).get("supported")),
    }
    print(f"mint: {info.get('name')} {info.get('version')}")
    for k, v in have.items():
        print(f"  {k}: {v}")
    if not all(have.values()):
        print("FAIL: mint does not advertise the required set")
        return 1

    # --- mint some ecash ---------------------------------------------------
    import shutil
    if os.path.isdir(DB):
        shutil.rmtree(DB)
    elif os.path.exists(DB):
        os.remove(DB)
    w = await Wallet.with_db(url=MINT, db=DB, name="postage-evidence")
    quote = await w.request_mint(64)
    await asyncio.sleep(1)          # FakeWallet settles on quote read
    proofs = await w.mint(64, quote.quote)
    print(f"minted {sum(p.amount for p in proofs)} sat over {len(proofs)} proofs")

    # --- build the HTLC lock ----------------------------------------------
    # The delivery key. In the real design this is random 32 bytes held by
    # nobody until the claim publishes it; here we keep it to check the result.
    k = hashlib.sha256(b"postage-evidence-delivery-key").digest()
    hashlock = hashlib.sha256(k).hexdigest()

    transporter = PrivateKey(secrets.token_bytes(32))
    transporter_pk = transporter.public_key.format(True).hex()   # 33-byte compressed

    lock = Secret(kind="HTLC", data=hashlock, tags=Tags(tags=[["pubkeys", transporter_pk]]))
    lock_str = lock.serialize()
    Y = hash_to_curve(lock_str.encode()).format(True).hex()
    print(f"lock: HTLC, data=SHA256(k)={hashlock[:16]}..., Y={Y[:16]}...")

    keep, locked = await w.swap_to_send(proofs, 64, secret_lock=lock, include_fees=True)
    locked = [p for p in locked if p.amount > 0]
    print(f"locked {sum(p.amount for p in locked)} sat over {len(locked)} proofs")
    ys = [hash_to_curve(p.secret.encode()).format(True).hex() for p in locked]

    # --- BEFORE: the reveal must not be available -------------------------
    before = await checkstate(ys)
    print("BEFORE spend -> states:", [s["state"] for s in before])
    print("BEFORE spend -> witness:", [s.get("witness") for s in before])
    if any(s["state"] == "SPENT" for s in before):
        print("FAIL: proof already spent; the before-state proves nothing")
        return 1
    if any(s.get("witness") for s in before):
        print("FAIL: witness visible before the spend — the reveal is not gated on payment")
        return 1

    # --- SPEND with the preimage (receiver pathway) -----------------------
    for p in locked:
        sig = transporter.sign_schnorr(hashlib.sha256(p.secret.encode()).digest())
        p.witness = json.dumps({"preimage": k.hex(), "signatures": [sig.hex()]})
    returned, _ = await w.swap_to_send(locked, 64, include_fees=True)
    print(f"spent; {sum(p.amount for p in returned)} sat returned in fresh proofs")

    # --- AFTER: the key must now be public -------------------------------
    after = await checkstate(ys)
    print("AFTER spend  -> states:", [s["state"] for s in after])
    witnesses = [s.get("witness") for s in after]
    print("AFTER spend  -> witness:", witnesses)

    if not any(s["state"] == "SPENT" for s in after):
        print("FAIL: proof did not flip to SPENT")
        return 1
    raw = next((wv for wv in witnesses if wv), None)
    if not raw:
        print("FAIL: mint returned no witness for a SPENT HTLC proof")
        return 1

    parsed = json.loads(raw)
    recovered = parsed.get("preimage", "")
    print(f"recovered preimage: {recovered[:16]}...  (sig entries: {len(parsed.get('signatures', []))})")

    if bytes.fromhex(recovered) != k:
        print("FAIL: recovered preimage is not the delivery key")
        return 1
    if hashlib.sha256(bytes.fromhex(recovered)).hexdigest() != hashlock:
        print("FAIL: recovered preimage does not hash to the lock's data")
        return 1

    print()
    print("PASS — the claim publishes the delivery key:")
    print("  1. no witness while UNSPENT")
    print("  2. SPENT with witness.preimage present after the spend")
    print("  3. recovered preimage == k, and SHA256(k) == the lock's Secret.data")
    return 0


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
