- **The router can read published exit reports against the fips-exit
  vectors.** The new `exitproto` reader checks token keys, certificates, buyer
  reports, names and OpenTimestamps proofs, and `tollgate upstream reputation
  --relays` shows the last 30 days of reports beside the local state. Reports
  only warn; they never change `worked` / `avoid` / `nothing`. The reader is
  held to the cross-implementation vectors from fips-exit (tokens, reports,
  stamps) and refuses an expired report, a future date, a duplicate token, or
  a token that does not check. With `--age`, mempool.space and blockstream.info
  must agree on the block header behind each OpenTimestamps proof.
