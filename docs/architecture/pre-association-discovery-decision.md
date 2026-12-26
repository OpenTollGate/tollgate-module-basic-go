# Pre-association TollGate discovery: vendor IE first, signed advertisement authoritative

> **Status: implemented follow-on (2026-12-25).** Applies to the generic
> TollGate router and is independent of FIPS, MPTCP, and 802.11s.

## Context

TollGate gateways need a pre-association hint so a scanning client can pick a
candidate before joining and reading the signed kind-10021 advertisement on
`:2121`. Historically the scanner gave a small boost to SSIDs that looked like
`TollGate-*`. That leaks the brand, conflicts with blend-in/stealth naming, and
is trivially spoofed.

## Decision

- **The 802.11 vendor IE is the TollGate discovery hint.** OUI `21:21:21`, type
  `0x01`, carrying version/flags and optional price, step, mint and pubkey
  TLVs. It rides in normal AP beacons/probe responses, so no mesh association
  is needed.
- **The signed kind-10021 event served on `:2121` remains the authority** for
  price, mint, pubkey and payment. The IE is an unsigned hint and is never used
  directly for money decisions.
- **SSID brand-name discovery boost is removed.** Scanner scoring uses signal
  plus the vendor IE only; a non-branded blend-in guest SSID is discovered
  exactly like a branded one.
- **Emit on guest APs only.** The daemon applies the IE after boot/config
  changes and after wifi reload/reboot. The emitter resolves guest UCI sections
  to guest hostapd interfaces, persists `vendor_elements` in those guest
  sections, preserves foreign vendor elements byte-for-byte, replaces only a
  previous TollGate IE, and never writes the private management AP. If a router
  image cannot map guest UCI sections to hostapd interfaces, it logs the
  limitation and falls back to the legacy apply-to-hostapd behaviour rather
  than silently not advertising.
- **Hidden guest AP still advertises.** `stealth_mode` sets `hidden=1`; the
  vendor IE emission path is independent of visibility and the hardware check
  scans for the vendor IE with the SSID hidden.
- **No 802.11s for discovery.** 802.11s adds mesh peering/SAE/airtime and is
  only a possible lab backhaul underlay; it is not needed for TollGate
  discovery.
- **802.11u GAS/ANQP is a possible later richer channel.** It could carry a
  compact signed event or vendor ANQP element before association, but stock
  client support/hostapd limits need testing. Deferred.
- **FIPS and TollGate are separate layers.** FIPS is an L3 UDP overlay; it can
  ride a TollGate gateway/bond (requiring an explicit UDP-over-bond carrier) or
  carry router control/peering traffic. Baseline TollGate/MPTCP works with no
  FIPS and no 802.11s. A captive portal is never placed on mesh L2.

## Implementation

- `src/wireless_gateway_manager/vendor_guest.go` — signed-event hint parser,
  guest-only UCI/hostapd targeting, foreign-element preservation, persistence,
  idempotent emitter.
- `src/vendor_ie_wiring.go` + boot sequence in `src/main.go` — daemon caller
  (non-fatal: signed `:2121` advert remains authoritative).
- Scanner scoring in `vendor_element_manager.go` — no brand-SSID boost.
- Hidden-SSID/vendor-IE router acceptance lives in
  `OpenTollGate/physical-router-test-automation`.

## Hardware/package requirement found on GL-MT3000 (2026-12-26)

The GL-MT3000 image tested ships `wpad-basic-mbedtls`. Its hostapd exposes
`set_vendor_elements` but does not emit the configured `vendor_elements` in
beacons: UCI and `/var/run/hostapd-phy1.conf` contained the TollGate IE
(`dd4d21212101…`) while an independent x280 `iw scan` of the hidden guest BSS
showed no `Vendor specific` IE (even for a minimal test IE `dd0411223301`).
`wpad-basic` only carries `ap_vendor_elements`/`set_vendor_elements` support,
not the full `vendor_elements` path. A controlled GL-MT3000 trial of official
full `wpad-mbedtls` plus matching `hostapd-common` files (with a timed and
boot-time rollback) also did not make even hostapd's minimal documented IE
observable by x280; it was automatically restored to the pinned basic package.
Therefore a package swap alone is not a sufficient claim of compatibility.
The emitter now calls `update_beacon` after each successful guest-only
`set_vendor_elements`, because the runtime setter may otherwise leave the
beacon/probe-response template stale. Until a bench-level radio/driver capture
validates the result, hidden/visible SSIDs still work but the vendor-IE hint is
not claimed observable on air; the signed kind-10021 advert on `:2121` remains
authoritative. PRTA's external-scanner path documents the assertion and fails
when the router's own hidden BSS lacks the IE.

## Consequences and limits

- A foreign element set at runtime (not persisted in UCI) still cannot be read
  back over ubus; UCI-persisted foreign elements are preserved. This is the
  documented hostapd limitation.
- The IE is a hint, not proof. Trust still comes from validating the signed
  advertisement before payment.
- Hidden SSID remains obfuscation, not security.
