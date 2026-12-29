# Owner payout setup: backend, admin, portal and installer contract

## Routing and operator consent

A factory installation has no owner payout destination. Until an operator saves
one, the payable balance is allocated proportionally across the configured
non-owner developer split. An unreachable *configured* owner is different from
an unset owner: the existing owner-first payout gate stops the cycle rather
than redirecting that operator's share. Recipient delivery failures are not
consent to change the split.

The legacy factory owner value `tollgate@minibits.cash` is cleared durably on
load. Other owner destinations are preserved. This migration and the temporary
developer-only routing must be visible to operators before deployment.

## Cross-repository interfaces

- Backend PR [#1349](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1349)
  owns routing, durable identities, `config set-owner-lightning`, the
  `config get` setup fact and `GET /owner-payout-status`.
- Portal/admin PR [#112](https://github.com/OpenTollGate/tollgate-captive-portal-site/pull/112)
  owns guest warnings, rpcd integration and the forced setup screen. The guest
  endpoint returns only `owner_lightning_set`, never the payout address or
  identity secrets. A missing guest endpoint on an older backend is unknown,
  not evidence of an unset address.
- Installer PR [#182](https://github.com/OpenTollGate/tollgate-installer/pull/182)
  collects the operator's destination and warns about missing setup. Its
  compatibility path must create the owner identity when factory defaults omit
  it, without replacing signing identities or unrelated recipients.

Pre-auth credential setup remains restricted to its existing provisional
credential window. Missing owner setup alone must not authorize an
unauthenticated payout-address write after that window closes. Upgraded routers
with non-provisional credentials authenticate before changing their destination.
The UI must check both transport errors and application-level save errors, and
must re-read persisted setup state before dismissing the setup gate.

## Shipping and acceptance

The module's `packaging/build-inputs.json` pins the coordinated portal revision;
`packaging/build-contract.json` is regenerated, not edited independently. The
canonical feed owns the eventual source repin and package publication. Source
builds and UI mocks do not prove installed OpenWrt behavior. PRTA owns
artifact-bound router acceptance, and a human must validate the setup journey
before merge/release approval.

Rollback must consider configuration: reinstalling an older binary does not
restore the removed factory owner placeholder, and must not silently restore it.
Back up operator configuration before router tests and restore custom destinations
after isolated acceptance fixtures. Do not use real funds to validate missing
setup or inject failures into a live owner's payout cycle.
