#!/bin/sh
# Read (or verify) the official Go toolchain of an OpenWrt release.
#
# The OpenWrt SDK does not pin a Go version itself: its packages feed does.
# Every release line has a feed branch (openwrt/packages "openwrt-<series>")
# whose lang/golang defines the toolchain that line builds Go packages with,
# and every point release publishes that toolchain to
# downloads.openwrt.org/releases/<release>/packages/ — the exact feed the
# digest-pinned SDK image resolves against. This script reads both, so the
# manifest's view (packaging/build-inputs.json .openwrt_sdk.go_per_release
# and .go.version) is never trusted blindly: it can always be re-derived
# from the SDK's own sources.
#
#   print <series>       official golang on the feed branch of a release
#                        line (e.g. 24.10 -> branch openwrt-24.10). This is
#                        the alignment target: what the next point release
#                        of that line will build with.
#   released [release]   golang actually published in the released feed of a
#                        point release (default: the manifest's pinned
#                        .openwrt_sdk.release). This is the ground truth of
#                        the digest-pinned SDK image.
#   check                verify the manifest against the live sources: every
#                        go_per_release entry must match its feed branch
#                        (openwrt/packages "openwrt-<series>"), the pinned
#                        .go.version must match the released feed of the
#                        pinned SDK release, and the pinned tarball sha256
#                        must be the one go.dev/dl publishes for that version.
#                        Prints both sides of every pin; exit 1 on drift.
#                        Read-only, anonymous HTTPS (no credentials). Also
#                        reachable as `make audit-feeds`; the pre-commit hook
#                        and both repro-check lanes run this same check.
#   update               rewrite drifted go_per_release entries from the
#                        live branches. The .go.version pin is NOT touched —
#                        bumping the build toolchain is an intentional
#                        decision (see docs/reproducible-builds.md).
#
# Requirements: curl, jq (same as scripts/update-build-inputs.sh).
#
# Feed layouts handled:
#   <= 24.10 (single version): lang/golang/golang/Makefile carries
#     GO_VERSION_MAJOR_MINOR / GO_VERSION_PATCH.
#   >= 25.12 (multi version): lang/golang/golang-values.mk carries
#     GO_DEFAULT_VERSION=<major.minor>, and the per-version directory
#     lang/golang/golang<major.minor>/Makefile carries GO_VERSION_PATCH
#     (and GO_VERSION_RC for pre-releases).
set -eu

MODE="${1:-check}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
TG_ROOT="$SCRIPT_DIR/.."
export TG_ROOT
. "$TG_ROOT/packaging/build-env.sh"

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

usage() {
    sed -n '2,40p' "$0" | sed 's/^# \{0,1\}//' >&2
    exit 2
}

feed_raw() { # <branch> <path>
    curl -sf --max-time 30 "https://raw.githubusercontent.com/openwrt/packages/$1/$2" || true
}

mk_var() { # <makefile-text> <VAR>
    printf '%s' "$1" | sed -n "s/^$2:=\(.*\)\$/\1/p" | head -1
}

# Official golang of a release line's feed branch. Prints empty (rather than
# dying) when the branch is unreachable, so check can report it as drift.
branch_go() { # <series>
    _branch="openwrt-$1"
    _values="$(feed_raw "$_branch" lang/golang/golang-values.mk)"
    _mm="$(mk_var "$_values" GO_DEFAULT_VERSION)"
    if [ -n "$_mm" ]; then
        _mf="$(feed_raw "$_branch" "lang/golang/golang$_mm/Makefile")"
        _rc="$(mk_var "$_mf" GO_VERSION_RC)"
        _patch="$(mk_var "$_mf" GO_VERSION_PATCH)"
        if [ -n "$_rc" ]; then printf '%s.0rc%s' "$_mm" "$_rc"
        elif [ -n "$_patch" ]; then printf '%s.%s' "$_mm" "$_patch"
        else printf '%s' "$_mm"; fi
    else
        _mf="$(feed_raw "$_branch" lang/golang/golang/Makefile)"
        _mm="$(mk_var "$_mf" GO_VERSION_MAJOR_MINOR)"
        [ -n "$_mm" ] || return 1
        _patch="$(mk_var "$_mf" GO_VERSION_PATCH)"
        if [ -n "$_patch" ]; then printf '%s.%s' "$_mm" "$_patch"
        else printf '%s' "$_mm"; fi
    fi
}

# golang published in the released feed a point release's SDK resolves
# against. The version is arch-independent; x86_64 always exists.
released_go() { # <release>
    _url="https://downloads.openwrt.org/releases/$1/packages/x86_64/packages/"
    _listing="$(curl -sf --max-time 30 "$_url" || true)"
    [ -n "$_listing" ] || return 1
    # golang_1.21.13-1_x86_64.ipk (<= 24.10) / golang1.26-1.26.8-r1.apk
    # (>= 25.12). Sibling packages (golang-doc, golang-github-*, …) carry
    # the same version; sort -u collapses them.
    printf '%s' "$_listing" \
        | grep -oE 'golang(_[0-9]+\.[0-9]+\.[0-9]+|[0-9]+\.[0-9]+-[0-9]+\.[0-9]+\.[0-9]+)-' \
        | sed -e 's/^golang_//' -e 's/^golang[0-9.]*-//' -e 's/-$//' \
        | sort -u | head -1
}

drift=0
report() { # <what> <manifest> <live>
    if [ "$2" != "$3" ]; then
        drift=$((drift + 1))
        printf 'DRIFT %s: manifest=%s live=%s\n' "$1" "$2" "$3" >&2
    else
        printf 'OK    %s: manifest=%s live=%s\n' "$1" "$2" "$3"
    fi
}

# go.dev/dl's own listing is where a reproducer gets the tarball, so it is
# the authority for the digest the manifest pins (the same source
# scripts/update-build-inputs.sh takes it from). Prints empty when the
# version or the listing is unreachable.
godev_sha() { # <version>
    curl -sf --max-time 30 "https://go.dev/dl/?mode=json&include=all" \
        | jq -r --arg v "go$1" '.[] | select(.version==$v) | .files[]
          | select(.filename==($v + ".linux-amd64.tar.gz")) | .sha256' || true
}

map_series() { # series keys of go_per_release, comment fields skipped
    jq -r '.openwrt_sdk.go_per_release | keys[] | select(startswith("_") | not)' "$TG_BUILD_INPUTS"
}

case "$MODE" in
print)
    [ $# -ge 2 ] || usage
    _v="$(branch_go "$2")" || true
    [ -n "$_v" ] || tg_die "cannot resolve the official golang for openwrt/$2 (branch or feed layout not found)"
    printf '%s\n' "$_v"
    ;;
released)
    _rel="${2:-$SDK_RELEASE}"
    _v="$(released_go "$_rel")" || true
    [ -n "$_v" ] || tg_die "cannot resolve the golang published in the released feed of OpenWrt $_rel"
    printf '%s\n' "$_v"
    ;;
check|update)
    for _series in $(map_series); do
        _live="$(branch_go "$_series")" || true
        _pinned="$(jq -r --arg s "$_series" '.openwrt_sdk.go_per_release[$s]' "$TG_BUILD_INPUTS")"
        if [ "$MODE" = update ] && [ -n "$_live" ] && [ "$_live" != "$_pinned" ]; then
            jq --arg s "$_series" --arg v "$_live" \
                '.openwrt_sdk.go_per_release[$s] = $v' "$TG_BUILD_INPUTS" > "$TMP/bi.json" \
                && mv "$TMP/bi.json" "$TG_BUILD_INPUTS"
            printf 'UPDATED go_per_release %s -> %s\n' "$_series" "$_live"
        else
            report "sdk_go:$_series (openwrt/packages openwrt-$_series)" "$_pinned" "${_live:-<unreachable>}"
        fi
    done

    # The active pin must follow the SDK release actually in use.
    _series="$(sdk_series "$SDK_RELEASE")"
    _pinned="$(jq -r --arg s "$_series" '.openwrt_sdk.go_per_release[$s] // empty' "$TG_BUILD_INPUTS")"
    [ -n "$_pinned" ] || tg_die "go_per_release has no entry for '$_series' (the series of the pinned SDK release $SDK_RELEASE) — add one"
    _released="$(released_go "$SDK_RELEASE")" || true
    report "go-version-vs-sdk:$SDK_RELEASE (released feed)" "$GO_VERSION" "${_released:-<unreachable>}"

    if [ "$_pinned" != "$_released" ] && [ -n "$_released" ]; then
        printf 'NOTE sdk_go:%s: branch head %s is ahead of the released %s feed (%s) — the next point release of that line picks it up.\n' \
            "$_series" "$_pinned" "$SDK_RELEASE" "$_released"
    fi

    # The tarball digest is the other half of the pin: the manifest names the
    # exact bytes every lane builds with. A digest copied from another
    # release, or a version go.dev no longer lists, is drift like any other.
    _pin_url="$(jq -r '.go.tarball_linux_amd64.url' "$TG_BUILD_INPUTS")"
    _pin_sha="$(jq -r '.go.tarball_linux_amd64.sha256' "$TG_BUILD_INPUTS")"
    _live_sha="$(godev_sha "$GO_VERSION")"
    report "go-tarball-url:go$GO_VERSION" "$_pin_url" "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz"
    report "go-tarball-sha256:go$GO_VERSION (go.dev/dl)" "$_pin_sha" "${_live_sha:-<unreachable>}"

    if [ "$drift" -gt 0 ]; then
        printf '%d pin(s) drifted from the live sources. Cure: scripts/sdk-go-version.sh update (the feed map), plus the intentional .go.version bump and its go.dev/dl tarball digest (docs/reproducible-builds.md, "Updating pinned versions intentionally").\n' "$drift" >&2
        exit 1
    fi
    echo "SDK Go pins match the live OpenWrt feeds; the tarball digest matches go.dev/dl."
    ;;
*)
    usage
    ;;
esac
