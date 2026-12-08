# Mint overlap: what the stakeholders actually ship

The roadmap asks for an inventory of the real defaults and acceptance rules,
then substantial overlap. This is the inventory, with the finding stated
plainly rather than as an aspiration.

## The measured state

| Implementation | Ships defaults | Count | Acceptance rule |
|---|---|---|---|
| `tollgate-module-basic-go` | yes | 7 | accepted as payment for access; operator may replace the list |
| `fr34aky/fips-exit` | **no** | 0 | `MINTS` must be configured by the operator; docs use `mint.example.org` as an example |

TollGate's seven, from `config_manager/config_manager_config.go`
`defaultProductionMints()`:

```
mint.coinos.io
mint.minibits.cash/Bitcoin
mint.lnserver.com
mint.macadamia.cash
mint.westernbtc.com
kashu.me
mint.cubabitcoin.org
```

## The finding

**Current automatic overlap between these two implementations is zero, and the
reason is not disagreement — it is that one side ships nothing to compare.**

That distinction matters. `Compare` returns `Comparable: false` with an explicit
note, rather than a bare zero. "These two implementations share no mint" is a
design problem to fix. "One of them has no defaults at all" is a different
problem: fips-exit requires every operator to name their mints, so two fips
exits need not share anything with each other either.

## What "agree substantial overlap" would require

Not a code change in this package. It requires:

1. fips-exit to ship a default `MINTS` list, or its docs to name a canonical
   starter set; and
2. that list to intersect TollGate's shipped defaults.

Until both exist, `Substantial` returns false and the roadmap item is open.
This package makes the question checkable; it does not answer it, and nothing
here should be read as claiming the overlap has been achieved.

## The proposed shared list

The decision taken was to publish a shared default list both sides can adopt,
rather than wait on either project to change its own defaults. It is
`SharedDefaults()` in `shared_defaults.go`, and it is deliberately one entry:

```
https://mint.coinos.io
```

The reasoning, stated so it can be argued with:

- It is already first in TollGate's shipped defaults, so adopting it produces a
  non-empty intersection with TollGate **without asking TollGate to change
  anything**. The tests assert exactly that, against the real list.
- fips-exit ships no defaults, so it can adopt the list wholesale with no
  conflict — there is nothing for it to override.
- One entry is the point. A longer list would be the union of two projects'
  preferences and would ask every operator to trust issuers they never chose.
  One common mint is enough for a payment to exist, which is the objective.

What this does **not** claim: that either project has agreed, that any operator
accepts the mint, or that agreeing on a URL settles terms, fees, unit or
issuer trust. A shared string prevents an avoidable mismatch; it does not
constitute settlement.

`shared_defaults_test.go` pins the properties rather than the membership —
well-formed and normalised, no duplicates, intersects TollGate, substantial at a
0.5 threshold, complete when adopted wholesale by a project that ships nothing,
and short. Membership may change; the properties may not. The intersection test
was verified to fail when the entry is replaced with a non-TollGate mint, so it
is a working fence rather than decoration.

## Normalisation matters

The same mint is written many ways: `https://Mint.Example`,
`https://mint.example/`, `https://mint.example:443`. Comparing raw strings would
report two implementations as disjoint when they agree. `Normalise` lowercases
the host, drops the default port and trailing slash, and — deliberately —
refuses to treat a non-`http(s)` string as a mint rather than coercing it.

## Reserve policy

Separate package, separate rule: pre-funding and low-budget alarms are
**optional**, and neither may become a prerequisite. `BootstrapAllowed()` always
returns true. A test asserts that no policy configuration can make funding
required (`TestFundingIsNeverAPrerequisite`), so a future change that added such
a condition would have to break a named function and its test rather than slip
in quietly.

An unknown balance raises no alarm: a router that cannot read its wallet may
still forward a customer's first token, and inventing a warning from a missing
number trains operators to ignore the alarm.
