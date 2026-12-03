# Bench evidence: a real two-node FIPS sale, and a replay defect it exposed

Status: **measured on hardware, 2026-12-03**. This is not a lab simulation and not a
reconstruction from source. Every value below was read from a running exit's database or
from the client's own output.

## Setup

| Part | What actually ran |
| --- | --- |
| Exit | `fips-exitd` + `fips-exit-payd` from the 0.3.0 release, on `x280`, isolated state in `~/runs/fips-exit-host`, control socket `run/control.sock` |
| Mesh | Host is a live FIPS node (`fips0`, `fd36:3c0f:d6f:8029:ea50:958b:672e:bb0`); the customer is a GL.iNet GL-MT3000 (`comfast`, `fd8b:ebe:1dc8:1975:5d2c:1851:12fe:b3a6`) |
| Mint | `https://testnut.cashu.space` (cdk-mintd 0.18.1, FakeWallet) |
| Client | `fips-exit-pay` 0.3.0, cross-built `aarch64-unknown-linux-musl`, statically linked — sha256 `dcca9e801250a6e945ee4ce524f423882050ea9579ef0b4baeb00d1e8e72d975`, verified on the router before use |

## What had to be fixed first (and why it looked like a hardware fault)

The customer could not reach the exit, and the router logged
`no transport available for any of … addresses` while `ping6` silently lost 100 %.

Root cause, found in the exit's own ACL log rather than guessed:

```
WARN fips::node::acl: Rejected peer by ACL npub=npub158n0…yrzk
     transport_id=transport:2 remote_addr=192.168.63.1:36678
     context=inbound_handshake decision=denylist match
```

`/etc/fips/peers.deny` on the host contains `ALL` (strict allowlist), and the router's npub was
**not** in `/etc/fips/peers.allow`. Adding it (backup kept) produced
`Peer promoted to active peer=npub158n0…yrzk`, then `ping6` 3/3, 0 % loss.

Two lessons worth keeping:

- A denied peer is indistinguishable from an unreachable one at the ICMP layer. Read the ACL log.
- A host firewall rule scoped to one bench subnet (`192.168.2.0/24`) does not cover a second
  bench subnet (`192.168.63.0/24`) — both needed the UDP 2121 / TCP 8443 ports.

## The purchase

`terms`, from the router, over the mesh:

```
price: 2000 sat for a GB
packages:
  1gb    1 GB    30 days    20 sat
paid with: a Cashu token (--token-file); …
  tokens of https://testnut.cashu.space
this node (fd8b:ebe:1dc8:1975:5d2c:1851:12fe:b3a6): in no package here
```

Buy #1, paying with a 20-sat testnut token:

```
paid: 20 sat arrived, after the mint's fee of 1 sat
package p3bd9eb99d8946f29
  live: 1 GB left, until 2027-01-02 18:41 UTC
  in it: fd8b:ebe:1dc8:1975:5d2c:1851:12fe:b3a6
  this node is in it
```

Exit-side database (not the client's self-report):

```
orders:  1
ORDER ('of0389c90855df716', 'fd8b:ebe:1dc8:1975:5d2c:1851:12fe:b3a6',
       '1gb', 1000000000, 20, 1, 20, 1796323317, 'p3bd9eb99d8946f29')
   id, buyer, offer, bytes, sat, fee, paid_sat, settled, package
packages: 1     members: 1
```

So the settlement half — router, exit, compatible mint, first-token purchase, settled before access —
**is proven on real hardware**. The traffic half is not; see the counters further down, which
qualify this sentence rather than contradict it.

**Corroborated by a third, independent source: the exit daemon's own startup and settlement log.**
It reported `0 package(s) kept` at start, then, on its own initiative:

```
fips-exit-payd: https://testnut.cashu.space: reached, tokens of this mint are taken
fips-exit-payd: order of0389c90855df716: 20 sat arrived at https://testnut.cashu.space;
                it is package p3bd9eb99d8946f29
fips-exit-payd: p3bd9eb99d8946f29 put: 1 member(s), 1000000000 bytes left
fips-exit-payd: order o47472a59ab0e22dc: 20 sat arrived at https://testnut.cashu.space;
                it is package p927df126cf48dd31
fips-exit-payd: p927df126cf48dd31 put: 1 member(s), 1000000000 bytes left
```

Two orders, two packages, each with one member — and **no third settlement line** after the replay,
which is the daemon agreeing with the database that the replay granted no credit.

## What was NOT proven: no customer traffic crossed the path

The exit daemon's final counters are unambiguous, and they qualify everything above:

```
fips-exitd: fips0 ⇄ fipsexitl0 as fd36:3c0f:d6f:8029:ea50:958b:672e:bb0, 0 client(s)
fips-exitd: packets to internet 0, to clients 0, refused 0,
            out of bytes or time 0, unrouted 5   (then 6, 7, 8 …)
```

**Zero clients, zero packets to the internet, zero packets to clients, zero refused.** The
`unrouted` counter climbing by one per interval is the exit reporting that it had nothing to
carry, not that it carried something badly.

So the integration gate is **half satisfied**:

- ✅ router, exit, compatible mint, first-token purchase, settlement before access
- ❌ **customer traffic through the selected path**
- ❌ cutoff when delivery or entitlement fails

The reason is mechanical, not mysterious: `fips-exit-client` was never started on the router.
The package exists there (`1 GB left`, `this node is in it`) and the customer was granted
entitlement — but entitlement is permission, not a tunnel. With no client daemon there was no TUN
on the customer side, so nothing was ever routed into `fipsexitl0`, and the exit correctly
reported that it carried nothing.

This is exactly the distinction the roadmap draws: a successful purchase is not a tested path.
Recording the sale as a pass without these counters would have been the false green.

## Why the traffic half could not be run: the client's prerequisites are absent on this router

An attempt was made to satisfy the missing half directly, and it stopped at a hard prerequisite
rather than at a misconfiguration:

```
fips-exit-client: /tmp/cfg/client.conf: MODE=network: not yet;
                  it comes with a later phase (docs/client.md)
```

So 0.3.0 offers only `MODE=apps`. That mode needs a network namespace:

```
fips-exit-client: ip netns add fips-exit: BusyBox v1.37.0 … multi-call binary.
Usage: ip [OPTIONS] address|route|link|neigh|rule [ARGS]
```

`/sbin/ip` on this router is a symlink to BusyBox, which has no `netns` applet; `ip-full` is not
installed, and the package indexes were not reachable from the router to install it:

```
apk info | grep -c ip-full          → 0
APKINDEX.tar.gz: No such file or directory   (base, packages, and target indexes)
```

`unshare` is absent too, and `/var/run/netns` does not exist. So on this device:

- `MODE=network` — **does not exist yet** in 0.3.0.
- `MODE=apps` — **cannot start** without `ip-full` (or any `ip netns` capable tool).

That is a deployment prerequisite, not a defect in our Go code, and not evidence that the exit is
broken. It is also the single most useful thing this bench run produced for the roadmap: **the
integration gate needs a customer device whose userland can create a namespace**, or a client
release with whole-network mode. Enumerating that requirement is cheaper than discovering it again.

## Restart: the exit's state survives, and it re-reads the replay's damage

Stopping and restarting `fips-exit-payd` (not the first run — this is the daemon coming back on its
existing state) printed:

```
fips-exit-payd: 2 package(s) kept in …/state
fips-exit-payd: p927df126cf48dd31 put: 1 member(s), 1000000000 bytes left
fips-exit-payd: p3bd9eb99d8946f29 put: 0 member(s), 1000000000 bytes left
fips-exit-payd: https://testnut.cashu.space: reached, tokens of this mint are taken
```

Two things worth recording:

**Durability is real.** Both packages, their byte allowances and their membership were restored
from disk without re-minting, re-redeeming or re-crediting. The database confirms it independently:
2 orders, 2 packages, and `members` holds exactly one row
(`fd8b:ebe:…b3a6 → p927df126cf48dd31`).

**The replay's damage is durable too.** `p3bd9eb99d8946f29` now reports **0 members** on a fresh
start — the original payer was removed earlier by the replay of the *other* package's token, and the
loss persisted across the restart. So the defect recorded above is not a transient in-memory
artefact that a restart would repair.

Also noted honestly: the daemon logged `the daemon's accounts cannot be kept: …/run/control.sock:
Connection refused`. That is expected here — `fips-exitd` had already been stopped, so the payment
daemon could not push byte usage to it. It is a shutdown-ordering artefact of this bench teardown,
not a settlement failure, and it did not disturb the stored state.

## Two behaviours confirmed by accident, both correct

**A token worth more than the price is refused, not short-changed.** A 25-sat token against a
20-sat package:

```
fips-exit-pay: The token is worth 25 sat after its mint's fee, and the price is 20 sat:
what is over is not given back, so one that is worth this much more is not taken.
The token was not touched. (too-much)
```

That is the whole/unspent rule from the roadmap, enforced by the exit rather than by our client.

**A second, distinct purchase creates a separate package** and keeps the first package's key:

```
paid: 20 sat arrived, after the mint's fee of 1 sat
package p927df126cf48dd31
fips-exit-pay: package p927df126cf48dd31 is the one used here from now on.
The key of p3bd9eb99d8946f29 is kept still: --package p3bd9eb99d8946f29
```

## The defect: replaying a spent token rotates the package key

Replaying the *same* token a third time:

```
paid: 20 sat arrived, after the mint's fee of 1 sat (this token bought it before)
package p927df126cf48dd31
its key: 8f8593f40888761027056b4fb21cc8950815a1b9bf953e8e221e80ea0a36ccb0
```

Good: no new order was created and no second credit was granted — the database still holds
exactly two orders for two genuine purchases, and the reply names the *original* package.

Bad, and this is the finding: the reply hands out a **new key**, and that key works. Verified by
using it directly against the exit:

```
FIPS_EXIT_KEY=8f8593f4…e80ea0a36ccb0 fips-exit-pay package <exit> --port 3001
package p927df126cf48dd31
  live: 1 GB left, until 2027-01-02 18:42 UTC
  this node is in it
```

And the consequence, using the **first** purchase's original key afterwards:

```
FIPS_EXIT_KEY=242679b85009293401953a66aa6140f7fc14f5d8924437d26f12ac5a14724265 …
package p3bd9eb99d8946f29
  live: 1 GB left, until 2027-01-02 18:41 UTC
  nobody is in it
  this node is not in it: `join` puts it in
```

The payer of the first package was removed from it by a replay of the *second* purchase's token.

### Why this matters for our side

- A Cashu token is a bearer instrument. Anyone who observes it — a proxy, a log, a failed
  delivery — can replay it and obtain administrative control of the buyer's package, including
  the power to remove the buyer.
- It confirms, from hardware rather than from source reading, why `MintSettlement` in
  `fipspurchase` must not treat an exit's reply as authenticated purchase attribution. The reply
  is honest about *money* and still hands out an authority it should not.
- The safe direction is the one `NATIVE-RECONCILIATION.md` proposes: a read-only lookup by proof-set
  identity with no key rotation, or a signed versioned binding. Rotating a key as a side effect of
  a retry is exactly the class the trusted-transport adapter must refuse to perform.

### What I did not do

No patch to `fr34aky/fips-exit` or `fips2go` — those repositories are read-only for this team. This
note is the report; the reproduction is four commands and a token.

## Reproducing

1. Run the exit with `ACCESS=paid`, `MINTS="https://testnut.cashu.space"`,
   `PACKAGES="1gb:1GB:20:30"`.
2. Mint a 20-sat testnut token; `fips-exit-pay buy <exit> 1gb --token-file -`.
3. Buy again with a *second* token to create a second package.
4. Replay the second token a third time and read the key it returns.
5. Call `fips-exit-pay package <exit>` twice: once with that key, once with the first package's key.

## Cleanup performed

Exit and payment daemons stopped; temporary router `/tmp` state and the throwaway token helper
removed; the extra bench-subnet firewall rule deleted; the added `peers.allow` line kept
deliberately (it is the correct fleet membership) with a timestamped backup beside it.
