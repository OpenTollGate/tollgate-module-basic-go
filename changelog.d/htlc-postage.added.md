- **Postage: pay a transporter on delivery.** Adds `src/postage`, the wire format
  for a three-party paid delivery: the sender seals the payload twice — inner to
  the recipient, outer under a throwaway delivery key whose hash is a NUT-14
  hashlock — so the transporter is paid only by claiming, and claiming publishes
  the key. Includes a sender-signed manifest the recipient verifies before
  funding the lock, a Schnorr proof binding a 33-byte compressed key to an
  x-only npub, and a mint gate that refuses NUT-14 or NUT-07 support rather than
  warning. Pure Go, no CGO. Unit tests only: no mint round-trip and no router
  behaviour is covered yet.
