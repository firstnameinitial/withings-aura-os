#!/bin/sh
# build-legacy.sh - build the trimmed "legacy chroot" root from the stock Withings 1301 rootfs.
# Runs on the host. Output: legacy-root.tar (uncompressed, owner root:root) next to this script.
#
#   ./build-legacy.sh [SRC_ROOTFS_DIR] [OUT_TAR]
#
# What goes in: only the daemons needed for the Withings upload path
# (dbus-daemon, sessiond, logevent, msensor, optional sonometer + wsmd), their shared-library
# closure (computed from ELF DT_NEEDED with objdump), busybox with a short applet list, and a
# handful of config files. What deliberately stays out: nm, wpa_supplicant, wppd, wppBridged
# (TCP 7685), avahi, xmppd, updated/updatefw (firmware update), wsm_update (pad firmware update),
# mmid, screend, seqmand, spotify, timed, bluetooth, dropbear, mkconf, fw_setenv, mtd/ubi tools,
# wget, nc, kernel + modules.
# No secrets are copied: /etc/config is shipped as empty mount points.
set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
SRC=${1:-"$HERE/../r1301"}
OUT=${2:-"$HERE/legacy-root.tar"}
[ -d "$SRC/usr/bin" ] || { echo "source rootfs not found: $SRC" >&2; exit 1; }
SRC=$(cd "$SRC" && pwd)

STAGE=$(mktemp -d "${TMPDIR:-/tmp}/legacy-stage.XXXXXX")
R="$STAGE/root"
mkdir -p "$R"

# --- programs -------------------------------------------------------------------------------
BINS="
bin/busybox
bin/dbus-daemon
bin/dbus-send
bin/dbus-uuidgen
bin/dbus-monitor
usr/bin/confutil
usr/bin/sessiond
usr/bin/logevent
usr/bin/msensor
usr/bin/sonometer
usr/bin/wsmd
usr/bin/hidraw_detect
usr/bin/hidraw_reset
usr/bin/sqlite3
"
# busybox applets (symlinks) the daemons' system() calls and legacy.sh need inside the chroot
APPLETS="
bin/sh bin/ash bin/cat bin/grep bin/sed bin/sleep bin/date bin/ls bin/ps bin/kill bin/pidof
bin/mkdir bin/touch usr/bin/cut usr/bin/logger usr/bin/killall usr/bin/basename usr/bin/tr
usr/bin/head usr/bin/env usr/bin/id usr/bin/test usr/bin/expr sbin/syslogd
"
# plain files
FILES="
etc/dbus.conf
etc/passwd
etc/group
etc/hosts
etc/profile
etc/asound.conf
etc/asound.state
usr/etc/ssl/cert.pem
"
# directories copied whole
DIRS="
etc/dbus-1
etc/dbus.d
usr/share/alsa
usr/lib/alsa-lib
"
# mount points / empty dirs
MKDIRS="
proc sys dev tmp var run root mnt
etc/config/board etc/config/runtime etc/config/user etc/userfs etc/mediafs
var/run var/lib usr/local/lib libexec
"

copy() { # copy one path (file or symlink) keeping its relative location
	mkdir -p "$R/$(dirname "$1")"
	cp -P "$SRC/$1" "$R/$1"
}

needed() { # print DT_NEEDED entries of an ELF file
	objdump -p "$1" 2>/dev/null | awk '$1=="NEEDED"{print $2}'
}

findlib() { # locate a library by soname in the source rootfs
	for d in lib usr/lib usr/local/lib; do
		if [ -e "$SRC/$d/$1" ]; then echo "$d/$1"; return 0; fi
	done
	return 1
}

for b in $BINS; do
	[ -e "$SRC/$b" ] || { echo "missing in source: $b" >&2; exit 1; }
	copy "$b"
done
for a in $APPLETS; do
	[ -L "$SRC/$a" ] || { echo "applet symlink missing in source: $a" >&2; exit 1; }
	copy "$a"
done
for f in $FILES; do copy "$f"; done
for d in $DIRS; do
	mkdir -p "$R/$(dirname "$d")"
	cp -RP "$SRC/$d" "$R/$d"
done
for d in $MKDIRS; do mkdir -p "$R/$d"; done

# --- shared-library closure -------------------------------------------------------------------
copy lib/ld-uClibc.so.0
TODO="$STAGE/todo"; DONE="$STAGE/done"; : > "$DONE"
for b in $BINS; do needed "$SRC/$b"; done | sort -u > "$TODO"
# alsa-lib plugins (smixer) are dlopen()ed
find "$SRC/usr/lib/alsa-lib" -name '*.so' 2>/dev/null | while read -r p; do needed "$p"; done >> "$TODO"
while [ -s "$TODO" ]; do
	NEXT="$STAGE/next"; : > "$NEXT"
	sort -u "$TODO" | while read -r so; do
		grep -qx "$so" "$DONE" && continue
		echo "$so" >> "$DONE"
		p=$(findlib "$so") || { echo "library not found in source: $so" >&2; exit 1; }
		copy "$p"
		# follow a symlink chain if the soname is a link
		t="$p"
		while [ -L "$SRC/$t" ]; do
			l=$(readlink "$SRC/$t")
			case "$l" in /*) t="${l#/}" ;; *) t="$(dirname "$t")/$l" ;; esac
			copy "$t"
		done
		needed "$SRC/$t" >> "$NEXT"
	done
	cp "$NEXT" "$TODO"
done

# --- overrides --------------------------------------------------------------------------------
# resolv.conf is a symlink to /tmp/resolv.conf in stock; keep that (legacy.sh fills it).
ln -sf /tmp/resolv.conf "$R/etc/resolv.conf"
# Stubs for the two things sessiond may try to launch: never update the pad, never update us.
mkdir -p "$R/usr/bin" "$R/sbin"
printf '#!/bin/sh\n# stub: pad firmware update disabled in the legacy chroot\nexit 0\n' > "$R/usr/bin/wsm_update"
printf '#!/bin/sh\n# stub: firmware update disabled in the legacy chroot\nexit 1\n' > "$R/sbin/updatefw"
chmod 755 "$R/usr/bin/wsm_update" "$R/sbin/updatefw"
# marker checked by legacy.sh before it mounts anything
echo "legacy chroot built from Withings WSD 1301 rootfs on $(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$R/.legacy-root"

# refuse to ship anything on the deny list, whatever the lists above say
for bad in usr/bin/nm usr/bin/wppd usr/bin/wppBridged usr/bin/updated usr/bin/mmid usr/bin/xmppd \
           usr/bin/mkconf usr/bin/fw_setenv usr/sbin/wpa_supplicant usr/sbin/avahi-daemon \
           usr/sbin/dropbear usr/bin/wget usr/bin/nc; do
	if [ -e "$R/$bad" ] || [ -L "$R/$bad" ]; then echo "deny-listed file staged: $bad" >&2; exit 1; fi
done

# --- tar --------------------------------------------------------------------------------------
# bsdtar (macOS) and GNU tar both understand these; no xattrs / AppleDouble files, owner root.
if tar --version 2>/dev/null | grep -qi bsdtar; then
	COPYFILE_DISABLE=1 tar --no-xattrs --no-mac-metadata --uid 0 --gid 0 --uname root --gname root \
		-cf "$OUT" -C "$R" .
else
	tar --owner=0 --group=0 --numeric-owner -cf "$OUT" -C "$R" .
fi

echo "staged in: $STAGE (not removed)"
echo "wrote: $OUT"
ls -l "$OUT"
echo "files: $(tar -tf "$OUT" | wc -l)   unpacked size: $(du -sk "$R" | awk '{print $1}') KiB"
