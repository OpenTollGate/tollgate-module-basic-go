# UPLINK-01 conformance vectors

This directory is the contract, not a test fixture. `uplink01-vectors.json` is written
for **any** implementation: an envelope plus the sale verdict a conforming seller must
reach. A Rust adapter or a fips-exit adapter reads this file directly. There is no
Go-specific language in it beyond JSON.

## How to read it

- `envelope_defaults` is the base envelope; a case overrides only the fields it names.
- `observed_at_offset_ms` and `advance_clock_ms` are offsets from a fixed test clock, so
  no case depends on wall-clock time.
- `seller_expectations` is what the seller is configured with (path, boot, generation,
  whether entitlement is required).
- `expect_sell` and `expect_state` are the verdict. `must_mention` is a lowercase
  fragment the refusal reason must contain.

## What a conforming implementation must do

Reach every verdict. The cases exist because each has been a real bug or a real
confusion in this programme:

- `stale-while-process-alive` — a running process is not fresh evidence.
- `future-observation` — a clock rollback must not extend validity.
- `ttl-overflows-duration` — a positive integer that wraps a duration must not look
  fresh.
- `wrong-path` — evidence measured on the router's own uplink must not authorize a
  customer path.
- `native-diagnostics-only` — link up, carrier up, default route installed, zero bytes
  delivered. Must never be `up`.

## The test that proves the file bites

`src/uplink/conformance_test.go` drives this file through the real policy. Verified by
mutation, not by assertion:

- making the policy ignore freshness → **4 cases red**
- letting native diagnostics raise the delivery state → **4 cases red**

A vector set that cannot go red is decoration.
