#!/bin/sh
# packaging/build-env.sh — canonical reproducible-build environment.
#
# Single source of truth for every byte-affecting build input. Source this
# from every build script; do NOT recompute versions, epochs, or ldflags
# independently elsewhere. See docs/reproducible-builds.md.
#
# POSIX sh compatible (sourced by bash and /bin/sh scripts alike).
#
# Exports:
#   TG_ROOT             repository root
#   SOURCE_DATE_EPOCH   deterministic epoch; env override wins, otherwise
#                       the TollGate HEAD commit timestamp (git %ct)
#   BUILD_TIME_UTC      human-readable UTC rendering of SOURCE_DATE_EPOCH
#   GO_VERSION NODE_VERSION NPM_VERSION UPX_VERSION
#   PORTAL_REPO PORTAL_COMMIT
#   TG_STRICT_INPUTS    "1" = die on any unpinned input (default when
#                       SOURCE_DATE_EPOCH came from the environment)
#
# Helpers (functions, not exports):
#   sdk_image_ref <target>     openwrt/sdk image pinned by digest
#   sdk_series <release>       release line of an OpenWrt release (25.12.0
#                              -> 25.12; the feed-branch name component)
#   sdk_go_version <release>   official Go of an OpenWrt release line, from
#                              .openwrt_sdk.go_per_release (audited against
#                              the live feed by scripts/sdk-go-version.sh)
#   go_ldflags  <pkg-version>  service binary ldflags (no wall clock)
#   cli_ldflags <pkg-version>  go_ldflags + main.version for the CLI module
#   tg_version                 release version for this build: TG_VERSION
#                              (the one documented override, #941) wins,
#                              the repository-root VERSION file is the
#                              fallback
#   tg_assert_version_consistency <binary> <expected-version>
#                              post-build fence (#941): the version the
#                              ldflags embedded must equal the version the
#                              package carries; warns by default, fails
#                              when TG_REQUIRE_VERSION_CONSISTENCY=1
#   tg_git_branch              branch of the enclosing repo; "main" when the
#                              checkout cannot name one (detached HEAD)
#   tg_git_commit              first 8 chars of HEAD of the enclosing repo (a
#                              fixed width, so a git-less lane can match it);
#                              "unknown" when there is no readable git history
#   normalize_mtime <path>...  recursive touch to SOURCE_DATE_EPOCH
#   tg_die <msg>               stderr + exit 1

# ---- locate repo -----------------------------------------------------------

# TG_ROOT may be pre-set by POSIX-sh callers (where $0 during sourcing is
# the caller's path, not this file's). Otherwise derive from $0, which is
# correct for the common `bash packaging/<script>` and direct invocations.
TG_ROOT="${TG_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
TG_BUILD_INPUTS="$TG_ROOT/packaging/build-inputs.json"

tg_die() { printf 'build-env: ERROR: %s\n' "$1" >&2; exit 1; }

# Pinned toolchains, when installed under TG_TOOLS, take precedence over
# whatever happens to be on PATH (see scripts/fetch-upx.sh, repro-test, and
# docs/reproducible-builds.md for the expected layout: TG_TOOLS/go/bin,
# TG_TOOLS/node/bin).
if [ -n "${TG_TOOLS:-}" ]; then
    for _d in "$TG_TOOLS/go/bin" "$TG_TOOLS/node/bin"; do
        [ -d "$_d" ] && case ":$PATH:" in
            *":$_d:"*) ;;
            *) PATH="$_d:$PATH" ;;
        esac
    done
    export PATH
fi

command -v jq >/dev/null 2>&1 || tg_die "jq is required to read $TG_BUILD_INPUTS"
[ -f "$TG_BUILD_INPUTS" ] || tg_die "missing $TG_BUILD_INPUTS"

# Locale and timezone affect tool output (collation order behind sort,
# tar member ordering, date rendering) and therefore artifact bytes.
# OpenWrt's own scripts/get_source_date_epoch.sh pins the same variables;
# same-host two-root repro tests cannot catch a locale difference.
LANG=C
LC_ALL=C
TZ=UTC
export LANG LC_ALL TZ

# ---- pinned tool versions --------------------------------------------------

GO_VERSION="$(jq -r '.go.version' "$TG_BUILD_INPUTS")"
NODE_VERSION="$(jq -r '.node.version' "$TG_BUILD_INPUTS")"
NPM_VERSION="$(jq -r '.npm.version' "$TG_BUILD_INPUTS")"
UPX_VERSION="$(jq -r '.upx.version' "$TG_BUILD_INPUTS")"
PORTAL_REPO="$(jq -r '.portal.repo' "$TG_BUILD_INPUTS")"
PORTAL_COMMIT="$(jq -r '.portal.commit' "$TG_BUILD_INPUTS")"
# Two pinned SDK eras (build-inputs.json .openwrt_sdk.releases): the apk-native
# 25.12 line (primary — the .go.version pin and released-feed audit track it)
# and the ipk/opkg 24.10 line for the installed base. Format selects the era.
sdk_release_for() {
    jq -r --arg f "${1:-apk}" '.openwrt_sdk.releases[$f].release // .openwrt_sdk.release // empty' "$TG_BUILD_INPUTS"
}
SDK_RELEASE="$(sdk_release_for "${TG_PACKAGE_FORMAT:-apk}")"

[ -n "$GO_VERSION" ] && [ "$GO_VERSION" != "null" ] || tg_die "go version missing from manifest"
[ -n "$PORTAL_COMMIT" ] && [ "$PORTAL_COMMIT" != "null" ] || tg_die "portal.commit missing from manifest"
# A pinned portal commit must look like a SHA, not a floating ref.
case "$PORTAL_COMMIT" in
    [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]*) ;;
    *) tg_die "portal.commit '$PORTAL_COMMIT' is not a git SHA — refusing floating ref" ;;
esac

export GO_VERSION NODE_VERSION NPM_VERSION UPX_VERSION PORTAL_REPO PORTAL_COMMIT

# ---- SOURCE_DATE_EPOCH -----------------------------------------------------

if [ -n "${SOURCE_DATE_EPOCH:-}" ]; then
    TG_STRICT_INPUTS="${TG_STRICT_INPUTS:-1}"
    export TG_STRICT_INPUTS
else
    if command -v git >/dev/null 2>&1 && git -C "$TG_ROOT" rev-parse HEAD >/dev/null 2>&1; then
        SOURCE_DATE_EPOCH="$(git -C "$TG_ROOT" log -1 --format=%ct HEAD)"
        [ -n "$SOURCE_DATE_EPOCH" ] || tg_die "could not read HEAD commit timestamp"
        export SOURCE_DATE_EPOCH
    else
        tg_die "SOURCE_DATE_EPOCH not set and no git history available to derive it; export it explicitly"
    fi
fi
case "$SOURCE_DATE_EPOCH" in
    ''|*[!0-9]*) tg_die "SOURCE_DATE_EPOCH must be a unix epoch integer, got '$SOURCE_DATE_EPOCH'" ;;
esac

# Human-readable, deterministic. GNU date first, BSD fallback.
BUILD_TIME_UTC="$(date -u -d "@$SOURCE_DATE_EPOCH" '+%Y-%m-%d %H:%M:%S UTC' 2>/dev/null \
    || date -u -r "$SOURCE_DATE_EPOCH" '+%Y-%m-%d %H:%M:%S UTC')" || tg_die "cannot render epoch"
export BUILD_TIME_UTC

# ---- helpers ---------------------------------------------------------------

sdk_image_ref() {
    # Accepts a bare target (e.g. mediatek-filogic) or a full tag; the SECOND
    # arg selects the packaging era ("apk" default, "ipk" for the 24.10 line).
    _tgt="$1"
    _fmt="${2:-${TG_PACKAGE_FORMAT:-apk}}"
    _rel="$(sdk_release_for "$_fmt")"
    case "$_tgt" in
        *-"$_rel") _tgt="${_tgt%-$_rel}" ;;
    esac
    _digest="$(jq -r --arg t "$_tgt" --arg f "$_fmt" '.openwrt_sdk.releases[$f].targets[$t].digest // .openwrt_sdk.targets[$t].digest // empty' "$TG_BUILD_INPUTS")"
    [ -n "$_digest" ] && [ "$_digest" != "null" ] \
        || tg_die "no SDK digest pinned for target '$_tgt' (era $_fmt) in build-inputs.json"
    printf '%s:%s@%s' "$(jq -r '.openwrt_sdk.image' "$TG_BUILD_INPUTS")" "$_tgt-$_rel" "$_digest"
}

# Release line ("series") of an OpenWrt release: the feed branch name
# component. 25.12.0 and 25.12 both normalize to 25.12, because the
# openwrt/packages branch that defines the line's toolchain is named after
# the series (openwrt-25.12), not the point release.
sdk_series() {
    _rel="$1"
    case "$_rel" in
        *.*.*) _rel="${_rel%.*}" ;;
    esac
    printf '%s' "$_rel"
}

# Official Go toolchain of an OpenWrt release line, from the manifest's
# .openwrt_sdk.go_per_release map (maintained against the live feed by
# scripts/sdk-go-version.sh check|update). Accepts a series (24.10) or a
# point release (24.10.2). This is the Go that line's SDK builds Go packages
# with; it is deliberately distinct from GO_VERSION, the toolchain this
# repository builds with — scripts/sdk-go-version.sh check pins the two
# together for the release actually in use.
sdk_go_version() {
    _series="$(sdk_series "$1")"
    _v="$(jq -r --arg s "$_series" '.openwrt_sdk.go_per_release[$s] // empty' "$TG_BUILD_INPUTS")"
    [ -n "$_v" ] || tg_die "no go pinned for OpenWrt release line '$_series' in build-inputs.json (.openwrt_sdk.go_per_release)"
    printf '%s' "$_v"
}

# Branch of the enclosing repository, recorded in
# config_manager.GitBranch. That value drives IsDevBuild(), so "main"
# (and "unknown"/empty) means a release-line build while a real branch
# name means a dev build — see the test-mint injection in
# src/config_manager/config_manager_config.go and CHANGELOG #359.
#
# It is DERIVED here, once, rather than hardcoded by each caller: the
# release workflow, the local ipk/apk scripts and the reproducibility
# harness must all embed the same value for the same checkout, otherwise
# two builds of one commit disagree for no reason. A checkout that
# cannot name a branch — a detached HEAD (tag builds, CI merge refs) or
# a clean-root copy without git metadata — falls back to "main":
# releases are built from tags of main, so that is the release-line
# value, and it is what the old hardcoded pin meant.
tg_git_branch() {
    _branch=""
    if command -v git >/dev/null 2>&1; then
        _branch="$(git -C "$TG_ROOT" rev-parse --abbrev-ref HEAD 2>/dev/null || true)"
    fi
    case "$_branch" in
        ''|HEAD) _branch=main ;;
    esac
    printf '%s' "$_branch"
}

# Commit of the enclosing repository, recorded in cli.GitCommit: the first
# 8 characters of HEAD, at a FIXED width. "unknown" only when git cannot
# name one (a clean-root copy). The width is part of the stamp's value: the
# ngit build of record has no git metadata and stamps `${GITHUB_SHA:0:8}`
# (its build id), while `git rev-parse --short` returns the shortest
# unambiguous prefix — 7 today, longer wherever a repo grows a collision —
# so two lanes of one commit could disagree on the same bytes for a reason
# nobody chose. Every lane derives the stamp HERE; a git-less lane exports
# TG_GIT_COMMIT at the same width, which go_ldflags honours.
tg_git_commit() {
    _commit=""
    if command -v git >/dev/null 2>&1; then
        _commit="$(git -C "$TG_ROOT" rev-parse HEAD 2>/dev/null || true)"
    fi
    case "$_commit" in
        *[!0-9a-f]*) _commit="" ;;
    esac
    [ -n "$_commit" ] || _commit=unknown
    # %.8s, not ${_commit:0:8}: substring expansion is a bashism, and this
    # file is sourced by /bin/sh scripts (dash on Debian/Ubuntu), where
    # `${var:0:8}` aborts with "Bad substitution" the moment the function
    # is called. A precision on a string argument is POSIX and cuts the same.
    printf '%.8s' "$_commit"
}

# Release version this build stamps everywhere (ldflags via go_ldflags/
# cli_ldflags, package version, the __TOLLGATE_VERSION__ marker in
# 99-tollgate-setup). ONE override knob: TG_VERSION wins, the
# repository-root VERSION file is the fallback. #941: the rc5 feed
# package embedded a binary stamped from a lagged VERSION file (rc4)
# while the tag and the package said rc5 — deriving this in one place
# instead of per-script is what lets a release-cutting lane re-point
# the stamp without hand-editing VERSION.
tg_version() {
    if [ -n "${TG_VERSION:-}" ]; then
        printf '%s' "$TG_VERSION"
        return 0
    fi
    [ -f "$TG_ROOT/VERSION" ] \
        || tg_die "TG_VERSION not set and no VERSION file at $TG_ROOT — refusing to guess a release version"
    _ver="$(tr -d '[:space:]' < "$TG_ROOT/VERSION")"
    [ -n "$_ver" ] || tg_die "VERSION file at $TG_ROOT is empty — set TG_VERSION or bump VERSION"
    printf '%s' "$_ver"
}

# Post-build fence (#941): the version the ldflags embedded in <binary>
# must equal the version the package carries. Read with strings(1), not
# by executing the binary — the artifacts are cross-compiled for
# routers. Substring match: the embedded cli.Version/main.version is the
# exact string the same caller passed to go_ldflags, so the guarded
# failure (ldflags wired to a different source than the package) always
# misses. Run BEFORE any UPX pass — compression hides the strings.
# Warns loudly by default; fails when TG_REQUIRE_VERSION_CONSISTENCY=1
# (the release workflow sets that: a fence that cannot fail is
# decoration).
#
# PIPEFAIL CONTRACT: every caller lane runs `set -euo pipefail`. The
# match must NOT use `grep -q`: -q exits on first match, the writer
# (strings, with megabytes to emit over a 12 MB binary) then dies on
# SIGPIPE, and under pipefail the pipeline reports 141 — the fence
# denies a correctly-stamped binary (rehearsal-verified on a real
# build). grep without -q drains the stream to EOF, so strings always
# exits 0 and the pipeline verdict is grep's alone.
tg_assert_version_consistency() {
    _bin="$1"
    _expected="$2"
    [ -n "$_expected" ] || tg_die "version-consistency fence invoked without an expected version"
    if [ ! -f "$_bin" ]; then
        printf 'build-env: WARNING: version-consistency: no such binary: %s\n' "$_bin" >&2
        [ "${TG_REQUIRE_VERSION_CONSISTENCY:-0}" = "1" ] && exit 1
        return 0
    fi
    if strings "$_bin" 2>/dev/null | grep -F -- "$_expected" >/dev/null; then
        printf 'build-env: version-consistency: %s embeds %s\n' "$_bin" "$_expected" >&2
        return 0
    fi
    printf 'build-env: WARNING: version-consistency: %s does NOT embed %s — the stamp and the package version diverged (#941)\n' "$_bin" "$_expected" >&2
    if [ "${TG_REQUIRE_VERSION_CONSISTENCY:-0}" = "1" ]; then
        printf 'build-env: ERROR: TG_REQUIRE_VERSION_CONSISTENCY=1 — failing the build\n' >&2
        exit 1
    fi
}

# Deterministic ldflags for the service binaries (module
# github.com/OpenTollGate/tollgate-module-basic-go). BuildTime comes from
# SOURCE_DATE_EPOCH via $BUILD_TIME_UTC — never from the wall clock.
go_ldflags() {
    _ver="$1"
    _commit="${TG_GIT_COMMIT:-$(tg_git_commit)}"
    printf "%s" "-s -w \
-X 'github.com/OpenTollGate/tollgate-module-basic-go/src/cli.Version=$_ver' \
-X 'github.com/OpenTollGate/tollgate-module-basic-go/src/cli.GitCommit=$_commit' \
-X 'github.com/OpenTollGate/tollgate-module-basic-go/src/cli.BuildTime=$BUILD_TIME_UTC' \
-X 'github.com/OpenTollGate/tollgate-module-basic-go/src/config_manager.GitBranch=$(tg_git_branch)'"
}

# The tollgate CLI is a separate Go module that does not link the src/cli
# package, so its version must be injected via main.version.
cli_ldflags() {
    printf "%s %s" "$(go_ldflags "$1")" "-X 'main.version=$1'"
}

# Normalize mtimes recursively so packaging layers that read file mtimes
# (OpenWrt SDK apk packaging in particular) see deterministic values.
normalize_mtime() {
    for _p in "$@"; do
        [ -e "$_p" ] || continue
        find "$_p" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
    done
}
