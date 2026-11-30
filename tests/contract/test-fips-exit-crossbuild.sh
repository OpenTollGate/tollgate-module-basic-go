#!/bin/bash
# test-fips-exit-crossbuild.sh — the fips-exit consumer must build for every
# router architecture this project ships, with cgo off.
#
# Run from the repo root: bash tests/contract/test-fips-exit-crossbuild.sh
#
# WHY THIS EXISTS
#
# `AGENTS.md` states the constraint as a hard rule: the binary "must stay
# CGO_ENABLED=0 and build for mips/mipsel/arm/arm64/x86". Until now only the
# main binary was checked (`tests/contract/build-purity.sh` builds $SRC for
# arm64), and `src/fips_exit/` was not covered by anything. So a single cgo
# import — a resolver library, a netlink helper, anything reaching for libc —
# would compile on the developer's amd64 box, pass every test here, and fail
# only when the package is built for a router. That failure is a build error at
# release time, or worse a wrong-arch artifact someone flashes.
#
# The architectures are DERIVED from what ships, not listed by hand: the release
# workflow's matrix is the authority for which GOARCH values are real targets.
# If that matrix grows an architecture, this test covers it without an edit.
#
# cgo is disabled explicitly. With CGO_ENABLED unset, GOOS/GOARCH cross-builds
# silently fall back to cgo-disabled anyway, so a passing run proves less than
# it appears to — the explicit flag is what makes the result meaningful.

set -uo pipefail

cd "$(dirname "$0")/../.." || exit 1

ROOT=$(pwd)
SRC="$ROOT/src"
PKG="./fips_exit/"
WORKFLOW="$ROOT/.github/workflows/build-package.yml"

PASS=0
FAIL=0
ok()  { PASS=$((PASS + 1)); printf 'ok   %s\n' "$1"; }
bad() { FAIL=$((FAIL + 1)); printf 'FAIL %s\n' "$1"; }

if [ ! -d "$SRC/fips_exit" ]; then
    bad "src/fips_exit/ is absent — the package this test exists for is gone"
    printf '\n%d passed, %d failed\n' "$PASS" "$FAIL"
    exit 1
fi

if ! command -v go >/dev/null 2>&1; then
    echo "skip go not on PATH; the cross-build fence cannot run"
    exit 0
fi

# Derive the architecture list from the release matrix. A hand-written list here
# would be the same drift this repo's environment-truth doctrine forbids: the
# day an arch is added to the release, the test would still say it is covered.
# The matrix is a JSON literal (TARGETS='[...]') whose entries carry
# {"key","goarch","goarm","gomips"}. One line per entry keeps the variants with
# the arch: a GOARCH-only build of mips defaults to softfloat, but arm defaults
# to whatever GOARM the toolchain picks, and a package that only builds for
# armv7 would be missed by a bare `GOARCH=arm`.
targets=""
if [ -f "$WORKFLOW" ] && command -v jq >/dev/null 2>&1; then
    # The literal spans several lines: TARGETS='[ ... ]'. Take everything
    # between TARGETS=' and the closing ', which is the JSON body.
    targets=$(awk "/TARGETS='/{f=1} f{print} f && /][[:space:]]*'\$/ {exit}" "$WORKFLOW" 2>/dev/null \
        | sed "1s/^.*TARGETS='//; \$s/'[[:space:]]*\$//" \
        | jq -r '.[] | "\(.goarch)|arm=\(.goarm // "" )|mips=\(.gomips // "" )"' 2>/dev/null)
fi

if [ -z "$targets" ]; then
    # Deriving failed — say so, rather than letting a hand-written list pass
    # itself off as the release authority.
    echo "note: could not derive the target matrix from $WORKFLOW (or jq absent);"
    echo "      falling back to the set AGENTS.md names, GOARCH only."
    targets="arm64||
mips||
mipsle||
arm||
386||
amd64||"
fi

printf 'targets:\n'
printf '%s\n' "$targets" | while IFS= read -r t; do [ -n "$t" ] && printf '  %s\n' "$t"; done
printf '\n'

while IFS='|' read -r arch arm_v mips_v; do
    [ -z "$arch" ] && continue
    label="linux/$arch"
    [ -n "${arm_v#arm=}" ] && label="$label GOARM=${arm_v#arm=}"
    [ -n "${mips_v#mips=}" ] && label="$label GOMIPS=${mips_v#mips=}"
    # GOARM/GOMIPS variants matter for mips (softfloat vs hardfloat) and arm
    # (v5/v6/v7). The release matrix normally carries them; when it does not,
    # the default variant is what a bare GOARCH build produces, and that is
    # enough to catch a cgo or build-tag regression.
    if out=$(cd "$SRC" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
            GOARM="${arm_v#arm=}" GOMIPS="${mips_v#mips=}" \
            go build -o /dev/null "$PKG" 2>&1); then
        ok "fips_exit builds for $label with CGO_ENABLED=0"
    else
        bad "fips_exit does NOT build for $label: $(printf '%s' "$out" | head -3 | tr '\n' ' ')"
    fi
done <<< "$targets"

# A cross-build alone does not catch a cgo dependency, and this cost me two
# wrong attempts. `import "C"` with no C. symbol compiles fine with
# CGO_ENABLED=0 — the import is simply dead — and `os/user` has a pure-Go
# fallback, so both leave a green cross-build while the package has quietly
# become cgo-flavoured. The question that actually answers it is Go's own view
# of the package under the cgo-disabled build: anything in CgoFiles, or pushed
# into IgnoredGoFiles, is a file the cross-build would silently drop.
echo ""
if listing=$(cd "$SRC" && CGO_ENABLED=1 go list -f '{{range .CgoFiles}}{{.}} {{end}}' "$PKG" 2>/dev/null); then
    if [ -n "$(printf '%s' "$listing" | tr -d '[:space:]')" ]; then
        bad "fips_exit has cgo files: $listing — it will not build without a C toolchain"
    else
        ok "fips_exit has no cgo files"
    fi
else
    bad "could not list fips_exit cgo files"
fi

if ignored=$(cd "$SRC" && CGO_ENABLED=0 go list -f '{{range .IgnoredGoFiles}}{{.}} {{end}}' "$PKG" 2>/dev/null); then
    if [ -n "$(printf '%s' "$ignored" | tr -d '[:space:]')" ]; then
        bad "with CGO_ENABLED=0 these files are dropped from the build: $ignored"
    else
        ok "no files are dropped when cgo is disabled"
    fi
else
    bad "could not list fips_exit ignored files"
fi

printf '\n%d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
