# Router address plan and collision awareness

TollGate routers carry several IPv4 networks: the guest/LAN bridge, the
private/management bridge, the upstream/WAN uplink, and DHCP pools on each
bridge. When two of those overlap — for example a default management subnet
`192.168.2.0/24` on a router whose upstream gateway is also `192.168.2.1` — the
router can route traffic for the upstream network back into itself.

## Inspecting the address plan

The module exposes a read-only inventory and collision report:

```sh
tollgate network address-plan          # human output
tollgate --json network address-plan   # machine-readable JSON
```

The same report is available over ubus/rpcd as `tollgate.address_plan` and is
shown read-only in the admin board under **Address Plan**.

The report includes:

- local networks (guest/LAN, management/private) with device, router address,
  subnet and source;
- upstream networks and the default-route gateway;
- DHCP pools (computed address ranges when a matching static subnet exists);
- operator-declared reservations;
- collisions: local subnet overlap, duplicate router address,
  management/guest subnet overlapping an upstream network or gateway, local
  subnet overlapping a reserved CIDR/gateway, DHCP pool outside its subnet or
  overlapping another range, and invalid reservations.

The command is side-effect free: it only runs `uci show` and `ip` reads and
never writes configuration.

## Declaring reserved ranges and gateways

Operators can tell the router which ranges/gateways are in use elsewhere (for
example a house/Hermes gateway at `192.168.2.1`) via UCI:

```sh
uci set tollgate.address_plan=address_plan
uci add_list tollgate.address_plan.reserved_cidr='192.168.2.0/24'
uci add_list tollgate.address_plan.reserved_gateway='192.168.2.1'
uci commit tollgate
```

- `99-tollgate-setup` includes these reservations when choosing a derived
  management `/24`, so a fresh setup/reapply avoids them.
- An operator-pinned management address (`tollgate network private set-address
  <a.b.c.1/24>`, stored in `tollgate.private.ipaddr`) still wins as the explicit
  override, but setup logs a warning when the pin overlaps the LAN, an upstream
  network, or a declared reservation.
- The admin board reports any remaining collision with a remediation hint.

Reservations are operator/venue configuration, not built-in product defaults.
Use `tollgate network private set-address` to pick a non-overlapping management
subnet at any time.
