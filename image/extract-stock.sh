#!/bin/sh
# extract-stock.sh - extract Broadcom radio firmware and ALSA mixer state from
# a user-supplied Withings Aura 1301 rootfs tree into image/overlay/.
#
# Usage: ./image/extract-stock.sh /path/to/stock-1301-rootfs
set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
SRC=${1:-}
[ -n "$SRC" ] && [ -d "$SRC" ] || { echo "usage: $0 /path/to/stock-1301-rootfs" >&2; exit 2; }
SRC=$(cd "$SRC" && pwd)
OV="$HERE/overlay"

need_file() { [ -f "$SRC/$1" ] || { echo "missing file in stock rootfs: $1" >&2; exit 1; }; }

need_file etc/asound.state
need_file lib/brcm/firmware.bin
need_file lib/brcm/firmware.hcd
need_file lib/brcm/nvram.txt

cp -p "$SRC/etc/asound.state" "$OV/etc/asound.state"
mkdir -p "$OV/lib/brcm"
cp -p "$SRC/lib/brcm/firmware.bin" "$SRC/lib/brcm/firmware.hcd" "$SRC/lib/brcm/nvram.txt" "$OV/lib/brcm/"

echo "extracted Broadcom radio firmware and ALSA mixer state into $OV"
