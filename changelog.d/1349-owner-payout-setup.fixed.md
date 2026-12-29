- **Owner payout setup and safe developer routing:** remove the factory owner
  destination, expose owner setup state, and support saving the operator's payout
  address. When the owner is unset, distribute the payout across configured
  developer recipients; when configured, preserve absolute shares and stop all
  payouts if the owner cannot be paid. Migrate only the exact former factory
  developer destination, preserving custom identities and signing keys.
  ([#1349](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1349))
