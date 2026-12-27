PKG_MAKEFILE_DIR:=$(dir $(abspath $(lastword $(MAKEFILE_LIST))))

include $(TOPDIR)/rules.mk

# The SDK ships the bytes CI compiled — it never rewrites them.
#
# include/package-pack.mk runs $(RSTRIP) over the package's install tree right
# after Package/install, and rules.mk points it at scripts/rstrip.sh, which
# hands EVERY ELF executable to `sstrip -z` (CONFIG_USE_SSTRIP=y and
# SSTRIP_DISCARD_TRAILING_ZEROES=y are the SDK defaults in both pinned eras,
# 24.10.8 and 25.12.0). rstrip.sh's sed no longer looks at "stripped / not
# stripped", and the only Kconfig switch is the global CONFIG_NO_STRIP.
#
# Measured 2026-12-27 on abef73c (Go 1.26.10): the host prebuild staged
# byte-identical binaries, and all 9 packaged ones (3 arches x 3) differed
# from them — aarch64_cortex-a53: tollgate-wrt -29,191 B, tollgate -32,385 B,
# tollgate-cvm -3,174,311 B — and `go version -m` could no longer read a
# packaged binary ("unrecognized file format": the section table is truncated
# away). That broke the claim docs/reproducible-builds.md makes: the SDK path
# and the normal build produce the same bytes, so the sha256 a release
# announces is not the sha256 anyone can rebuild.
#
# Our binaries are cross-compiled on the host and staged as PREBUILT_*; the
# recipe strips nothing, so the SDK must not either. The value is replaced
# HERE, after rules.mk and before package.mk expands the rule, so it is
# scoped to this package: every lane that copies packaging/ inherits it
# (scripts/build-sdk-package.sh, the GitHub and ngit jobs, downstream feeds),
# while kmods built as dependencies in the same SDK run keep their own strip.
# Fenced with bytes by scripts/repro-test.sh's sdk-parity target.
RSTRIP := :

PKG_NAME:=tollgate-wrt
# PACKAGE_VERSION is the release version, which CI takes from the git tag; the
# tag must equal VERSION at the repository root (the single source of truth —
# see CONTRIBUTING.md, "Version single source of truth"). It becomes the package version and is substituted into the
# __TOLLGATE_VERSION__ placeholder shipped by files/etc/uci-defaults/99-tollgate-setup,
# exactly as the .ipk payload staging does.
TOLLGATE_DISPLAY_VERSION:=$(if $(strip $(PACKAGE_VERSION)),$(PACKAGE_VERSION),0.0.0)

ifeq ($(CONFIG_USE_APK),y)
PKG_VERSION:=$(shell sh "$(PKG_MAKEFILE_DIR)normalize-apk-version.sh" "$(TOLLGATE_DISPLAY_VERSION)")
else
# opkg's Debian-style ordering: a bare `-rc1` suffix sorts AFTER the
# release (rc > final → the final would install as a downgrade and be
# refused); the tilde form `~rc1` sorts before it. Never ship the raw
# tag as the ipk version.
PKG_VERSION:=$(shell sh "$(PKG_MAKEFILE_DIR)normalize-ipk-version.sh" "$(TOLLGATE_DISPLAY_VERSION)")
endif

PKG_FLAGS:=overwrite

# The Go binaries are built natively by CI and staged into $(PKG_MAKEFILE_DIR)
# as tollgate-wrt (service) and tollgate (CLI). The SDK only packages them.
PREBUILT_BIN:=$(PKG_MAKEFILE_DIR)tollgate-wrt
PREBUILT_CLI:=$(PKG_MAKEFILE_DIR)tollgate
# The CVM control-plane daemon (src/cmd/tollgate-cvm): exposes the CLI over
# ContextVM on Nostr. Installed but inert until an operator claims the router
# with a maintainer_npub — it refuses to serve unclaimed (claim gate).
PREBUILT_CVM:=$(PKG_MAKEFILE_DIR)tollgate-cvm

PKG_BUILD_DIR:=$(BUILD_DIR)/$(PKG_NAME)-$(PKG_VERSION)

PKG_MAINTAINER:=TollGate <tollgate@tollgate.me>
PKG_LICENSE:=GPL-3.0-only
PKG_LICENSE_FILES:=LICENSE
PKG_BUILD_PARALLEL:=1
PKG_USE_MIPS16:=0

include $(INCLUDE_DIR)/package.mk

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
# list for this recipe is declared once, in the DEPENDS below; the
# shipping-path feed definition (net/tollgate-wrt/Makefile in
# FreedomTechFeed/packages) owns its own list, and
# tests/packaging/package-nodogsplash-dependency_test.sh fences this
# module's recipes — and the artifacts they build — against drifting from
# the contract.
#
# ca-bundle is the SAME class of defect, found the same way: on a GL-MT3000
# (OpenWrt 25.12.5) installing the shipped package by hand, `wget` AND
# `apk update` both died with "SSL verify error: unknown error" -- the image
# had no CA store, so no HTTPS could be verified. This module's whole job is
# money: it talks to Cashu mints and Lightning over TLS, and the Go binary uses
# the system root pool (there is no InsecureSkipVerify and no bundled pool), so
# without a CA bundle every mint and Lightning call fails verification. A
# gateway that cannot verify TLS cannot take a payment. The installer used to
# paper over this by fixing the box first; installing the package alone must
# work, so the dependency is declared here rather than assumed.
define Package/$(PKG_NAME)
	SECTION:=net
	CATEGORY:=Network
	TITLE:=TollGate Basic Module
	DEPENDS:=+nodogsplash +jq +ca-bundle +kmod-loop +kmod-fs-ext4 +e2fsprogs +losetup +ip-full +iw-full
	PROVIDES:=nodogsplash-files
	CONFLICTS:=
	REPLACES:=base-files
endef

define Package/$(PKG_NAME)/description
	TollGate Basic Module for OpenWrt
endef

define Package/$(PKG_NAME)/preinst
#!/bin/sh
# No gate here any more. An earlier release REFUSED to install on a router whose
# root account had no password (the admin board's login is checked against root's
# /etc/shadow hash, and rpcd's session.login accepts ANY password while it is
# EMPTY). That fail-closed install hurt more than it helped: apk-tools 3 treats a
# failing pre-install as NON-FATAL, so the two lanes disagreed, and the operator
# was forced to set a credential before the package could even land.
#
# The refusal is replaced by a FIXED default: 99-tollgate-setup now sets root to
# TOLLGATE_DEFAULT_CREDENTIAL when none exists and marks it PROVISIONAL, so the
# operator is never locked out and the admin/config UI forces them to choose
# their own at first login. Kept as a no-op (rather than removed) so the control
# script keeps a stable shape across the opkg/apk lanes and offline builds.
exit 0
endef

define Package/$(PKG_NAME)/postinst
#!/bin/sh

echo "Running post-installation script: Starting postinst execution"
echo "Current working directory: $$(pwd)"
echo "Current timestamp: $$(date)"

wait_for_iface() {
    local iface="$$1" count=0
    while [ $$count -lt 15 ]; do
        [ -d "/sys/class/net/$$iface" ] && return 0
        sleep 1
        count=$$((count + 1))
    done
    echo "Warning: $$iface did not appear within 15 s" >&2
    return 1
}

# The uci-defaults run in NUMERIC order — the order the boot path uses
# (/etc/init.d/boot applies them in one collated glob). Running them in that order
# is what makes an install converge to the state the next boot would produce,
# whatever either script decides.
#
# WHICH order that is matters as much as agreeing with it: the board's setup
# script (999-tollgate-admin-setup, staged from the pinned portal tree) is FAIL
# CLOSED — while root's /etc/shadow hash is empty it deletes uhttpd.admin's
# listeners, on the principle that the board must be UNREACHABLE, not merely
# unhelpful — and 99-tollgate-setup is what CREATES that credential. So the gate
# runs LAST: 90, 99, 999. Numeric order 90, 92, 99 ran the gate before the
# credential existed and killed the admin board on a fresh hand-install with
# nothing to restore it. The gate's numeric prefix carries the order because the
# boot glob collates the filenames: 999 sorts after 99 there as well as here, so
# an install and a boot agree on which script is last. The feed's recipe runs the
# same gate-last order.
# Pinned by tests/packaging/uci-defaults-run-order_test.sh.
for script in /etc/uci-defaults/90-tollgate-captive-portal-symlink \
              /etc/uci-defaults/99-tollgate-setup \
              /etc/uci-defaults/999-tollgate-admin-setup; do
    if [ -x "$$script" ]; then
        echo "Running $$script ..."
        "$$script" || echo "Warning: $$script exited with code $$?"
    fi
done
# Commit pending uci sessions the scripts left behind (#1087) - the boot
# harness does this after each uci-defaults script; the install path must
# not be the one path without it.
uci commit 2>/dev/null || true

echo "Restarting network..."
# A full netifd restart re-applies UCI-backed routes only. Default routes that
# were added by hand (statically-routed bench/CI seats: no DHCP WAN, no uci
# gateway) are silently wiped, which kills egress right after the install.
# Snapshot them here; restore after the LAST restart below (the recheck block
# may restart again). The restore is idempotent: a route netifd re-installed
# identically is not re-added. Pinned by tests/packaging/postinst-default-route-preserve_test.sh.
_pre_restart_defroutes="$$(ip route show default 2>/dev/null)"
restore_default_routes() {
    [ -n "$$1" ] || return 0
    echo "$$1" | while IFS= read -r route; do
        [ -n "$$route" ] || continue
        ip route show default 2>/dev/null | grep -qxF "$$route" || \
            ip route add $$route 2>/dev/null || true
    done
}
/etc/init.d/network restart 2>/dev/null || true
wait_for_iface br-lan
wait_for_iface br-private || echo "Note: br-private not found — this is expected on devices without a private network configured."

# The uplink lease can arrive only AFTER the restart above, so the private subnet
# chosen at uci-defaults time may now collide with the upstream — a router that
# answers for the upstream gateway's own address breaks DNS. Re-check now that
# the uplink is up, and reload the network only if the private subnet had to move.
if [ -x /etc/uci-defaults/99-tollgate-setup ]; then
    ( TOLLGATE_SETUP_LIB_ONLY=1 . /etc/uci-defaults/99-tollgate-setup 2>/dev/null
      if command -v recheck_private_subnet >/dev/null 2>&1; then
          recheck_private_subnet && /etc/init.d/network restart 2>/dev/null || true
      fi )
fi
restore_default_routes "$$_pre_restart_defroutes"

echo "Reloading remaining services..."
wifi reload 2>/dev/null || true
/etc/init.d/firewall reload 2>/dev/null || true
/etc/init.d/dnsmasq restart 2>/dev/null || true
/etc/init.d/uhttpd restart 2>/dev/null || true
# Fail loud when the captive portal cannot serve: an aborted opkg
# transaction can orphan-remove runtime deps and leave zero-byte husks
# (nodogsplash binary/init — issue #109, the #93 class). Installing
# "successfully" with a dead portal hides the damage until every
# downstream test fails opaquely.
if [ ! -s /usr/bin/nodogsplash ] || [ ! -s /etc/init.d/nodogsplash ]; then
    echo "ERROR: nodogsplash binary or init script is empty (zero bytes) —" >&2
    echo "the install transaction likely aborted and orphan-removed runtime" >&2
    echo "deps. Run 'opkg update' and reinstall nodogsplash, then reinstall" >&2
    echo "this package. Refusing to claim success with a dead portal." >&2
    exit 1
fi
/etc/init.d/nodogsplash restart 2>/dev/null || true

if [ -x /etc/init.d/tollgate-wrt ]; then
    /etc/init.d/tollgate-wrt enable 2>/dev/null || true
    /etc/init.d/tollgate-wrt stop 2>/dev/null || true
    /etc/init.d/tollgate-wrt start 2>/dev/null || true
else
    echo "Warning: /etc/init.d/tollgate-wrt not found, skipping service start"
fi

echo "Post-installation script completed successfully"
exit 0
endef

define Build/Prepare
	mkdir -p $(PKG_BUILD_DIR)
	[ -f "$(PREBUILT_BIN)" ] || { echo "ERROR: prebuilt binary not found at $(PREBUILT_BIN). CI should stage it before invoking the SDK." >&2; exit 1; }
	[ -f "$(PREBUILT_CLI)" ] || { echo "ERROR: prebuilt CLI not found at $(PREBUILT_CLI)." >&2; exit 1; }
	[ -f "$(PREBUILT_CVM)" ] || { echo "ERROR: prebuilt CVM daemon not found at $(PREBUILT_CVM)." >&2; exit 1; }
	$(CP) $(PREBUILT_BIN) $(PKG_BUILD_DIR)/tollgate-wrt
	$(CP) $(PREBUILT_CLI) $(PKG_BUILD_DIR)/tollgate
	$(CP) $(PREBUILT_CVM) $(PKG_BUILD_DIR)/tollgate-cvm
	# Required, not best-effort (#751): the license text ships with the
	# binary (see Package/install), so a build that cannot find it fails
	# loudly instead of silently shipping a GPL binary without its license.
	[ -f "$(PKG_MAKEFILE_DIR)LICENSE" ] || { echo "ERROR: LICENSE not found at $(PKG_MAKEFILE_DIR)LICENSE — a GPL-3.0 binary must ship with its license text." >&2; exit 1; }
	$(CP) $(PKG_MAKEFILE_DIR)LICENSE $(PKG_BUILD_DIR)/LICENSE
endef

define Build/Configure
endef

define Build/Compile
	@if [ "$(USE_UPX)" = "1" ]; then \
		if which upx >/dev/null 2>&1; then \
			ls -lh $(PKG_BUILD_DIR)/tollgate-wrt $(PKG_BUILD_DIR)/tollgate; \
			upx $(UPX_FLAGS) $(PKG_BUILD_DIR)/tollgate-wrt; \
			upx $(UPX_FLAGS) $(PKG_BUILD_DIR)/tollgate; \
			ls -lh $(PKG_BUILD_DIR)/tollgate-wrt $(PKG_BUILD_DIR)/tollgate; \
		else \
			echo "ERROR: USE_UPX=1 but upx not on PATH" >&2; \
			exit 1; \
		fi; \
	fi
endef

define Package/$(PKG_NAME)/install
	$(INSTALL_DIR) $(1)/usr/bin
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/tollgate-wrt $(1)/usr/bin/tollgate-wrt
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/tollgate $(1)/usr/bin/tollgate
	$(INSTALL_BIN) $(PKG_BUILD_DIR)/tollgate-cvm $(1)/usr/bin/tollgate-cvm

	$(INSTALL_DIR) $(1)/etc/init.d
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/etc/init.d/tollgate-wrt $(1)/etc/init.d/
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/etc/init.d/tollgate-cvm $(1)/etc/init.d/

	$(INSTALL_DIR) $(1)/etc/uci-defaults
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/etc/uci-defaults/90-tollgate-captive-portal-symlink $(1)/etc/uci-defaults/
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/etc/uci-defaults/99-tollgate-setup $(1)/etc/uci-defaults/
	$(SED) 's|__TOLLGATE_VERSION__|$(TOLLGATE_DISPLAY_VERSION)|g' $(1)/etc/uci-defaults/99-tollgate-setup
	# 999-tollgate-admin-setup (the board's dedicated uhttpd instance — the port
	# pair it binds follows the entry_ui mapping) is staged by
	# packaging/portal-build.sh from the pinned portal tree with __ADMIN_HOME__
	# already substituted for this build's webroot, so it carries no placeholder.
	# It runs LAST: it is the fail-closed gate, and 99-tollgate-setup is what
	# creates the credential it looks for.
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/etc/uci-defaults/999-tollgate-admin-setup $(1)/etc/uci-defaults/


	$(INSTALL_DIR) $(1)/usr/local/bin
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/usr/local/bin/tollgate-nds-preauth-render $(1)/usr/local/bin/
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/usr/local/bin/tollgate-nft-interfaces-render $(1)/usr/local/bin/
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/usr/bin/tollgate-first-login-setup $(1)/usr/bin/
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/usr/bin/tollgate-check-package-path $(1)/usr/bin/
	$(INSTALL_DIR) $(1)/etc/tollgate
	$(INSTALL_DIR) $(1)/etc/tollgate/ecash

	$(INSTALL_DIR) $(1)/etc/tollgate/tollgate-captive-portal-site
	$(CP) $(PKG_MAKEFILE_DIR)files/tollgate-captive-portal-site/* $(1)/etc/tollgate/tollgate-captive-portal-site/

	# Admin board (Preact SPA) from the same pinned portal commit: served at the
	# root of the dedicated uhttpd instance on :8090, from /www/tollgate.
	$(INSTALL_DIR) $(1)/www/tollgate
	$(CP) $(PKG_MAKEFILE_DIR)files/tollgate-admin/. $(1)/www/tollgate/

	# rpcd plugin + ACL backing the `tollgate` ubus object the board talks to.
	$(INSTALL_DIR) $(1)/usr/libexec/rpcd
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/usr/libexec/rpcd/tollgate $(1)/usr/libexec/rpcd/

	$(INSTALL_DIR) $(1)/usr/share/rpcd/acl.d
	$(INSTALL_CONF) $(PKG_MAKEFILE_DIR)files/usr/share/rpcd/acl.d/tollgate.json $(1)/usr/share/rpcd/acl.d/

	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/usr/bin/tollgate-check-package-path $(1)/usr/bin/
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/usr/bin/tollgate-apply-ssl $(1)/usr/bin/
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/usr/bin/tollgate-remove-ssl $(1)/usr/bin/

	$(INSTALL_DIR) $(1)/usr/lib/tollgate
	$(INSTALL_DATA) $(PKG_MAKEFILE_DIR)files/usr/lib/tollgate/wallet-storage.sh $(1)/usr/lib/tollgate/

	$(INSTALL_DIR) $(1)/etc/crontabs

	$(INSTALL_DIR) $(1)/lib/upgrade/keep.d
	$(INSTALL_DATA) $(PKG_MAKEFILE_DIR)files/lib/upgrade/keep.d/tollgate $(1)/lib/upgrade/keep.d/

	$(INSTALL_DIR) $(1)/etc/hotplug.d/iface
	$(INSTALL_BIN) $(PKG_MAKEFILE_DIR)files/etc/hotplug.d/iface/95-tollgate-restart $(1)/etc/hotplug.d/iface/

	$(INSTALL_DIR) $(1)/etc/nftables.d
	$(INSTALL_DATA) $(sort $(wildcard $(PKG_MAKEFILE_DIR)files/etc/nftables.d/*.nft)) $(1)/etc/nftables.d/

	$(INSTALL_DIR) $(1)/usr/share/man/man8
	$(INSTALL_DATA) $(PKG_MAKEFILE_DIR)files/man/man8/*.8 $(1)/usr/share/man/man8/

	# GPL-3.0: a copy of the license travels with the binary (#751). The
	# SDK-free .ipk lanes (packaging/local-build-ipk.sh, the CI ipk lane)
	# already stage it here; the SDK .apk lane was metadata-only
	# (PKG_LICENSE_FILES feeds the feed's license manifest, not the payload),
	# which made the same version ship different contents per format — the
	# lone content delta between the lanes. Compliance-conservative and
	# byte-equivalence-restoring: both formats now carry the text.
	$(INSTALL_DIR) $(1)/usr/share/doc/$(PKG_NAME)
	$(INSTALL_DATA) $(PKG_BUILD_DIR)/LICENSE $(1)/usr/share/doc/$(PKG_NAME)/LICENSE
endef

FILES_$(PKG_NAME) += \
	/usr/bin/tollgate-wrt \
	/usr/bin/tollgate \
	/usr/bin/tollgate-apply-ssl \
	/usr/bin/tollgate-remove-ssl \
	/usr/lib/tollgate/wallet-storage.sh \
	/etc/init.d/tollgate-wrt \
	/usr/bin/tollgate-first-login-setup \
	/usr/bin/tollgate-check-package-path \
	/etc/uci-defaults/90-tollgate-captive-portal-symlink \
	/etc/uci-defaults/99-tollgate-setup \
	/etc/uci-defaults/999-tollgate-admin-setup \
	/www/tollgate/* \
	/usr/libexec/rpcd/tollgate \
	/usr/share/rpcd/acl.d/tollgate.json \
	/etc/tollgate/tollgate-captive-portal-site/* \
	/etc/crontabs/root \
	/lib/upgrade/keep.d/tollgate \
	/etc/hotplug.d/iface/95-tollgate-restart \
	/etc/nftables.d/00-tollgate-defs.nft \
	/etc/nftables.d/20-nds-enforce.nft \
	/etc/nftables.d/30-backend-firewall.nft \
	/etc/nftables.d/31-admin-board-not-guest-reachable.nft \
	/etc/nftables.d/32-luci-not-guest-reachable.nft


$(eval $(call BuildPackage,$(PKG_NAME)))
