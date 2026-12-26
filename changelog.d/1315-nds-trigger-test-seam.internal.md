- **Bound the post-payment NDS poke in unit tests.** `triggerNdsSession` is
  fire-and-forget by design, so a completed bootstrap could leave it running and
  logging into whichever buffer the next test installed — a data race under
  `-race`, reproducible when the bootstrap and prober content-type tests are
  scheduled adjacently. The poke now goes through an injectable seam that the
  package's `TestMain` stubs; production behaviour is unchanged
  ([#1315](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1315)).
