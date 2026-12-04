# reserve — balances, alarms, and the line they must not cross

Status: experimental. Nothing in the money path calls this package.

## The rule

**An alarm is an output, never a gate.** A funded wallet is a convenience for repeat
purchases, not a prerequisite for selling. Turning a low-budget warning into a refusal
would convert a monitoring signal into an outage — and would quietly destroy the
zero-float bootstrap, the case where the customer's first token is the only value in the
system.

So nothing here returns a sale decision. `Alarms()` describes conditions; `Funded()` is a
question nobody is required to ask. `TestZeroFloatIsAFactNotARefusal` pins that: an empty
reserve reports not-funded AND still alarms, because the bootstrap state deserves to be
visible without being forbidden.

## An absence is not a failure here

This is the one place in the programme where that holds, and it is deliberate. An
**unobserved** mint raises no alarm: reporting zero would fire an "empty" alarm about a
mint nobody asked, and an operator who learns to ignore alarms has lost the signal. The
contrast is `uplink`, where an absent observation blocks sales — the difference is that
delivery is a safety property while a balance is a convenience.

## Wired

- `src/reserve_start.go` starts a `WalletReporter` at boot over the merchant's own
  balances, using `config_manager.MintConfig.MinBalance` as the floor — the threshold the
  config already names, not a second one invented here.
- It runs whether or not the sale gate is on, and it **cannot return an error**: a
  diagnostic that can abort a boot has become an outage.
- The first report is synchronous, so a router that starts empty says so at boot instead of
  five minutes later.

## What is not implemented

- No notification channel: an `Alarm` goes to the log, not to a person.
- No low-budget history, no trend, no projection.
- The floors are not in the config schema; an operator cannot set them yet.

## Verification

`go test ./reserve -race -cover` → **95.5%**. Two mutations, both red:
unobserved mints alarming as empty, and healthy balances warning.
