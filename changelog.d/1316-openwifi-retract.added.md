- **Retracting a published entry, and why it is best-effort.**
  `tollgate upstream retract <event-id>` publishes a NIP-09 deletion for entries
  the operator published. A relay may ignore it and may already have served the
  event, so publication stays effectively irreversible and the docs say so
  ([#1316](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1316)).
