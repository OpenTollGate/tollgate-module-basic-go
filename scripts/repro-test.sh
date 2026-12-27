#!/usr/bin/env bash
# Reproducibility test: build the same artifact twice in genuinely
# independent clean roots (fresh tree copies, isolated HOMEs and caches)
# and require byte-identical output.
#
# Usage: scripts/repro-test.sh <target> [arch]
#   target: binaries | portal | ipk | ipk-upx | apk | sdk-parity
#   arch:   x86_64 (default) | aarch64_cortex-a53 | arm_cortex-a7 |
#           mips_24kc | mipsel_24kc | aarch64_cortex-a72
#
# sdk-parity: the SDK lane's package (built in clean root a, exactly as the
#             apk target builds it) must CONTAIN the binaries the normal build
#             produces (clean root b, the binaries target) — the claim
#             docs/reproducible-builds.md makes and nothing else proved until
#             2026-12-27, when the SDK's rstrip/sstrip pass was found rewriting
#             every packaged binary. Needs docker. TG_PACKAGE_FORMAT selects
#             the SDK era: apk (default, 25.12) or ipk (24.10).
#
# Env:
#   SOURCE_DATE_EPOCH  optional override; default = HEAD commit timestamp
#   PKG_VERSION        default = tg_version (TG_VERSION > VERSION file)
#   TG_GIT_COMMIT      optional override; default = the first 8 chars of HEAD
#                      (tg_git_commit; never a placeholder, so the stamped
#                      GitCommit matches the release lane's)
#   TG_TOOLS           dir with pinned go/node (subdirs go/ node/);
#                      default ~/.cache/tollgate-tools
#   TG_PACKAGE_FORMAT  sdk-parity only: apk (default) | ipk — the SDK era
#   KEEP=1             keep the two build roots for inspection
#
# Heavy work is expected to run on a beefy build host (docs name ai-legion);
# nothing here is machine-specific otherwise.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT"

TARGET="${1:?usage: scripts/repro-test.sh <binaries|portal|ipk|ipk-upx|apk|sdk-parity> [arch]}"
ARCH="${2:-x86_64}"
TG_TOOLS="${TG_TOOLS:-$HOME/.cache/tollgate-tools}"
export TG_TOOLS
# The SDK era for the sdk-parity target must be known BEFORE build-env.sh is
# sourced: SDK_RELEASE (25.12.0 for apk, 24.10.8 for ipk) is derived from it
# there, once, and both roots inherit the same value. The apk target keeps
# deriving the apk era exactly as before, whatever the environment says.
if [ "$TARGET" = sdk-parity ]; then
    TG_PACKAGE_FORMAT="${TG_PACKAGE_FORMAT:-apk}"
    export TG_PACKAGE_FORMAT
fi

# SOURCE_DATE_EPOCH is exported BEFORE sourcing build-env so both roots get
# the identical epoch even though neither copy carries git history. An
# environment value always wins; the git derivation is best-effort so a
# checkout without usable git metadata (act job containers, clean-root
# copies) fails with a message naming what to export, instead of dying
# mid-pipeline with git's own fatal error before anything is compared.
if [ -z "${SOURCE_DATE_EPOCH:-}" ]; then
    SOURCE_DATE_EPOCH="$(git -C "$REPO_ROOT" log -1 --format=%ct HEAD 2>/dev/null || true)"
    if [ -n "$SOURCE_DATE_EPOCH" ]; then
        export SOURCE_DATE_EPOCH
    else
        echo "ERROR: SOURCE_DATE_EPOCH is not set and $REPO_ROOT has no usable git history." >&2
        echo "       Export SOURCE_DATE_EPOCH (and TG_GIT_COMMIT), e.g. from the triggering" >&2
        echo "       commit in CI — see .ngit/act/workflows/repro-check.yml for the cascade." >&2
        exit 1
    fi
fi
TG_ROOT="$REPO_ROOT"
export TG_ROOT
# shellcheck source=../packaging/build-env.sh
. "$REPO_ROOT/packaging/build-env.sh"

# One version knob (#941): resolve through tg_version (TG_VERSION > VERSION
# file) ONCE here, then pin the string into both roots the way
# SOURCE_DATE_EPOCH is pinned — the roots must build the identical version
# whether or not the override came from the environment.
PKG_VERSION="${PKG_VERSION:-$(tg_version)}"

# GitCommit is stamped from the enclosing repository, not a placeholder: the
# release lane stamps the same first-8-char commit through the same helper
# (tg_git_commit), so a harness build and a release build of one commit embed the same
# commit and can produce identical bytes. TG_GIT_COMMIT still wins if set.
# Resolved here, once, before either clean root is built, so both roots get
# the identical value even though neither copy carries git metadata.
TG_GIT_COMMIT="${TG_GIT_COMMIT:-$(tg_git_commit)}"
export TG_GIT_COMMIT

case "$ARCH" in
    x86_64)                GOARCH=amd64;      SDK_TARGET=x86-64 ;;
    aarch64_cortex-a53)    GOARCH=arm64;      SDK_TARGET=mediatek-filogic ;;
    aarch64_cortex-a72)    GOARCH=arm64;      SDK_TARGET=bcm27xx-bcm2711 ;;
    arm_cortex-a7)         GOARCH=arm; GOARM=7; SDK_TARGET=bcm27xx-bcm2709 ;;
    mips_24kc)             GOARCH=mips; GOMIPS=softfloat; SDK_TARGET=ath79-generic ;;
    mipsel_24kc)           GOARCH=mipsle; GOMIPS=softfloat; SDK_TARGET=ramips-mt7621 ;;
    *) echo "unsupported arch $ARCH" >&2; exit 2 ;;
esac

BASE="$(mktemp -d -t tg-repro.XXXXXX)"
cleanup() {
    if [ "${KEEP:-0}" = "1" ]; then
        echo "KEEP=1 - roots kept under $BASE"
        return 0
    fi
    # Go marks extracted module files read-only; without this a non-root
    # user cannot delete them, the EXIT trap's rm fails, and its failure
    # masks the harness verdict (exit 1 despite REPRODUCIBLE: YES).
    chmod -R u+w "$BASE" 2>/dev/null || true
    rm -rf "$BASE"
}
trap cleanup EXIT

TREE_TAR="$BASE/tree.tgz"
tar czf "$TREE_TAR" -C "$REPO_ROOT" \
    --exclude=./.git --exclude=./bin --exclude=./artifacts \
    --exclude='./packaging/*.ipk' \
    --exclude=./node_modules --exclude=./*.tgz .

for x in a b; do
    ROOT="$BASE/$x"
    mkdir -p "$ROOT/tree" "$ROOT/home"
    tar xzf "$TREE_TAR" -C "$ROOT/tree"
done
rm -f "$TREE_TAR"

run_in_root() {
    ROOT="$1"
    # What to build in this root: the target itself, except that sdk-parity
    # runs two different builds — the SDK package in root a, the normal
    # build's binaries in root b — and compares them against each other.
    what="${2:-$TARGET}"
    (
        cd "$ROOT/tree"
        export HOME="$ROOT/home"
        export PATH="$TG_TOOLS/go/bin:$TG_TOOLS/node/bin:$PATH"
        export GOCACHE="$ROOT/home/.cache/go-build"
        export GOMODCACHE="$ROOT/home/go/pkg/mod"
        export npm_config_cache="$ROOT/home/.npm"
        export TG_STRICT_INPUTS=1
        case "$what" in
            binaries)
                mkdir -p out
                LDFLAGS="$(go_ldflags "$PKG_VERSION")"
                CLI_LDFLAGS="$(cli_ldflags "$PKG_VERSION")"
                # Package mode, never `main.go`: file mode compiles ONLY that
                # file, so package-main symbols living in siblings
                # (startup_gate.go since #589) are undefined and the gate is
                # red for a reason that is not reproducibility.
                CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH GOARM=${GOARM:-} GOMIPS=${GOMIPS:-} \
                  go build -C src -o "$ROOT/out/tollgate-wrt" \
                  -trimpath -buildvcs=false -ldflags="$LDFLAGS" .
                CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH GOARM=${GOARM:-} GOMIPS=${GOMIPS:-} \
                  go build -C src/cmd/tollgate-cli -o "$ROOT/out/tollgate" \
                  -trimpath -buildvcs=false -ldflags="$CLI_LDFLAGS"
                # The CVM daemon: third contract binary (no version ldflags —
                # its identity travels in the CEP-6 announcement pubkey).
                # Strip-only -s -w, like its siblings: the SDK used to strip
                # it for us (rstrip → sstrip, 12.2 → 9.1 MB on mipsel) and
                # an SDK that no longer rewrites binaries means the recipe
                # must do its own stripping — an unstripped daemon would
                # ship 3 MB larger than before.
                # T=binaries compares the full shipped set; the contract
                # fence (check-build-contract.py) keeps this list honest.
                CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH GOARM=${GOARM:-} GOMIPS=${GOMIPS:-} \
                  go build -C src/cmd/tollgate-cvm -o "$ROOT/out/tollgate-cvm" \
                  -trimpath -buildvcs=false -ldflags="-s -w"
                ;;
            portal)
                PORTAL_DIR="$ROOT/portal-src" OUTPUT_DIR="$ROOT/out-portal" \
                  bash packaging/portal-build.sh
                ;;
            ipk)
                ARCH="$ARCH" PKG_VERSION="$PKG_VERSION" \
                  bash packaging/local-build-ipk.sh
                mkdir -p "$ROOT/out"
                cp "packaging/tollgate-wrt_${PKG_VERSION}_${ARCH}.ipk" "$ROOT/out/"
                ;;
            ipk-upx)
                UPX_DIR="$(bash scripts/fetch-upx.sh)"
                export UPX_BIN="$UPX_DIR/upx"
                ARCH="$ARCH" PKG_VERSION="$PKG_VERSION" USE_UPX=1 UPX_FLAGS="--ultra-brute" \
                  bash packaging/local-build-ipk.sh
                mkdir -p "$ROOT/out"
                cp "packaging/tollgate-wrt_${PKG_VERSION}_${ARCH}.ipk" "$ROOT/out/"
                ;;
            apk|sdk-parity)
                # apk: the apk era, as always. sdk-parity: the era
                # TG_PACKAGE_FORMAT selected (SDK_RELEASE followed it when
                # build-env.sh was sourced, so the tag and the image agree).
                fmt=apk
                if [ "$what" = sdk-parity ]; then fmt="$TG_PACKAGE_FORMAT"; fi
                ARTIFACT_DIR="$ROOT/art" PACKAGE_FORMAT="$fmt" PACKAGE_VERSION="$PKG_VERSION" \
                  SDK_TAG="${SDK_TARGET}-${SDK_RELEASE}" \
                  bash scripts/build-sdk-package.sh || { tail -30 "$ROOT"/art/*/build.log; exit 1; }
                mkdir -p "$ROOT/out"
                find "$ROOT/art" -name "tollgate-wrt*.${fmt}" -exec cp {} "$ROOT/out/" \;
                ;;
            *) echo "unknown target $what" >&2; exit 2 ;;
        esac
    )
}

# Unpack a built package's payload tree (sdk-parity). .ipk is tar.gz inside
# tar.gz; an .apk is APK v3 (ADB), which no tar can read, so it is extracted
# with the apk-tools of the SAME digest-pinned SDK image that built it — as
# the invoking user, so the roots stay deletable by the EXIT trap.
extract_payload() {
    pkg="$1"
    dest="$2"
    mkdir -p "$dest"
    case "$pkg" in
        *.ipk)
            ctl="$(mktemp -d "$BASE/payload.XXXXXX")"
            tar xzf "$pkg" -C "$ctl"
            tar xzf "$ctl/data.tar.gz" -C "$dest"
            rm -rf "$ctl"
            ;;
        *.apk)
            docker run --rm -u "$(id -u):$(id -g)" \
                -v "$pkg":/pkg.apk:ro -v "$dest":/payload \
                "$SDK_IMAGE" \
                /builder/staging_dir/host/bin/apk extract --allow-untrusted --no-chown \
                --destination /payload /pkg.apk >/dev/null
            ;;
        *) echo "extract_payload: unsupported package $pkg" >&2; return 1 ;;
    esac
}

artifact_for() {
    ROOT="$BASE/$1"
    case "$TARGET" in
        binaries) printf '%s\n' "$ROOT/out/tollgate-wrt" "$ROOT/out/tollgate" "$ROOT/out/tollgate-cvm" ;;
        portal)   printf '%s\n' "$ROOT/out-portal" ;;
        apk)      find "$ROOT/out" -name 'tollgate-wrt*.apk' -type f | sort ;;
        *)        printf '%s\n' "$ROOT/out/tollgate-wrt_${PKG_VERSION}_${ARCH}.ipk" ;;
    esac
}

# The path a target searches under one root, for the "matched nothing" report.
artifact_desc() {
    ROOT="$BASE/$1"
    case "$TARGET" in
        binaries) printf '%s' "$ROOT/out/tollgate-wrt, $ROOT/out/tollgate and $ROOT/out/tollgate-cvm" ;;
        portal)   printf '%s' "$ROOT/out-portal" ;;
        apk)      printf '%s' "$ROOT/out/tollgate-wrt*.apk" ;;
        *)        printf '%s' "$ROOT/out/tollgate-wrt_${PKG_VERSION}_${ARCH}.ipk" ;;
    esac
}

if [ "$TARGET" = sdk-parity ]; then
    echo "=== reproducibility test: target=sdk-parity arch=$ARCH era=$TG_PACKAGE_FORMAT epoch=$SOURCE_DATE_EPOCH"
    echo "=== build 1/2 (the SDK package)"
    run_in_root "$BASE/a" sdk-parity
    echo "=== build 2/2 (the normal build)"
    run_in_root "$BASE/b" binaries
else
    echo "=== reproducibility test: target=$TARGET arch=$ARCH epoch=$SOURCE_DATE_EPOCH"
    echo "=== build 1/2"
    run_in_root "$BASE/a"
    echo "=== build 2/2"
    run_in_root "$BASE/b"
fi

fail=0
# Artifact pairs actually compared. REPRODUCIBLE: YES is gated on this counter
# so that a target whose artifact glob matched nothing can never pass
# vacuously: "we compared nothing and found no differences" is not evidence.
comparisons=0

# A root that yields no artifact is a failed check, not a pass. An artifact
# glob with no matches (the apk target) or an empty portal output directory
# leaves the two builds uncompared, which is exactly the state this script
# exists to rule out.
no_artifacts() {
    echo "no artifacts found for target=$TARGET: $1" >&2
    fail=1
}

if [ "$TARGET" = portal ]; then
    for x in a b; do
        PORTAL_OUT="$BASE/$x/out-portal"
        files=0
        if [ -d "$PORTAL_OUT" ]; then
            files="$(find "$PORTAL_OUT" -type f | wc -l)"
        fi
        # Hash a non-empty tree or nothing at all: an empty tree hashes to the
        # same constant in both roots and would report REPRODUCIBLE: YES.
        if [ "$files" -eq 0 ]; then
            no_artifacts "build $x produced no files under $PORTAL_OUT (nothing to hash)"
        fi
    done
    if [ "$fail" = 0 ]; then
        h1="$(cd "$BASE/a/out-portal" && find . -type f | sort | xargs sha256sum | sha256sum | awk '{print $1}')"
        h2="$(cd "$BASE/b/out-portal" && find . -type f | sort | xargs sha256sum | sha256sum | awk '{print $1}')"
        comparisons=$((comparisons + 1))
        echo "BUILD 1 (tree hash): $h1"
        echo "BUILD 2 (tree hash): $h2"
        if [ "$h1" != "$h2" ]; then
            echo "MISMATCH in portal tree - diffing:"
            diff -r "$BASE/a/out-portal" "$BASE/b/out-portal" | head -40 || true
            fail=1
        fi
    fi
elif [ "$TARGET" = sdk-parity ]; then
    # Root a built the SDK package; root b built the binaries. The package's
    # payload must equal the normal build binary for binary — the whole
    # contract set, so a package that silently stopped shipping one fails
    # here instead of passing on the two that remain.
    pkg="$(find "$BASE/a/out" -type f -name "tollgate-wrt*.${TG_PACKAGE_FORMAT}" 2>/dev/null | sort | head -n1)"
    if [ -z "$pkg" ] || [ ! -s "$pkg" ]; then
        no_artifacts "build a produced no tollgate-wrt*.${TG_PACKAGE_FORMAT} package (did the SDK build fail?)"
    fi
    for b in tollgate-wrt tollgate tollgate-cvm; do
        [ -s "$BASE/b/out/$b" ] || no_artifacts "build b produced no $b (the normal build)"
    done
    if [ "$fail" = 0 ]; then
        SDK_IMAGE="$(sdk_image_ref "$SDK_TARGET" "$TG_PACKAGE_FORMAT")"
        echo "SDK package: ${pkg##*/}  (root a: $SDK_IMAGE)"
        if ! extract_payload "$pkg" "$BASE/a/payload"; then
            no_artifacts "the payload of ${pkg##*/} could not be extracted (.apk: docker run of $SDK_IMAGE; .ipk: tar)"
        else
            for b in tollgate-wrt tollgate tollgate-cvm; do
                p="$BASE/a/payload/usr/bin/$b"
                if [ ! -s "$p" ]; then
                    no_artifacts "the package payload has no usr/bin/$b"
                    continue
                fi
                s1="$(sha256sum "$p" | awk '{print $1}')"
                s2="$(sha256sum "$BASE/b/out/$b" | awk '{print $1}')"
                comparisons=$((comparisons + 1))
                echo "BUILD 1 (in the SDK package): $b  $s1"
                echo "BUILD 2 (normal build):        $b  $s2"
                if [ "$s1" != "$s2" ]; then
                    echo "MISMATCH on $b — the SDK package does not ship the normal build's bytes; diagnosing:"
                    # Diagnostics only: cmp (1 on difference) and `go version -m`
                    # (1 on an unreadable binary — the sstrip case) must not end
                    # the run under pipefail before the verdict is printed.
                    ls -l "$p" "$BASE/b/out/$b" | awk '{print "  " $5 " bytes  " $9}'
                    cmp "$p" "$BASE/b/out/$b" 2>&1 | head -1 | sed 's/^/  /' || true
                    if command -v go >/dev/null 2>&1; then
                        go version -m "$p" 2>&1 | head -2 | sed 's/^/  in-package: /' || true
                        go version -m "$BASE/b/out/$b" 2>&1 | head -2 | sed 's/^/  normal:    /' || true
                    fi
                    echo "  likely cause: the SDK rewrote the staged binary after Package/install (rstrip.sh runs"
                    echo "  sstrip -z on every ELF file) — packaging/Makefile must keep RSTRIP disabled for it."
                    fail=1
                fi
            done
        # All three contract binaries must have been compared: a payload that
        # lacked one is a failed check, never a two-out-of-three pass.
        if [ "$comparisons" -ne 3 ]; then
            echo "sdk-parity compared $comparisons of 3 contract binaries - refusing to report REPRODUCIBLE" >&2
            fail=1
        fi
        fi
    fi
else
    mapfile -t arts_a < <(artifact_for a)
    mapfile -t arts_b < <(artifact_for b)
    if [ "${#arts_a[@]}" -eq 0 ]; then
        no_artifacts "build a matched nothing under $(artifact_desc a)"
    fi
    if [ "${#arts_b[@]}" -eq 0 ]; then
        no_artifacts "build b matched nothing under $(artifact_desc b)"
    fi
    # Equal counts, checked in both directions: a pair that does not line up
    # file for file has not been compared, and the loop below would silently
    # compare a subset of one root against a subset of the other.
    if [ "${#arts_a[@]}" -gt "${#arts_b[@]}" ]; then
        echo "artifact count mismatch for target=$TARGET: build a produced ${#arts_a[@]}, build b only ${#arts_b[@]}" >&2
        fail=1
    fi
    if [ "${#arts_b[@]}" -gt "${#arts_a[@]}" ]; then
        echo "artifact count mismatch for target=$TARGET: build b produced ${#arts_b[@]}, build a only ${#arts_a[@]}" >&2
        fail=1
    fi
    if [ "$fail" = 0 ]; then
        for i in "${!arts_a[@]}"; do
            s1="$(sha256sum "${arts_a[$i]}" | awk '{print $1}')"
            s2="$(sha256sum "${arts_b[$i]}" | awk '{print $1}')"
            comparisons=$((comparisons + 1))
            echo "BUILD 1: ${arts_a[$i]##*/}  $s1"
            echo "BUILD 2: ${arts_b[$i]##*/}  $s2"
            if [ "$s1" != "$s2" ]; then
                echo "MISMATCH on ${arts_a[$i]##*/} - diagnosing:"
                cmp "${arts_a[$i]}" "${arts_b[$i]}" || true
                command -v diffoscope >/dev/null 2>&1 && diffoscope "${arts_a[$i]}" "${arts_b[$i]}" | head -60
                fail=1
            fi
        done
    fi
fi

# Last line of defence: the all-clear requires at least one real comparison.
if [ "$fail" = 0 ] && [ "$comparisons" -eq 0 ]; then
    echo "no comparisons were made for target=$TARGET - refusing to report REPRODUCIBLE" >&2
    fail=1
fi

echo
if [ "$fail" = 0 ]; then
    echo "compared $comparisons artifact pair(s)"
    echo "REPRODUCIBLE: YES"
else
    echo "REPRODUCIBLE: NO"
    KEEP=1
    cleanup
    trap - EXIT
    exit 1
fi
