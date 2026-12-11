#!/usr/bin/env bash
# Gutter test: the re-brand's name must never appear in this repository's tree.
#
# TollGate is the non-profit reference implementation of the protocol;
# the commercial re-brand is a SEPARATE build (its own org, its own repo, its
# own webroot and its own uhttpd section, passed in as the generic `brand`
# build input). Upstream must not SHIP that brand: a bare literal is how the
# module grew a SECOND :8090 admin writer in the first place — a brand-gated
# legacy configUI section that shipped to every consumer and fought the
# portal-staged board (uhttpd.admin) for the port.
#
# This is a working-tree gutter, not a history rewrite: the name legitimately
# appears in old commits, and that is accepted. What it must not do is come
# back into the tree. The boundary is exactly "every tracked path except the
# entries in DISCUSSION_ALLOWLIST below" — not a surface list restated in
# prose (docs, CHANGELOG, README were the old 3-path claim; the array also
# carries CONTRIBUTING.md and two SSID-contract files, one of which is a test
# surface because the brand's spelling IS that contract's data).
#
# Prose exemption: descriptive references in documentation are allowed. The
# merged discovery-signaling decision (#621) names the re-brand's SSID prefix
# and the README documents the whitelabel file value; scrubbing merged
# records would rewrite history. The risk this gutter exists for is a
# brand-gated CODE path, so the LITERAL scan skips the discussion surfaces
# listed in DISCUSSION_ALLOWLIST below — that array is the one declaration of
# the exemption, and CONTRIBUTING.md points at it instead of restating it.
#
# The uhttpd.<brand> SECTION check is deliberately NOT scoped that way: a
# section is a config writer, not a discussion, so it is scanned across the
# whole tree, prose included (scan_tree_all). The asymmetry is the point — the
# second :8090 admin writer this gutter exists to prevent arrived as a
# brand-gated section, so prose must not be able to name it back. The controls
# below run both scans over the same planted fixture and require the
# difference, so the two mechanisms cannot silently collapse into one again.
#
# The name is never spelled out in THIS file either: the scan pattern is a
# bracket expression that matches the literal without the file bytes forming it,
# so the gutter can scan the whole tree (itself included) without tripping over
# its own pattern. The negative control below proves the pattern still matches
# a real occurrence.
#
# Usage: bash tests/packaging/rebrand-literal-gutter_test.sh
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

PASS=0
FAIL=0
ok()  { PASS=$((PASS + 1)); printf 'ok   %s\n' "$1"; }
bad() { FAIL=$((FAIL + 1)); printf 'FAIL %s\n' "$1"; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# The literal under ban. `net4[s]ats` matches the nine-character name; the file
# bytes "net4[s]ats" do not match a scan for it. Built here so the pattern is
# defined exactly once.
BANNED='net4[s]ats'

# The banned SECTION name, same trick: the string `uhttpd.<name>` is the shape
# the purged legacy writer created.
BANNED_SECTION="uhttpd\\.${BANNED}"

# scan_tree: every occurrence of $1 in the TRACKED tree, minus the paths where
# the re-brand is DISCUSSED rather than shipped. The ban's object is the
# shipped/config gutter (the #649 purge class); decision records, the
# changelog, the README branding paragraph and the SSID contract checkers
# legitimately spell the whitelabel's name — CONTRIBUTING itself does. git grep
# when this is a git work tree; a recursive grep otherwise, so the gutter is
# not silently inert outside a repo.
#
# DISCUSSION_ALLOWLIST is the SINGLE declaration of the exemption: the git arm
# builds its pathspec excludes from it and the non-git arm builds its line
# filter from it, so the two scans cannot drift apart. Never exempt a path in
# a downstream pipe instead — an exemption that lives in two places is one
# that can silently widen when the other is narrowed (#692's dead `grep -v`
# did exactly that).
DISCUSSION_ALLOWLIST=(
    'docs'
    'CHANGELOG.md'
    'README.md'
    'CONTRIBUTING.md'
    'tests/contract/check-ssid-format.sh'
    # The SSID matcher's pinned acceptance table: the whitelabel fixtures
    # are the contract's own data, consumed by brands_test.go (which keeps
    # the literal out of src/) and check-ssid-naming.sh. Same legitimate
    # home as the format checker above it.
    'tests/contract/ssid-naming-fixtures.txt'
)

# The same list, rendered once as the non-git arm's `grep -vE` pattern: a
# directory entry matches its subtree, a file entry matches its `path:line:`
# prefix. Derived, never retyped — the old hand-written copy of this pattern is
# how the two arms drifted.
ALLOWLIST_RE="$(
    re=''
    for path in "${DISCUSSION_ALLOWLIST[@]}"; do
        esc="${path//./\\.}"
        if [ -d "$path" ]; then
            esc="${esc}/"
        else
            esc="${esc}:"
        fi
        re="${re:+$re|}${esc}"
    done
    printf '^(\\./)?(%s)' "$re"
)"

scan_tree() { # scan_tree <extended-regex>: the tracked tree minus DISCUSSION_ALLOWLIST
    if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
        local excludes=()
        local path
        for path in "${DISCUSSION_ALLOWLIST[@]}"; do
            excludes+=(":!$path")
        done
        git grep -I -i -E -- "$1" -- . "${excludes[@]}" 2>/dev/null
    else
        grep -rI -i -E -- "$1" . 2>/dev/null | grep -v '^\./\.git/' \
            | grep -vE -- "$ALLOWLIST_RE" || true
    fi
}

# scan_tree_all: the TRACKED tree with NO exemption. The uhttpd section check
# uses this one — a section name is a config writer, not a discussion, and the
# legacy second :8090 writer was exactly a brand-gated section, so prose must
# not be able to reintroduce the shape by name.
scan_tree_all() { # scan_tree_all <extended-regex>
    if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
        git grep -I -i -E -- "$1" -- . 2>/dev/null
    else
        grep -rI -i -E -- "$1" . 2>/dev/null | grep -v '^\./\.git/' || true
    fi
}

echo "== the re-brand's name appears nowhere in the tracked tree"
# No downstream filter: scan_tree() is the exemption's only site. (#692 added a
# second `grep -v` here that re-exempted docs/, CHANGELOG.md and README.md on
# top of the allowlist — a second mechanism that was inert only while the
# allowlist happened to match it, and that would have silently re-exempted
# three paths the day the allowlist was narrowed.)
hits="$(scan_tree "$BANNED" || true)"
if [ -z "$hits" ]; then
    ok "0 hits for the banned literal in $(git rev-parse --is-inside-work-tree >/dev/null 2>&1 && printf 'the tracked tree' || printf 'the tree')"
else
    bad "the banned literal is back ($(printf '%s\n' "$hits" | grep -c . ) hit(s)):"
    printf '%s\n' "$hits" | sed 's/^/       /'
fi

# The section shape the legacy second :8090 writer created must not exist
# either — including in the uci-defaults that install it, AND including in
# prose: the shape is a uhttpd config writer, not a discussion, so this check
# runs over scan_tree_all (no allowlist). It used to run over the allowlisted
# scan_tree, which quietly exempted docs/ and the prose files from a check
# documented as tree-wide (#692's false claim).
echo
echo "== no uhttpd section named after the re-brand exists anywhere in the tree"
sec_hits="$(scan_tree_all "$BANNED_SECTION" || true)"
if [ -z "$sec_hits" ]; then
    ok "0 hits for a uhttpd section named after the banned literal (tree-wide, prose included)"
else
    bad "a uhttpd section named after the banned literal is back ($(printf '%s\n' "$sec_hits" | grep -c . ) hit(s)):"
    printf '%s\n' "$sec_hits" | sed 's/^/       /'
fi

# ---------------------------------------------------------------- controls
# A gutter that cannot see a planted occurrence is worthless. Plant one, in a
# file, and require the SAME pattern to find it; then require a near-miss (the
# name minus its last character) to stay invisible.
echo
echo "== negative control: the scan pattern sees a planted occurrence"
planted="$TMP/planted.txt"
printf 'uhttpd.%s%s=uhttpd\n' "$(printf '%s' "$BANNED" | tr -d '[]')" '' > "$planted"
if grep -i -E -- "$BANNED" "$planted" >/dev/null 2>&1; then
    ok "the pattern matches a planted occurrence (the gutter is not inert)"
else
    bad "the pattern does NOT match a planted occurrence — the gutter cannot fail, so it proves nothing"
fi
near_miss="$TMP/near-miss.txt"
printf 'uhttpd.net4sat=uhttpd\n' > "$near_miss"
if grep -i -E -- "$BANNED" "$near_miss" >/dev/null 2>&1; then
    bad "the pattern matches a near-miss (a different brand name) — it is too loose to be a gutter"
else
    ok "the pattern does not match a near-miss brand name (it is anchored to the banned literal)"
fi
if printf '%s\n' "$hits" | grep -qF 'planted.txt'; then
    bad "scan_tree reported the control file as a tracked hit — the tree scan is not scoped to the tree"
else
    ok "scan_tree ignores the control file (it is outside the tracked tree)"
fi

# Control: the two scans must DIFFER on an allowlisted path, or the section
# check has silently collapsed back onto the literal check's allowlist (#692's
# false "tree-wide" claim). Plant the section shape in a prose path and in a
# code path of a throwaway repo: the literal scan must skip the prose one (the
# exemption working), the section scan must see BOTH (the check working).
echo
echo "== control: the section scan is not scoped by the literal scan's allowlist"
asym="$(mktemp -d "$TMP/asym.XXXXXX")"
if git -C "$asym" init -q 2>/dev/null; then
    mkdir -p "$asym/docs" "$asym/src"
    printf 'the old %s.%s section owned :8090\n' \
        'uhttpd' "$(printf '%s' "$BANNED" | tr -d '[]')" > "$asym/docs/prose.md"
    cp "$asym/docs/prose.md" "$asym/src/code.sh"
    git -C "$asym" add -A >/dev/null 2>&1
    git -C "$asym" -c user.name=control -c user.email=control@invalid \
        -c core.hooksPath=/dev/null commit -qm control >/dev/null 2>&1
    literal_seen="$(cd "$asym" && scan_tree "$BANNED" || true)"
    section_seen="$(cd "$asym" && scan_tree_all "$BANNED_SECTION" || true)"
    if printf '%s\n' "$literal_seen" | grep -q '^src/code\.sh:'; then
        ok "the literal scan still fails a literal on a code surface"
    else
        bad "the literal scan missed a literal in src/ — the allowlist has grown too wide"
    fi
    if printf '%s\n' "$literal_seen" | grep -q '^docs/prose\.md:'; then
        bad "the literal scan reported an allowlisted prose path — the exemption is not applied"
    else
        ok "the literal scan skips a prose path (the documented exemption)"
    fi
    if printf '%s\n' "$section_seen" | grep -q '^docs/prose\.md:' \
        && printf '%s\n' "$section_seen" | grep -q '^src/code\.sh:'; then
        ok "the section scan reports the shape in prose AND code (tree-wide, as documented)"
    else
        bad "the section scan is still scoped by DISCUSSION_ALLOWLIST — the documented tree-wide check is false again"
    fi
else
    bad "could not build the scan-asymmetry control repo (git init failed)"
fi

# ------------------------------------------- the uci-defaults' section vocabulary
# Structural half of the same invariant: the section names the shipped
# uci-defaults reference must be the ones the install contract knows about.
# A new name here is how a second admin writer gets introduced. Prose is not
# a reference: a comment mentioning a uhttpd section (#723's `uhttpd.luci`)
# ships no config, so the tokenizer reads active code only. Full-line
# comments are dropped whole; ` #` onward is dropped from a mixed line
# (whitespace-anchored, so `${v#x}`, `${#v}` and URL fragments survive).
echo
echo "== the shipped uci-defaults reference only known uhttpd sections"
KNOWN='main|portal|trusted|admin|crt|key|cert'
extract_uhttpd_names() { # extract_uhttpd_names <dir>: distinct uhttpd.<name> in active code
    grep -rhvE '^[[:space:]]*#' "$1" 2>/dev/null \
        | sed 's/[[:space:]]#.*$//' \
        | grep -oE 'uhttpd\.[a-zA-Z][a-zA-Z0-9_]*' \
        | sed 's/^uhttpd\.//' | sort -u
}
foreign="$(extract_uhttpd_names packaging/files/etc/uci-defaults/ |
               grep -v -E "^($KNOWN)$" || true)"
if [ -z "$foreign" ]; then
    ok "every uhttpd.<name> in the uci-defaults' active code is a known section (or a cert/key path)"
else
    bad "unknown uhttpd section name(s) in the uci-defaults: $(printf '%s' "$foreign" | tr '\n' ' ')"
fi

# Control: the comment exemption must not blunt the check. A foreign name in
# comment prose stays invisible (that is #723's fix); a foreign name in active
# code is still extracted — so the vocabulary check can still fail.
echo
echo "== control: the section tokenizer ignores comments, not code"
vocab="$TMP/uci-defaults-vocab-control"
mkdir -p "$vocab"
{
    printf '# a stale uhttpd.luci-style section must not own the admin port\n'
    printf 'uci set uhttpd.main=uhttpd # trailing prose: uhttpd.luci again\n'
    printf 'uci set uhttpd.portal=uhttpd\n'
} > "$vocab/99-control"
names="$(extract_uhttpd_names "$vocab" || true)"
if printf '%s\n' "$names" | grep -qx 'luci'; then
    bad "a section name appearing only in comments was flagged — the tokenizer reads prose (#723 regression)"
else
    ok "comment-only section names (full-line and trailing) are not flagged"
fi
if printf '%s\n' "$names" | grep -qx 'main' && printf '%s\n' "$names" | grep -qx 'portal'; then
    ok "known sections in active code are still extracted"
else
    bad "known sections in active code were not extracted — the tokenizer is not reading code"
fi
printf 'uci set uhttpd.foreign=uhttpd\n' >> "$vocab/99-control"
control_foreign="$(extract_uhttpd_names "$vocab" | grep -v -E "^($KNOWN)$" || true)"
if [ "$control_foreign" = 'foreign' ]; then
    ok "a foreign section in active code is still extracted (the check keeps its teeth)"
else
    bad "a foreign section in active code was NOT extracted — the comment fix blunted the gutter"
fi

echo
printf 'tests: %d passed, %d failed\n' "$PASS" "$FAIL"
[ "$FAIL" = 0 ] || exit 1
exit 0
