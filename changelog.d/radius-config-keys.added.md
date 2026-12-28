- **The opt-in RADIUS responder now has its config contract — and it is off.**
  A new `radius` section joins the schema with `enabled` (default `false`),
  `listen` (default `127.0.0.1:1812`, loopback only — enabling RADIUS never
  widens exposure by surprise), `secrets_file` (path to the 0600 per-NAS
  secret file; empty means no secrets and no service), `mode` (`pap`, the
  only selectable value until RadSec is feature-flagged), and
  `session_unit` (`time`, the only supported unit). Shared secrets never
  live in the config file. `radius.enabled` carries the same
  explicit-confirmation requirement as `mining.enabled`: both open a
  listener on the grant seam. `DefaultRadiusConfig`/`ApplyDefaults` give
  configs that predate the section the same safe defaults, and
  `defaults_parity_test.go` keeps schema and shipped defaults in lockstep.
  No listener is started by this change — the responder lands in later PRs
  and reads the section from there.
