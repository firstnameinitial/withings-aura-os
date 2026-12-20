#!/bin/sh
# Runs inside the Buildroot container.
# /work is a persistent build volume; /cfg is the host image/ directory (read-only).
set -e

for f in /cfg/overlay/uImage /cfg/overlay/withings-wsd01a.dtb /cfg/overlay/etc/asound.state \
         /cfg/overlay/lib/brcm/firmware.bin /cfg/overlay/usr/bin/aurad; do
  [ -e "$f" ] || { echo "missing required overlay file: $f (run extract-stock.sh and build aurad first)" >&2; exit 1; }
done

cd /work
V=2026.11
if [ ! -d "buildroot-$V" ]; then
  wget -q "https://buildroot.org/downloads/buildroot-$V.tar.xz" || { echo "download failed for $V" >&2; exit 3; }
  tar xf "buildroot-$V.tar.xz"
fi
cd "buildroot-$V"
cp /cfg/aura_defconfig configs/aura_defconfig
make aura_defconfig
# BlueZ needs UHID definitions newer than the 3.14 kernel headers
SYS=output/host/arm-buildroot-linux-musleabi/sysroot/usr/include/linux
[ -d "$SYS" ] && cp /usr/include/linux/uhid.h "$SYS/uhid.h"
make -j"$(nproc)"
ls -la output/images
