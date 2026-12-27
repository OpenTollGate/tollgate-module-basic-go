#!/usr/bin/env bash
# Offline test: operator-declared reservations in uci tollgate.address_plan
# (reserved_cidr / reserved_gateway) are honored by setup_private_network()
# when deriving the management /24, and an operator pin that collides logs a
# warning while still winning as the explicit override.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SCRIPT="packaging/files/etc/uci-defaults/99-tollgate-setup"

PASS=0
FAIL=0
ok()  { PASS=$((PASS + 1)); printf 'ok   %s\n' "$1"; }
bad() { FAIL=$((FAIL + 1)); printf 'FAIL %s\n' "$1"; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"

export UCI_STATE="$TMP/uci.state"
export LOGFILE="$TMP/setup.log"
export GATEWAY_NAME="TestGate"
export RANDOM_SUFFIX="abcd"
export FAKE_IP_UPSTREAM="$TMP/ip.upstream"
export HEXDUMP_QUEUE_FILE="$TMP/hexdump.queue"
: > "$FAKE_IP_UPSTREAM"
: > "$HEXDUMP_QUEUE_FILE"

cat > "$TMP/bin/uci" <<'SHIM'
#!/usr/bin/env bash
state="${UCI_STATE:?}"
q=0
[ "${1:-}" = "-q" ] && { q=1; shift; }
cmd="${1:-}"
shift || true
case "$cmd" in
    get)
        vals="$(grep -F -- "$1=" "$state" 2>/dev/null | cut -d= -f2-)"
        if [ -z "$vals" ]; then
            [ "$q" = 1 ] || echo "uci: Entry not found" >&2
            exit 1
        fi
        printf '%s\n' "$vals"
        ;;
    set)
        key="${1%%=*}"
        grep -v -F -- "$key=" "$state" > "$state.tmp" 2>/dev/null
        mv "$state.tmp" "$state"
        printf '%s\n' "$1" >> "$state"
        ;;
    add_list) printf '%s\n' "$1" >> "$state" ;;
    add) printf '%s=%s\n' "${2:-section}" "${1:-unknown}" >> "$state" ;;
    delete)
        grep -v -F -- "$1=" "$state" > "$state.tmp" 2>/dev/null
        mv "$state.tmp" "$state"
        ;;
    commit|revert|show|export) : ;;
    *) : ;;
esac
exit 0
SHIM

cat > "$TMP/bin/ip" <<'SHIM'
#!/usr/bin/env bash
lan_ip="$(grep -F -- 'network.lan.ipaddr=' "$UCI_STATE" 2>/dev/null | cut -d= -f2- | tail -n1)"
[ -n "$lan_ip" ] || lan_ip="192.168.1.1"
printf '1: lo    inet 127.0.0.1/8 scope host lo\n'
printf '2: br-lan    inet %s/24 brd 192.168.1.255 scope global br-lan\n' "$lan_ip"
[ -s "$FAKE_IP_UPSTREAM" ] && cat "$FAKE_IP_UPSTREAM"
exit 0
SHIM

cat > "$TMP/bin/hexdump" <<'SHIM'
#!/usr/bin/env bash
f="${HEXDUMP_QUEUE_FILE:-}"
if [ -n "$f" ] && [ -s "$f" ]; then
    val="$(head -n1 "$f")"
    tail -n +2 "$f" > "$f.tmp" 2>/dev/null && mv "$f.tmp" "$f"
    printf '%s\n' "$val"
    exit 0
fi
printf '%s\n' "${HEXDUMP_FIXED:-5a}"
SHIM

chmod +x "$TMP/bin/uci" "$TMP/bin/ip" "$TMP/bin/hexdump"
PATH="$TMP/bin:$PATH"
export PATH

TOLLGATE_SETUP_LIB_ONLY=1 . "$ROOT/$SCRIPT" >/dev/null 2>&1 || true

lan() {
    : > "$UCI_STATE"
    printf 'network.lan.ipaddr=192.168.1.1\n' >> "$UCI_STATE"
    printf 'network.lan.netmask=255.255.255.0\n' >> "$UCI_STATE"
    printf 'wireless.private_radio0.ssid=test-private\n' >> "$UCI_STATE"
    printf 'wireless.private_radio0.key=Alpha-Bravo-Charlie-11\n' >> "$UCI_STATE"
}
draw() { printf '%s\n' "$@" > "$HEXDUMP_QUEUE_FILE"; }
pick() {
    : > "$LOGFILE"
    R2G=radio0 R5G=radio1 setup_private_network >/dev/null 2>&1
    sed -n 's/^network\.private\.ipaddr=//p' "$UCI_STATE" | tail -n1
}

echo "== reserved_cidr moves the derived management subnet"
lan
printf 'tollgate.address_plan.reserved_cidr=192.168.2.0/24\n' >> "$UCI_STATE"
draw 5a 5a
ip_out=$(pick)
[ "$ip_out" = "10.90.90.1" ] \
    && ok "reserved 192.168.2.0/24: derived management moved to 10.90.90.1" \
    || bad "reserved CIDR ignored: got '${ip_out}'"

echo "== reserved_gateway moves the derived management subnet"
lan
printf 'tollgate.address_plan.reserved_gateway=192.168.2.1\n' >> "$UCI_STATE"
draw 0a 0b
ip_out=$(pick)
[ "$ip_out" = "10.10.11.1" ] \
    && ok "reserved gateway 192.168.2.1: derived management moved to 10.10.11.1" \
    || bad "reserved gateway ignored: got '${ip_out}'"

echo "== operator pin still wins but logs a warning when it collides with a reservation"
lan
printf 'tollgate.private.ipaddr=192.168.2.1\n' >> "$UCI_STATE"
printf 'tollgate.address_plan.reserved_cidr=192.168.2.0/24\n' >> "$UCI_STATE"
ip_out=$(pick)
[ "$ip_out" = "192.168.2.1" ] \
    && ok "operator pin preserved despite reservation collision" \
    || bad "operator pin was not preserved: got '${ip_out}'"
grep -q 'WARNING: pinned private address 192.168.2.1/24 overlaps' "$LOGFILE" \
    && ok "pinned collision warning recorded in setup log" \
    || bad "missing pinned collision warning in log"

echo
echo "passed=$PASS failed=$FAIL"
[ "$FAIL" = 0 ]
