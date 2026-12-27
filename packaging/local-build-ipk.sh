#!/usr/bin/env bash
# Local .ipk builder — replicates CI pipeline for one architecture.
# Usage: [ARCH=… TG_VERSION=… PKG_VERSION=…] bash packaging/local-build-ipk.sh
# Deterministic given the inputs pinned in packaging/build-inputs.json.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$REPO_ROOT"

# Reproducible-build environment: pinned tool versions, SOURCE_DATE_EPOCH,
# BUILD_TIME_UTC, ldflags helpers (packaging/build-env.sh).
# shellcheck source=build-env.sh
. "$REPO_ROOT/packaging/build-env.sh"

PKG_NAME="tollgate-wrt"
# One version knob (#941): TG_VERSION overrides the ldflags stamp, the
# package version and the __TOLLGATE_VERSION__ marker together; the
# repository-root VERSION file is the fallback (build-env.sh tg_version).
# PKG_VERSION stays as the package-only legacy override and feeds the
# ldflags too, so stamp and package cannot diverge in this script —
# the post-build fence below asserts it.
PKG_VERSION="${PKG_VERSION:-$(tg_version)}"
ARCH="${ARCH:-aarch64_cortex-a53}"

case "$ARCH" in
  aarch64_cortex-a53|aarch64_cortex-a72) COMPILE_KEY="arm64";      GOARCH="arm64" ;;
  arm_cortex-a7)                         COMPILE_KEY="armv7";      GOARCH="arm"; GOARM="7" ;;
  mipsel_24kc)                           COMPILE_KEY="mipsle-sf";  GOARCH="mipsle"; GOMIPS="softfloat" ;;
  mips_24kc)                             COMPILE_KEY="mips-sf";    GOARCH="mips"; GOMIPS="softfloat" ;;
  x86_64)                                COMPILE_KEY="amd64";      GOARCH="amd64" ;;
  *) echo "ERROR: unsupported ARCH=$ARCH" >&2; exit 1 ;;
esac
GOARM="${GOARM:-}"; GOMIPS="${GOMIPS:-}"

# The portal JS bundles, admin SPA and rpcd plugin are build products
# staged by `make portal-build` (packaging/portal-build.sh); a clean
# checkout keeps only the committed portal shell (splash.html et al.) and
# none of the built bytes (#335). Packaging without them ships an .ipk
# whose captive portal renders nothing — refuse early, before any
# toolchain work. The guest SPA has no index.html on purpose (its pages
# are splash.html/balance.html/404.html), so the staged-content check for
# it is the JS bundle set itself.
if ! ls packaging/files/tollgate-captive-portal-site/assets/*.js >/dev/null 2>&1; then
    echo "ERROR: no JS bundles under packaging/files/tollgate-captive-portal-site/assets/ —" >&2
    echo "       run 'make portal-build' first (only the committed shell is present; the" >&2
    echo "       portal would render nothing)." >&2
    exit 1
fi
for staged in \
    "tollgate-admin/index.html" \
    "etc/uci-defaults/999-tollgate-admin-setup" \
    "usr/libexec/rpcd/tollgate" \
    "usr/share/rpcd/acl.d/tollgate.json"
do
    if [ ! -e "packaging/files/$staged" ]; then
        echo "ERROR: packaging/files/$staged is missing — run 'make portal-build' first." >&2
        echo "       A clean checkout has no built portal/admin bundles (#335); without" >&2
        echo "       this step the .ipk would ship a captive portal that renders nothing." >&2
        exit 1
    fi
done

GO_BIN="${GO_BIN:-go}"
ACTIVE_GO="$("$GO_BIN" version | awk '{print $3}')"
if [ "$ACTIVE_GO" != "go$GO_VERSION" ]; then
  if [ "${TG_ALLOW_GO_MISMATCH:-0}" = "1" ]; then
    echo "WARNING: go $ACTIVE_GO != pinned $GO_VERSION (TG_ALLOW_GO_MISMATCH=1); output NOT reproducible" >&2
  else
    echo "ERROR: go $ACTIVE_GO does not match pinned GO_VERSION=$GO_VERSION." >&2
    echo "Install the pinned toolchain (see packaging/build-inputs.json) or set GO_BIN." >&2
    echo "Set TG_ALLOW_GO_MISMATCH=1 to proceed anyway (non-reproducible)." >&2
    exit 1
  fi
fi

TG_GIT_COMMIT="${TG_GIT_COMMIT:-$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || printf 'unknown\n')}"
export TG_GIT_COMMIT

echo "=== Building Go binaries (GOOS=linux GOARCH=$GOARCH, SOURCE_DATE_EPOCH=$SOURCE_DATE_EPOCH) ==="

LDFLAGS="$(go_ldflags "$PKG_VERSION")"
# The tollgate CLI is a separate Go module (module tollgate-cli) that does
# not link the src/cli package, so its version must be injected via main.version.
CLI_LDFLAGS="$(cli_ldflags "$PKG_VERSION")"

mkdir -p "bin/$COMPILE_KEY"

CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH GOARM=$GOARM GOMIPS=$GOMIPS \
  "$GO_BIN" build -C src -o "$REPO_ROOT/bin/$COMPILE_KEY/tollgate-wrt" \
  -trimpath -buildvcs=false -ldflags="$LDFLAGS" .

CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH GOARM=$GOARM GOMIPS=$GOMIPS \
  "$GO_BIN" build -C src/cmd/tollgate-cli -o "$REPO_ROOT/bin/$COMPILE_KEY/tollgate" \
  -trimpath -buildvcs=false -ldflags="$CLI_LDFLAGS"

# The CVM control-plane daemon is likewise its own module. No version
# ldflags: its build identity travels in the CEP-6 announcement's pubkey, and
# no caller authenticates on a version string. Strip-only -s -w like its
# siblings (the SDK lane used to strip it for us via rstrip/sstrip; with
# RSTRIP off in packaging/Makefile every lane strips its own).
CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH GOARM=$GOARM GOMIPS=$GOMIPS \
  "$GO_BIN" build -C src/cmd/tollgate-cvm -o "$REPO_ROOT/bin/$COMPILE_KEY/tollgate-cvm" \
  -trimpath -buildvcs=false -ldflags="-s -w"

# #941: the rc5 package shipped a binary stamped from a lagged VERSION
# file. Assert the stamp landed before any UPX pass hides the strings.
tg_assert_version_consistency "$REPO_ROOT/bin/$COMPILE_KEY/tollgate-wrt" "$PKG_VERSION"
tg_assert_version_consistency "$REPO_ROOT/bin/$COMPILE_KEY/tollgate" "$PKG_VERSION"

ls -lh "bin/$COMPILE_KEY/"

if [ "${USE_UPX:-0}" = "1" ]; then
  UPX_BIN="${UPX_BIN:-upx}"
  UPX_FLAGS="${UPX_FLAGS:---ultra-brute}"
  command -v "$UPX_BIN" >/dev/null 2>&1 || { echo "ERROR: USE_UPX=1 but $UPX_BIN not found" >&2; exit 1; }
  ACTIVE_UPX="$("$UPX_BIN" --version 2>/dev/null | head -1 | awk '{print $2}')"
  if [ "$ACTIVE_UPX" != "$UPX_VERSION" ] && [ "${TG_ALLOW_UPX_MISMATCH:-0}" != "1" ]; then
    echo "ERROR: upx $ACTIVE_UPX != pinned $UPX_VERSION (packaging/build-inputs.json). Use scripts/fetch-upx.sh." >&2
    exit 1
  fi
  echo "=== Compressing with UPX $ACTIVE_UPX $UPX_FLAGS ==="
  "$UPX_BIN" --force $UPX_FLAGS "bin/$COMPILE_KEY/tollgate-wrt" "bin/$COMPILE_KEY/tollgate" >/dev/null
  ls -lh "bin/$COMPILE_KEY/"
fi

echo "=== Assembling payload ==="

PAYLOAD=$(mktemp -d)
trap 'rm -rf "$PAYLOAD"' EXIT

install -D -m 0755 "bin/$COMPILE_KEY/tollgate-wrt" "$PAYLOAD/usr/bin/tollgate-wrt"
install -D -m 0755 "bin/$COMPILE_KEY/tollgate"     "$PAYLOAD/usr/bin/tollgate"
install -D -m 0755 "bin/$COMPILE_KEY/tollgate-cvm" "$PAYLOAD/usr/bin/tollgate-cvm"

install -D -m 0755 packaging/files/etc/init.d/tollgate-wrt                           "$PAYLOAD/etc/init.d/tollgate-wrt"
install -D -m 0755 packaging/files/etc/init.d/tollgate-cvm                           "$PAYLOAD/etc/init.d/tollgate-cvm"
install -D -m 0755 packaging/files/etc/uci-defaults/90-tollgate-captive-portal-symlink "$PAYLOAD/etc/uci-defaults/90-tollgate-captive-portal-symlink"
# The setup script's version marker is the release version; substitute the
# placeholder exactly as the CI .ipk staging and the SDK Makefile do.
mkdir -p "$PAYLOAD/etc/uci-defaults"
sed "s|__TOLLGATE_VERSION__|$PKG_VERSION|g" \
  packaging/files/etc/uci-defaults/99-tollgate-setup > "$PAYLOAD/etc/uci-defaults/99-tollgate-setup"
chmod 0755 "$PAYLOAD/etc/uci-defaults/99-tollgate-setup"
install -D -m 0755 packaging/files/etc/uci-defaults/999-tollgate-admin-setup "$PAYLOAD/etc/uci-defaults/999-tollgate-admin-setup"
install -D -m 0755 packaging/files/usr/bin/tollgate-first-login-setup                "$PAYLOAD/usr/bin/tollgate-first-login-setup"
install -D -m 0755 packaging/files/usr/bin/tollgate-check-package-path               "$PAYLOAD/usr/bin/tollgate-check-package-path"
install -D -m 0755 packaging/files/usr/local/bin/tollgate-nds-preauth-render         "$PAYLOAD/usr/local/bin/tollgate-nds-preauth-render"
install -D -m 0755 packaging/files/usr/local/bin/tollgate-nft-interfaces-render      "$PAYLOAD/usr/local/bin/tollgate-nft-interfaces-render"
install -D -m 0755 packaging/files/usr/bin/tollgate-apply-ssl                        "$PAYLOAD/usr/bin/tollgate-apply-ssl"
install -D -m 0755 packaging/files/usr/bin/tollgate-remove-ssl                       "$PAYLOAD/usr/bin/tollgate-remove-ssl"
install -D -m 0644 packaging/files/usr/lib/tollgate/wallet-storage.sh                "$PAYLOAD/usr/lib/tollgate/wallet-storage.sh"
install -D -m 0644 packaging/files/lib/upgrade/keep.d/tollgate                        "$PAYLOAD/lib/upgrade/keep.d/tollgate"
install -D -m 0755 packaging/files/etc/hotplug.d/iface/95-tollgate-restart           "$PAYLOAD/etc/hotplug.d/iface/95-tollgate-restart"
install -D -m 0644 packaging/files/etc/nftables.d/00-tollgate-defs.nft               "$PAYLOAD/etc/nftables.d/00-tollgate-defs.nft"
install -D -m 0644 packaging/files/etc/nftables.d/20-nds-enforce.nft                 "$PAYLOAD/etc/nftables.d/20-nds-enforce.nft"
install -D -m 0644 packaging/files/etc/nftables.d/30-backend-firewall.nft            "$PAYLOAD/etc/nftables.d/30-backend-firewall.nft"
install -D -m 0644 packaging/files/etc/nftables.d/31-admin-board-not-guest-reachable.nft "$PAYLOAD/etc/nftables.d/31-admin-board-not-guest-reachable.nft"
install -D -m 0644 packaging/files/etc/nftables.d/32-luci-not-guest-reachable.nft   "$PAYLOAD/etc/nftables.d/32-luci-not-guest-reachable.nft"

# Man pages
mkdir -p "$PAYLOAD/usr/share/man/man8"
for f in packaging/files/man/man8/*.8; do
  install -D -m 0644 "$f" "$PAYLOAD/usr/share/man/man8/$(basename "$f")"
done

# Captive portal site
mkdir -p "$PAYLOAD/etc/tollgate/tollgate-captive-portal-site" \
         "$PAYLOAD/etc/tollgate/ecash" \
         "$PAYLOAD/etc/crontabs"
cp -r packaging/files/tollgate-captive-portal-site/. "$PAYLOAD/etc/tollgate/tollgate-captive-portal-site/"

# Admin board (Preact SPA) from the same pinned portal commit, served at the
# root of the dedicated uhttpd instance on :8090, from /www/tollgate.
mkdir -p "$PAYLOAD/www/tollgate"
cp -r packaging/files/tollgate-admin/. "$PAYLOAD/www/tollgate/"

# rpcd plugin + ACL backing the `tollgate` ubus object the board talks to.
install -D -m 0755 packaging/files/usr/libexec/rpcd/tollgate "$PAYLOAD/usr/libexec/rpcd/tollgate"
install -D -m 0644 packaging/files/usr/share/rpcd/acl.d/tollgate.json "$PAYLOAD/usr/share/rpcd/acl.d/tollgate.json"

# License
install -D -m 0644 LICENSE "$PAYLOAD/usr/share/doc/${PKG_NAME}/LICENSE"

# preinst and postinst scripts
if [ -f packaging/preinst ]; then
  cp packaging/preinst "$PAYLOAD/../preinst" 2>/dev/null || true
fi

echo "Payload tree:"
find "$PAYLOAD" -maxdepth 3 -type f | head -30
echo "..."

PACKAGE_FILENAME="${PKG_NAME}_${PKG_VERSION}_${ARCH}.ipk"
echo "=== Building .ipk: $PACKAGE_FILENAME ==="

# Normalize payload mtimes to SOURCE_DATE_EPOCH: the packer pins archive
# mtimes itself, but normalized source files keep any future packaging
# path (e.g. the OpenWrt SDK) byte-stable too.
normalize_mtime "$PAYLOAD"

# nodogsplash is a RUNTIME dependency, not a package this one supersedes: the
# module gates the network *through* the daemon and only ships files into its
# config/doc space. The defect was the missing DEPENDS -- and it showed on both
# lanes:
#
#   - apk lane (the SDK build we installed on hardware): the artifact carried
#     `depends:libc` and no `replaces:` field at all -- verified from the raw
#     `apk mkpkg` invocation in the build log -- so nothing pulled or retained
#     the daemon. After installing on a GL-MT3000 (OpenWrt 25.12.5) nodogsplash
#     was gone and the captive portal was down until it was reinstalled by
#     hand. Same failure class packaging/preinst already documents: an
#     undeclared runtime dependency that a maintainer script needs, ending in
#     the daemon being orphan-removed.
#   - opkg lane (.ipk): the recipes additionally stamped `Replaces: nodogsplash`
#     into the control file, where `Replaces` does supersede the named package.
#
# So: declare the daemon, never also claim to replace it. The dependency
# list for this lane is the DEPENDS below; packaging/Makefile owns the SDK
# lane's list, and tests/packaging/package-nodogsplash-dependency_test.sh
# fences every in-tree recipe against divergence.
#
# ca-bundle is the same class of defect: this module does money over TLS with
# Go's system root pool and no insecure escape hatch, so an image with no CA
# store cannot verify a single mint or Lightning connection. Declaring it here
# fixes an install on a box that can still reach the feed (opkg pulls the
# closure). It does NOT bootstrap a box that has no trust anchors at all --
# there, the first HTTPS fetch already fails verification and no dependency can
# repair it; README's "Installing on a box that cannot verify TLS" states the
# offline path (scp the files, install locally). Kept in step with the SDK
# recipe (packaging/Makefile) and asserted from the built control metadata by
# tests/packaging/apk-install-resolution_test.sh.
env \
  PKG_NAME="$PKG_NAME" \
  PKG_VERSION="$PKG_VERSION" \
  ARCH="$ARCH" \
  MAINTAINER="TollGate <tollgate@tollgate.me>" \
  LICENSE="GPL-3.0-only" \
  DEPENDS="libc, nodogsplash, jq, ca-bundle, ip-full" \
  PROVIDES="nodogsplash-files" \
  REPLACES="base-files" \
  DESCRIPTION="TollGate Basic Module for OpenWrt" \
  bash packaging/build-ipk.sh "$PAYLOAD" "packaging/$PACKAGE_FILENAME"

echo "=== Done ==="
ls -lh "packaging/$PACKAGE_FILENAME"
file "packaging/$PACKAGE_FILENAME"
