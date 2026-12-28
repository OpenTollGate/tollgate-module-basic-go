- **Ingress diagnosis (`tollgate ingress status`).** Report whether this router
  can actually be reached from the public internet, and name the reason when it
  cannot: carrier-grade NAT, no global address, inbound blocked, or not yet
  verified. The package is structurally read-only — its own imports are parsed
  by a test, so a future edit that dials, listens, writes or runs a process
  fails the build — and only a completed external probe that reached the router
  is ever reported as reachable. It configures nothing: DDNS, the port forward
  and certificates belong to conwrt and tollgate-ingress.
