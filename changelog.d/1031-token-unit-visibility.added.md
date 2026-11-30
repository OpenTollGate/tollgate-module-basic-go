- **A token's unit is now readable, instead of parsed and thrown away.**
  `tollwallet.Token` exposed mint, amount, secrets and serialization but not the
  unit, so a token that decoded perfectly lost the one field that says what it
  is worth. That is invisible for a satoshi mint and fatal for anything else:
  Hashpool issues ecash in a per-epoch unit
  (`hash_0219004a…_1883276439067173`), and a gateway that cannot name the unit
  cannot decide whether it can price the token at all. `Unit()` reports the
  token's own spelling verbatim — never normalised, never defaulted to `"sat"` —
  for v3 and v4; an empty string means the token stated no unit. The gonuts
  adapter reads it off the concrete token type, since `gonuts`' `Token`
  interface does not carry it. The sidecar and CDK adapters report empty for
  units they cannot yet name rather than guessing: the sidecar wire format has
  no unit field, and CDK's FFI types the unit as a sat-only enum. Coercing an
  unknown unit to `"sat"` would price an ehash token as money, which is the
  mispricing this accessor exists to make impossible.
