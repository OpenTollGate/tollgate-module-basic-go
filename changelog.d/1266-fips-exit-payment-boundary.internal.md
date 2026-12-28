- internal(fips-exit): record on `purchase.go` that this listener grants access
  without taking payment, and that `PurchaseConfig.MintURL` is written into the
  advertisement but never read back. No behaviour change.
