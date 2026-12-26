- **Bond end-to-end test no longer races the selector's price tie-break.** The
  deliberately failing payment peer is priced above the two healthy peers so the
  test consistently exercises the failed-switch rollback instead of sometimes
  selecting the broken peer first.
