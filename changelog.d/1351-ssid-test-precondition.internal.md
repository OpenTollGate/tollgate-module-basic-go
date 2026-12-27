- **The SSID-format check names its precondition.** On a host without
  `hexdump`, `mint_device_code` takes its time-based fallback and the
  "N fresh devices mint N distinct codes" assertion failed on main with "the
  mint is not random" — a verdict about the host, not the product (with
  `hexdump` present the same run mints 6/6). The check now reports the
  missing tool and skips only that assertion; it still fails, never skips
  silently.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
