feat(followon): brag/wifistr publisher wiring, UDP-over-bond carrier prototype and mining metrics

- generic opt-in `src/brag` publisher (kind 0/1/30078 + kind 38787 wifistr) with coarse-geohash enforcement, aggregate-only validation, rate limiting, no credentials, and an owner-only CLI/CVM surface (`publish status|profile|milestone|heartbeat|wifistr`).
- experimental `src/udpbond` UDP-over-one-TCP/MPTCP-connection carrier with length-prefixed framing, local UDP relay and loopback tests (not standard MPTCP UDP; no FIPS dependency).
- privacy-safe Prometheus-style `src/miningmetrics` counters/handler (fixed backend enum labels only).
