- **Correct mining hashprice units:** account for Bitcoin's 600-second block
  interval when converting difficulty to network hashrate, fixing a 600-fold
  underestimate of sats per GH/s per day.
  ([#1283](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1283))
