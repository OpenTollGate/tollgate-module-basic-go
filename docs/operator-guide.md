# Operator Guide

Practical reference for running a TollGate router day-to-day. Every
command below is typed into the router shell over SSH (or a serial
console). The `tollgate` binary ships inside the `tollgate-wrt`
package and talks to the running service over a Unix domain socket at
`/var/run/tollgate.sock`.

> **Prerequisite:** the TollGate service must be running. If it is not,
> commands that route through the socket report
> `failed to communicate with TollGate service`. Start it with
> `tollgate start` (or `/etc/init.d/tollgate-wrt start`).

## Command reference

```
tollgate status                           Service status (uptime, module health)
tollgate start                            Start NoDogSplash + TollGate
tollgate stop                             Stop NoDogSplash + TollGate
tollgate restart                          Restart NoDogSplash + TollGate
tollgate health                           Component health check
tollgate version                          Version + build information
tollgate logs [-n N] [-f]                 TollGate log lines (wraps logread)

tollgate wallet balance                   Total wallet balance (sats)
tollgate wallet info                      Per-mint breakdown
tollgate wallet fund [cashu-token]        Add funds from a Cashu token
tollgate wallet drain cashu               Export ALL funds as Cashu tokens

tollgate network private status           Private Wi-Fi: SSID, password, on/off
tollgate network private enable           Turn private Wi-Fi on (2.4 + 5 GHz)
tollgate network private disable          Turn private Wi-Fi off
tollgate network private rename <ssid>    Change the private SSID
tollgate network private set-password [pw] Change the private password
tollgate network private set-address <ip>[/24] Pin the management subnet
tollgate network private set-encryption <mode>  Change the private Wi-Fi cipher

tollgate upstream scan                    Scan all radios for networks
tollgate upstream connect <SSID> [pass]   Connect to an upstream network
tollgate upstream list                    Show configured upstream STAs
tollgate upstream remove <SSID>           Remove a disabled upstream STA
tollgate upstream known                   Known TollGate peers from scan history
tollgate upstream status                  Live peer session / SAT spend
tollgate upstream disconnect              Stop peering; fall back to a known good non-TollGate upstream
tollgate upstream reputation              This router's own history with upstreams (worked / avoid)

tollgate config get                       Print current config + identities
tollgate config set <key> <value>         Set one value by dot-path
tollgate config apply                     Re-converge the router onto config.json
tollgate config schema                    Print the full config schema
tollgate config save <json>               Replace config.json wholesale
tollgate config save-identities <json>    Replace identities.json wholesale

tollgate ssl status                       Admin HTTPS identity and coverage
tollgate ssl apply [<cert> [key]]         Install a real cert, or self-signed
tollgate ssl remove                       Revert an apply (records an opt-out)
tollgate ssl covers [<cert-file>]         Does the certificate cover this router?

tollgate identity status                  Merchant npub vs FIPS key match
tollgate identity adopt-fips              Adopt /etc/fips/fips.key as the merchant key
tollgate identity provision-fips          Write the merchant key as /etc/fips/fips.key

tollgate ui links                         Which admin UI answers which port
```

Every command accepts the global `--json` (`-j`) flag for
machine-readable output. See [JSON output](#json-output) below.

## Service management

### Status

```sh
tollgate status
```

Reports whether the service is running, its version and uptime, and
whether the config, wallet, and upstream-network subsystems are
healthy:

```
running: true
version: v0.5.0
uptime: 4h12m
config_ok: true
wallet_ok: true
network_ok: true
```

`network_ok` reflects the upstream connectivity probe, not the private
Wi-Fi radio state.

### Start / stop / restart

```sh
tollgate start     # starts NoDogSplash first, then tollgate-wrt
tollgate stop      # stops tollgate-wrt first, then NoDogSplash
tollgate restart   # restarts both in start order
```

These wrap the OpenWrt init scripts
(`/etc/init.d/nodogsplash`, `/etc/init.d/tollgate-wrt`). Stopping the
service does **not** kick off connected customers immediately —
NoDogSplash keeps existing authorisations until their MAC entries
expire — but no new sessions can be purchased while the service is
down.

What happens to those authorisations is not left to NoDogSplash's timer
once the module comes back: at startup the module reads NoDogSplash's
client list and closes the gate of every client NoDogSplash still
authorises that it holds no session for (a restart loses every session —
they live in the process that died). The client must buy again, and the
log says so per MAC (`startup reconciliation`), because an inherited
authorisation with nothing metering it is free internet. See
`docs/architecture/startup-nds-reconciliation-decision.md`.

### Health

```sh
tollgate health
```

A lighter check than `status`: prints `status: ok`, the config/wallet
flags, and uptime. When the merchant is present but degraded (the wallet
could not initialise, or no accepted mint is reachable), it prints
`status: degraded` with `wallet_degraded: true` and a `wallet_reason`
instead of claiming `healthy`. If the socket is unreachable it reports
`Service not reachable` and exits non-zero, making it suitable for a
monitoring cron job:

```sh
# example: alert if the service is down
tollgate health >/dev/null 2>&1 || echo "TollGate is DOWN on $(date)"

# example: alert on a degraded merchant too (it is up but cannot sell)
tollgate --json health \
  | jq -e '.data.status == "ok"' >/dev/null \
  || echo "TollGate is DEGRADED on $(date)"
```

### Version

```sh
tollgate version
```

```
TollGate Version
version: v0.5.0
commit: a1b2c3d
build_time: 2026-07-03T10:00:00Z
go_version: go1.23.0
openwrt_version: OpenWrt 24.10.0
```

### Logs

```sh
tollgate logs            # all TollGate log lines
tollgate logs -n 50      # last 50 lines
tollgate logs -f         # follow (like tail -f)
tollgate logs -n 100 -f  # last 100, then follow
```

This wraps `logread -e tollgate`, so it captures every line the
service writes via syslog. For a raw, unfiltered view of everything
on the router (useful when debugging NoDogSplash or DHCP alongside
TollGate), use `logread` directly:

```sh
logread -f
```

## Wallet operations

The wallet holds Cashu ecash across one or more mints. Customers pay
into it; the payout routine sweeps profits to configured Lightning
addresses on a per-mint schedule.

After any suspected corruption (power cut mid-operation, flash errors in
`dmesg`, a wallet that will not initialize), run
`tollgate wallet check` and follow
[docs/wallet-recovery-runbook.md](wallet-recovery-runbook.md).

### Check balance

```sh
tollgate wallet balance
```

```
Total wallet balance: 1284 sats
```

This is the sum across **all** mints that currently hold funds,
including mints no longer listed in `accepted_mints`.

### Detailed wallet info

```sh
tollgate wallet info
```

```
Wallet info - Total: 1284 sats across 2 mints
  mint_balances:
    https://mint.coinos.io: 900
    https://mint.minibits.cash: 384
  mint_count: 2
  total_balance: 1284
```

Only mints with a non-zero balance are shown. Use this when you need
to see *where* the funds sit (e.g. before draining or when
investigating a per-mint payout failure).

### Fund the wallet

```sh
# with the token as an argument
tollgate wallet fund cashuA...

# or interactively (the CLI prompts and reads from stdin)
tollgate wallet fund
Paste your Cashu token: <paste token>
```

The token is sent to the service, which decodes it, swaps it with the
mint to verify the proofs are unspent, and stores the new proofs. On
success:

```
Successfully funded wallet with 500 sats
```

This is the same receive path customer payments take, so it also
works for topping up from an external Cashu wallet.

### Drain funds

```sh
tollgate wallet drain cashu
```

**This removes ALL funds from the wallet.** The CLI prints a warning
and asks for confirmation:

```
⚠️  WARNING: Draining the wallet will remove ALL funds from the wallet!
The funds will be converted to Cashu tokens that will be saved to a file.
Once drained, the tokens are OUT of the wallet and must be stored securely.

Are you sure you want to drain the wallet? (y/N):
```

After confirmation, every mint with a balance is drained into a
separate Cashu token. The tokens are written to a timestamped file
(`wallet_drain_2026-07-05_14-30-00.txt`) in the current directory and
also printed to the terminal:

```
Wallet Drain Results:
====================
Total drained: 1284 sats

✓ Tokens saved to: wallet_drain_2026-07-05_14-30-00.txt

Token 1:
  Mint: https://mint.coinos.io
  Balance: 900 sats
  Token: cashuA...

Token 2:
  Mint: https://mint.minibits.cash
  Balance: 384 sats
  Token: cashuA...
```

For scripts and other non-interactive callers, `--yes` (or `-y`)
skips the confirmation prompt:

```sh
tollgate wallet drain cashu --yes
```

Draining each mint is an independent, irreversible operation. If one
mint's drain fails after another's succeeded, the command reports a
**partial** result: it prints and saves the tokens that were produced,
lists the per-mint failures, and exits non-zero. Check the output
carefully — a partial drain means some funds left the wallet as tokens
while others stayed in it.

Every successfully produced token is also appended (before the next
mint is attempted) to `/etc/tollgate/wallet-drain-journal.jsonl`, an
append-only safety copy in case the terminal session or the device is
lost before the tokens are secured. Sweep and clear that file the same
way you treat the drain output.

Cancellation and failure are distinguishable from success by exit
code: `0` only when the whole drain succeeded; a declined or
unanswerable prompt (e.g. stdin at EOF) and any full or partial drain
failure exit non-zero.

Treat the output file as cash — anyone who reads a token string can
spend it. Copy it somewhere safe and delete the plaintext once
redeemed.

> Lightning drain (`tollgate wallet drain lightning`) is not yet
> implemented; only `cashu` is supported.

## Account-based Lightning backends (NIP-47 / LNbits)

Cashu is a **bearer** instrument: possession of the token controls the value.
NIP-47 and LNbits are **account-based** Lightning backends: the router connects
to a Lightning wallet/account and receives spending authority. They are not
bearer ecash.

An account-based backend needs a **persistent session identity** so the router
can grant access once, recover after a reconnect or restart, reconcile a
payment by lookup, and avoid charging or granting twice. That identity is a
temporary session record, not a personal customer account, but it links the
Lightning payment to the access session and is visible to you as the operator.

If you enable one of these backends:

- read the full [payment-backend disclosure decision](architecture/payment-backend-disclosure-decision.md);
- use a dedicated Lightning wallet with a limited balance, not your primary treasury;
- set a retention period for session/payment records and purge them when no longer needed;
- keep the NWC/LNbits credential out of logs, screenshots and general configuration;
- expect the wallet provider and relay to see payment metadata (amount, timing,
  counterparty public keys), even though the invoice must not contain the
  customer's session ID, MAC address or name.

The guest payment page must show the account-based/persistent-session notice and
require acknowledgement before a Lightning payment. Do not present this backend
as bearer ecash or as anonymous. Cashu and Lightning have different trust and
linkability models; neither is anonymous by default.

## Private network management

The private Wi-Fi is the network *you* (the operator) connect to,
distinct from the captive-portal guest network. Commands operate on
both the 2.4 GHz and 5 GHz private interfaces simultaneously; the
radios are found by band, not by section name (which radio is 2.4 GHz
varies between routers). If the router has no radio for one of the
bands, that band's steps log a warning and are skipped.

### View current settings

```sh
tollgate network private status
```

```
Private Network Configuration
=============================
SSID:     MyTollGate
Password: correct-horse-battery-09
Status:   Enabled
```

### Enable / disable

```sh
tollgate network private enable
tollgate network private disable
```

Disabling shows a lockout warning and requires confirmation, because
turning off the private Wi-Fi can cut off your only wireless access to
the router:

```
⚠️  WARNING: Disabling the private network may lock you out of the router!
Make sure you have another way to access the router (e.g., via the public
network or physical access).

Are you sure you want to disable the private network? (y/N):
```

### Rename the SSID

```sh
tollgate network private rename MyNewNetwork
```

Changes the SSID on both radios and reloads wireless immediately. Any
device currently connected to the old SSID will be disconnected.

The default private SSID is `Private-c08r4d0r-<suffix>`. `c08r4d0r` is a
leetspeak spelling of *cobrador*, Spanish for the person who collects the
toll/fare — the TollGate operator. A brand build can set another operator
token, for example `Private-Archipelago-<suffix>`.

The suffix is shared by the guest and private SSIDs and is stable across
reinstalls. Change it with the schema-backed setting rather than renaming each
network by hand:

```sh
tollgate config set ssid_suffix myplace
tollgate config set private_ssid_operator Archipelago
```

`ssid_suffix` renames both networks (`!<brand>-<suffix>` and
`Private-<operator>-<suffix>`) and disconnects current clients. It does not
change the router hostname or TLS identity. `private_ssid_operator` changes
only the private SSID token. Leave either setting empty to keep the stored
default (device code / `c08r4d0r`).

### Change the password

```sh
# set a specific password (must be 8–63 characters for WPA2)
tollgate network private set-password "my-new-password"

# generate a random human-readable password instead
tollgate network private set-password
```

When no password is given, a random one is generated in the form
`Word-Word-Word-NN` (e.g. `Alpha-Bravo-Charlie-42`) using a
cryptographic random source. The new password is printed back so you
can record it:

```
Private network password changed successfully
  new_password: Alpha-Bravo-Charlie-42
```

### Change the encryption mode

```sh
tollgate network private set-encryption psk2+tkip+ccmp
```

Supported modes:

| Mode | Meaning |
|---|---|
| `psk2+ccmp` | WPA2-PSK with AES/CCMP. The default and what the router is set up with. |
| `psk2+tkip+ccmp` | Also offers the legacy TKIP cipher, for old clients that cannot do AES. |
| `psk-mixed+ccmp` | Also accepts WPA1 clients. |

WPA3-SAE is deliberately not offered: the `wpad` the router ships with has no
SAE support, so selecting it would leave the management network unable to start —
a lockout, not a feature. An open (unencrypted) mode is refused for the same
class of reason: the private network is how you reach the admin board, whose
login is a root-capable login over plain HTTP on `:8080` (the entry pair the
board owns under the default `entry_ui=board`; on `:8090` under `entry_ui=luci`,
the pre-flip mapping — see the README's "Which UI answers the entry ports" for
the switch and the marker that confirms which one is live).

### Pin the management subnet

```sh
# give the router's own address; the /24 suffix is optional (and must be /24)
tollgate network private set-address 10.9.8.1/24
```

The router picks the private subnet itself (normally the /24 next to the
LAN's, e.g. `192.168.1.0/24` → `192.168.2.0/24`), and its collision checks
can only see the networks the *router* is attached to. They cannot see the
networks *your* other devices live on — so when your laptop is also on the
chosen /24, both networks present the same gateway and your connectivity
breaks. `set-address` is the fix: it moves the management network to a
subnet you choose and **pins** it, so reinstalls and upgrades keep it
instead of re-deriving the adjacent /24 again (a plain `uci set
network.private.ipaddr=…` is reverted by the next full setup; the pin is
not).

The address is stored in `/etc/config/tollgate` (which sysupgrade keeps)
and honoured verbatim by every later setup path, including the post-install
re-check that otherwise moves the subnet off an upstream collision. Changing
it disconnects every device on the old subnet — including the SSH session
you run it from — so the command asks for confirmation; reconnect on the
new subnet afterwards.

The three private-network commands above (rename, set-password, set-encryption)
also record the new value in `/etc/tollgate/config.json`, which is the file the
service reconciles the router onto at every start. Both radios are written
together, so the 2.4 GHz and 5 GHz SSIDs cannot drift apart.

## Upstream WiFi management

Upstream Wi-Fi is how the router reaches the internet — either from
an ISP router, a mobile hotspot, or another TollGate in reseller
mode. See [docs/wireless_gateway_manager.md](wireless_gateway_manager.md)
for the background daemon that automates this; the commands below are
for manual control.

### Scan

```sh
tollgate upstream scan
```

Scans all radios and lists visible networks sorted by signal. Each entry
also reports the band of the radio that scanned it, so a 2.4 GHz SSID can
be told apart from a 5 GHz one without assuming radio0 is 2.4 GHz:

```
SSID                             Signal    Ch     Encryption           Radio  Band
------------------------------------------------------------------------------------
HomeFibre                        -42 dBm   36     WPA2                radio1 5g
TollGate-Cafe                    -55 dBm   6      WPA2                radio0 2g
OpenGuest                        -67 dBm   11     none                radio0 2g
```

The band comes from the `wifi-device` sections of `/etc/config/wireless`: the
`band` option (OpenWrt 21.02+), falling back to the legacy `hwmode`, then to
the channel number (above 14 is 5 GHz; `auto` and its numeric spelling `0` say
nothing). A radio the config does not identify reports `unknown` instead of
guessing, and a band is never bound to a radio whose frequency is unknown while
other radios *are* identified — those bands are skipped, exactly as the
first-boot setup skips them.

### Connect

```sh
tollgate upstream connect HomeFibre "my-wifi-password"
tollgate upstream connect OpenGuest        # no password needed for open networks
```

Connection runs as a **streaming** operation with live progress so you
can see where it stalls:

```
  [1/7] Enabling radios...
  [2/7] Scanning for 'HomeFibre'...
  [3/7] Found 'HomeFibre' (-42 dBm on radio1) encryption=psk2
  [4/7] Setting up wwan interface...
  [5/7] Creating STA upstream_homefibre on radio1...
  [6/7] Switching upstream... waiting for DHCP
  [7/7] Connected to 'HomeFibre' via upstream_homefibre (-42 dBm on radio1)
```

The command picks the radio with the best signal for the target SSID,
creates a STA interface, and switches the upstream to it. The previous
upstream (if any) is disabled but kept in config as a fallback
candidate. After a manual connect, the background connectivity-check
daemon is **paused** for `manual_pause_seconds` (default 120 s) so it
does not immediately fight your choice.

If the SSID is not found in the scan, you get
`SSID '<name>' not found in scan` — scan again or move closer.

For a previously saved personal Wi-Fi profile, omit the passphrase to reuse the router-held key. The SSID must match exactly one saved STA, and that section must belong exclusively to `wwan`. Missing keys, ambiguous profiles, unsupported encryption and read failures return an error; supply a passphrase explicitly to update credentials. Open networks still use no passphrase. Stored keys are not returned to the client.

`tollgate --json upstream connect <SSID>` suppresses progress text and emits one final JSON response. A reported failure, unreachable service or missing final response still returns a nonzero exit status. Without `--json`, live progress remains available.

### List configured upstreams

```sh
tollgate upstream list
```

```
SSID                STATUS     RADIO      ENCRYPTION
-------------------------------------------------------
HomeFibre           ACTIVE     radio1     psk2
OldUpstream         disabled   radio0     psk2
```

`ACTIVE` is the interface currently providing upstream; `disabled`
entries are retained as fallback candidates.

The JSON list includes `can_reconnect`, a boolean indicating whether the saved profile currently satisfies those checks. Clients must require explicit `true` before offering credential-free reconnect; older servers omit the field. This is credential availability, not a promise that the network is reachable or its key is still accepted.

### Remove an upstream

```sh
tollgate upstream remove OldUpstream
```

Removes a **disabled** STA section from the wireless config. Active
upstreams cannot be removed — disable or switch away first. This is
housekeeping: removing an entry does not affect connectivity, it just
stops the daemon from ever considering that SSID again.

### Known TollGates

```sh
tollgate upstream known
```

A summary of the TollGate access points discovered across the scans
the background [wireless gateway
manager](wireless_gateway_manager.md) has logged — the same history a
reseller-mode router uses to recognise upstream TollGates. Prints a
headline (`3 TollGates discovered across 27 scans`) and one entry per
access point: SSID and BSSID, first and last seen, best and worst
signal, sample count, the advertised pricing (`price_per_step`,
`step_size`) when the AP publishes it, and gateway RTT and probe
statistics when probes ran.

The history lives in `/etc/tollgate/discovery_log.jsonl` and is
reloaded at startup, so the summary also covers scans from before the
last reboot. The plain-text rendering prints the raw fields in no
stable order; `tollgate --json upstream known` returns the same data
with stable field names for scripting.

## Configuration management

TollGate stores its configuration in `/etc/tollgate/config.json` and
identities in `/etc/tollgate/identities.json`. See the
[Configuration](../README.md#configuration) section of the README for
the full schema and an abridged example.

### View configuration

```sh
tollgate config get
```

Prints both the current config and identities. The output mirrors
what is on disk after the last successful save/reload.

### Set a single value

```sh
tollgate config set <key> <value>
```

Keys are **dot-paths** into the JSON document. The change is validated
against the schema and persisted to disk immediately:

```sh
tollgate config set metric milliseconds        # sell time instead of data
tollgate config set step_size 44040192         # adjust the billing unit
tollgate config set accepted_mints.0.price_per_step 2   # index into an array
tollgate config set show_setup false           # booleans accepted as-is
```

The CLI confirms the write, then reminds you to restart:

```
Set metric = milliseconds (restart tollgate-wrt to apply)
```

Most `config set` changes take effect only after
`tollgate restart` (or `/etc/init.d/tollgate-wrt restart`), because
the running service reads the file at startup.

Two settings are the exception, and they are the reason `config set` also
reports what it applied:

```sh
tollgate config set ssid_suffix myplace
tollgate config set private_ssid_operator Archipelago
tollgate config set private_ssid Private-Archipelago-myplace
tollgate config set admin_access br-private
```

```
Set ssid_suffix = myplace; runtime: 4 applied, 0 not applicable here
```

The private network's SSID, passphrase and encryption live in UCI
(`/etc/config/wireless`), which hostapd reads, and `admin_access` is an
nftables property. Neither can be honoured by a file the service merely reads,
so `config set`/`config save` write them to the router as well, and say for
each setting whether the runtime was changed (`applied`), already matched
(`unchanged`), could not be applied on this host (`skipped`), or was refused
with the reason (`refused` — e.g. `admin_access=br-mgmt` on a router that has
no `br-mgmt` bridge yet). See the README's
[Network settings](../README.md#network-settings-v009) for the values.

Setting `private_key` from the CLI never echoes the passphrase back.

### Make the router match the file

```sh
tollgate config apply
```

Re-applies every declared operator setting — the private-network credentials
and the admin-access scope — and reports per setting what happened. The same
work runs automatically after `config set`/`config save` and at service start,
so this verb is for a `config.json` you edited by hand:

```
Operator settings converged (runtime: 1 unchanged, 1 not applicable here)
```

It is a converging writer: a router whose runtime already matches the file
reports `unchanged` and nothing on the wire moves. That is what makes it safe
on a service restart — it never drops your private-network clients for a change
that was already in effect.

### Inspect the schema

```sh
tollgate config schema
```

Outputs the full machine-readable schema for both `config` and
`identities` — every field, its type, default, and validation rules.
Use this to discover valid keys and values before calling
`config set`.

### Replace the entire config

```sh
tollgate config save '{"config_version":"v0.0.7","metric":"bytes",...}'
tollgate config save-identities '{"identities":[...]}'
```

These write the complete JSON document in one shot. The config
variant validates required fields (`config_version`, `metric`,
`step_size`, `accepted_mints`, `profit_share`) and checks that
`profit_share` factors sum correctly before writing. Prefer
`config set` for individual changes; use `save` only when provisioning
a router from a known-good template.

Both commands reload the in-memory config after writing, but a restart
is still needed for the change to take full effect.

## SSL / HTTPS management

These commands manage the HTTPS identity the module provisions for this
router — the self-signed certificate both admin listeners arm their TLS
port from (the board's `:443` and LuCI's `:8443` under the default
`entry_ui=board`; the pairs swap under `entry_ui=luci`). The captive
portal itself keeps its HTTP interception and is not affected. The `ssl`
commands run locally (they talk to uci and the filesystem), so unlike
most of the CLI they do not need the TollGate service to be running.

### Check status

```sh
tollgate ssl status
```

When an identity is configured, prints where it came from
(self-signed or real), the domain, the certificate's subject, issuer,
validity window and SANs, and — the part that decides whether the
`:8080` → `https://` hop is safe — whether the certificate **covers
this router**. When it is not configured, the command distinguishes
the two very different causes: nobody ever provisioned an identity,
or an operator ran `ssl remove` and the install path is holding that
decision. It also names the certificate uhttpd is actually serving
and why it does not cover the router — a stock OpenWrt image ships a
placeholder (`CN=OpenWrt`) that covers no router's own name or
address, which is what a browser shows a hard certificate error for.

### Apply a certificate

```sh
tollgate ssl apply                     # generate a self-signed certificate
tollgate ssl apply combined.pem        # one file holding cert + key
tollgate ssl apply cert.pem key.pem    # separate certificate and key
```

Without arguments, generates a self-signed certificate for the
router's own hostname (RSA 2048, valid ten years, SANs for the
hostname, its `<hostname>.lan` alias, and the LAN IP). A browser will
still show a warning for it — self-signed is for encryption, not for
trust. With file arguments, installs a real certificate; a combined
PEM is split automatically, and an expired certificate is warned
about but installed if you confirm.

`apply` prints the plan first (install to `/etc/tollgate/ssl/`,
point uhttpd at the new cert/key, allow TCP 443 through the
pre-authentication firewall for the admin listener) and asks for
confirmation; `-y` skips the prompt. The previous state is backed up
to `/etc/tollgate/ssl/backup/` so `ssl remove` can restore it — if a
backup already exists, `apply` warns and asks before overwriting.
Afterwards uhttpd and nodogsplash are reloaded (dnsmasq too, for a
real certificate), and `redirect_https` is derived from the
[coverage check](#check-whether-a-certificate-covers-this-router) —
the same rule the unattended setup path applies. `--no-restart`
leaves the service reload to the caller; the setup path uses it
because uci-defaults runs before the services start.

### Remove the identity

```sh
tollgate ssl remove
```

Restores the state from before the last `apply` (uhttpd's previous
certificate, the firewall entry). Removal is also **recorded** in
`/etc/tollgate/ssl/tls-identity-removed`: a reinstall or upgrade will
not silently re-key a router whose operator asked for no HTTPS
identity. Running `ssl apply` ends the opt-out — asking for an
identity is the way back in.

### Check whether a certificate covers this router

```sh
tollgate ssl covers                    # the certificate uhttpd is configured to serve
tollgate ssl covers /path/to/cert.pem  # a candidate before installing it
```

A certificate covers the router when its SANs validate the configured
hostname, the `<hostname>.lan` alias, or the LAN IP — the CommonName
alone is not enough, because browsers ignore it once the certificate
carries no SAN extension, and an expired certificate is not coverage
either. The exit status is `0` when it covers and `1` when it does
not, with the reason printed either way, so a shell can branch on it;
the setup path derives `redirect_https` from exactly this verdict.
Under `--json` the verdict is one object whose `success` mirrors the
exit status, so a caller parsing stdout cannot read a "no" as green.

## Admin UI mapping and cross-links

### Which UI answers which port

```sh
tollgate ui links
```

TollGate has two admin UIs — the board SPA and LuCI — and exactly one of
them answers the *entry* pair (`:8080` / `:443`). Which one is the live
`entry_ui` mapping, not a build-time constant, so this command reads the
router and answers instead of guessing. It runs locally (uci + filesystem,
like the `ssl` family) and does not need the TollGate service running.

On a router that has no TLS listener yet, every link reports why there is
none rather than printing a URL that would not work. This is a host with no
TLS listener at all, so both rows are empty:

```
entry_ui: luci

board:
  ports: http 8090 / https 8443
  url:   (none) — no HTTPS listener on 8443

luci:
  ports: http 8080 / https 443
  url:   (none) — no HTTPS listener on 443
```

Once `tollgate ssl apply` has installed a certificate that covers the
router, every UI whose TLS listener actually answers prints its URL
instead — `https://<hostname>.lan/` for the entry port `:443` (implicit),
`https://<hostname>.lan:8443/` for the secondary TLS port.

Under `entry_ui=luci` the pairs swap: LuCI takes `:8080` / `:443` and the
board moves to `:8090` / `:8443`. See the README's "Which UI answers the
entry ports" for the switch itself and the marker file that records which
mapping is actually applied.

The headline reflects the **live** mapping, which is not always the
configured intent: `entry_ui` is honoured only once the marker file
`/etc/tollgate/entry-ui-mapping` records that the board mapping has actually
been written. A router whose `config.json` says `board` but whose setup path
never applied it reports `entry_ui: luci` — the command fails toward a bound
listener rather than toward no admin UI at all. If the headline disagrees with
`config.json`, the mapping was not applied; re-running setup (or the setup
path's convergence step) writes the marker.

A link is printed only when that UI has a live TLS listener **and** a
certificate that covers this router — the same fail-closed predicate
`ssl covers` uses. Otherwise `reason` names the failing step: `no HTTPS
listener on <port>`, `no certificate configured on <section>`, the
coverage verdict itself (expired, wrong SANs, unreadable PEM), or
`cannot determine the router's hostname or LAN IP` when uci has neither a
hostname nor a LAN address. Admin cross-links are HTTPS-only: a plain
`:8080` link is never printed, because the board SPA must not send an
admin session over plain HTTP.

`--json` returns the contract the admin board's own SPA consumes:

```json
{
  "entry_ui": "board",
  "links": {
    "board": {"url": "https://tollgate.lan/", "port": "8080", "tls_port": "443", "reason": ""},
    "luci":  {"url": "", "port": "8090", "tls_port": "8443", "reason": "no HTTPS listener on 8443"}
  }
}
```

`url` is `""` — never `null` — when a UI has no usable link, so a parser
can distinguish "no link" from "field absent". `port` and `tls_port` are
always present, so a caller can tell which UI owns the entry pair without
re-deriving the mapping.

## JSON output

Every command accepts a global `--json` (or `-j`) flag. With it, the
CLI emits structured JSON instead of the human-readable tables, and
destructive commands (`wallet drain cashu`,
`network private disable`) **skip their confirmation prompts** and act
immediately — this is intentional, so the flag can drive automation:

```sh
# script-friendly balance check
tollgate --json wallet balance

# drain without a prompt (tokens go to stdout, no file is written)
tollgate --json wallet drain cashu

# health probe for a monitoring loop
tollgate --json health
```

When the service is unreachable, `--json` output still includes a
`success: false` object with an `error` field rather than printing
prose to stderr, so a wrapper script can parse the failure reliably —
and the process exits non-zero whenever the reported result is a
failure (full or partial), so exit-code checks and JSON parsing agree.
A `wallet drain cashu` response with `"success": false` may still
carry a `"tokens"` array inside `data`: those tokens were produced
irreversibly and belong to you — persist them before investigating the
`errors` entries.

## Router identity and the FIPS mesh address

`GET /identity` returns the public attributes TollGate derives from the
merchant key in `/etc/tollgate/identities.json`:

```json
{
  "npub": "npub1…",
  "ipv4": "100.71.205.1",
  "fips_ipv6": "fd10:93b2:8586:6046:e42d:c089:3228:ccff",
  "macs": {"br-lan": "02:…", "wlan0": "02:…", "wlan1": "02:…"}
}
```

`fips_ipv6` is the FIPS mesh address for the same key, derived exactly as the
fips daemon derives it: `0xfd` followed by the first 15 bytes of
`SHA-256(pubkey)` (see `fipsctl address`). It is shown so an operator can see
whether the router's merchant identity and its FIPS identity are the same key;
it does not configure fips.

Making them the same key is a deliberate migration:

```sh
tollgate identity status          # merchant npub, FIPS npub, fd… address, match?
tollgate identity adopt-fips      # keep the mesh identity; import its key as merchant
tollgate identity provision-fips  # keep the merchant identity; write it as the fips key
```

- `adopt-fips` keeps the mesh identity (and therefore the mesh address and every
  peer/allowlist that names it) and changes the merchant npub. It backs up
  `identities.json` first and requires a service restart. The 12-word TollGate
  mnemonic no longer recovers the imported key: back up `/etc/fips/fips.key`
  and `identities.json`.
- `provision-fips` keeps the merchant identity and writes `/etc/fips/fips.key`
  (`nsec`, 0600) plus `fips.pub` (0644). The mesh address changes; restart fips
  and update peers/allowlists. An existing different key is replaced only with
  `--force`, after a timestamped backup.
- Both commands accept `--path` to name another key file; the default is
  `/etc/fips/fips.key`. `TOLLGATE_FIPS_KEY_PATH` is the automation seam.
- A boot-time check logs a warning when the two keys differ. It never blocks
  boot: a router may not have fips installed, and a mismatch is a migration to
  run, not a failure.

Publishing a FIPS advert is **not** implied by a matching key. A TollGate does
not speak the fips-exit tunnel/payment protocol; a `d=fips-exit` advert would
list it as an exit that then fails to serve.

## Upstream reputation (local history)

TollGate keeps the router's own experience with each upstream it used. This is
the local half of the fips-exit reputation design: states, not a score, and no
probing.

```sh
tollgate upstream reputation
```

For each upstream it shows:

- `worked` — at least one recent session reached it, and no rule says avoid;
- `avoid` — the newest three sessions did not reach it and they were on at
  least two days, or the packages it did not serve weigh more (in sats) than
  those it served;
- `nothing` — not enough recent history to say either way.

The history is the router's own sessions and purchases, keyed by the upstream
advertisement pubkey. It holds at most 50 sessions and 50 packages per
upstream, 200 upstreams, and 90 days for the verdict (sessions are retained for
a year). It is stored at `/etc/tollgate/reputation.db` with mode 0600 and is
not the wallet database. Writes happen at session end and hourly, not on every
usage poll.

Published reports and certificates are a separate, warn-only layer: they may
be shown beside this state, but they never turn into `avoid` by themselves. No
customer identifier is stored here; the history names upstreams, not the people
behind them.

### Selling reputation receipts

A TollGate can give buyers a receipt for what they paid, so they can report a
problem with a weight that cannot be forged. Enable the seller:

```sh
# /etc/config/tollgate or the service environment
TOLLGATE_REPUTATION_SELLER=1
```

The first start generates five 2048-bit RSA keys for the current 30-day period
in the background; until they are ready the router sells without tokens. The
advertisement then carries `["tokens", "<period>", "<key set id>"]` and lists
`11` in `tips`. The keys live in `/etc/tollgate/reputation-seller.db` (0600),
separate from the wallet and the local history.

```sh
tollgate reputation keys          # period, key set id, number of keys
tollgate reputation certificate   # sign the period certificate
tollgate reputation certificate --period 701 --relays wss://relay.damus.io
```

For the automatic path, name the relays and the router publishes the current
and next period's certificates and advances their OpenTimestamps proofs by
itself:

```sh
TOLLGATE_REPUTATION_RELAYS=wss://relay.damus.io,wss://nos.lol
# optional test/operator override; default 3600
TOLLGATE_REPUTATION_PUBLISH_SECONDS=3600
```

The loop runs immediately after the keys are ready and then every interval.
`reputation certificate --relays …` remains the manual equivalent; run it from
a timer if you prefer to control publication outside the daemon. The buyer asks for tokens on
the purchase either with the TIP-11 headers:

```http
X-TollGate-Token-Keys: <key set id>
X-TollGate-Token: <key id>:<blinded message, base64>
```

or, on the legacy kind-21000 payment event, with `token-keys` and `token` tags.
The session response carries the signatures as `token` tags (and as
`X-TollGate-Token` headers). Signing happens after the purchase settled; a
signing failure leaves the session valid and sells without tokens.

### Published reports and age

```sh
tollgate upstream reputation --relays wss://relay.damus.io,wss://nos.lol
tollgate upstream reputation --relays wss://relay.damus.io --age
```

With `--relays`, the command also reads each upstream's reports from the last
30 days, checks their tokens against the exit's certificates, and shows the
count, the sat they weigh, and the problems they name. Those reports **warn**:
they never change the local `worked` / `avoid` / `nothing` state. A token that
does not check against the exit's published certificate makes the report weigh
nothing (and a token of a key the relay does not have counts for nothing).
With `--age`, it also asks mempool.space and blockstream.info for the block
headers of the OpenTimestamps proofs, requires the two to agree, and shows how
long the exit's key has provably been there.

No client npub is ever part of a report. The relay sees the router's WAN
address when it reads; reports are the buyer's choice, not an automatic
background action. The reader refuses anything dated more than ten minutes
ahead, an expired report, a token shown twice, and a report whose expiration is
not its date's.

## Client identity, MAC addresses, and what changing one does

TollGate has no accounts and no user identifiers: a customer is identified
by the MAC address their device uses on your Wi-Fi. Sessions, byte meters
and open gates are all keyed by it, and it is the address `ndsctl` is
asked to authorise. Nothing anywhere in the stack takes that identity from
a value the client sends — a `?mac=` parameter or a request-body field is
accepted and ignored; the module resolves the address from the request's
source IP through the DHCP lease file and the kernel ARP table, and
refuses the request (`device-unresolved`) rather than guessing when it
cannot.

### The API contract: every client-scoped endpoint is socket-scoped

This is one rule, and it holds on **every** endpoint of the payment API on
`:2121`, not just the money path:

| Endpoint | What it acts on | `mac` you send |
| --- | --- | --- |
| `GET /whoami` | the calling client | ignored |
| `POST /` (a token) | the calling client's session | ignored |
| `POST /ln-invoice` | the calling client's quote | ignored (query **and** JSON body) |
| `GET /ln-invoice?quote=…` | the quote of the calling client | ignored |
| `GET /session-state` | the calling client's session state | ignored |
| `GET /balance` | the calling client's session | ignored |
| `GET /usage` | the calling client's byte/time usage | ignored |

The parameter is accepted because the shipped portal's Lightning lane sends
back the address it read from `/whoami`; it never decides which device a
read or a grant applies to. Nothing about this is silent, because silence is
how a test rig ends up believing the wrong thing:

* every client-scoped response carries
  `X-TollGate-Client-MAC: <address>` — **the client the module actually
  answered for**, in canonical (lowercase) form;
* when you assert a *different* address, the response also carries
  `X-TollGate-Mac-Claim-Ignored: <address>` — the claim that was **not**
  honoured. A matching claim (what the portal sends) is not reported.

Both headers are exposed through CORS, so a page or harness running on the
portal origin can read them. The session event of a purchase (`kind: 1022`)
names the same thing independently, in its `device-identifier` tag.

**What this means for a test rig or a script.** To pay for the session of a
device, send the request *from that device's own socket* — bind to its
interface/IP, or run the probe on the device. Posting a token to
`http://<router>:2121/?mac=<some-other-device>` does not buy that device
anything: the grant goes to the socket that sent it, and the MAC you named
is reported back as ignored. A harness that posts "for" a MAC it is not
itself using and then looks for a session on that MAC is measuring the wrong
device — read `X-TollGate-Client-MAC` (or the `device-identifier` tag of the
`1022`) and compare it with your own socket address instead.

### What a MAC address is not

It is not an account, not stable, and **not something this router can
change**. A MAC address is the source address of every frame the device
transmits: it is chosen by the device's own operating system and network
card, it is visible to anyone in range, and it can be typed into a query
string by anyone. An access point can only *filter* addresses
(`macfilter`/`maclist`) or force a re-association — and forcing one does
not change the private address a device has saved for that network.

So "TollGate rotates your MAC automatically" is false, and no release has
ever implemented it. If you have repeated it, correct it: the honest claim
is that TollGate does not require address stability, and never ties
anything durable to it.

### What a device does on its own

On many platforms the device changes or randomises the address by itself,
without the customer asking you:

| Platform | Default | How a customer changes it |
|---|---|---|
| iOS / iPadOS 18+ | "Fixed" on a network with WPA2 or stronger, **"Rotating"** on a weak or open one — which is the usual captive-portal SSID, where it moves to a different private address about every two weeks with no user action | Settings → Wi-Fi → (i) next to the network → "Private Wi-Fi Address" → Off / Fixed / Rotating |
| Android 10+ | One randomised address per network, stable while that network is saved | Settings → Network & internet → Internet → (gear) → "Privacy" |
| Windows 10/11 | Randomisation off unless enabled per network | Settings → Network & internet → Wi-Fi → the network → "Random hardware addresses" |
| Linux (NetworkManager) | `preserve` — the hardware address | `nmcli con mod <id> wifi.cloned-mac-address random` |

A WPA2 password therefore has a side effect worth knowing: it keeps iOS on
a fixed address. An open SSID (the classic captive-portal posture) is
where rotation happens by itself.

### What happens when the address changes mid-session

The session belongs to the address it was bought on, so:

* The device returns as a new client and the portal offers the buy flow
  again.
* The **abandoned** address is not reconciled a minute later: the address
  itself keeps the access NoDogSplash already granted it for about an hour.
  NoDogSplash only stops listing an authenticated client when its idle
  timeout fires, and TollGate ships `authidletimeout='3600'`, so a departed
  client stays listed — and NDS-authorised — for roughly that hour. From the
  first sweep after the listing goes away the module asks NoDogSplash whether
  that client is still there, and after two consecutive "gone" answers —
  within ~30–90 s — it deauthorises the address, drops its session record,
  and clears its metering baseline. The honest end-to-end bound is therefore
  about an hour (NDS listing lifetime) plus a minute (module reconciliation),
  not a minute. That is what stops an address nobody holds from staying
  authorised indefinitely, which anyone who later holds it (a
  hardware-address fallback, a spoof, a collision) would otherwise inherit
  for free.
* The leftover time or data the customer paid for does **not** travel to
  the new address yet: entitlement still belongs to the address. Carrying
  it across needs a session ticket and a portal change, and is scheduled as
  its own change.

Tell customers that plainly, rather than promising seamless roaming:
*changing your device's Wi-Fi address ends your current session.*

### What you will see in the log

```
WARNING: NoDogSplash no longer lists <mac> (1/2 passes) — its binding stays authorised for now
Reconciled the stale binding of <mac>: its client is gone, the gate is deauthorised and the session is retired (12 MB of covered usage; ...)
```

Only a *confirmed* close retires anything. If `ndsctl deauth` fails you
will see the escalation instead — `ERROR: could not close the gate of the
stale binding of <mac> … (unconfirmed gate closes=N)` — and the module
keeps the record and keeps retrying, because a gate that is still open must
stay owned by something. The same rule applies to a customer who is merely
idle: a client NoDogSplash still lists is never touched.

That last rule is also the limit of this pass, and worth knowing: if
NoDogSplash keeps listing an address whose device has left (rather than
dropping the entry), the module cannot tell that address from a customer
who is simply idle, and it leaves it alone on purpose — cutting off a
paying customer is the worse failure. Closing that residue is the job of
the session-ticket work, which re-binds entitlement explicitly instead of
inferring it from an address.

### Rule: never allow-list MAC addresses

Because any client can present any address (and on an open SSID many
devices change theirs by themselves), a MAC allow-list is not an access
control — it hands internet to whoever names an allowed address. Keep the
per-MAC controls you *do* have (session state, byte meters) as accounting,
not as authorisation.

## Troubleshooting

### "failed to communicate with TollGate service"

The Unix socket `/var/run/tollgate.sock` is not accepting
connections. The service is either stopped or crashed.

```sh
tollgate start                                    # or:
/etc/init.d/tollgate-wrt restart
tollgate health                                   # verify it came back
```

If it keeps crashing, check the logs:

```sh
tollgate logs -n 100
logread -e tollgate -f
```

### QR scanner says "make sure you have a camera"

The captive-portal QR scanner needs a **secure context** (HTTPS or
`localhost`) to access the camera via `getUserMedia()`. Captive
portals are served over plain HTTP, so browsers such as Brave and
Firefox on Linux block camera access entirely.

Workaround: skip the scanner and **paste the Cashu token manually**
into the portal input field, or fund the wallet from the router shell
with `tollgate wallet fund <token>`. On Chrome/Edge the scanner
usually works; on the routers where SSL/HTTPS is configured for the
captive portal domain, camera access may also succeed.

### Mint connectivity / payouts not happening

Payouts run on a per-mint timer and only fire when the balance exceeds
`min_payout_amount`. If payouts seem stuck:

```sh
tollgate wallet info                              # is there a balance to pay out?
tollgate config get                               # check payout thresholds per mint
logread -e tollgate | grep -i payout              # look for payout errors
logread -e tollgate | grep -i "Could not find"    # missing identity / Lightning addr
```

Common causes: the mint is unreachable (network issue), the profit
share references an identity not in `identities.json`, or the balance
is below `min_payout_amount` / `min_balance`.

### Private Wi-Fi not visible after enable

```sh
tollgate network private status                   # confirm it says Enabled
wifi reload                                       # force a wireless reload
logread -e hostapd                                # check the AP daemon
```

If the 5 GHz interface is in client (STA) mode for an upstream, it
cannot also serve as a private AP — this is a hardware limitation of
single-radio setups, not a bug.

### Upstream connect fails at "waiting for DHCP"

The STA interface was created and switched to, but the upstream router
did not hand out a lease within the DHCP timeout
(`dhcp_timeout_seconds`, default 180 s).

```sh
tollgate upstream scan                            # is the SSID still visible?
logread -e odhcp                                  # DHCP client logs
```

Try moving closer to the access point, verifying the password, or
checking that the upstream router is not out of DHCP leases.

### A customer paid but has no access, and was shown a reference

When the mint does not answer a payment within its 30-second deadline the
module does not claim the payment failed. It says the outcome is
**unknown** and shows the customer a **reference**: 16 hex characters,
the salted fingerprint of the note they sent. (The note itself is never
written to a log — anyone holding it can spend it — so the reference is
the only handle that ties the customer to the attempt.)

Search the log for it:

```sh
logread -e tollgate | grep '<reference the customer showed you>'
```

The reference appears on the deadline line and again on the line that
answers the question you actually have — what the mint did with the note:

- `late Receive COMPLETED … amount=N — the mint took the note and no
  session was granted; credit or refund it` — the customer's value is in
  the operator wallet and they received nothing. **Nothing credits or
  refunds this automatically today**, so settle it by hand, explicitly
  (grant the device access, or return the value to an address the
  customer controls) and note what you did.
- `late Receive FAILED (outcome still ambiguous) …: <error> — the mint may
  have taken the note; check the wallet balance for the mint before
  resubmitting anything, no session was granted` — the late answer was not
  the mint saying "no". This is what a timeout or another unreachable-class
  error looks like, and it is the **common** case rather than the odd one:
  the module's deadline and the wallet's own HTTP client both run on 30
  seconds, so the first answer to arrive late is normally a client-side one
  that says nothing about what the mint did with the note. **Do not tell the
  customer to send it again.** Check the mint's balance for the amount first;
  if the note was credited, settle it by hand as in the `COMPLETED` case
  above; invite a resubmission only once you have established the mint did
  not take it.
- `late Receive FAILED …: <mint error> — the mint did not take the note, no
  session was granted` — the mint itself refused the note, and a refusal is
  the one answer only the mint can give: the proofs were already spent
  elsewhere, they sit on a retired keyset, they cannot cover the swap fee, or
  the request was rejected outright. The note was never spent. The customer
  can safely submit it again.

If you see only the `Receive outcome unknown` line, the money-moving
request had not finished when you looked — or the process was restarted
while it was in flight, in which case no outcome line will ever be
written. Re-check the log before telling the customer anything. The
durable journal that would settle a late outcome automatically is not
implemented; the reference plus these lines are the whole procedure.

## `TOLLGATE_TEST_CONFIG_DIR` — test-only, and loud if set

The `TOLLGATE_TEST_CONFIG_DIR` environment variable exists for the test
harness: it redirects the config directory, the drain journal
(`/etc/tollgate/wallet-drain-journal.jsonl` — **bearer tokens**) and the
CLI socket to a temp directory. It is meant to be set only by `go test`.

If it appears in a service drop-in, wrapper script or shell profile on a
router, state silently splits: the drain journal lands elsewhere (0600,
but wherever the variable points) while anything not sharing the
environment still uses the stock paths. Both the service and the CLI now
print a `WARNING: TOLLGATE_TEST_CONFIG_DIR is set` line whenever they
honor it — if you see that line in `logread` on a production router,
remove the variable from the environment and move the journal back.
