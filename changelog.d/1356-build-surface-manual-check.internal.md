- **The two-path build-surface fence sanctions `scripts/manual-build-check.sh`.**
  The build manual's executable check (portal build + Go battery from a cold
  module cache, the #1036 gate) was added without an entry in the sanctioned
  list, so `check-build-surface.py` — a pre-commit leg — failed on every commit
  that staged a script, by name alone ("build" in the filename). It packages
  nothing; it is listed with its reason.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
