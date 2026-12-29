- **The ngit release shards resolve their SDK image again.** The apk shards'
  "Resolve the pinned SDK image reference" step read `.openwrt_sdk.release` and
  `.openwrt_sdk.targets[…]` — keys the manifest dropped when it split into
  per-era `releases` — so the digest resolved empty and every SDK shard died
  before building, while the generator's own `--check` stayed green. The template
  now reads `.openwrt_sdk.releases[<era>]…` by the shard's own format; the eight
  ipk shards, stale since `ip-full` landed in the template without a
  re-render, are regenerated too. A new contract check
  (`tests/contract/check-ngit-shards.py`, run by the pre-commit hook)
  evaluates every manifest lookup in the rendered shards against the real
  manifest and requires the composed image reference to equal what
  `packaging/build-env.sh sdk_image_ref` resolves.
  ([#1351](https://github.com/OpenTollGate/tollgate-module-basic-go/pull/1351))
