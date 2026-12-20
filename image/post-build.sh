#!/bin/sh
# Buildroot post-build hook: $1 = target directory
set -e
T="$1"
# no password in the image itself; the real entry is bind-mounted from /data at boot
sed -i 's|^root:[^:]*:|root:*:|' "$T/etc/shadow"
# Bluetooth is started only by our own opt-in script
rm -f "$T/etc/init.d/S40bluetoothd" "$T/etc/init.d/S40bluetooth"
# wired-network script is not used (WiFi is brought up by S41wifi)
rm -f "$T/etc/init.d/S40network"
# AirPlay 2 receiver and nqptp are started by our own S62airplay (opt-out flag on /data)
rm -f "$T/etc/init.d/S99shairport-sync" "$T/etc/init.d/S90nqptp"
# Build static unprivileged chroot helper with Buildroot's musl cross-compiler
mkdir -p "$T/usr/libexec"
"${HOST_DIR}/bin/arm-buildroot-linux-musleabi-gcc" -Os -static /cfg/src/dropchroot.c -o "$T/usr/libexec/dropchroot"
chmod 755 "$T/usr/libexec/dropchroot"
echo "auraOS $(date -u +%Y-%m-%d) (Buildroot userland on Linux 6.12 LTS)" > "$T/etc/issue"
ls "$T/etc/init.d"
