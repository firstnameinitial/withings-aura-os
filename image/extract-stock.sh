#!/bin/sh
# extract-stock.sh - extract hardware-specific stock files from a user-supplied
# Withings Aura 1301 rootfs tree into image/overlay/ prior to running Buildroot.
#
# Usage: ./image/extract-stock.sh /path/to/stock-1301-rootfs
set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
SRC=${1:-}
[ -n "$SRC" ] && [ -d "$SRC" ] || { echo "usage: $0 /path/to/stock-1301-rootfs" >&2; exit 2; }
SRC=$(cd "$SRC" && pwd)
OV="$HERE/overlay"

need_file() { [ -f "$SRC/$1" ] || { echo "missing file in stock rootfs: $1" >&2; exit 1; }; }
need_dir()  { [ -d "$SRC/$1" ] || { echo "missing dir in stock rootfs: $1" >&2; exit 1; }; }

need_file uImage
need_file withings-wsd01a.dtb
need_file withings-wsd01b.dtb
need_file etc/asound.state
need_file lib/brcm/firmware.bin
need_file lib/brcm/firmware.hcd
need_file lib/brcm/nvram.txt
need_dir  lib/modules/3.14.36

cp -p "$SRC/uImage" "$SRC/withings-wsd01a.dtb" "$SRC/withings-wsd01b.dtb" "$OV/"
cp -p "$SRC/etc/asound.state" "$OV/etc/asound.state"
mkdir -p "$OV/lib/brcm" "$OV/lib/modules"
cp -p "$SRC/lib/brcm/firmware.bin" "$SRC/lib/brcm/firmware.hcd" "$SRC/lib/brcm/nvram.txt" "$OV/lib/brcm/"
rm -rf "$OV/lib/modules/3.14.36"
cp -RP "$SRC/lib/modules/3.14.36" "$OV/lib/modules/3.14.36"

echo "extracted stock kernel, DTBs, modules, radio firmware and ALSA state into $OV"
