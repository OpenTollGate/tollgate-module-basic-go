- **Post-switch verification is observable in tests.** The detached check
  could reach a connector mock after the test that owned it had returned, so
  `go test -race` panicked intermittently in `src/wireless_gateway_manager` —
  on `main` as well as on every branch. The check is now tracked by a wait
  group with `WaitBackground` for tests, and the tests that do not assert on it
  inject a no-op instead of racing it
  ([#1318](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1318)).
