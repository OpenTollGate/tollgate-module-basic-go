# Phone as exit — feasibility and the smallest prototype worth building

Status: **investigation and scope only. Nothing here is built, and no delivery
date is implied.** Upstream changes to `fr34aky`'s code require his agreement and
are not proposed here.

This is ours to initiate. The question *"can a phone serve authenticated mesh
peers as an exit"* is not dismissed by pointing at the existing container exit;
that artefact settles a different question.

## What already exists, and what it is not

`fr34aky/fips2go` ships `exit-node/`, a **Docker container** that lets approved
phones send their mesh apps' traffic out through a machine's connection. Read from
its `README.md` and `entrypoint.sh`:

- allow-list by npub (`data/allowed_npubs`), or `OPEN=1` for any fips node;
- **one `ipip6` tunnel per allowed client** (`ip link add … mode ipip6 local
  $EXIT_FD remote $client_fd`), IPv4 only;
- requires `net.ipv4.ip_forward = 1`, refuses `net.ipv6.conf.all.forwarding = 1`;
- requires the `ip6_tunnel` kernel module, which *a container cannot load* — the
  host must `modprobe` it;
- default-deny firewall built before anything forwards.

So the forwarding model is already proven: **per-client IPv4-in-IPv6 tunnels,
fips identity as the admission key, `ip_forward` plus NAT**. That is the design a
phone would have to reproduce, and it is the reason this is a scoping problem
rather than a research problem.

What the container is **not**: it is not the phone. It runs on a machine with a
kernel it controls, a persistent `/data` volume, an allow-list file and a
`docker compose restart` for changes.

## The four questions that decide feasibility

### 1. Forwarding model — can a phone do it at all?

`VpnService` gives an app a TUN file descriptor and the right to route packets
into it. It does **not** give:

- `ip_forward`;
- NAT / masquerade;
- the ability to create an `ipip6` interface.

A phone-side exit therefore cannot use the container's model directly. The
plausible shape is the reverse: **terminate fips traffic inside the app** and
hand it to the OS through a second `VpnService` route, or forward at the socket
layer rather than the packet layer. Both are materially different code paths from
`entrypoint.sh`, and neither has been attempted here.

This is the first thing to settle, and it is settled by a prototype, not by
argument.

### 2. Android privileges

- `VpnService` requires a one-time user consent dialog per app; it can be revoked.
- A non-root app cannot set `ip_forward` or add NAT rules. Anything needing them
  needs root or a system app — which excludes ordinary installs.
- Android 10+ restricts background starts; a foreground service with a persistent
  notification is the only supported long-running shape.

Conclusion to test, not assume: **a phone exit is only viable as a userspace
forwarder inside the app's own `VpnService`.** If the design requires kernel
forwarding, it is not shippable to normal users.

### 3. Battery and lifecycle

The container exit is always-on. A phone is not:

- doze and app-standby suspend sockets;
- the OS may kill the process under memory pressure even with a foreground service;
- every mobile radio wake for a client's packet costs battery, and an exit's whole
  job is to receive packets it did not ask for;
- metered data: an exit's uplink is the operator's own tariff.

So a phone exit is a *deliberately intermittent* exit. That is a product
constraint, not a bug: the advert's `expiration` (three hours in practice) and the
absence of a liveness guarantee in FMP's best-effort delivery mean a phone exit
must publish short adverts and tolerate disappearing.

### 4. Who it serves, and what it must never become

A phone exit serving **authenticated mesh peers** is case **A** in the settled
alphabet: the customer runs fips too. It is **not** the keyless hotspot case — a
phone cannot host a captive portal, and transparent tethering of non-fips devices
is a different feature with a different trust model.

This distinction is not pedantry. In case A the exit knows the customer's mesh key
and can bill by it. In the keyless case there is no authenticated identity to bill
without a portal, which is exactly why that case needs a router.

## The smallest prototype worth building

Deliberately smaller than "an exit on a phone". One peer, one direction, no money.

1. **One allow-listed npub.** The phone accepts fips traffic from exactly one peer,
   named before the test starts.
2. **One forwarded destination.** The peer fetches a bounded payload from a single
   known host. Not "the internet" — one endpoint, expected content, so success is
   unambiguous.
3. **Through the app, not the OS.** Whatever the design turns out to be, the packet
   path must be inside `VpnService`. If the prototype needs root, the answer is
   "not for normal users" and we should say so.
4. **Measured, not reported.** The verdict is the peer receiving the expected bytes,
   counted on the peer side. The phone's own counters are diagnostics.
5. **A stated battery cost.** The run records battery percentage before and after a
   fixed traffic volume. A prototype that works but drains 20 % in ten minutes is a
   negative result worth having early.
6. **No payment.** Billing needs an authenticated entitlement path that does not
   exist for phones yet; adding money to an unproven dataplane would compound two
   unknowns.

## What this document does not do

- It does not claim a phone can do this. Question 1 is open, and a prototype is how
  it closes.
- It does not propose changes to `fips2go`. Any such change needs fr34aky's
  agreement, its own review, and its own tests.
- It does not schedule anything. The prototype needs a device and an operator
  willing to run it; neither is committed.
- It does not reuse the container's firewall model as if it transferred, because
  the privileges that make it work are exactly the ones a phone app does not have.

## What would make this a "no"

Worth writing down before starting, so a negative result is a result:

- the only working design needs `ip_forward` or NAT → not shippable to normal users;
- the process cannot survive doze long enough to carry a bounded fetch → not an exit;
- battery cost per megabyte makes it unusable on a phone tariff → a hosted exit or a
  router remains the answer;
- per-client `VpnService` instances cannot coexist with the app's own split tunnel →
  the app's core feature and the exit feature conflict.
