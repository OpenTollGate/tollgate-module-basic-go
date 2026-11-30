- **Publish the advertisement to relays.** `CreateAdvertisement` built and signed
  the kind-10021 event and served it as the body of `GET /`; nothing ever sent it to
  a relay, so a TollGate was findable only by a client already connected to it.
  `src/advertpublish` is the missing sender: an opt-in publisher behind
  `Config.Enabled` (default off, because an advertisement discloses that an address
  sells bandwidth and at what price), republishing hourly, refusing to send an
  advertisement that claims nothing. Zero relay acceptances is reported as an error
  rather than believed — the failure class that made `tollgate-cvm` log "announced"
  into a dead relay. The event is published unchanged: nothing in it is inferred, and
  an advertisement stays a hint that a customer must verify with the gate.
  ([#1276](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1276))
