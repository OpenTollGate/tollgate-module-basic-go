- **`tests/cloud-lab/configs/install.json` is the pristine template again.**
  The tracked file carried a lab run's write-through (`install_time`
  1794781228 — 2026-11-15T22:20:28Z — and no final newline), so the
  cloud-lab-pristine pre-commit leg failed on main; every other field already
  matched the template. Restored to the canonical bytes the check itself
  defines.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
